package snapmgr

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func needQemu(t *testing.T) {
	t.Helper()
	for _, b := range []string{"qemu-img", "qemu-io"} {
		if _, err := exec.LookPath(b); err != nil {
			t.Skipf("%s not installed", b)
		}
	}
}

func qio(t *testing.T, file string, cmd string) string {
	t.Helper()
	out, err := exec.Command("qemu-io", "-c", cmd, file).CombinedOutput()
	if err != nil {
		t.Fatalf("qemu-io %q %s: %v\n%s", cmd, file, err, out)
	}
	return string(out)
}

// readsPattern reports whether the first KiB of the layer chain reads back as pattern p.
func readsPattern(t *testing.T, file string, p byte) bool {
	t.Helper()
	out, err := exec.Command("qemu-io", "-c", fmt.Sprintf("read -P 0x%02x 0 1k", p), file).CombinedOutput()
	return err == nil && !strings.Contains(string(out), "Pattern verification failed")
}

// qcowStore is a qcow2-chain store over a 4 MiB base disk (raw or qcow2).
func qcowStore(t *testing.T, baseQcow2 bool) *Store {
	t.Helper()
	needQemu(t)
	s := newModelStore(t, ModeQcow2)
	base := filepath.Join(t.TempDir(), "base.img")
	if baseQcow2 {
		if out, err := exec.Command("qemu-img", "create", "-f", "qcow2", base, "4M").CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
	} else if err := os.WriteFile(base, make([]byte, 4<<20), 0o644); err != nil {
		t.Fatal(err)
	}
	s.BaseFile, s.BaseSize = base, 4<<20
	return s
}

// bootQ is boot() for qcow2: lazily create the live node + its layer, then write a pattern into it.
func bootQ(t *testing.T, s *Store, pattern byte) string {
	t.Helper()
	id, created := s.Tree.EnsureLive()
	if created {
		if err := s.CreateLayer(id); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}
	if pattern != 0 {
		f, _ := s.LiveFile()
		qio(t, f, fmt.Sprintf("write -P 0x%02x 0 1k", pattern))
	}
	return id
}

// TestQcow2Tree: the tree operations over qcow2 backing chains (raw and qcow2 base):
// data written in a frozen snapshot is visible in the live layer on top of it, revert
// drops the live layer and continues from the chosen snapshot, backing paths are
// relative, and the verify/usage/layer helpers work.
func TestQcow2Tree(t *testing.T) {
	for _, q := range []bool{false, true} {
		t.Run(fmt.Sprintf("base-qcow2=%v", q), func(t *testing.T) {
			s := qcowStore(t, q)
			live := bootQ(t, s, 0x41) // live n1: 0x41
			if !s.LayerExists(live) {
				t.Fatal("layer file")
			}
			var info struct {
				Backing string `json:"backing-filename"`
			}
			out, _ := exec.Command("qemu-img", "info", "--output=json", filepath.Join(s.Dir(), live+".qcow2")).Output()
			if err := json.Unmarshal(out, &info); err != nil || info.Backing == "" || filepath.IsAbs(info.Backing) {
				t.Fatalf("backing path must be relative to the layer dir: %q %v", info.Backing, err)
			}
			if err := s.Create("one", "", nil); err != nil { // freeze: n1 = snapshot "one"
				t.Fatal(err)
			}
			live2 := bootQ(t, s, 0) // new live on top of "one": still reads 0x41 through the chain
			f2, _ := s.LiveFile()
			if live2 == live || !readsPattern(t, f2, 0x41) {
				t.Fatalf("live2=%s must read the frozen data through its backing file", live2)
			}
			qio(t, f2, "write -P 0x42 0 1k")
			if !readsPattern(t, f2, 0x42) || !readsPattern(t, filepath.Join(s.Dir(), live+".qcow2"), 0x41) {
				t.Fatal("the frozen layer must keep its own data")
			}
			if err := s.Create("two", "", nil); err != nil {
				t.Fatal(err)
			}
			// revert to the base: the next live layer reads zeros
			if err := s.Revert("base", ""); err != nil {
				t.Fatal(err)
			}
			live3 := bootQ(t, s, 0)
			f3, _ := s.LiveFile()
			if !readsPattern(t, f3, 0) {
				t.Fatalf("live %s on the base must read zeros", live3)
			}
			// revert to "one" without keeping the live state: 0x41 again, and the old live layer is gone
			if err := s.Revert("one", ""); err != nil {
				t.Fatal(err)
			}
			if s.LayerExists(live3) {
				t.Fatal("the discarded live layer must be removed")
			}
			bootQ(t, s, 0)
			f4, _ := s.LiveFile()
			if !readsPattern(t, f4, 0x41) {
				t.Fatal("revert to one: reads the snapshot data")
			}
			if ps := s.Verify(VerifyOptions{}); len(ps) != 0 {
				t.Fatalf("verify: %v", ps)
			}
			if _, alloc := s.Usage(live); alloc <= 0 {
				t.Fatal("usage of a layer")
			}
			// delete a leaf snapshot: its file goes
			if _, err := s.Delete("two", false, false); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(s.Dir(), "n2.qcow2")); !os.IsNotExist(err) {
				t.Fatalf("snapshot file must be removed: %v", err)
			}
			// a snapshot with a child cannot be merged away in this mode
			if _, err := s.PlanDelete("one", false, false); err == nil {
				t.Fatal("deleting a snapshot that has a child must be refused (use --recursive / flatten)")
			}
		})
	}
}

// TestQcow2DiskSize: the first layer can present a larger disk than the base (the guest grows its root into it),
// deeper layers inherit that size, and a configured size smaller than the base never shrinks it.
func TestQcow2DiskSize(t *testing.T) {
	virt := func(f string) int64 {
		out, err := exec.Command("qemu-img", "info", "--output=json", f).Output()
		if err != nil {
			t.Fatal(err)
		}
		var v struct {
			Size int64 `json:"virtual-size"`
		}
		if err := json.Unmarshal(out, &v); err != nil {
			t.Fatal(err)
		}
		return v.Size
	}
	s := qcowStore(t, true) // 4 MiB qcow2 base
	s.DiskSize = 16 << 20
	live := bootQ(t, s, 0)
	if got := virt(filepath.Join(s.Dir(), live+".qcow2")); got != 16<<20 {
		t.Fatalf("first layer virtual size %d, want 16 MiB", got)
	}
	if err := s.Create("one", "", nil); err != nil {
		t.Fatal(err)
	}
	live2 := bootQ(t, s, 0)
	if got := virt(filepath.Join(s.Dir(), live2+".qcow2")); got != 16<<20 {
		t.Fatalf("the layer on top inherits the size: %d", got)
	}
	s2 := qcowStore(t, false) // raw 4 MiB base, configured size smaller than the base
	s2.DiskSize = 1 << 20
	l := bootQ(t, s2, 0)
	if got := virt(filepath.Join(s2.Dir(), l+".qcow2")); got != 4<<20 {
		t.Fatalf("a smaller configured size must not shrink the disk: %d", got)
	}
}
