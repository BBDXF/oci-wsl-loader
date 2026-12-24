// Package snapmgr is the mode-aware snapshot manager: tree.json metadata plus the real on-disk layers
// (dm-snapshot: <root>/<image>/<node>.cow sparse files; overlayfs: <root>/<image>/<node>/{upper,work}).
package snapmgr

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// StatfsFunc returns total and available bytes of the filesystem holding path (injectable for tests).
type StatfsFunc func(path string) (total, free uint64, err error)

// RealStatfs uses statfs(2).
func RealStatfs(path string) (uint64, uint64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, 0, err
	}
	return st.Blocks * uint64(st.Bsize), st.Bavail * uint64(st.Bsize), nil
}

func nearestExisting(p string) string {
	for {
		if _, err := os.Stat(p); err == nil {
			return p
		}
		n := filepath.Dir(p)
		if n == p {
			return p
		}
		p = n
	}
}

// DiskCap, when set (WSL), returns the real capacity behind path when the filesystem's own size is only virtual: inside WSL2
// the root ext4 is a sparse VHDX of 1 TB while the Windows drive under it may be far smaller. ok=false = no cap.
var DiskCap func(path string) (total, free uint64, ok bool)

// sameDev reports whether a and b are on the same device.
func sameDev(a, b string) bool {
	var x, y syscall.Stat_t
	return syscall.Stat(a, &x) == nil && syscall.Stat(b, &y) == nil && x.Dev == y.Dev
}

// FreePercent returns the free percentage of the filesystem holding path (with fn == nil: the real filesystem, bounded by
// DiskCap when the path lives on the distro's root disk). A non-nil fn is used as given.
func FreePercent(path string, fn StatfsFunc) (total, free uint64, pct float64, err error) {
	capped := fn == nil
	if fn == nil {
		fn = RealStatfs
	}
	p := nearestExisting(path)
	total, free, err = fn(p)
	if err != nil {
		return 0, 0, 0, err
	}
	if capped && DiskCap != nil && sameDev(p, "/") {
		if t, f, ok := DiskCap(p); ok && t > 0 && f < free {
			total, free = t, f
		}
	}
	if total == 0 {
		return 0, 0, 0, fmt.Errorf("statfs %s: zero size filesystem", path)
	}
	return total, free, float64(free) * 100 / float64(total), nil
}

// CheckSpace is the space guard: it refuses when less than minPct percent of the snapshot partition is free.
func CheckSpace(path string, minPct int, fn StatfsFunc) error {
	if minPct <= 0 {
		return nil
	}
	total, free, pct, err := FreePercent(path, fn)
	if err != nil {
		return err
	}
	if pct < float64(minPct) {
		return fmt.Errorf("space guard: snapshot partition of %s has %.1f%% free (%s of %s), below snapshot.retention.min_free_percent=%d%%; free space (omloader snapshot prune / gc / delete) or lower the limit",
			path, pct, Human(int64(free)), Human(int64(total)), minPct)
	}
	return nil
}

// Human formats bytes (IEC).
func Human(n int64) string {
	const u = "KMGTP"
	if n < 1024 {
		return fmt.Sprintf("%dB", n)
	}
	f := float64(n)
	i := -1
	for f >= 1024 && i < len(u)-1 {
		f /= 1024
		i++
	}
	return fmt.Sprintf("%.1f%ciB", f, u[i])
}

// Space warning thresholds for a boot (warn only; the hard refusal stays snapshot.retention.min_free_percent).
const (
	WarnFreeBytes = 1 << 30 // warn when the store has less than 1 GiB free ...
	WarnFreePct   = 5.0     // ... or less than 5% free
)

// SpaceWarning returns a warning text when the snapshot store holding path is nearly full ("" = fine or unknown).
// The COW layer is sparse and only grows as the guest writes, so this never blocks a boot. In store-file mode path is
// inside the mounted store ext4 image, so the free space measured is the one inside the store file (the host
// partition is preallocated and irrelevant).
func SpaceWarning(path string, fn StatfsFunc) string {
	total, free, pct, err := FreePercent(path, fn)
	if err != nil {
		return ""
	}
	if free < WarnFreeBytes || pct < WarnFreePct {
		return fmt.Sprintf("warning: snapshot store %s is nearly full (%s free of %s, %.1f%%); the guest's writes land in a sparse COW there and may fail with I/O errors; free space (omloader snapshot prune / gc) or enlarge the store (in store-file mode the free space inside the store file counts, not the host partition)",
			path, Human(int64(free)), Human(int64(total)), pct)
	}
	return ""
}
