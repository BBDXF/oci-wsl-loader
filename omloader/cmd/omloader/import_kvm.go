package main

import (
	"flag"

	"omloader/internal/imgimport"
)

// kvmImportFlags registers the `import kvm-vm` flags; the returned func reads them after parsing.
func kvmImportFlags(fs *flag.FlagSet) func() imgimport.KVMOptions {
	profile := fs.String("profile", "linux", "kvm-vm: linux|windows|bsd|legacy|custom (never probed from the disk)")
	fw := fs.String("firmware", "auto", "kvm-vm: auto (probe the partition table: GPT+ESP -> uefi, MBR -> bios)|uefi|bios")
	vars := fs.String("vars", "", "kvm-vm: UEFI variable store (4M OVMF VARS) -> firmware/OVMF_VARS.base.fd")
	tpm := fs.String("tpm", "", "kvm-vm: swtpm state dir (accepted; TPM is not supported in this release, ignored)")
	return func() imgimport.KVMOptions {
		return imgimport.KVMOptions{Profile: *profile, Firmware: *fw, Vars: *vars, TPMDir: *tpm}
	}
}
