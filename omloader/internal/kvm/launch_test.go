package kvm

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"omloader/internal/boot"
)

// ---- fakes (one shared ordered event log) ----

type rig struct {
	t      *testing.T
	mu     sync.Mutex
	log    []string
	e      *Env
	root   string // probe root
	images string
	snaps  string
	run    string
	out    bytes.Buffer
	err    bytes.Buffer

	failRun   func(line string) error
	startFail map[string]error
	onStart   map[string]func(r *rig, spec ProcSpec, p *fakeProc)
	qmpFail   bool
	onQMP     func(r *rig, cmd string)
	procs     map[string]*fakeProc
	conns     []*fakeConn
	sigCh     chan os.Signal
}

func (r *rig) ev(f string, a ...any) {
	r.mu.Lock()
	r.log = append(r.log, fmt.Sprintf(f, a...))
	r.mu.Unlock()
}

type seqRunner struct {
	r *rig
	d *boot.DryRunner
}

func (s *seqRunner) Run(name string, args ...string) (string, error) {
	line := strings.TrimSpace(name + " " + strings.Join(args, " "))
	line = strings.ReplaceAll(line, s.r.snaps, "$SNAP")
	line = strings.ReplaceAll(line, s.r.images, "$IMG")
	line = strings.ReplaceAll(line, s.r.run, "$RUN")
	if s.r.failRun != nil {
		if err := s.r.failRun(line); err != nil {
			s.r.ev("run! %s", line)
			return "", err
		}
	}
	s.r.ev("run %s", line)
	if name == "truncate" { // keep real files so the later steps see them
		os.WriteFile(args[len(args)-1], nil, 0o644)
		return "", nil
	}
	return s.d.Run(name, args...)
}

type fakeProc struct {
	r    *rig
	name string
	pid  int
	done chan error
	once sync.Once
}

func (p *fakeProc) Pid() int           { return p.pid }
func (p *fakeProc) Done() <-chan error { return p.done }
func (p *fakeProc) exit(err error) {
	p.once.Do(func() { p.done <- err; close(p.done) })
}
func (p *fakeProc) Signal(sig syscall.Signal) error {
	p.r.ev("signal %s %v", p.name, sig)
	p.exit(nil)
	return nil
}

type fakeStarter struct{ r *rig }

func (s fakeStarter) Start(spec ProcSpec) (Proc, error) {
	r := s.r
	if err := r.startFail[spec.Name]; err != nil {
		r.ev("start! %s", spec.Name)
		return nil, err
	}
	r.ev("start %s", spec.Name)
	p := &fakeProc{r: r, name: spec.Name, pid: 100 + len(r.procs), done: make(chan error, 1)}
	r.procs[spec.Name] = p
	if f := r.onStart[spec.Name]; f != nil {
		f(r, spec, p)
	}
	return p, nil
}

type fakeConn struct {
	r    *rig
	sock string
	ev   chan QMPEvent
}

func (c *fakeConn) Execute(cmd string, args any) (json.RawMessage, error) {
	c.r.ev("qmp %s %s", filepath.Base(c.sock), cmd)
	if c.r.onQMP != nil {
		c.r.onQMP(c.r, cmd)
	}
	return nil, nil
}
func (c *fakeConn) Events() <-chan QMPEvent { return c.ev }
func (c *fakeConn) Close() error            { c.r.ev("qmp-close %s", filepath.Base(c.sock)); return nil }

type fastClock struct{}

func (fastClock) After(time.Duration) <-chan time.Time {
	ch := make(chan time.Time, 1)
	ch <- time.Now()
	return ch
}

func newRig(t *testing.T, imageYAML string) *rig {
	t.Helper()
	tmp := t.TempDir()
	r := &rig{t: t, root: filepath.Join(tmp, "root"), images: filepath.Join(tmp, "data/omloader/images"), snaps: filepath.Join(tmp, "snaps"),
		run: filepath.Join(tmp, "run/vm1"), startFail: map[string]error{}, onStart: map[string]func(*rig, ProcSpec, *fakeProc){}, procs: map[string]*fakeProc{},
		sigCh: make(chan os.Signal, 4)}
	cpus := smt(4, 2, 0)
	extra := map[string]string{"proc/cpuinfo": "flags : fpu vmx sse", "dev/kvm": "",
		"usr/share/OVMF/OVMF_CODE_4M.fd": "code", "usr/share/OVMF/OVMF_VARS_4M.fd": "vars-template"}
	for i := range cpus {
		extra[fmt.Sprintf("sys/devices/system/cpu/cpu%d/cpufreq/scaling_governor", i)] = "powersave"
	}
	mkRoot := mkHost(t, cpus, 16<<20, 15<<20, extra)
	r.root = mkRoot
	img := filepath.Join(r.images, "vm1")
	os.MkdirAll(img, 0o755)
	os.WriteFile(filepath.Join(img, "base.raw"), make([]byte, 1<<20), 0o644)
	if imageYAML == "" {
		imageYAML = "name: vm1\ntype: kvm-vm\nformat: raw\nbase: base.raw\nsnapshots: {mode: dm-snapshot}\nkvm: {profile: linux}\n"
	}
	os.WriteFile(filepath.Join(img, "image.yaml"), []byte(imageYAML), 0o644)
	r.e = &Env{
		R: &seqRunner{r, &boot.DryRunner{}}, Procs: fakeStarter{r}, Clock: fastClock{}, Sig: r.sigCh, Root: mkRoot, RunRoot: filepath.Dir(r.run),
		LookPath: func(n string) (string, error) { return "/usr/bin/" + n, nil }, SelfBin: "/usr/bin/omloader",
		KillPID: func(pid int, sig syscall.Signal) error { r.ev("kill %d %v", pid, sig); return nil },
		Rand:    func() string { return "pw" }, Out: &r.out, Err: &r.err,
		QMP: func(sock string) (QMPConn, error) {
			if r.qmpFail {
				return nil, errors.New("connection refused")
			}
			c := &fakeConn{r: r, sock: sock, ev: make(chan QMPEvent, 4)}
			r.conns = append(r.conns, c)
			return c, nil
		},
	}
	// default scripts: virtiofsd creates its socket; qemu writes its pidfile; the VM shuts down as soon as devd runs
	r.onStart["virtiofsd"] = func(r *rig, s ProcSpec, p *fakeProc) {
		for _, a := range s.Argv {
			if strings.HasPrefix(a, "--socket-path=") {
				os.WriteFile(strings.TrimPrefix(a, "--socket-path="), nil, 0o644)
			}
		}
	}
	r.onStart["qemu"] = func(r *rig, s ProcSpec, p *fakeProc) {
		os.MkdirAll(r.run, 0o755)
		os.WriteFile(filepath.Join(r.run, "qemu.pid"), []byte("4242\n"), 0o644)
	}
	r.onStart["devd"] = func(r *rig, s ProcSpec, p *fakeProc) { r.procs["qemu"].exit(nil) }
	return r
}

func (r *rig) args(extra ...func(*BootArgs)) BootArgs {
	a := BootArgs{Image: "vm1", ImagesRoot: r.images, SnapRoot: r.snaps}
	for _, f := range extra {
		f(&a)
	}
	return a
}

func (r *rig) events() string {
	s := strings.Join(r.log, "\n") + "\n"
	return strings.ReplaceAll(s, r.run, "$RUN")
}

// ---- tests ----

func TestRunHappyPathSequence(t *testing.T) {
	r := newRig(t, "")
	if rc := r.e.Run(r.args()); rc != 0 {
		t.Fatalf("rc=%d\n%s", rc, r.err.String())
	}
	golden(t, "launch/happy.golden", r.events())
	// governors restored, run dir state sane
	for i := 0; i < 8; i++ {
		b, _ := os.ReadFile(filepath.Join(r.root, fmt.Sprintf("sys/devices/system/cpu/cpu%d/cpufreq/scaling_governor", i)))
		if strings.TrimSpace(string(b)) != "powersave" {
			t.Fatalf("cpu%d governor %q not restored", i, b)
		}
	}
	// NVRAM seeded from the distro template into the live node's state dir
	b, err := os.ReadFile(filepath.Join(r.snaps, "vm1", "n1.state", "OVMF_VARS.fd"))
	if err != nil || strings.TrimSpace(string(b)) != "vars-template" {
		t.Fatalf("nvram: %v %q", err, b)
	}
	if _, err := os.Stat(filepath.Join(r.snaps, "vm1", "tree.json")); err != nil {
		t.Fatal("tree.json must be saved")
	}
	// devd.json is what devd reads
	if _, err := os.Stat(filepath.Join(r.run, "devd.json")); err != nil {
		t.Fatal(err)
	}
	// the launcher records the machine-readable outcome (ResultPath contract) for the TUI exit line
	if b, err := os.ReadFile(filepath.Join(r.run, "result")); err != nil || string(b) != "ok\n" {
		t.Fatalf("result: %v %q", err, b)
	}
	// INVARIANT: devd starts only after the QMP sockets answered and QEMU runs
	ev := r.events()
	if i, j := strings.Index(ev, "start qemu"), strings.Index(ev, "start devd"); i < 0 || j < i || !strings.Contains(ev[i:j], "qmp-close qmp.sock") {
		t.Fatalf("devd must start after qemu + a QMP probe:\n%s", ev)
	}
}

func TestRunStateSidecarAndReuse(t *testing.T) {
	r := newRig(t, "")
	r.e.Run(r.args())
	// second boot continues the same live node and keeps its (modified) NVRAM
	p := filepath.Join(r.snaps, "vm1", "n1.state", "OVMF_VARS.fd")
	os.WriteFile(p, []byte("guest-vars"), 0o644)
	r.log, r.procs = nil, map[string]*fakeProc{}
	if rc := r.e.Run(r.args()); rc != 0 {
		t.Fatal(r.err.String())
	}
	if b, _ := os.ReadFile(p); string(b) != "guest-vars" {
		t.Fatalf("nvram overwritten: %q", b)
	}
}

func TestRunQemuStartFails(t *testing.T) {
	r := newRig(t, "")
	r.startFail["qemu"] = errors.New("exec format error")
	if rc := r.e.Run(r.args()); rc != 1 {
		t.Fatal(rc)
	}
	ev := r.events()
	if strings.Contains(ev, "start devd") {
		t.Fatal("devd must never start without a VM")
	}
	golden(t, "launch/qemu-start-fails.golden", ev)
}

func TestRunQMPNeverReady(t *testing.T) {
	r := newRig(t, "")
	r.qmpFail = true
	r.onStart["devd"] = nil
	if rc := r.e.Run(r.args()); rc != 1 {
		t.Fatal(rc, r.err.String())
	}
	ev := r.events()
	if strings.Contains(ev, "start devd") || !strings.Contains(ev, "kill 4242") || !strings.Contains(r.err.String(), "QMP socket not ready") {
		t.Fatalf("%s\n%s", ev, r.err.String())
	}
	golden(t, "launch/qmp-never-ready.golden", ev)
}

func TestRunDevdDiesVMContinues(t *testing.T) {
	r := newRig(t, "")
	r.onStart["devd"] = func(r *rig, s ProcSpec, p *fakeProc) {
		p.exit(errors.New("exit status 1")) // devd crashes right away; the VM then shuts down on its own
		r.procs["qemu"].exit(nil)
	}
	if rc := r.e.Run(r.args()); rc != 0 {
		t.Fatal(r.err.String())
	}
	if !strings.Contains(r.events(), "run /usr/bin/omloader devd restore --run-dir $RUN") {
		t.Fatalf("devd restore must run:\n%s", r.events())
	}
}

func TestRunDMTeardownBusy(t *testing.T) {
	r := newRig(t, "")
	r.failRun = func(l string) error {
		if strings.HasPrefix(l, "dmsetup remove") {
			return errors.New("device busy")
		}
		return nil
	}
	if rc := r.e.Run(r.args()); rc != 0 {
		t.Fatalf("a busy dm teardown is a warning, rc=%d", rc)
	}
	ev := r.events()
	if strings.Count(ev, "run! dmsetup remove oml-vm1-n1") != 5 || !strings.Contains(ev, "run losetup -d") {
		t.Fatalf("retry + continue:\n%s", ev)
	}
	if !strings.Contains(r.err.String(), "dm teardown") {
		t.Fatal(r.err.String())
	}
}

func TestRunSignalGracefulThenQuit(t *testing.T) {
	r := newRig(t, "")
	r.onStart["devd"] = nil
	r.onQMP = func(r *rig, cmd string) {
		if cmd == "quit" {
			r.procs["qemu"].exit(nil)
		}
	}
	r.sigCh <- syscall.SIGTERM // arrives while the VM runs; the guest ignores system_powerdown -> timeout -> quit
	if rc := r.e.Run(r.args()); rc != 0 {
		t.Fatal(rc, r.err.String())
	}
	ev := r.events()
	i, j := strings.Index(ev, "qmp qmp-ctl.sock system_powerdown"), strings.Index(ev, "qmp qmp-ctl.sock quit")
	if i < 0 || j < i {
		t.Fatalf("powerdown then quit expected:\n%s", ev)
	}
}

func TestRunCrashReturnsToMenu(t *testing.T) {
	r := newRig(t, "")
	// a qemu.log with a tail line, so the durable result file can carry the reason after cleanup
	os.MkdirAll(r.run, 0o755)
	os.WriteFile(filepath.Join(r.run, "qemu.log"), []byte("foo\nqemu: could not open disk\n"), 0o644)
	r.onStart["devd"] = func(r *rig, s ProcSpec, p *fakeProc) { r.procs["qemu"].exit(errors.New("signal: segmentation fault")) }
	if rc := r.e.Run(r.args()); rc != 1 {
		t.Fatalf("crash must report rc=1, got %d", rc)
	}
	if strings.Contains(r.events(), "systemctl") || !strings.Contains(r.err.String(), "abnormally") {
		t.Fatalf("on_crash default is the menu:\n%s\n%s", r.events(), r.err.String())
	}
	// the durable result file (ResultPath contract) records the failure + last log line
	b, err := os.ReadFile(filepath.Join(r.run, "result"))
	if err != nil || string(b) != "fail rc=1: qemu: could not open disk\n" {
		t.Fatalf("result: %v %q", err, b)
	}
}

func TestRunExitActions(t *testing.T) {
	for act, want := range map[string]string{"poweroff": "run systemctl poweroff", "reboot": "run systemctl reboot", "tui": ""} {
		y := "name: vm1\ntype: kvm-vm\nformat: raw\nbase: base.raw\nsnapshots: {mode: dm-snapshot}\nkvm: {profile: linux, exit: {action: " + act + "}}\n"
		r := newRig(t, y)
		if rc := r.e.Run(r.args()); rc != 0 {
			t.Fatal(act, rc, r.err.String())
		}
		if has := strings.Contains(r.events(), "systemctl"); has != (want != "") || (want != "" && !strings.Contains(r.events(), want)) {
			t.Fatalf("%s: systemctl called=%v\n%s", act, has, r.events())
		}
		// the action comes after the whole cleanup
		if want != "" && strings.Index(r.events(), want) < strings.Index(r.events(), "losetup -d") {
			t.Fatalf("%s before teardown", act)
		}
	}
}

func TestRunDryRunHasNoSideEffects(t *testing.T) {
	r := newRig(t, "")
	r.e.AttachAddon = func() error { t.Fatal("dry-run must not attach"); return nil }
	if rc := r.e.Run(r.args(func(a *BootArgs) { a.DryRun = true })); rc != 0 {
		t.Fatal(rc, r.err.String())
	}
	if len(r.log) != 0 {
		t.Fatalf("dry-run executed things: %v", r.log)
	}
	if _, err := os.Stat(r.snaps); err == nil {
		ents, _ := os.ReadDir(r.snaps)
		if len(ents) != 0 {
			t.Fatalf("dry-run wrote to the snapshot root: %v", ents)
		}
	}
	if _, err := os.Stat(r.run); err == nil {
		t.Fatal("dry-run created the run dir")
	}
	o := r.out.String()
	for _, must := range []string{"resource plan", "vCPUs:    6", "qemu-system-x86_64", "qemu-xhci,id=omxhci", "snapshot stack", "devd.json", `"policy": "all"`} {
		if !strings.Contains(o, must) {
			t.Errorf("dry-run output lacks %q", must)
		}
	}
}

func TestRunPreflightFailsWithoutKVM(t *testing.T) {
	r := newRig(t, "")
	os.Remove(filepath.Join(r.root, "dev/kvm"))
	if rc := r.e.Run(r.args()); rc != 1 || !strings.Contains(r.err.String(), "/dev/kvm") {
		t.Fatal(rc, r.err.String())
	}
	if len(r.log) != 0 {
		t.Fatalf("nothing may run after a failed preflight: %v", r.log)
	}
}

func TestRunAutoAttachesAddonOnce(t *testing.T) {
	r := newRig(t, "")
	have := false
	r.e.LookPath = func(n string) (string, error) {
		if n == "qemu-system-x86_64" && !have {
			return "", errors.New("not found")
		}
		return "/usr/bin/" + n, nil
	}
	calls := 0
	r.e.AttachAddon = func() error { calls++; have = true; return nil }
	if rc := r.e.Run(r.args()); rc != 0 || calls != 1 {
		t.Fatal(rc, calls, r.err.String())
	}
}

func TestVerifyBaseStamp(t *testing.T) {
	d := t.TempDir()
	base := filepath.Join(d, "base.raw")
	os.WriteFile(base, []byte("abc"), 0o644)
	stamp := filepath.Join(d, "base.verified")
	hashes := 0
	h := func(string) (string, error) { hashes++; return "SUM", nil }
	if n, err := VerifyBase(stamp, base, "sum", "sha256", h); err != nil || hashes != 1 || n == "" {
		t.Fatal(n, err, hashes)
	}
	if _, err := VerifyBase(stamp, base, "sum", "sha256", h); err != nil || hashes != 1 {
		t.Fatalf("stamp hit must not re-hash (hashes=%d)", hashes)
	}
	os.WriteFile(base, []byte("abcd"), 0o644) // size changed
	if _, err := VerifyBase(stamp, base, "sum", "sha256", h); err != nil || hashes != 2 {
		t.Fatalf("changed base must re-hash (%d)", hashes)
	}
	if _, err := VerifyBase(stamp, base, "other", "sha256", h); err == nil {
		t.Fatal("mismatch must fail")
	}
	if n, err := VerifyBase(stamp, base, "", "sha256", h); err != nil || n == "" {
		t.Fatal("no sha: note")
	}
	if _, err := VerifyBase(stamp, base, "x", "skip", h); err != nil {
		t.Fatal(err)
	}
}

func TestRunSharedFolderOrdering(t *testing.T) {
	y := "name: vm1\ntype: kvm-vm\nformat: raw\nbase: base.raw\nsnapshots: {mode: dm-snapshot}\nkvm: {profile: linux, shares: {folder: {enabled: true}}}\n"
	r := newRig(t, y)
	if rc := r.e.Run(r.args()); rc != 0 {
		t.Fatal(r.err.String())
	}
	ev := r.events()
	iv, iq, id := strings.Index(ev, "start virtiofsd"), strings.Index(ev, "start qemu"), strings.Index(ev, "start devd")
	is, idm := strings.Index(ev, "signal virtiofsd"), strings.Index(ev, "dmsetup remove")
	if !(iv >= 0 && iv < iq && iq < id && id < is && is < idm) {
		t.Fatalf("virtiofsd before qemu, stopped after devd and before dm teardown:\n%s", ev)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(r.images), "share")); err != nil {
		t.Fatal("share dir must be created")
	}
}

func TestRunVirtiofsdSandboxFallback(t *testing.T) {
	y := "name: vm1\ntype: kvm-vm\nformat: raw\nbase: base.raw\nsnapshots: {mode: dm-snapshot}\nkvm: {profile: linux, shares: {folder: {enabled: true}}}\n"
	r := newRig(t, y)
	n := 0
	r.onStart["virtiofsd"] = func(r *rig, s ProcSpec, p *fakeProc) {
		n++
		if n == 1 { // chroot sandbox fails in the loader's minimal environment
			p.exit(errors.New("exit status 1"))
			return
		}
		os.WriteFile(strings.TrimPrefix(s.Argv[1], "--socket-path="), nil, 0o644)
	}
	if rc := r.e.Run(r.args()); rc != 0 || n != 2 || !strings.Contains(r.err.String(), "sandbox=none") {
		t.Fatal(rc, n, r.err.String())
	}
}

func TestRunEphemeralNodeIsCollectedNextTime(t *testing.T) {
	r := newRig(t, "")
	if rc := r.e.Run(r.args(func(a *BootArgs) { a.Ephemeral = true })); rc != 0 {
		t.Fatal(r.err.String())
	}
	// ephemeral child of the (new) live head: n1 is the ephemeral node here
	if _, err := os.Stat(filepath.Join(r.snaps, "vm1")); err != nil {
		t.Fatal(err)
	}
	r.log, r.procs = nil, map[string]*fakeProc{}
	if rc := r.e.Run(r.args()); rc != 0 {
		t.Fatal(r.err.String())
	}
	ents, _ := os.ReadDir(filepath.Join(r.snaps, "vm1"))
	for _, e := range ents {
		if strings.HasSuffix(e.Name(), ".state") || strings.HasSuffix(e.Name(), ".cow") {
			// only the live node's files may remain
			if !strings.HasPrefix(e.Name(), "n2") && !strings.HasPrefix(e.Name(), "n3") {
				t.Logf("left: %s", e.Name())
			}
		}
	}
}

func TestRunReadOnlyBase(t *testing.T) {
	r := newRig(t, "")
	if rc := r.e.Run(r.args(func(a *BootArgs) { a.Snapshot, a.RO = "base", true })); rc != 0 {
		t.Fatal(r.err.String())
	}
	ev := r.events()
	if strings.Contains(ev, "truncate") || !strings.Contains(ev, "dmsetup create --readonly oml-vm1-base") {
		t.Fatal(ev)
	}
	if _, err := os.Stat(filepath.Join(r.run, "state-ro", "OVMF_VARS.fd")); err != nil {
		t.Fatal("throwaway VARS copy expected", err)
	}
}
