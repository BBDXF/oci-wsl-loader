package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestScanNspawnGuests(t *testing.T) {
	dir := t.TempDir()
	write := func(pid, content string) {
		os.MkdirAll(filepath.Join(dir, pid), 0o755)
		os.WriteFile(filepath.Join(dir, pid, "cmdline"), []byte(content), 0o644)
	}
	// A live nspawn guest (parallel instance 1), an unrelated process, and a
	// nspawn whose --directory is not an omloader /newroot mount point.
	write("100", "systemd-nspawn\x00--directory\x00/newroot/debian-bookworm-1\x00--\x00/sbin/init\x00")
	write("200", "/bin/sh\x00-c\x00sleep 1\x00")
	write("300", "systemd-nspawn\x00--directory\x00/somewhere/else\x00")

	gs, err := scanNspawnGuests(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(gs) != 1 {
		t.Fatalf("guests: %+v", gs)
	}
	if gs[0].machine != "debian-bookworm-1" || gs[0].rootfs != "/newroot/debian-bookworm-1" || gs[0].pid != "100" {
		t.Errorf("guest: %+v", gs[0])
	}
}

func TestParseMachineName(t *testing.T) {
	for _, tc := range []struct {
		in    string
		image string
		index int
	}{
		{"debian-bookworm", "debian-bookworm", 0},
		{"debian-bookworm-1", "debian-bookworm", 1},
		{"a-b-c-13", "a-b-c", 13},
		{"my-img", "my-img", 0}, // trailing non-numeric: part of the image name
		{"img-2", "img", 2},     // inherent SnapKey ambiguity: a name ending in -N parses as an index
	} {
		image, index := parseMachineName(tc.in)
		if image != tc.image || index != tc.index {
			t.Errorf("parseMachineName(%q) = %q, %d; want %q, %d", tc.in, image, index, tc.image, tc.index)
		}
	}
}
