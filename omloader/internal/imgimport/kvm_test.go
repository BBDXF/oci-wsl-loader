package imgimport

import (
	"encoding/binary"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"omloader/internal/boot"
	"omloader/internal/config"
)

// mkDisk writes a 4 MiB raw disk: kind "gpt-esp" | "gpt-bios" | "gpt-data" | "mbr" | "blank".
func mkDisk(t *testing.T, kind string) string {
	t.Helper()
	b := make([]byte, 4<<20)
	if kind != "blank" {
		b[510], b[511] = 0x55, 0xaa
	}
	if strings.HasPrefix(kind, "gpt") {
		copy(b[512:], "EFI PART")
		binary.LittleEndian.PutUint64(b[512+72:], 2) // entries at LBA 2
		binary.LittleEndian.PutUint32(b[512+80:], 128)
		binary.LittleEndian.PutUint32(b[512+84:], 128)
		switch kind {
		case "gpt-esp":
			copy(b[1024+128:], gptESP[:]) // second entry
		case "gpt-bios":
			copy(b[1024:], gptBIOSBot[:])
		case "gpt-data":
			b[1024] = 0xaf
		}
	}
	p := filepath.Join(t.TempDir(), kind+".raw")
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestProbeFirmware(t *testing.T) {
	for kind, want := range map[string]string{"gpt-esp": "uefi", "gpt-bios": "bios", "mbr": "bios"} {
		fw, why, err := ProbeFirmware(mkDisk(t, kind))
		if err != nil || fw != want || why == "" {
			t.Errorf("%s: %q %q %v", kind, fw, why, err)
		}
	}
	for _, kind := range []string{"gpt-data", "blank"} {
		if fw, _, err := ProbeFirmware(mkDisk(t, kind)); err == nil || !strings.Contains(err.Error(), "--firmware") {
			t.Errorf("%s: want error mentioning --firmware, got %q %v", kind, fw, err)
		}
	}
	small := filepath.Join(t.TempDir(), "s")
	os.WriteFile(small, []byte("x"), 0o644)
	if _, _, err := ProbeFirmware(small); err == nil {
		t.Error("tiny file")
	}
}

func TestImportKVMRaw(t *testing.T) {
	out := t.TempDir()
	disk := mkDisk(t, "gpt-esp")
	vars := filepath.Join(t.TempDir(), "VARS.fd")
	os.WriteFile(vars, make([]byte, 540672), 0o644)
	var warn strings.Builder
	r := &boot.DryRunner{}
	d, err := Import(Options{Kind: KindKVMVM, Path: disk, Name: "k1", Out: out, Runner: r, Warn: &warn,
		KVM: KVMOptions{Profile: "windows", Firmware: "auto", Vars: vars, TPMDir: "/tpm"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Cmds) != 0 {
		t.Errorf("raw input must not run external tools: %v", r.Cmds)
	}
	if !strings.Contains(warn.String(), "firmware: uefi") || !strings.Contains(warn.String(), "TPM is not supported") {
		t.Errorf("warnings: %s", warn.String())
	}
	for _, f := range []string{"base.raw", "firmware/OVMF_VARS.base.fd", "image.yaml"} {
		if _, err := os.Stat(filepath.Join(d, f)); err != nil {
			t.Error(err)
		}
	}
	if st, _ := os.Stat(filepath.Join(d, "base.raw")); st.Size() != 4<<20 {
		t.Errorf("size %d", st.Size())
	}
	// the written image.yaml must load through the real strict config path
	res, err := config.Load("", filepath.Join(d, "image.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	k := res.Image.KVM
	if res.Image.Type != "kvm-vm" || res.Image.SHA256 == "" || k.Profile != "windows" || k.Firmware != "uefi" ||
		len(k.ExtraDisks) != 0 {
		t.Fatalf("%+v %+v", res.Image, k)
	}
	if _, err := Import(Options{Kind: KindKVMVM, Path: disk, Name: "k1", Out: out, Runner: r}); err == nil {
		t.Error("existing image without --force")
	}
}

func TestImportKVMOptions(t *testing.T) {
	out := t.TempDir()
	mbr := mkDisk(t, "mbr")
	d, err := Import(Options{Kind: KindKVMVM, Path: mbr, Name: "k2", Out: out, Runner: &boot.DryRunner{}})
	if err != nil {
		t.Fatal(err)
	}
	y, _ := os.ReadFile(filepath.Join(d, "image.yaml"))
	if !strings.Contains(string(y), "firmware: bios") || !strings.Contains(string(y), "profile: linux") {
		t.Errorf("%s", y)
	}
	bad := []Options{
		{KVM: KVMOptions{Profile: "solaris"}},
		{KVM: KVMOptions{Firmware: "efi"}},
		{KVM: KVMOptions{Vars: "/nonexistent"}},
		{Path: mkDisk(t, "blank")},
		{Path: filepath.Join(t.TempDir(), "missing")},
		{Data: []string{"a:/a:dir"}},
	}
	for i, o := range bad {
		o.Kind, o.Name, o.Out, o.Runner = KindKVMVM, "bad"+string(rune('a'+i)), out, &boot.DryRunner{}
		if o.Path == "" {
			o.Path = mbr
		}
		if _, err := Import(o); err == nil {
			t.Errorf("case %d: want error", i)
		}
		if _, err := os.Stat(filepath.Join(out, o.Name+".importing")); err == nil {
			t.Errorf("case %d: temp dir left behind", i)
		}
	}
	// explicit firmware skips the probe (blank disk accepted)
	if _, err := Import(Options{Kind: KindKVMVM, Path: mkDisk(t, "blank"), Name: "k3", Out: out, Runner: &boot.DryRunner{}, KVM: KVMOptions{Firmware: "uefi"}}); err != nil {
		t.Error(err)
	}
}

func TestImportKVMCompress(t *testing.T) {
	out := t.TempDir()
	r := &sqRunner{size: 1000}
	d, err := Import(Options{Kind: KindKVMVM, Path: mkDisk(t, "gpt-esp"), Name: "k4", Out: out, Runner: r, Compress: true})
	if err != nil {
		t.Fatal(err)
	}
	res, err := config.Load("", filepath.Join(d, "image.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if res.Image.Format != "raw-squashfs" || res.Image.Base != "base.raw.sqfs" || res.Image.RawSize != 4<<20 || res.Image.SHA256 == "" {
		t.Fatalf("%+v", res.Image)
	}
	if _, err := os.Stat(filepath.Join(d, "base.raw")); err == nil {
		t.Error("raw must be removed")
	}
}

func TestImportKVMConvertFake(t *testing.T) {
	// a qcow2 header makes the importer call qemu-img convert -O raw (fake runner writes the output)
	q := filepath.Join(t.TempDir(), "d.qcow2")
	os.WriteFile(q, []byte("QFI\xfb0000"), 0o644)
	src := mkDisk(t, "gpt-esp")
	r := &boot.DryRunner{Respond: func(l string) (string, bool) {
		if strings.HasPrefix(l, "qemu-img convert") {
			f := strings.Fields(l)
			b, _ := os.ReadFile(src)
			os.WriteFile(f[len(f)-1], b, 0o644)
			return "", true
		}
		return "", false
	}}
	d, err := Import(Options{Kind: KindKVMVM, Path: q, Name: "k5", Out: t.TempDir(), Runner: r, Warn: io.Discard})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Cmds) < 1 || !strings.Contains(strings.Join(r.Cmds, "\n"), "qemu-img convert -O raw "+q) {
		t.Errorf("%v", r.Cmds)
	}
	if y, _ := os.ReadFile(filepath.Join(d, "image.yaml")); !strings.Contains(string(y), "firmware: uefi") {
		t.Errorf("%s", y)
	}
}

func TestImportKVMQemuImg(t *testing.T) {
	qi, err := exec.LookPath("qemu-img")
	if err != nil {
		t.Skip("qemu-img not installed")
	}
	dir := t.TempDir()
	raw := mkDisk(t, "gpt-esp")
	q := filepath.Join(dir, "d.qcow2")
	if out, err := exec.Command(qi, "convert", "-O", "qcow2", raw, q).CombinedOutput(); err != nil {
		t.Skipf("qemu-img convert: %v %s", err, out)
	}
	d, err := Import(Options{Kind: KindKVMVM, Path: q, Name: "k6", Out: t.TempDir(), Runner: &boot.ExecRunner{}, Warn: io.Discard})
	if err != nil {
		t.Fatal(err)
	}
	if fw, _, err := ProbeFirmware(filepath.Join(d, "base.raw")); err != nil || fw != "uefi" {
		t.Fatal(fw, err)
	}
	if _, err := config.Load("", filepath.Join(d, "image.yaml")); err != nil {
		t.Fatal(err)
	}
}
