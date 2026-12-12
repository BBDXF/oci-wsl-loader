package kvm

import "testing"

func TestPaths(t *testing.T) {
	if got := QMPSock("w"); got != "/run/omloader/kvm/w/qmp.sock" {
		t.Fatal(got)
	}
	if got := DevdConfigPath("w"); got != "/run/omloader/kvm/w/devd.json" {
		t.Fatal(got)
	}
	for _, n := range []string{"n1.cow", "n1"} {
		if got := StateDir("/s", "img", n); got != "/s/img/n1.state" {
			t.Fatal(got)
		}
	}
	if NVRAMPath("/x.state") != "/x.state/OVMF_VARS.fd" || TPMPath("/x.state") != "/x.state/tpm" {
		t.Fatal("state paths")
	}
}

func TestEnumsAndHID(t *testing.T) {
	if !DisplayLocal.IsValid() || DisplayMode("x").IsValid() || !ExitTUI.IsValid() || ExitAction("").IsValid() ||
		!PortsAll.IsValid() || PortsPolicy("none").IsValid() || !HIDAuto.IsValid() {
		t.Fatal("enum validity")
	}
	cases := []struct {
		h    HIDMode
		d    DisplayMode
		want HIDMode
	}{{HIDAuto, DisplayLocal, HIDWindow}, {"", DisplayLocal, HIDWindow}, {HIDAuto, DisplayVFIO, HIDEvdev},
		{HIDUSBHost, DisplayLocal, HIDUSBHost}}
	for _, c := range cases {
		if got := ResolveHID(c.h, c.d); got != c.want {
			t.Errorf("%v/%v: %v", c.h, c.d, got)
		}
	}
}

func TestXHCI(t *testing.T) {
	x := DefaultXHCI()
	if x.P2 != 15 || x.P3 != 15 || x.Validate() != nil {
		t.Fatal(x)
	}
	x.P2 = 16
	if x.Validate() == nil {
		t.Fatal("16 must fail")
	}
}
