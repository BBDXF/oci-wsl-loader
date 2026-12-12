package boot

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"omloader/internal/config"
)

type modRunner struct{ have map[string]bool }

func (m modRunner) Run(name string, args ...string) (string, error) {
	if name == "modprobe" && m.have[args[len(args)-1]] {
		return "", nil
	}
	return "", fmt.Errorf("not found")
}

func TestHostDiskHints(t *testing.T) {
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "etc"), 0o755)
	os.WriteFile(filepath.Join(root, "etc/os-release"), []byte("ID=ubuntu\nID_LIKE=debian\n"), 0o644)
	pl := []HostDiskPlan{{Name: "sda", Parts: []HostPartPl{
		{N: 1, Name: "Ventoy", FS: "exfat"}, {N: 2, Name: "D", FS: "ntfs"}, {N: 3, Name: "E", FS: "vfat"}, {N: 4, Name: "x", FS: "ext4"}}}}
	cfg := config.HostDisks{}
	h := HostDiskHints(modRunner{map[string]bool{"vfat": true}}, root, "6.8.0-149-generic", cfg, pl)
	if len(h) != 2 || !strings.Contains(h["sda/Ventoy"], "linux-modules-extra-$(uname -r)") || !strings.Contains(h["sda/Ventoy"], "no exfat") || h["sda/D"] == "" {
		t.Fatalf("%v", h)
	}
	// ntfs-3g present -> no ntfs hint
	os.MkdirAll(filepath.Join(root, "usr/bin"), 0o755)
	os.WriteFile(filepath.Join(root, "usr/bin/ntfs-3g"), nil, 0o755)
	h = HostDiskHints(modRunner{map[string]bool{"exfat": true, "vfat": true}}, root, "k", cfg, pl)
	if h != nil {
		t.Fatalf("%v", h)
	}
	if !strings.Contains(hdInstallHint("ID=debian", "exfat"), "Debian") || !strings.Contains(hdInstallHint("ID=arch", "x"), "Arch") || !strings.Contains(hdInstallHint("", "exfat"), "providing exfat") {
		t.Fatal("distro hints")
	}
	rd := HostDisksReadmeHints(cfg, DisksFromPlan(pl), map[string]string{"sda/Ventoy": "HINT"})
	if !strings.Contains(rd, "WARNING: HINT") {
		t.Fatal(rd)
	}
}

// Kernel >= 7.1 has the new in-kernel NTFS driver as module "ntfs" (no ntfs3): no hint then.
func TestHostDiskHintsNewNTFSModule(t *testing.T) {
	root := t.TempDir()
	pl := []HostDiskPlan{{Name: "sda", Parts: []HostPartPl{{N: 2, Name: "D", FS: "ntfs"}}}}
	if h := HostDiskHints(modRunner{map[string]bool{"ntfs": true}}, root, "7.3.4", config.HostDisks{}, pl); h != nil {
		t.Fatalf("hint despite ntfs module: %v", h)
	}
	if h := HostDiskHints(modRunner{map[string]bool{}}, root, "7.3.4", config.HostDisks{}, pl); h["sda/D"] == "" {
		t.Fatal("no hint without any ntfs driver")
	}
}
