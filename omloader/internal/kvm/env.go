package kvm

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"omloader/internal/boot"
)

// ---- injectable environment of the launcher ----

// Clock abstracts time so orchestration tests run instantly.
type Clock interface {
	After(d time.Duration) <-chan time.Time
}

type realClock struct{}

func (realClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

// ProcSpec describes a long-running child (qemu/cage, virtiofsd, devd).
type ProcSpec struct {
	Name    string
	Argv    []string
	Env     []string
	LogFile string // stdout+stderr go here unless Stdout
	Stdin   bool   // inherit the launcher's stdin (cage needs the console)
	Stdout  bool   // inherit stdout/stderr (debug serial on the outer console)
}

// Proc is a started child.
type Proc interface {
	Pid() int
	Done() <-chan error // receives the Wait result once, then closes
	Signal(sig syscall.Signal) error
}

// Starter starts children.
type Starter interface {
	Start(ProcSpec) (Proc, error)
}

type osProc struct {
	cmd  *exec.Cmd
	done chan error
	log  *os.File
	fg   bool // the child's process group was made the foreground group of the console
}

func (p *osProc) Pid() int                        { return p.cmd.Process.Pid }
func (p *osProc) Done() <-chan error              { return p.done }
func (p *osProc) Signal(sig syscall.Signal) error { return p.cmd.Process.Signal(sig) }

// OSStarter runs real processes in their own process group (a console ^C must not hit them behind our back).
type OSStarter struct{}

func (OSStarter) Start(s ProcSpec) (Proc, error) {
	cmd := exec.Command(s.Argv[0], s.Argv[1:]...)
	cmd.Env = append(os.Environ(), s.Env...)
	p := &osProc{cmd: cmd, done: make(chan error, 1)}
	if s.Stdin {
		cmd.Stdin = os.Stdin
	}
	if s.Stdout {
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	} else if s.LogFile != "" {
		f, err := os.OpenFile(s.LogFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			return nil, err
		}
		p.log = f
		cmd.Stdout, cmd.Stderr = f, f
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if s.Stdin && isTTY(0) {
		// cage drives the console VT (tcsetattr/KD ioctls). In a background process group the first such call stops it with SIGTTOU/SIGTTIN
		// (found by test/e2e-kvm.sh: cage and qemu hung in state T until the QMP wait timed out): give the child's group the terminal.
		cmd.SysProcAttr.Foreground, cmd.SysProcAttr.Ctty = true, 0
		p.fg = true
	}
	if err := cmd.Start(); err != nil {
		if p.log != nil {
			p.log.Close()
		}
		return nil, err
	}
	go func() {
		err := cmd.Wait()
		if p.fg {
			reclaimTTY()
		}
		if p.log != nil {
			p.log.Close()
		}
		p.done <- err
		close(p.done)
	}()
	return p, nil
}

// Env bundles everything RunBoot touches outside pure computation. NewEnv gives the real one; tests replace fields.
type Env struct {
	R        boot.Runner // short commands (losetup, dmsetup, mount, omloader devd restore, systemctl, ...)
	Procs    Starter
	QMP      QMPDialer
	Clock    Clock
	Sig      <-chan os.Signal // SIGINT/SIGTERM of the launcher
	PowerBtn <-chan struct{}  // host power button presses (nil = none)

	Root     string // prefix of /proc /sys /dev probes ("" = "/")
	RunRoot  string // default RunRoot
	LookPath func(string) (string, error)
	// AttachAddon mounts the add-on (nil = cannot); called at most once when qemu is missing.
	AttachAddon func() error
	SelfBin     string // omloader binary (for `devd run|restore`)
	KillPID     func(pid int, sig syscall.Signal) error
	Rand        func() string
	Out, Err    io.Writer
}

// NewEnv returns the real environment.
func NewEnv(out, errw io.Writer) *Env {
	self, _ := os.Executable()
	e := &Env{R: &boot.ExecRunner{}, Procs: OSStarter{}, QMP: DialQMP, Clock: realClock{}, RunRoot: RunRoot,
		LookPath: exec.LookPath, SelfBin: self, KillPID: syscall.Kill, Out: out, Err: errw, Rand: randHex}
	e.AttachAddon = func() error { return NewAddon(e.R, out).Attach("") }
	return e
}

func (e *Env) path(p string) string {
	if e.Root == "" || e.Root == "/" {
		return p
	}
	return filepath.Join(e.Root, p)
}

func randHex() string {
	b := make([]byte, 6)
	if f, err := os.Open("/dev/urandom"); err == nil {
		f.Read(b)
		f.Close()
	}
	return fmt.Sprintf("%x", b)
}

func (e *Env) printf(f string, a ...any) {
	if e.Out != nil {
		fmt.Fprintf(e.Out, f, a...)
	}
}

func (e *Env) warnf(f string, a ...any) {
	if e.Err != nil {
		fmt.Fprintf(e.Err, "warning: "+f+"\n", a...)
	}
}

// devOf returns the block device name (basename of /proc/mounts source) of the mount holding path ("" = unknown).
func (e *Env) devOf(path string) string {
	b, err := os.ReadFile(e.path("/proc/mounts"))
	if err != nil {
		return ""
	}
	best, src := -1, ""
	for _, l := range strings.Split(string(b), "\n") {
		f := strings.Fields(l)
		if len(f) < 2 || !strings.HasPrefix(f[0], "/dev/") {
			continue
		}
		m := f[1]
		if (path == m || strings.HasPrefix(path, strings.TrimSuffix(m, "/")+"/") || m == "/") && len(m) > best {
			best, src = len(m), f[0]
		}
	}
	if src == "" {
		return ""
	}
	if r, err := filepath.EvalSymlinks(src); err == nil {
		src = r
	}
	return filepath.Base(src)
}

// isTTY reports whether fd is a terminal.
func isTTY(fd uintptr) bool {
	var t syscall.Termios
	_, _, e := syscall.Syscall(syscall.SYS_IOCTL, fd, syscall.TCGETS, uintptr(unsafe.Pointer(&t)))
	return e == 0
}

// reclaimTTY makes the launcher's own process group the foreground group of the console again (after the foreground child is gone;
// writing to a TOSTOP terminal from a background group would stop us).
func reclaimTTY() {
	signal.Ignore(syscall.SIGTTOU)
	defer signal.Reset(syscall.SIGTTOU)
	pg := syscall.Getpgrp()
	syscall.Syscall(syscall.SYS_IOCTL, 0, syscall.TIOCSPGRP, uintptr(unsafe.Pointer(&pg)))
}
