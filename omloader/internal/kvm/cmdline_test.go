package kvm

import (
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"omloader/internal/config"
)

var update = flag.Bool("update", false, "rewrite golden files")

func golden(t *testing.T, name, got string) {
	t.Helper()
	p := filepath.Join("testdata", name)
	if *update {
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if string(want) != got {
		t.Errorf("%s differs (run with -update to refresh):\n--- got ---\n%s--- want ---\n%s", name, got, want)
	}
}

func baseSpec(img config.KVMImage) QemuSpec {
	return QemuSpec{
		Name: "vm1", Img: img.Resolved(), Plan: Plan{VCPUs: 6, Sockets: 1, Cores: 3, Threads: 2, MemMiB: 8192},
		Device: "/dev/mapper/oml-vm1-n1", ImageDir: "/mnt/images/omloader/images/vm1", RunDir: "/run/omloader/kvm/vm1",
		Accel: "kvm", AIO: "native", Cage: true,
		OVMFCode: "/usr/share/OVMF/OVMF_CODE_4M.fd", NVRAM: "/mnt/snap/vm1/n1.state/OVMF_VARS.fd",
	}
}

func render(t *testing.T, s QemuSpec) string {
	c, err := BuildQemu(s)
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, e := range c.Env {
		b.WriteString("ENV " + e + "\n")
	}
	// one argument group per line: "-opt value" pairs stay together, easy to diff
	for i := 0; i < len(c.Argv); i++ {
		a := c.Argv[i]
		if strings.HasPrefix(a, "-") && i+1 < len(c.Argv) && !strings.HasPrefix(c.Argv[i+1], "-") && a != "--" {
			b.WriteString(shq(a) + " " + shq(c.Argv[i+1]) + "\n")
			i++
			continue
		}
		b.WriteString(shq(a) + "\n")
	}
	for _, w := range c.Warn {
		b.WriteString("WARN " + w + "\n")
	}
	return b.String()
}

func TestCmdlineGolden(t *testing.T) {
	t.Setenv("TZ", "UTC")
	yes := true
	cases := map[string]func() QemuSpec{
		"linux": func() QemuSpec { return baseSpec(config.KVMImage{}) },
		"windows": func() QemuSpec {
			s := baseSpec(config.KVMImage{Profile: "windows", Net: config.KVMNet{Hostfwd: []string{"tcp::3389-:3389"}}})
			s.Plan = Plan{VCPUs: 12, Sockets: 1, Cores: 6, Threads: 2, MemMiB: 16384}
			return s
		},
		"bsd": func() QemuSpec { return baseSpec(config.KVMImage{Profile: "bsd"}) },
		"legacy": func() QemuSpec {
			s := baseSpec(config.KVMImage{Profile: "legacy", ExtraDisks: []config.KVMExtraDisk{{File: "install.iso", Media: "cdrom"}}})
			s.OVMFCode, s.NVRAM = "", ""
			return s
		},
		"linux-nvme-share-vnc-secureboot": func() QemuSpec {
			s := baseSpec(config.KVMImage{SecureBoot: true, Disk: config.KVMDisk{Bus: "nvme", Cache: "writeback"},
				Display:    config.KVMDisplay{DebugVNC: config.KVMDebugVNCCfg{Enabled: &yes}, Local: config.KVMDisplayLoc{VGA: "virtio", Resolution: "1920x1080"}},
				Shares:     config.KVMShares{Folder: config.KVMShareFolder{Enabled: true}},
				ExtraDisks: []config.KVMExtraDisk{{File: "data.img", Bus: "virtio-scsi", Writable: true}, {File: "tools.iso", Media: "cdrom", Bus: "virtio-scsi"}},
				QemuArgs:   []string{"-d", "guest_errors"}})
			s.ShareSock, s.VNCEnabled, s.VNCSecretFile = "/run/omloader/kvm/vm1/virtiofsd.sock", true, "/run/omloader/kvm/vm1/vnc.pw"
			s.AIO = "io_uring"
			return s
		},
		"debug-headless-tcg": func() QemuSpec {
			s := baseSpec(config.KVMImage{Firmware: "bios", Debug: config.KVMDebug{Kernel: "vmlinuz", Initrd: "init.gz", Append: "console=ttyS0 quiet", Accel: "tcg"}, Net: config.KVMNet{Mode: "none"}, Devices: config.KVMDevices{Input: config.KVMInput{HID: "evdev"}}})
			s.Accel, s.Headless, s.Cage, s.ReadOnly = "tcg", true, false, true
			s.OVMFCode, s.NVRAM = "", ""
			return s
		},
	}
	for name, f := range cases {
		t.Run(name, func(t *testing.T) { golden(t, "cmdline/"+name+".golden", render(t, f())) })
	}
}

func TestCmdlineInvariants(t *testing.T) {
	c, err := BuildQemu(baseSpec(config.KVMImage{}))
	if err != nil {
		t.Fatal(err)
	}
	j := strings.Join(c.Argv, " ")
	for _, must := range []string{"-nodefaults", "qemu-xhci,id=omxhci,p2=15,p3=15", "unix:/run/omloader/kvm/vm1/qmp.sock,server,nowait", "-display sdl,gl=off,full-screen=on", "cache.direct=on"} {
		if !strings.Contains(j, must) {
			t.Errorf("missing %q", must)
		}
	}
	for _, bad := range []string{"-sandbox", "gl=on", "virtio-gpu-gl", "-vnc"} {
		if strings.Contains(j, bad) {
			t.Errorf("forbidden %q", bad)
		}
	}
	if c.Argv[0] != "cage" {
		t.Fatal(c.Argv[0])
	}
	if !strings.Contains(strings.Join(c.Env, " "), "WLR_RENDERER=pixman") {
		t.Fatal(c.Env)
	}
	if _, err := BuildQemu(QemuSpec{}); err == nil {
		t.Fatal("unresolved spec must fail")
	}
	// qemu_args are last
	s := baseSpec(config.KVMImage{QemuArgs: []string{"-foo", "bar"}})
	c, _ = BuildQemu(s)
	if n := len(c.Argv); c.Argv[n-2] != "-foo" || len(c.Warn) != 1 {
		t.Fatal(c.Argv[n-2:], c.Warn)
	}
}

// contract names must match the snapmgr copies
func TestStateNamesMatchSnapmgr(t *testing.T) {
	if StateExt != ".state" || NVRAMFile != "OVMF_VARS.fd" {
		t.Fatal("contract changed: update internal/snapmgr/state.go")
	}
}
