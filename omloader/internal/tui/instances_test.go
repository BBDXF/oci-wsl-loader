package tui

import "testing"

type instFake struct {
	*cleanFake
	rows map[string][]InstanceRow
}

func (f *instFake) Instances(image string) []InstanceRow { return f.rows[image] }

func newInstModel(t *testing.T) (*Model, *instFake) {
	t.Helper()
	f := &instFake{cleanFake: &cleanFake{fakeSvc: newFake()}, rows: map[string][]InstanceRow{
		"alpine": {{Index: 1, Size: 5 << 20, Snaps: 2}, {Index: 2, Running: true, Size: 1 << 20}},
	}}
	m := New(f, Theme{ASCII: true})
	m.Init()
	return m, f
}

func TestInstanceRowsUnderImage(t *testing.T) {
	m, _ := newInstModel(t)
	mustHave(t, m, "#1", "stopped", "#2", "running")
	if m.isub != 0 || m.isel != 0 {
		t.Fatalf("starts on the image: %d/%d", m.isel, m.isub)
	}
	m.Update(N("down"))
	if m.isel != 0 || m.isub != 1 {
		t.Fatalf("down enters the instance rows: %d/%d", m.isel, m.isub)
	}
	mustHave(t, m, "Enter:boot/attach", "d:delete")
	m.Update(N("down"))
	m.Update(N("down")) // next image
	if m.isel != 1 || m.isub != 0 {
		t.Fatalf("%d/%d", m.isel, m.isub)
	}
	m.Update(N("up"))
	if m.isel != 0 || m.isub != 2 {
		t.Fatalf("%d/%d", m.isel, m.isub)
	}
}

func TestInstanceRowActions(t *testing.T) {
	m, f := newInstModel(t)
	m.Update(N("down"))
	m.Update(N("enter")) // stopped instance 1: boots it (durable, index 1)
	if b := m.Result().Boot; m.Result().Kind != ResBoot || b.Image != "alpine" || b.Index != 1 || b.Ephemeral {
		t.Fatalf("%+v", m.Result())
	}
	m, f = newInstModel(t)
	m.Update(N("down"))
	m.Update(N("down"))
	m.Update(N("enter")) // running instance 2: attach
	if b := m.Result().Boot; m.Result().Kind != ResAttach || b.Index != 2 {
		t.Fatalf("%+v", m.Result())
	}
	m, f = newInstModel(t)
	m.Update(N("down"))
	m.Update(N("down"))
	m.Update(R('d')) // running: refused
	mustHave(t, m, "running")
	if len(f.removed) != 0 {
		t.Fatal("running instance deleted")
	}
	m, f = newInstModel(t)
	m.Update(N("down"))
	m.Update(R('d'))
	mustHave(t, m, "Delete instance alpine-1", "permanently")
	m.Update(N("enter"))
	if len(f.removed) != 1 || f.removed[0] != "instance:alpine-1" {
		t.Fatalf("%v", f.removed)
	}
	m, _ = newInstModel(t)
	m.Update(N("down"))
	m.Update(R('n')) // new instance: next free index (3)
	if b := m.Result().Boot; b.Index != 3 || b.Ephemeral {
		t.Fatalf("%+v", m.Result())
	}
}
