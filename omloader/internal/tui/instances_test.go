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
		"alpine": {{Index: 0, Exists: true, Size: 9 << 20, Snaps: 1}, {Index: 1, Exists: true, Size: 5 << 20, Snaps: 2}, {Index: 2, Exists: true, Running: true, Size: 1 << 20}},
		"deb":    {{Index: 0}},
	}}
	m := New(f, Theme{ASCII: true})
	m.Init()
	return m, f
}

func down(m *Model, n int) {
	for i := 0; i < n; i++ {
		m.Update(N("down"))
	}
}

func TestInstanceRowsUnderImage(t *testing.T) {
	m, _ := newInstModel(t)
	mustHave(t, m, "#0", "#1", "stopped", "#2", "running", "not started")
	if m.isub != 0 || m.isel != 0 {
		t.Fatalf("starts on the base image row: %d/%d", m.isel, m.isub)
	}
	mustHave(t, m, "Enter/n:new instance")
	down(m, 1)
	if m.isel != 0 || m.isub != 1 {
		t.Fatalf("down enters the instance rows (#0 first): %d/%d", m.isel, m.isub)
	}
	mustHave(t, m, "Enter:boot/attach", "d:delete")
	down(m, 3) // #1, #2, next base image
	if m.isel != 1 || m.isub != 0 {
		t.Fatalf("%d/%d", m.isel, m.isub)
	}
	m.Update(N("up"))
	if m.isel != 0 || m.isub != 3 {
		t.Fatalf("%d/%d", m.isel, m.isub)
	}
}

func TestBaseRowCreatesInstances(t *testing.T) {
	m, _ := newInstModel(t)
	m.Update(N("enter")) // base row of alpine: #0..#2 are used -> #3
	if b := m.Result().Boot; m.Result().Kind != ResBoot || b.Image != "alpine" || b.Index != 3 || b.Ephemeral {
		t.Fatalf("%+v", m.Result())
	}
	m, _ = newInstModel(t)
	down(m, 4) // deb base row: nothing started yet -> its first instance is #0
	m.Update(N("enter"))
	if b := m.Result().Boot; b.Image != "deb" || b.Index != 0 {
		t.Fatalf("%+v", m.Result())
	}
}

func TestInstanceRowActions(t *testing.T) {
	m, _ := newInstModel(t)
	down(m, 2)
	m.Update(N("enter")) // stopped instance #1: boots it (durable, index 1)
	if b := m.Result().Boot; m.Result().Kind != ResBoot || b.Image != "alpine" || b.Index != 1 || b.Ephemeral {
		t.Fatalf("%+v", m.Result())
	}
	m, _ = newInstModel(t)
	down(m, 1)
	m.Update(N("enter")) // #0 stopped: continues the first instance (index 0)
	if b := m.Result().Boot; m.Result().Kind != ResBoot || b.Index != 0 {
		t.Fatalf("%+v", m.Result())
	}
	m, _ = newInstModel(t)
	down(m, 3)
	m.Update(N("enter")) // running instance #2: attach
	if b := m.Result().Boot; m.Result().Kind != ResAttach || b.Index != 2 {
		t.Fatalf("%+v", m.Result())
	}
	m, f := newInstModel(t)
	down(m, 3)
	m.Update(R('d')) // running: refused
	mustHave(t, m, "running")
	if len(f.removed) != 0 {
		t.Fatal("running instance deleted")
	}
	m, f = newInstModel(t)
	down(m, 2)
	m.Update(R('d'))
	mustHave(t, m, "Delete instance alpine-1", "permanently")
	m.Update(N("enter"))
	if len(f.removed) != 1 || f.removed[0] != "instance:alpine-1" {
		t.Fatalf("%v", f.removed)
	}
	m, f = newInstModel(t)
	down(m, 1)
	m.Update(R('d')) // #0 of alpine: key is the image name; the base image is untouched
	m.Update(N("enter"))
	if len(f.removed) != 1 || f.removed[0] != "instance:alpine" {
		t.Fatalf("%v", f.removed)
	}
	m, f = newInstModel(t)
	down(m, 5) // deb #0, not started: nothing to delete
	m.Update(R('d'))
	mustHave(t, m, "not been started")
	if len(f.removed) != 0 {
		t.Fatal("deleted a never-started instance")
	}
	m, _ = newInstModel(t)
	down(m, 2)
	m.Update(R('n')) // new instance from an instance row: next free index
	if b := m.Result().Boot; b.Index != 3 || b.Ephemeral {
		t.Fatalf("%+v", m.Result())
	}
}
