package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBootKVMVMReachesRunBoot(t *testing.T) {
	root := t.TempDir()
	d := filepath.Join(root, "t")
	if err := os.MkdirAll(d, 0o755); err != nil {
		t.Fatal(err)
	}
	y := "name: t\ntype: kvm-vm\nformat: raw\nbase: base.raw\nsnapshots: {mode: dm-snapshot}\nkvm: {profile: linux}\n"
	if err := os.WriteFile(filepath.Join(d, "image.yaml"), []byte(y), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d, "base.raw"), make([]byte, 1<<20), 0o644); err != nil {
		t.Fatal(err)
	}
	var out, errw bytes.Buffer
	// dry-run reaches the real launcher without side effects (no add-on attach, nothing started)
	rc := runBoot([]string{"--image", "t", "--images-root", root, "--snap-root", t.TempDir(), "--dry-run"}, &out, &errw)
	if rc != 0 || !strings.Contains(out.String(), "resource plan") || !strings.Contains(out.String(), "-- command line") {
		t.Fatalf("rc=%d out=%q err=%q", rc, out.String(), errw.String())
	}
	// `kvm run --dry-run` is the same path
	out.Reset()
	if rc := runKVM([]string{"run", "t", "--images-root", root, "--snap-root", t.TempDir(), "--dry-run"}, &out, &errw); rc != 0 || !strings.Contains(out.String(), "devd.json") {
		t.Fatalf("kvm run: rc=%d %q", rc, errw.String())
	}
	out.Reset()
	if rc := runKVM([]string{"plan", "t", "--images-root", root, "--snap-root", t.TempDir()}, &out, &errw); rc != 0 || !strings.Contains(out.String(), "vCPUs:") {
		t.Fatalf("kvm plan: rc=%d %q", rc, errw.String())
	}
}
