package tui

import (
	"fmt"
	"strings"
)

// cleanupMenu is Storage > x: everything that can be deleted to free space (broken
// or unwanted images, parallel instances, orphaned snapshot trees, the download
// cache). Every removal asks first; running things are refused.
func (m *Model) cleanupMenu() {
	cl, ok := m.Svc.(Cleaner)
	if !ok {
		m.warn("cleanup is not available")
		return
	}
	items, err := cl.CleanupList()
	if err != nil {
		m.fail(err)
		return
	}
	if len(items) == 0 {
		m.say("nothing to clean up")
		return
	}
	labels := make([]string, 0, len(items)+1)
	for _, it := range items {
		labels = append(labels, cleanLabel(it))
	}
	labels = append(labels, L.Cancel)
	m.menu("Cleanup (delete to free space)", labels, func(i int) {
		if i < 0 || i >= len(items) {
			return
		}
		m.cleanupAsk(cl, items[i])
	})
}

func cleanLabel(it CleanItem) string {
	var s string
	switch it.Kind {
	case "image":
		s = "image    " + it.Name
	case "instance":
		s = "instance " + it.Name
	case "orphan":
		s = "orphan   " + it.Name + " (snapshots of a removed image)"
	case "cache":
		s = "cache    download cache"
	}
	s += "  " + human(it.Size)
	switch {
	case it.Running:
		s += "  [running]"
	case it.Problem != "":
		s += "  [BROKEN: " + it.Problem + "]"
	}
	return s
}

func (m *Model) cleanupAsk(cl Cleaner, it CleanItem) {
	if it.Running {
		m.message(L.Info, false, it.Name+" is running: shut it down first.")
		return
	}
	do := func(withData bool) {
		if err := cl.CleanupRemove(it, withData); err != nil {
			m.fail(err)
			return
		}
		m.loadStore()
		m.RefreshImages()
		m.sayf("removed %s (%s freed)", it.Name, human(it.Size))
	}
	switch {
	case it.Kind == "image" && len(it.Deps) > 0:
		lines := []string{fmt.Sprintf("Image %s still has snapshot trees / instances:", it.Name), "  " + strings.Join(it.Deps, ", "),
			"Deleting the image also deletes ALL of these and its data volumes, permanently."}
		m.menu("Delete image "+it.Name, []string{"Delete image AND its snapshots/instances", L.Cancel}, func(i int) {
			if i == 0 {
				m.confirm("Delete image "+it.Name, true, lines, func() { do(true) })
			}
		})
	case it.Kind == "cache":
		m.confirm("Clear download cache", true, []string{"Delete all cached downloads (" + human(it.Size) + ")? Images already pulled are not affected."}, func() { do(false) })
	default:
		m.confirm("Delete "+it.Kind+" "+it.Name, true, []string{fmt.Sprintf("Delete %s %s (%s) permanently?", it.Kind, it.Name, human(it.Size))}, func() { do(false) })
	}
}
