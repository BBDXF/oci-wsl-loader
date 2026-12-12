// Package devd is the kvm-vm USB hot-plug daemon (`omloader devd`): sysfs topology scanner, policy
// engine, QMP client, uevent listener, status file. Owner: L3.
//
// INVARIANT (user decision): USB forwarding exists only while a kvm-vm session runs. devd is never a
// resident service: no systemd unit, no udev rule, no autostart, no hook in the loader boot path, no
// host-boot chmod/ACL/driver unbind. It is a child of one running VM session (started by the launcher
// after QEMU's QMP socket is ready), refuses to start without a live QMP socket (Run -> ErrNoVM), refuses
// a second instance per VM (flock on devd.lock), exits when QEMU goes away and then runs the restore
// list. Nothing touches USB devices or evdev nodes before the QEMU instance exists: all effects go
// through QMP (placeholders, input-linux objects) or are recorded in the restore file after QEMU exists.
// Only plan/ports/status (read-only) work without a VM.
//
// Everything that reads the host takes an injectable root so it can run against fixture trees.
package devd

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

var (
	reDevName  = regexp.MustCompile(`^(\d+)-(\d+(?:\.\d+)*)$`)
	reRootHub  = regexp.MustCompile(`^usb(\d+)$`)
	rePortName = regexp.MustCompile(`^(.+)-port(\d+)$`)
)

// Iface is one USB interface of a device.
type Iface struct {
	Name  string `json:"name"`
	Class string `json:"class"` // bInterfaceClass, 2 hex digits ("03" = HID, "08" = storage)
}

// Device is one USB device (or root hub) found in sysfs.
type Device struct {
	Name     string   `json:"name"` // "usb1" or "1-6.1"
	Bus      int      `json:"bus"`
	Parent   string   `json:"parent,omitempty"`
	VID      string   `json:"vid,omitempty"`
	PID      string   `json:"pid,omitempty"`
	Product  string   `json:"product,omitempty"`
	Serial   string   `json:"serial,omitempty"`
	Speed    string   `json:"speed,omitempty"` // Mb/s as in sysfs ("480", "5000")
	Class    string   `json:"class,omitempty"` // bDeviceClass, 2 hex digits
	Ifaces   []Iface  `json:"ifaces,omitempty"`
	IsHub    bool     `json:"hub,omitempty"`
	RootHub  bool     `json:"root_hub,omitempty"`
	Block    []string `json:"block,omitempty"` // block device names below this device (sda, sda1 ...)
	Evdev    []string `json:"evdev,omitempty"` // input event nodes ("event7")
	dir      string
	hasPorts bool
}

// Port is one hub port (root hub or external hub). Path is the device path a device on it gets.
type Port struct {
	Hub         string  `json:"hub"` // hub device name ("usb1", "1-6")
	Num         int     `json:"num"`
	Path        string  `json:"path"` // "1-6", "1-6.1"
	Bus         int     `json:"bus"`
	Peer        string  `json:"peer,omitempty"` // sysfs `peer` port path ("2-8.1") if the kernel linked one
	Location    string  `json:"location,omitempty"`
	ConnectType string  `json:"connect_type,omitempty"`
	Device      *Device `json:"-"`
}

// Topology is a snapshot of the USB tree.
type Topology struct {
	Root       string
	Devices    map[string]*Device
	Ports      map[string]*Port // by Path
	Controller map[int]string   // bus -> PCI controller directory name (parent of the root hub)
}

// IsSS reports whether the hub owning this port runs at SuperSpeed (USB3 side).
func (t *Topology) IsSS(p *Port) bool {
	h := t.Devices[p.Hub]
	if h == nil {
		return false
	}
	n, _ := strconv.Atoi(h.Speed)
	return n >= 5000
}

func readAttr(dir, name string) string {
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func hex2(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if len(s) == 1 {
		s = "0" + s
	}
	return s
}

// PortPath returns the device path of port num of hub device `hub` ("usb2",8 -> "2-8"; "2-8",1 -> "2-8.1").
func PortPath(hub string, num int) string {
	if m := reRootHub.FindStringSubmatch(hub); m != nil {
		return fmt.Sprintf("%s-%d", m[1], num)
	}
	return fmt.Sprintf("%s.%d", hub, num)
}

func portFromName(s string) (path string, ok bool) { // "usb2-port8" / "2-8-port1"
	m := rePortName.FindStringSubmatch(s)
	if m == nil {
		return "", false
	}
	n, _ := strconv.Atoi(m[2])
	return PortPath(m[1], n), true
}

// Scan reads the USB tree below root (use "/" on a real host; sysfs lives at root/sys).
func Scan(root string) (*Topology, error) {
	base := filepath.Join(root, "sys/bus/usb/devices")
	ents, err := os.ReadDir(base)
	if err != nil {
		return nil, fmt.Errorf("scan usb: %w", err)
	}
	t := &Topology{Root: root, Devices: map[string]*Device{}, Ports: map[string]*Port{}, Controller: map[int]string{}}
	for _, e := range ents {
		name := e.Name()
		rm := reRootHub.FindStringSubmatch(name)
		dm := reDevName.FindStringSubmatch(name)
		if rm == nil && dm == nil {
			continue
		}
		real, err := filepath.EvalSymlinks(filepath.Join(base, name))
		if err != nil {
			continue
		}
		d := &Device{Name: name, dir: real}
		if rm != nil {
			d.Bus, _ = strconv.Atoi(rm[1])
			d.RootHub = true
			t.Controller[d.Bus] = filepath.Base(filepath.Dir(real))
		} else {
			d.Bus, _ = strconv.Atoi(dm[1])
			if i := strings.LastIndex(name, "."); i >= 0 {
				d.Parent = name[:i]
			} else {
				d.Parent = fmt.Sprintf("usb%d", d.Bus)
			}
		}
		d.VID, d.PID = readAttr(real, "idVendor"), readAttr(real, "idProduct")
		d.Product, d.Serial = readAttr(real, "product"), readAttr(real, "serial")
		d.Speed, d.Class = readAttr(real, "speed"), hex2(readAttr(real, "bDeviceClass"))
		d.IsHub = d.RootHub || d.Class == "09"
		t.Devices[name] = d
	}
	for _, d := range t.Devices {
		scanDevice(t, d)
	}
	for _, p := range t.Ports {
		p.Device = t.Devices[p.Path]
	}
	return t, nil
}

func scanDevice(t *Topology, d *Device) {
	ents, _ := os.ReadDir(d.dir)
	for _, e := range ents {
		n := e.Name()
		if !e.IsDir() || !strings.Contains(n, ":") { // interface dirs: "<dev>:<cfg>.<if>"
			continue
		}
		idir := filepath.Join(d.dir, n)
		class := hex2(readAttr(idir, "bInterfaceClass"))
		if class != "" {
			d.Ifaces = append(d.Ifaces, Iface{Name: n, Class: class})
			if class == "09" {
				d.IsHub = true
			}
		}
		walkInterface(d, idir, 0)
		// hub ports live in the interface dir: <dev>-portN
		pe, _ := os.ReadDir(idir)
		for _, x := range pe {
			path, ok := portFromName(x.Name())
			if !ok {
				continue
			}
			pdir := filepath.Join(idir, x.Name())
			p := &Port{Hub: d.Name, Path: path, Bus: d.Bus}
			p.Num, _ = strconv.Atoi(x.Name()[strings.LastIndex(x.Name(), "port")+4:])
			p.Location = readAttr(pdir, "location")
			p.ConnectType = readAttr(pdir, "connect_type")
			if l, err := os.Readlink(filepath.Join(pdir, "peer")); err == nil {
				if pp, ok := portFromName(filepath.Base(l)); ok {
					p.Peer = pp
				}
			}
			t.Ports[path] = p
			d.hasPorts = true
		}
	}
	sort.Slice(d.Ifaces, func(i, j int) bool { return d.Ifaces[i].Name < d.Ifaces[j].Name })
}

// walkInterface collects block devices and input event nodes below an interface directory,
// without descending into child USB devices.
func walkInterface(d *Device, dir string, depth int) {
	if depth > 8 {
		return
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range ents {
		n := e.Name()
		if !e.IsDir() || reDevName.MatchString(n) || rePortName.MatchString(n) {
			continue
		}
		sub := filepath.Join(dir, n)
		switch {
		case n == "block":
			be, _ := os.ReadDir(sub)
			for _, b := range be {
				d.Block = append(d.Block, b.Name())
				pe, _ := os.ReadDir(filepath.Join(sub, b.Name()))
				for _, p := range pe {
					if strings.HasPrefix(p.Name(), b.Name()) && p.IsDir() {
						d.Block = append(d.Block, p.Name())
					}
				}
			}
		case strings.HasPrefix(n, "event") && isDigits(n[5:]):
			d.Evdev = append(d.Evdev, n)
		default:
			walkInterface(d, sub, depth+1)
		}
	}
	sort.Strings(d.Block)
	sort.Strings(d.Evdev)
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// PureHID reports whether every interface is HID (class 03) and there is at least one.
func (d *Device) PureHID() bool {
	if len(d.Ifaces) == 0 {
		return false
	}
	for _, i := range d.Ifaces {
		if i.Class != "03" {
			return false
		}
	}
	return true
}

// HostPort splits a device path "1-6.1" into hostbus 1 and hostport "6.1" (QEMU usb-host properties).
func HostPort(path string) (bus int, port string, ok bool) {
	m := reDevName.FindStringSubmatch(path)
	if m == nil {
		return 0, "", false
	}
	b, _ := strconv.Atoi(m[1])
	return b, m[2], true
}

// SortedPortPaths returns port paths in stable numeric order (bus, then path components).
func (t *Topology) SortedPortPaths() []string {
	out := make([]string, 0, len(t.Ports))
	for p := range t.Ports {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return pathLess(out[i], out[j]) })
	return out
}

func pathLess(a, b string) bool {
	ka, kb := pathKey(a), pathKey(b)
	for i := 0; i < len(ka) && i < len(kb); i++ {
		if ka[i] != kb[i] {
			return ka[i] < kb[i]
		}
	}
	return len(ka) < len(kb)
}

func pathKey(p string) []int {
	var out []int
	for _, f := range strings.FieldsFunc(p, func(r rune) bool { return r == '-' || r == '.' }) {
		n, _ := strconv.Atoi(f)
		out = append(out, n)
	}
	return out
}
