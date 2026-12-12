package boot

import (
	"archive/tar"
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"omloader/internal/config"
	"omloader/internal/snapshot"
)

func TestSquashArgs(t *testing.T) {
	a := strings.Join(SquashFileArgs("/i/base.raw", "/i/base.raw.sqfs"), " ")
	for _, w := range []string{"/i/base.raw /i/base.raw.sqfs", "-comp zstd", "-b 256K", "-noappend"} {
		if !strings.Contains(a, w) {
			t.Errorf("missing %q in %s", w, a)
		}
	}
	if got := SquashTarArgs("o")[:3]; got[0] != "-" || got[2] != "-tar" {
		t.Errorf("%v", got)
	}
}

func TestMountSquashBaseOrder(t *testing.T) {
	r := &DryRunner{}
	raw, undo, err := MountSquashBase(r, "/img/base.raw.sqfs", "/run/x", true)
	if err != nil || raw != "/run/x/base.raw" {
		t.Fatal(raw, err)
	}
	undo()
	want := []string{"losetup -r -f --show /img/base.raw.sqfs", "mount -t squashfs -o ro /dev/loop0 /run/x", "umount /run/x", "losetup -d /dev/loop0"}
	if strings.Join(r.Cmds, "|") != strings.Join(want, "|") {
		t.Fatalf("%v", r.Cmds)
	}
}

func TestPackStream(t *testing.T) {
	r := &DryRunner{}
	data := bytes.Repeat([]byte("ab"), 1500)
	if err := PackStream(r, bytes.NewReader(data), int64(len(data)), "/o/base.raw.sqfs"); err != nil {
		t.Fatal(err)
	}
	var in []byte
	for k, v := range r.Stdin {
		if !strings.HasPrefix(k, "mksquashfs - /o/base.raw.sqfs -tar") || !strings.Contains(k, "-comp zstd") {
			t.Fatalf("cmd %s", k)
		}
		in = v
	}
	tr := tar.NewReader(bytes.NewReader(in))
	h, err := tr.Next()
	if err != nil || h.Name != "base.raw" || h.Size != int64(len(data)) {
		t.Fatal(h, err)
	}
	if b, _ := io.ReadAll(tr); !bytes.Equal(b, data) {
		t.Error("payload differs")
	}
}

// mkRunner fakes mksquashfs by writing `size` bytes to its output argument.
type mkRunner struct {
	DryRunner
	size int
}

func (m *mkRunner) Run(name string, args ...string) (string, error) {
	if name == "mksquashfs" {
		m.Cmds = append(m.Cmds, quote(name, args))
		return "", os.WriteFile(args[1], make([]byte, m.size), 0o644)
	}
	return m.DryRunner.Run(name, args...)
}

func TestCompressImage(t *testing.T) {
	snap, images := dmFixture(t) // 1 MiB base.raw, format raw
	r := &mkRunner{size: 1000}
	ratio, err := CompressImage(r, CompressOptions{ImagesRoot: images, SnapRoot: snap, Image: "vm"})
	if err != nil || ratio <= 0 || ratio >= 0.01 {
		t.Fatal(ratio, err)
	}
	dir := filepath.Join(images, "vm")
	if _, err := os.Stat(filepath.Join(dir, "base.raw")); err == nil {
		t.Error("base.raw must be removed")
	}
	res, err := config.Load("", filepath.Join(dir, "image.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	i := res.Image
	if i.Format != "raw-squashfs" || i.Base != "base.raw.sqfs" || i.RawSize != 1<<20 || len(i.SHA256) != 64 {
		t.Fatalf("%+v", i)
	}
	if sum, _ := sha256Hex(filepath.Join(dir, "base.raw.sqfs")); sum != i.SHA256 {
		t.Error("sha256 must be of the .sqfs file")
	}
	tr, _ := snapshot.Load(filepath.Join(snap, "vm", "tree.json"))
	if tr.BaseSHA256 != i.SHA256 {
		t.Errorf("tree base_sha256 %s", tr.BaseSHA256)
	}
	if _, err := CompressImage(r, CompressOptions{ImagesRoot: images, Image: "vm"}); err == nil || !strings.Contains(err.Error(), "already") {
		t.Errorf("second run: %v", err)
	}
}

func TestCompressImageNoGainAndSpace(t *testing.T) {
	_, images := dmFixture(t)
	r := &mkRunner{size: 2 << 20}
	if _, err := CompressImage(r, CompressOptions{ImagesRoot: images, Image: "vm"}); err == nil || !strings.Contains(err.Error(), "gained nothing") {
		t.Fatal(err)
	}
	dir := filepath.Join(images, "vm")
	if _, err := os.Stat(filepath.Join(dir, "base.raw")); err != nil {
		t.Error("raw must stay on failure")
	}
	if _, err := os.Stat(filepath.Join(dir, "base.raw.sqfs.new")); err == nil {
		t.Error("temp must be removed")
	}
	r2 := &mkRunner{size: 10}
	if _, err := CompressImage(r2, CompressOptions{ImagesRoot: images, Image: "vm", Statfs: func(string) (uint64, uint64, error) { return 1 << 30, 1, nil }}); err == nil || !strings.Contains(err.Error(), "not enough space") || len(r2.Cmds) != 0 {
		t.Fatal(err, r2.Cmds)
	}
}

func TestCompressNeed(t *testing.T) {
	if CompressNeed(100<<20, 0) != 50<<20+64<<20 || CompressNeed(100<<20, 0.2) != 20<<20+64<<20 {
		t.Error("estimate")
	}
}

func TestGuestAssembleSquashBase(t *testing.T) {
	gp := &GuestPlan{Version: 1, Image: "u", Sectors: 2048, BaseDM: "oml-u-base", RootIndex: 1, RootDev: "/dev/mapper/oml-u-n1p1",
		Storages: []StorageRef{{ID: "s0", UUID: "U0", FSType: "exfat"}, {ID: "s1", UUID: "U1", FSType: "ext4", RW: true}},
		Base:     FileRef{"s0", "images/u/base.raw.sqfs"}, BaseSquash: true,
		Layers: []GuestLayer{{"a", "oml-u-n1", FileRef{"s1", "snapshots/u/a.cow"}}}}
	r := &DryRunner{}
	mr := t.TempDir()
	if _, err := GuestAssemble(gp, r, GuestOptions{MountPrefix: mr + "/m-", Tries: 1, Delay: time.Millisecond, DevExists: func(string) bool { return true }}); err != nil {
		t.Fatal(err)
	}
	all := strings.Join(r.Cmds, "\n")
	order := []string{
		"losetup -r -f --show " + mr + "/m-s0/images/u/base.raw.sqfs",
		"mount -t squashfs -o ro /dev/loop0 " + mr + "/m-base",
		"losetup -r -f --show " + mr + "/m-base/base.raw",
		"dmsetup create oml-u-n1 --table '0 2048 snapshot /dev/loop1 /dev/loop2 P 8'",
	}
	last := -1
	for _, w := range order {
		i := strings.Index(all, w)
		if i < 0 || i < last {
			t.Fatalf("%q missing or out of order in:\n%s", w, all)
		}
		last = i
	}
}

func TestFlattenDMCompressedBase(t *testing.T) {
	snap, images := dmFixture(t)
	// turn the fixture base into a raw-squashfs one (the "sqfs" is any file; mounting is faked, inner file provided by SquashMnt)
	dir := filepath.Join(images, "vm")
	os.Rename(filepath.Join(dir, "base.raw"), filepath.Join(dir, "base.raw.sqfs"))
	os.WriteFile(filepath.Join(dir, "image.yaml"), []byte("name: vm\ntype: lxd-vm\nformat: raw-squashfs\nraw_size: 1048576\nbase: base.raw.sqfs\nkernel:\n  path: /boot/vmlinuz\nsnapshots:\n  mode: dm-snapshot\n"), 0o644)
	mnt := t.TempDir()
	os.WriteFile(filepath.Join(mnt, "base.raw"), make([]byte, 1<<20), 0o644)
	cp := func(src, dst string) error { return os.WriteFile(dst, []byte("flat"), 0o644) }
	r := &DryRunner{}
	d, err := FlattenDM(r, DMOptions{SnapRoot: snap, ImagesRoot: images, Image: "vm", Node: "n2", Copy: cp, SquashMnt: mnt})
	if err != nil {
		t.Fatal(err)
	}
	all := strings.Join(r.Cmds, "\n")
	if i, j := strings.Index(all, "mount -t squashfs"), strings.Index(all, "dmsetup create"); i < 0 || j < i {
		t.Fatalf("squashfs must be mounted before the stack:\n%s", all)
	}
	if !strings.Contains(all, "losetup -r -f --show "+mnt+"/base.raw") {
		t.Errorf("inner raw is the origin:\n%s", all)
	}
	if i, j := strings.LastIndex(all, "losetup -d /dev/loop0"), strings.LastIndex(all, "umount "+mnt); j < 0 || i < 0 {
		t.Fatalf("teardown missing:\n%s", all)
	}
	res, err := config.Load("", filepath.Join(d, "image.yaml"))
	if err != nil || res.Image.Format != "raw" || res.Image.RawSize != 0 {
		t.Fatalf("plain flatten of a compressed base is raw: %v %+v", err, res.Image)
	}
}
