package kvm

import (
	"encoding/binary"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
)

const (
	evKey    = 1
	keyPower = 116
	evSize   = 24 // struct input_event on 64-bit: timeval(16) + type(2) + code(2) + value(4)
)

// IsPowerPress reports whether a raw input_event is a power-key press.
func IsPowerPress(b []byte) bool {
	if len(b) < evSize {
		return false
	}
	return binary.LittleEndian.Uint16(b[16:]) == evKey && binary.LittleEndian.Uint16(b[18:]) == keyPower && binary.LittleEndian.Uint32(b[20:]) == 1
}

// powerEventDevices lists /dev/input/eventN of devices named "Power Button" (ACPI button devices).
func (e *Env) powerEventDevices() []string {
	names, _ := filepathGlob(e.path("/sys/class/input/input*/name"))
	var out []string
	for _, n := range names {
		b, err := os.ReadFile(n)
		if err != nil || !strings.Contains(string(b), "Power Button") {
			continue
		}
		evs, _ := filepathGlob(filepath.Join(filepath.Dir(n), "event*"))
		for _, ev := range evs {
			out = append(out, e.path("/dev/input/"+filepath.Base(ev)))
		}
	}
	return out
}

// WatchHost wires the real host signals into e: SIGINT/SIGTERM and the ACPI power button (read-only evdev, no grab).
// ⚠ The loader's systemd-logind may ALSO act on the power key (HandlePowerKey=poweroff) and shut the host down
// under the VM; L6 must check that logind ignores it while a VM runs (`HandlePowerKey=ignore` drop-in in the payload).
func (e *Env) WatchHost() (stop func()) {
	sc := make(chan os.Signal, 4)
	signal.Notify(sc, syscall.SIGINT, syscall.SIGTERM)
	e.Sig = sc
	pb := make(chan struct{}, 4)
	e.PowerBtn = pb
	var files []*os.File
	for _, dev := range e.powerEventDevices() {
		f, err := os.Open(dev)
		if err != nil {
			continue
		}
		files = append(files, f)
		go func(f *os.File) {
			buf := make([]byte, evSize)
			for {
				if _, err := f.Read(buf); err != nil {
					return
				}
				if IsPowerPress(buf) {
					select {
					case pb <- struct{}{}:
					default:
					}
				}
			}
		}(f)
	}
	return func() {
		signal.Stop(sc)
		for _, f := range files {
			f.Close()
		}
	}
}
