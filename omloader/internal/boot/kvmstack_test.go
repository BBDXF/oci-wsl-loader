package boot

import (
	"errors"
	"strings"
	"testing"
	"time"
)

type lineFailRunner struct {
	*DryRunner
	fail func(line string) error
}

func (f *lineFailRunner) Run(name string, args ...string) (string, error) {
	line := quote(name, args)
	if err := f.fail(line); err != nil {
		f.Cmds = append(f.Cmds, line+" !FAIL")
		return "", err
	}
	return f.DryRunner.Run(name, args...)
}

func TestAssembleStackDirectIOFallbackAndTeardown(t *testing.T) {
	fr := &lineFailRunner{DryRunner: &DryRunner{}, fail: func(l string) error {
		if strings.Contains(l, "--direct-io=on") && strings.Contains(l, "base.raw") {
			return errors.New("EINVAL")
		}
		return nil
	}}
	st, err := AssembleStack(fr, "/b/base.raw", "oml-x-base", 2048, []StackLayer{{"oml-x-n1", "/s/n1.cow"}}, StackOptions{DirectIO: true})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"losetup -r -f --show --direct-io=on /b/base.raw !FAIL",
		"losetup -r -f --show /b/base.raw",
		"losetup -f --show --direct-io=on /s/n1.cow",
		"dmsetup create oml-x-n1 --table '0 2048 snapshot /dev/loop0 /dev/loop1 P 8'",
	}
	if got := strings.Join(fr.Cmds, "\n"); got != strings.Join(want, "\n") {
		t.Fatalf("got:\n%s", got)
	}
	if st.Final != "/dev/mapper/oml-x-n1" {
		t.Fatal(st.Final)
	}
	// busy dm device: retried, reported, loops still detached
	busy := 0
	fr2 := &lineFailRunner{DryRunner: &DryRunner{}, fail: func(l string) error {
		if strings.HasPrefix(l, "dmsetup remove") {
			busy++
			return errors.New("busy")
		}
		return nil
	}}
	slept := 0
	errs := st.Teardown(fr2, func(time.Duration) { slept++ }, nil)
	if len(errs) != 1 || busy != 5 || slept != 5 {
		t.Fatalf("errs=%v busy=%d slept=%d", errs, busy, slept)
	}
	if n := strings.Count(strings.Join(fr2.Cmds, "\n"), "losetup -d"); n != 2 {
		t.Fatalf("loops detached: %d", n)
	}
}
