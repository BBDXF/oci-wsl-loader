package payload

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHookFiles(t *testing.T) {
	fs := HookFiles()
	if len(fs) != 2 || fs[0].Path != "scripts/live-bottom/zz-omloader" || fs[0].Mode != 0o755 {
		t.Fatalf("unexpected hook files: %+v", fs)
	}
	h := string(fs[0].Data)
	for _, want := range []string{"prereqs", "/omloader-payload/root", "mode=live", "base=debian", "omloader-injected", "fix:"} {
		if !strings.Contains(h, want) {
			t.Errorf("hook lacks %q", want)
		}
	}
	if strings.Contains(h, "casper") {
		t.Error("hook still mentions casper")
	}
}

func TestBuild(t *testing.T) {
	root := filepath.Join("..", "..", "build", "payload", "rootfs")
	b, err := Build(root, []byte("ELF"), false)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(b, []byte("070701")) {
		t.Fatal("not newc / compressed")
	}
	for _, want := range []string{
		"scripts/live-bottom/zz-omloader",
		"scripts/live-bottom/ORDER",
		"omloader-payload/root/usr/local/bin/omloader",
		"omloader-payload/root/usr/local/lib/omloader/mounts.sh",
		"omloader-payload/root/usr/local/lib/omloader/autoboot.sh",
		"omloader-payload/root/etc/systemd/system/multi-user.target.wants/omloader-autoboot.service",
		"omloader-payload/root/etc/systemd/system/getty@tty1.service.d/omloader-autologin.conf",
		"TRAILER!!!",
	} {
		if !bytes.Contains(b, []byte(want)) {
			t.Errorf("archive lacks %s", want)
		}
	}
	if bytes.Contains(b, []byte("casper")) {
		t.Error("archive mentions casper")
	}
	gz, err := Build(root, []byte("ELF"), true)
	if err != nil || !bytes.HasPrefix(gz, []byte{0x1f, 0x8b}) {
		t.Fatalf("gzip: %v", err)
	}
	if _, err := Build(root, nil, false); err == nil {
		t.Error("empty binary accepted")
	}
	if _, err := Build(t.TempDir(), []byte("x"), false); err == nil {
		t.Error("empty tree accepted")
	}
	if _, err := Build(filepath.Join(t.TempDir(), "nope"), []byte("x"), false); err == nil {
		t.Error("missing tree accepted")
	}
}

func TestTreeExtra(t *testing.T) {
	d := t.TempDir()
	os.MkdirAll(filepath.Join(d, "usr/sbin"), 0o755)
	os.WriteFile(filepath.Join(d, "usr/sbin/kexec"), []byte("x"), 0o755)
	os.Symlink("kexec", filepath.Join(d, "usr/sbin/kexec-link"))
	fs, err := Tree(d)
	if err != nil || len(fs) != 2 {
		t.Fatalf("%v %+v", err, fs)
	}
}
