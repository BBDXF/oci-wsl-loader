package devd

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Exclusion reasons. Hard ones can never be overridden (not even by an exception action "vm").
const (
	ReasonBoot    = "boot"    // omloader boot device (hard)
	ReasonStore   = "store"   // holds omloader storage (hard)
	ReasonMounted = "mounted" // host has it mounted (soft: exception vm / table may release)
)

// Mount is one /proc/mounts line.
type Mount struct{ Src, Dst string }

// ReadMounts parses root/proc/mounts.
func ReadMounts(root string) []Mount {
	b, err := os.ReadFile(filepath.Join(root, "proc/mounts"))
	if err != nil {
		return nil
	}
	var out []Mount
	for _, l := range strings.Split(string(b), "\n") {
		f := strings.Fields(l)
		if len(f) >= 2 {
			out = append(out, Mount{f[0], f[1]})
		}
	}
	return out
}

// BlockToUSB maps a block device name (sdb, sdb1, dm-0, loop3, nvme0n1p3) to the USB device names it
// lives on, following partition->disk (via the real sysfs path), dm/md `slaves/` and loop backing files
// (resolved through the mount table). Empty result = not on USB.
func BlockToUSB(root, name string, mounts []Mount) []string {
	set := map[string]bool{}
	blockToUSB(root, name, mounts, set, 0)
	var out []string
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func blockToUSB(root, name string, mounts []Mount, set map[string]bool, depth int) {
	if depth > 6 || name == "" {
		return
	}
	dir := filepath.Join(root, "sys/class/block", name)
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return
	}
	last := ""
	for _, c := range strings.Split(real, string(filepath.Separator)) {
		if reDevName.MatchString(c) {
			last = c
		}
	}
	if last != "" {
		set[last] = true
		return
	}
	if es, err := os.ReadDir(filepath.Join(dir, "slaves")); err == nil {
		for _, e := range es {
			blockToUSB(root, e.Name(), mounts, set, depth+1)
		}
	}
	if bf := readAttr(filepath.Join(dir, "loop"), "backing_file"); bf != "" {
		best := -1
		src := ""
		for _, m := range mounts {
			if (bf == m.Dst || strings.HasPrefix(bf, strings.TrimSuffix(m.Dst, "/")+"/")) && len(m.Dst) > best && strings.HasPrefix(m.Src, "/dev/") {
				best, src = len(m.Dst), m.Src
			}
		}
		if src != "" {
			blockToUSB(root, filepath.Base(src), mounts, set, depth+1)
		}
	}
}

// Exclusions maps a USB device path ("1-4") to why it must not be forwarded.
type Exclusions map[string]string

func (e Exclusions) add(path, reason string) {
	if old, ok := e[path]; ok && old != ReasonMounted {
		return // keep the hard reason
	}
	e[path] = reason
}

// ResolveExclusions computes permanent exclusions: configured boot/store block devices (hard) and every
// device with a host mount (soft).
func ResolveExclusions(root string, bootDevs, storeDevs []string) Exclusions {
	mounts := ReadMounts(root)
	ex := Exclusions{}
	for _, m := range mounts {
		if strings.HasPrefix(m.Src, "/dev/") {
			for _, u := range BlockToUSB(root, filepath.Base(m.Src), mounts) {
				ex.add(u, ReasonMounted)
			}
		}
	}
	for _, n := range bootDevs {
		for _, u := range BlockToUSB(root, n, mounts) {
			ex.add(u, ReasonBoot)
		}
	}
	for _, n := range storeDevs {
		for _, u := range BlockToUSB(root, n, mounts) {
			ex.add(u, ReasonStore)
		}
	}
	return ex
}
