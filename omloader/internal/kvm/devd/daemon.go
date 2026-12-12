package devd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"omloader/internal/kvm/devdcfg"
)

// ErrNoVM: `devd run` was started without a live QEMU QMP socket (user invariant: no USB forwarding
// unless a kvm-vm session is running).
var ErrNoVM = errors.New("devd: no running kvm-vm (QMP socket missing or not accepting); devd only runs as a child of a live VM session")

// ErrAlreadyRunning: another devd holds the lock of this VM.
var ErrAlreadyRunning = errors.New("devd: another devd instance is already running for this VM")

// Options for Run.
type Options struct {
	Cfg      *devdcfg.Config
	Root     string // host root, default "/"
	RunDir   string // default dir of Cfg.QMP
	QEMUPid  int    // optional: also treated as gone when /proc/<pid> disappears
	Out      io.Writer
	Quiet    time.Duration // uevent debounce, default 300ms
	Dial     func() (QMP, error)
	Uevents  <-chan Uevent // nil: opened from netlink
	Alive    func() bool   // nil: socket probe
	Tick     time.Duration // default 1s
	NoHotkey bool
}

func (o *Options) defaults() {
	if o.Root == "" {
		o.Root = "/"
	}
	if o.RunDir == "" {
		o.RunDir = filepath.Dir(o.Cfg.QMP)
	}
	if o.Out == nil {
		o.Out = io.Discard
	}
	if o.Quiet == 0 {
		o.Quiet = 300 * time.Millisecond
	}
	if o.Tick == 0 {
		o.Tick = time.Second
	}
	if o.Dial == nil {
		o.Dial = func() (QMP, error) { c, err := Dial(o.Cfg.QMP); return c, err }
	}
	if o.Alive == nil {
		o.Alive = func() bool { return QMPAlive(o.Cfg.QMP) && (o.QEMUPid <= 0 || pidAlive(o.Root, o.QEMUPid)) }
	}
}

// QMPAlive is true when path is a unix socket that accepts connections. It sends nothing.
func QMPAlive(path string) bool {
	fi, err := os.Stat(path)
	if err != nil || fi.Mode()&os.ModeSocket == 0 {
		return false
	}
	c, err := net.DialTimeout("unix", path, 2*time.Second)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

func pidAlive(root string, pid int) bool {
	_, err := os.Stat(filepath.Join(root, "proc", fmt.Sprint(pid)))
	return err == nil
}

// Lock takes the per-VM flock; release with the returned func.
func Lock(runDir string) (func(), error) {
	f, err := os.OpenFile(filepath.Join(runDir, LockFile), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, ErrAlreadyRunning
	}
	return func() { syscall.Flock(int(f.Fd()), syscall.LOCK_UN); f.Close() }, nil
}

// Run is the daemon. Precondition (enforced FIRST, before any sysfs/evdev access): QEMU's QMP socket is
// live. It returns nil when QEMU went away or ctx was cancelled, after running the restore path.
func Run(ctx context.Context, o Options) error {
	o.defaults()
	if !o.Alive() {
		return ErrNoVM
	}
	unlock, err := Lock(o.RunDir)
	if err != nil {
		return err
	}
	defer unlock()

	e := NewEngine(o.Cfg, o.Root)
	e.Log = func(f string, a ...any) { fmt.Fprintf(o.Out, "devd: "+f+"\n", a...) }
	statusPath := filepath.Join(o.RunDir, StatusFile)
	restorePath := filepath.Join(o.RunDir, RestoreFile)

	ev := o.Uevents
	if ev == nil {
		stop := make(chan struct{})
		defer close(stop)
		if ev, err = ListenUevents(stop); err != nil {
			return err
		}
	}

	var hk *Hotkeys
	if !o.NoHotkey && o.Cfg.Hotkeys.ForceStop != "" {
		combo, err := ParseCombo(o.Cfg.Hotkeys.ForceStop)
		if err != nil {
			e.Log("%v (hotkey disabled)", err)
		} else {
			hk = &Hotkeys{Root: o.Root, Combo: combo, Fire: func() {
				e.Log("force_stop hotkey: quitting QEMU")
				if q, err := o.Dial(); err == nil {
					q.Execute("quit", nil)
					q.Close()
				}
			}}
		}
	}

	pass := func() (pending bool) {
		q, err := o.Dial()
		if err != nil {
			e.Log("qmp: %v", err)
			return true
		}
		defer q.Close()
		plan, pending, err := e.Pass(q, time.Now())
		if err != nil {
			e.Log("%v", err)
		}
		if plan == nil {
			return true
		}
		st := e.Status(plan, os.Getpid(), false)
		if info, err := InfoUSB(q); err == nil {
			st.Attached = info
		}
		WriteJSON(statusPath, st)
		WriteJSON(restorePath, e.restoreRecord())
		if hk != nil {
			hk.Sync(ctx)
		}
		return pending
	}

	deb := &Debouncer{Quiet: o.Quiet}
	pending := pass()
	tick := time.NewTicker(o.Tick)
	defer tick.Stop()
	bad, n := 0, 0
	for {
		select {
		case <-ctx.Done():
			return e.shutdown(o, restorePath, statusPath)
		case u, ok := <-ev:
			if !ok {
				ev = nil
				continue
			}
			_ = u
			deb.Event(time.Now())
		case <-tick.C:
			n++
			if n%2 == 0 { // liveness probe every 2 ticks
				if o.Alive() {
					bad = 0
				} else if bad++; bad >= 2 {
					e.Log("QEMU is gone; restoring host devices")
					return e.shutdown(o, restorePath, statusPath)
				}
			}
			if deb.Due(time.Now()) || pending {
				pending = pass()
			}
		}
	}
}

type restoreRecord struct {
	PID         int      `json:"pid"`
	Placeholder []string `json:"placeholders"` // usb paths with a usb-host placeholder
	Evdev       []string `json:"evdev_ids"`
	QMP         string   `json:"qmp"`
}

func (e *Engine) restoreRecord() restoreRecord {
	r := restoreRecord{PID: os.Getpid(), QMP: e.Cfg.QMP, Evdev: e.EvdevIDs()}
	for p := range e.Alloc.Assigned {
		r.Placeholder = append(r.Placeholder, p)
	}
	return r
}

func (e *Engine) shutdown(o Options, restorePath, statusPath string) error {
	rec := e.restoreRecord()
	WriteJSON(restorePath, rec)
	err := Restore(o.Root, o.RunDir, o.Out)
	os.Remove(statusPath)
	return err
}
