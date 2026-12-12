package imgimport

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"

	"omloader/internal/config"
	"omloader/internal/snapmgr"
)

// KindKVMVM is Options.Kind of `omloader import kvm-vm`.
const KindKVMVM = "kvm-vm"

// Firmware values of --firmware / kvm.firmware.
const (
	FirmwareAuto = "auto"
	FirmwareUEFI = "uefi"
	FirmwareBIOS = "bios"
)

// KVMOptions are the kvm-vm specific import options (embedded in Options as Options.KVM).
type KVMOptions struct {
	Profile  string // linux (default) | windows | bsd | legacy | custom — never probed
	Firmware string // auto (default: probe the partition table) | uefi | bios
	Vars     string // optional UEFI variable store (4M OVMF VARS) -> firmware/OVMF_VARS.base.fd
	TPMDir   string // accepted, but TPM is not supported in this release: ignored with a warning
}

// vmdiskMagics are the headers of the non-raw disk formats qemu-img converts; anything else is taken as raw.
var vmdiskMagics = [][]byte{[]byte("QFI\xfb"), []byte("KDMV"), []byte("<<< "), []byte("conectix"), []byte("vhdxfile"), []byte("COWD"), []byte("# Disk DescriptorFile")}

func isNonRaw(path string) (bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()
	b := make([]byte, 32)
	n, _ := io.ReadFull(f, b)
	b = b[:n]
	for _, m := range vmdiskMagics {
		if bytes.HasPrefix(b, m) {
			return true, nil
		}
	}
	return false, nil
}

// copySparse copies src to dst keeping all-zero 1 MiB blocks as holes (a raw disk is mostly zeros; exFAT has no holes,
// but there it is simply written out). Returns the byte size.
func copySparse(src, dst string) (int64, error) {
	in, err := os.Open(src)
	if err != nil {
		return 0, err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return 0, err
	}
	defer out.Close()
	buf := make([]byte, 1<<20)
	zero := make([]byte, len(buf))
	var off int64
	for {
		n, err := io.ReadFull(in, buf)
		if n > 0 {
			if bytes.Equal(buf[:n], zero[:n]) {
				if _, e := out.Seek(int64(n), io.SeekCurrent); e != nil {
					return 0, e
				}
			} else if _, e := out.Write(buf[:n]); e != nil {
				return 0, e
			}
			off += int64(n)
		}
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			break
		}
		if err != nil {
			return 0, err
		}
	}
	return off, out.Truncate(off)
}

var (
	gptESP     = [16]byte{0x28, 0x73, 0x2a, 0xc1, 0x1f, 0xf8, 0xd2, 0x11, 0xba, 0x4b, 0x00, 0xa0, 0xc9, 0x3e, 0xc9, 0x3b}
	gptBIOSBot = [16]byte{0x48, 0x61, 0x68, 0x21, 0x49, 0x64, 0x6f, 0x6e, 0x74, 0x4e, 0x65, 0x65, 0x64, 0x45, 0x46, 0x49}
)

// ProbeFirmware reads the partition table of a raw disk (no mounting, no OS probing): a GPT with an EFI System
// Partition -> "uefi"; an MBR disk (or a GPT with a BIOS-boot partition and no ESP) -> "bios". why explains the decision.
func ProbeFirmware(raw string) (fw, why string, err error) {
	f, err := os.Open(raw)
	if err != nil {
		return "", "", err
	}
	defer f.Close()
	head := make([]byte, 1024)
	if n, _ := io.ReadFull(f, head); n < 1024 {
		return "", "", fmt.Errorf("%s: disk is too small to hold a partition table", raw)
	}
	if head[510] != 0x55 || head[511] != 0xaa {
		return "", "", fmt.Errorf("%s: no partition table found (no MBR signature): not a whole-disk image? pass --firmware uefi|bios to override", raw)
	}
	if string(head[512:520]) != "EFI PART" {
		return FirmwareBIOS, "MBR partition table", nil
	}
	lba := binary.LittleEndian.Uint64(head[512+72:])
	num := binary.LittleEndian.Uint32(head[512+80:])
	size := binary.LittleEndian.Uint32(head[512+84:])
	if size < 128 || size > 4096 || num == 0 || num > 4096 {
		return "", "", fmt.Errorf("%s: corrupt GPT header (entries %d x %d bytes); pass --firmware to override", raw, num, size)
	}
	ents := make([]byte, int(num)*int(size))
	if _, err := f.ReadAt(ents, int64(lba)*512); err != nil {
		return "", "", fmt.Errorf("%s: reading GPT entries: %w", raw, err)
	}
	bios := false
	for i := 0; i < int(num); i++ {
		e := ents[i*int(size) : i*int(size)+16]
		switch [16]byte(e) {
		case gptESP:
			return FirmwareUEFI, "GPT with an EFI System Partition", nil
		case gptBIOSBot:
			bios = true
		}
	}
	if bios {
		return FirmwareBIOS, "GPT with a BIOS boot partition and no ESP", nil
	}
	return "", "", fmt.Errorf("%s: GPT without an EFI System Partition or BIOS boot partition; pass --firmware uefi|bios", raw)
}

// importKVM converts/copies a whole-disk image to <tmp>/base.raw, detects the firmware and returns the image.yaml map.
func importKVM(o Options, tmp string) (map[string]any, error) {
	k := o.KVM
	if k.Profile == "" {
		k.Profile = config.KVMProfileLinux
	}
	if !slices.Contains(config.KVMProfiles, k.Profile) {
		return nil, fmt.Errorf("invalid --profile %q, want one of %v", k.Profile, config.KVMProfiles)
	}
	if k.Firmware == "" {
		k.Firmware = FirmwareAuto
	}
	if !slices.Contains([]string{FirmwareAuto, FirmwareUEFI, FirmwareBIOS}, k.Firmware) {
		return nil, fmt.Errorf("invalid --firmware %q, want auto, uefi or bios", k.Firmware)
	}
	disk := o.Path
	if st, err := os.Stat(disk); err != nil {
		return nil, fmt.Errorf("kvm-vm disk: %w", err)
	} else if st.IsDir() {
		disk = ""
		for _, n := range []string{"disk.qcow2", "base.raw", "disk.raw", "disk.img", "rootfs.img"} {
			if _, err := os.Stat(filepath.Join(o.Path, n)); err == nil {
				disk = filepath.Join(o.Path, n)
				break
			}
		}
		if disk == "" {
			return nil, fmt.Errorf("no disk image (disk.qcow2, base.raw, disk.raw, disk.img) in %s", o.Path)
		}
	}
	for _, x := range []struct{ flag, p string }{{"--vars", k.Vars}} {
		if x.p == "" {
			continue
		}
		if st, err := os.Stat(x.p); err != nil || !st.Mode().IsRegular() {
			return nil, fmt.Errorf("%s %s: not a readable file", x.flag, x.p)
		}
	}
	if k.TPMDir != "" {
		fmt.Fprintf(o.Warn, "warning: --tpm: TPM is not supported in this release; %s is ignored (Windows 11 needs it)\n", k.TPMDir)
	}
	raw := filepath.Join(tmp, "base.raw")
	nonRaw, err := isNonRaw(disk)
	if err != nil {
		return nil, err
	}
	if nonRaw {
		if o.Runner == nil {
			return nil, fmt.Errorf("no runner")
		}
		if err := checkConvertSpace(o, disk, raw); err != nil {
			return nil, err
		}
		if out, err := o.Runner.Run("qemu-img", "convert", "-O", "raw", disk, raw); err != nil {
			return nil, convertError(err, out, raw)
		}
	} else {
		st, _ := os.Stat(disk)
		if t, _ := snapmgr.RealFSType(tmp); snapmgr.NoSparse(t) {
			if err := CheckFree(tmp, uint64(st.Size()), nil); err != nil {
				return nil, err
			}
		}
		if _, err := copySparse(disk, raw); err != nil {
			return nil, fmt.Errorf("copy disk: %w", err)
		}
	}
	fw := k.Firmware
	if fw == FirmwareAuto {
		var why string
		if fw, why, err = ProbeFirmware(raw); err != nil {
			return nil, err
		}
		fmt.Fprintf(o.Warn, "firmware: %s (%s)\n", fw, why)
	}
	kvm := map[string]any{"profile": k.Profile, "firmware": fw}
	y := map[string]any{"name": o.Name, "type": config.TypeKVMVM, "format": "raw", "base": "base.raw",
		"snapshots": map[string]any{"mode": "dm-snapshot"}, "kvm": kvm}
	if k.Vars != "" {
		if fw != FirmwareUEFI {
			fmt.Fprintf(o.Warn, "warning: --vars ignored: firmware is %s\n", fw)
		} else {
			if st, _ := os.Stat(k.Vars); st.Size() != 540672 {
				fmt.Fprintf(o.Warn, "warning: --vars %s is %d bytes; the 4M OVMF_VARS is 540672 bytes (other sizes will not match the host OVMF_CODE)\n", k.Vars, st.Size())
			}
			if err := copyFile(k.Vars, filepath.Join(tmp, "firmware", "OVMF_VARS.base.fd")); err != nil {
				return nil, err
			}
		}
	}
	if fw != FirmwareUEFI && k.Profile == config.KVMProfileWindows {
		fmt.Fprintln(o.Warn, "note: Windows guests normally boot with firmware uefi")
	}
	return y, nil
}

func copyFile(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	_, err := copySparse(src, dst)
	return err
}
