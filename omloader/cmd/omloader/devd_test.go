package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"omloader/internal/kvm/devd/sysfstest"
	"omloader/internal/kvm/devdcfg"
)

func runDevdCLI(args ...string) (int, string, string) {
	var o, e bytes.Buffer
	rc := runDevd(args, &o, &e)
	return rc, o.String(), e.String()
}

func TestDevdPlanOnFixture(t *testing.T) {
	root := t.TempDir()
	sysfstest.Reference(root)
	rc, out, errs := runDevdCLI("plan", "--sysfs", root, "--boot", "sdb", "--hid", "usb-host")
	if rc != 0 {
		t.Fatalf("rc=%d %s", rc, errs)
	}
	for _, w := range []string{"# dry-run:", `"driver":"usb-host"`, "excluded", "boot", "hub"} {
		if !strings.Contains(out, w) {
			t.Errorf("missing %q in:\n%s", w, out)
		}
	}
	if strings.Contains(out, `"hostport":"4"`) {
		t.Errorf("boot stick port got a placeholder:\n%s", out)
	}
	rc, out, _ = runDevdCLI("ports", "--sysfs", root)
	if rc != 0 || !strings.Contains(out, "1-6.1,2-8.1") || !strings.Contains(out, "heuristic (unverified)") {
		t.Fatalf("ports:\n%s", out)
	}
	rc, out, _ = runDevdCLI("plan", "--json", "--sysfs", root)
	if rc != 0 || !strings.Contains(out, `"dry_run": true`) {
		t.Fatalf("json:\n%s", out)
	}
}

func TestDevdRunRefusesWithoutVM(t *testing.T) {
	root := t.TempDir()
	sysfstest.Reference(root)
	run := t.TempDir()
	cfg := &devdcfg.Config{QMP: filepath.Join(run, "qmp.sock")}
	cfg.Defaults()
	cfgPath := filepath.Join(run, "devd.json")
	if err := devdcfg.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	rc, _, errs := runDevdCLI("run", "--config", cfgPath, "--sysfs", root)
	if rc == 0 || !strings.Contains(errs, "no running kvm-vm") {
		t.Fatalf("rc=%d err=%q", rc, errs)
	}
	ents, _ := os.ReadDir(run)
	if len(ents) != 1 || ents[0].Name() != "devd.json" {
		t.Fatalf("run dir must be untouched: %v", ents)
	}
	if rc, _, errs := runDevdCLI("status", "--run-dir", run); rc == 0 || !strings.Contains(errs, "not running") {
		t.Fatalf("status: rc=%d %q", rc, errs)
	}
}

func TestDevdUsageStatesInvariant(t *testing.T) {
	_, out, _ := runDevdCLI("help")
	if !strings.Contains(out, "INVARIANT: no USB forwarding unless a kvm-vm is running") {
		t.Fatal(out)
	}
}
