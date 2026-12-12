package devd

import (
	"context"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

var keyCodes = map[string]int{
	"esc": 1, "backspace": 14, "tab": 15, "enter": 28, "space": 57, "sysrq": 99, "insert": 110, "delete": 111,
	"home": 102, "end": 107, "pause": 119,
	"q": 16, "w": 17, "e": 18, "r": 19, "t": 20, "y": 21, "u": 22, "i": 23, "o": 24, "p": 25,
	"a": 30, "s": 31, "d": 32, "f": 33, "g": 34, "h": 35, "j": 36, "k": 37, "l": 38,
	"z": 44, "x": 45, "c": 46, "v": 47, "b": 48, "n": 49, "m": 50,
	"1": 2, "2": 3, "3": 4, "4": 5, "5": 6, "6": 7, "7": 8, "8": 9, "9": 10, "0": 11,
	"f1": 59, "f2": 60, "f3": 61, "f4": 62, "f5": 63, "f6": 64, "f7": 65, "f8": 66, "f9": 67, "f10": 68, "f11": 87, "f12": 88,
}

var modCodes = map[string][]int{"ctrl": {29, 97}, "shift": {42, 54}, "alt": {56, 100}, "meta": {125, 126}}

// Combo is a parsed "ctrl+alt+shift+f12" hotkey.
type Combo struct {
	Mods []string
	Key  int
}

// ParseCombo parses a hotkey string.
func ParseCombo(s string) (Combo, error) {
	var c Combo
	parts := strings.Split(strings.ToLower(strings.ReplaceAll(s, " ", "")), "+")
	for i, p := range parts {
		if _, ok := modCodes[p]; ok && i < len(parts)-1 {
			c.Mods = append(c.Mods, p)
			continue
		}
		code, ok := keyCodes[p]
		if !ok || i != len(parts)-1 {
			return c, fmt.Errorf("hotkey %q: unknown key %q", s, p)
		}
		c.Key = code
	}
	if c.Key == 0 {
		return c, fmt.Errorf("hotkey %q: no key", s)
	}
	return c, nil
}

// ComboTracker tracks pressed keys of one device and fires when Key goes down with all mods held.
type ComboTracker struct {
	c    Combo
	down map[int]bool
}

func NewComboTracker(c Combo) *ComboTracker { return &ComboTracker{c: c, down: map[int]bool{}} }

// Feed handles one EV_KEY event (value 0 up, 1 down, 2 repeat); true = hotkey fired.
func (t *ComboTracker) Feed(code, value int) bool {
	if value == 0 {
		delete(t.down, code)
		return false
	}
	t.down[code] = true
	if value != 1 || code != t.c.Key {
		return false
	}
	for _, m := range t.c.Mods {
		ok := false
		for _, mc := range modCodes[m] {
			ok = ok || t.down[mc]
		}
		if !ok {
			return false
		}
	}
	return true
}

// CapBit tests bit n of a sysfs capabilities bitmap ("hex words, most significant first, 64-bit words").
func CapBit(caps string, n int) bool {
	words := strings.Fields(caps)
	i := len(words) - 1 - n/64
	if i < 0 || i >= len(words) {
		return false
	}
	v, err := strconv.ParseUint(words[i], 16, 64)
	return err == nil && v&(1<<(uint(n)%64)) != 0
}

// KeyboardNodes lists /dev/input event nodes whose sysfs capabilities contain KEY_ESC and KEY_A.
func KeyboardNodes(root string) []string {
	m, _ := filepath.Glob(filepath.Join(root, "sys/class/input/event*"))
	var out []string
	for _, d := range m {
		caps := readAttr(filepath.Join(d, "device/capabilities"), "key")
		if CapBit(caps, 1) && CapBit(caps, 30) {
			out = append(out, filepath.Base(d))
		}
	}
	return out
}

var inputEventSize = int(unsafe.Sizeof(syscall.Timeval{})) + 8

// Hotkeys passively reads keyboards (never EVIOCGRAB; read-only open) and calls fire on the combo. A
// keyboard currently grabbed by QEMU's input-linux delivers nothing here (kernel semantics); toggle the
// grab back to the host first. Only ever started after QEMU exists.
type Hotkeys struct {
	Root  string // "/" or fixture root (dev nodes at Root/dev/input)
	Combo Combo
	Fire  func()
	mu    sync.Mutex
	open  map[string]bool
}

// Sync opens readers for keyboards not yet watched.
func (h *Hotkeys) Sync(ctx context.Context) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.open == nil {
		h.open = map[string]bool{}
	}
	for _, n := range KeyboardNodes(h.Root) {
		if h.open[n] {
			continue
		}
		f, err := os.Open(filepath.Join(h.Root, "dev/input", n))
		if err != nil {
			continue
		}
		h.open[n] = true
		go func(n string, f *os.File) {
			defer f.Close()
			defer func() { h.mu.Lock(); delete(h.open, n); h.mu.Unlock() }()
			go func() { <-ctx.Done(); f.SetReadDeadline(time.Now()) }()
			tr := NewComboTracker(h.Combo)
			buf := make([]byte, inputEventSize)
			for {
				if _, err := readFull(f, buf); err != nil {
					return
				}
				o := inputEventSize - 8
				typ := binary.LittleEndian.Uint16(buf[o:])
				code := binary.LittleEndian.Uint16(buf[o+2:])
				val := int32(binary.LittleEndian.Uint32(buf[o+4:]))
				if typ == 1 && tr.Feed(int(code), int(val)) {
					h.Fire()
				}
			}
		}(n, f)
	}
}

func readFull(f *os.File, b []byte) (int, error) {
	n := 0
	for n < len(b) {
		m, err := f.Read(b[n:])
		n += m
		if err != nil {
			return n, err
		}
	}
	return n, nil
}
