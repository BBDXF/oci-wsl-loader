package main

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"omloader/internal/snapmgr"
)

// Inside WSL2 the distro's root filesystem is a sparse VHDX whose *virtual* size (1 TB by default) is what df reports; the space that
// can really be used is limited by the Windows drive that holds the VHDX. hostDisk finds that drive (the distro's BasePath in the
// Windows registry), mounts it temporarily through drvfs and reads its free space. Best effort: every failure means "unknown".

type hostDiskInfo struct {
	Drive       string // "C:"
	Total, Free int64
}

var (
	hostMu    sync.Mutex
	hostCache hostDiskInfo
	hostAt    time.Time
	hostOK    bool
)

var regBasePath = regexp.MustCompile(`(?m)^\s*BasePath\s+REG_SZ\s+(.+?)\s*$`)

// vhdDrive extracts the drive letter of a distro's BasePath out of `reg query ... /s /v BasePath` and `/v DistributionName` output.
func vhdDrive(basePathOut, nameOut, distro string) string {
	key := func(s string) map[string]string { // registry key -> value
		m := map[string]string{}
		cur := ""
		for _, l := range strings.Split(strings.ReplaceAll(s, "\r", ""), "\n") {
			if strings.HasPrefix(l, "HKEY_") {
				cur = strings.TrimSpace(l)
			} else if f := strings.Fields(l); len(f) >= 3 && f[1] == "REG_SZ" && cur != "" {
				m[cur] = strings.TrimSpace(strings.SplitN(strings.TrimSpace(l), "REG_SZ", 2)[1])
			}
		}
		return m
	}
	names, paths := key(nameOut), key(basePathOut)
	for k, n := range names {
		if n != distro {
			continue
		}
		p := strings.TrimPrefix(paths[k], `\\?\`)
		if len(p) >= 2 && p[1] == ':' {
			return strings.ToUpper(p[:2])
		}
	}
	return ""
}

func drvfsFree(drive string) (total, free int64, err error) {
	dir, err := os.MkdirTemp("", "omloader-drv.")
	if err != nil {
		return 0, 0, err
	}
	defer os.Remove(dir)
	if out, err := exec.Command("mount", "-t", "drvfs", drive, dir).CombinedOutput(); err != nil {
		return 0, 0, fmt.Errorf("mount %s: %v %s", drive, err, strings.TrimSpace(string(out)))
	}
	defer exec.Command("umount", dir).Run()
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, 0, err
	}
	return int64(st.Blocks) * int64(st.Bsize), int64(st.Bavail) * int64(st.Bsize), nil
}

// hostDisk reports the free space of the Windows drive that holds this distro's VHDX (cached for a minute).
func hostDisk() (hostDiskInfo, bool) {
	if !inWSL() || os.Getenv("WSL_DISTRO_NAME") == "" {
		return hostDiskInfo{}, false
	}
	hostMu.Lock()
	defer hostMu.Unlock()
	if !hostAt.IsZero() && time.Since(hostAt) < time.Minute {
		return hostCache, hostOK
	}
	hostAt = time.Now()
	hostOK = false
	info, err := lookupHostDisk(os.Getenv("WSL_DISTRO_NAME"))
	if err == nil {
		hostCache, hostOK = info, true
	}
	return hostCache, hostOK
}

func lookupHostDisk(distro string) (hostDiskInfo, error) {
	// reg.exe lives on the system drive, which this distro does not mount: mount it for the lookup.
	sys, err := os.MkdirTemp("", "omloader-sys.")
	if err != nil {
		return hostDiskInfo{}, err
	}
	defer os.Remove(sys)
	if out, err := exec.Command("mount", "-t", "drvfs", "C:", sys).CombinedOutput(); err != nil {
		return hostDiskInfo{}, fmt.Errorf("mount C: %v %s", err, out)
	}
	defer exec.Command("umount", sys).Run()
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	reg := sys + "/Windows/System32/reg.exe"
	q := func(v string) string {
		out, _ := exec.CommandContext(ctx, reg, "query", `HKCU\Software\Microsoft\Windows\CurrentVersion\Lxss`, "/s", "/v", v).Output()
		return string(out)
	}
	drive := vhdDrive(q("BasePath"), q("DistributionName"), distro)
	if drive == "" {
		return hostDiskInfo{}, fmt.Errorf("the distro %q has no BasePath in the registry", distro)
	}
	t, f, err := drvfsFree(drive)
	if err != nil {
		return hostDiskInfo{}, err
	}
	return hostDiskInfo{Drive: drive, Total: t, Free: f}, nil
}

func init() {
	snapmgr.DiskCap = func(string) (uint64, uint64, bool) {
		h, ok := hostDisk()
		return uint64(h.Total), uint64(h.Free), ok
	}
}

// dirAllocated is the disk space (allocated blocks, so sparse files count what they really use) of everything below dirs.
func dirAllocated(dirs ...string) int64 {
	var n int64
	seen := map[string]bool{}
	for _, d := range dirs {
		if d == "" || seen[d] {
			continue
		}
		seen[d] = true
		filepath.WalkDir(d, func(p string, e fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if fi, err := e.Info(); err == nil {
				if st, ok := fi.Sys().(*syscall.Stat_t); ok {
					n += st.Blocks * 512
				}
			}
			return nil
		})
	}
	return n
}
