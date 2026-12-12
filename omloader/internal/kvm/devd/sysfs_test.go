package devd

import (
	"strings"
	"testing"

	"omloader/internal/kvm/devd/sysfstest"
)

func refTopo(t *testing.T) *Topology {
	t.Helper()
	root := t.TempDir()
	sysfstest.Reference(root)
	topo, err := Scan(root)
	if err != nil {
		t.Fatal(err)
	}
	return topo
}

func TestScanTopology(t *testing.T) {
	topo := refTopo(t)
	if len(topo.Ports) != 10+10+4+4 {
		t.Fatalf("ports=%d", len(topo.Ports))
	}
	if topo.Controller[1] != "0000:00:14.0" || topo.Controller[2] != "0000:00:14.0" {
		t.Fatalf("controllers %v", topo.Controller)
	}
	kb := topo.Devices["1-6.1"]
	if kb == nil || len(kb.Ifaces) != 3 || !kb.PureHID() || len(kb.Evdev) != 3 {
		t.Fatalf("keyboard %+v", kb)
	}
	if !topo.Devices["1-6"].IsHub || !topo.Devices["usb1"].RootHub {
		t.Fatal("hub flags")
	}
	if d := topo.Devices["1-7"]; d.PureHID() || len(d.Evdev) != 1 {
		t.Fatalf("composite %+v", d)
	}
	if d := topo.Devices["1-4"]; len(d.Block) != 2 || d.Block[0] != "sdb" {
		t.Fatalf("block %+v", d.Block)
	}
	if p := topo.Ports["1-6"]; p.Peer != "2-8" || p.Device == nil {
		t.Fatalf("port 1-6 %+v", p)
	}
	if topo.Ports["1-6.1"].Peer != "2-8.1" {
		t.Fatalf("hub port peer %q", topo.Ports["1-6.1"].Peer)
	}
	if !topo.IsSS(topo.Ports["2-8"]) || topo.IsSS(topo.Ports["1-6"]) {
		t.Fatal("ss detect")
	}
	if b, p, ok := HostPort("1-6.1"); !ok || b != 1 || p != "6.1" {
		t.Fatal("hostport")
	}
}

func connByID(cs []*Connector, id string) *Connector {
	for _, c := range cs {
		if c.ID == id {
			return c
		}
	}
	return nil
}

func TestConnectorPairing(t *testing.T) {
	cs := BuildConnectors(refTopo(t))
	c := connByID(cs, "1-6")
	if c == nil || strings.Join(c.Paths, ",") != "1-6,2-8" || c.Pair != PairPeer || c.Unverified {
		t.Fatalf("1-6: %+v", c)
	}
	c = connByID(cs, "1-6.1")
	if c == nil || strings.Join(c.Paths, ",") != "1-6.1,2-8.1" || c.Depth != 1 {
		t.Fatalf("1-6.1: %+v", c)
	}
	c = connByID(cs, "1-3") // no peer link: heuristic, same controller + same port number
	if c == nil || strings.Join(c.Paths, ",") != "1-3,2-3" || c.Pair != PairHeuristic || !c.Unverified {
		t.Fatalf("1-3: %+v", c)
	}
	if connByID(cs, "2-8") != nil || connByID(cs, "2-3") != nil {
		t.Fatal("SS path must not be its own connector")
	}
	if c := connByID(cs, "1-4"); c.Paths[1] != "2-9" || c.Pair != PairPeer {
		t.Fatalf("1-4: %+v", c)
	}
}

func TestHubAddedLater(t *testing.T) {
	root := t.TempDir()
	tr := sysfstest.Reference(root)
	tr.Device("1-5", sysfstest.Dev{VID: "05e3", PID: "0608", Product: "Hub", Speed: "480", Hub: 4})
	topo, _ := Scan(root)
	cs := BuildConnectors(topo)
	if c := connByID(cs, "1-5.1"); c == nil || c.Pair != PairNone || c.Depth != 1 {
		t.Fatalf("new hub child: %+v", c)
	}
}

func TestBlockToUSB(t *testing.T) {
	root := t.TempDir()
	tr := sysfstest.Reference(root)
	tr.NVMe("nvme0n1p3")
	tr.Loop("loop0", "/run/live/medium/omloader/images/x.sqfs")
	m := ReadMounts(root)
	if got := BlockToUSB(root, "sdb1", m); len(got) != 1 || got[0] != "1-4" {
		t.Fatalf("sdb1 -> %v", got)
	}
	if got := BlockToUSB(root, "loop0", m); len(got) != 1 || got[0] != "1-4" {
		t.Fatalf("loop0 -> %v (backing file on /run/live/medium = sdb1)", got)
	}
	if got := BlockToUSB(root, "nvme0n1p3", m); len(got) != 0 {
		t.Fatalf("nvme -> %v", got)
	}
	ex := ResolveExclusions(root, []string{"sdb"}, nil)
	if ex["1-4"] != ReasonBoot || ex["2-10"] != ReasonMounted {
		t.Fatalf("exclusions %v", ex)
	}
}
