package devd

import (
	"fmt"
	"strings"

	"omloader/internal/kvm/devdcfg"
)

// Port states reported to the TUI.
const (
	StateEmpty     = "empty"
	StateConnected = "connected"
	StateExcluded  = "excluded"
	StateOptout    = "optout"
	StateOverflow  = "overflow"
)

// Via says how a present device reaches the guest.
const (
	ViaUSBHost = "usb-host"
	ViaEvdev   = "evdev"
	ViaWindow  = "window"
)

// PathPlan is the desired state of one sysfs port path.
type PathPlan struct {
	Path    string `json:"path"`
	SS      bool   `json:"ss"`
	Want    bool   `json:"want"`                 // a usb-host placeholder should exist
	Present bool   `json:"present"`              // a (forwardable) device is on it right now
	Fixed   int    `json:"fixed,omitempty"`      // table mode: guest bus port that must be used
	Guest   int    `json:"guest_port,omitempty"` // filled in after allocation
}

// PortPlan is the decision for one connector / table entry.
type PortPlan struct {
	Name       string     `json:"name"`
	ID         string     `json:"id"`
	State      string     `json:"state"`
	Reason     string     `json:"reason,omitempty"`
	Via        string     `json:"via,omitempty"`
	Product    string     `json:"product,omitempty"`
	VIDPID     string     `json:"vidpid,omitempty"`
	Speed      string     `json:"speed,omitempty"`
	GuestSlot  int        `json:"guest_slot,omitempty"`
	Pair       string     `json:"pair"`
	Unverified bool       `json:"unverified,omitempty"`
	HostPorts  []string   `json:"hostports"`
	Paths      []PathPlan `json:"paths"`
	Device     *Device    `json:"-"`
}

// EvdevWant is an input-linux object devd should create (hid.mode=evdev).
type EvdevWant struct {
	ID     string `json:"id"` // QOM id
	Node   string `json:"node"`
	Device string `json:"device"` // owning USB device path
}

// Plan is the output of the policy engine (pure function of config + topology + exclusions).
type Plan struct {
	Ports    []*PortPlan `json:"ports"`
	Evdev    []EvdevWant `json:"evdev,omitempty"`
	Warnings []string    `json:"warnings,omitempty"`
}

// Candidates lists wanted paths in allocation priority order: present devices first, then the rest.
func (p *Plan) Candidates() []*PathPlan {
	var a, b []*PathPlan
	for _, pp := range p.Ports {
		for i := range pp.Paths {
			x := &pp.Paths[i]
			if !x.Want {
				continue
			}
			if x.Present {
				a = append(a, x)
			} else {
				b = append(b, x)
			}
		}
	}
	return append(a, b...)
}

func matches(m devdcfg.Match, d *Device, path string, connPaths []string) bool {
	if m == (devdcfg.Match{}) {
		return false
	}
	if m.Port != "" {
		ok := m.Port == path
		for _, c := range connPaths {
			ok = ok || c == m.Port
		}
		if !ok {
			return false
		}
	}
	if m.VID != "" || m.PID != "" || m.Class != "" {
		if d == nil {
			return false
		}
		if m.VID != "" && !strings.EqualFold(m.VID, d.VID) || m.PID != "" && !strings.EqualFold(m.PID, d.PID) {
			return false
		}
		if m.Class != "" && !classMatch(m.Class, d) {
			return false
		}
	}
	return true
}

var classNames = map[string]string{"hid": "03", "storage": "08", "audio": "01", "video": "0e", "wireless": "e0", "hub": "09", "printer": "07", "serial": "0a", "cdc": "02"}

func classMatch(want string, d *Device) bool {
	w := strings.ToLower(want)
	if h, ok := classNames[w]; ok {
		w = h
	}
	w = hex2(w)
	if d.Class == w {
		return true
	}
	for _, i := range d.Ifaces {
		if i.Class == w {
			return true
		}
	}
	return false
}

// firstException returns the action of the first matching exception ("" = none).
func firstException(cfg *devdcfg.Config, d *Device, path string, conn []string) string {
	for _, e := range cfg.Exceptions {
		if matches(e.Match, d, path, conn) {
			return e.Action
		}
	}
	return ""
}

func hardExcluded(ex Exclusions, path string) (string, bool) {
	for p := path; ; {
		if r, ok := ex[p]; ok && (r == ReasonBoot || r == ReasonStore) {
			return r, true
		}
		i := strings.LastIndex(p, ".")
		if i < 0 {
			return "", false
		}
		p = p[:i]
	}
}

// inExcludes reports whether path is in the per-machine opt-out exclude list (policy "all").
func inExcludes(excludes []string, path string) bool {
	for _, x := range excludes {
		if x == path {
			return true
		}
	}
	return false
}

// decideDevice: should device d on path be forwarded, and how?
func decideDevice(cfg *devdcfg.Config, d *Device, path string, conn []string, ex Exclusions, table bool) (forward bool, via, reason string) {
	act := firstException(cfg, d, path, conn)
	if act == "host" {
		return false, "", "exception-host"
	}
	if d.IsHub {
		return false, "", "hub"
	}
	if act == "vm" {
		return true, ViaUSBHost, "exception-vm"
	}
	if r := ex[path]; r == ReasonMounted && !table {
		return false, "", ReasonMounted
	}
	if d.PureHID() {
		switch cfg.HID.Mode {
		case "window":
			return false, ViaWindow, "hid-window"
		case "evdev":
			return false, ViaEvdev, "hid-evdev"
		}
	}
	return true, ViaUSBHost, ""
}

func keepEvdev(cfg *devdcfg.Config, d *Device, node string) bool {
	for _, k := range cfg.Exclude.EvdevKeep {
		if k == node || k == "/dev/input/"+node || (k != "" && d.Product != "" && strings.Contains(strings.ToLower(d.Product), strings.ToLower(k))) {
			return true
		}
	}
	return false
}

// Decide is the policy engine. Pure: no I/O.
func Decide(cfg *devdcfg.Config, t *Topology, ex Exclusions) *Plan {
	plan := &Plan{}
	if cfg.Ports.Policy == "table" {
		decideTable(cfg, t, ex, plan)
	} else {
		for _, c := range BuildConnectors(t) {
			pp := &PortPlan{Name: c.ID, ID: c.ID, Pair: c.Pair, Unverified: c.Unverified, HostPorts: c.Paths}
			for _, path := range c.Paths {
				pp.Paths = append(pp.Paths, PathPlan{Path: path, SS: t.IsSS(t.Ports[path])})
			}
			plan.Ports = append(plan.Ports, pp)
			judge(cfg, t, ex, plan, pp, false)
		}
	}
	return plan
}

func decideTable(cfg *devdcfg.Config, t *Topology, ex Exclusions, plan *Plan) {
	maxSlot := 0
	for _, e := range cfg.Ports.Table {
		if e.GuestSlot > maxSlot {
			maxSlot = e.GuestSlot
		}
	}
	B := max(cfg.XHCI.P2, cfg.XHCI.P3)
	next := maxSlot
	for _, e := range cfg.Ports.Table {
		slot := e.GuestSlot
		if slot <= 0 {
			next++
			slot = next
		}
		pp := &PortPlan{Name: e.Name, ID: e.Name, GuestSlot: slot, Pair: PairNone, HostPorts: e.HostPorts}
		if len(e.HostPorts) > 1 {
			pp.Pair = "table"
		}
		for j, path := range e.HostPorts {
			ss := j == 1
			if p := t.Ports[path]; p != nil {
				ss = t.IsSS(p)
			}
			fixed := slot
			if ss {
				fixed = maxSlot0(cfg, next) + slot // SS placeholders live above the HS block (one USB bus port per device)
			}
			if fixed > B || (ss && fixed > cfg.XHCI.P3) || (!ss && fixed > cfg.XHCI.P2) {
				plan.Warnings = append(plan.Warnings, fmt.Sprintf("port %s: guest bus port %d for %s exceeds xHCI budget (p2=%d p3=%d)", e.Name, fixed, path, cfg.XHCI.P2, cfg.XHCI.P3))
				fixed = -1
			}
			pp.Paths = append(pp.Paths, PathPlan{Path: path, SS: ss, Fixed: fixed})
		}
		plan.Ports = append(plan.Ports, pp)
		if e.Optout {
			pp.State, pp.Reason = StateOptout, "optout"
			continue
		}
		judge(cfg, t, ex, plan, pp, true)
	}
}

// maxSlot0 is the size of the HS block in table mode (highest slot number in use).
func maxSlot0(cfg *devdcfg.Config, next int) int {
	m := next
	for _, e := range cfg.Ports.Table {
		if e.GuestSlot > m {
			m = e.GuestSlot
		}
	}
	return m
}

// judge fills State/Want/Present/Via of pp.
func judge(cfg *devdcfg.Config, t *Topology, ex Exclusions, plan *Plan, pp *PortPlan, table bool) {
	conn := pp.HostPorts
	// connector-level exclusions
	for _, path := range conn {
		if r, ok := hardExcluded(ex, path); ok {
			pp.State, pp.Reason = StateExcluded, r
			return
		}
	}
	for _, path := range conn {
		if firstException(cfg, nil, path, conn) == "host" {
			pp.State, pp.Reason = StateExcluded, "exception-host"
			return
		}
	}
	for _, path := range conn {
		if p := t.Ports[path]; p != nil && p.Device != nil && p.Device.IsHub {
			pp.State, pp.Reason = StateExcluded, "hub"
			return
		}
	}
	for _, path := range conn {
		if d := deviceOn(t, path); d != nil && ex[path] == ReasonMounted && !table && firstException(cfg, d, path, conn) != "vm" {
			pp.State, pp.Reason = StateExcluded, ReasonMounted
			return
		}
	}
	// policy "all": an explicitly opted-out port (per-machine exclude list) never forwards
	if !table {
		for _, path := range conn {
			if inExcludes(cfg.Ports.Excludes, path) {
				pp.State, pp.Reason = StateOptout, "optout"
				return
			}
		}
	}
	pp.State = StateEmpty
	for i := range pp.Paths {
		x := &pp.Paths[i]
		x.Want = true
		d := deviceOn(t, x.Path)
		if d == nil {
			continue
		}
		pp.Device, pp.Product, pp.VIDPID, pp.Speed = d, d.Product, d.VID+":"+d.PID, d.Speed
		fwd, via, reason := decideDevice(cfg, d, x.Path, conn, ex, table)
		switch {
		case fwd:
			x.Present = true
			pp.State, pp.Via = StateConnected, via
		case via == ViaWindow || via == ViaEvdev:
			x.Want = false
			pp.State, pp.Via = StateConnected, via
			if via == ViaEvdev {
				for _, n := range d.Evdev {
					if !keepEvdev(cfg, d, n) {
						plan.Evdev = append(plan.Evdev, EvdevWant{ID: "omev-" + n, Node: n, Device: x.Path})
					}
				}
			}
		default:
			x.Want = false
			pp.State, pp.Reason = StateExcluded, reason
		}
	}
}

func deviceOn(t *Topology, path string) *Device {
	if p := t.Ports[path]; p != nil {
		return p.Device
	}
	return t.Devices[path]
}
