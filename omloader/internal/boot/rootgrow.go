package boot

import (
	"fmt"
	"io"
	"strings"
)

// GrowSectors returns the origin size in 512-byte sectors (1 MiB aligned) when the base (bytes) is smaller than want (bytes);
// 0 = do not grow (want 0/keep, or the base is already big enough).
func GrowSectors(base, want int64) int64 {
	want &^= (1 << 20) - 1
	if want <= 0 || base >= want {
		return 0
	}
	return want / 512
}

// growRoot grows the last partition (which must hold the root fs) of the snapshot device dev to the end of the disk and
// resizes an ext4 fs. Partition maps are rebuilt; it returns the new partition list, or nil when nothing changed.
// Every failure only warns: the boot continues unchanged.
func (o Options) growRoot(r Runner, dev string, rootIdx, nparts int, warn io.Writer) []string {
	w := func(f string, a ...any) { fmt.Fprintf(warn, "warning: vm_root_size: "+f+"; booting unchanged\n", a...) }
	if rootIdx != nparts {
		w("root partition %d is not the last of %d", rootIdx, nparts)
		return nil
	}
	lo, _ := r.Run("sfdisk", "-d", dev)
	if strings.Contains(lo, "label: dos") {
		if reason := dosGrowBlocker(lo, dev, rootIdx); reason != "" {
			w("%s", reason)
			return nil
		}
	}
	if _, err := r.Run("kpartx", "-d", dev); err != nil {
		w("kpartx -d: %v", err)
		return nil
	}
	remap := func() []string {
		out, err := r.Run("kpartx", "-a", "-v", dev)
		if err != nil {
			w("kpartx -a: %v", err)
			return nil
		}
		return parseKpartx(out)
	}
	if strings.Contains(lo, "label: gpt") {
		if _, err := r.Run("sgdisk", "-e", dev); err != nil {
			w("sgdisk -e: %v", err)
		}
	}
	if _, err := r.Run("sh", "-c", `echo ', +' | sfdisk --no-reread --no-tell-kernel -N "$1" "$2"`, "sh", fmt.Sprint(rootIdx), dev); err != nil {
		w("sfdisk grow: %v", err)
		return remap()
	}
	parts := remap()
	if len(parts) != nparts {
		return parts
	}
	root := parts[rootIdx-1]
	bo, _ := r.Run("blkid", "-o", "value", "-s", "TYPE", root)
	switch t := firstLine(bo); t {
	case "ext4", "ext3", "ext2":
		if _, err := r.Run("e2fsck", "-fp", root); err != nil && !strings.Contains(err.Error(), "exit status 1:") {
			w("e2fsck: %v", err)
			return parts
		}
		if _, err := r.Run("resize2fs", root); err != nil {
			w("resize2fs: %v", err)
		}
	case "xfs":
		o.growMounted(r, root, "xfs_growfs", func(mnt string) []string { return []string{"xfs_growfs", mnt} }, w)
	case "btrfs":
		o.growMounted(r, root, "btrfs resize", func(mnt string) []string { return []string{"btrfs", "filesystem", "resize", "max", mnt} }, w)
	default:
		w("filesystem %q is not grown (supported: ext2/3/4, xfs, btrfs); partition was extended", t)
	}
	return parts
}

// growMounted mounts the root partition read-write on a temporary directory, runs the grow command and unmounts
// (xfs_growfs and btrfs resize only work on a mounted fs). Failures only warn.
func (o Options) growMounted(r Runner, root, what string, cmd func(mnt string) []string, w func(string, ...any)) {
	mo, err := r.Run("mktemp", "-d", "/tmp/omloader-grow.XXXXXX")
	if err != nil {
		w("mktemp: %v", err)
		return
	}
	mnt := firstLine(mo)
	defer r.Run("rmdir", mnt)
	if _, err := r.Run("mount", root, mnt); err != nil {
		w("%s: mount %s: %v", what, root, err)
		return
	}
	c := cmd(mnt)
	if _, err := r.Run(c[0], c[1:]...); err != nil {
		w("%s: %v", what, err)
	}
	if _, err := r.Run("umount", mnt); err != nil {
		w("%s: umount %s: %v", what, mnt, err)
	}
}

// dosGrowBlocker returns why the root partition of an MBR (dos) disk cannot be grown ("" = it can): only a primary
// partition (1-4) that is not an extended container is extended.
func dosGrowBlocker(dump, dev string, idx int) string {
	if idx > 4 {
		return fmt.Sprintf("MBR root partition %d is a logical partition (only primary partitions are grown)", idx)
	}
	for _, ln := range strings.Split(dump, "\n") {
		f := strings.Fields(ln)
		if len(f) < 2 || !strings.HasSuffix(f[0], fmt.Sprint(idx)) || f[1] != ":" {
			continue
		}
		for _, x := range strings.Split(ln[strings.Index(ln, ":")+1:], ",") {
			x = strings.TrimSpace(x)
			if t, ok := strings.CutPrefix(x, "type="); ok {
				switch strings.ToLower(t) {
				case "5", "f", "85":
					return fmt.Sprintf("MBR partition %d is an extended container", idx)
				}
			}
		}
	}
	return ""
}
