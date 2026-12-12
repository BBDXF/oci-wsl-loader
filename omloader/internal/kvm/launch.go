package kvm

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"omloader/internal/boot"
	"omloader/internal/config"
	"omloader/internal/kvm/devdcfg"
	"omloader/internal/snapmgr"
)

// RunBoot launches a kvm-vm image (called from cmd/omloader runBoot when the image type is kvm-vm) and returns the exit code.
func RunBoot(a BootArgs, out, errw io.Writer) int {
	e := NewEnv(out, errw)
	if !a.DryRun {
		defer e.WatchHost()()
	}
	return e.Run(a)
}

// Prepared is everything resolved before the first side effect (what --dry-run prints).
type Prepared struct {
	A        BootArgs
	Res      *config.Resolved
	Img      config.KVMImage // resolved
	Host     config.KVMHost
	Detected Detected
	Plan     Plan
	BP       *boot.Plan
	Accel    string
	Headless bool
	Local    bool // display local wanted (even if headless fell back)
	Run      string
	ImageDir string
	Device   string
	NVRAM    string
	Share    string // virtiofsd socket ("" = off)
	ShareDir string
	VNC      bool
	Cmd      Cmdline
	Devd     devdcfg.Config
	Notes    []string
}

func atoiMiB(s string) (int, error) {
	if s == "" || s == "auto" {
		return 0, nil
	}
	b, err := config.ParseSize(s)
	if err != nil {
		return 0, err
	}
	return int(b >> 20), nil
}

// Prepare resolves config, plan, snapshot plan, command line and devd.json. It changes nothing on disk except what
// boot.BuildPlan does for a non-dry run (garbage-collect leftover ephemeral nodes).
func (e *Env) Prepare(a BootArgs) (*Prepared, error) {
	imageDir := filepath.Join(a.ImagesRoot, a.Image)
	res, err := config.Load(a.ConfigPath, filepath.Join(imageDir, "image.yaml"))
	if err != nil {
		return nil, err
	}
	if res.Image == nil || res.Image.Type != config.TypeKVMVM {
		return nil, fmt.Errorf("image %s is not a kvm-vm image", a.Image)
	}
	host := res.Config.KVM
	if !host.Enabled {
		return nil, fmt.Errorf("kvm-vm is disabled (kvm.enabled: false in boot.yaml)")
	}
	raw := res.Image.KVMOrDefault()
	img := raw.Resolved()
	p := &Prepared{A: a, Res: res, Img: img, Host: host, ImageDir: imageDir, Run: filepath.Join(e.runRoot(), a.Image)}

	// display
	mode := img.Display.Mode
	if mode == "" {
		mode = host.Display.Mode
	}
	p.Local = mode == "" || mode == string(DisplayLocal)
	p.Headless = !p.Local
	if p.Local {
		if g, _ := filepathGlob(e.path("/dev/dri/card*")); len(g) == 0 || os.Getenv("OMLOADER_KVM_HEADLESS") == "1" {
			p.Headless = true
			p.Notes = append(p.Notes, "no local display available: running headless (VNC/QMP only)")
		}
	}
	p.VNC = host.DebugVNC.Enabled
	if v := img.Display.DebugVNC.Enabled; v != nil {
		p.VNC = *v
	}
	if p.VNC && img.Display.DebugVNC.Bind == "" {
		p.Img.Display.DebugVNC.Bind = host.DebugVNC.Bind
	}
	p.Accel = "kvm"
	if img.Debug.Accel == "tcg" {
		p.Accel = "tcg"
	}

	// resources
	det, err := Detect(e.Root)
	if err != nil {
		return nil, err
	}
	p.Detected = det
	rc := ResourceCfg{VCPUs: int(host.Resources.VCPUs), ReserveThreads: -1, Governor: host.Resources.Governor}
	if v := int(img.Resources.VCPUs); v > 0 {
		rc.VCPUs = v
	}
	if r := int(img.Resources.ReserveThreads); r > 0 {
		rc.ReserveThreads = r
	} else if r := int(host.Resources.ReserveThreads); r > 0 {
		rc.ReserveThreads = r
	}
	if g := img.Resources.Governor; g != "" {
		rc.Governor = g
	}
	mem := img.Memory
	if mem == "" {
		mem = host.Resources.Memory
	}
	if rc.MemMiB, err = atoiMiB(mem); err != nil {
		return nil, fmt.Errorf("memory: %w", err)
	}
	if p.Plan, err = MakePlanX(det, rc, PlanExtra{GUI: !p.Headless, Sockets: int(img.CPU.Sockets), Cores: int(img.CPU.Cores), Threads: int(img.CPU.Threads)}); err != nil {
		return nil, err
	}

	// snapshot stack (no kexec: same plan as lxd-vm)
	bo := boot.Options{Image: a.Image, Snapshot: a.Snapshot, Ephemeral: a.Ephemeral, ImagesRoot: a.ImagesRoot, SnapRoot: a.SnapRoot, DryRun: a.DryRun, RO: a.RO}
	if p.BP, err = boot.BuildPlan(bo, res, imageDir); err != nil {
		return nil, err
	}
	if n := len(p.BP.Layers); n > 0 {
		p.Device = "/dev/mapper/" + p.BP.Layers[n-1].DMName
		p.NVRAM = NVRAMPath(snapmgr.StateDirOf(a.SnapRoot, a.Image, p.BP.Target))
	} else { // base read-only
		p.Device = "/dev/mapper/oml-" + a.Image + "-base"
		p.NVRAM = filepath.Join(p.Run, "state-ro", NVRAMFile)
	}
	if img.Shares.Folder.Enabled {
		p.Share, p.ShareDir = filepath.Join(p.Run, "virtiofsd.sock"), ShareDir(a.ImagesRoot)
	}

	// qemu command line
	aio := img.Disk.AIO
	if b, err := os.ReadFile(e.path("/proc/sys/kernel/io_uring_disabled")); err == nil && strings.TrimSpace(string(b)) == "2" && aio == "io_uring" {
		aio = "native"
	}
	spec := QemuSpec{Name: a.Image, Img: p.Img, Host: host, Plan: p.Plan, Device: p.Device, ReadOnly: p.BP.ReadOnly, ImageDir: imageDir, RunDir: p.Run,
		Accel: p.Accel, AIO: aio, Headless: p.Headless, NVRAM: p.NVRAM, ShareSock: p.Share, VNCEnabled: p.VNC,
		VNCSecretFile: filepath.Join(p.Run, "vnc.pw"), Cage: p.Local}
	if img.Firmware == "uefi" {
		if spec.OVMFCode = e.OVMFCode(img.SecureBoot); spec.OVMFCode == "" {
			spec.OVMFCode = "<OVMF_CODE not installed>"
		}
	}
	if p.Cmd, err = BuildQemu(spec); err != nil {
		return nil, err
	}
	p.Devd = e.BuildDevd(p)
	return p, nil
}

func (e *Env) runRoot() string {
	if e.RunRoot != "" {
		return e.RunRoot
	}
	return RunRoot
}

// BuildDevd derives devd.json from the resolved config (INVARIANT: devd only ever starts after QEMU's QMP socket is up).
func (e *Env) BuildDevd(p *Prepared) devdcfg.Config {
	img, host := p.Img, p.Host
	c := devdcfg.Config{QMP: filepath.Join(p.Run, "qmp.sock"),
		XHCI:    devdcfg.XHCI{ID: XHCIID, P2: img.Devices.USB.XHCI.P2, P3: img.Devices.USB.XHCI.P3},
		HID:     devdcfg.HID{Mode: string(ResolveHID(HIDMode(img.Devices.Input.HID), DisplayLocal))},
		Hotkeys: devdcfg.Hotkeys{ForceStop: host.Hotkeys.ForceStop}}
	mid := ""
	if b, err := os.ReadFile(e.path("/sys/class/dmi/id/product_uuid")); err == nil {
		mid = strings.TrimSpace(string(b))
	}
	policy, table, excludes := config.ResolvePortsPolicy(img, host, mid)
	c.Ports.Policy = policy
	if policy == "table" {
		for _, t := range table {
			c.Ports.Table = append(c.Ports.Table, devdcfg.Port{Name: t.Name, HostPorts: t.HostPorts, GuestSlot: t.GuestSlot, Optout: t.OptOut})
		}
	} else {
		c.Ports.Excludes = excludes
	}
	seen := map[string]bool{}
	add := func(dst *[]string, path string) {
		if d := e.devOf(path); d != "" && !seen[d] {
			seen[d] = true
			*dst = append(*dst, d)
		}
	}
	add(&c.Exclude.BootDevs, "/")
	add(&c.Exclude.StoreDevs, p.A.ImagesRoot)
	add(&c.Exclude.StoreDevs, p.A.SnapRoot)
	if p.BP != nil {
		add(&c.Exclude.StoreDevs, p.BP.BaseFile)
	}
	c.Defaults()
	return c
}

// Report prints the dry-run output: plan, snapshot stack, state, command line and devd.json.
func (p *Prepared) Report(w io.Writer, checks []Check) {
	fmt.Fprintf(w, "== kvm-vm %s (profile %s, firmware %s, %s) ==\n", p.A.Image, p.Img.Profile, p.Img.Firmware, p.Accel)
	for _, c := range checks {
		fmt.Fprintln(w, c)
	}
	fmt.Fprintf(w, "-- resource plan (host: %d threads / %d cores / %d sockets, %d MiB available)\n%s", p.Detected.Threads, p.Detected.Cores, p.Detected.Sockets, p.Detected.MemAvailMiB, p.Plan.Format())
	for _, n := range p.Notes {
		fmt.Fprintf(w, "note:     %s\n", n)
	}
	fmt.Fprintf(w, "-- snapshot stack: base %s", p.BP.BaseFile)
	if p.BP.BaseSquash {
		fmt.Fprint(w, " (raw-squashfs, mounted read-only)")
	}
	switch {
	case p.BP.ReadOnly:
		fmt.Fprintln(w, "\n   read-only base (no COW)")
	default:
		desc := "live"
		if p.BP.Ephemeral {
			desc = "ephemeral (discarded afterwards)"
		}
		fmt.Fprintf(w, "\n   target node %s [%s]\n", p.BP.Target, desc)
		for _, l := range p.BP.Layers {
			fmt.Fprintf(w, "   layer %s -> %s\n", l.DMName, l.CowFile)
		}
	}
	fmt.Fprintf(w, "   device %s\n", p.Device)
	if p.Img.Firmware == "uefi" {
		fmt.Fprintf(w, "-- NVRAM: %s (seeded from the nearest ancestor, else image firmware/OVMF_VARS.base.fd, else the distro template)\n", p.NVRAM)
	}
	fmt.Fprintf(w, "-- command line\n%s\n", p.Cmd)
	for _, x := range p.Cmd.Warn {
		fmt.Fprintf(w, "warning: %s\n", x)
	}
	b, _ := json.MarshalIndent(p.Devd, "", "  ")
	fmt.Fprintf(w, "-- devd.json (devd starts only after the VM's QMP socket is ready; nothing is forwarded before)\n%s\n", b)
}

// ---- the run ----

type cleanupStep struct {
	name string
	fn   func()
}

// Run performs the whole launch; the return value is the process exit code.
func (e *Env) Run(a BootArgs) int {
	fail := func(err error) int { fmt.Fprintln(e.Err, "error:", err); return 1 }
	// preflight needs the image config; Prepare re-loads it (cheap) after the add-on may have been attached
	imageDir := filepath.Join(a.ImagesRoot, a.Image)
	res, err := config.Load(a.ConfigPath, filepath.Join(imageDir, "image.yaml"))
	if err != nil {
		return fail(err)
	}
	if res.Image == nil || res.Image.Type != config.TypeKVMVM {
		return fail(fmt.Errorf("image %s is not a kvm-vm image", a.Image))
	}
	img0 := res.Image.KVMOrDefault().Resolved()
	pre := PreflightOpts{Img: img0, Accel: "kvm", Local: res.Config.KVM.Display.Mode != "vfio", Share: img0.Shares.Folder.Enabled, DryRun: a.DryRun}
	if img0.Debug.Accel == "tcg" {
		pre.Accel = "tcg"
	}
	checks := e.Preflight(pre)
	if a.DryRun {
		p, err := e.Prepare(a)
		if err != nil {
			return fail(err)
		}
		p.Report(e.Out, checks)
		return 0
	}
	for _, c := range checks {
		if c.Status != "ok" {
			fmt.Fprintln(e.Err, c)
		}
	}
	if Failed(checks) {
		return fail(fmt.Errorf("preflight failed (see above; `omloader kvm doctor` has details)"))
	}
	p, err := e.Prepare(a)
	if err != nil {
		return fail(err)
	}
	return e.launch(p)
}

func (e *Env) launch(p *Prepared) int {
	a := p.A
	var steps []cleanupStep
	push := func(n string, f func()) { steps = append(steps, cleanupStep{n, f}) }
	cleaned := false
	cleanup := func() {
		if cleaned {
			return
		}
		cleaned = true
		for i := len(steps) - 1; i >= 0; i-- {
			steps[i].fn()
		}
	}
	defer cleanup()
	fail := func(f string, v ...any) int {
		fmt.Fprintf(e.Err, "error: "+f+"\n", v...)
		writeResult(p.Run, 1)
		return 1
	}

	if err := os.MkdirAll(p.Run, 0o755); err != nil {
		return fail("%v", err)
	}
	// one launcher per image
	lock, err := os.OpenFile(filepath.Join(p.Run, "launch.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return fail("%v", err)
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lock.Close()
		return fail("image %s is already running", a.Image)
	}
	push("unlock", func() { lock.Close() })

	// verification stamp (no re-hash of a huge base on every boot)
	if note, err := VerifyBase(filepath.Join(a.SnapRoot, a.Image, BaseVerifiedRel), p.BP.BaseFile, p.Res.Image.SHA256, p.Res.Config.Verify.BaseChecksum, nil); err != nil {
		return fail("%v", err)
	} else if note != "" {
		fmt.Fprintln(e.Out, "omloader: "+note)
	}
	if m := snapmgr.SpaceWarning(a.SnapRoot, nil); m != "" {
		fmt.Fprintln(e.Err, m)
	}
	for _, n := range append(append([]string{}, p.Notes...), p.Plan.Notes...) {
		fmt.Fprintln(e.Err, "note: "+n)
	}
	for _, w := range p.Cmd.Warn {
		fmt.Fprintln(e.Err, "warning: "+w)
	}

	// tree + COW files + state sidecar
	if p.BP.NewTree {
		if err := os.MkdirAll(filepath.Dir(p.BP.TreePath), 0o755); err != nil {
			return fail("%v", err)
		}
		if err := p.BP.Tree.Save(p.BP.TreePath); err != nil {
			return fail("%v", err)
		}
	}
	var layers []boot.StackLayer
	for _, l := range p.BP.Layers {
		if _, serr := os.Stat(l.CowFile); os.IsNotExist(serr) {
			if _, err := e.R.Run("truncate", "-s", fmt.Sprint(p.BP.BaseSize), l.CowFile); err != nil {
				return fail("%v", err)
			}
		}
		layers = append(layers, boot.StackLayer{DMName: l.DMName, Cow: l.CowFile})
	}
	if p.Img.Firmware == "uefi" {
		fb := []string{filepath.Join(p.ImageDir, "firmware", "OVMF_VARS.base.fd"), e.OVMFVarsTemplate(p.Img.SecureBoot)}
		if fb[1] != "" {
			fb[1] = e.path(fb[1]) // (identity unless the probe root is relocated for tests)
		}
		if p.BP.Target != "" {
			if _, _, err := snapmgr.SeedState(p.BP.Tree, a.SnapRoot, a.Image, p.BP.Target, fb...); err != nil {
				return fail("NVRAM state of %s: %v", p.BP.Target, err)
			}
		} else { // read-only base: throwaway VARS copy under /run
			if err := os.MkdirAll(filepath.Dir(p.NVRAM), 0o755); err != nil {
				return fail("%v", err)
			}
			ok := false
			for _, f := range fb {
				if f != "" && snapmgr.CopyFile(f, p.NVRAM) == nil {
					ok = true
					break
				}
			}
			if !ok {
				return fail("no OVMF VARS template for the read-only boot")
			}
		}
	}

	// host tuning (restore.json is written before the first change)
	if notes, err := e.SetGovernor(restoreFile(p.Run), p.Plan.Governor); err != nil {
		fmt.Fprintf(e.Err, "warning: governor: %v\n", err)
	} else {
		for _, n := range notes {
			fmt.Fprintln(e.Err, "note: "+n)
		}
	}
	push("restore host", func() {
		for _, err := range e.RestoreHost(restoreFile(p.Run)) {
			fmt.Fprintf(e.Err, "warning: restore: %v\n", err)
		}
	})

	// dm stack
	baseDev, undoSq := p.BP.BaseFile, func() {}
	if p.BP.BaseSquash {
		var serr error
		if baseDev, undoSq, serr = boot.MountSquashBase(e.R, p.BP.BaseFile, "/run/omloader/base-"+a.Image, false); serr != nil {
			return fail("%v", serr)
		}
	}
	stack, err := boot.AssembleStack(e.R, baseDev, "oml-"+a.Image+"-base", p.BP.Sectors, layers, boot.StackOptions{DirectIO: true})
	if err != nil {
		undoSq()
		return fail("dm stack: %v", err)
	}
	stack.Undo = undoSq
	push("dm stack", func() {
		stack.Teardown(e.R, func(d time.Duration) { <-e.Clock.After(d) }, func(s string) {
			fmt.Fprintf(e.Err, "warning: dm teardown: %s (the device may stay busy until reboot)\n", s)
		})
	})
	if stack.Final != p.Device {
		return fail("internal: dm device %s != planned %s", stack.Final, p.Device)
	}

	// small files for qemu/devd
	if p.VNC {
		pw := p.Img.Display.DebugVNC.Password
		if pw == "" {
			pw = e.Rand()
			fmt.Fprintf(e.Out, "omloader: debug VNC on 127.0.0.1:5900, random password in %s\n", filepath.Join(p.Run, "vnc.pw"))
		}
		if err := os.WriteFile(filepath.Join(p.Run, "vnc.pw"), []byte(pw), 0o600); err != nil {
			return fail("%v", err)
		}
	}
	if p.Local && !p.Headless {
		os.MkdirAll(filepath.Join(p.Run, "xdg"), 0o700)
	}
	if err := devdcfg.Save(devdFile(p.Run), &p.Devd); err != nil {
		return fail("devd.json: %v", err)
	}
	if b, err := json.MarshalIndent(p.Plan, "", "  "); err == nil {
		os.WriteFile(filepath.Join(p.Run, "plan.json"), b, 0o644)
	}

	// virtiofsd
	if p.Share != "" {
		os.MkdirAll(p.ShareDir, 0o755)
		vp, err := e.startVirtiofsd(p)
		if err != nil {
			return fail("virtiofsd: %v", err)
		}
		push("virtiofsd", func() { e.stop(vp, syscall.SIGTERM, 5*time.Second) })
	}

	// QEMU
	spec := ProcSpec{Name: "qemu", Argv: p.Cmd.Argv, Env: p.Cmd.Env, LogFile: filepath.Join(p.Run, "qemu.log"), Stdin: p.Local && !p.Headless, Stdout: p.Img.Debug.Kernel != ""}
	qp, err := e.Procs.Start(spec)
	if err != nil {
		return fail("starting qemu: %v", err)
	}
	qemuExited := false
	push("qemu", func() {
		if !qemuExited {
			if pid := e.qemuPID(p, qp); pid > 0 {
				e.KillPID(pid, syscall.SIGKILL)
			}
			e.stop(qp, syscall.SIGKILL, 5*time.Second)
		}
	})
	qmpSock, ctlSock := filepath.Join(p.Run, "qmp.sock"), filepath.Join(p.Run, "qmp-ctl.sock")
	ctl, err := e.waitQMP(qp, qmpSock, ctlSock, &qemuExited)
	if err != nil {
		return fail("%v\n%s", err, tail(filepath.Join(p.Run, "qemu.log"), 15))
	}
	push("qmp session", func() { ctl.Close() })

	// devd: only now that a VM is running
	var devd Proc
	var devdDone <-chan error
	dspec := ProcSpec{Name: "devd", Argv: []string{e.SelfBin, "devd", "run", "--config", devdFile(p.Run), "--pid", strconv.Itoa(e.qemuPID(p, qp))}, LogFile: filepath.Join(p.Run, "devd.log")}
	if devd, err = e.Procs.Start(dspec); err != nil {
		fmt.Fprintf(e.Err, "warning: devd did not start (%v): USB forwarding is off for this session\n", err)
	} else {
		devdDone = devd.Done()
	}
	devdRestore := func() {
		if _, err := e.R.Run(e.SelfBin, "devd", "restore", "--run-dir", p.Run); err != nil {
			fmt.Fprintf(e.Err, "warning: devd restore: %v\n", err)
		}
	}
	push("devd", func() {
		if devd != nil {
			e.stop(devd, syscall.SIGTERM, 10*time.Second)
		}
		devdRestore()
	})

	// logind would otherwise power the whole loader off on the power key (found by e2e-kvm): hold a handle-power-key inhibitor for the
	// session; the launcher's own evdev watch turns the key into ACPI powerdown of the guest.
	if _, lerr := e.LookPath("systemd-inhibit"); lerr == nil {
		if ip, ierr := e.Procs.Start(ProcSpec{Name: "inhibit", Argv: []string{"systemd-inhibit", "--what=handle-power-key:handle-reboot-key", "--who=omloader", "--why=kvm-vm " + a.Image + " is running", "--mode=block", "sleep", "infinity"}, LogFile: filepath.Join(p.Run, "inhibit.log")}); ierr == nil {
			push("power-key inhibitor", func() { e.stop(ip, syscall.SIGTERM, 3*time.Second) })
		}
	}

	// monitor
	crashed := e.monitor(p, qp, ctl, &qemuExited, devdDone, devdRestore)
	cleanup()
	return e.finish(p, crashed)
}

// restoreFile / devdFile / resultFile are the contract file names (RestorePath/DevdConfigPath/ResultPath) below a possibly test-relocated run dir.
func restoreFile(run string) string { return filepath.Join(run, "restore.json") }
func devdFile(run string) string    { return filepath.Join(run, "devd.json") }
func resultFile(run string) string  { return filepath.Join(run, "result") }

// writeResult records the machine-readable one-line outcome in the run dir (ResultPath contract), best-effort:
// "ok\n" on success, else "fail rc=<n>: <last qemu.log line>\n" (the reason is omitted when the log is gone/empty).
func writeResult(run string, rc int) {
	msg := "ok\n"
	if rc != 0 {
		msg = fmt.Sprintf("fail rc=%d", rc)
		if l := lastLine(filepath.Join(run, "qemu.log")); l != "" {
			msg += ": " + l
		}
		msg += "\n"
	}
	os.WriteFile(resultFile(run), []byte(msg), 0o644)
}

// lastLine returns the last non-empty trimmed line of a file ("" when unreadable/absent).
func lastLine(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	ls := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	for i := len(ls) - 1; i >= 0; i-- {
		if l := strings.TrimSpace(ls[i]); l != "" {
			return l
		}
	}
	return ""
}

func tail(path string, n int) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	l := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	if len(l) > n {
		l = l[len(l)-n:]
	}
	return strings.Join(l, "\n")
}

// qemuPID: the QEMU process itself (qemu.pid), which differs from the started process when cage wraps it.
func (e *Env) qemuPID(p *Prepared, qp Proc) int {
	if b, err := os.ReadFile(filepath.Join(p.Run, "qemu.pid")); err == nil {
		if n, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && n > 0 {
			return n
		}
	}
	return qp.Pid()
}

// waitDone waits up to d for pr to exit (an already-exited process always wins over the timer).
func (e *Env) waitDone(pr Proc, d time.Duration) bool {
	select {
	case <-pr.Done():
		return true
	default:
	}
	select {
	case <-pr.Done():
		return true
	case <-e.Clock.After(d):
		return false
	}
}

// stop signals pr and waits up to d (then SIGKILL).
func (e *Env) stop(pr Proc, sig syscall.Signal, d time.Duration) {
	select {
	case <-pr.Done():
		return
	default:
	}
	pr.Signal(sig)
	if !e.waitDone(pr, d) {
		pr.Signal(syscall.SIGKILL)
		e.waitDone(pr, d)
	}
}

func (e *Env) startVirtiofsd(p *Prepared) (Proc, error) {
	var lastErr error
	for _, sb := range []string{"chroot", "none"} {
		os.Remove(p.Share)
		argv := VirtiofsdArgv(e.findVirtiofsd(), p.Share, p.ShareDir, p.Img.Shares.Folder.Readonly, sb)
		pr, err := e.Procs.Start(ProcSpec{Name: "virtiofsd", Argv: argv, LogFile: filepath.Join(p.Run, "virtiofsd.log")})
		if err != nil {
			return nil, err
		}
		for i := 0; i < 50; i++ {
			if _, err := os.Stat(p.Share); err == nil {
				return pr, nil
			}
			select {
			case derr := <-pr.Done():
				lastErr = fmt.Errorf("exited early with sandbox=%s (%v): %s", sb, derr, tail(filepath.Join(p.Run, "virtiofsd.log"), 5))
				i = 1 << 30
			case <-e.Clock.After(100 * time.Millisecond):
			}
		}
		if lastErr == nil {
			e.stop(pr, syscall.SIGTERM, time.Second)
			lastErr = fmt.Errorf("socket %s did not appear", p.Share)
		}
		if sb == "chroot" {
			fmt.Fprintf(e.Err, "warning: virtiofsd: %v; retrying with sandbox=none\n", lastErr)
			lastErr = nil
		}
	}
	return nil, lastErr
}

// waitQMP waits until both sockets answer (qmp.sock for devd, qmp-ctl.sock for us); returns the control session.
func (e *Env) waitQMP(qp Proc, qmpSock, ctlSock string, exited *bool) (QMPConn, error) {
	const tries = 150 // × 200 ms = 30 s
	var last error
	var ctl QMPConn
	for i := 0; i < tries; i++ {
		select {
		case err := <-qp.Done():
			*exited = true
			return nil, fmt.Errorf("qemu exited before QMP was ready (%v)", err)
		default:
		}
		if ctl == nil {
			if c, err := e.QMP(ctlSock); err == nil {
				ctl = c
			} else {
				last = err
			}
		}
		if ctl != nil {
			// devd's socket: a throw-away session proves it is up (short session; QEMU serves one client at a time)
			if c, err := e.QMP(qmpSock); err == nil {
				c.Close()
				return ctl, nil
			} else {
				last = err
			}
		}
		select {
		case err := <-qp.Done():
			*exited = true
			return nil, fmt.Errorf("qemu exited before QMP was ready (%v)", err)
		case <-e.Clock.After(200 * time.Millisecond):
		}
	}
	if ctl != nil {
		ctl.Close()
	}
	return nil, fmt.Errorf("QMP socket not ready after %ds: %v", tries/5, last)
}

// monitor runs until QEMU (or cage) exits; returns true when it ended abnormally (crash / forced kill).
func (e *Env) monitor(p *Prepared, qp Proc, ctl QMPConn, exited *bool, devdDone <-chan error, devdRestore func()) (crashed bool) {
	events := ctl.Events()
	stopSecs := p.Img.Exit.StopTimeoutSec
	var timeout <-chan time.Time
	stage := 0 // 0 running, 1 powerdown sent, 2 quit sent
	forced := false
	powerdown := func() {
		if stage >= 1 {
			return
		}
		stage = 1
		if _, err := ctl.Execute("system_powerdown", nil); err != nil {
			fmt.Fprintf(e.Err, "warning: system_powerdown: %v\n", err)
		}
		timeout = e.Clock.After(time.Duration(stopSecs) * time.Second)
	}
	quit := func() {
		if stage >= 2 {
			return
		}
		stage, forced = 2, true
		if _, err := ctl.Execute("quit", nil); err != nil {
			fmt.Fprintf(e.Err, "warning: quit: %v\n", err)
			if pid := e.qemuPID(p, qp); pid > 0 {
				e.KillPID(pid, syscall.SIGKILL)
			}
		}
		timeout = e.Clock.After(10 * time.Second)
	}
	for {
		select {
		case err := <-qp.Done():
			*exited = true
			return err != nil && !forced && stage == 0
		case err := <-devdDone:
			fmt.Fprintf(e.Err, "warning: devd exited (%v): USB forwarding stopped; the VM keeps running\n", err)
			devdDone = nil
			devdRestore()
		case ev, ok := <-events:
			if !ok {
				events = nil
				break
			}
			if ev.Name == "SHUTDOWN" || ev.Name == "POWERDOWN" {
				fmt.Fprintf(e.Out, "omloader: guest event %s\n", ev.Name)
			}
		case <-e.Sig:
			if stage == 0 {
				powerdown()
			} else {
				quit()
			}
		case <-e.PowerBtn:
			switch p.Host.Hotkeys.PowerButtonAction {
			case "ignore":
			case "stop":
				quit()
			default:
				powerdown()
			}
		case <-timeout:
			if stage == 1 {
				fmt.Fprintf(e.Err, "warning: guest did not power off within %ds: quitting QEMU\n", stopSecs)
				timeout = nil
				quit()
			} else {
				if pid := e.qemuPID(p, qp); pid > 0 {
					e.KillPID(pid, syscall.SIGKILL)
				}
				timeout = nil
			}
		}
	}
}

// finish applies the exit action (after cleanup).
func (e *Env) finish(p *Prepared, crashed bool) int {
	action := config.ResolveExit(p.Res.Image.KVMOrDefault(), p.Host)
	rc := 0
	if crashed {
		fmt.Fprintf(e.Err, "error: QEMU ended abnormally; last log lines:\n%s\n", tail(filepath.Join(p.Run, "qemu.log"), 15))
		action = p.Host.Exit.OnCrash
		if action == "" {
			action = string(ExitTUI)
		}
		rc = 1
	}
	switch ExitAction(action) {
	case ExitPoweroff, ExitReboot:
		verb := action
		fmt.Fprintf(e.Out, "omloader: VM stopped, %s\n", verb)
		if _, err := e.R.Run("systemctl", verb); err != nil {
			fmt.Fprintf(e.Err, "error: systemctl %s: %v\n", verb, err)
			rc = 1
			break
		}
		<-e.Clock.After(time.Minute) // do not let the TUI redraw while the machine goes down
	default:
		fmt.Fprintln(e.Out, "omloader: VM stopped, returning to the menu")
	}
	writeResult(p.Run, rc)
	return rc
}
