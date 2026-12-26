package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"omloader/internal/snapmgr"
)

// nspawnGuest is one live systemd-nspawn guest: its machine name (the rootfs
// basename), rootfs mount point and nspawn PID.
type nspawnGuest struct{ machine, rootfs, pid string }

// nspawnGuests scans /proc for the guests this loader has booted — one entry
// per live systemd-nspawn process whose --directory is a /newroot mount point.
// The scan is the only reliable source: boot-wsl runs nspawn with
// --register=no --keep-unit (no D-Bus/machined in the self-contained
// oci-wsl-loader distro), so the machined registry stays empty even when
// guests are up. It backs `boot-wsl list` and the TUI's running-instance
// detection (Enter on an image = attach to a running instance).
func nspawnGuests() ([]nspawnGuest, error) { return scanNspawnGuests("/proc") }

// scanNspawnGuests is nspawnGuests over an arbitrary procfs directory (tests).
func scanNspawnGuests(procDir string) ([]nspawnGuest, error) {
	procs, err := os.ReadDir(procDir)
	if err != nil {
		return nil, err
	}
	var rows []nspawnGuest
	for _, p := range procs {
		pid := p.Name()
		if !isAllDigits(pid) {
			continue
		}
		b, err := os.ReadFile(filepath.Join(procDir, pid, "cmdline"))
		if err != nil {
			continue
		}
		args := strings.Split(strings.TrimSuffix(string(b), "\x00"), "\x00")
		if len(args) == 0 || !strings.Contains(filepath.Base(args[0]), "systemd-nspawn") {
			continue
		}
		rootfs := ""
		for i, a := range args {
			if a == "--directory" && i+1 < len(args) {
				rootfs = args[i+1]
				break
			}
		}
		// Only omloader guests (booted from the /newroot mount points).
		if !strings.HasPrefix(rootfs, "/newroot/") {
			continue
		}
		rows = append(rows, nspawnGuest{filepath.Base(rootfs), rootfs, pid})
	}
	return rows, nil
}

// parseMachineName splits a machine name ("<image>", or "<image>-<suffix>" for
// an instance) into the image name and the instance suffix. The machine name IS
// the snapshot key (snapmgr.Key), so it resolves like snapmgr.SplitKey: an
// exact match with a base image wins (the default instance); otherwise the name
// splits at its LAST '-' and the prefix must be a base image with a valid
// suffix (a trailing number or a custom name). isImage reports base image
// names; a name that resolves to nothing is its own image (single instance).
func parseMachineName(machine string, isImage func(string) bool) (image, suffix string) {
	if isImage == nil || isImage(machine) {
		return machine, ""
	}
	if img, sfx, ok := snapmgr.SplitKey(machine, isImage); ok {
		return img, sfx
	}
	return machine, ""
}

// runBootWSLList implements `omloader boot-wsl list`: it lists the guests
// currently booted on this WSL host — one row per live systemd-nspawn process
// — plus its machine name, nspawn PID and rootfs, so the user can see which
// instances are running before attaching or booting. It is the management
// overview for parallel instances.
func runBootWSLList(out, errw io.Writer) int {
	rows, err := nspawnGuests()
	if err != nil {
		fmt.Fprintln(errw, "error:", err)
		return 1
	}
	if len(rows) == 0 {
		fmt.Fprintln(out, "no guests are currently booted.")
		return 0
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].machine < rows[j].machine })

	// Header + rows, right-padded for alignment.
	fmt.Fprintln(out, "MACHINE\tNSPAWN PID\tROOTFS\t(attach: omloader boot-wsl shell --image <machine>)")
	pad := 7 // "MACHINE"
	for _, r := range rows {
		if len(r.machine) > pad {
			pad = len(r.machine)
		}
	}
	for _, r := range rows {
		fmt.Fprintf(out, "%-*s\t%s\t%s\n", pad, r.machine, r.pid, r.rootfs)
	}
	return 0
}
