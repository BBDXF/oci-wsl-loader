package wslvm

import (
	"strings"
	"testing"
)

func TestArgsVNC(t *testing.T) {
	c := Config{Name: "ubuntu-noble-vm-1", Index: 1, Disk: "/s/n1.qcow2", Vars: "/s/vars.fd", MemMiB: 4096, CPUs: 4, QMP: "/run/q.sock"}
	a, err := c.Args()
	if err != nil {
		t.Fatal(err)
	}
	j := " " + strings.Join(a, " ") + " "
	for _, w := range []string{
		" -name ubuntu-noble-vm-1 ", "accel=kvm", " -cpu host ", " -smp 4 ", " -m 4096 ",
		"file=/usr/share/omloader/qemu/OVMF_CODE.fd", "file=/s/vars.fd", "file=/s/n1.qcow2,format=qcow2", "scsi-hd,bus=scsi0.0,drive=disk0", "name=org.linuxcontainers.incus",
		"hostfwd=tcp:127.0.0.1:2223-:22", "hostfwd=tcp:127.0.0.1:13390-:3389",
		" -vnc 127.0.0.1:1,websocket=on ", " -serial mon:stdio ", " -qmp unix:/run/q.sock,server=on,wait=off ",
	} {
		if !strings.Contains(j, w) {
			t.Errorf("args lack %q:\n%s", w, j)
		}
	}
	for _, bad := range []string{"-spice", "-nographic"} {
		if strings.Contains(j, bad) {
			t.Errorf("unexpected %s", bad)
		}
	}
	if b := c.Banner(); !strings.Contains(b, "http://localhost:6081/") || !strings.Contains(b, "localhost:5901") || !strings.Contains(b, "localhost:2223") {
		t.Errorf("banner:\n%s", b)
	}
}

func TestArgsSpiceNoneAndErrors(t *testing.T) {
	c := Config{Name: "x", Disk: "/d", Vars: "/v", Display: DisplaySpice}
	a, _ := c.Args()
	if j := strings.Join(a, " "); !strings.Contains(j, "-spice addr=0.0.0.0,port=5930") || !strings.Contains(j, "qxl-vga") ||
		!strings.Contains(j, " -serial none ") || strings.Contains(j, "-vnc") {
		t.Errorf("spice: %s", j)
	}
	if b := c.Banner(); !strings.Contains(b, "spice://localhost:5930") || strings.Contains(b, "serial console") {
		t.Errorf("spice banner: %s", b)
	}
	c.SpiceAddr = "172.31.140.108"
	if b := c.Banner(); !strings.Contains(b, "spice://172.31.140.108:5930") {
		t.Errorf("spice banner with internal IP: %s", b)
	}
	env := strings.Join(WindowEnv(), " ")
	for _, w := range []string{"SDL_VIDEO_X11_XINPUT=0", "SDL_MOUSE_RELATIVE_MODE_WARP=1"} {
		if !strings.Contains(env, w) {
			t.Errorf("WindowEnv lacks %q: %s", w, env)
		}
	}
	c.Display = DisplayNone
	if a, _ = c.Args(); strings.Contains(strings.Join(a, " "), "-vnc") {
		t.Error("none must not open a display server")
	}
	c.Display = "rdp"
	if _, err := c.Args(); err == nil {
		t.Error("unknown display must fail")
	}
	if _, err := (Config{}).Args(); err == nil {
		t.Error("missing fields must fail")
	}
	if a, _ := (Config{Name: "x", Disk: "/d", Vars: "/v", NoKVM: true}).Args(); !strings.Contains(strings.Join(a, " "), "accel=tcg") {
		t.Error("NoKVM => tcg")
	}
}
