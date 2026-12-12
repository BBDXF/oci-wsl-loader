package snapmgr

import "testing"

func TestSpaceWarning(t *testing.T) {
	mk := func(total, free uint64) StatfsFunc {
		return func(string) (uint64, uint64, error) { return total, free, nil }
	}
	if SpaceWarning("/", mk(100<<30, 50<<30)) != "" {
		t.Fatal("fine")
	}
	if SpaceWarning("/", mk(100<<30, 512<<20)) == "" || SpaceWarning("/", mk(1000<<30, 20<<30)) == "" {
		t.Fatal("want warning")
	}
}
