package boot

import (
	"fmt"
	"strings"
	"time"
)

// StackLayer is one dm-snapshot layer (exported form of stackLayer) for AssembleStack.
type StackLayer struct{ DMName, Cow string }

// StackOptions tune AssembleStack (kvm-vm only; lxd-vm keeps its exact commands).
type StackOptions struct {
	// DirectIO: attach loop devices with --direct-io=on (no page-cache double buffering of the 15-60 GB base/COW);
	// when the loop device refuses it (EINVAL: FUSE/ntfs-3g, exFAT variants, squashfs-inner file) the attach is retried without.
	DirectIO bool
}

// Stack is an assembled base + COW stack; Teardown undoes it in reverse order.
type Stack struct {
	Final string
	Loops []string
	DMs   []string
	Undo  func() // e.g. squashfs unmount of a raw-squashfs base (may be nil)
}

// AssembleStack builds the dm-snapshot stack on base (a file) exactly like boot.Execute does (same dm table
// "snapshot <origin> <cow> P 8", read-only base loop), with optional --direct-io. On error everything built so far is
// torn down.
func AssembleStack(r Runner, base, baseDM string, sectors int64, layers []StackLayer, o StackOptions) (*Stack, error) {
	var ls []stackLayer
	for _, l := range layers {
		ls = append(ls, stackLayer{l.DMName, l.Cow})
	}
	var rr Runner = r
	if o.DirectIO {
		rr = &directIORunner{Runner: r}
	}
	final, loops, dms, err := buildStackGrow(rr, base, baseDM, sectors, sectors, ls)
	st := &Stack{Final: final, Loops: loops, DMs: dms}
	if err != nil {
		st.Teardown(r, nil, nil)
		return nil, err
	}
	return st, nil
}

// directIORunner rewrites `losetup [-r] -f --show FILE` to add --direct-io=on, retrying without it on failure.
type directIORunner struct{ Runner }

func (d *directIORunner) Run(name string, args ...string) (string, error) {
	if name == "losetup" && len(args) >= 2 && args[len(args)-2] == "--show" {
		with := append(append([]string{}, args[:len(args)-1]...), "--direct-io=on", args[len(args)-1])
		if out, err := d.Runner.Run(name, with...); err == nil {
			return out, nil
		}
	}
	return d.Runner.Run(name, args...)
}

// Teardown removes the dm devices (reverse order), detaches the loops, then runs Undo. A busy dm device is retried
// (sleep between tries; nil sleep = no wait) before giving up; failures are returned (also logged to warn if non-nil)
// and the remaining steps still run.
func (s *Stack) Teardown(r Runner, sleep func(time.Duration), warn func(string)) []error {
	var errs []error
	note := func(err error) {
		errs = append(errs, err)
		if warn != nil {
			warn(err.Error())
		}
	}
	for i := len(s.DMs) - 1; i >= 0; i-- {
		var err error
		for try := 0; try < 5; try++ {
			if _, err = r.Run("dmsetup", "remove", s.DMs[i]); err == nil {
				break
			}
			if sleep != nil {
				sleep(500 * time.Millisecond)
			}
		}
		if err != nil {
			note(fmt.Errorf("dmsetup remove %s: %w", s.DMs[i], err))
		}
	}
	for i := len(s.Loops) - 1; i >= 0; i-- {
		if _, err := r.Run("losetup", "-d", s.Loops[i]); err != nil && !strings.Contains(err.Error(), "No such") {
			note(fmt.Errorf("losetup -d %s: %w", s.Loops[i], err))
		}
	}
	if s.Undo != nil {
		s.Undo()
	}
	return errs
}
