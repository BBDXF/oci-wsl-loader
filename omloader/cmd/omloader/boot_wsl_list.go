package main

import (
	"fmt"
	"io"
	"os/exec"
	"strings"
)

// runBootWSLList implements `omloader boot-wsl list`: it lists the guests
// currently booted on the WSL host (each nspawn machine) plus their leader PID,
// so the user can see which instances are running before attaching or booting.
// It is the management overview for parallel instances.
func runBootWSLList(out, errw io.Writer) int {
	if _, err := exec.LookPath("machinectl"); err != nil {
		fmt.Fprintln(errw, "error: machinectl is missing (part of systemd-container); cannot list running guests")
		return 1
	}
	b, err := exec.Command("machinectl", "list", "--no-legend", "--no-pager").Output()
	if err != nil {
		fmt.Fprintln(errw, "error: machinectl list failed:", err)
		return 1
	}
	rows := [][]string{}
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		machine := fields[0]
		leader := ""
		if sb, serr := exec.Command("machinectl", "show", machine, "-p", "Leader").Output(); serr == nil {
			leader = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(string(sb)), "Leader="))
		}
		rows = append(rows, []string{machine, leader})
	}
	if len(rows) == 0 {
		fmt.Fprintln(out, "no guests are currently booted.")
		return 0
	}
	// Header + rows, right-padded for alignment.
	fmt.Fprintln(out, "MACHINE\tLEADER PID\t(attach: omloader boot-wsl shell --image <machine>)")
	pad := 0
	for _, r := range rows {
		if len(r[0]) > pad {
			pad = len(r[0])
		}
	}
	for _, r := range rows {
		fmt.Fprintf(out, "%-*s\t%s\n", pad, r[0], r[1])
	}
	return 0
}
