package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func mkf(t *testing.T, p, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestCleanupListAndRemove(t *testing.T) {
	root := t.TempDir()
	ir, sr, dr := filepath.Join(root, "images"), filepath.Join(root, "snapshots"), filepath.Join(root, "data")
	mkf(t, filepath.Join(ir, "good", "image.yaml"), "type: lxd\n")
	mkf(t, filepath.Join(ir, "good", "base.squashfs"), "xxxx")
	mkf(t, filepath.Join(ir, "half", "base.squashfs.part"), "yy") // interrupted download: no image.yaml
	mkf(t, filepath.Join(ir, "plain", "image.yaml"), "type: lxd\n")
	mkf(t, filepath.Join(sr, "good", "tree.json"), "{}")
	mkf(t, filepath.Join(sr, "good-2", "tree.json"), "{}")
	mkf(t, filepath.Join(sr, "gone-1", "tree.json"), "{}") // its image was removed
	mkf(t, filepath.Join(dr, "good", "v", "f"), "d")
	c := cleaner{imagesRoot: ir, snapRoot: sr, dataRoot: dr}
	es, err := c.list()
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]cleanEntry{}
	for _, e := range es {
		by[e.Kind+":"+e.Name] = e
	}
	if e := by["image:half"]; e.Problem == "" || !strings.Contains(e.Problem, "no image.yaml") {
		t.Fatalf("half: %+v", e)
	}
	if e := by["image:good"]; len(e.Deps) != 2 {
		t.Fatalf("good deps: %+v", e)
	}
	if e, ok := by["instance:good-2"]; !ok || e.Image != "good" || e.Suffix != "2" {
		t.Fatalf("instance: %+v", e)
	}
	if _, ok := by["orphan:gone-1"]; !ok {
		t.Fatalf("orphan missing: %v", by)
	}
	// broken image and unreferenced image go without flags
	if err := c.removeImage("half", false); err != nil {
		t.Fatal(err)
	}
	if err := c.removeImage("plain", false); err != nil {
		t.Fatal(err)
	}
	// an image with snapshots/instances is refused without --with-data
	if err := c.removeImage("good", false); err == nil || !strings.Contains(err.Error(), "--with-data") {
		t.Fatalf("must refuse: %v", err)
	}
	if err := c.removeInstance("good", "2", false); err != nil {
		t.Fatal(err)
	}
	if err := c.removeInstance("good", "", false); err == nil {
		t.Fatal("the default instance is the image itself")
	}
	if err := c.removeSnapDir("gone-1"); err != nil {
		t.Fatal(err)
	}
	if err := c.removeImage("good", true); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{filepath.Join(ir, "good"), filepath.Join(sr, "good"), filepath.Join(dr, "good")} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("%s must be gone", p)
		}
	}
	if err := c.removeImage("../x", true); err == nil {
		t.Fatal("path traversal")
	}
}
