package tui

import (
	"context"
	"fmt"
	"io"
	"strings"
)

// ---- data supplied by the optional KVMService (cmd/omloader/tui_kvm.go runs the omloader CLI; tests use a fake) ----

// AddonInfo is `omloader kvm addon status`.
type AddonInfo struct {
	Attached bool
	State    string // detached | attached | partially attached ...
	File     string // "" = kvm.sqfs not found
	Size     string // "12.3 MiB"
	Problem  string
}

// DoctorLine is one `omloader kvm doctor` line (Status: ok | warn | fail).
type DoctorLine struct{ Status, Name, Detail string }

// KVMStatus is the host-wide part of the KVM screen.
type KVMStatus struct {
	Addon  AddonInfo
	Doctor []DoctorLine
	Err    string // doctor/addon could not be run
}

// KVMPlanView is `omloader kvm plan IMAGE` for the selected image: the plan lines (vCPUs, memory, governor, notes) and the display mode.
type KVMPlanView struct {
	Lines   []string
	Display string // local | vfio
	Err     string
}

// PortEntry is one row of the port table in boot.yaml kvm.ports.tables.<machine-id>.
type PortEntry struct {
	Name      string
	HostPorts []string
	GuestSlot int
	OptOut    bool
}

// PortRow is one physical connector (HS/SS pair) with the device on it and what the policies would do.
type PortRow struct {
	ID         string
	Paths      []string // HS first, SS second
	Pair       string   // peer | heuristic | none
	Unverified bool
	Depth      int
	Device     string // product, "" = empty
	VIDPID     string
	State      string // devd plan state: empty|connected|excluded|optout|overflow
	Reason     string // hub|boot|store|mounted|...
	AllFwd     bool   // forwarded under policy all
	TableFwd   bool   // forwarded under policy table (listed and not opted out)
	InTable    bool
	TableName  string
	OptOut     bool
}

// PortsView is the VM-ports screen data.
type PortsView struct {
	MachineID string // "" = unknown (the table cannot be saved)
	Policy    string // policy that applies on this machine: all | table
	Rows      []PortRow
	Table     []PortEntry
	Excludes  []string // policy "all": host port paths opted out (never forwarded)
	Notes     []string
}

// PortFound is one `omloader devd learn` JSON line.
type PortFound struct {
	Connector  string
	Paths      []string
	Pair       string
	Unverified bool
	Device     string
	VIDPID     string
	Speed      string
}

// KVMService is implemented by services that support kvm-vm (the Service may or may not implement it).
type KVMService interface {
	KVMStatus() KVMStatus
	KVMPlan(image string) KVMPlanView
	KVMAddon(ctx context.Context, attach bool, w io.Writer) error
	Ports() (PortsView, error)
	// PortsLearn starts `devd learn` (read-only uevent listener); the channel closes when ctx is cancelled or learn ends.
	PortsLearn(ctx context.Context) (<-chan PortFound, error)
	// SavePorts writes the machine's port policy: under "all" the exclude list, under "table" the port table.
	SavePorts(machineID, policy string, entries []PortEntry, excludes []string) error
}

// ---- model ----

type learnState struct {
	cancel context.CancelFunc
	ch     <-chan PortFound
}

func (m *Model) kvmSvc() KVMService { s, _ := m.Svc.(KVMService); return s }

func isKVM(im ImageInfo) bool { return im.Type == "kvm-vm" }

// Notice shows a one-line message on the first frame (e.g. the result of the kvm-vm that just ran).
func (m *Model) Notice(s string, warn bool) {
	if warn {
		m.warn(s)
	} else {
		m.say(s)
	}
}

// openKVM is `K` on the Images/Detail screens.
func (m *Model) openKVM() {
	if m.kvmSvc() == nil {
		m.warn(L.KVM.NoSvc)
		return
	}
	if m.Screen == ScrDetail && m.imageType(m.image) == "kvm-vm" {
		m.kvmImg = m.image
	} else if len(m.images) > 0 && m.isel < len(m.images) && isKVM(m.images[m.isel]) {
		m.kvmImg = m.images[m.isel].Name
	} else if m.kvmImg == "" || m.imageType(m.kvmImg) == "" {
		m.kvmImg = ""
		for _, im := range m.images {
			if isKVM(im) {
				m.kvmImg = im.Name
				break
			}
		}
	}
	m.Screen = ScrKVM
	m.loadKVM()
}

func (m *Model) imageType(name string) string {
	for _, im := range m.images {
		if im.Name == name {
			return im.Type
		}
	}
	return ""
}

func (m *Model) loadKVM() {
	s := m.kvmSvc()
	st := s.KVMStatus()
	m.kvmSt = &st
	m.kvmPlan = nil
	if m.kvmImg != "" {
		p := s.KVMPlan(m.kvmImg)
		m.kvmPlan = &p
	}
}

func (m *Model) kvmImages() []string {
	var out []string
	for _, im := range m.images {
		if isKVM(im) {
			out = append(out, im.Name)
		}
	}
	return out
}

func (m *Model) kvmKey(k Key, act string) {
	r := k.Rune
	if k.Name != "" {
		r = 0
	}
	switch {
	case act == "back" || r == 'q' || r == 'h' || k.Name == "left" || k.Name == "bs":
		m.Screen = ScrImages
		m.RefreshImages()
	case r == 'r':
		m.loadKVM()
		m.say(L.Refreshed)
	case r == 'n':
		l := m.kvmImages()
		for i, n := range l {
			if n == m.kvmImg {
				m.kvmImg = l[(i+1)%len(l)]
				m.loadKVM()
				return
			}
		}
		if len(l) > 0 {
			m.kvmImg = l[0]
			m.loadKVM()
		}
	case r == 'p':
		m.openPorts()
	case r == 'a' || act == "select":
		m.addonToggle()
	}
}

func (m *Model) addonToggle() {
	if m.kvmSt == nil {
		return
	}
	attach := !m.kvmSt.Addon.Attached
	ask, title := L.KVM.AttachAsk, L.KVM.AttachTitle
	if !attach {
		ask, title = L.KVM.DetachAsk, L.KVM.DetachTitle
	} else if m.kvmSt.Addon.File == "" {
		m.warn(L.KVM.AddonMissing)
		return
	}
	m.confirm(title, !attach, []string{ask}, func() {
		s := m.kvmSvc()
		m.startOp(title, func(ctx context.Context, w io.Writer) error { return s.KVMAddon(ctx, attach, w) }, func(error) { m.loadKVM() })
	})
}

// ---- ports ----

func (m *Model) openPorts() {
	s := m.kvmSvc()
	if s == nil {
		return
	}
	m.loadPorts()
	m.Screen = ScrPorts
}

func (m *Model) loadPorts() {
	v, err := m.kvmSvc().Ports()
	if err != nil {
		m.fail(err)
		return
	}
	m.ports = &v
	if m.psel >= len(v.Rows) {
		m.psel = len(v.Rows) - 1
	}
	if m.psel < 0 {
		m.psel = 0
	}
}

func (m *Model) portsKey(k Key, act string) {
	n := 0
	if m.ports != nil {
		n = len(m.ports.Rows)
	}
	m.psel = moveSel(act, m.psel, n, m.bodyRows())
	m.ptop = keepVisible(m.psel, m.ptop, m.bodyRows()-4)
	r := k.Rune
	if k.Name != "" {
		r = 0
	}
	switch {
	case act == "back" || r == 'q' || r == 'h' || k.Name == "left" || k.Name == "bs":
		m.Screen = ScrKVM
	case r == 'r':
		m.loadPorts()
		m.say(L.Refreshed)
	case r == 'a':
		m.startLearn()
	case r == 'o' && n > 0:
		m.toggleOptout(m.ports.Rows[m.psel])
	case r == 'x' && n > 0:
		m.removeEntry(m.ports.Rows[m.psel])
	}
}

func (m *Model) canSave() bool { return m.ports != nil && m.ports.MachineID != "" }

func (m *Model) savePorts(entries []PortEntry, excludes []string, okMsg string) {
	if err := m.kvmSvc().SavePorts(m.ports.MachineID, m.ports.Policy, entries, excludes); err != nil {
		m.fail(err)
		return
	}
	m.loadPorts()
	m.say(okMsg)
}

// toggleOptout flips a port's forwarding: under policy "all" it toggles the exclude list, under "table" the opt-out flag.
func (m *Model) toggleOptout(row PortRow) {
	if !m.canSave() {
		m.warn(L.KVM.LearnNoMachine)
		return
	}
	if m.ports.Policy != "all" {
		m.toggleTableOptout(row)
		return
	}
	excludes := append([]string{}, m.ports.Excludes...)
	already := rowExcluded(excludes, row.Paths)
	if !already && row.Device != "" && row.AllFwd {
		// opting out would stop forwarding a currently-attached device
		lines := []string{L.KVM.OptoutAsk}
		if row.Reason == "" {
			lines = append(lines, "")
		}
		m.confirm(L.KVM.PortsTitle, true, lines, func() {
			m.savePorts(nil, addExclude(excludes, row.Paths), "opt-out saved")
		})
		return
	}
	if already {
		excludes = removeExclude(excludes, row.Paths)
	} else {
		excludes = addExclude(excludes, row.Paths)
	}
	m.savePorts(nil, excludes, "opt-out: "+fmt.Sprint(!already))
}

func (m *Model) toggleTableOptout(row PortRow) {
	tbl := append([]PortEntry{}, m.ports.Table...)
	for i := range tbl {
		if samePorts(tbl[i].HostPorts, row.Paths) {
			tbl[i].OptOut = !tbl[i].OptOut
			m.savePorts(tbl, nil, "opt-out: "+fmt.Sprint(tbl[i].OptOut))
			return
		}
	}
	slot := freeSlot(tbl)
	if slot == 0 {
		m.warn("no free guest slot")
		return
	}
	lines := []string{L.KVM.OptoutAsk}
	if len(tbl) == 0 {
		lines = append(lines, "", L.KVM.OptoutTableNote)
	}
	m.confirm(L.KVM.PortsTitle, true, lines, func() {
		name := strings.TrimSpace(row.Device)
		if name == "" {
			name = "port " + row.ID
		}
		m.savePorts(append(tbl, PortEntry{Name: name, HostPorts: row.Paths, GuestSlot: slot, OptOut: true}), nil, "opt-out saved")
	})
}

func (m *Model) removeEntry(row PortRow) {
	if !m.canSave() {
		return
	}
	if m.ports.Policy != "all" {
		if !row.InTable {
			return
		}
		m.confirm(L.KVM.PortsTitle, true, []string{L.KVM.RemoveAsk}, func() {
			var tbl []PortEntry
			for _, e := range m.ports.Table {
				if !samePorts(e.HostPorts, row.Paths) {
					tbl = append(tbl, e)
				}
			}
			m.savePorts(tbl, nil, L.KVM.Removed)
		})
		return
	}
	// policy "all": remove the port from the exclude list (restore forwarding)
	m.confirm(L.KVM.PortsTitle, true, []string{L.KVM.RemoveAsk}, func() {
		m.savePorts(nil, removeExclude(append([]string{}, m.ports.Excludes...), row.Paths), L.KVM.Removed)
	})
}

// rowExcluded reports whether any of the row's paths is in the exclude list.
func rowExcluded(excludes, paths []string) bool {
	for _, x := range excludes {
		for _, p := range paths {
			if x == p {
				return true
			}
		}
	}
	return false
}

// addExclude appends each of paths not already excluded.
func addExclude(excludes, paths []string) []string {
	for _, p := range paths {
		if !rowExcluded(excludes, []string{p}) {
			excludes = append(excludes, p)
		}
	}
	return excludes
}

// removeExclude drops every occurrence of each of paths.
func removeExclude(excludes, paths []string) []string {
	out := excludes[:0]
	for _, x := range excludes {
		drop := false
		for _, p := range paths {
			if x == p {
				drop = true
			}
		}
		if !drop {
			out = append(out, x)
		}
	}
	return out
}

func samePorts(a, b []string) bool {
	if len(a) == 0 || len(b) == 0 {
		return false
	}
	for _, x := range a {
		for _, y := range b {
			if x == y {
				return true
			}
		}
	}
	return false
}

func freeSlot(t []PortEntry) int {
	used := map[int]bool{}
	for _, e := range t {
		used[e.GuestSlot] = true
	}
	for i := 1; i <= 15; i++ {
		if !used[i] {
			return i
		}
	}
	return 0
}

// startLearn is the assign wizard (table policy only): `devd learn` (read-only) runs until a device shows up or Esc is pressed.
func (m *Model) startLearn() {
	if !m.canSave() {
		m.warn(L.KVM.LearnNoMachine)
		return
	}
	if m.ports.Policy != "table" {
		m.warn(L.KVM.LearnTableOnly)
		return
	}
	if freeSlot(m.ports.Table) == 0 {
		m.warn("no free guest slot")
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	ch, err := m.kvmSvc().PortsLearn(ctx)
	if err != nil {
		cancel()
		m.fail(err)
		return
	}
	m.learn = &learnState{cancel: cancel, ch: ch}
	m.message(L.KVM.LearnTitle, false, L.KVM.LearnWait, "", L.KVM.HintLearn)
}

func (m *Model) stopLearn() {
	if m.learn != nil {
		m.learn.cancel()
		m.learn = nil
	}
	m.dlg = nil
}

// learnTick delivers a detected port to the naming form.
func (m *Model) learnTick() {
	if m.learn == nil {
		return
	}
	select {
	case f, ok := <-m.learn.ch:
		if !ok {
			m.stopLearn()
			m.warn(L.KVM.LearnFail)
			return
		}
		m.stopLearn()
		m.nameFound(f)
	default:
	}
}

func (m *Model) nameFound(f PortFound) {
	pair := "-"
	if len(f.Paths) > 1 {
		pair = f.Paths[1]
	}
	first := ""
	if len(f.Paths) > 0 {
		first = f.Paths[0]
	}
	info := fmt.Sprintf(L.KVM.LearnFound, strings.TrimSpace(f.Device+" "+f.VIDPID), first, pair)
	lines := []string{info}
	if f.Unverified {
		lines = append(lines, "(USB3 partner is a guess: pairing unverified)")
	}
	slot := freeSlot(m.ports.Table)
	m.form(L.KVM.LearnNameTitle, lines, []string{L.KVM.LearnNameField}, []string{fmt.Sprintf("port%d", slot)}, func(v []string) {
		name := strings.TrimSpace(v[0])
		if name == "" {
			m.message(L.Error, true, "name required")
			return
		}
		tbl := append([]PortEntry{}, m.ports.Table...)
		for i := range tbl { // re-assigning a connector replaces its entry
			if samePorts(tbl[i].HostPorts, f.Paths) {
				tbl = append(tbl[:i], tbl[i+1:]...)
				break
			}
		}
		slot = freeSlot(tbl)
		if slot == 0 {
			m.warn("no free guest slot")
			return
		}
		m.savePorts(append(tbl, PortEntry{Name: name, HostPorts: f.Paths, GuestSlot: slot}), nil, fmt.Sprintf(L.KVM.LearnSaved, name, slot))
	})
	m.dlg.Replace = true
}

// ---- drawing ----

func (m *Model) drawKVM(c *Canvas) {
	w := m.W
	k := L.KVM
	c.Put(1, 1, trunc(k.Title, w-2), StBold)
	y := 2
	put := func(s string, st Style) {
		if y < m.bh()+1 {
			c.Put(1, y, trunc(s, w-3), st)
		}
		y++
	}
	st := m.kvmSt
	if st == nil {
		return
	}
	// add-on
	a := st.Addon
	switch {
	case a.File == "" && !a.Attached:
		put(k.AddonHdr+": "+k.AddonMissing, StWarn)
	case a.Attached:
		put(fmt.Sprintf("%s: %s  %s %s", k.AddonHdr, k.AddonAttached, a.File, a.Size), StOK)
	default:
		put(fmt.Sprintf("%s: %s  %s %s", k.AddonHdr, orDash(a.State), a.File, a.Size), StNormal)
	}
	if a.Problem != "" {
		put("  "+a.Problem, StWarn)
	}
	// doctor
	if st.Err != "" {
		put(k.DoctorHdr+": "+st.Err, StErr)
	} else {
		put(k.DoctorHdr+":", StBold)
		for _, d := range st.Doctor {
			s, sty := k.DoctorOK, StOK
			switch d.Status {
			case "warn":
				s, sty = k.DoctorWarn, StWarn
			case "fail":
				s, sty = k.DoctorFail, StErr
			}
			put(fmt.Sprintf("  %-5s %-12s %s", s, d.Name, d.Detail), sty)
		}
	}
	// plan of the selected image
	if m.kvmImg == "" {
		put(k.NoKVMImage, StDim)
	} else {
		put(fmt.Sprintf("%s: %s", k.PlanHdr, m.kvmImg), StBold)
		if p := m.kvmPlan; p != nil {
			if p.Err != "" {
				put("  "+p.Err, StErr)
			}
			for _, l := range p.Lines {
				put("  "+l, StNormal)
			}
			put(k.DisplayHdr+":", StBold)
			if p.Display == "vfio" {
				put("  vfio (selected, but not implemented in this release)", StWarn)
			} else {
				put("  "+k.DispLocal, StCur)
			}
			put("  "+k.DispVFIO, StDim)
		}
	}
}

func (m *Model) drawPorts(c *Canvas) {
	w := m.W
	k := L.KVM
	c.Put(1, 1, trunc(k.PortsTitle, w-2), StBold)
	c.Put(1, 2, trunc(k.PortsOnlyRunning, w-2), StWarn)
	v := m.ports
	if v == nil {
		return
	}
	mid := orDash(v.MachineID)
	c.Put(1, 3, trunc(fmt.Sprintf(k.PortsHdr, v.Policy, mid), w-2), StNormal)
	if len(v.Rows) == 0 {
		c.Put(2, 5, k.PortsNone, StDim)
		return
	}
	c.Put(0, 4, trunc(k.PortsCols, w-1), StBold)
	vis := m.bh() - 4
	m.putPos(c, 1, m.psel, len(v.Rows))
	for i := 0; i < vis && m.ptop+i < len(v.Rows); i++ {
		r := v.Rows[m.ptop+i]
		id := strings.Repeat(" ", r.Depth) + r.ID
		pair := "1"
		if len(r.Paths) > 1 {
			pair = "HS+SS"
			if r.Unverified {
				pair = "HS+SS?"
			}
		}
		dev := r.Device
		if dev == "" {
			dev = "-"
		}
		if r.Reason != "" && r.State == "excluded" {
			dev += " (" + r.Reason + ")"
		}
		stl, sty := r.State, StNormal
		switch r.State {
		case "empty":
			stl, sty = k.StateEmpty, StFaint
		case "connected":
			stl, sty = k.StateConn, StOK
		case "excluded":
			stl, sty = k.StateExcl, StDim
		case "optout":
			stl, sty = k.StateOpt, StWarn
		case "overflow":
			stl, sty = k.StateOver, StErr
		}
		if r.OptOut {
			stl, sty = k.StateOpt, StWarn
		}
		yn := func(b bool) string {
			if b {
				return "yes"
			}
			return "no"
		}
		m.putSegs(c, 0, 5+i, w-1, []seg{
			{pad(trunc(id, 11), 11) + " ", StBase}, {pad(pair, 6) + " ", StNormal}, {pad(trunc(dev, 28), 28) + " ", StNormal},
			{pad(stl, 10) + " ", sty}, {pad(yn(r.AllFwd), 3) + " ", StFaint}, {yn(r.TableFwd), StFaint},
		}, m.ptop+i == m.psel)
	}
	m.drawScroll(c, w-1, 5, vis, len(v.Rows), m.ptop)
	if len(v.Notes) > 0 {
		c.Put(1, m.H-3, trunc(v.Notes[0], w-2), StDim)
	}
}
