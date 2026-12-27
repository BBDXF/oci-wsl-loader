package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"omloader/internal/boot"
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
	if got := vmNote(vmInfo{Display: "spice", Spice: "spice://localhost:5930", SSH: "localhost:2222", RDP: "localhost:13389"}); !strings.Contains(got, "virt-viewer spice://localhost:5930") || strings.Contains(got, "desktop window") {
		t.Fatal(got)
	}
}

// TestVMSeedAndPassword: the wizard values become the cloud-init seed (kept fields stay the image's own), the
// instance's hostname scales with the instance suffix, and the desktop password is the wizard's account password.
func TestVMSeedAndPassword(t *testing.T) {
	res := &config.Resolved{Image: &config.Image{Name: "vm"}}
	res.Config.GuestDefaults = config.GuestDefaults{RootPassword: "Root1", Users: []config.User{{Name: "oci", Password: "Oci123", Sudo: true}, {Name: "dev", Password: "Dev1", SSHKeys: []string{"ssh-ed25519 K"}}}}
	ini := &boot.InitState{Timezone: "UTC", Hostname: "vm", Locale: "en_US.UTF-8", Keymap: "de", User: "me", Password: "Secret1", Keep: []string{boot.FLocale}}
	s := vmSeed(res, ini, "vm", "2", "vm-2")
	if s.Hostname != "vm-2" || s.Timezone != "UTC" || s.Keymap != "de" || s.Locale != "" {
		t.Fatalf("fields (locale kept, hostname scaled per instance): %+v", s)
	}
	if len(s.Users) != 3 || s.Users[0].Name != "me" || s.Users[0].Password != "Secret1" || !s.Users[0].Sudo || s.Users[1].Name != "oci" || s.Users[2].SSHKeys[0] != "ssh-ed25519 K" || s.RootPassword != "Root1" {
		t.Fatalf("accounts: %+v", s)
	}
	if !strings.HasPrefix(s.InstanceID, "vm-2-") {
		t.Fatal(s.InstanceID)
	}
	if s2 := vmSeed(res, ini, "vm", "web", "vm-web"); s2.Hostname != "vm-web" {
		t.Fatalf("named instance hostname: %+v", s2)
	}
	if vmPassword(res, ini) != "Secret1" || vmPassword(res, nil) != "Oci123" {
		t.Fatalf("desktop password: %q / %q", vmPassword(res, ini), vmPassword(res, nil))
	}
	res.Config.GuestDefaults = config.GuestDefaults{RootPassword: "Root1"}
	if vmPassword(res, nil) != "Root1" {
		t.Fatal("falls back to the root password")
	}
}

func TestVMSpecWithWizard(t *testing.T) {
	base := &config.VMSpec{Memory: "2G", CPUs: 2, Display: "vnc"}
	if vmSpecWith(base, nil) != base {
		t.Fatal("no wizard values: unchanged")
	}
	got := vmSpecWith(base, &boot.InitState{VMMemory: "6G", VMCPUs: "auto", VMDisplay: "none"})
	if got.Memory != "6G" || got.CPUs != 0 || got.Display != "none" || base.Memory != "2G" {
		t.Fatalf("%+v (base %+v must not change)", got, base)
	}
	if got := vmSpecWith(nil, &boot.InitState{VMCPUs: "3"}); got.CPUs != 3 {
		t.Fatalf("%+v", got)
	}
}

func TestVMDiskSize(t *testing.T) {
	res := &config.Resolved{Image: &config.Image{}}
	if got := vmDiskBytes(res, nil); got != 20<<30 {
		t.Fatalf("default 20G: %d", got)
	}
	res.Config.GuestDefaults.VMRootSize = "40G"
	if vmDiskBytes(res, nil) != 40<<30 {
		t.Fatal("guest_defaults.vm_root_size")
	}
	res.Image.VMRootSize = "30G"
	if v, own := vmRootSizeDefault(res); v != "30G" || !own {
		t.Fatal("image.yaml wins")
	}
	if vmDiskBytes(res, &boot.InitState{VMDisk: "64G"}) != 64<<30 || vmDiskBytes(res, &boot.InitState{VMDisk: "keep"}) != 0 {
		t.Fatal("the wizard's choice wins; keep = the image's own size")
	}
}

func TestVMPortIndex(t *testing.T) {
	if vmPortIndex("") != 0 || vmPortIndex("1") != 1 || vmPortIndex("42") != 42 {
		t.Fatal("numbered suffixes are the port index")
	}
	if vmPortIndex("02") == 2 {
		t.Fatal("a leading zero is not canonical: it hashes")
	}
	for i := 0; i < 100; i++ { // named instances hash above the numbered slots
		if n := vmPortIndex("web"); n < 1000 || n > 1999 {
			t.Fatalf("named port index %d", n)
		}
		if n := vmPortIndex("web"); n != vmPortIndex("web") {
			t.Fatal("not stable")
		}
	}
}
