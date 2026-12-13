package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"

	"omloader/internal/config"
)

// runDoctor implements `omloader doctor`: a one-shot host health check for the
// WSL boot path. It verifies the host binaries, that systemd-machined is up,
// how many loop devices are free, and that the images root is reachable. It is
// the first thing a user should run when something does not boot.
func runDoctor(args []string, out, errw io.Writer) int {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	fs.SetOutput(errw)
	cfg := fs.String("c", "", "global omloader.yaml")
	ir := fs.String("images-root", "", "images root (default storage.images.path)")
	if pos, err := parse(fs, args); err != nil || len(pos) > 0 {
		return 1
	}
	ok := true
	report := func(name string, pass bool, detail string) {
		mark := "OK "
		if !pass {
			mark = "FAIL"
			ok = false
		}
		fmt.Fprintf(out, "%s  %-28s %s\n", mark, name, detail)
	}
	fmt.Fprintln(out, "omloader doctor — WSL boot host health")
	fmt.Fprintln(out, "---------------------------------------")

	// 1. Host binaries needed to boot and attach.
	for bin, hint := range map[string]string{
		"systemd-nspawn": "install systemd-container (sudo pacman -S systemd-container / apt install systemd-container)",
		"nsenter":        "install util-linux (nsenter is usually present)",
		"machinectl":     "install systemd-container (machinectl is part of it)",
	} {
		if p, err := exec.LookPath(bin); err == nil {
			report("binary: "+bin, true, p)
		} else {
			report("binary: "+bin, false, hint)
		}
	}
	// 2. systemd-machined must be up for attach/list.
	if _, err := exec.LookPath("systemctl"); err == nil {
		_, merr := exec.Command("systemctl", "is-active", "systemd-machined").Output()
		report("systemd-machined", merr == nil, func() string {
			if merr != nil {
				return "start with: systemctl start systemd-machined"
			}
			return "active (attach/list available)"
		}())
	} else {
		report("systemd-machined", false, "systemctl not found; attach/list may not work without systemd")
	}
	// 3. Loop devices (each boot uses one for the read-only base).
	loops := 0
	for i := 0; i < 16; i++ {
		p := filepath.Join("/dev", fmt.Sprintf("loop%d", i))
		if fi, err := os.Stat(p); err == nil && fi.Mode()&os.ModeDevice != 0 {
			loops++
		}
	}
	report("loop devices", loops > 0, func() string {
		if loops == 0 {
			return "none found; each boot needs a loop device for the read-only base"
		}
		return fmt.Sprintf("%d available (loop0-loop%d); each running guest uses one", loops, loops-1)
	}())

	// 4. Images root reachable.
	images := *ir
	if images == "" {
		if g, err := config.Load(*cfg, ""); err == nil {
			images = g.Config.Storage.Images.Path
		}
	}
	if images != "" {
		fi, err := os.Stat(images)
		report("images root", err == nil && fi.IsDir(), func() string {
			if err != nil {
				return images + ": " + err.Error()
			}
			return images
		}())
	} else {
		report("images root", false, "unknown (no config / --images-root)")
	}

	if ok {
		fmt.Fprintln(out, "---------------------------------------")
		fmt.Fprintln(out, "all checks passed.")
		return 0
	}
	fmt.Fprintln(out, "---------------------------------------")
	fmt.Fprintln(out, "one or more checks failed. See the FAIL lines above.")
	return 1
}
