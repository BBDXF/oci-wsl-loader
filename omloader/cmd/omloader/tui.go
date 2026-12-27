package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"io"
	"omloader/internal/wslvm"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"omloader/internal/baseinfo"
	"omloader/internal/boot"
	"omloader/internal/config"
	"omloader/internal/imgimport"
	"omloader/internal/kvm"
	"omloader/internal/simplestreams"
	"omloader/internal/snapmgr"
	"omloader/internal/tui"
)

// exit codes of `omloader tui` (used by build/payload/rootfs/usr/local/lib/omloader/tui-launch.sh)
const (
	tuiExitQuit  = 0  // quit, or boot prepared (container: /run/omloader-switch is present)
	tuiExitShell = 10 // the user asked for the shell
)

func runTUI(args []string, out, errw io.Writer) int {
	fs := flag.NewFlagSet("tui", flag.ContinueOnError)
	fs.SetOutput(errw)
	cfg := fs.String("c", "", "global omloader.yaml")
	ir := fs.String("images-root", "", "images root")
	sr := fs.String("snap-root", "", "snapshots root")
	dr := fs.String("data-root", "", "data volumes root (default <snap-root>/../data)")
	ascii := fs.Bool("ascii", false, "ASCII only (no box drawing / UTF-8)")
	if pos, err := parse(fs, args); err != nil || len(pos) > 0 {
		return 1
	}
	if !tui.IsTTY(os.Stdin) {
		fmt.Fprintln(errw, "error: omloader tui needs a terminal on stdin")
		return 1
	}
	c, err := loadCfg(*cfg)
	if err != nil {
		fmt.Fprintln(errw, "error:", err)
		return 1
	}
	loaderClock(c)
	env := loaderEnv()
	*ir = resolveImagesRoot(c, *ir)
	if *sr == "" {
		*sr = c.Storage.Snapshots.Path
		if env["SNAPOK"] == "1" {
			*sr = "/mnt/snap/snapshots"
		}
	}
	svc := &realSvc{cfgPath: *cfg, imagesRoot: *ir, snapRoot: *sr, dataRoot: *dr, env: env}
	os.Setenv("DM_DISABLE_UDEV", "1")
	th := tui.EnvTheme(*ascii)
	ramShown := false
	notice, noticeWarn := "", false // result line of the kvm-vm that just ran, shown on the first frame
	armed := true                   // the automatic boot countdown only runs in the first TUI session (never again after a failed boot)
	for {
		m := tui.New(svc, th)
		m.Km.Override(os.Getenv("OMLOADER_TUI_KEYS"))
		m.Init()
		if a := svc.AutoBoot(); armed && a != nil {
			m.ArmAutoBoot(*a)
			claimAutoBoot()
		}
		armed = false
		if notice != "" {
			m.Notice(notice, noticeWarn)
			notice = ""
		}
		if !ramShown && !m.AutoBootActive() && !m.AutoBootArmed() {
			_, creating := os.Stat("/run/omloader/store-create.lock")
			ramShown = m.ShowRAMNotice(creating == nil)
		}
		term := &tui.Terminal{In: os.Stdin, Out: os.Stdout}
		// marker for the test harness / boot timing: printed to the console log right before the first frame
		fmt.Fprintf(os.Stdout, "OMLOADER_TUI_READY uptime=%s\r\n", uptime())
		res := term.Run(m, m.StartAutoBoot)
		switch res.Kind {
		case tui.ResShell:
			return tuiExitShell
		case tui.ResReboot, tui.ResPowerOff:
			verb := map[tui.ResultKind]string{tui.ResReboot: "reboot", tui.ResPowerOff: "poweroff"}[res.Kind]
			fmt.Fprintln(out, tui.L.PowerRebooting)
			if _, err := (&boot.ExecRunner{}).Run("systemctl", verb); err != nil {
				fmt.Fprintln(errw, "error:", err)
				continue
			}
			time.Sleep(time.Minute)
			return 0
		case tui.ResBoot:
			pof := applyBootFlags(strings.Fields(res.Boot.Flags))
			rc := tuiBoot(svc, res.Boot, out, errw)
			if isKVMImage(svc, res.Boot.Image) {
				notice, noticeWarn = kvmExitNote(res.Boot.Image, rc, kvm.RunRoot)
			}
			if rc == 0 && !isKVMImage(svc, res.Boot.Image) && inWSL() && wslRunsInProcess(svc, res.Boot.Image) {
				continue // WSL: the nspawn guest / QEMU VM ran and returned; go back to the TUI
			}
			if rc == 0 && !isKVMImage(svc, res.Boot.Image) {
				return 0 // kexec / switch-root handoff: this process is done
			}
			if rc == 0 { // kvm-vm: the VM ran and was cleaned up (no kexec); poweroff/reboot actions already happened inside RunBoot
				continue
			} else if pof { // boot.extra_cmdline_flags poweroff_on_fail=1 (same as the shell path)
				fmt.Fprintf(out, "OMLOADER_LOADER: 'omloader boot' returned rc=%d\r\nOMLOADER_LOADER_FAILED\r\n", rc)
				// the TUI on another console (VGA vs serial) may be the one that boots and fails: mirror the marker to /dev/console
				if f, err := os.OpenFile("/dev/console", os.O_WRONLY, 0); err == nil {
					fmt.Fprint(f, "OMLOADER_LOADER: 'omloader boot' returned rc="+strconv.Itoa(rc)+"\r\nOMLOADER_LOADER_FAILED\r\n")
					f.Close()
				}
				time.Sleep(time.Second) // let the serial console drain the marker before the sysrq poweroff
				(&boot.ExecRunner{}).Run("/usr/local/lib/omloader/autoboot.sh", "--poweroff")
				time.Sleep(time.Minute)
				return rc
			}
			fmt.Fprint(out, "\r\nPress Enter to return to the TUI... ")
			bufio.NewReader(os.Stdin).ReadString('\n')
		case tui.ResAttach:
			_ = runBootWSLShell(shellAttachArgs(svc, res.Boot), out, errw)
			if r, err := config.Load(svc.cfgPath, filepath.Join(svc.imageDir(res.Boot.Image), "image.yaml")); err == nil && isVMImage(r) && running(boot.SnapKey(res.Boot.Image, res.Boot.Suffix)) {
				fmt.Fprint(out, "\r\nPress Enter to return to the TUI... ") // the connection info of a running VM would flash by
				bufio.NewReader(os.Stdin).ReadString('\n')
			}
			continue // return to the TUI after the shell exits
		default:
			return tuiExitQuit
		}
	}
}

func uptime() string {
	b, _ := os.ReadFile("/proc/uptime")
	return strings.Fields(string(b) + " ?")[0]
}

// tuiBoot is the boot handoff: exactly the code path of `omloader boot` (runBoot), run in the foreground on the restored
// terminal. A container boot leaves /run/omloader-switch for the launcher script; a VM boot ends in kexec -e.
func tuiBoot(s *realSvc, req tui.BootRequest, out, errw io.Writer) int {
	fmt.Fprintln(out, tui.L.BootStarting)
	if res, err := config.Load(s.cfgPath, filepath.Join(s.imageDir(req.Image), "image.yaml")); err == nil &&
		(res.Image.Type == "lxd-vm" || res.Image.Type == "vm") && amdHintNeeded("/sys", "/proc/cmdline") {
		fmt.Fprintln(out, amdHint)
	}
	if f, err := os.OpenFile("/run/omloader/boot.lock", os.O_CREATE|os.O_RDWR, 0o600); err == nil {
		if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
			fmt.Fprintln(errw, "error: another console is already booting an image")
			f.Close()
			return 1
		}
		defer f.Close() // lock lives as long as this process (kexec/switch-root end it)
	}
	kvmVM := isKVMImage(s, req.Image)
	udev := func(q string) {
		if kvmVM { // kvm-vm needs udev running: devd listens to USB events and QEMU needs stable device nodes
			return
		}
		exec := &boot.ExecRunner{}
		exec.Run("udevadm", "control", q)
	}
	udev("--stop-exec-queue")
	args := s.bootArgs(req.Image, req.Snapshot, req.Ephemeral)
	if req.Shell != "" {
		args = append(args, "--shell", req.Shell)
	}
	if req.Suffix != "" {
		args = append(args, "--instance", req.Suffix) // durable: the instance keeps its own snapshot tree <image>-<suffix>
	}
	var rc int
	if inWSL() {
		// WSL adaptation: containers cannot switch_root (that would tear down the
		// WSL initramfs), so boot them with boot-wsl (systemd-nspawn on the shared
		// WSL kernel) instead of runBoot. VM images still go through runBoot/kvm.
		if wslRunsInProcess(s, req.Image) {
			args = append(args, "--accept-defaults")
			rc = runBootWSL(args, out, errw)
		} else {
			rc = runBoot(args, out, errw)
		}
	} else {
		rc = runBoot(args, out, errw)
	}
	if rc != 0 {
		udev("--start-exec-queue")
	}
	return rc
}

// shellAttachArgs builds the `boot-wsl shell` argv for a ResAttach.
func shellAttachArgs(s *realSvc, req tui.BootRequest) []string {
	a := []string{"--image", req.Image}
	if req.Suffix != "" {
		a = append(a, "--instance", req.Suffix)
	}
	if s.cfgPath != "" {
		a = append(a, "-c", s.cfgPath)
	}
	if s.imagesRoot != "" {
		a = append(a, "--images-root", s.imagesRoot)
	}
	if s.snapRoot != "" {
		a = append(a, "--snap-root", s.snapRoot)
	}
	if s.dataRoot != "" {
		a = append(a, "--data-root", s.dataRoot)
	}
	return a
}

// wslRunsInProcess reports whether boot-wsl runs the image (nspawn container, or a qcow2-chain VM under QEMU) and
// returns to the TUI afterwards.
func wslRunsInProcess(s *realSvc, image string) bool {
	if isContainerImage(s, image) {
		return true
	}
	res, err := config.Load(s.cfgPath, filepath.Join(s.imageDir(image), "image.yaml"))
	return err == nil && res.Image != nil && isVMImage(res) && res.Image.Snapshots.Mode == "qcow2-chain"
}

// isContainerImage reports whether the image is a container/OCI type (not a VM).
func isContainerImage(s *realSvc, image string) bool {
	res, err := config.Load(s.cfgPath, filepath.Join(s.imageDir(image), "image.yaml"))
	if err != nil || res.Image == nil {
		return false
	}
	return res.Image.Type != config.TypeKVMVM && res.Image.Type != "lxd-vm" && res.Image.Type != "vm"
}

// isKVMImage reports whether image is a kvm-vm (it neither kexecs nor may stop the udev queue, and returns to the TUI).
func isKVMImage(s *realSvc, image string) bool {
	res, err := config.Load(s.cfgPath, filepath.Join(s.imageDir(image), "image.yaml"))
	return err == nil && res.Image != nil && res.Image.Type == config.TypeKVMVM
}

// ---- tui.Service on top of the library ----

type realSvc struct {
	cfgPath, imagesRoot, snapRoot, dataRoot string
	env                                     map[string]string
	exec                                    func(ctx context.Context, args ...string) ([]byte, error) // tests: replaces running this binary (tui_kvm.go)
	learnReader                             func(ctx context.Context) io.Reader                       // tests: stands in for `devd learn`
}

func (s *realSvc) cfg() (*config.Config, error) { return loadCfg(s.cfgPath) }

func (s *realSvc) bootArgs(image, snap string, eph bool) []string {
	a := []string{"--image", image}
	if snap != "" {
		a = append(a, "--snapshot", snap)
	}
	a = append(a, "--images-root", s.imagesRoot, "--snap-root", s.snapRoot)
	if s.cfgPath != "" {
		a = append(a, "-c", s.cfgPath)
	}
	if s.dataRoot != "" {
		a = append(a, "--data-root", s.dataRoot)
	}
	if eph {
		a = append(a, "--ephemeral")
	}
	return a
}

func (s *realSvc) BootArgs(image, snap string, eph bool) []string {
	return append([]string{"omloader", "boot"}, s.bootArgs(image, snap, eph)...)
}

func (s *realSvc) BootPreview(ctx context.Context, image, snap string, eph bool, w io.Writer) error {
	setOpCtx(ctx)
	if rc := runBoot(append(s.bootArgs(image, snap, eph), "--dry-run"), w, w); rc != 0 {
		return fmt.Errorf("dry-run failed (rc=%d)", rc)
	}
	return nil
}

func (s *realSvc) imageDir(name string) string { return filepath.Join(s.imagesRoot, name) }

// open loads the snapshot store of an image like `omloader snapshot` does.
func (s *realSvc) open(image string, create bool) (*snapmgr.Store, *config.Resolved, error) {
	g, err := config.Load(s.cfgPath, "")
	if err != nil {
		return nil, nil, err
	}
	st, err := snapmgr.Open(s.snapRoot, image, create)
	if err != nil {
		return nil, nil, err
	}
	st.Ret, st.MaxDepth = g.Config.Snapshot.Retention, g.Config.Snapshot.MaxChainDepth
	var res *config.Resolved
	if _, serr := os.Stat(filepath.Join(s.imageDir(image), "image.yaml")); serr == nil {
		if res, err = config.Load(s.cfgPath, filepath.Join(s.imageDir(image), "image.yaml")); err != nil {
			return nil, nil, err
		}
		if err := st.WithImage(res, s.imageDir(image)); err != nil {
			return nil, nil, err
		}
	}
	return st, res, nil
}

func (s *realSvc) Images() ([]tui.ImageInfo, error) {
	ents, err := os.ReadDir(s.imagesRoot)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []tui.ImageInfo
	for _, e := range ents {
		yml := filepath.Join(s.imageDir(e.Name()), "image.yaml")
		if !e.IsDir() || !fileExists(yml) {
			continue
		}
		im := tui.ImageInfo{Name: e.Name(), BaseOK: "-"}
		res, err := config.Load(s.cfgPath, yml)
		if err != nil {
			im.Err = err.Error()
			out = append(out, im)
			continue
		}
		im.Type, im.Mode = res.Image.Type, res.Image.Snapshots.Mode
		if b := res.Image.Base; b != "" && !strings.Contains(b, "://") {
			if !filepath.IsAbs(b) {
				b = filepath.Join(s.imageDir(e.Name()), b)
			}
			if fi, err := os.Stat(b); err == nil {
				im.Size = fi.Size()
			}
		}
		if res.Image.Type == config.TypeKVMVM {
			k := res.Image.KVMOrDefault().Resolved()
			im.Profile, im.Firmware = k.Profile, k.Firmware
		}
		if res.Image.Type == "oci" {
			im.Type = "oci (exp.)"
		}
		tp := filepath.Join(s.snapRoot, e.Name(), "tree.json")
		if st, err := snapmgr.Open(s.snapRoot, e.Name(), false); err == nil {
			im.Snaps = len(st.Tree.Labels())
			if h := st.Tree.Head(); h != "" {
				im.Current = st.Tree.Display(h)
			}
			im.BaseOK = "ok"
			if t, sh := st.Tree.BaseSHA256, res.Image.SHA256; t != "" && sh != "" && !strings.EqualFold(t, sh) {
				im.BaseOK = "MISMATCH"
			}
			p := tp
			if st.Tree.Current != "" {
				if res.Image.Snapshots.Mode == snapmgr.ModeOverlay {
					p = filepath.Join(s.snapRoot, e.Name(), st.Tree.Current, "upper")
				} else {
					p = filepath.Join(s.snapRoot, e.Name(), st.Tree.Nodes[st.Tree.Current].File)
				}
			}
			if fi, err := os.Stat(p); err == nil {
				im.LastUsed = fi.ModTime()
			}
		} else if fileExists(tp) {
			im.Err = err.Error()
		}
		out = append(out, im)
	}
	return out, nil
}

func (s *realSvc) Tree(image string) (*tui.TreeInfo, error) {
	st, res, err := s.open(image, true)
	if err != nil {
		return nil, err
	}
	t := &tui.TreeInfo{Image: image, Mode: st.Mode, Current: st.Tree.Current, Head: st.Tree.Head()}
	if res != nil {
		t.Type = res.Image.Type
	}
	for _, n := range st.Tree.Names() {
		nd := st.Tree.Nodes[n]
		_, al := st.Usage(n)
		t.Nodes = append(t.Nodes, tui.NodeInfo{Name: n, Parent: nd.Parent, Label: nd.Label, Created: nd.Created, Note: nd.Note, Tags: nd.Tags,
			Alloc: al, NoLayer: st.Mode != snapmgr.ModeNone && !st.LayerExists(n), Live: n == st.Tree.Current, Ephemeral: nd.Ephemeral})
	}
	return t, nil
}

func (s *realSvc) Create(image, label, note string, tags []string) error {
	st, _, err := s.open(image, true)
	if err != nil {
		return err
	}
	return st.Create(label, note, tags)
}

func (s *realSvc) Revert(image, target, keep string) error {
	st, _, err := s.open(image, false)
	if err != nil {
		return err
	}
	if err := st.Revert(target, keep); err != nil {
		return err
	}
	if target == "base" {
		boot.ClearInit(s.imageDir(image)) // reset to base: the first-boot init is asked again
	}
	return nil
}

func (s *realSvc) DeletePlan(image, label string, rec, force bool) ([]string, error) {
	st, _, err := s.open(image, false)
	if err != nil {
		return nil, err
	}
	pl, err := st.PlanDelete(label, rec, force)
	if err != nil {
		return nil, err
	}
	return pl.Desc, nil
}

func (s *realSvc) Delete(image, label string, rec, force bool) error {
	st, _, err := s.open(image, false)
	if err != nil {
		return err
	}
	_, err = st.Delete(label, rec, force)
	return err
}

func (s *realSvc) Tag(image, label, tag string, remove bool) error {
	st, _, err := s.open(image, false)
	if err != nil {
		return err
	}
	if remove {
		err = st.Tree.Untag(label, tag)
	} else {
		err = st.Tree.Tag(label, tag)
	}
	if err != nil {
		return err
	}
	return st.Save()
}

func (s *realSvc) SetNote(image, label, note string) error {
	st, _, err := s.open(image, false)
	if err != nil {
		return err
	}
	if err := st.Tree.SetNote(label, note); err != nil {
		return err
	}
	return st.Save()
}

func (s *realSvc) Prune(image string, gc, dry bool) ([]string, error) {
	st, _, err := s.open(image, false)
	if err != nil {
		return nil, err
	}
	if gc {
		ids, err := st.GCEphemeral(dry)
		for i, id := range ids {
			ids[i] = st.Tree.Display(id)
		}
		return ids, err
	}
	return st.Prune(dry)
}

func (s *realSvc) Verify(ctx context.Context, image string, deep bool, w io.Writer) error {
	st, _, err := s.open(image, false)
	if err != nil {
		return err
	}
	ps := st.Verify(snapmgr.VerifyOptions{Deep: deep})
	for _, p := range ps {
		if p.Warn {
			fmt.Fprintln(w, "NOTE:", p)
		} else {
			fmt.Fprintln(w, "PROBLEM:", p)
		}
	}
	if n := snapmgr.CountProblems(ps); n > 0 {
		return fmt.Errorf("verify %s: %d problem(s)", image, n)
	}
	fmt.Fprintf(w, "verify %s: OK (%d snapshots, mode=%q)\n", image, len(st.Tree.Labels()), st.Mode)
	return nil
}

// streamRunner echoes every command to w and stops between commands once ctx is cancelled.
type streamRunner struct {
	ctx context.Context
	w   io.Writer
	r   *boot.ExecRunner
}

func (s streamRunner) Run(name string, args ...string) (string, error) {
	return s.RunStdin(nil, name, args...)
}

func (s streamRunner) RunStdin(in io.Reader, name string, args ...string) (string, error) {
	if err := s.ctx.Err(); err != nil {
		return "", fmt.Errorf("cancelled")
	}
	fmt.Fprintln(s.w, "+", name, strings.Join(args, " "))
	return s.r.RunStdin(in, name, args...)
}

func (s *realSvc) Flatten(ctx context.Context, image, node, name string, w io.Writer) error {
	st, res, err := s.open(image, false)
	if err != nil {
		return err
	}
	if res == nil {
		return fmt.Errorf("image.yaml of %q not found", image)
	}
	r := streamRunner{ctx, w, &boot.ExecRunner{}}
	var d string
	if node, err = st.Tree.ResolveSnapshot(node, false); err != nil {
		return err
	}
	if st.Mode == snapmgr.ModeOverlay {
		d, err = boot.FlattenOverlay(r, boot.FlattenOptions{SnapRoot: s.snapRoot, ImagesRoot: s.imagesRoot, Image: image, Node: node, NewName: name})
	} else {
		want, _ := config.EffectiveVMRootSize(res.Config.GuestDefaults, *res.Image)
		d, err = boot.FlattenDM(r, boot.DMOptions{SnapRoot: s.snapRoot, ImagesRoot: s.imagesRoot, Image: image, Node: node, NewName: name, RootWant: want})
	}
	if err == nil {
		fmt.Fprintln(w, "flattened into new image:", d)
	}
	return err
}

func (s *realSvc) ExportDefault(image string) (string, string) {
	st, _, err := s.open(image, false)
	ext, kind := "raw", "raw (use a .qcow2 name for qcow2)"
	if err == nil && st.Mode == snapmgr.ModeOverlay {
		ext, kind = "squashfs", "squashfs"
	}
	return kind, filepath.Join(filepath.Dir(s.snapRoot), "export", image+"."+ext)
}

func (s *realSvc) Export(ctx context.Context, image, node, path string, w io.Writer) error {
	st, res, err := s.open(image, false)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	r := streamRunner{ctx, w, &boot.ExecRunner{}}
	if node, err = st.Tree.ResolveSnapshot(node, false); err != nil {
		return err
	}
	if st.Mode == snapmgr.ModeOverlay {
		err = boot.ExportSquashfs(r, s.snapRoot, image, node, path)
	} else {
		o := boot.DMOptions{SnapRoot: s.snapRoot, ImagesRoot: s.imagesRoot, Image: image, Node: node, Raw: path}
		if res != nil {
			o.RootWant, _ = config.EffectiveVMRootSize(res.Config.GuestDefaults, *res.Image)
		}
		if strings.HasSuffix(path, ".qcow2") {
			o.Raw, o.Qcow2 = "", path
		}
		err = boot.ExportDM(r, o)
	}
	if err == nil {
		fmt.Fprintln(w, "exported:", path)
	}
	return err
}

// ---- online ----

// splitSource splits the TUI's "NAME@MIRROR" source reference.
func splitSource(ref string) (name, mirror string) {
	name, mirror, _ = strings.Cut(ref, "@")
	return
}

func (s *realSvc) Offline() bool {
	c, err := s.cfg()
	return err != nil || !c.Policy.AllowOnline || c.Cache.Offline == "on"
}

func (s *realSvc) Sources() ([]tui.SourceInfo, error) {
	c, err := s.cfg()
	if err != nil {
		return nil, err
	}
	var out []tui.SourceInfo
	for _, n := range c.SourceNames() {
		src := c.Sources[n]
		si := tui.SourceInfo{Name: n, Type: src.Type, URL: src.URL, Mirrors: c.SourceMirrors(n), Usable: c.SourceUsable(n), Mirror: src.Mirror}
		if si.Mirror == "" {
			si.Mirror = config.MirrorOfficial
		}
		if ids := c.ServerNames(n); len(ids) > 0 {
			si.MirrorIDs = append([]string{config.MirrorOfficial, config.MirrorAuto}, ids...)
		}
		if !c.SourceAllowed(n) {
			si.Note = tui.L.SourceBlocked
		} else if !si.Usable {
			si.Note = tui.L.SourceOffline
		} else if src.Type == "oci-registry" {
			si.Note = "experimental"
			if !c.OCIEnabled() {
				si.Note = "experimental, disabled"
			}
		}
		out = append(out, si)
	}
	// Image catalogs (lxc-images, ubuntu-releases, ...) first; the experimental
	// Docker Hub registry (oci-registry) goes last. Stable: names stay sorted.
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].Type != "oci-registry" && out[j].Type == "oci-registry"
	})
	return out, nil
}

func (s *realSvc) SourceTest(ctx context.Context, name string, w io.Writer) error {
	setOpCtx(ctx)
	name, mirror := splitSource(name)
	a := []string{"test", name}
	if mirror != "" {
		a = append(a, "--mirror", mirror)
	}
	if s.cfgPath != "" {
		a = append(a, "-c", s.cfgPath)
	}
	if rc := runSource(a, w, w); rc != 0 {
		return fmt.Errorf("source %s: probe failed", name)
	}
	return nil
}

func (s *realSvc) Catalog(ctx context.Context, source string, f tui.Filter) ([]tui.CatalogItem, error) {
	c, err := s.cfg()
	if err != nil {
		return nil, err
	}
	source, mirror := splitSource(source)
	fe, err := newMirrorFetcher(c, source, mirror, false, io.Discard)
	if err != nil {
		return nil, err
	}
	// Loading a catalog is a lookup, not a download: give up after a bounded time instead of retrying every server for minutes.
	ctx, cancelCat := context.WithTimeout(ctx, catalogDeadline(c))
	defer cancelCat()
	if isWSLSource(c, source) {
		ds, sizes, err := wslCatalog(ctx, fe, "amd64")
		if err != nil {
			return nil, err
		}
		out := make([]tui.CatalogItem, 0, len(ds))
		for i, d := range ds {
			out = append(out, tui.CatalogItem{OS: strings.ToLower(d.Family), Release: d.Name, Variant: "wsl", Arch: d.Arch, Kind: "container", Version: wslVersion(d), Size: sizes[i], Name: wslImageName(d.Name)})
		}
		return out, nil
	}
	if isCloudSource(c, source) {
		return cloudItems(ctx, fe)
	}
	cat, err := fe.Catalog(ctx)
	if err != nil {
		return nil, err
	}
	var out []tui.CatalogItem
	for _, i := range cat.Find(simplestreams.Query{Arch: "amd64"}) {
		if inWSL() && i.Kind() == "vm" && !wslVMSupported() {
			continue // WSL without the bundled QEMU: a VM could be pulled but not run
		}
		out = append(out, tui.CatalogItem{OS: strings.ToLower(i.OS), Release: i.Release, Variant: i.Variant, Arch: i.Arch, Kind: i.Kind(), Version: i.Version, Size: i.Root.Size})
	}
	return out, nil
}

func (s *realSvc) DefaultPullName(it tui.CatalogItem) string {
	if it.Name != "" {
		return it.Name
	}
	n := strings.ToLower(it.OS + "-" + it.Release)
	if it.Variant != "default" {
		n += "-" + it.Variant
	}
	if it.Kind == "vm" {
		n += "-vm"
	}
	return n
}

func (s *realSvc) Pull(ctx context.Context, source string, it tui.CatalogItem, name string, w io.Writer) error {
	setOpCtx(ctx)
	source, mirror := splitSource(source)
	a := []string{it.Spec(), "--source", source, "--name", name, "--out", s.imagesRoot}
	if mirror != "" {
		a = append(a, "--mirror", mirror)
	}
	if it.Kind == "vm" {
		a = append(a, "--vm")
	}
	if s.cfgPath != "" {
		a = append(a, "-c", s.cfgPath)
	}
	if rc := runPull(a, w, w); rc != 0 {
		if ctx.Err() != nil {
			return fmt.Errorf("cancelled")
		}
		return fmt.Errorf("pull failed (rc=%d)", rc)
	}
	return nil
}

// PullDocker implements tui.DockerPuller (experimental OCI support).
func (s *realSvc) PullDocker(ctx context.Context, source, image, name string, w io.Writer) error {
	setOpCtx(ctx)
	source, mirror := splitSource(source)
	a := []string{"docker:" + image, "--source", source, "--out", s.imagesRoot}
	if name != "" {
		a = append(a, "--name", name)
	}
	if mirror != "" {
		a = append(a, "--mirror", mirror)
	}
	if s.cfgPath != "" {
		a = append(a, "-c", s.cfgPath)
	}
	if rc := runPull(a, w, w); rc != 0 {
		if ctx.Err() != nil {
			return fmt.Errorf("cancelled")
		}
		return fmt.Errorf("pull failed (rc=%d)", rc)
	}
	return nil
}

var _ tui.DockerPuller = (*realSvc)(nil)

// ImportLocal implements tui.LocalImporter: import a `wsl --export` rootfs tar.
func (s *realSvc) ImportLocal(ctx context.Context, path, name string, w io.Writer) error {
	setOpCtx(ctx)
	_, err := imgimport.Import(imgimport.Options{
		Kind: "wsl", Path: path, Name: name, Out: s.imagesRoot,
		Runner: &boot.ExecRunner{}, Warn: w,
	})
	if err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("cancelled")
		}
		return err
	}
	return nil
}

func (s *realSvc) PullBytes() int64 {
	c, err := s.cfg()
	if err != nil {
		return 0
	}
	var n int64
	parts, _ := filepath.Glob(filepath.Join(c.Cache.Path, "tmp", "*.part"))
	for _, p := range parts {
		if fi, err := os.Stat(p); err == nil {
			n += fi.Size()
		}
	}
	return n
}

// ---- storage / network / settings ----

func (s *realSvc) Store() (tui.StoreStatus, error) {
	st := tui.StoreStatus{Kind: "none"}
	if c, err := s.cfg(); err == nil {
		st.MinFreePct = c.Snapshot.Retention.MinFreePercent
	}
	if t, f, pct, err := snapmgr.FreePercent(s.snapRoot, nil); err == nil {
		st.Total, st.Free, st.FreePct = int64(t), int64(f), pct
		if h, ok := hostDisk(); ok { // WSL: the Windows drive under the VHDX (snapmgr.DiskCap already bounds the numbers above by it)
			st.HostDrive, st.HostTotal, st.HostFree = h.Drive, h.Total, h.Free
		}
	}
	st.Path = s.snapRoot
	if c, err := s.cfg(); err == nil {
		dirs := []string{s.imagesRoot, s.dataRoot, c.Cache.Path}
		if s.env["STOREFILE"] == "" && s.env["SNAPDEV"] == "" {
			dirs = append(dirs, s.snapRoot) // on the root disk; a separate store has its own numbers
		}
		st.Used = dirAllocated(dirs...)
	}
	switch {
	case s.env["STOREFILE"] != "":
		st.Kind, st.Path = "store-file", s.env["STOREFILE"]
		if i, err := (snapmgr.StoreOps{R: &boot.ExecRunner{}}).Info(st.Path); err == nil {
			st.HostFS, st.Size, st.Alloc, st.State, st.Attached = i.HostFS, i.Size, i.Allocated, i.SB.StateName(), len(i.LoopDevs) > 0
		} else {
			st.Notes = append(st.Notes, err.Error())
		}
	case s.env["SNAPDEV"] != "":
		st.Kind, st.Path = "partition", s.env["SNAPDEV"]+" -> "+s.snapRoot
	default:
		if s.env["SNAPOK"] == "0" {
			st.Notes = append(st.Notes, "no persistent snapshot store: /mnt/snap is on the loader's RAM (ephemeral). Create a store file below.")
		}
	}
	if b, err := os.ReadFile("/run/omloader/store.log"); err == nil {
		for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
			if l = strings.TrimPrefix(l, "OMLOADER_LOADER: "); l != "" {
				st.Notes = append(st.Notes, l)
			}
		}
	}
	if c, err := s.cfg(); err == nil && c.Storage.Snapshots.StoreFile.AutoCreate && s.env["STOREFILE"] != "" {
		st.Notes = append(st.Notes, "auto-created at first boot if missing, size "+c.Storage.Snapshots.StoreFile.Size)
	}
	if b, err := os.ReadFile(CreateStatusFile); err == nil {
		f := strings.Fields(string(b))
		switch {
		case len(f) == 3 && f[0] == "creating":
			d, _ := strconv.ParseInt(f[1], 10, 64)
			t, _ := strconv.ParseInt(f[2], 10, 64)
			st.Notes = append([]string{fmt.Sprintf("creating store: %.1f/%.1f GB (background; snapshots are in RAM until the next boot)", float64(d)/1e9, float64(t)/1e9)}, st.Notes...)
		case len(f) > 0 && f[0] == "ready":
			st.Notes = append([]string{"store ready, used from next boot"}, st.Notes...)
		}
	}
	if e := s.env["STOREERR"]; e != "" {
		st.Notes = append(st.Notes, "store error: "+e)
	}
	return st, nil
}

func (s *realSvc) StoreDefaults() (string, string) {
	c, err := s.cfg()
	if err != nil {
		return "", "40G"
	}
	sf := c.Storage.Snapshots.StoreFile
	p := sf.Path
	if p == "" {
		p = "/mnt/images/omloader/store.img"
	} else if !strings.HasPrefix(p, "/mnt/") {
		p = "/mnt/images" + p
	}
	return p, sf.Size
}

func (s *realSvc) storeOps(ctx context.Context, w io.Writer) snapmgr.StoreOps {
	return snapmgr.StoreOps{R: streamRunner{ctx, w, &boot.ExecRunner{}}}
}

func (s *realSvc) StoreCreate(ctx context.Context, path, size string, w io.Writer) error {
	c, err := s.cfg()
	if err != nil {
		return err
	}
	n, err := config.ParseSize(size)
	if err != nil {
		return err
	}
	host, pre, err := s.storeOps(ctx, w).StoreCreate(snapmgr.CreateOpts{Path: path, Size: n, Label: snapmgr.StoreLabel, Prealloc: c.Storage.Snapshots.StoreFile.Prealloc})
	if err == nil {
		fmt.Fprintf(w, "created %s on %s (preallocated=%v). Reboot the loader to use it as the snapshot store.\n", path, host, pre)
	}
	return err
}

func (s *realSvc) StoreGrow(ctx context.Context, path, size string, w io.Writer) error {
	n, err := config.ParseSize(size)
	if err != nil {
		return err
	}
	host, err := s.storeOps(ctx, w).StoreGrow(path, n, true)
	if err == nil {
		fmt.Fprintf(w, "grown %s (host %s). The store was released: reboot the loader to mount it again.\n", path, host)
	}
	return err
}

func (s *realSvc) NetStatus(ctx context.Context, probe bool, w io.Writer) error {
	setOpCtx(ctx)
	a := []string{"status"}
	if !probe {
		a = append(a, "--offline")
	}
	if s.cfgPath != "" {
		a = append(a, "-c", s.cfgPath)
	}
	runNet(a, w, w)
	return nil
}

func (s *realSvc) Settings() ([]string, error) {
	r, err := config.Load(s.cfgPath, "")
	if err != nil {
		return nil, err
	}
	head := []string{fmt.Sprintf("omloader %s", version)}
	if in, err := baseinfo.Read(baseFile); err == nil && in["BUILD_DATE"] != "" {
		head[0] += " (built " + in["BUILD_DATE"] + ")"
	}
	head = append(head, "", fmt.Sprintf("images root: %s", s.imagesRoot), fmt.Sprintf("snapshots root: %s", s.snapRoot), "")
	return append(head, r.Flat()...), nil
}

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

// baseImages is the set of base image names (directories under imagesRoot):
// the isImage predicate of snapmgr.SplitKey / parseMachineName.
func (s *realSvc) baseImages() map[string]bool {
	m := map[string]bool{}
	if ents, err := os.ReadDir(s.imagesRoot); err == nil {
		for _, e := range ents {
			if e.IsDir() {
				m[e.Name()] = true
			}
		}
	}
	return m
}

// RunningInstances implements tui.InstanceLister: the /proc scan of live
// systemd-nspawn guests (the same source as `boot-wsl list`). The machined
// registry cannot be used here: boot-wsl runs nspawn with --register=no
// --keep-unit and the self-contained distro has no machined at all, so it
// stays empty even with guests up — and a silent "nothing running" made the
// TUI's Enter (attach-or-boot) boot a parallel instance instead of attaching
// to the running one.
func (s *realSvc) RunningInstances() ([]tui.RunningInstance, error) {
	gs, err := nspawnGuests()
	if err != nil {
		return nil, err
	}
	images := s.baseImages()
	isImage := func(name string) bool { return images[name] }
	var out []tui.RunningInstance
	for _, g := range gs {
		image, suffix := parseMachineName(g.machine, isImage)
		out = append(out, tui.RunningInstance{Image: image, Suffix: suffix, LeaderPID: g.pid})
	}
	return out, nil
}

// KnownInstances implements tui.InstanceStore: the instance suffixes of an
// image that have a snapshot tree on disk (<snap-root>/<image>-<suffix>/tree.json,
// suffix != ""; the default instance's tree is <snap-root>/<image>).
func (s *realSvc) KnownInstances(image string) []string {
	images := s.baseImages()
	ents, err := os.ReadDir(s.snapRoot)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range ents {
		if !e.IsDir() || !fileExists(filepath.Join(s.snapRoot, e.Name(), "tree.json")) {
			continue
		}
		if img, sfx, ok := snapmgr.SplitKey(e.Name(), func(name string) bool { return images[name] }); ok && img == image && sfx != "" {
			out = append(out, sfx)
		}
	}
	return out
}

var _ tui.InstanceStore = (*realSvc)(nil)
var _ tui.Service = (*realSvc)(nil)
var _ tui.LocalImporter = (*realSvc)(nil)
var _ tui.InstanceLister = (*realSvc)(nil)

// CleanupList / CleanupRemove implement tui.Cleaner (Storage > x).
func (s *realSvc) cleaner() cleaner {
	return cleaner{cfgPath: s.cfgPath, imagesRoot: s.imagesRoot, snapRoot: s.snapRoot, dataRoot: s.dataRoot}
}

func (s *realSvc) CleanupList() ([]tui.CleanItem, error) {
	es, err := s.cleaner().list()
	if err != nil {
		return nil, err
	}
	out := make([]tui.CleanItem, 0, len(es))
	for _, e := range es {
		out = append(out, tui.CleanItem{Kind: e.Kind, Name: e.Name, Image: e.Image, Size: e.Size, Problem: e.Problem, Running: e.Running, Deps: e.Deps})
	}
	return out, nil
}

func (s *realSvc) CleanupRemove(it tui.CleanItem, withData bool) error {
	return s.cleaner().removeEntry(cleanEntry{Kind: it.Kind, Name: it.Name, Image: it.Image}, withData)
}

var _ tui.Cleaner = (*realSvc)(nil)

// Instances implements tui.InstanceInfoer: every instance of an image, running
// or kept on disk, with snapshot-tree size and snapshots. The default instance
// (suffix "", key = the image name) is always listed, even before its first
// boot; numbered and named ones only when they exist or run.
func (s *realSvc) Instances(image string) []tui.InstanceRow {
	sfxs := map[string]bool{"": true}
	for _, n := range s.KnownInstances(image) {
		sfxs[n] = true
	}
	live := map[string]bool{}
	if ri, err := s.RunningInstances(); err == nil {
		for _, x := range ri {
			if x.Image == image {
				sfxs[x.Suffix], live[x.Suffix] = true, true
			}
		}
	}
	var out []tui.InstanceRow
	for n := range sfxs {
		key := snapmgr.Key(image, n)
		row := tui.InstanceRow{Suffix: n, Running: live[n] || running(key), Size: dirSize(filepath.Join(s.snapRoot, key)), Exists: fileExists(filepath.Join(s.snapRoot, key, "tree.json"))}
		if v, ok := readVMInfo(key); ok && row.Running { // a running VM: how to reach its desktop
			row.Note = vmNote(v)
		}
		if st, err := snapmgr.Open(s.snapRoot, key, false); err == nil && row.Exists {
			row.Snaps = len(st.Tree.Labels())
		}
		out = append(out, row)
	}
	sort.Slice(out, func(i, j int) bool { return suffixLess(out[i].Suffix, out[j].Suffix) })
	return out
}

// suffixLess orders instance rows: the default instance first, then numbered
// ones ascending, then named ones alphabetically.
func suffixLess(a, b string) bool {
	if a == "" {
		return b != ""
	}
	if b == "" {
		return false
	}
	na, ea := strconv.Atoi(a)
	nb, eb := strconv.Atoi(b)
	switch {
	case ea == nil && eb == nil:
		return na < nb
	case ea == nil:
		return true // numbers before names
	case eb == nil:
		return false
	default:
		return a < b
	}
}

var _ tui.InstanceInfoer = (*realSvc)(nil)

// vmNote is the one-line "how to reach it" text of a running VM.
func vmNote(v vmInfo) string {
	var p []string
	switch {
	case v.Spice != "":
		p = append(p, "virt-viewer "+v.Spice)
	case v.Web != "":
		p = append(p, "desktop "+v.Web)
	}
	if v.Display == wslvm.DisplayWindow {
		p = append(p, "desktop window (Windows, WSLg)")
	}
	if v.VNC != "" {
		p = append(p, "vnc "+v.VNC)
	}
	p = append(p, "ssh "+v.SSH, "rdp "+v.RDP)
	if v.Pass != "" {
		p = append(p, "password "+v.Pass)
	}
	return strings.Join(p, "   ")
}

// catalogDeadline bounds one catalog load in the TUI: a few network timeouts (at least 30 s, at most 90 s).
func catalogDeadline(c *config.Config) time.Duration {
	d := time.Duration(c.Network.TimeoutSec) * 3 * time.Second
	if d < 30*time.Second {
		d = 30 * time.Second
	}
	if d > 90*time.Second {
		d = 90 * time.Second
	}
	return d
}
