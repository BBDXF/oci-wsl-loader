package devd

import (
	"testing"
	"time"

	"omloader/internal/kvm/devd/sysfstest"
	"omloader/internal/kvm/devdcfg"
)

func cfgFor(mut func(*devdcfg.Config)) *devdcfg.Config {
	c := &devdcfg.Config{QMP: "/nonexistent/qmp.sock", Exclude: devdcfg.Exclude{BootDevs: []string{"sdb"}}}
	c.Defaults()
	if mut != nil {
		mut(c)
	}
	return c
}

func planFor(t *testing.T, cfg *devdcfg.Config) (*Plan, string) {
	root := t.TempDir()
	sysfstest.Reference(root)
	topo, _ := Scan(root)
	return Decide(cfg, topo, ResolveExclusions(root, cfg.Exclude.BootDevs, cfg.Exclude.StoreDevs)), root
}

func port(p *Plan, id string) *PortPlan {
	for _, x := range p.Ports {
		if x.ID == id {
			return x
		}
	}
	return nil
}

func TestPolicyAllDefaults(t *testing.T) {
	p, _ := planFor(t, cfgFor(nil))
	cases := []struct{ id, state, reason, via string }{
		{"1-4", StateExcluded, ReasonBoot, ""},     // boot stick: hard exclusion
		{"1-6", StateExcluded, "hub", ""},          // hub itself is never forwarded
		{"1-6.1", StateConnected, "", ViaWindow},   // pure HID -> window by default
		{"1-6.2", StateConnected, "", ViaWindow},   // pure HID receiver
		{"1-6.3", StateEmpty, "", ""},              // hub child ports get placeholders
		{"1-7", StateConnected, "", ViaUSBHost},    // composite keyboard+reader -> usb-host
		{"1-3", StateConnected, "", ViaUSBHost},    // plain device
		{"1-10", StateExcluded, ReasonMounted, ""}, // mounted by the host: soft exclusion
		{"1-1", StateEmpty, "", ""},
	}
	for _, c := range cases {
		pp := port(p, c.id)
		if pp == nil {
			t.Fatalf("no port %s", c.id)
		}
		if pp.State != c.state || pp.Reason != c.reason || pp.Via != c.via {
			t.Errorf("%s: got %s/%s/%s want %s/%s/%s", c.id, pp.State, pp.Reason, pp.Via, c.state, c.reason, c.via)
		}
	}
	// no placeholder for boot port (either path), hub, or HID-in-window path; but one for its twin
	for _, x := range p.Candidates() {
		switch x.Path {
		case "1-4", "2-9", "1-6", "2-8", "1-6.1", "1-6.2":
			t.Errorf("unexpected candidate %s", x.Path)
		}
	}
	if len(p.Evdev) != 0 {
		t.Fatalf("window mode must not create evdev objects: %v", p.Evdev)
	}
	// present devices come first
	cs := p.Candidates()
	if !cs[0].Present {
		t.Fatalf("first candidate must be a present device: %+v", cs[0])
	}
}

// TestPolicyAllExclude: under policy "all" an explicitly opted-out port (exclude list) is not forwarded.
func TestPolicyAllExclude(t *testing.T) {
	p, _ := planFor(t, cfgFor(func(c *devdcfg.Config) {
		c.Ports.Excludes = []string{"1-7", "2-11"} // the composite keyboard+reader pair
	}))
	pp := port(p, "1-7")
	if pp == nil || pp.State != StateOptout || pp.Reason != "optout" || pp.Paths[0].Want {
		t.Fatalf("excluded port: %+v", pp)
	}
	for _, x := range p.Candidates() {
		if x.Path == "1-7" || x.Path == "2-11" {
			t.Fatalf("excluded path still a candidate: %+v", x)
		}
	}
	// an excluded empty port reports optout too
	p2, _ := planFor(t, cfgFor(func(c *devdcfg.Config) { c.Ports.Excludes = []string{"1-1"} }))
	if pp := port(p2, "1-1"); pp == nil || pp.State != StateOptout {
		t.Fatalf("empty excluded port: %+v", pp)
	}
}

func TestPolicyHIDModes(t *testing.T) {
	p, _ := planFor(t, cfgFor(func(c *devdcfg.Config) { c.HID.Mode = "evdev"; c.Exclude.EvdevKeep = []string{"event6"} }))
	got := map[string]bool{}
	for _, w := range p.Evdev {
		got[w.ID] = true
	}
	// composite keyboard has 3 event nodes (event6 kept on host), receiver 1; the reader composite is usb-host
	for _, id := range []string{"omev-event4", "omev-event5", "omev-event7"} {
		if !got[id] {
			t.Errorf("missing %s in %v", id, p.Evdev)
		}
	}
	if got["omev-event6"] || got["omev-event8"] {
		t.Errorf("event6 (keep) / event8 (usb-host composite) must not be grabbed: %v", p.Evdev)
	}
	if port(p, "1-6.1").Via != ViaEvdev {
		t.Fatal("via")
	}
	p, _ = planFor(t, cfgFor(func(c *devdcfg.Config) { c.HID.Mode = "usb-host" }))
	if pp := port(p, "1-6.1"); pp.Via != ViaUSBHost || !pp.Paths[0].Present {
		t.Fatalf("usb-host mode: %+v", pp)
	}
}

func TestExceptions(t *testing.T) {
	p, _ := planFor(t, cfgFor(func(c *devdcfg.Config) {
		c.Exceptions = []devdcfg.Exception{
			{Match: devdcfg.Match{VID: "1234", PID: "0001"}, Action: "host"}, // gadget stays on host
			{Match: devdcfg.Match{Class: "hid"}, Action: "vm"},               // all HID forced to VM
			{Match: devdcfg.Match{Port: "1-1"}, Action: "host"},              // port always host
			{Match: devdcfg.Match{VID: "154b"}, Action: "vm"},                // releases the soft mounted exclusion
		}
	}))
	if pp := port(p, "1-3"); pp.State != StateExcluded || pp.Reason != "exception-host" {
		t.Errorf("1-3: %+v", pp)
	}
	if pp := port(p, "1-6.1"); pp.Via != ViaUSBHost {
		t.Errorf("hid vm exception: %+v", pp)
	}
	if pp := port(p, "1-1"); pp.State != StateExcluded {
		t.Errorf("port exception: %+v", pp)
	}
	if pp := port(p, "1-10"); pp.State != StateConnected {
		t.Errorf("vm exception releases mounted: %+v", pp)
	}
	// never overrides the boot stick
	p, _ = planFor(t, cfgFor(func(c *devdcfg.Config) {
		c.Exceptions = []devdcfg.Exception{{Match: devdcfg.Match{VID: "0781"}, Action: "vm"}}
	}))
	if pp := port(p, "1-4"); pp.State != StateExcluded || pp.Reason != ReasonBoot {
		t.Errorf("boot stick must stay excluded: %+v", pp)
	}
}

func TestPolicyTable(t *testing.T) {
	p, _ := planFor(t, cfgFor(func(c *devdcfg.Config) {
		c.Ports = devdcfg.Ports{Policy: "table", Table: []devdcfg.Port{
			{Name: "front-1", HostPorts: []string{"1-6.1", "2-8.1"}, GuestSlot: 1},
			{Name: "front-2", HostPorts: []string{"1-6.3", "2-8.3"}, GuestSlot: 2, Optout: true},
			{Name: "rear", HostPorts: []string{"1-3", "2-3"}, GuestSlot: 3},
			{Name: "boot", HostPorts: []string{"1-4", "2-9"}, GuestSlot: 4},
		}}
		c.HID.Mode = "usb-host"
	}))
	if len(p.Ports) != 4 || p.Ports[0].Name != "front-1" {
		t.Fatalf("ports: %+v", p.Ports)
	}
	f := p.Ports[0]
	// HS placeholders on guest bus port = slot, SS ones above the HS block (4 slots -> 4+slot)
	if f.Paths[0].Fixed != 1 || f.Paths[1].Fixed != 5 || !f.Paths[0].SS == false {
		t.Fatalf("fixed ports: %+v", f.Paths)
	}
	if p.Ports[1].State != StateOptout || p.Ports[1].Paths[0].Want {
		t.Fatalf("optout: %+v", p.Ports[1])
	}
	if p.Ports[3].State != StateExcluded || p.Ports[3].Reason != ReasonBoot {
		t.Fatalf("boot stick in table stays excluded: %+v", p.Ports[3])
	}
	if len(p.Candidates()) != 4 { // front-1 (2 paths) + rear (2 paths)
		t.Fatalf("candidates %d", len(p.Candidates()))
	}
}

// TestGuestPortModel encodes the xHCI assumption (see alloc.go): one bus port per device, SS needs n<=p3.
func TestGuestPortModel(t *testing.T) {
	for _, c := range []struct {
		n, p2, p3 int
		ss, want  bool
	}{
		{1, 15, 15, true, true}, {13, 15, 15, true, true}, {14, 15, 15, true, false}, {16, 15, 15, false, false},
		{5, 8, 4, true, false}, {4, 8, 4, true, true}, {6, 8, 4, false, true}, {7, 8, 4, false, false}, {0, 8, 4, false, false},
	} {
		if Eligible(c.n, c.p2, c.p3, c.ss) != c.want {
			t.Errorf("Eligible(%d,%d,%d,%v) != %v", c.n, c.p2, c.p3, c.ss, c.want)
		}
	}
}

func cand(path string, ss, present bool) *PathPlan {
	return &PathPlan{Path: path, SS: ss, Want: true, Present: present}
}

func TestAllocatorBudgetAndPriority(t *testing.T) {
	a := NewAllocator(5, 5) // 3 usable bus ports (2 reserved for the input devices)
	now := time.Unix(1000, 0)
	cs := []*PathPlan{cand("1-1", false, true), cand("1-2", false, true), cand("1-3", false, false), cand("1-4", false, false)}
	r := a.Sync(cs, now)
	if len(r.Add) != 3 || len(r.Overflow) != 1 || r.Overflow[0] != "1-4" {
		t.Fatalf("%+v", r)
	}
	// present device appears on the overflow port: idle ports are reclaimed only after HoldDelay
	cs[3].Present = true
	cs[3].Guest = 0
	r = a.Sync(cs, now.Add(time.Second))
	if len(r.Overflow) != 1 || len(r.Del) != 0 {
		t.Fatalf("too early to reclaim: %+v", r)
	}
	r = a.Sync(cs, now.Add(HoldDelay+time.Second))
	if len(r.Del) != 1 || r.Del[0] != "1-3" || len(r.Add) != 1 || r.Add[0] != "1-4" || len(r.Overflow) != 0 {
		t.Fatalf("reclaim: %+v", r)
	}
	if a.Assigned["1-4"] != 3 {
		t.Fatalf("reuses victim's port: %v", a.Assigned)
	}
}

func TestAllocatorSSPorts(t *testing.T) {
	a := NewAllocator(8, 2)
	cs := []*PathPlan{cand("1-1", false, false), cand("2-1", true, false), cand("2-2", true, false), cand("2-3", true, false)}
	r := a.Sync(cs, time.Unix(0, 0))
	if a.Assigned["1-1"] <= 2 { // HS path should take a non-SS-capable port first
		t.Errorf("HS took an SS-capable port: %v", a.Assigned)
	}
	for _, p := range []string{"2-1", "2-2"} {
		if a.Assigned[p] < 1 || a.Assigned[p] > 2 {
			t.Errorf("SS path %s on bus port %d", p, a.Assigned[p])
		}
	}
	if len(r.Overflow) != 1 || r.Overflow[0] != "2-3" {
		t.Errorf("third SS path must overflow: %+v", r)
	}
}

func TestAllocatorStickyAndGone(t *testing.T) {
	a := NewAllocator(15, 15)
	now := time.Unix(0, 0)
	a.Sync([]*PathPlan{cand("1-1", false, false), cand("1-2", false, false)}, now)
	p := a.Assigned["1-2"]
	r := a.Sync([]*PathPlan{cand("1-2", false, true)}, now.Add(time.Hour)) // hub removed: 1-1 gone
	if a.Assigned["1-2"] != p || len(r.Del) != 1 || r.Del[0] != "1-1" || len(r.Add) != 0 {
		t.Fatalf("%+v %v", r, a.Assigned)
	}
}
