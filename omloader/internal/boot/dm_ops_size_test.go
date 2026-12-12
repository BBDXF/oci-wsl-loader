package boot

import (
	"testing"

	"omloader/internal/snapshot"
)

func TestOriginBytes(t *testing.T) {
	const G = int64(1) << 30
	for _, c := range []struct{ base, want, exp int64 }{
		{3 * G, 20 * G, 20 * G},
		{3*G + 12345, 20 * G, 20 * G},
		{30 * G, 20 * G, 30 * G},
		{3 * G, 0, 3 * G},
		{20 * G, 20 * G, 20 * G},
		{3 * G, 20*G + 1000, 20 * G},
	} {
		if got := OriginBytes(c.base, c.want); got != c.exp {
			t.Errorf("OriginBytes(%d,%d)=%d want %d", c.base, c.want, got, c.exp)
		}
	}
}

func TestChainOriginBytes(t *testing.T) {
	const G = int64(1) << 30
	tr := snapshot.New("i", "x")
	tr.Nodes["a"] = snapshot.Node{}
	tr.Nodes["b"] = snapshot.Node{OriginBytes: 20 * G}
	tr.Nodes["c"] = snapshot.Node{OriginBytes: 10 * G}
	if got := ChainOriginBytes(tr, []string{"a", "b", "c"}, 3*G, 0); got != 20*G {
		t.Errorf("recorded max: %d", got)
	}
	if got := ChainOriginBytes(tr, []string{"a"}, 3*G, 40*G); got != 40*G {
		t.Errorf("fallback: %d", got)
	}
	if got := ChainOriginBytes(tr, []string{"c"}, 30*G, 0); got != 30*G {
		t.Errorf("base larger: %d", got)
	}
}

func TestRecordOrigin(t *testing.T) {
	dir := t.TempDir()
	tr := snapshot.New("i", "x")
	tr.Nodes["n1"] = snapshot.Node{File: "n1.cow"}
	p := &Plan{Tree: tr, TreePath: dir + "/tree.json", GrowSectors: 40 << 20 >> 9, Layers: []Layer{{Node: "n1"}}}
	recordOrigin(p, true)
	if tr.Nodes["n1"].OriginBytes != 0 {
		t.Fatal("dry run wrote")
	}
	recordOrigin(p, false)
	l, err := snapshot.Load(p.TreePath)
	if err != nil || l.Nodes["n1"].OriginBytes != 40<<20 {
		t.Fatalf("not persisted: %v %+v", err, l)
	}
}
