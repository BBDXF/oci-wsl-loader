package main

import (
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"
)

func TestKnownInstances(t *testing.T) {
	root := t.TempDir()
	for _, d := range []string{"alpine", "alpine-1", "alpine-3", "alpine-x", "alpine-02", "alpine-9"} {
		os.MkdirAll(filepath.Join(root, d), 0o755)
		if d != "alpine-9" { // no tree.json: not an instance
			os.WriteFile(filepath.Join(root, d, "tree.json"), []byte("{}"), 0o644)
		}
	}
	got := (&realSvc{snapRoot: root}).KnownInstances("alpine")
	sort.Ints(got)
	if !reflect.DeepEqual(got, []int{1, 3}) {
		t.Fatalf("%v", got)
	}
}
