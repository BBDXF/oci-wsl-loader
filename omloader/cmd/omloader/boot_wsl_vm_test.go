package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"omloader/internal/config"
	"omloader/internal/snapmgr"
)

// fakeQemuImg stands in for qemu-img create: it records the backing file and creates the layer file.
func fakeQemuImg(t *testing.T, calls *[][]string) {
	t.Helper()
	old := snapmgr.QemuImg
	t.Cleanup(func() { snapmgr.QemuImg = old })
	snapmgr.QemuImg = func(args ...string) ([]byte, error) {
		*calls = append(*calls, args)
		return nil, os.WriteFile(args[len(args)-1], []byte("QFI\xfb"), 0o644)
	}
}

func vmStore(t *testing.T) *snapmgr.Store {
	t.Helper()
	root := t.TempDir()
	st, err := snapmgr.Open(root, "vm", true)
	if err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(root, "base.qcow2")
	os.WriteFile(base, []byte("QFI\xfb"), 0o644)
	st.Mode, st.BaseFile, st.BaseSize = snapmgr.ModeQcow2, base, 1<<20
	return st
}

// TestPlanVMLayer: current continues the live node (layer created once, on the base), an ephemeral boot is a
// throwaway child of it, a snapshot boot a child of that snapshot, and a dry run changes nothing.
func TestPlanVMLayer(t *testing.T) {
	var calls [][]string
	fakeQemuImg(t, &calls)
	st := vmStore(t)
	id, err := planVMLayer(st, "", false, true)
	if err != nil || !st.LayerExists(id) || len(calls) != 1 {
		t.Fatalf("live layer: %v %v %v", id, err, calls)
	}
	if got := strings.Join(calls[0], " "); !strings.Contains(got, "-b ../base.qcow2") || !strings.Contains(got, "-F qcow2") {
		t.Fatalf("the live layer sits on the base (relative backing): %s", got)
	}
	if id2, _ := planVMLayer(st, "current", false, true); id2 != id || len(calls) != 1 {
		t.Fatalf("current again must reuse the live layer: %s vs %s, %d calls", id2, id, len(calls))
	}
	eph, err := planVMLayer(st, "current", true, true)
	if err != nil || eph == id || !st.Tree.Nodes[eph].Ephemeral || st.Tree.Nodes[eph].Parent != id {
		t.Fatalf("ephemeral child of the live layer: %s %v", eph, err)
	}
	if _, err := planVMLayer(st, "nosuch", false, true); err == nil {
		t.Fatal("unknown snapshot must fail")
	}
	// dry run: plan on a clone, nothing created
	dry := vmStore(t)
	dry.Tree = dry.Tree.Clone()
	calls = nil
	if _, err := planVMLayer(dry, "", false, false); err != nil || len(calls) != 0 {
		t.Fatalf("dry run touched the disk: %v %v", err, calls)
	}
}

func TestVMSettingsDefaults(t *testing.T) {
	if vmMemMiB(nil) != 2048 || vmMemMiB(&config.VMSpec{Memory: "4G"}) != 4096 || vmMemMiB(&config.VMSpec{Memory: "bogus"}) != 2048 {
		t.Fatal("memory")
	}
	if n := vmCPUs(nil); n < 1 || n > 4 {
		t.Fatalf("auto cpus %d", n)
	}
	if vmCPUs(&config.VMSpec{CPUs: 6}) != 6 {
		t.Fatal("explicit cpus")
	}
	if got := vmNote(vmInfo{Web: "http://localhost:6080/", VNC: "localhost:5900", SSH: "localhost:2222", RDP: "localhost:13389"}); !strings.Contains(got, "desktop http://localhost:6080/") || !strings.Contains(got, "ssh localhost:2222") {
		t.Fatal(got)
	}
}
