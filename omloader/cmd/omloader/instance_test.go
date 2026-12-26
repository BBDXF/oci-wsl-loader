package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// instanceCLI runs `omloader instance <args>` against the three temp roots.
func instanceCLI(t *testing.T, ir, sr, dr string, args ...string) (int, string, string) {
	t.Helper()
	var out, errw bytes.Buffer
	rc := runInstance(append(args, "--images-root", ir, "--snap-root", sr, "--data-root", dr), &out, &errw)
	return rc, out.String(), errw.String()
}

func TestInstanceCreateListRm(t *testing.T) {
	root := t.TempDir()
	ir, sr, dr := filepath.Join(root, "images"), filepath.Join(root, "snapshots"), filepath.Join(root, "data")
	mkf(t, filepath.Join(ir, "alpine", "image.yaml"), "type: lxd\n")
	mkf(t, filepath.Join(ir, "alpine-web", "image.yaml"), "type: lxd\n") // a base image that collides with an instance name

	// create with no name: the next free number (the default instance is free? no — the image
	// itself is instance 0, so the first created instance is alpine-1)
	if rc, out, _ := instanceCLI(t, ir, sr, dr, "create", "alpine"); rc != 0 || out != "created instance alpine-1\n" {
		t.Fatalf("create: rc=%d %q", rc, out)
	}
	// a custom name
	if rc, out, _ := instanceCLI(t, ir, sr, dr, "create", "alpine", "dev"); rc != 0 || out != "created instance alpine-dev\n" {
		t.Fatalf("create dev: rc=%d %q", rc, out)
	}
	// no name again: numbers skip the taken ones
	if rc, out, _ := instanceCLI(t, ir, sr, dr, "create", "alpine"); rc != 0 || out != "created instance alpine-2\n" {
		t.Fatalf("create 2: rc=%d %q", rc, out)
	}
	// the tree.json exists on disk
	if _, err := os.Stat(filepath.Join(sr, "alpine-dev", "tree.json")); err != nil {
		t.Fatalf("tree: %v", err)
	}
	// a name whose key is an existing base image is refused
	if rc, _, errw := instanceCLI(t, ir, sr, dr, "create", "alpine", "web"); rc != 1 || !strings.Contains(errw, "base image") {
		t.Fatalf("collision: rc=%d %q", rc, errw)
	}
	// an existing instance is refused
	if rc, _, errw := instanceCLI(t, ir, sr, dr, "create", "alpine", "dev"); rc != 1 || !strings.Contains(errw, "already exists") {
		t.Fatalf("exists: rc=%d %q", rc, errw)
	}
	// an invalid name
	if rc, _, errw := instanceCLI(t, ir, sr, dr, "create", "alpine", "my-box"); rc != 1 || !strings.Contains(errw, "letters and digits only") {
		t.Fatalf("invalid: rc=%d %q", rc, errw)
	}
	// no such image
	if rc, _, errw := instanceCLI(t, ir, sr, dr, "create", "ghost"); rc != 1 || !strings.Contains(errw, "no image ghost") {
		t.Fatalf("no image: rc=%d %q", rc, errw)
	}

	// list (and the ls alias): every instance key with state and size
	rc, out, _ := instanceCLI(t, ir, sr, dr, "list")
	if rc != 0 {
		t.Fatalf("list: rc=%d", rc)
	}
	for _, want := range []string{"alpine-1", "alpine-dev", "alpine-2"} {
		if !strings.Contains(out, want) {
			t.Fatalf("list missing %s:\n%s", want, out)
		}
	}
	// --image filters
	if rc, out, _ := instanceCLI(t, ir, sr, dr, "list", "--image", "alpine-web"); rc != 0 || strings.Contains(out, "alpine-") {
		t.Fatalf("filter: rc=%d %q", rc, out)
	}

	// rm with data volumes
	mkf(t, filepath.Join(dr, "alpine-dev", "v", "f"), "d")
	if rc, out, _ := instanceCLI(t, ir, sr, dr, "rm", "alpine", "dev", "--with-data"); rc != 0 || out != "removed instance alpine-dev\n" {
		t.Fatalf("rm: rc=%d %q", rc, out)
	}
	for _, p := range []string{filepath.Join(sr, "alpine-dev"), filepath.Join(dr, "alpine-dev")} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("%s must be gone", p)
		}
	}
	// rm the default instance: refused (it is the image itself)
	if rc, _, errw := instanceCLI(t, ir, sr, dr, "rm", "alpine", ""); rc != 1 || !strings.Contains(errw, "images rm") {
		t.Fatalf("rm default: rc=%d %q", rc, errw)
	}
	// rm a numbered instance
	if rc, _, _ := instanceCLI(t, ir, sr, dr, "rm", "alpine", "1"); rc != 0 {
		t.Fatalf("rm 1: rc=%d", rc)
	}
	if rc, _, errw := instanceCLI(t, ir, sr, dr, "rm", "alpine", "gone"); rc != 1 || !strings.Contains(errw, "no snapshot tree") {
		t.Fatalf("rm gone: rc=%d %q", rc, errw)
	}
	// usage
	if rc, _, errw := instanceCLI(t, ir, sr, dr); rc != 1 || !strings.Contains(errw, "usage:") {
		t.Fatalf("usage: rc=%d %q", rc, errw)
	}
}
