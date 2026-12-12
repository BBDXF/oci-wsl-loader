package kvm

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeSys simulates mount/losetup/umount against a mountinfo string.
type fakeSys struct {
	t          *testing.T
	a          *Addon
	mi         []string
	cmds       []string
	glibc      string
	qemuErr    bool
	noSDL      bool
	lddOut     string
	umountFail bool
}

func (f *fakeSys) Run(name string, args ...string) (string, error) {
	f.cmds = append(f.cmds, name+" "+strings.Join(args, " "))
	switch name {
	case "getconf":
		return "glibc " + f.glibc + "\n", nil
	case "losetup":
		if args[0] == "-d" {
			return "", nil
		}
		return "/dev/loop7\n", nil
	case "mount":
		if args[1] == "squashfs" {
			f.mi = append(f.mi, fmt.Sprintf("40 30 7:7 / %s ro - squashfs /dev/loop7 ro", f.a.Mount))
		} else {
			f.mi = append(f.mi, fmt.Sprintf("41 30 0:30 / %s rw - overlay overlay rw,%s", f.a.UsrDir, args[4]))
		}
	case "umount":
		if f.umountFail {
			return "", fmt.Errorf("busy")
		}
		for i := len(f.mi) - 1; i >= 0; i-- {
			if strings.Contains(f.mi[i], " "+args[0]+" ") {
				f.mi = append(f.mi[:i], f.mi[i+1:]...)
				break
			}
		}
	case "qemu-system-x86_64":
		if len(args) > 0 && args[0] == "-display" {
			if f.noSDL {
				return "Available display backend types:\nnone\ncurses\n", nil
			}
			return "Available display backend types:\nnone\nsdl\ncurses\n", nil
		}
		if f.qemuErr {
			return "", fmt.Errorf("libfoo.so.1: cannot open shared object file")
		}
		return "QEMU emulator version 9.2.4\n", nil
	case "ldd":
		return f.lddOut, nil
	}
	return "", nil
}

func newFake(t *testing.T, reqGlibc string) (*Addon, *fakeSys, string) {
	d := t.TempDir()
	a := &Addon{
		UsrDir: filepath.Join(d, "usr"), EtcDst: filepath.Join(d, "etc"), Mount: filepath.Join(d, "mnt"),
		StateDir: filepath.Join(d, "state"), Stat: os.Stat, ReadFile: os.ReadFile,
	}
	data := filepath.Join(d, "data")
	a.Roots = func() []string { return []string{data} }
	f := &fakeSys{t: t, a: a, glibc: "2.41"}
	a.Run = f
	a.MountInfo = func() (string, error) { return strings.Join(f.mi, "\n") + "\n", nil }
	os.MkdirAll(filepath.Join(data, filepath.Dir(AddonRel)), 0o755)
	os.WriteFile(filepath.Join(data, AddonRel), []byte("sqfs"), 0o644)
	// the "mounted" content is just the Mount dir
	os.MkdirAll(filepath.Join(a.Mount, filepath.Dir(AddonReleaseRel)), 0o755)
	os.WriteFile(filepath.Join(a.Mount, AddonReleaseRel), []byte("KVM_ADDON_VERSION=1\nDEBIAN_VERSION=13.2\nLIBC6_VERSION=2.41-12\nREQUIRES_GLIBC="+reqGlibc+"\nPACKAGES=99\n"), 0o644)
	os.MkdirAll(filepath.Join(a.Mount, "etc/swtpm"), 0o755)
	os.WriteFile(filepath.Join(a.Mount, "etc/swtpm/a.conf"), []byte("new"), 0o644)
	os.WriteFile(filepath.Join(a.Mount, "etc/existing.conf"), []byte("addon"), 0o644)
	os.MkdirAll(a.EtcDst, 0o755)
	os.WriteFile(filepath.Join(a.EtcDst, "existing.conf"), []byte("base"), 0o644)
	return a, f, data
}

func TestAttachDetachIdempotent(t *testing.T) {
	a, f, _ := newFake(t, "2.38")
	if err := a.Attach(""); err != nil {
		t.Fatal(err)
	}
	st, _ := a.State()
	if !st.SquashMounted || !st.Overlaid || st.Loop != "/dev/loop7" {
		t.Fatalf("state %+v", st)
	}
	if b, _ := os.ReadFile(filepath.Join(a.EtcDst, "existing.conf")); string(b) != "base" {
		t.Fatal("base /etc file overwritten")
	}
	if b, _ := os.ReadFile(filepath.Join(a.EtcDst, "swtpm/a.conf")); string(b) != "new" {
		t.Fatal("etc file not copied")
	}
	n := len(f.cmds)
	if err := a.Attach(""); err != nil || len(f.cmds) != n {
		t.Fatalf("second attach must be a no-op: %v %v", err, f.cmds[n:])
	}
	ov := ""
	for _, c := range f.cmds {
		if strings.HasPrefix(c, "mount -t overlay") {
			ov = c
		}
	}
	if !strings.Contains(ov, "lowerdir="+a.UsrDir+":"+a.Mount+"/usr") {
		t.Fatalf("overlay cmd %q (base must be the upper/left layer)", ov)
	}
	if err := a.Detach(); err != nil {
		t.Fatal(err)
	}
	st, _ = a.State()
	if st.SquashMounted || st.Overlaid {
		t.Fatalf("still mounted %+v", st)
	}
	if _, err := os.Stat(filepath.Join(a.EtcDst, "swtpm/a.conf")); err == nil {
		t.Fatal("copied /etc file not removed on detach")
	}
	if b, _ := os.ReadFile(filepath.Join(a.EtcDst, "existing.conf")); string(b) != "base" {
		t.Fatal("base file touched by detach")
	}
	if err := a.Detach(); err != nil {
		t.Fatal("second detach:", err)
	}
	var lo bool
	for _, c := range f.cmds {
		lo = lo || c == "losetup -d /dev/loop7"
	}
	if !lo {
		t.Fatal("loop device not released")
	}
}

func TestAttachGlibcMismatchRollsBack(t *testing.T) {
	a, f, _ := newFake(t, "2.99")
	err := a.Attach("")
	if err == nil || !strings.Contains(err.Error(), "glibc >= 2.99") {
		t.Fatalf("err = %v", err)
	}
	st, _ := a.State()
	if st.SquashMounted || st.Overlaid || len(f.mi) != 0 {
		t.Fatalf("not rolled back: %v", f.mi)
	}
}

func TestAttachMissingFile(t *testing.T) {
	a, _, data := newFake(t, "2.38")
	os.Remove(filepath.Join(data, AddonRel))
	err := a.Attach("")
	if err == nil || !strings.Contains(err.Error(), AddonRel) {
		t.Fatalf("err = %v", err)
	}
	if _, err := a.Locate("/nonexistent/kvm.sqfs"); err == nil {
		t.Fatal("explicit missing file must fail")
	}
}

func TestAttachVerifyFailureRollsBack(t *testing.T) {
	a, f, _ := newFake(t, "2.38")
	f.qemuErr = true
	if err := a.Attach(""); err == nil || !strings.Contains(err.Error(), "--version") {
		t.Fatalf("err = %v", err)
	}
	if len(f.mi) != 0 {
		t.Fatalf("mounts left: %v", f.mi)
	}
	if _, err := os.Stat(filepath.Join(a.EtcDst, "swtpm/a.conf")); err == nil {
		t.Fatal("etc file left behind")
	}
	f.qemuErr = false
	f.lddOut = "\tlibfoo.so.1 => not found\n"
	if err := a.Attach(""); err == nil || !strings.Contains(err.Error(), "libfoo") {
		t.Fatalf("err = %v", err)
	}
}

func TestAttachNoSDLRollsBack(t *testing.T) {
	a, f, _ := newFake(t, "2.38")
	f.noSDL = true
	if err := a.Attach(""); err == nil || !strings.Contains(err.Error(), "sdl") {
		t.Fatalf("err = %v", err)
	}
	if len(f.mi) != 0 {
		t.Fatalf("mounts left: %v", f.mi)
	}
}

func TestDetachBusy(t *testing.T) {
	a, f, _ := newFake(t, "2.38")
	if err := a.Attach(""); err != nil {
		t.Fatal(err)
	}
	f.umountFail = true
	if err := a.Detach(); err == nil || !strings.Contains(err.Error(), "busy") {
		t.Fatalf("err = %v", err)
	}
}

func TestStatus(t *testing.T) {
	a, _, _ := newFake(t, "2.38")
	s := a.Status("")
	if s.File == "" || s.Attached || s.Size != 4 {
		t.Fatalf("%+v", s)
	}
	a.Attach("")
	s = a.Status("")
	if !s.Attached || !s.Compatible || s.Release.RequiresGlibc != "2.38" {
		t.Fatalf("%+v", s)
	}
	if out := FormatStatus(s); !strings.Contains(out, "attached") || !strings.Contains(out, "13.2") {
		t.Fatal(out)
	}
}

func TestCompareVersion(t *testing.T) {
	for _, c := range []struct {
		a, b string
		w    int
	}{{"2.41", "2.36", 1}, {"2.36", "2.36", 0}, {"2.9", "2.36", -1}, {"2.36", "2.36.1", -1}, {"2.41-12", "2.41", 0}} {
		if g := CompareVersion(c.a, c.b); g != c.w {
			t.Errorf("%s vs %s = %d", c.a, c.b, g)
		}
	}
}
