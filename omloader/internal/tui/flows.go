package tui

import (
	"context"
	"fmt"
	"io"
	"sort"
	"strings"
)

// bootNow ends the TUI with a boot request; there is no confirmation (the key bar says what Enter does).
// snapshot is "current", a snapshot label or "base"; ephemeral boots discard their changes.
func (m *Model) bootNow(image, snapshot string, eph bool) {
	m.bootNowIndex(image, 0, snapshot, eph)
}

// bootOrAttach is the primary Enter action for an image: attach to a running
// instance (the `boot-wsl shell` semantic), or boot a fresh one. With several
// running, the user picks one; a "new instance" entry always creates one.
func (m *Model) bootOrAttach(image string) {
	running := m.runningOfImage(image)
	switch len(running) {
	case 0:
		m.bootNow(image, "current", false) // fresh index-0 boot (current behavior)
	case 1:
		m.res, m.done = Result{Kind: ResAttach, Boot: BootRequest{Image: image, Index: running[0].Index}}, true
	default:
		// N>1: chooser.
		items := make([]string, 0, len(running)+1)
		for _, x := range running {
			items = append(items, fmt.Sprintf("attach instance #%d", x.Index))
		}
		items = append(items, "new instance", L.Cancel)
		m.menu("Select an instance of "+image, items, func(i int) {
			if i >= 0 && i < len(running) {
				m.res, m.done = Result{Kind: ResAttach, Boot: BootRequest{Image: image, Index: running[i].Index}}, true
			} else if i == len(running) {
				m.newInstance(image, running)
			}
		})
	}
}

// runningOfImage returns the running instances of `image` (empty if the service
// does not expose running instances). Used by the attach and detail flows.
func (m *Model) runningOfImage(image string) []RunningInstance {
	lis, ok := m.Svc.(InstanceLister)
	if !ok {
		return nil
	}
	ri, err := lis.RunningInstances()
	if err != nil {
		return nil
	}
	var running []RunningInstance
	for _, x := range ri {
		if x.Image == image {
			running = append(running, x)
		}
	}
	return running
}

// instanceSet is every parallel instance index (>=1) of image: running ones plus
// those that exist on disk (durable trees of instances shut down earlier).
func (m *Model) instanceSet(image string) (idx []int, running map[int]bool) {
	running = map[int]bool{}
	seen := map[int]bool{}
	for _, x := range m.runningOfImage(image) {
		if x.Index > 0 {
			running[x.Index], seen[x.Index] = true, true
		}
	}
	if st, ok := m.Svc.(InstanceStore); ok {
		for _, n := range st.KnownInstances(image) {
			seen[n] = true
		}
	}
	for n := range seen {
		idx = append(idx, n)
	}
	sort.Ints(idx)
	return idx, running
}

// openImageOrInstances is the Images-list detail action (`o`/right): show the
// image's snapshot tree, or, when parallel instances exist (running or kept on
// disk), let the user pick which one to open or boot. Each parallel instance
// (index N) has its own durable snapshot tree keyed "<image>-N".
func (m *Model) openImageOrInstances(image string) {
	idx, running := m.instanceSet(image)
	if len(idx) == 0 {
		m.OpenImage(image) // index 0 (single/canonical) — current behavior
		return
	}
	items := []string{"base image: snapshots"}
	type act struct {
		n    int
		boot bool
	}
	acts := []act{{0, false}}
	for _, n := range idx {
		state := "stopped"
		if running[n] {
			state = "running"
		}
		items = append(items, fmt.Sprintf("instance #%d (%s): snapshots", n, state))
		acts = append(acts, act{n, false})
		if running[n] {
			items = append(items, fmt.Sprintf("instance #%d: attach", n))
		} else {
			items = append(items, fmt.Sprintf("instance #%d: boot", n))
		}
		acts = append(acts, act{n, true})
	}
	items = append(items, L.Cancel)
	m.menu("Instances of "+image, items, func(i int) {
		if i < 0 || i >= len(acts) {
			return // cancel
		}
		a := acts[i]
		switch {
		case a.n == 0:
			m.OpenImage(image)
		case !a.boot:
			m.OpenImage(fmt.Sprintf("%s-%d", image, a.n))
		case running[a.n]:
			m.res, m.done = Result{Kind: ResAttach, Boot: BootRequest{Image: image, Index: a.n}}, true
		default:
			m.bootNowIndex(image, a.n, "current", false)
		}
	})
}

// newInstance boots a fresh parallel instance of the image at the next unused
// index (running or kept on disk). Its filesystem layer and snapshot tree are its
// own and durable.
func (m *Model) newInstance(image string, _ []RunningInstance) {
	idx, _ := m.instanceSet(image)
	next := 1 // instance 0 is the canonical one; parallel instances start at 1
	if len(idx) > 0 {
		next = idx[len(idx)-1] + 1
	}
	m.bootNowIndex(image, next, "current", false)
}

// bootNowIndex is bootNow with an explicit parallel-instance index.
func (m *Model) bootNowIndex(image string, index int, snapshot string, eph bool) {
	if m.initGate(image, initNotice, func() { m.bootNowIndex(image, index, snapshot, eph) }) {
		return
	}
	if lb, ok := m.Svc.(LastBooter); ok && m.prefs().RememberLast {
		lb.RememberBoot(image, snapshot, eph)
	}
	m.res, m.done = Result{Kind: ResBoot, Boot: BootRequest{Image: image, Snapshot: snapshot, Ephemeral: eph, Index: index}}, true
}

// shellInto asks the caller to open a shell in the selected (running) instance.
func (m *Model) shellInto() {
	if m.isel < 0 || m.isel >= len(m.images) {
		return
	}
	img := m.images[m.isel]
	// If the image has a running instance, hand off to boot-wsl shell.
	lis, ok := m.Svc.(InstanceLister)
	if ok {
		if ri, err := lis.RunningInstances(); err == nil {
			for _, x := range ri {
				if x.Image == img.Name {
					m.res, m.done = Result{Kind: ResAttach, Boot: BootRequest{Image: img.Name, Index: x.Index}}, true
					return
				}
			}
		}
	}
	// No running instance: still hand off — boot-wsl shell boots it if not running.
	m.res, m.done = Result{Kind: ResAttach, Boot: BootRequest{Image: img.Name}}, true
}

// bootBB boots like bootNow but forces the busybox console shell for this one boot (omloader boot --shell busybox).
func (m *Model) bootBB(image, snapshot string) {
	if m.initGate(image, initNotice, func() { m.bootBB(image, snapshot) }) {
		return
	}
	m.bootNow(image, snapshot, false)
	m.res.Boot.Shell = "busybox"
}

// dryRun streams `omloader boot --dry-run` for the given target.
func (m *Model) dryRun(image, snapshot string, eph bool) {
	m.startOp("boot preview (dry-run): "+image, func(ctx context.Context, w io.Writer) error {
		return m.Svc.BootPreview(ctx, image, snapshot, eph, w)
	}, nil)
}

// liveChanged: the image has a live node (booted since the last snapshot/revert), i.e. a revert would discard something.
func (m *Model) liveChanged() bool { return m.tree != nil && m.tree.Current != "" }

// headLabel is the label of the snapshot the live state sits on ("base" when none).
func (m *Model) headLabel() string {
	if m.tree == nil || m.tree.Head == "" {
		return "base"
	}
	for _, n := range m.tree.Nodes {
		if n.Name == m.tree.Head && n.Label != "" {
			return n.Label
		}
	}
	return "base"
}

// liveWritten is the size written to the live layer since its parent.
func (m *Model) liveWritten() int64 {
	if m.tree == nil {
		return 0
	}
	for _, n := range m.tree.Nodes {
		if n.Live {
			return n.Alloc
		}
	}
	return 0
}

// askRevert runs do() (revert, optionally followed by a boot) after the ONE confirmation that reverting needs. Without a live
// state there is nothing to lose and do() runs at once. In the dialog: Enter/y reverts (the live state is lost), K first
// asks for a snapshot label (default snap-YYYYMMDD-HHMM) and saves the live state, Esc/n cancels.
func (m *Model) askRevert(target string, do func()) {
	if !m.liveChanged() {
		do()
		return
	}
	lines := []string{
		fmt.Sprintf(L.RevertLose, target, human(m.liveWritten()), m.headLabel()),
		"",
		L.RevertTip,
	}
	d := m.confirm(L.RevertTitle+" -> "+target, true, lines, do)
	d.Buttons = L.RevertButtons
	saveFirst := func() {
		m.dlg = nil
		defer func() { m.dlg.Replace = true }()
		m.form(L.CreateTitle, []string{L.RevertSaveHelp}, []string{L.FieldName}, []string{defaultSnapLabel(m.Now())}, func(v []string) {
			name := strings.TrimSpace(v[0])
			if name == "" {
				m.message(L.Error, true, "name required")
				return
			}
			if err := m.Svc.Create(m.image, name, "", nil); err != nil {
				m.reloadTree()
				m.fail(err)
				return
			}
			m.reloadTree()
			do()
		})
	}
	d.Extra = map[rune]func(){'k': saveFirst, 'K': saveFirst}
}

// revertThen reverts the live state to target and calls next on success.
func (m *Model) revertThen(target string, next func()) {
	if err := m.Svc.Revert(m.image, target, ""); err != nil {
		m.reloadTree()
		m.fail(err)
		return
	}
	next()
}

// enterRow is Enter in the snapshot tree: current -> boot it at once; the snapshot the live state sits on -> boot current;
// another frozen snapshot or base -> (one confirmation when the live state has changes) revert to it and boot.
func (m *Model) enterRow(row TreeRow) {
	if m.tree == nil {
		return
	}
	switch {
	case !row.IsBase && (row.Node.Live || row.Node.Ephemeral):
		m.bootNow(m.image, "current", false)
	case !row.IsBase && row.Node.Name == m.tree.Head, row.IsBase && m.tree.Head == "" && !m.liveChanged():
		m.bootNow(m.image, "current", false)
	default:
		target := "base"
		if !row.IsBase {
			if target = snapLabel(row); target == "" {
				m.bootNow(m.image, "current", false)
				return
			}
		}
		m.askRevert(target, func() { m.revertThen(target, func() { m.bootNow(m.image, "current", false) }) })
	}
}

// revertKey is `r`: revert without booting (the live row resets to the snapshot it sits on); same dialog as Enter.
func (m *Model) revertKey(row TreeRow) {
	target := "base"
	switch {
	case row.IsBase:
	case row.Node.Live || row.Node.Ephemeral:
		target = m.headLabel()
	default:
		if target = snapLabel(row); target == "" {
			m.message(L.Info, false, L.RevertSelect)
			return
		}
	}
	m.askRevert(target, func() {
		m.revertThen(target, func() {
			m.reloadTree()
			m.sayf(L.NoticeReverted, target)
		})
	})
}

// ephemeralKey is `e`: boot the selected state on a throwaway layer (nothing is kept).
func (m *Model) ephemeralKey(row TreeRow) {
	switch {
	case row.IsBase:
		m.bootNow(m.image, "base", true)
	case row.Node.Live || row.Node.Ephemeral || snapLabel(row) == "":
		m.bootNow(m.image, "current", true)
	default:
		m.bootNow(m.image, snapLabel(row), true)
	}
}

// snapshotKey is `s`: one prompt, the label (default snap-YYYYMMDD-HHMM; Enter accepts).
func (m *Model) snapshotKey() {
	defer func() { m.dlg.Replace = true }()
	m.form(L.CreateTitle, []string{L.CreateHelp}, []string{L.FieldName}, []string{defaultSnapLabel(m.Now())}, func(v []string) {
		name := strings.TrimSpace(v[0])
		if name == "" {
			m.message(L.Error, true, "name required")
			return
		}
		if err := m.Svc.Create(m.image, name, "", nil); err != nil {
			m.reloadTree()
			m.fail(err)
			return
		}
		m.reloadTree()
		m.sayf("created snapshot %s", name)
	})
}

// imageMenu is Space/m in the images list.
func (m *Model) imageMenu() {
	if len(m.images) == 0 {
		return
	}
	img := m.images[m.isel].Name
	items := []string{L.MenuBootCurrent, L.MenuBootThrow, L.MenuOpenTree, L.MenuPreview, L.MenuBootBB, L.Cancel}
	if isKVM(m.images[m.isel]) && m.kvmSvc() != nil { // no busybox shell for a VM; the KVM screen instead
		items = []string{L.MenuBootCurrent, L.MenuBootThrow, L.MenuOpenTree, L.MenuPreview, L.KVM.MenuKVM, L.Cancel}
	}
	kvm := items[4] == L.KVM.MenuKVM
	m.menu(img, items, func(i int) {
		if i == 4 && kvm {
			m.openKVM()
			return
		}
		switch i {
		case 0:
			m.bootNow(img, "current", false)
		case 1:
			m.bootNow(img, "current", true)
		case 2:
			m.OpenImage(img)
		case 3:
			m.dryRun(img, "current", false)
		case 4:
			m.bootBB(img, "current")
		}
	})
}

// rowMenu is Space/m on a tree row: everything that is not on the one-key path.
func (m *Model) rowMenu(row TreeRow) {
	label := snapLabel(row)
	type act struct {
		name string
		do   func()
	}
	var acts []act
	add := func(n string, f func()) { acts = append(acts, act{n, f}) }
	add(L.MenuBootCurrent, func() { m.bootNow(m.image, "current", false) })
	switch {
	case row.IsBase:
		add(L.MenuBootSelRO, func() { m.bootNow(m.image, "base", true) })
	case label != "":
		add(fmt.Sprintf(L.MenuBootSelROFmt, label), func() { m.bootNow(m.image, label, true) })
	}
	add(L.MenuBootThrow, func() { m.bootNow(m.image, "current", true) })
	add(L.MenuPreview, func() { m.dryRun(m.image, "current", false) })
	if row.IsBase || label != "" {
		add(L.MenuRevert, func() { m.revertKey(row) })
	}
	add(L.MenuSnapshot, m.snapshotKey)
	if label != "" {
		add(L.MenuTag, func() { m.tagForm(row) })
		add(L.MenuNote, func() { m.noteForm(row) })
		add(L.MenuDelete, func() { m.deleteFlow(row) })
		add(L.MenuFlatten, func() { m.flattenForm(row) })
		add(L.MenuExport, func() { m.exportForm(row) })
	}
	add(L.MenuPrune, m.pruneMenu)
	add(L.MenuVerify, m.verifyMenu)
	if m.imageType(m.image) != "kvm-vm" { // a VM has no busybox console shell
		add(L.MenuBootBB, func() { m.bootBB(m.image, "current") })
	}
	add(L.MenuDetails, func() { m.message(L.MenuDetails, false, m.detailsText(row)...) })
	var items []string
	for _, a := range acts {
		items = append(items, a.name)
	}
	m.menu(L.MenuTitle+" "+m.image, items, func(i int) { acts[i].do() })
}

func (m *Model) detailsText(row TreeRow) []string {
	var out []string
	for _, s := range m.nodeInfo() {
		out = append(out, s.s)
	}
	return append([]string{m.image + "  type=" + m.tree.Type + "  mode=" + m.tree.Mode}, out...)
}

// selectLast selects the image (and, in the tree, the snapshot) that was booted last.
func (m *Model) selectLast() {
	lb, ok := m.Svc.(LastBooter)
	if !ok {
		return
	}
	img, _ := lb.LastBoot()
	for i, im := range m.images {
		if im.Name == img {
			m.isel = i
			m.itop = keepVisible(i, 0, m.bodyRows()-1)
			return
		}
	}
}
