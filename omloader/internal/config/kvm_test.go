package config

import (
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "rewrite golden files")

func TestKVMPresetsGolden(t *testing.T) {
	out := map[string]KVMPreset{}
	for _, p := range KVMProfiles {
		v, ok := KVMPresetFor(p)
		if !ok {
			t.Fatalf("profile %s has no preset", p)
		}
		out[p] = v
	}
	if _, ok := KVMPresetFor("solaris"); ok {
		t.Fatal("unknown profile must not resolve")
	}
	b, _ := json.MarshalIndent(out, "", "  ")
	b = append(b, '\n')
	g := filepath.Join("testdata", "kvm_presets.golden.json")
	if *update {
		os.WriteFile(g, b, 0o644)
	}
	want, err := os.ReadFile(g)
	if err != nil || string(want) != string(b) {
		t.Fatalf("presets differ from %s (run go test -update):\n%s", g, b)
	}
}

func TestKVMResolved(t *testing.T) {
	r := KVMImage{}.Resolved()
	if r.Profile != "linux" || r.Machine != "q35" || r.Disk.Bus != "virtio" || r.Net.Model != "virtio-net" || r.Devices.USB.XHCI.P2 != 15 ||
		r.Devices.Input.HID != "auto" || r.Exit.StopTimeoutSec != 30 || r.Net.Mode != "user" {
		t.Fatalf("%+v", r)
	}
	w := KVMImage{Profile: "windows", Disk: KVMDisk{Bus: "nvme"}}.Resolved()
	if w.CPU.HyperV != "on" || w.Disk.Bus != "nvme" || w.Display.Local.VGA != "std" {
		t.Fatalf("%+v", w)
	}
	l := KVMImage{Profile: "legacy"}.Resolved()
	if l.Firmware != "bios" || l.Machine != "pc" || l.Disk.Bus != "ide" {
		t.Fatalf("%+v", l)
	}
}

func TestKVMFixtures(t *testing.T) {
	files, _ := filepath.Glob("testdata/kvm/*.yaml")
	if len(files) < 10 {
		t.Fatalf("fixtures missing: %v", files)
	}
	for _, f := range files {
		b := filepath.Base(f)
		_, err := Load("", f)
		if strings.HasPrefix(b, "valid-") {
			if err != nil {
				t.Errorf("%s: want valid, got %v", b, err)
			}
		} else if err == nil {
			t.Errorf("%s: want error, got none", b)
		}
	}
}

func TestKVMErrorMessages(t *testing.T) {
	cases := map[string]string{
		"unimpl-tpm.yaml":              "image.kvm.tpm",
		"unimpl-hugepages.yaml":        "hugepages is not implemented",
		"unimpl-vfio.yaml":             "vfio",
		"unimpl-bridge.yaml":           "net mode bridge is not implemented",
		"invalid-profile.yaml":         "image.kvm.profile",
		"invalid-typo-key.yaml":        "firmare",
		"invalid-kvm-on-lxd.yaml":      "only valid for type kvm-vm",
		"invalid-format.yaml":          "requires format raw or raw-squashfs",
		"invalid-snapmode.yaml":        "requires dm-snapshot",
		"invalid-hostport.yaml":        "invalid host port",
		"invalid-secureboot-bios.yaml": "requires firmware uefi",
		"invalid-memory.yaml":          "image.kvm.memory",
	}
	for f, want := range cases {
		_, err := Load("", filepath.Join("testdata", "kvm", f))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: want error containing %q, got %v", f, want, err)
		}
	}
}

func TestKVMHostDefaultsAndValidation(t *testing.T) {
	r, err := Load("", "")
	if err != nil {
		t.Fatal(err)
	}
	k := r.Config.KVM
	if !k.Enabled || k.Display.Mode != "local" || k.Exit.Action != "poweroff" || k.Ports.Policy != "all" || k.Resources.Governor != "performance" ||
		k.Hotkeys.ForceStop != "ctrl+alt+shift+f12" || k.DebugVNC.Enabled {
		t.Fatalf("%+v", k)
	}
	dir := t.TempDir()
	bad := map[string]string{
		"kvm:\n  exit: {action: nap}\n":                                                            "kvm.exit.action",
		"kvm:\n  ports: {policy: some}\n":                                                          "kvm.ports.policy",
		"kvm:\n  resources: {hugepages: true}\n":                                                   "hugepages is not implemented",
		"kvm:\n  display: {mode: vfio}\n":                                                          "vfio",
		"kvm:\n  resources: {memory: 100}\n":                                                       "below 256M",
		"kvm:\n  hotkeys: {force_stop: 'Ctrl + F12'}\n":                                            "invalid hotkey",
		"kvm:\n  ports:\n    tables:\n      m1: [{name: a, hostports: ['1-2'], guest_slot: 16}]\n": "guest_slot",
		"kvm:\n  ports:\n    tables:\n      m1:\n        - {name: a, hostports: ['1-2'], guest_slot: 1}\n        - {name: b, hostports: ['1-3'], guest_slot: 1}\n": "already used",
	}
	for y, want := range bad {
		p := filepath.Join(dir, "g.yaml")
		os.WriteFile(p, []byte(y), 0o644)
		if _, err := Load(p, ""); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: want %q, got %v", y, want, err)
		}
	}
	p := filepath.Join(dir, "ok.yaml")
	os.WriteFile(p, []byte("kvm:\n  resources: {vcpus: 6, reserve_threads: 2, memory: 12G}\n  ports:\n    tables:\n      m1: [{name: a, hostports: ['1-2','2-3.1'], guest_slot: 3}]\n"), 0o644)
	r, err = Load(p, "")
	if err != nil || r.Config.KVM.Resources.VCPUs != 6 || len(r.Config.KVM.Ports.Tables["m1"]) != 1 {
		t.Fatal(err, r.Config.KVM)
	}
}

func TestKVMResolveHostRules(t *testing.T) {
	host := KVMHost{Exit: KVMHostExit{Action: "tui"}, Ports: KVMHostPorts{Policy: "all", Tables: map[string][]KVMPortEntry{"m1": {{Name: "a", HostPorts: []string{"1-2"}, GuestSlot: 1}}}}}
	if ResolveExit(KVMImage{}, host) != "tui" || ResolveExit(KVMImage{Exit: KVMExit{Action: "inherit"}}, host) != "tui" ||
		ResolveExit(KVMImage{Exit: KVMExit{Action: "reboot"}}, host) != "reboot" || ResolveExit(KVMImage{}, KVMHost{}) != "poweroff" {
		t.Fatal("exit")
	}
	if p, tb, _ := ResolvePortsPolicy(KVMImage{}, host, "m1"); p != "table" || len(tb) != 1 {
		t.Fatal(p, tb)
	}
	if p, _, ex := ResolvePortsPolicy(KVMImage{}, host, "other"); p != "all" || ex != nil {
		t.Fatal(p, ex)
	}
	if p, _, _ := ResolvePortsPolicy(KVMImage{}, KVMHost{}, ""); p != "all" {
		t.Fatal(p)
	}
	exHost := KVMHost{Ports: KVMHostPorts{Policy: "all", Excludes: map[string][]string{"m1": {"1-6", "2-8.1"}}}}
	if p, _, ex := ResolvePortsPolicy(KVMImage{}, exHost, "m1"); p != "all" || len(ex) != 2 || ex[0] != "1-6" {
		t.Fatal(p, ex)
	}
	img := KVMImage{Devices: KVMDevices{USB: KVMUSB{Ports: KVMPorts{Table: []KVMPortEntry{{Name: "x", HostPorts: []string{"1-1"}, GuestSlot: 2}}}}}}
	if p, tb, _ := ResolvePortsPolicy(img, host, "other"); p != "table" || tb[0].Name != "x" {
		t.Fatal(p, tb)
	}
}

func TestAutoIntRoundTrip(t *testing.T) {
	r, err := Load("", "testdata/kvm/valid-full.yaml")
	if err != nil {
		t.Fatal(err)
	}
	c := r.Image.KVM.CPU
	if c.Cores != 0 || c.Threads != 2 || r.Image.KVM.Resources.VCPUs != 8 {
		t.Fatalf("%+v", c)
	}
}
