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

// summarizeCleanup condenses the cleanup candidates (images, instances, orphan
// snapshot trees, download cache) into the lines shown on the Storage page.
func (m *Model) summarizeCleanup() []string {
	cl, ok := m.Svc.(Cleaner)
	if !ok {
		return nil
	}
	items, err := cl.CleanupList()
	if err != nil {
		return nil
	}
	type agg struct {
		n, broken int
		size      int64
	}
	var img, inst, orph, cache agg
	for _, it := range items {
		a := &img
		switch it.Kind {
		case "instance":
			a = &inst
		case "orphan":
			a = &orph
		case "cache":
			a = &cache
		}
		a.n++
		a.size += it.Size
		if it.Problem != "" {
			a.broken++
		}
	}
	line := func(name string, a agg, extra string) string {
		return fmt.Sprintf("%-26s %3d   %10s%s", name, a.n, human(a.size), extra)
	}
	imgX := ""
	if img.broken > 0 {
		imgX = fmt.Sprintf("   (%d broken)", img.broken)
	}
	out := []string{line("images", img, imgX), line("parallel instances", inst, "")}
	if orph.n > 0 {
		out = append(out, line("orphan snapshot trees", orph, "   (image already removed)"))
	}
	return append(out, fmt.Sprintf("%-26s %3s   %10s", "download cache", "", human(cache.size)))
}

// drawCleanup renders the Storage page's cleanup section: what could be freed and
// how to get to it (the x key).
func (m *Model) drawCleanup(c *Canvas, y int) {
	if len(m.cleanSum) == 0 {
		return
	}
	c.Put(2, y, "Cleanup", StBold)
	y++
	for _, l := range m.cleanSum {
		c.Put(4, y, trunc(l, m.W-6), StNormal)
		y++
	}
	c.Put(2, y, trunc("Press x: delete broken/unused images, instances, cached downloads.", m.W-4), StDim)
}
