// Command omloader: WSL boot adapter (boot-wsl).
//
// This is the WSL2 adaptation seam. Bare-metal omloader boots by handing the
// COW-overlay rootfs to the loader init, which switch_root's into it and exec's
// the guest init. Inside WSL2 you cannot switch_root away the WSL initramfs
// (that would tear down the WSL VM and cut the host link), so instead we build
// the exact same read-only squashfs base + overlayfs COW stack via
// boot.BuildPlan + boot.ExecuteOverlay and then launch the guest rootfs with
// systemd-nspawn, running on the shared WSL kernel in an isolated namespace.
// No docker daemon, no port mapping -- independent-system boot.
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
	"syscall"

	"omloader/internal/boot"
	"omloader/internal/config"
	"omloader/internal/snapmgr"
)

func init() {
	// Inside WSL every command (tui, boot-wsl, snapshot, shell) validates the
	// snapshot "image is in use" marker against the actual runtime: a guest
	// killed without a clean exit (terminal closed, SIGKILL) must not keep the
	// image locked until the WSL VM restarts. On bare metal there is no
	// /newroot/<key> instance layout and boot_id changes on every reboot, so
	// the probe stays unset there.
	if inWSL() {
		snapmgr.LiveProbe = func(key string) bool {
			return instanceBusy(filepath.Join("/newroot", key))
		}
	}
}

// instanceFlags registers the --instance flag (plus the hidden legacy -index
// numeric alias) on fl and returns the resolver: --instance wins, else -index
// > 0 in its string form, else "" (the default instance). -index stays out of
// the -h usage output.
func instanceFlags(fl *flag.FlagSet, errw io.Writer) func() string {
	sfx := fl.String("instance", "", `instance suffix ("" the default instance, a number, or a custom name): its snapshot tree, mount points and hostname become <image>-<suffix>`)
	idx := fl.Int("index", 0, "legacy alias for --instance (numeric)")
	fl.Usage = func() {
		var b strings.Builder
		fl.SetOutput(&b)
		fl.PrintDefaults()
		fl.SetOutput(errw)
		lines := strings.Split(b.String(), "\n")
		for i := 0; i < len(lines); i++ {
			if strings.HasPrefix(lines[i], "  -index") { // the hidden alias and its usage line
				i++
				continue
			}
			fmt.Fprintln(errw, lines[i])
		}
	}
	return func() string {
		if *sfx != "" {
			return *sfx
		}
		if *idx > 0 {
			return strconv.Itoa(*idx)
		}
		return ""
	}
}

func runBootWSL(args []string, out, errw io.Writer) int {
	fail := func(err error) int { fmt.Fprintln(errw, "error:", err); return 1 }
	fs := flag.NewFlagSet("boot-wsl", flag.ContinueOnError)
	fs.SetOutput(errw)
	image := fs.String("image", "", "image name")
	snap := fs.String("snapshot", "", "current (default) | base | <snapshot label>")
	eph := fs.Bool("ephemeral", false, "throwaway boot (nothing is kept)")
	ro := fs.Bool("ro", false, "boot the squashfs base read-only (no COW)")
	cfg := fs.String("c", "", "global omloader.yaml")
	ir := fs.String("images-root", "", "images root (default storage.images.path)")
	sr := fs.String("snap-root", "", "snapshots root (default storage.snapshots.path)")
	dataRoot := fs.String("data-root", "", "data volumes root")
	dry := fs.Bool("dry-run", false, "print the plan and nspawn command, change nothing")
	asRoot := fs.Bool("root", true, "run systemd-nspawn as the guest root user (set --root=false for a login shell)")
	nspawn := fs.String("nspawn", "systemd-nspawn", "systemd-nspawn binary (or --nspawn=echo to dry print)")
	bootFlag := fs.Bool("boot", false, "run the guest via systemd-nspawn --boot (systemd as PID 1). Default: run the adapter-computed guest init directly (works for systemd and busybox).")
	network := fs.String("network", "host", "network mode: host (shared WSL eth0, default) | veth (--network-veth) | none (--private-network)")
	acceptDefaults := fs.Bool("accept-defaults", false, "apply first-boot defaults without asking")
	instance := instanceFlags(fs, errw)
	if pos, err := parse(fs, args); err != nil || len(pos) > 0 {
		return 1
	}
	if *image == "" || strings.ContainsAny(*image, "/\\") || *image == ".." {
		return fail(fmt.Errorf("--image NAME required (no path separators)"))
	}
	suffix := instance()
	if err := snapmgr.CheckSuffix(suffix); err != nil {
		return fail(err)
	}
	g, err := config.Load(*cfg, "")
	if err != nil {
		return fail(err)
	}
	if *ir == "" {
		*ir = g.Config.Storage.Images.Path
	}
	if *sr == "" {
		*sr = g.Config.Storage.Snapshots.Path
	}
	dir := filepath.Join(*ir, *image)
	res, err := config.Load(*cfg, filepath.Join(dir, "image.yaml"))
	if err != nil {
		return fail(err)
	}
	if isVMImage(res) { // VM: QEMU/KVM, qcow2 snapshot chain (boot_wsl_vm.go)
		return runBootWSLVM(vmBoot{res: res, imageDir: dir, image: *image, suffix: suffix, snap: *snap, eph: *eph, dry: *dry, accept: *acceptDefaults || kernelArg("omloader.init") == "accept", snapRoot: *sr}, out, errw)
	}
	if res.Image.Snapshots.Mode != "overlayfs" {
		return fail(fmt.Errorf("boot-wsl requires overlayfs snapshot mode (image uses %q)", res.Image.Snapshots.Mode))
	}
	if *nspawn != "echo" { // preflight checks the real host tools; skip in dry-print mode
		if err := preflightBootWSL(*nspawn, dir); err != nil {
			return fail(err)
		}
	}

	ini, skipInit, err := boot.ResolveInit(&res.Config, boot.ImageHints{Templates: res.Image.LXDTemplates}, *image, dir,
		*acceptDefaults || kernelArg("omloader.init") == "accept", *dry)
	if err != nil {
		return fail(err)
	}
	// Multiple WSL distros share the same kernel, so several images may boot in
	// parallel (independent nspawn namespaces). The overlay/squashfs mounts must
	// therefore be unique: give each boot its own NewRoot, RunDir and SwitchFile,
	// named after the image and (for parallel instances of the same image) the
	// --instance suffix. Without this, two parallel boots collide on the fixed
	// mount points (the second fails with "/newroot is currently busy").
	//
	// Instance allocation: the default instance (suffix "") is the TUI's "boot
	// this image" entry, but a running container still holds /newroot/<image>
	// mounted and nspawn's directory lock on it — .#<image>.lck, the flock
	// nspawn's image_path_lock takes (a colliding second boot otherwise dies
	// with "Directory tree ... is currently busy" after stacking a second
	// overlay on the live one). So the default suffix means "first free slot":
	// advance past busy instances. An explicit --instance NAME is exact; a busy
	// one fails with a clear message.
	if instanceBusy(instanceRoot(*image, suffix)) {
		if suffix != "" {
			return fail(fmt.Errorf("instance %s of %s is already running (%s is busy); pass a free --instance NAME", suffix, *image, instanceRoot(*image, suffix)))
		}
		n := 1
		for instanceBusy(instanceRoot(*image, strconv.Itoa(n))) {
			n++
		}
		suffix = strconv.Itoa(n)
		fmt.Fprintf(errw, "note: %s instance 0 is already running; booting parallel instance %s (%s)\n", *image, suffix, instanceRoot(*image, suffix))
	}
	inst := ""
	if suffix != "" {
		inst = "-" + suffix
	}
	// Parallel instances of the same image each get their own snapshot tree
	// (snapmgr.Key: <image>-<suffix>), so a non-ephemeral --instance boot is
	// COW-safe and durable. --ephemeral just discards this instance's changes
	// on exit.
	if suffix != "" && !*eph {
		fmt.Fprintln(errw, "note: --instance NAME runs a parallel instance with its own snapshot tree (<image>-NAME); it is durable unless you add --ephemeral (discard changes on exit)")
	}
	o := boot.Options{Init: ini, SkipInit: skipInit, Hints: boot.ImageHints{Templates: res.Image.LXDTemplates},
		Image: *image, Instance: suffix, Snapshot: *snap, ImagesRoot: *ir, SnapRoot: *sr, Shell: "auto",
		DryRun: *dry, NoKexec: true, Container: true, Ephemeral: *eph, RO: *ro, NoInject: true,
		DataRoot: *dataRoot, Global: *cfg, Out: out, Warn: errw,
		NewRoot:    filepath.Join("/newroot", *image+inst),
		RunDir:     filepath.Join("/run/omloader", *image+inst),
		SwitchFile: filepath.Join("/run", "omloader-switch-"+*image+inst)}
	plan, err := boot.BuildPlan(o, res, dir)
	if err != nil {
		return fail(err)
	}
	var r boot.Runner = &boot.ExecRunner{}
	if *dry {
		r = &boot.DryRunner{Out: out}
	} else {
		CancelAutoCreate(out)
	}
	spec, err := boot.ExecuteOverlay(o, res, plan, r)
	if err != nil {
		return fail(err)
	}

	desc := "continuing live state"
	if plan.Ephemeral {
		desc = "ephemeral boot (nothing kept)"
	} else if plan.ReadOnly {
		desc = "read-only base (no COW)"
	}
	fmt.Fprintf(out, "omloader: boot-wsl %s: %s [layer %s]\n", *image, desc, plan.Target)
	if *dry {
		fmt.Fprintf(out, "root: %s\ninit: %s\n", spec.NewRoot, strings.Join(spec.Init, " "))
		return 0
	}
	if len(spec.Init) == 0 {
		spec.Init = []string{"/sbin/init"}
	}
	// In bare-metal omloader the loader init switch_root's into NewRoot and keeps
	// the mounts alive. Here we run nspawn (which mounts into its own namespace),
	// so after the guest exits we must tear the overlay stack back down in reverse
	// order, or stale mounts accumulate on the host.
	defer func() {
		root := spec.NewRoot
		children := []string{
			filepath.Join(root, "lib", "modules"),
			filepath.Join(root, ".omloader", "bin"),
			filepath.Join(root, ".omloader", "busybox"),
		}
		for _, c := range children {
			runMountOut("umount", "-lf", c)
		}
		runMountOut("umount", "-lf", root)
		// The squashfs base was mounted at RunDir/base, which is unique per image
		// (so parallel boots each tear down only their own mounts).
		runMountOut("umount", "-lf", filepath.Join(o.RunDir, "base"))
		// The guest has shut down and returned to the host, so this image is no
		// longer running: allow snapshot/revert again. The store key must match
		// MarkInUse's (ExecuteOverlay keys it snapmgr.Key(image, suffix)): clearing
		// the bare image key would decrement the default instance's refcount when a
		// parallel instance boots and exits.
		_ = (&snapmgr.Store{Root: *sr, Image: boot.SnapKey(*image, suffix)}).ClearInUse()
		// Best effort: drop this instance's cgroup subtree (payload +
		// supervisor + the instance cgroup itself; the wrapper moved the
		// nspawn parent in and it vacated to supervisor, so nothing of ours
		// holds processes). Leftover unit cgroups from the guest are purged
		// tree-wise; ones that refuse just linger until the next WSL restart.
		rmdirCgroupTree("/sys/fs/cgroup/omloader-" + filepath.Base(spec.NewRoot))
	}()
	return launchNspawn(out, errw, *nspawn, *bootFlag, *asRoot, *network, spec)
}

// instanceRoot is the rootfs mount point of an instance: /newroot/<image> for
// the default instance (suffix ""), /newroot/<image>-<suffix> otherwise
// (mirrors boot.Options.NewRoot).
func instanceRoot(image, suffix string) string {
	return filepath.Join("/newroot", snapmgr.Key(image, suffix))
}

// instanceBusy reports whether an instance slot is taken: either a live guest
// still has its rootfs mounted (the overlay stack), or nspawn's directory lock
// on it is held. The lock probe mirrors nspawn's own image_path_lock — it
// flocks .#<name>.lck beside the directory LOCK_EX|LOCK_NB and reads EBUSY as
// busy. The probe opens the lock file without creating it, so a free slot
// leaves no trace.
func instanceBusy(newRoot string) bool {
	if mountPointBusy(newRoot) {
		return true
	}
	lock := filepath.Join(filepath.Dir(newRoot), ".#"+filepath.Base(newRoot)+".lck")
	f, err := os.OpenFile(lock, os.O_RDONLY, 0)
	if err != nil {
		return false // no lock file: this slot never booted (or was cleaned up)
	}
	defer f.Close()
	return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil
}

// mountPointBusy reports whether mountPoint is a current mount point (exact
// match on the mount table's mount-point column — a substring test would
// confuse parallel instances, /newroot/img-1 containing /newroot/img).
func mountPointBusy(mountPoint string) bool {
	b, err := os.ReadFile("/proc/mounts")
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) >= 2 && f[1] == mountPoint {
			return true
		}
	}
	return false
}

// enterInstanceCgroup prepares the per-instance cgroup /sys/fs/cgroup/omloader-
// <machine> and returns its path ("" = no cgroup2 hierarchy, nothing to do).
// It must stay process-free: launchNspawn's sh wrapper moves the nspawn parent
// into it, create_subcgroup then derives <cg>/payload and <cg>/supervisor and
// re-enables controllers afterwards — which a process in the cgroup would
// block (no-internal-process rule, EBUSY both directions). A leftover
// directory from a crashed boot may still carry enabled subtree controllers;
// disable them best effort so the wrapper's move cannot hit EBUSY.
func enterInstanceCgroup(machine string) (string, error) {
	const cgRoot = "/sys/fs/cgroup"
	if _, err := os.Stat(cgRoot + "/cgroup.controllers"); err != nil {
		return "", nil // no cgroup2 unified hierarchy: nothing to do
	}
	dir := cgRoot + "/omloader-" + machine
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	// Residue from a previous boot of this instance: the guest's systemd
	// leaves <cg>/payload/init.scope (and its unit cgroups) behind, with
	// controllers enabled in the subtree. A payload directory whose
	// subtree_control is populated would make nspawn's create_subcgroup
	// attach EBUSY (no-internal-process), so purge the whole tree first,
	// then disable whatever is left enabled in the instance cgroup itself
	// (nspawn's cg_enable populates it on every boot).
	rmdirCgroupTree(dir + "/payload")
	rmdirCgroupTree(dir + "/supervisor")
	disableCgroupSubtree(dir)
	return dir, nil
}

// disableCgroupSubtree disables all controllers enabled in dir's
// subtree_control (best effort).
func disableCgroupSubtree(dir string) {
	b, err := os.ReadFile(dir + "/cgroup.subtree_control")
	if err != nil {
		return
	}
	var dis []string
	for _, c := range strings.Fields(string(b)) {
		dis = append(dis, "-"+c)
	}
	if len(dis) > 0 {
		os.WriteFile(dir+"/cgroup.subtree_control", []byte(strings.Join(dis, " ")), 0o644)
	}
}

// rmdirCgroupTree removes a cgroup subtree best effort: recurse into children
// first (deepest first), disable each level's subtree controllers on the way
// out, then rmdir the directory. Missing directories and cgroups that still
// hold processes (a crashed boot whose guest never exited) are left alone.
func rmdirCgroupTree(dir string) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range ents {
		if e.IsDir() {
			rmdirCgroupTree(filepath.Join(dir, e.Name()))
		}
	}
	disableCgroupSubtree(dir)
	_ = syscall.Rmdir(dir)
}

// launchNspawn runs systemd-nspawn into the mounted overlay rootfs. It returns
// the exit code of the nspawn process (0 = guest exited cleanly).
func launchNspawn(out, errw io.Writer, nspawnBin string, bootFlag, asRoot bool, netMode string, spec *boot.SwitchSpec) int {
	args := []string{"--directory", spec.NewRoot}
	// Bypass the system bus and machine registration. The minimal WSL distro has
	// no D-Bus/systemd, so nspawn's default transient-scope + machined
	// registration would fail ("Failed to open system bus"). --register=no
	// --keep-unit is the documented combo (man systemd-nspawn) that skips
	// sd_bus_default_system, the scope allocation, and machined entirely.
	// Side effect: --slice=/--property= go inert (we don't use them). The cgroup
	// controller probe still runs in this parent process, which is why the distro
	// also needs a clean /proc/1/cgroup (WSL: [wsl2] isolateDistroCgroup=false).
	args = append(args, "--register=no", "--keep-unit")
	// Newer nspawn warns that its default socket-family allowlist will shrink;
	// "~" (deny nothing) keeps today's unrestricted behaviour and silences it.
	// Older nspawn lacks the option, so only pass it when supported.
	if nspawnHasOption(nspawnBin, "--restrict-address-families") {
		args = append(args, "--restrict-address-families=~")
	}
	if bootFlag {
		args = append(args, "--boot")
	}
	if !asRoot {
		args = append(args, "-U", "--user", "0")
	}
	switch netMode {
	case "none":
		args = append(args, "--private-network")
	case "veth":
		args = append(args, "--network-veth")
	default: // host: shared WSL network stack (eth0) — the default and the WSL-native shape
	}
	// Per-instance cgroup: nspawn's create_subcgroup (nspawn-cgroup.c) derives
	// the container's cgroup from the caller's own cgroup path —
	// <caller>/payload plus <caller>/supervisor. Every boot on this distro
	// runs from the root cgroup, so all concurrent --keep-unit nspawns resolve
	// the same "/payload" and the second one dies with "Failed to create
	// /payload subcgroup: Device or resource busy". No flag overrides the
	// path (--property=/--slice= are inert under --keep-unit), so the caller's
	// cgroup is the only lever: give each instance its own, and have the
	// nspawn parent move itself into it (the sh wrapper below does so with
	// $$). The instance cgroup itself stays process-free — cgroup v2's
	// no-internal-process rule forbids a cgroup from holding processes AND
	// delegating controllers to its children at once (both directions EBUSY)
	// — so nspawn's own controller-enable step (create_subcgroup's final
	// cg_enable, which runs after the parent has vacated to <cg>/supervisor)
	// succeeds and payload gets the full controller set. The container child
	// keeps the default cgroup namespace: its view was fixed at clone time
	// (the instance cgroup), so the guest still sees a clean /payload.
	cgDir, cgErr := enterInstanceCgroup(filepath.Base(spec.NewRoot))
	if cgErr != nil {
		fmt.Fprintf(errw, "warning: instance cgroup: %v (continuing without it)\n", cgErr)
	}
	env := append(os.Environ(), "OMLOADER=wsl", "WSL_BOOT=omloader")
	args = append(args, "--")
	args = append(args, spec.Init...)
	if nspawnBin == "echo" {
		fmt.Fprintf(out, "systemd-nspawn %s\n", strings.Join(args, " "))
		return 0
	}
	// The wrapper moves the nspawn parent (not this process) into the
	// instance cgroup before exec. Best effort: a failed move just means
	// this boot races the root /payload cgroup like before.
	run := exec.Command(nspawnBin, args...)
	if cgDir != "" {
		run = exec.Command("/bin/sh", append([]string{"-c",
			`echo $$ > ` + cgDir + `/cgroup.procs 2>/dev/null; exec "$0" "$@"`,
			nspawnBin}, args...)...)
	}
	run.Stdin = os.Stdin
	run.Stdout = out
	run.Stderr = errw
	run.Env = env
	if err := run.Run(); err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			return ee.ExitCode()
		}
		return failWsl(errw, err)
	}
	return 0
}

func failWsl(errw io.Writer, err error) int {
	fmt.Fprintln(errw, "error:", err)
	return 1
}

// runMountOut runs umount and discards the result (best-effort teardown).
func runMountOut(name string, args ...string) {
	_ = exec.Command(name, args...).Run()
}

// inWSL reports whether we are running inside a WSL2 environment (the boot-wsl
// path applies, not the bare-metal switch_root path). Detected via the WSL
// interop marker on the kernel command line and the /proc/version string.
func inWSL() bool {
	if b, err := os.ReadFile("/proc/version"); err == nil {
		if i := strings.Index(string(b), "microsoft-standard-WSL"); i > 0 || strings.Index(string(b), "WSL2") > 0 {
			return true
		}
	}
	if b, err := os.ReadFile("/proc/cmdline"); err == nil {
		if strings.Contains(string(b), "WSL_INTEROP") || strings.Contains(string(b), "wsl") {
			return true
		}
	}
	return false
}

// nspawnHasOption reports whether `nspawn --help` lists the option.
func nspawnHasOption(bin, opt string) bool {
	b, err := exec.Command(bin, "--help").CombinedOutput()
	return err == nil && strings.Contains(string(b), opt)
}
