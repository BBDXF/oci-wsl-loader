package tui

import (
	"fmt"
	"strconv"
	"strings"

	"omloader/internal/snapmgr"
)

// The Images list shows every base image followed by its instances (the default
// instance #0, numbered ones #N and custom-named ones, running or kept on disk)
// as indented rows. m.isel is the image, m.isub the selected row within the
// image's block: 0 = the base image itself, k > 0 = its k-th instance row.
// Without instance support in the service (InstanceInfoer) an image has no
// instance rows and its own row stands for the single instance.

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

// instKey is the snapshot key of an instance: the image name for the default
// instance (suffix ""), <image>-N / <image>-<name> otherwise.
func instKey(image, suffix string) string { return snapmgr.Key(image, suffix) }

// instDisplayName is how an instance row is labelled: the default instance is
// #0, a numbered one #N, a named one its name.
func instDisplayName(suffix string) string {
	if suffix == "" {
		return "#0"
	}
	if n, err := strconv.Atoi(suffix); err == nil && strconv.Itoa(n) == suffix {
		return "#" + suffix
	}
	return suffix
}

// imageRowKey handles keys on a base-image row of an image with instance rows:
// the base image is a template, so its actions create an instance.
func (m *Model) imageRowKey(k Key, act string) {
	img := m.curImage()
	switch {
	case act == "select" || k.Rune == 'n' && k.Name == "":
		m.newInstance(img)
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
				m.newInstance(img)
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
		m.res, m.done = Result{Kind: ResAttach, Boot: BootRequest{Image: img, Suffix: in.Suffix}}, true
	case k.Rune == 'o' && k.Name == "" || k.Name == "right":
		m.OpenImage(instKey(img, in.Suffix))
	case k.Rune == 'd' && k.Name == "" || k.Name == "del":
		m.deleteInstance(img, in)
	case k.Rune == 'n' && k.Name == "":
		m.newInstance(img)
	case k.Rune == ' ' && k.Name == "" || k.Rune == 'm' && k.Name == "" || k.Name == "menu":
		m.menu(fmt.Sprintf("%s instance %s", img, instDisplayName(in.Suffix)), []string{"Boot / attach", "Open the snapshot tree", "Delete this instance", L.Cancel}, func(i int) {
			switch i {
			case 0:
				m.enterInstance(img, in)
			case 1:
				m.OpenImage(instKey(img, in.Suffix))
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
		m.res, m.done = Result{Kind: ResAttach, Boot: BootRequest{Image: img, Suffix: in.Suffix}}, true
		return
	}
	m.bootNowSuffix(img, in.Suffix, "current", false)
}

func (m *Model) deleteInstance(img string, in InstanceRow) {
	key := instKey(img, in.Suffix)
	if in.Running {
		m.message(L.Info, false, key+" is running: shut it down first.")
		return
	}
	if !in.Exists {
		m.message(L.Info, false, fmt.Sprintf("Instance %s has not been started yet: nothing to delete.", instDisplayName(in.Suffix)))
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

// usedSuffixes are the instance suffixes of an image taken by an existing or
// running instance (for the auto-number and the collision check of `n`).
func (m *Model) usedSuffixes(image string) map[string]bool {
	used := map[string]bool{}
	for _, in := range m.inst[image] {
		if in.Exists || in.Running {
			used[in.Suffix] = true
		}
	}
	for _, x := range m.runningOfImage(image) {
		used[x.Suffix] = true
	}
	return used
}

// checkInstanceName validates a new instance suffix of image against the base
// image names and the instances already on disk (snapmgr.CheckInstance).
func (m *Model) checkInstanceName(image, suffix string) error {
	isImage := func(name string) bool {
		for _, im := range m.images {
			if im.Name == name {
				return true
			}
		}
		return false
	}
	used := m.usedSuffixes(image)
	taken := func(key string) bool {
		sfx, ok := strings.CutPrefix(key, image+"-")
		return ok && used[sfx]
	}
	return snapmgr.CheckInstance(image, suffix, isImage, taken)
}
