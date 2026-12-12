package boot

import (
	"fmt"
	"strings"
	"testing"
)

type mountFail struct {
	fail map[string]bool // -t value -> fails
	got  []string
}

func (m *mountFail) Run(name string, args ...string) (string, error) {
	m.got = append(m.got, name+" "+strings.Join(args, " "))
	for i, a := range args {
		if name == "mount" && a == "-t" && i+1 < len(args) && m.fail[args[i+1]] {
			return "", fmt.Errorf("unknown filesystem type '%s'", args[i+1])
		}
	}
	return "", nil
}

func TestMountFSNTFSFallback(t *testing.T) {
	m := &mountFail{fail: map[string]bool{"ntfs3": true}} // kernel 7.x: no ntfs3, driver is "ntfs"
	if err := mountFS(m, "ntfs3", []string{"-o", "rw"}, "/dev/x", "/m"); err != nil {
		t.Fatal(err)
	}
	if len(m.got) != 2 || m.got[1] != "mount -i -t ntfs -o rw /dev/x /m" {
		t.Fatalf("%v", m.got)
	}
	m = &mountFail{fail: map[string]bool{"ntfs3": true, "ntfs": true}}
	if err := mountFS(m, "ntfs3", []string{"-o", "ro"}, "/dev/x", "/m"); err != nil || m.got[2] != "mount -t ntfs-3g -o ro /dev/x /m" {
		t.Fatalf("%v %v", err, m.got)
	}
	m = &mountFail{fail: map[string]bool{"ntfs3": true, "ntfs": true, "ntfs-3g": true}}
	if err := mountFS(m, "ntfs", nil, "/dev/x", "/m"); err == nil {
		t.Fatal("expected error")
	}
	m = &mountFail{}
	mountFS(m, "exfat", []string{"-o", "rw"}, "/dev/x", "/m")
	mountFS(m, "", []string{"-o", "rw"}, "/dev/x", "/m")
	if m.got[0] != "mount -t exfat -o rw /dev/x /m" || m.got[1] != "mount -o rw /dev/x /m" {
		t.Fatalf("%v", m.got)
	}
}
