package snapmgr

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func wr(t *testing.T, p, s string) {
	t.Helper()
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

func rd(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// The sidecar lifecycle on a dm store: seed from the firmware template, inherit from the nearest ancestor,
// follow create/revert/ephemeral-GC/delete.
func TestStateSidecarLifecycle(t *testing.T) {
	s := newStore(t, ModeDM)
	tpl := filepath.Join(t.TempDir(), "VARS.fd")
	wr(t, tpl, "template")

	live, _ := s.Tree.EnsureLive()
	d, created, err := SeedState(s.Tree, s.Root, s.Image, live, "", tpl)
	if err != nil || !created || d != s.StateDir(live) {
		t.Fatalf("seed: %v %v %q", err, created, d)
	}
	if rd(t, filepath.Join(d, NVRAMFile)) != "template" {
		t.Fatal("template not copied")
	}
	if _, created, _ := SeedState(s.Tree, s.Root, s.Image, live, tpl); created {
		t.Fatal("seeding is idempotent")
	}
	wr(t, filepath.Join(d, NVRAMFile), "guest-wrote-vars")
	wr(t, filepath.Join(d, "tpm", "tpm2-00.permall"), "tpm")
	if err := s.CreateLayer(live); err != nil {
		t.Fatal(err)
	}
	if err := s.Create("one", "", nil); err != nil { // freeze: the node keeps its state unchanged
		t.Fatal(err)
	}
	frozen := live
	live2, _ := s.Tree.EnsureLive()
	d2, created, err := SeedState(s.Tree, s.Root, s.Image, live2, tpl)
	if err != nil || !created || rd(t, filepath.Join(d2, NVRAMFile)) != "guest-wrote-vars" || rd(t, filepath.Join(d2, "tpm", "tpm2-00.permall")) != "tpm" {
		t.Fatalf("child must inherit the parent's state: %v", err)
	}
	wr(t, filepath.Join(d2, NVRAMFile), "newer")
	if rd(t, filepath.Join(s.StateDir(frozen), NVRAMFile)) != "guest-wrote-vars" {
		t.Fatal("frozen state changed")
	}
	if err := s.CreateLayer(live2); err != nil {
		t.Fatal(err)
	}
	// revert to the snapshot: the live node (and its state) goes away; the next live node re-inherits the frozen state
	if err := s.Revert("one", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(d2); !os.IsNotExist(err) {
		t.Fatal("revert must discard the live state dir")
	}
	live3, _ := s.Tree.EnsureLive()
	d3, _, err := SeedState(s.Tree, s.Root, s.Image, live3, tpl)
	if err != nil || rd(t, filepath.Join(d3, NVRAMFile)) != "guest-wrote-vars" {
		t.Fatalf("revert restores: %v", err)
	}
	// ephemeral node: seeded, then removed by GC
	eph := s.Tree.AddNode(frozen, true)
	de, _, _ := SeedState(s.Tree, s.Root, s.Image, eph, tpl)
	s.CreateLayer(eph)
	if _, err := s.GCEphemeral(false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(de); !os.IsNotExist(err) {
		t.Fatal("ephemeral GC must remove the state dir")
	}
	// verify: sidecars are not orphans
	s.CreateLayer(live3)
	for _, p := range s.Verify(VerifyOptions{}) {
		if strings.Contains(p.Msg, StateExt) {
			t.Fatalf("state dir reported as orphan: %s", p)
		}
	}
}

func TestSeedStateNoSource(t *testing.T) {
	s := newStore(t, ModeDM)
	live, _ := s.Tree.EnsureLive()
	if _, _, err := SeedState(s.Tree, s.Root, s.Image, live, "/nonexistent"); err != ErrNoStateSource {
		t.Fatal(err)
	}
	if _, err := os.Stat(StateDirOf(s.Root, s.Image, live) + ".tmp"); err == nil {
		t.Fatal("tmp dir left behind")
	}
}

func TestDeleteLeafRemovesState(t *testing.T) {
	s := newStore(t, ModeDM)
	tpl := filepath.Join(t.TempDir(), "V")
	wr(t, tpl, "x")
	live, _ := s.Tree.EnsureLive()
	s.CreateLayer(live)
	SeedState(s.Tree, s.Root, s.Image, live, tpl)
	s.Create("a", "", nil)
	s.Tree.SetHead("") // live state sits on base
	s.Save()
	if _, err := s.Delete("a", false, true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(s.StateDir(live)); !os.IsNotExist(err) {
		t.Fatal("delete must remove the node's state")
	}
}
