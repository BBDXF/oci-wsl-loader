package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"omloader/internal/boot"
	"omloader/internal/config"
)

// preflightBootWSL checks the host prerequisites that boot-wsl and boot-wsl shell
// depend on, and returns a friendly error naming what is missing. It verifies the
// nspawn/nsenter/machinectl binaries exist and that the image's squashfs base is
// present and readable, so the user gets a clear message before a boot attempt
// fails deep in the mount/nspawn path.
func preflightBootWSL(nspawnBin string, imageDir string) error {
	// Host binaries. On the WSL host these come from systemd-container
	// (systemd-nspawn, machinectl) and util-linux (nsenter). nspawn is needed to
	// boot; nsenter/machinectl are needed for `boot-wsl shell` attach.
	// Hard dependencies: nspawn boots, nsenter enters a running guest.
	for bin, hint := range map[string]string{
		"systemd-nspawn": "systemd-nspawn is missing. Install it on the WSL host, e.g. 'sudo pacman -S systemd-container' (Arch) or 'sudo apt install systemd-container' (Debian/Ubuntu).",
		"nsenter":        "nsenter is missing (part of util-linux). boot-wsl shell needs it to enter a running guest.",
	} {
		if _, err := exec.LookPath(bin); err != nil {
			return fmt.Errorf("%s\n  %s", hint, bin)
		}
	}
	// machinectl is optional: attach uses systemd-machined when present and
	// otherwise falls back to scanning /proc for the mounted guest rootfs (the
	// self-contained oci-wsl-loader distro has no systemd, so no machined).
	// The image must be present and its squashfs base readable before boot, so a
	// stale/partial copy fails early with a clear message instead of a mount
	// error ("no such file or directory") after overlay setup.
	base := filepath.Join(imageDir, "base.squashfs")
	if fi, err := os.Stat(base); err != nil {
		return fmt.Errorf("image base is missing or unreadable: %s\n  Make sure the image was pulled/imported completely (try 'omloader import' or re-pull).", base)
	} else if fi.IsDir() {
		return fmt.Errorf("image base is a directory, expected a squashfs file: %s", base)
	}
	if _, err := os.Stat(filepath.Join(imageDir, "image.yaml")); err != nil {
		return fmt.Errorf("image.yaml is missing: %s (not a valid omloader image)", filepath.Join(imageDir, "image.yaml"))
	}
	return nil
}

// runBootWSLShell implements `omloader boot-wsl shell [--image NAME] [--index N]`.
//
// It gives a WSL-terminal-style interactive shell into a guest. If the guest is
// already booted (an nspawn machine registered with systemd-machined, or its
// overlay rootfs still mounted), it attaches to that running instance via nsenter
// (entering the guest's PID/mount/UTS/IPC namespaces) without re-booting. If it
// is not running, it falls through to a normal `boot-wsl` boot, which keeps the
// interactive session attached. This is the "both" behaviour: attach if running,
// boot-and-hold if not.
func runBootWSLShell(args []string, out, errw io.Writer) int {
	fail := func(err error) int { fmt.Fprintln(errw, "error:", err); return 1 }
	fs := flag.NewFlagSet("boot-wsl shell", flag.ContinueOnError)
	fs.SetOutput(errw)
	image := fs.String("image", "", "image name")
	cfg := fs.String("c", "", "global omloader.yaml")
	ir := fs.String("images-root", "", "images root (default storage.images.path)")
	sr := fs.String("snap-root", "", "snapshots root (default storage.snapshots.path)")
	dataRoot := fs.String("data-root", "", "data volumes root")
	nspawn := fs.String("nspawn", "systemd-nspawn", "systemd-nspawn binary (or --nspawn=echo to dry print)")
	index := fs.Int("index", 0, "instance index for parallel boots of the same image (matches boot-wsl --index)")
	shell := fs.String("shell", "", "shell to run in the guest (default /bin/bash, falls back to /bin/sh)")
	user := fs.String("user", "", "account to attach as (default: the guest's runtime.autologin_user, else root)")
	pos, err := parse(fs, args)
	if err != nil || len(pos) > 1 {
		return 1
	}
	// The image may be given positionally (`omloader shell ubuntu`) or via --image,
	// mirroring the `wsl -d <distro>` shape. The positional form wins.
	if len(pos) == 1 {
		*image = pos[0]
	}
	if *image == "" || strings.ContainsAny(*image, "/\\") || *image == ".." {
		return fail(fmt.Errorf("--image NAME (or a positional image name) required (no path separators)"))
	}

	// Resolve images-root (needed for the image-dir preflight) and check the host
	// tools / image integrity up front, so a stale or missing guest is reported
	// clearly instead of failing mid-attach or mid-boot.
	if *ir == "" {
		if g, err := config.Load(*cfg, ""); err == nil {
			*ir = g.Config.Storage.Images.Path
		}
	}
	if res, err := config.Load(*cfg, filepath.Join(*ir, *image, "image.yaml")); err == nil && isVMImage(res) {
		return shellVM(*image, *index, *cfg, *ir, *sr, out, errw)
	}
	if *nspawn != "echo" {
		if err := preflightBootWSL(*nspawn, filepath.Join(*ir, *image)); err != nil {
			return fail(err)
		}
	}

	inst := ""
	if *index > 0 {
		inst = fmt.Sprintf("-%d", *index)
	}
	machine := *image + inst
	rootfs := filepath.Join("/newroot", *image+inst)

	if running, pid := findRunningGuest(machine, rootfs); running {
		sh := *shell
		if sh == "" {
			sh = "/bin/bash"
			if _, err := os.Stat(filepath.Join(rootfs, sh)); err != nil {
				sh = "/bin/sh"
			}
		}
		// The console autologin runs as runtime.autologin_user (default oci); the
		// attach path is the same "enter this guest" gesture, so it must not land
		// as a bare root shell: use `su - <user>` (a login shell: /etc/profile,
		// HOME/SHELL/USER, cwd ~) as the same account. --user overrides; an empty
		// result (autologin off / config missing) keeps the old root-shell attach.
		as := *user
		if as == "" {
			as = attachUser(*cfg, filepath.Join(*ir, *image))
		}
		args := []string{"--target", pid, "--mount", "--uts", "--ipc", "--pid", "--"}
		if as != "" && as != "root" {
			// su - : login shell (reads /etc/profile, sets HOME/SHELL/USER/LOGNAME,
			// cwd = home); it runs the account's shell from /etc/passwd — the same
			// one the console autologin gets. A --shell override goes through -s.
			suArgs := []string{"su", "-", as}
			if *shell != "" {
				suArgs = append(suArgs, "-s", sh)
			}
			args = append(args, suArgs...)
		} else {
			args = append(args, sh, "-l")
		}
		// nsenter enters the guest's namespaces: PID (so we see its processes and
		// /proc is the guest's), mount (so / is the guest root and the shell binary
		// resolves there), UTS (hostname) and IPC. This works for both busybox and
		// systemd guests, unlike `machinectl shell` which needs a container D-Bus.
		cmd := exec.Command("nsenter", args...)
		cmd.Stdin = os.Stdin
		cmd.Stdout = out
		cmd.Stderr = errw
		if *nspawn == "echo" {
			fmt.Fprintf(out, "nsenter %s\n", strings.Join(args, " "))
			return 0
		}
		who := "root"
		if as != "" {
			who = as
		}
		fmt.Fprintf(out, "omloader: attaching shell to running instance %s as %s (nsenter pid %s)\n", machine, who, pid)
		if err := cmd.Run(); err != nil {
			if ee, ok := err.(*exec.ExitError); ok {
				return ee.ExitCode()
			}
			return fail(err)
		}
		return 0
	}

	// Not running: boot it and hold an interactive session (the normal boot-wsl
	// path keeps stdio attached to the guest init), then report how to re-attach
	// on a later terminal.
	fmt.Fprintf(out, "omloader: instance %s is not booted; booting it now\n", machine)
	bootArgs := append([]string{"--image", *image}, shellBootArgs(*cfg, *ir, *sr, *dataRoot, *index)...)
	if rc := runBootWSL(bootArgs, out, errw); rc != 0 {
		return rc
	}
	fmt.Fprintf(out, "omloader: guest exited. Re-attach anytime with: omloader boot-wsl shell --image %s%s\n",
		*image, map[bool]string{true: fmt.Sprintf(" --index %d", *index), false: ""}[*index > 0])
	return 0
}

// attachUser resolves the account an attach (boot-wsl shell / TUI Enter on a
// running instance) should use: the guest's runtime.autologin_user (default
// oci, or the user chosen in the first-boot init dialog — the same account the
// console getty logs in), or "" when autologin is off / config unreadable (the
// caller then keeps the legacy root shell).
func attachUser(cfgPath, imageDir string) string {
	res, err := config.Load(cfgPath, filepath.Join(imageDir, "image.yaml"))
	if err != nil || res.Image == nil {
		return ""
	}
	rt := config.EffectiveRuntime(res.Config.GuestDefaults, res.Image.Runtime)
	if ini, err := boot.LoadInit(imageDir); err == nil && ini != nil {
		rt = ini.ApplyRuntime(rt)
	}
	if rt.AutologinOn() && rt.AutologinUser != "" && rt.AutologinUser != "root" {
		return rt.AutologinUser
	}
	return ""
}

// shellBootArgs are the flags passed to the normal boot path when the shell
// command falls through to booting a not-running guest.
func shellBootArgs(cfg, ir, sr, dataRoot string, index int) []string {
	a := []string{}
	if cfg != "" {
		a = append(a, "-c", cfg)
	}
	if ir != "" {
		a = append(a, "--images-root", ir)
	}
	if sr != "" {
		a = append(a, "--snap-root", sr)
	}
	if dataRoot != "" {
		a = append(a, "--data-root", dataRoot)
	}
	if index > 0 {
		a = append(a, "--index", fmt.Sprint(index))
	}
	return a
}

// findRunningGuest reports whether the guest named `machine` is currently running,
// and the PID of its init (the nspawn machine leader). It prefers the
// systemd-machined registration (which nspawn creates automatically on this WSL
// host, whose systemd runs with machined active); it falls back to checking that
// the overlay rootfs is still mounted.
func findRunningGuest(machine, rootfs string) (running bool, pid string) {
	// Prefer machined: the guest is registered automatically by systemd-nspawn.
	if b, err := exec.Command("machinectl", "show", machine, "-p", "Leader").Output(); err == nil {
		v := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(string(b)), "Leader="))
		if v != "" && v != "/" {
			if _, serr := os.Stat(filepath.Join("/proc", v)); serr == nil {
				return true, v
			}
		}
	}
	// Fallback: the overlay rootfs is mounted -> the guest booted and is running.
	// Exact mount-point match: a substring test would mistake a parallel
	// instance (/newroot/img-1) for slot 0 (/newroot/img).
	if b, err := os.ReadFile("/proc/mounts"); err == nil {
		mounted := false
		for _, line := range strings.Split(string(b), "\n") {
			f := strings.Fields(line)
			if len(f) >= 2 && f[0] == "overlay" && f[1] == rootfs {
				mounted = true
				break
			}
		}
		if mounted {
			// Find the guest init PID: it is the process whose /proc/<pid>/root
			// is the nspawn machine's root (the rootfs mount), i.e. the first
			// PID whose mount namespace holds this rootfs. We pick the process
			// whose /root resolves to the machine root and is not our own shell.
			return true, guestPID(rootfs)
		}
	}
	return false, ""
}

// guestPID finds the PID of a running guest — any process inside its
// namespaces would do for nsenter --target, but the guest init (the lowest
// PID in the instance cgroup subtree) is the stable choice.
//
// Primary match: the per-instance cgroup boot-wsl creates for every guest
// (/sys/fs/cgroup/omloader-<machine>): the nspawn parent lands in its
// supervisor child, guest processes under payload. /proc/<pid>/root is the
// fallback for guests booted outside the wrapper — note the kernel resolves
// that symlink inside the guest's own mount namespace, so for a pivot_root'd
// guest it reads "/" and never matches; it only helps where the root is still
// visible as a host path.
func guestPID(rootfs string) string { return guestPIDIn("/proc", rootfs) }

// guestPIDIn is guestPID over an arbitrary procfs directory (tests).
func guestPIDIn(procDir, rootfs string) string {
	// 1. instance cgroup: every process under omloader-<machine>/payload is a
	//    guest process (systemd guests nest init.scope and services below it).
	cg := "/omloader-" + filepath.Base(rootfs) + "/payload"
	best, bestN := "", 0
	// 2. /proc/<pid>/root fallback (see above).
	want, err := filepath.EvalSymlinks(rootfs)
	if err != nil {
		want = rootfs
	}
	fallback := ""
	procs, err := os.ReadDir(procDir)
	if err != nil {
		return ""
	}
	for _, p := range procs {
		pid := p.Name()
		if pid == "self" || pid == "thread-self" || !isAllDigits(pid) {
			continue
		}
		if b, err := os.ReadFile(filepath.Join(procDir, pid, "cgroup")); err == nil {
			for _, ln := range strings.Split(string(b), "\n") {
				f := strings.SplitN(ln, ":", 3) // "hier:controllers:path"
				if len(f) == 3 && (f[2] == cg || strings.HasPrefix(f[2], cg+"/")) {
					if n, _ := strconv.Atoi(pid); best == "" || n < bestN {
						best, bestN = pid, n
					}
					break
				}
			}
		}
		if fallback == "" {
			if root, err := os.Readlink(filepath.Join(procDir, pid, "root")); err == nil && (root == want || strings.HasPrefix(root, want+"/")) {
				fallback = pid
			}
		}
	}
	if best != "" {
		return best
	}
	return fallback
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// shellVM is `shell` for a VM image: a running VM keeps its serial console on the terminal that started it, so
// attaching shows how to reach it (browser desktop, VNC, ssh, rdp); a stopped one is booted here.
func shellVM(image string, index int, cfg, ir, sr string, out, errw io.Writer) int {
	key := boot.SnapKey(image, index)
	if v, ok := readVMInfo(key); ok && running(key) {
		fmt.Fprintf(out, "VM %s is running (pid %d). Its serial console is on the terminal that started it; connect with:\n", key, v.PID)
		if v.Web != "" {
			fmt.Fprintf(out, "  desktop in your browser : %s\n", v.Web)
		}
		if v.VNC != "" {
			fmt.Fprintf(out, "  VNC client              : %s\n", v.VNC)
		}
		if v.Spice != "" {
			fmt.Fprintf(out, "  SPICE client            : %s\n", v.Spice)
		}
		fmt.Fprintf(out, "  ssh                     : %s   rdp: %s\n", v.SSH, v.RDP)
		if v.Pass != "" {
			fmt.Fprintf(out, "  desktop password        : %s\n", v.Pass)
		}
		return 0
	}
	a := []string{"--image", image, "--index", fmt.Sprint(index)}
	if cfg != "" {
		a = append(a, "-c", cfg)
	}
	if ir != "" {
		a = append(a, "--images-root", ir)
	}
	if sr != "" {
		a = append(a, "--snap-root", sr)
	}
	return runBootWSL(a, out, errw)
}
