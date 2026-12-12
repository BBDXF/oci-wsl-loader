package devdcfg

import (
	"path/filepath"
	"reflect"
	"testing"
)

func TestRoundTrip(t *testing.T) {
	c := &Config{QMP: "/run/omloader/kvm/w/qmp.sock",
		Ports:      Ports{Policy: "table", Table: []Port{{Name: "front-1", HostPorts: []string{"1-6.1", "2-8.1"}, GuestSlot: 1}}},
		Exclude:    Exclude{BootDevs: []string{"sdb"}},
		Exceptions: []Exception{{Match: Match{VID: "046d", PID: "c52b"}, Action: "host"}}}
	c.Defaults()
	p := filepath.Join(t.TempDir(), "devd.json")
	if err := Save(p, c); err != nil {
		t.Fatal(err)
	}
	g, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(c, g) {
		t.Fatalf("%+v != %+v", c, g)
	}
}

func TestDefaultsAndValidate(t *testing.T) {
	c := &Config{QMP: "/q"}
	c.Defaults()
	if c.Ports.Policy != "all" || c.HID.Mode != "window" || c.XHCI.P2 != 15 || c.XHCI.ID != "omxhci" || c.Validate() != nil {
		t.Fatalf("%+v", c)
	}
	for _, m := range []func(*Config){
		func(c *Config) { c.QMP = "" },
		func(c *Config) { c.Ports.Policy = "x" },
		func(c *Config) { c.Ports.Policy = "table" },
		func(c *Config) { c.HID.Mode = "auto" },
		func(c *Config) { c.XHCI.P3 = 16 },
		func(c *Config) { c.Exceptions = []Exception{{Action: "z"}} },
	} {
		d := *c
		m(&d)
		if d.Validate() == nil {
			t.Errorf("expected error: %+v", d)
		}
	}
}
