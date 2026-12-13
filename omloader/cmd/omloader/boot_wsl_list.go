package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// runBootWSLList implements `omloader boot-wsl list`: it lists the guests
// currently booted on this WSL host — one row per live systemd-nspawn process
// — plus its machine name, nspawn PID and rootfs, so the user can see which
// instances are running before attaching or booting. It is the management
// overview for parallel instances.
//
// The scan of /proc is the only reliable source here: boot-wsl runs nspawn
// with --register=no --keep-unit (no D-Bus/machined in the self-contained
// oci-wsl-loader distro), so the machined registry stays empty even when
// guests are up.
func runBootWSLList(out, errw io.Writer) int {
	type guest struct{ machine, rootfs, pid string }
	var rows []guest

	procs, err := os.ReadDir("/proc")
	if err != nil {
		fmt.Fprintln(errw, "error:", err)
		return 1
	}
	for _, p := range procs {
		pid := p.Name()
		if !isAllDigits(pid) {
			continue
		}
		b, err := os.ReadFile(filepath.Join("/proc", pid, "cmdline"))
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
		rows = append(rows, guest{filepath.Base(rootfs), rootfs, pid})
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
