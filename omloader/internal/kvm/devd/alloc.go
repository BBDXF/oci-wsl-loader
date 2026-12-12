package devd

import (
	"sort"
	"time"
)

// HoldDelay is how long an idle placeholder keeps its guest bus port before it may be reclaimed
// (also the HS/SS switch debounce).
const HoldDelay = 3 * time.Second

// Guest xHCI port model (⚠ derived from QEMU hw/usb/hcd-xhci.c, xhci_realize; L6 e2e verifies):
//
//	usbports = MAX(p2, p3); for each index i the xHCI registers ONE USBPort per index with speedmask = (i < p2 ? LS|FS|HS : 0) | (i < p3 ? SUPER : 0).
//
// So a guest "root port" number n serves USB2 if n <= p2 and USB3 if n <= p3, and holds exactly ONE
// usb-host device. Consequences encoded here:
//   - a SS-path placeholder must sit on n <= p3, a HS-path placeholder on n <= p2;
//   - total placeholders <= max(p2,p3) (15): a paired connector (HS+SS placeholder) costs TWO bus ports,
//     i.e. only 7 full connectors fit by default; present devices get priority and the rest is dynamic;
//   - with p2 == p3 every port is eligible for both speeds.
//
// ⚠ ASSUMPTION: the QEMU command-line `port=` of a USB device is the 1-based USBPort index (path "n").
// ReservedTop: the highest bus ports belong to the launcher's static input devices (usb-kbd, usb-tablet/usb-mouse pinned with port=;
// without pinning QEMU gives them ports 1 and 2 and every placeholder there fails with "usb port N not found (in use?)", found by e2e-kvm).
const ReservedTop = 2

const AssumeNote = "xHCI: one bus port per device; port n supports USB2 iff n<=p2, USB3 iff n<=p3"

// Eligible reports whether guest bus port n can carry a placeholder of the given speed class.
func Eligible(n, p2, p3 int, ss bool) bool {
	if n < 1 || n > max(p2, p3)-ReservedTop {
		return false
	}
	if ss {
		return n <= p3
	}
	return n <= p2
}

// Allocator hands out guest bus ports to placeholder paths. Existing assignments are sticky.
type Allocator struct {
	P2, P3   int
	Assigned map[string]int       // path -> bus port
	IdleFrom map[string]time.Time // path -> since when its placeholder is idle (no device)
	fixed    map[string]bool
}

func NewAllocator(p2, p3 int) *Allocator {
	return &Allocator{P2: p2, P3: p3, Assigned: map[string]int{}, IdleFrom: map[string]time.Time{}, fixed: map[string]bool{}}
}

// Result of one allocation round.
type Result struct {
	Del      []string // paths whose placeholder must be removed (in this order)
	Add      []string // paths to add (ports in Allocator.Assigned)
	Overflow []string // wanted paths without a bus port (present ones are the interesting ones)
}

// Sync reconciles the allocator with the plan's candidates at time now.
func (a *Allocator) Sync(cands []*PathPlan, now time.Time) Result {
	var res Result
	want := map[string]*PathPlan{}
	for _, c := range cands {
		want[c.Path] = c
	}
	// drop assignments that are no longer wanted
	var gone []string
	for p := range a.Assigned {
		if _, ok := want[p]; !ok {
			gone = append(gone, p)
		}
	}
	sort.Slice(gone, func(i, j int) bool { return pathLess(gone[i], gone[j]) })
	for _, p := range gone {
		res.Del = append(res.Del, p)
		delete(a.Assigned, p)
		delete(a.IdleFrom, p)
		delete(a.fixed, p)
	}
	used := map[int]string{}
	for p, n := range a.Assigned {
		used[n] = p
	}
	// idle tracking
	for _, c := range cands {
		if _, ok := a.Assigned[c.Path]; !ok {
			continue
		}
		if c.Present {
			delete(a.IdleFrom, c.Path)
		} else if _, ok := a.IdleFrom[c.Path]; !ok {
			a.IdleFrom[c.Path] = now
		}
	}
	free := func(ss bool) int {
		best := 0
		for n := 1; n <= max(a.P2, a.P3); n++ {
			if _, taken := used[n]; taken || !Eligible(n, a.P2, a.P3, ss) {
				continue
			}
			if !ss && n > a.P3 { // keep SS-capable ports for SS paths when possible
				return n
			}
			if best == 0 {
				best = n
			}
		}
		return best
	}
	for _, c := range cands {
		if _, ok := a.Assigned[c.Path]; ok {
			continue
		}
		n := c.Fixed
		if c.Fixed > 0 {
			if o, taken := used[n]; taken && o != c.Path {
				res.Overflow = append(res.Overflow, c.Path)
				continue
			}
		} else if c.Fixed < 0 {
			res.Overflow = append(res.Overflow, c.Path)
			continue
		} else {
			n = free(c.SS)
		}
		if n == 0 && c.Present {
			// reclaim the longest idle, non-fixed placeholder (LRU) that has been idle >= HoldDelay
			victim, oldest := "", now
			for p, since := range a.IdleFrom {
				if a.fixed[p] || now.Sub(since) < HoldDelay || !Eligible(a.Assigned[p], a.P2, a.P3, c.SS) {
					continue
				}
				if victim == "" || since.Before(oldest) || (since.Equal(oldest) && p < victim) {
					victim, oldest = p, since
				}
			}
			if victim != "" {
				n = a.Assigned[victim]
				delete(used, n)
				delete(a.Assigned, victim)
				delete(a.IdleFrom, victim)
				res.Del = append(res.Del, victim)
			}
		}
		if n == 0 {
			res.Overflow = append(res.Overflow, c.Path)
			continue
		}
		a.Assigned[c.Path] = n
		used[n] = c.Path
		if c.Fixed > 0 {
			a.fixed[c.Path] = true
		}
		if !c.Present {
			a.IdleFrom[c.Path] = now
		}
		res.Add = append(res.Add, c.Path)
	}
	for _, c := range cands {
		if n, ok := a.Assigned[c.Path]; ok {
			c.Guest = n
		}
	}
	return res
}

// Used returns the number of assigned bus ports.
func (a *Allocator) Used() int { return len(a.Assigned) }
