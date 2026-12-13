package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestGuestPIDIn(t *testing.T) {
	dir := t.TempDir()
	write := func(pid, content string) {
		os.MkdirAll(filepath.Join(dir, pid), 0o755)
		os.WriteFile(filepath.Join(dir, pid, "cgroup"), []byte(content), 0o644)
	}
	// The nspawn supervisor, the machine cgroup itself and an unrelated host
	// process all sit outside the payload subtree. Among the guest processes
	// the lowest PID (the init, 100) wins over a later service (150), and the
	// parallel instance's cgroup (omloader-c-1) must not leak into slot 0.
	write("90", "0::/omloader-c/supervisor\n")
	write("80", "0::/omloader-c\n")
	write("70", "0::/init.scope\n")
	write("200", "0::/omloader-c-1/payload/init.scope\n")
	write("150", "0::/omloader-c/payload/user.slice/user-1000.slice/init.scope\n")
	write("100", "0::/omloader-c/payload/init.scope\n")
	if got := guestPIDIn(dir, "/newroot/c"); got != "100" {
		t.Errorf("guestPIDIn = %q, want 100", got)
	}
	// A busybox-flavour guest: the command sits directly in the payload cgroup.
	write("300", "0::/omloader-d/payload\n")
	if got := guestPIDIn(dir, "/newroot/d"); got != "300" {
		t.Errorf("guestPIDIn(payload root) = %q, want 300", got)
	}
}

func TestGuestPIDInRootScanFallback(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "300"), 0o755)
	os.Symlink("/newroot/c", filepath.Join(dir, "300", "root"))
	// No cgroup files anywhere: the /proc/<pid>/root scan decides.
	if got := guestPIDIn(dir, "/newroot/c"); got != "300" {
		t.Errorf("guestPIDIn fallback = %q, want 300", got)
	}
}
