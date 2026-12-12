package imgimport

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"omloader/internal/snapmgr"
)

// CheckFree fails early when the filesystem holding path has less than need bytes free. fn nil = real statfs.
func CheckFree(path string, need uint64, fn snapmgr.StatfsFunc) error {
	if fn == nil {
		fn = snapmgr.RealStatfs
	}
	p := path
	for {
		if _, err := os.Stat(p); err == nil {
			break
		}
		n := filepath.Dir(p)
		if n == p {
			break
		}
		p = n
	}
	_, free, err := fn(p)
	if err != nil || free >= need {
		return nil // cannot tell: do not block
	}
	return fmt.Errorf("not enough space on %s: need %.1f MiB, free %.1f MiB; free space, use an OMLOADER partition, or set --tmp to a larger filesystem",
		path, float64(need)/1048576, float64(free)/1048576)
}

// rawNeed returns the bytes a raw conversion needs from qemu-img info JSON: the virtual size on filesystems
// without sparse files (exFAT/vfat), else the allocated size of the source (estimate). 0 = unknown.
func rawNeed(infoJSON string, noSparse bool) uint64 {
	var i struct {
		Virtual int64 `json:"virtual-size"`
		Actual  int64 `json:"actual-size"`
	}
	if json.Unmarshal([]byte(infoJSON), &i) != nil || i.Virtual <= 0 {
		return 0
	}
	if noSparse || i.Actual <= 0 {
		return uint64(i.Virtual)
	}
	return uint64(i.Actual)
}

// checkConvertSpace is the pre-flight for qemu-img convert -> raw at dir (best effort: never blocks when unknown).
func checkConvertSpace(o Options, disk, raw string) error {
	out, err := o.Runner.Run("qemu-img", "info", "--output=json", disk)
	if err != nil {
		return nil
	}
	dir := filepath.Dir(raw)
	t, _ := snapmgr.RealFSType(dir)
	need := rawNeed(out, snapmgr.NoSparse(t))
	if need == 0 {
		return nil
	}
	return CheckFree(dir, need, nil)
}
