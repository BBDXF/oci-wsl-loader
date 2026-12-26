package main

import (
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"
)

func TestKnownInstances(t *testing.T) {
	root, ir := t.TempDir(), t.TempDir()
	os.MkdirAll(filepath.Join(ir, "alpine"), 0o755)
	for _, d := range []string{"alpine", "alpine-1", "alpine-3", "alpine-web", "alpine-02", "alpine-9"} {
		os.MkdirAll(filepath.Join(root, d), 0o755)
		if d != "alpine-9" { // no tree.json: not an instance
			os.WriteFile(filepath.Join(root, d, "tree.json"), []byte("{}"), 0o644)
		}
	}
	got := (&realSvc{snapRoot: root, imagesRoot: ir}).KnownInstances("alpine")
	sort.Strings(got)
	// numbered and custom-named suffixes, lowest-free friendly; "alpine" itself
	// (the default instance) and "alpine-9" (no tree.json) are not listed.
	if !reflect.DeepEqual(got, []string{"02", "1", "3", "web"}) {
		t.Fatalf("%v", got)
	}
	// a name that is itself a base image belongs to that image, not to alpine
	os.MkdirAll(filepath.Join(ir, "alpine-web"), 0o755)
	got = (&realSvc{snapRoot: root, imagesRoot: ir}).KnownInstances("alpine")
	sort.Strings(got)
	if !reflect.DeepEqual(got, []string{"02", "1", "3"}) {
		t.Fatalf("with alpine-web as an image: %v", got)
	}
}
