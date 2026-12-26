package tui

import "testing"

type instFake struct {
	*cleanFake
	rows  map[string][]InstanceRow
	extra []ImageInfo // extra base images (collision tests)
}

func (f *instFake) Instances(image string) []InstanceRow { return f.rows[image] }

func (f *instFake) Images() ([]ImageInfo, error) {
	imgs, err := f.fakeSvc.Images()
	if err != nil {
		return nil, err
	}
	return append(imgs, f.extra...), nil
}

func newInstModel(t *testing.T) (*Model, *instFake) {
	t.Helper()
	f := &instFake{cleanFake: &cleanFake{fakeSvc: newFake()}, rows: map[string][]InstanceRow{
		"alpine": {{Suffix: "", Exists: true, Size: 9 << 20, Snaps: 1}, {Suffix: "1", Exists: true, Size: 5 << 20, Snaps: 2}, {Suffix: "2", Exists: true, Running: true, Size: 1 << 20}},
		"deb":    {{Suffix: ""}},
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
	m.Update(N("enter")) // base row of alpine: the new-instance form; #0..#2 are used -> #3
	m.Update(N("enter")) // empty name = next free number
	if b := m.Result().Boot; m.Result().Kind != ResBoot || b.Image != "alpine" || b.Suffix != "3" || b.Ephemeral {
		t.Fatalf("%+v", m.Result())
	}
	m, _ = newInstModel(t)
	down(m, 4) // deb base row: nothing started yet -> its first instance is #0
	m.Update(N("enter"))
	m.Update(N("enter"))
	if b := m.Result().Boot; b.Image != "deb" || b.Suffix != "" {
		t.Fatalf("%+v", b)
	}
}

func TestInstanceRowActions(t *testing.T) {
	m, _ := newInstModel(t)
	down(m, 2)
	m.Update(N("enter")) // stopped instance #1: boots it (durable)
	if b := m.Result().Boot; m.Result().Kind != ResBoot || b.Image != "alpine" || b.Suffix != "1" || b.Ephemeral {
		t.Fatalf("%+v", m.Result())
	}
	m, _ = newInstModel(t)
	down(m, 1)
	m.Update(N("enter")) // #0 stopped: continues the default instance
	if b := m.Result().Boot; b.Suffix != "" {
		t.Fatalf("%+v", b)
	}
	m, _ = newInstModel(t)
	down(m, 3)
	m.Update(N("enter")) // running instance #2: attach
	if b := m.Result().Boot; m.Result().Kind != ResAttach || b.Suffix != "2" {
		t.Fatalf("%+v", b)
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
	m.Update(R('n')) // new instance from an instance row: the form; empty = next free suffix
	m.Update(N("enter"))
	if b := m.Result().Boot; b.Suffix != "3" || b.Ephemeral {
		t.Fatalf("%+v", b)
	}
}

func TestNewInstanceNamed(t *testing.T) {
	m, _ := newInstModel(t)
	m.Update(R('n')) // base row of alpine: the new-instance form
	mustHave(t, m, "New instance", "next free number")
	for _, r := range "dev" {
		m.Update(R(r))
	}
	m.Update(N("enter"))
	if b := m.Result().Boot; m.Result().Kind != ResBoot || b.Image != "alpine" || b.Suffix != "dev" {
		t.Fatalf("%+v", b)
	}
	// a name that is already taken is refused
	m, _ = newInstModel(t)
	m.Update(R('n'))
	m.Update(R('1'))
	m.Update(N("enter"))
	mustHave(t, m, "already exists")
	if m.Done() {
		t.Fatal("taken-name instance booted")
	}
	// a name whose key is an existing base image name is refused
	f := &instFake{cleanFake: &cleanFake{fakeSvc: newFake()}, extra: []ImageInfo{{Name: "alpine-web"}}}
	f.rows = map[string][]InstanceRow{"alpine": {{Suffix: "", Exists: true}}}
	m = New(f, Theme{ASCII: true})
	m.Init()
	m.Update(R('n'))
	for _, r := range "web" {
		m.Update(R(r))
	}
	m.Update(N("enter"))
	mustHave(t, m, "base image")
	if m.Done() {
		t.Fatal("colliding instance booted")
	}
}
