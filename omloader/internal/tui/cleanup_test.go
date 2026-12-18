package tui

import "testing"

type cleanFake struct {
	*fakeSvc
	items   []CleanItem
	removed []string
	with    bool
}

func (c *cleanFake) CleanupList() ([]CleanItem, error) { return c.items, nil }
func (c *cleanFake) CleanupRemove(it CleanItem, with bool) error {
	c.removed, c.with = append(c.removed, it.Kind+":"+it.Name), with
	return nil
}

func newCleanModel(t *testing.T, items ...CleanItem) (*Model, *cleanFake) {
	t.Helper()
	f := &cleanFake{fakeSvc: newFake(), items: items}
	m := New(f, Theme{ASCII: true})
	m.Init()
	m.Update(R('3'))
	return m, f
}

func TestCleanupBrokenImageAndInstance(t *testing.T) {
	m, f := newCleanModel(t,
		CleanItem{Kind: "image", Name: "half", Size: 2 << 20, Problem: "no image.yaml (incomplete download?)"},
		CleanItem{Kind: "instance", Name: "alpine-1", Image: "alpine", Size: 1 << 20},
		CleanItem{Kind: "instance", Name: "alpine-2", Image: "alpine", Running: true})
	mustHave(t, m, "Cleanup", "images", "(1 broken)", "parallel instances", "download cache", "Press x")
	m.Update(R('x'))
	mustHave(t, m, "Cleanup", "half", "BROKEN", "alpine-1", "[running]")
	m.Update(N("enter")) // half
	mustHave(t, m, "Delete image half")
	m.Update(N("enter"))
	if len(f.removed) != 1 || f.removed[0] != "image:half" || f.with {
		t.Fatalf("removed %v with=%v", f.removed, f.with)
	}
	m.Update(R('x'))
	m.Update(N("down"))
	m.Update(N("down"))
	m.Update(N("enter")) // running one: refused, nothing removed
	mustHave(t, m, "running")
	if len(f.removed) != 1 {
		t.Fatalf("running removed: %v", f.removed)
	}
}

func TestCleanupImageWithDepsAsksForAll(t *testing.T) {
	m, f := newCleanModel(t, CleanItem{Kind: "image", Name: "alpine", Size: 3 << 20, Deps: []string{"alpine", "alpine-1"}})
	m.Update(R('x'))
	m.Update(N("enter"))
	mustHave(t, m, "AND its snapshots/instances")
	m.Update(N("enter"))
	mustHave(t, m, "alpine-1", "permanently")
	m.Update(N("enter"))
	if len(f.removed) != 1 || !f.with {
		t.Fatalf("removed %v with=%v", f.removed, f.with)
	}
}
