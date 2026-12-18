package tui

import "fmt"

// The Images list shows every base image followed by its instances (#0 is the
// first one, #N the parallel ones; running or kept on disk) as indented rows.
// m.isel is the image, m.isub the selected row within the image's block: 0 = the
// base image itself, k > 0 = its k-th instance row. Without instance support in
// the service (InstanceInfoer) an image has no instance rows and its own row
// stands for the single instance.

type flatRow struct{ img, sub int }

func (m *Model) flat() []flatRow {
	var out []flatRow
	for i, im := range m.images {
		out = append(out, flatRow{i, 0})
		for k := range m.inst[im.Name] {
			out = append(out, flatRow{i, k + 1})
		}
	}
	return out
}

func (m *Model) flatIndex() int {
	n := 0
	for i := 0; i < m.isel && i < len(m.images); i++ {
		n += 1 + len(m.inst[m.images[i].Name])
	}
	return n + m.isub
}

func (m *Model) setFlat(i int) {
	fl := m.flat()
	if i < 0 || i >= len(fl) {
		return
	}
	m.isel, m.isub = fl[i].img, fl[i].sub
}

// loadInstances (re)reads the instance rows of every image.
func (m *Model) loadInstances() {
	m.inst = map[string][]InstanceRow{}
	if src, ok := m.Svc.(InstanceInfoer); ok {
		for _, im := range m.images {
			if rows := src.Instances(im.Name); len(rows) > 0 {
				m.inst[im.Name] = rows
			}
		}
	}
	if n := len(m.inst[m.curImage()]); m.isub > n {
		m.isub = n
	}
}

// instMode reports whether the image is shown as base row + instance rows.
func (m *Model) instMode(image string) bool { return len(m.inst[image]) > 0 }

// imageRowKey handles keys on a base-image row of an image with instance rows:
// the base image is a template, so its actions create an instance.
func (m *Model) imageRowKey(k Key, act string) {
	img := m.curImage()
	switch {
	case act == "select" || k.Rune == 'n' && k.Name == "":
		m.newInstance(img, nil)
	case k.Rune == ' ' && k.Name == "" || k.Rune == 'm' && k.Name == "" || k.Name == "menu":
		items := []string{"New instance", L.MenuPreview}
		kvm := isKVM(m.images[m.isel]) && m.kvmSvc() != nil
		if kvm {
			items = append(items, L.KVM.MenuKVM)
		}
		items = append(items, L.Cancel)
		m.menu(img, items, func(i int) {
			switch {
			case i == 0:
				m.newInstance(img, nil)
			case i == 1:
				m.dryRun(img, "current", false)
			case i == 2 && kvm:
				m.openKVM()
			}
		})
	case k.Rune == 'r' && k.Name == "":
		m.RefreshImages()
		m.say(L.Refreshed)
	case act == "back" || k.Rune == 'q':
		m.quitSession()
	}
}

func (m *Model) curImage() string {
	if m.isel < 0 || m.isel >= len(m.images) {
		return ""
	}
	return m.images[m.isel].Name
}

// curInstance is the selected instance row (isub > 0).
func (m *Model) curInstance() (string, InstanceRow, bool) {
	img := m.curImage()
	rows := m.inst[img]
	if m.isub < 1 || m.isub > len(rows) {
		return "", InstanceRow{}, false
	}
	return img, rows[m.isub-1], true
}

// instanceKey handles keys while an instance row is selected.
func (m *Model) instanceKey(k Key, act string) {
	img, in, ok := m.curInstance()
	if !ok {
		return
	}
	switch {
	case act == "select":
		m.enterInstance(img, in)
	case k.Rune == 'a' && k.Name == "":
		m.res, m.done = Result{Kind: ResAttach, Boot: BootRequest{Image: img, Index: in.Index}}, true
	case k.Rune == 'o' && k.Name == "" || k.Name == "right":
		m.OpenImage(instKey(img, in.Index))
	case k.Rune == 'd' && k.Name == "" || k.Name == "del":
		m.deleteInstance(img, in)
	case k.Rune == 'n' && k.Name == "":
		m.newInstance(img, nil)
	case k.Rune == ' ' && k.Name == "" || k.Rune == 'm' && k.Name == "" || k.Name == "menu":
		m.menu(fmt.Sprintf("%s instance #%d", img, in.Index), []string{"Boot / attach", "Open the snapshot tree", "Delete this instance", L.Cancel}, func(i int) {
			switch i {
			case 0:
				m.enterInstance(img, in)
			case 1:
				m.OpenImage(instKey(img, in.Index))
			case 2:
				m.deleteInstance(img, in)
			}
		})
	case k.Rune == 'r' && k.Name == "":
		m.RefreshImages()
		m.say(L.Refreshed)
	case act == "back" || k.Rune == 'q':
		m.quitSession()
	}
}

// enterInstance attaches to a running instance, or boots a stopped one (its own
// durable layer: it continues where it left off).
func (m *Model) enterInstance(img string, in InstanceRow) {
	if in.Running {
		m.res, m.done = Result{Kind: ResAttach, Boot: BootRequest{Image: img, Index: in.Index}}, true
		return
	}
	m.bootNowIndex(img, in.Index, "current", false)
}

func (m *Model) deleteInstance(img string, in InstanceRow) {
	key := instKey(img, in.Index)
	if in.Running {
		m.message(L.Info, false, key+" is running: shut it down first.")
		return
	}
	if !in.Exists {
		m.message(L.Info, false, fmt.Sprintf("Instance #%d has not been started yet: nothing to delete.", in.Index))
		return
	}
	cl, ok := m.Svc.(Cleaner)
	if !ok {
		m.warn("delete is not available")
		return
	}
	m.confirm("Delete instance "+key, true, []string{fmt.Sprintf("Delete instance %s (%s, %d snapshot(s)) permanently? Its filesystem and snapshots are lost; the base image is not touched.", key, human(in.Size), in.Snaps)}, func() {
		if err := cl.CleanupRemove(CleanItem{Kind: "instance", Name: key, Image: img}, false); err != nil {
			m.fail(err)
			return
		}
		m.RefreshImages()
		m.isub = 0
		m.sayf("removed instance %s", key)
	})
}

// instKey is the snapshot key of an instance: the image name for #0, <image>-N otherwise.
func instKey(image string, n int) string {
	if n <= 0 {
		return image
	}
	return fmt.Sprintf("%s-%d", image, n)
}
