package kvm

import (
	"path/filepath"
)

// ShareDir is the single shared folder <data>/omloader/share (imagesRoot = <data>/omloader/images).
func ShareDir(imagesRoot string) string { return filepath.Join(filepath.Dir(imagesRoot), "share") }

// VirtiofsdArgv builds the virtiofsd command (rust virtiofsd flags). sandbox: "chroot" (default; works as root without
// user namespaces) or "none" (retry when chroot fails inside the loader's minimal environment ⚠).
func VirtiofsdArgv(bin, sock, dir string, readonly bool, sandbox string) []string {
	if bin == "" {
		bin = "virtiofsd"
	}
	if sandbox == "" {
		sandbox = "chroot"
	}
	a := []string{bin, "--socket-path=" + sock, "--shared-dir=" + dir, "--sandbox=" + sandbox, "--cache=auto"}
	if readonly {
		a = append(a, "--readonly")
	}
	return a
}
