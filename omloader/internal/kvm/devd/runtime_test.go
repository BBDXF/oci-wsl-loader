package devd

import (
	"bufio"
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"omloader/internal/kvm/devd/sysfstest"
	"omloader/internal/kvm/devdcfg"
)

// fakeQMP serves the QMP protocol on one end of a pipe and records every request line.
func fakeQMP(t *testing.T, replies map[string]string) (*Client, *[]string) {
	cl, sv := net.Pipe()
	var got []string
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer sv.Close()
		sv.Write([]byte(`{"QMP":{"version":{"qemu":{"major":9}},"capabilities":[]}}` + "\n"))
		r := bufio.NewReader(sv)
		for {
			l, err := r.ReadString('\n')
			if err != nil {
				return
			}
			l = strings.TrimSpace(l)
			got = append(got, l)
			rep := `{"return":{}}`
			for k, v := range replies {
				if strings.Contains(l, k) {
					rep = v
				}
			}
			if strings.Contains(l, `"device_del"`) {
				sv.Write([]byte(`{"event":"DEVICE_DELETED","data":{"device":"omh-1-6.3"},"timestamp":{}}` + "\n"))
			}
			sv.Write([]byte(rep + "\n"))
		}
	}()
	c, err := NewClient(cl)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close(); <-done })
	return c, &got
}

func TestQMPGolden(t *testing.T) {
	c, got := fakeQMP(t, map[string]string{
		"human-monitor-command": `{"return":"Dev 0, Port 1, Speed 480 Mb/s, Product InduKey\r\n  Device 0.2, Port 3, Speed 480 Mb/s, Product InduKey, ID: omh-1-6.1\r\n"}`,
		"object-del":            `{"error":{"class":"GenericError","desc":"not found"}}`,
	})
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(DeviceAdd(c, "omxhci", "1-6.1", 3))
	must(DeviceDel(c, "1-6.3"))
	if !c.WaitDeleted("omh-1-6.3", time.Second) {
		t.Fatal("DEVICE_DELETED not seen")
	}
	must(ObjectAddEvdev(c, "omev-event4", "/dev/input/event4"))
	var qe *QMPError
	if err := ObjectDel(c, "x"); !errors.As(err, &qe) || qe.Desc != "not found" {
		t.Fatalf("error reply: %v", err)
	}
	info, err := InfoUSB(c)
	must(err)
	if len(info) != 1 || info[0].ID != "omh-1-6.1" || info[0].Port != "3" || info[0].Speed != "480 Mb/s" {
		t.Fatalf("info usb: %+v", info)
	}
	want := []string{
		`{"execute":"qmp_capabilities"}`,
		`{"arguments":{"bus":"omxhci.0","driver":"usb-host","hostbus":1,"hostport":"6.1","id":"omh-1-6.1","port":"3"},"execute":"device_add"}`,
		`{"arguments":{"id":"omh-1-6.3"},"execute":"device_del"}`,
		`{"arguments":{"evdev":"/dev/input/event4","grab_all":true,"id":"omev-event4","qom-type":"input-linux","repeat":true},"execute":"object-add"}`,
		`{"arguments":{"id":"x"},"execute":"object-del"}`,
		`{"arguments":{"command-line":"info usb"},"execute":"human-monitor-command"}`,
	}
	if strings.Join(*got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("wire:\n%s\nwant:\n%s", strings.Join(*got, "\n"), strings.Join(want, "\n"))
	}
}

func TestParseUevent(t *testing.T) {
	raw := "add@/devices/pci0000:00/0000:00:14.0/usb1/1-6/1-6.1\x00ACTION=add\x00DEVPATH=/devices/pci0000:00/0000:00:14.0/usb1/1-6/1-6.1\x00SUBSYSTEM=usb\x00DEVTYPE=usb_device\x00SEQNUM=9\x00"
	u, ok := ParseUevent([]byte(raw))
	if !ok || u.Action != "add" || u.Subsystem != "usb" || u.DevType != "usb_device" || !u.Relevant() {
		t.Fatalf("%+v", u)
	}
	if _, ok := ParseUevent([]byte("libudev\x00\xfe\xed\xca\xfe")); ok {
		t.Fatal("udev-framed packet must be ignored")
	}
	if u, _ := ParseUevent([]byte("add@/x\x00ACTION=add\x00SUBSYSTEM=net\x00")); u.Relevant() {
		t.Fatal("net is irrelevant")
	}
}

func TestDebounce(t *testing.T) {
	d := &Debouncer{Quiet: 300 * time.Millisecond}
	t0 := time.Unix(0, 0)
	if d.Due(t0) {
		t.Fatal("nothing pending")
	}
	d.Event(t0)
	d.Event(t0.Add(200 * time.Millisecond)) // burst extends the window
	if d.Due(t0.Add(400 * time.Millisecond)) {
		t.Fatal("still inside quiet period")
	}
	if !d.Due(t0.Add(500*time.Millisecond)) || d.Due(t0.Add(time.Second)) {
		t.Fatal("exactly one rescan after quiet")
	}
}

func TestHotkey(t *testing.T) {
	c, err := ParseCombo("ctrl+alt+shift+f12")
	if err != nil || c.Key != 88 || len(c.Mods) != 3 {
		t.Fatalf("%+v %v", c, err)
	}
	if _, err := ParseCombo("ctrl+bogus"); err == nil {
		t.Fatal("bad key accepted")
	}
	tr := NewComboTracker(c)
	for _, k := range []int{29, 56} {
		tr.Feed(k, 1)
	}
	if tr.Feed(88, 1) {
		t.Fatal("shift missing")
	}
	tr.Feed(88, 0)
	tr.Feed(42, 1)
	if !tr.Feed(88, 1) {
		t.Fatal("combo not fired")
	}
	if tr.Feed(88, 2) {
		t.Fatal("repeat must not re-fire")
	}
	if !CapBit("ffffffff fffffffe", 1) || CapBit("ffffffff fffffffe", 0) || !CapBit("1 0", 64) || CapBit("1 0", 65) {
		t.Fatal("CapBit")
	}
}

func engineFor(t *testing.T, mut func(*devdcfg.Config)) (*Engine, *sysfstest.Tree, *Recorder) {
	root := t.TempDir()
	tr := sysfstest.Reference(root)
	cfg := cfgFor(mut)
	return NewEngine(cfg, root), tr, &Recorder{}
}

func countCmds(r *Recorder, sub string) int {
	n := 0
	for _, c := range r.Cmds {
		if strings.Contains(c, sub) {
			n++
		}
	}
	return n
}

func TestEngineInitialAndHotplug(t *testing.T) {
	e, tr, q := engineFor(t, nil)
	now := time.Unix(1000, 0)
	plan, _, err := e.Pass(q, now)
	if err != nil {
		t.Fatal(err)
	}
	// placeholders only for forwardable paths: not boot (1-4/2-9), not hubs (1-6/2-8), not HID(window) 1-6.1/1-6.2, not mounted 1-10/2-10
	for _, bad := range []string{`"hostport":"4"`, `"hostport":"6"`, `"hostport":"6.1"`, `"hostport":"6.2"`, `"hostport":"10"`} {
		if countCmds(q, bad) != 0 {
			t.Errorf("must not create placeholder %s:\n%s", bad, strings.Join(q.Cmds, "\n"))
		}
	}
	// present devices have priority for the 15 bus ports (a paired empty connector costs two ports)
	if countCmds(q, `"id":"omh-1-3"`) != 1 || countCmds(q, `"id":"omh-1-7"`) != 1 || countCmds(q, `"id":"omh-1-6.3"`) != 1 {
		t.Errorf("expected placeholders for 1-3, 1-7, 1-6.3:\n%s", strings.Join(q.Cmds, "\n"))
	}
	if port(plan, "1-3").State != StateConnected {
		t.Fatalf("1-3 %+v", port(plan, "1-3"))
	}
	n0 := len(q.Cmds)

	// unplug+replug on the same port within 3 s (HS<->SS switch): no QMP churn at all
	tr.Remove("1-3")
	if _, _, err := e.Pass(q, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	tr.Device("1-3", sysfstest.Dev{VID: "1234", PID: "0001", Product: "Gadget", Speed: "480"})
	if _, _, err := e.Pass(q, now.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	if len(q.Cmds) != n0 {
		t.Fatalf("churn on replug: %v", q.Cmds[n0:])
	}

	// a hub plugged in later: itself not forwarded, its ports get placeholders
	tr.Device("1-5", sysfstest.Dev{VID: "05e3", PID: "0608", Product: "Hub", Speed: "480", Hub: 3})
	if _, _, err := e.Pass(q, now.Add(5*time.Second)); err != nil {
		t.Fatal(err)
	}
	if countCmds(q, `"id":"omh-1-5.1"`) != 1 || countCmds(q, `"id":"omh-1-5.2"`) != 1 {
		t.Fatalf("hub children:\n%s", strings.Join(q.Cmds[n0:], "\n"))
	}
	// the hub's own path (placeholder existed while empty) is removed again
	if countCmds(q, `"device_del"`) < 1 || !strings.Contains(strings.Join(q.Cmds[n0:], "\n"), `"id":"omh-1-5"`) {
		t.Fatalf("placeholder on the hub path must be deleted:\n%s", strings.Join(q.Cmds[n0:], "\n"))
	}
}

func TestEngineHIDHotplugRemovesPlaceholder(t *testing.T) {
	e, tr, q := engineFor(t, nil)
	now := time.Unix(0, 0)
	e.Pass(q, now)
	// a pure-HID mouse appears on empty port 1-2: window mode -> keep on host -> placeholder must go
	tr.Device("1-2", sysfstest.Dev{VID: "046d", PID: "c077", Product: "Mouse", Speed: "12", Ifaces: []string{"03"}, Evdev: []string{"event9"}})
	n := len(q.Cmds)
	e.Pass(q, now.Add(time.Second))
	if !strings.Contains(strings.Join(q.Cmds[n:], "\n"), `"id":"omh-1-2"`) || countCmds(q, "device_del") == 0 {
		t.Fatalf("expected device_del omh-1-2: %v", q.Cmds[n:])
	}
}

func TestEngineEvdev(t *testing.T) {
	e, _, q := engineFor(t, func(c *devdcfg.Config) { c.HID.Mode = "evdev" })
	e.Pass(q, time.Unix(0, 0))
	for _, id := range []string{"omev-event4", "omev-event5", "omev-event6", "omev-event7"} {
		if countCmds(q, `"id":"`+id+`"`) != 1 {
			t.Errorf("object-add %s missing:\n%s", id, strings.Join(q.Cmds, "\n"))
		}
	}
	if countCmds(q, `"grab_all":true`) != 4 {
		t.Error("grab_all")
	}
}

func TestEngineOverflowPriority(t *testing.T) {
	e, tr, q := engineFor(t, func(c *devdcfg.Config) { c.XHCI.P2, c.XHCI.P3 = 6, 6 })
	t0 := time.Unix(0, 0)
	e.Pass(q, t0)
	if e.Alloc.Used() != 4 {
		t.Fatalf("used %d", e.Alloc.Used())
	}
	for _, p := range []string{"1-3", "1-7"} { // present devices first
		if _, ok := e.Alloc.Assigned[p]; !ok {
			t.Errorf("present device on %s has no placeholder", p)
		}
	}
	tr.Device("1-9", sysfstest.Dev{VID: "aaaa", PID: "0001", Product: "Late", Speed: "480"})
	plan, pending, _ := e.Pass(q, t0.Add(time.Second))
	if port(plan, "1-9").State != StateOverflow || !pending {
		t.Fatalf("expected overflow within hold delay: %+v", port(plan, "1-9"))
	}
	plan, _, _ = e.Pass(q, t0.Add(HoldDelay+time.Second))
	if port(plan, "1-9").State != StateConnected {
		t.Fatalf("idle port reclaimed after hold delay: %+v", port(plan, "1-9"))
	}
	if _, ok := e.Alloc.Assigned["1-9"]; !ok {
		t.Fatal("1-9 has no placeholder")
	}
}

// ---- invariant: no USB forwarding without a live VM ----

func TestRunRefusesWithoutVM(t *testing.T) {
	root := t.TempDir()
	sysfstest.Reference(root)
	run := t.TempDir()
	cfg := cfgFor(func(c *devdcfg.Config) { c.QMP = filepath.Join(run, "qmp.sock") })
	before := snapshotTree(t, root)
	dialed := false
	err := Run(context.Background(), Options{Cfg: cfg, Root: root, RunDir: run,
		Dial: func() (QMP, error) { dialed = true; return &Recorder{}, nil }})
	if !errors.Is(err, ErrNoVM) {
		t.Fatalf("want ErrNoVM, got %v", err)
	}
	if dialed {
		t.Fatal("must not talk to QMP")
	}
	if after := snapshotTree(t, root); after != before {
		t.Fatal("sysfs fixture was modified")
	}
	if ents, _ := os.ReadDir(run); len(ents) != 0 {
		t.Fatalf("no files may be created without a VM: %v", ents)
	}
	// a stale socket file (QEMU died) is not a VM either
	os.WriteFile(cfg.QMP, nil, 0o644)
	if err := Run(context.Background(), Options{Cfg: cfg, Root: root, RunDir: run}); !errors.Is(err, ErrNoVM) {
		t.Fatalf("stale file: %v", err)
	}
}

func snapshotTree(t *testing.T, root string) string {
	var b strings.Builder
	filepath.Walk(root, func(p string, fi os.FileInfo, err error) error {
		if err == nil {
			b.WriteString(p + fi.ModTime().String() + "\n")
		}
		return nil
	})
	return b.String()
}

func TestSecondInstanceRefused(t *testing.T) {
	run := t.TempDir()
	un, err := Lock(run)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Lock(run); !errors.Is(err, ErrAlreadyRunning) {
		t.Fatalf("second lock: %v", err)
	}
	un()
	un2, err := Lock(run)
	if err != nil {
		t.Fatalf("lock after release: %v", err)
	}
	un2()
}

func TestRunLifecycleAndExitOnQEMUGone(t *testing.T) {
	root := t.TempDir()
	sysfstest.Reference(root)
	run := t.TempDir()
	cfg := cfgFor(func(c *devdcfg.Config) { c.QMP = filepath.Join(run, "qmp.sock") })
	alive := true
	rec := &Recorder{}
	uev := make(chan Uevent)
	done := make(chan error, 1)
	go func() {
		done <- Run(context.Background(), Options{Cfg: cfg, Root: root, RunDir: run, Uevents: uev, NoHotkey: true,
			Tick: 10 * time.Millisecond, Quiet: time.Millisecond,
			Dial:  func() (QMP, error) { return rec, nil },
			Alive: func() bool { return alive }})
	}()
	st := filepath.Join(run, StatusFile)
	deadline := time.Now().Add(3 * time.Second)
	for {
		if _, err := os.Stat(st); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("status file never written")
		}
		time.Sleep(5 * time.Millisecond)
	}
	s, err := ReadStatus(run)
	if err != nil || s.Version != StatusVer || s.Policy != "all" || s.XHCI.PortsTotal != 15 || len(s.Ports) == 0 {
		t.Fatalf("status %+v %v", s, err)
	}
	if _, err := os.Stat(filepath.Join(run, RestoreFile)); err != nil {
		t.Fatal("restore file must exist while running")
	}
	alive = false // QEMU gone
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("devd did not exit after QEMU went away")
	}
	if _, err := os.Stat(filepath.Join(run, RestoreFile)); !os.IsNotExist(err) {
		t.Fatal("restore file must be consumed on exit")
	}
	if _, err := os.Stat(st); !os.IsNotExist(err) {
		t.Fatal("status removed on exit")
	}
}

func TestRestoreReprobesAndIsIdempotent(t *testing.T) {
	root := t.TempDir()
	sysfstest.Reference(root)
	run := t.TempDir()
	// nothing recorded -> no-op, touches nothing
	var out strings.Builder
	if err := Restore(root, run, &out); err != nil || out.Len() != 0 {
		t.Fatalf("no-op restore: %v %q", err, out.String())
	}
	if _, err := os.Stat(filepath.Join(root, "sys/bus/usb/drivers_probe")); err == nil {
		t.Fatal("drivers_probe touched without a record")
	}
	// recorded: interfaces without a bound driver are re-probed (dead QMP socket = QEMU crashed)
	WriteJSON(filepath.Join(run, RestoreFile), restoreRecord{QMP: filepath.Join(run, "dead.sock"), Placeholder: []string{"1-7", "1-3"}})
	if err := Restore(root, run, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "reprobe 1-7:1.0") || !strings.Contains(out.String(), "reprobe 1-3:1.0") {
		t.Fatalf("reprobe: %q", out.String())
	}
	if _, err := os.Stat(filepath.Join(run, RestoreFile)); !os.IsNotExist(err) {
		t.Fatal("record not removed")
	}
	if err := Restore(root, run, &out); err != nil {
		t.Fatal("second restore must be a no-op")
	}
}
