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
	images := map[string]bool{"debian-bookworm": true, "a-b-c": true, "my-img": true, "img": true, "alpine": true, "ubuntu-24-04": true}
	isImage := func(name string) bool { return images[name] }
	for _, tc := range []struct {
		in     string
		image  string
		suffix string
	}{
		{"debian-bookworm", "debian-bookworm", ""},
		{"debian-bookworm-1", "debian-bookworm", "1"},
		{"a-b-c-13", "a-b-c", "13"},
		{"my-img", "my-img", ""},                // trailing non-numeric: part of the image name
		{"img-2", "img", "2"},                   // inherent SnapKey ambiguity: a name ending in -N parses as an instance
		{"alpine-web", "alpine", "web"},         // custom-named instance
		{"ubuntu-24-04-2", "ubuntu-24-04", "2"}, // image name with dashes: split at the LAST '-'
		{"unknown-2", "unknown-2", ""},          // no such image: the whole name is the machine (legacy reading)
	} {
		image, suffix := parseMachineName(tc.in, isImage)
		if image != tc.image || suffix != tc.suffix {
			t.Errorf("parseMachineName(%q) = %q, %q; want %q, %q", tc.in, image, suffix, tc.image, tc.suffix)
		}
	}
}
