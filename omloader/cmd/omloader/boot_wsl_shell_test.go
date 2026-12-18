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

func TestAttachUser(t *testing.T) {
	imgDir := func(t *testing.T, imageYAML string) string {
		d := t.TempDir()
		if imageYAML != "" {
			if err := os.WriteFile(filepath.Join(d, "image.yaml"), []byte(imageYAML), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return d
	}
	const base = "name: x\ntype: lxd-container\nformat: squashfs\nsnapshots:\n  mode: overlayfs\nbase: base.squashfs\n"
	// Defaults (guest_defaults autologin_user: oci) apply when the image says nothing.
	if got := attachUser("", imgDir(t, base)); got != "oci" {
		t.Errorf("default autologin user = %q, want oci", got)
	}
	// The image's runtime block overrides it.
	if got := attachUser("", imgDir(t, base+"runtime:\n  autologin: true\n  autologin_user: alice\n")); got != "alice" {
		t.Errorf("image autologin user = %q, want alice", got)
	}
	// autologin: false -> no user (legacy root shell).
	if got := attachUser("", imgDir(t, base+"runtime:\n  autologin: false\n  autologin_user: oci\n")); got != "" {
		t.Errorf("autologin off = %q, want empty", got)
	}
	// The confirmed init (init.json) picks the account the dialog/accept-defaults created.
	d := imgDir(t, base)
	os.WriteFile(filepath.Join(d, "init.json"), []byte(`{"timezone":"UTC","hostname":"h","locale":"en_US.UTF-8","keymap":"us","user":"bob","password":"pw","rtc":"utc"}`), 0o600)
	if got := attachUser("", d); got != "bob" {
		t.Errorf("init user = %q, want bob", got)
	}
	// An unreadable image.yaml -> legacy root shell, no error.
	if got := attachUser("", filepath.Join(t.TempDir(), "missing")); got != "" {
		t.Errorf("missing image = %q, want empty", got)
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
