package snapmgr

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// BootIDPath is the kernel's per-boot random id (a variable for tests).
var BootIDPath = "/proc/sys/kernel/random/boot_id"

type useInfo struct {
	BootID string `json:"boot_id"`
	Count  int    `json:"count"` // number of live guests of this image (parallel boots)
	Since  string `json:"since"`
	Target string `json:"target,omitempty"`
}

func (s *Store) lockPath() string { return filepath.Join(s.dir(), "in-use.json") }

// flockPath is the advisory-lock file guarding concurrent read-modify-write of
// in-use.json. Multiple guests of the same image can MarkInUse/ClearInUse in
// parallel; the flock serialises them so the refcount stays consistent.
func (s *Store) flockPath() string { return filepath.Join(s.dir(), "in-use.lock") }

func bootID() string {
	b, _ := os.ReadFile(BootIDPath)
	return strings.TrimSpace(string(b))
}

// withLock serialises concurrent use of in-use.json via a per-image flock.
func (s *Store) withLock(fn func() error) error {
	if err := os.MkdirAll(s.dir(), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(s.flockPath(), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	defer syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return fn()
}

func readUseInfo(p string) (useInfo, bool) {
	b, err := os.ReadFile(p)
	if err != nil {
		return useInfo{}, false
	}
	var u useInfo
	if json.Unmarshal(b, &u) != nil {
		return useInfo{}, false
	}
	return u, true
}

// MarkInUse records that a guest of this image started running. Parallel boots
// of the same image each increment the refcount, so snapshot management stays
// blocked until every guest has exited.
func (s *Store) MarkInUse(target string) error {
	id := bootID()
	if id == "" {
		return nil
	}
	return s.withLock(func() error {
		u, ok := readUseInfo(s.lockPath())
		if !ok || u.BootID != id {
			u = useInfo{BootID: id, Count: 0}
		}
		u.Count++
		u.Since = time.Now().UTC().Format(time.RFC3339)
		u.Target = target
		b, err := json.Marshal(u)
		if err != nil {
			return err
		}
		return os.WriteFile(s.lockPath(), b, 0o644)
	})
}

// ClearInUse decrements the refcount when a guest of this image exits. The
// marker is removed only when the last guest returns to the host, so snapshot
// management re-enables exactly when no guest is running.
func (s *Store) ClearInUse() error {
	return s.withLock(func() error {
		u, ok := readUseInfo(s.lockPath())
		if !ok {
			return nil
		}
		if u.Count > 1 {
			u.Count--
			b, err := json.Marshal(u)
			if err != nil {
				return err
			}
			return os.WriteFile(s.lockPath(), b, 0o644)
		}
		// Last guest: drop the marker entirely.
		err := os.Remove(s.lockPath())
		if err != nil && os.IsNotExist(err) {
			return nil
		}
		return err
	})
}

// LiveProbe, when set, reports whether a guest of the given image key
// (SnapKey: "image" or "image-N") is actually running right now. The WSL
// adapter installs a probe based on the instance's overlay mount / nspawn
// lock: a whole WSL VM shares one boot_id, so a guest that died without a
// clean exit (terminal window closed, process SIGKILLed) would otherwise keep
// its in-use marker forever and block every snapshot operation until the WSL
// VM restarts. Bare metal leaves it unset: there every reboot changes the
// boot_id, which already invalidates the marker.
var LiveProbe func(key string) bool

// InUse reports whether any guest of this image is still (assumed) running.
// With a LiveProbe installed, a marker that claims guests but probes as having
// none is stale and removed on the spot (self-healing after an abnormal exit).
func (s *Store) InUse() (bool, string) {
	u, ok := readUseInfo(s.lockPath())
	if !ok || u.BootID == "" || u.BootID != bootID() {
		return false, ""
	}
	if u.Count > 0 && LiveProbe != nil && !LiveProbe(s.Image) {
		s.healStale(u)
		return false, ""
	}
	return u.Count > 0, fmt.Sprintf("booted at %s by this system (%d live guest(s))", u.Since, u.Count)
}

// healStale drops an in-use marker whose guests are all gone. The re-checks
// under the flock keep a marker that became genuine again (a guest booted in
// between, updating Since) from being dropped.
func (s *Store) healStale(u useInfo) {
	_ = s.withLock(func() error {
		u2, ok := readUseInfo(s.lockPath())
		if !ok || u2.BootID != bootID() || u2.Since != u.Since {
			return nil
		}
		if LiveProbe != nil && LiveProbe(s.Image) {
			return nil
		}
		os.Remove(s.lockPath())
		return nil
	})
}
