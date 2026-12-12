package tui

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

// kvmFake adds a kvm-vm image and a fake KVMService to the generic fake; nothing is executed.
type kvmFake struct {
	*fakeSvc
	st      KVMStatus
	plan    KVMPlanView
	ports   PortsView
	portErr error
	found   chan PortFound
	saved   [][]PortEntry
	savedEx [][]string
	addon   []bool
}

func (f *kvmFake) Images() ([]ImageInfo, error) {
	l, _ := f.fakeSvc.Images()
	return append(l, ImageInfo{Name: "win11", Type: "kvm-vm", Mode: "dm-snapshot", Size: 40 << 30, BaseOK: "ok", Profile: "windows", Firmware: "uefi"}), nil
}
func (f *kvmFake) KVMStatus() KVMStatus       { return f.st }
func (f *kvmFake) KVMPlan(string) KVMPlanView { return f.plan }
func (f *kvmFake) Ports() (PortsView, error)  { return f.ports, f.portErr }
func (f *kvmFake) KVMAddon(ctx context.Context, attach bool, w io.Writer) error {
	f.addon = append(f.addon, attach)
	f.st.Addon.Attached = attach
	return nil
}
func (f *kvmFake) PortsLearn(ctx context.Context) (<-chan PortFound, error) {
	f.found = make(chan PortFound, 1)
	return f.found, nil
}
func (f *kvmFake) SavePorts(mid, policy string, e []PortEntry, excludes []string) error {
	f.saved = append(f.saved, append([]PortEntry{}, e...))
	f.savedEx = append(f.savedEx, append([]string{}, excludes...))
	f.ports.Policy = policy
	f.ports.Table = e
	f.ports.Excludes = excludes
	return nil
}

func newKVM(t *testing.T) (*Model, *kvmFake) {
	f := &kvmFake{fakeSvc: newFake()}
	f.trees["win11"] = &TreeInfo{Image: "win11", Mode: "dm-snapshot", Type: "kvm-vm"}
	f.st = KVMStatus{
		Addon:  AddonInfo{State: "detached", File: "/mnt/host/omloader/addons/kvm.sqfs", Size: "310.0 MiB"},
		Doctor: []DoctorLine{{"ok", "kvm", "/dev/kvm present"}, {"warn", "ovmf", "OVMF_VARS template missing"}},
	}
	f.plan = KVMPlanView{Lines: []string{"vCPUs:    6 (sockets=1 cores=3 threads=2)", "memory:   8192 MiB", "governor: unchanged", "note:     1 thread reserved for host"}, Display: "local"}
	f.ports = PortsView{MachineID: "MID-1", Policy: "all", Rows: []PortRow{
		{ID: "1-1", Paths: []string{"1-1", "2-1"}, Pair: "peer", Device: "USB Stick", State: "excluded", Reason: "boot"},
		{ID: "1-2", Paths: []string{"1-2", "2-2"}, Pair: "peer", State: "empty", AllFwd: true},
	}}
	m := New(f, Theme{ASCII: true})
	m.Init()
	return m, f
}

func TestKVMImageListMarker(t *testing.T) {
	m, _ := newKVM(t)
	mustHave(t, m, "win11", "[VM] kvm-vm", "40.0 GiB")
	m.Update(R('G'))
	if m.images[m.isel].Name != "win11" {
		t.Fatalf("sel %d", m.isel)
	}
	mustHave(t, m, "kvm-vm: profile=windows firmware=uefi size=40.0 GiB", "K:KVM")
}

func TestKVMBootFlowLikeOthers(t *testing.T) {
	m, _ := newKVM(t)
	m.Update(R('G'))
	m.Update(R('e'))
	if !m.Done() || m.Result().Kind != ResBoot || m.Result().Boot.Image != "win11" || !m.Result().Boot.Ephemeral {
		t.Fatalf("%+v", m.Result())
	}
	m, _ = newKVM(t)
	m.Update(R('G'))
	m.Update(R('o')) // snapshot tree -> base read-only via the menu
	if m.Screen != ScrDetail {
		t.Fatal("tree")
	}
	m.Update(R('g')) // base row
	m.Update(R('m'))
	mustHave(t, m, "Boot base read-only (ephemeral)")
	if strings.Contains(screen(m), "busybox") {
		t.Fatal("no busybox for a VM")
	}
	m.Update(R('2'))
	if !m.Done() || m.Result().Boot.Snapshot != "base" || !m.Result().Boot.Ephemeral {
		t.Fatalf("%+v", m.Result())
	}
}

func TestKVMImageMenuHasKVMNoBusybox(t *testing.T) {
	m, _ := newKVM(t)
	m.Update(R('G'))
	m.Update(R('m'))
	s := screen(m)
	if !strings.Contains(s, "KVM screen") || strings.Contains(s, "busybox") {
		t.Fatalf("menu:\n%s", s)
	}
	m.Update(R('5'))
	if m.Screen != ScrKVM {
		t.Fatal("menu 5 opens KVM")
	}
}

func TestKVMScreenAddonMissingAndAttached(t *testing.T) {
	m, f := newKVM(t)
	f.st.Addon = AddonInfo{State: "detached"}
	m.Update(R('G'))
	m.Update(R('K'))
	mustHave(t, m, "kvm.sqfs not found", "WARN  ovmf", "Resource plan: win11", "vCPUs:    6", "memory:   8192 MiB", "governor: unchanged", "note:", "vfio    unavailable", "local")
	m.Update(R('a'))
	if m.dlg != nil || len(f.addon) != 0 {
		t.Fatal("attach without file must be refused")
	}
	f.st.Addon = AddonInfo{State: "detached", File: "/x/kvm.sqfs", Size: "310.0 MiB"}
	m.Update(R('r'))
	m.Update(R('a'))
	mustHave(t, m, "Attach")
	m.Update(R('y'))
	waitOp(t, m)
	if len(f.addon) != 1 || !f.addon[0] {
		t.Fatalf("addon calls %v", f.addon)
	}
	m.Update(N("enter")) // dismiss op
	mustHave(t, m, "attached", "310.0 MiB")
	m.Update(R('a'))
	mustHave(t, m, "Detach")
	m.Update(N("esc"))
	if len(f.addon) != 1 {
		t.Fatal("cancel must not detach")
	}
}

func TestKVMScreenVFIOAndNoImage(t *testing.T) {
	m, f := newKVM(t)
	f.plan.Display = "vfio"
	m.Update(R('G'))
	m.Update(R('K'))
	mustHave(t, m, "vfio (selected, but not implemented")
	m.Update(N("esc"))
	if m.Screen != ScrImages {
		t.Fatal("esc back")
	}
}

func TestPortsScreenStates(t *testing.T) {
	m, f := newKVM(t)
	m.Update(R('G'))
	m.Update(R('K'))
	m.Update(R('p'))
	mustHave(t, m, "USB forwarding is active only while a VM runs", "1-1", "HS+SS", "USB Stick (boot)", "excluded", "empty", "machine id: MID-1")
	// empty
	f.ports = PortsView{MachineID: "MID-1", Policy: "all"}
	m.Update(R('r'))
	mustHave(t, m, "No USB ports found")
	// hub + composite child + overflow + table policy
	f.ports = PortsView{MachineID: "MID-1", Policy: "table", Rows: []PortRow{
		{ID: "1-3", Paths: []string{"1-3", "2-3"}, Pair: "heuristic", Unverified: true, Device: "USB Hub", State: "excluded", Reason: "hub"},
		{ID: "1-3.1", Depth: 1, Paths: []string{"1-3.1"}, Pair: "none", Device: "Webcam+Mic composite", State: "connected", AllFwd: true, InTable: true, TableFwd: true},
		{ID: "1-4", Paths: []string{"1-4", "2-4"}, Pair: "peer", Device: "Disk", State: "overflow", AllFwd: true},
		{ID: "1-5", Paths: []string{"1-5"}, Device: "Key", State: "optout", OptOut: true, InTable: true},
	}}
	m.Update(R('r'))
	mustHave(t, m, "HS+SS?", "USB Hub (hub)", " 1-3.1", "Webcam+Mic composite", "overflow", "opt-out", "Policy (this machine): table")
}

func TestPortsAssignWizardHappyPath(t *testing.T) {
	m, f := newKVM(t)
	f.ports.Policy = "table" // the assign wizard is table-policy only
	m.Update(R('K'))
	m.Update(R('p'))
	m.Update(R('a'))
	mustHave(t, m, "Plug a device")
	f.found <- PortFound{Connector: "1-6", Paths: []string{"1-6", "2-6"}, Pair: "peer", Device: "Gadget", VIDPID: "1234:abcd"}
	m.Tick()
	mustHave(t, m, "Detected: Gadget 1234:abcd", "1-6", "2-6", "Name this port")
	for i := 0; i < 5; i++ {
		m.Update(N("bs"))
	}
	keys(m, "front\n")
	if len(f.saved) != 1 {
		t.Fatalf("saved %v", f.saved)
	}
	e := f.saved[0][0]
	if e.Name != "front" || e.GuestSlot != 1 || strings.Join(e.HostPorts, ",") != "1-6,2-6" || e.OptOut {
		t.Fatalf("%+v", e)
	}
	mustHave(t, m, "Saved port \"front\" (slot 1)")
}

func TestPortsAssignWizardCancel(t *testing.T) {
	m, f := newKVM(t)
	f.ports.Policy = "table" // the assign wizard is table-policy only
	m.Update(R('K'))
	m.Update(R('p'))
	m.Update(R('a'))
	m.Update(N("esc"))
	if m.learn != nil || m.dlg != nil || len(f.saved) != 0 {
		t.Fatal("cancel must stop learning and save nothing")
	}
	// cancel at the name form
	m.Update(R('a'))
	f.found <- PortFound{Paths: []string{"1-6"}, Device: "G"}
	m.Tick()
	m.Update(N("esc"))
	if len(f.saved) != 0 || m.dlg != nil {
		t.Fatal("form cancel saves nothing")
	}
}

func TestPortsNoMachineIDAndOptout(t *testing.T) {
	m, f := newKVM(t)
	f.ports.MachineID = ""
	m.Update(R('K'))
	m.Update(R('p'))
	m.Update(R('a'))
	if m.learn != nil || len(f.saved) != 0 {
		t.Fatal("no wizard without machine id")
	}
	f.ports.MachineID = "MID-1"
	m.Update(R('r'))
	// under policy "all" (the newKVM default) `o` toggles the exclude list, not a table
	m.Update(R('j')) // row 1-2 (empty)
	m.Update(R('o'))
	if len(f.saved) != 1 || !containsStr(f.savedEx[0], "1-2") {
		t.Fatalf("%v %v", f.saved, f.savedEx)
	}
	// x removes from the exclude list
	m.Update(R('x'))
	m.Update(R('y'))
	if len(f.saved) != 2 || len(f.savedEx[1]) != 0 {
		t.Fatalf("%v %v", f.saved, f.savedEx)
	}
	// attached forwarding row: opting out asks first (stops forwarding)
	f.ports.Rows = []PortRow{
		{ID: "1-1", Paths: []string{"1-1", "2-1"}, Device: "USB Stick", State: "connected", AllFwd: true},
	}
	m.Update(R('r'))
	m.Update(R('o')) // m.psel resets to 0 on reload
	if len(f.saved) != 2 {
		t.Fatalf("confirm must be shown before saving: %v", f.saved)
	}
	m.Update(R('y'))
	if len(f.saved) != 3 || !containsStr(f.savedEx[2], "1-1") {
		t.Fatalf("%v %v", f.saved, f.savedEx)
	}
}

func containsStr(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func TestPortsErrorAndNotice(t *testing.T) {
	m, f := newKVM(t)
	f.portErr = errors.New("devd ports: boom")
	m.Update(R('K'))
	m.Update(R('p'))
	mustHave(t, m, "boom")
	m2, _ := newKVM(t)
	m2.Notice("kvm-vm win11 stopped.", false)
	mustHave(t, m2, "kvm-vm win11 stopped.")
}

func TestKVMScreen80x24(t *testing.T) {
	m, _ := newKVM(t)
	m.Update(R('G'))
	m.Update(R('K'))
	for _, l := range m.View().Lines() {
		if len([]rune(l)) > 80 {
			t.Fatalf("line too wide: %q", l)
		}
	}
	_ = time.Now
}
