package devd

import (
	"fmt"
	"path/filepath"
	"time"

	"omloader/internal/kvm/devdcfg"
)

// Engine runs reconcile passes: scan -> Decide -> Allocator -> QMP. It holds the placeholder state of one VM.
type Engine struct {
	Cfg   *devdcfg.Config
	Root  string // host root ("/" or fixture)
	Alloc *Allocator

	evdevOn map[string]string // id -> node
	retry   map[string]*retryState
	Log     func(string, ...any)
}

type retryState struct {
	fails int
	next  time.Time
}

func NewEngine(cfg *devdcfg.Config, root string) *Engine {
	return &Engine{Cfg: cfg, Root: root, Alloc: NewAllocator(cfg.XHCI.P2, cfg.XHCI.P3),
		evdevOn: map[string]string{}, retry: map[string]*retryState{}, Log: func(string, ...any) {}}
}

// PlaceholderPaths returns the paths that currently have a placeholder, with their guest ports.
func (e *Engine) PlaceholderPaths() map[string]int { return e.Alloc.Assigned }

// EvdevIDs returns the input-linux object ids currently created.
func (e *Engine) EvdevIDs() []string {
	var o []string
	for id := range e.evdevOn {
		o = append(o, id)
	}
	return o
}

// Pass performs one reconcile against q and returns the resulting plan and whether overflow is pending
// (the caller should re-run Pass periodically so idle ports can be reclaimed).
func (e *Engine) Pass(q QMP, now time.Time) (*Plan, bool, error) {
	topo, err := Scan(e.Root)
	if err != nil {
		return nil, false, err
	}
	ex := ResolveExclusions(e.Root, e.Cfg.Exclude.BootDevs, e.Cfg.Exclude.StoreDevs)
	plan := Decide(e.Cfg, topo, ex)

	// paths in retry backoff are temporarily not wanted
	for _, pp := range plan.Ports {
		for i := range pp.Paths {
			if r := e.retry[pp.Paths[i].Path]; r != nil && now.Before(r.next) {
				pp.Paths[i].Want = false
				pp.Reason = "add-failed"
			}
		}
	}
	res := e.Alloc.Sync(plan.Candidates(), now)
	var firstErr error
	for _, p := range res.Del {
		if err := DeviceDel(q, p); err != nil {
			e.Log("device_del %s: %v", p, err)
		} else {
			q.WaitDeleted(PlaceholderID(p), 2*time.Second)
		}
	}
	for _, p := range res.Add {
		if err := DeviceAdd(q, e.Cfg.XHCI.ID, p, e.Alloc.Assigned[p]); err != nil {
			e.Log("device_add %s: %v", p, err)
			delete(e.Alloc.Assigned, p)
			delete(e.Alloc.IdleFrom, p)
			r := e.retry[p]
			if r == nil {
				r = &retryState{}
				e.retry[p] = r
			}
			r.fails++
			r.next = now.Add(time.Duration(1<<min(r.fails, 6)) * time.Second) // 2,4,..64 s
			if firstErr == nil {
				firstErr = fmt.Errorf("device_add %s: %w", p, err)
			}
			res.Overflow = append(res.Overflow, p)
		} else {
			delete(e.retry, p)
		}
	}
	// evdev objects
	want := map[string]string{}
	for _, w := range plan.Evdev {
		want[w.ID] = w.Node
	}
	for id := range e.evdevOn {
		if _, ok := want[id]; !ok {
			if err := ObjectDel(q, id); err != nil {
				e.Log("object-del %s: %v", id, err)
			}
			delete(e.evdevOn, id)
		}
	}
	for _, w := range plan.Evdev {
		if _, ok := e.evdevOn[w.ID]; ok {
			continue
		}
		if err := ObjectAddEvdev(q, w.ID, filepath.Join(e.Root, "dev/input", w.Node)); err != nil {
			e.Log("object-add %s: %v", w.ID, err)
			continue
		}
		e.evdevOn[w.ID] = w.Node
	}
	// states that depend on allocation
	over := map[string]bool{}
	for _, p := range res.Overflow {
		over[p] = true
	}
	pending := false
	for _, pp := range plan.Ports {
		for _, x := range pp.Paths {
			if over[x.Path] && x.Want && x.Present {
				pp.State, pp.Reason = StateOverflow, "no free guest bus port"
				pending = true
			}
		}
	}
	return plan, pending, firstErr
}

// Status renders the status document for the last pass.
func (e *Engine) Status(plan *Plan, pid int, dry bool) *Status {
	return &Status{
		Version: StatusVer, Updated: time.Now().UTC(), PID: pid, DryRun: dry,
		Policy: e.Cfg.Ports.Policy, HIDMode: e.Cfg.HID.Mode,
		XHCI: XHCIStatus{ID: e.Cfg.XHCI.ID, P2: e.Cfg.XHCI.P2, P3: e.Cfg.XHCI.P3,
			PortsUsed: e.Alloc.Used(), PortsTotal: max(e.Cfg.XHCI.P2, e.Cfg.XHCI.P3)},
		Ports: plan.Ports, Evdev: plan.Evdev, Warnings: plan.Warnings, Notes: []string{AssumeNote},
	}
}
