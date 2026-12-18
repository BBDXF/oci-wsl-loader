package tui

import "fmt"

// The Images list shows every image followed by its parallel instances (running
// or kept on disk) as indented rows. m.isel is the image, m.isub the selected row
// within the image's block: 0 = the image itself, k > 0 = its k-th instance.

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
		m.OpenImage(fmt.Sprintf("%s-%d", img, in.Index))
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
				m.OpenImage(fmt.Sprintf("%s-%d", img, in.Index))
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
	key := fmt.Sprintf("%s-%d", img, in.Index)
	if in.Running {
		m.message(L.Info, false, key+" is running: shut it down first.")
		return
	}
	cl, ok := m.Svc.(Cleaner)
	if !ok {
		m.warn("delete is not available")
		return
	}
	m.confirm("Delete instance "+key, true, []string{fmt.Sprintf("Delete instance %s (%s, %d snapshot(s)) permanently? Its filesystem and snapshots are lost.", key, human(in.Size), in.Snaps)}, func() {
		if err := cl.CleanupRemove(CleanItem{Kind: "instance", Name: key, Image: img}, false); err != nil {
			m.fail(err)
			return
		}
		m.RefreshImages()
		m.isub = 0
		m.sayf("removed instance %s", key)
	})
}
