package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"omloader/internal/kvm"
	"omloader/internal/kvm/devd"
	"omloader/internal/kvm/devdcfg"
)

const devdUsage = `usage: omloader devd run --config devd.json [--pid QEMU_PID] [--dry-run]
       omloader devd restore (--run-dir DIR | --config devd.json | --name VM)
       omloader devd status  [--json] (--run-dir DIR | --config devd.json | --name VM)
       omloader devd ports   [--json] [--sysfs ROOT]
       omloader devd plan    [--json] [--sysfs ROOT] [--config devd.json] [--policy all|table] [--hid window|evdev|usb-host]
                             [--boot DEV,..] [--store DEV,..] [--p2 N] [--p3 N]
       omloader devd learn   [--sysfs ROOT]

USB hot-plug daemon for kvm-vm (placeholders via QMP usb-host, evdev grabs, force-stop hotkey).

INVARIANT: no USB forwarding unless a kvm-vm is running. devd is NOT a service: no unit, no udev rule,
no autostart. 'run' is started only by the kvm launcher as a child of one live VM session, after QEMU's
QMP socket is ready; it refuses to start without it, refuses a second instance per VM, exits when QEMU
exits and then restores the host (drivers re-probed, evdev grabs released). The launcher also calls
'devd restore' from its cleanup path (idempotent, acts only on devd-restore.json). 'plan', 'ports' and
'status' are read-only and work without a VM; 'plan' (= run --dry-run) prints what devd WOULD do.
`

func runDevd(args []string, out, errw io.Writer) int {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprint(out, devdUsage)
		return 0
	}
	sub, rest := args[0], args[1:]
	if strings.HasPrefix(sub, "-") { // legacy: omloader devd --config F
		sub, rest = "run", args
	}
	var err error
	switch sub {
	case "run":
		err = devdRun(rest, out, errw)
	case "restore":
		err = devdRestore(rest, out)
	case "status":
		err = devdStatus(rest, out)
	case "ports":
		err = devdPorts(rest, out)
	case "plan":
		err = devdPlan(rest, out)
	case "learn":
		err = devdLearn(rest, out)
	default:
		fmt.Fprintf(errw, "error: unknown devd command %q\n\n%s", sub, devdUsage)
		return 2
	}
	if err != nil {
		fmt.Fprintln(errw, "error:", err)
		if errors.Is(err, flag.ErrHelp) {
			return 2
		}
		return 1
	}
	return 0
}

func runDirFor(runDir, config, name string) (string, error) {
	switch {
	case runDir != "":
		return runDir, nil
	case config != "":
		return filepath.Dir(config), nil
	case name != "":
		return kvm.RunDir(name), nil
	}
	return "", errors.New("need --run-dir, --config or --name")
}

func devdRun(args []string, out, errw io.Writer) error {
	fs := flag.NewFlagSet("devd run", flag.ContinueOnError)
	fs.SetOutput(errw)
	cfgPath := fs.String("config", "", "devd.json (written by the kvm launcher)")
	pid := fs.Int("pid", 0, "QEMU pid; devd also exits when it disappears")
	dry := fs.Bool("dry-run", false, "print what would be done (no VM needed, touches nothing)")
	sysfs := fs.String("sysfs", "/", "host root (fixtures)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *cfgPath == "" {
		return errors.New("devd run: --config required")
	}
	cfg, err := devdcfg.Load(*cfgPath)
	if err != nil {
		return err
	}
	if *dry {
		return planWith(cfg, *sysfs, false, out)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	return devd.Run(ctx, devd.Options{Cfg: cfg, Root: *sysfs, RunDir: filepath.Dir(*cfgPath), QEMUPid: *pid, Out: errw})
}

func devdRestore(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("devd restore", flag.ContinueOnError)
	rd, cfg, name := fs.String("run-dir", "", ""), fs.String("config", "", ""), fs.String("name", "", "")
	sysfs := fs.String("sysfs", "/", "host root (fixtures)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	dir, err := runDirFor(*rd, *cfg, *name)
	if err != nil {
		return err
	}
	return devd.Restore(*sysfs, dir, out)
}

func devdStatus(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("devd status", flag.ContinueOnError)
	rd, cfg, name := fs.String("run-dir", "", ""), fs.String("config", "", ""), fs.String("name", "", "")
	asJSON := fs.Bool("json", false, "machine-readable (schema: devd.Status)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	dir, err := runDirFor(*rd, *cfg, *name)
	if err != nil {
		return err
	}
	st, err := devd.ReadStatus(dir)
	if err != nil {
		return fmt.Errorf("devd is not running for this VM (%v)", err)
	}
	if *asJSON {
		return writeJSON(out, st)
	}
	fmt.Fprintf(out, "devd pid %d  policy=%s hid=%s  guest bus ports %d/%d\n", st.PID, st.Policy, st.HIDMode, st.XHCI.PortsUsed, st.XHCI.PortsTotal)
	printPorts(out, st.Ports)
	return nil
}

func printPorts(out io.Writer, ports []*devd.PortPlan) {
	tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "PORT\tHOSTPORTS\tSTATE\tREASON\tVIA\tDEVICE")
	for _, p := range ports {
		dev := p.Product
		if p.VIDPID != "" && p.VIDPID != ":" {
			dev += " (" + p.VIDPID + ")"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", p.Name, strings.Join(p.HostPorts, ","), p.State, p.Reason, p.Via, strings.TrimSpace(dev))
	}
	tw.Flush()
}

func writeJSON(out io.Writer, v any) error {
	e := json.NewEncoder(out)
	e.SetIndent("", "  ")
	return e.Encode(v)
}

func devdPorts(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("devd ports", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "")
	sysfs := fs.String("sysfs", "/", "host root (fixtures)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	t, err := devd.Scan(*sysfs)
	if err != nil {
		return err
	}
	type row struct {
		*devd.Connector
		Device string `json:"device,omitempty"`
		VIDPID string `json:"vidpid,omitempty"`
	}
	var rows []row
	for _, c := range devd.BuildConnectors(t) {
		r := row{Connector: c}
		for _, p := range c.Paths {
			if d := t.Devices[p]; d != nil {
				r.Device, r.VIDPID = d.Product, d.VID+":"+d.PID
			}
		}
		rows = append(rows, r)
	}
	if *asJSON {
		return writeJSON(out, rows)
	}
	tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "CONNECTOR\tPATHS\tPAIR\tDEVICE")
	for _, r := range rows {
		pair := r.Pair
		if r.Unverified {
			pair += " (unverified)"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", r.ID, strings.Join(r.Paths, ","), pair, strings.TrimSpace(r.Device+" "+r.VIDPID))
	}
	return tw.Flush()
}

func devdPlan(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("devd plan", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "")
	sysfs := fs.String("sysfs", "/", "host root (fixtures)")
	cfgPath := fs.String("config", "", "devd.json (default: built-in defaults)")
	policy := fs.String("policy", "", "override ports.policy")
	hid := fs.String("hid", "", "override hid.mode")
	boot := fs.String("boot", "", "boot block devices (comma list)")
	store := fs.String("store", "", "store block devices (comma list)")
	p2 := fs.Int("p2", 0, "xHCI p2")
	p3 := fs.Int("p3", 0, "xHCI p3")
	if err := fs.Parse(args); err != nil {
		return err
	}
	var cfg *devdcfg.Config
	if *cfgPath != "" {
		c, err := devdcfg.Load(*cfgPath)
		if err != nil {
			return err
		}
		cfg = c
	} else {
		cfg = &devdcfg.Config{QMP: "(dry-run)"}
		cfg.Defaults()
	}
	if *policy != "" {
		cfg.Ports.Policy = *policy
	}
	if *hid != "" {
		cfg.HID.Mode = *hid
	}
	if *boot != "" {
		cfg.Exclude.BootDevs = strings.Split(*boot, ",")
	}
	if *store != "" {
		cfg.Exclude.StoreDevs = strings.Split(*store, ",")
	}
	if *p2 > 0 {
		cfg.XHCI.P2 = *p2
	}
	if *p3 > 0 {
		cfg.XHCI.P3 = *p3
	}
	if err := cfg.Validate(); err != nil {
		return err
	}
	return planWith(cfg, *sysfs, *asJSON, out)
}

// planWith runs one reconcile pass against a recorder: nothing is sent anywhere.
func planWith(cfg *devdcfg.Config, root string, asJSON bool, out io.Writer) error {
	e := devd.NewEngine(cfg, root)
	rec := &devd.Recorder{}
	plan, _, err := e.Pass(rec, timeNow())
	if plan == nil {
		return err
	}
	if asJSON {
		return writeJSON(out, map[string]any{"status": e.Status(plan, 0, true), "qmp": rec.Cmds})
	}
	fmt.Fprintf(out, "# dry-run: policy=%s hid=%s xhci %s p2=%d p3=%d (%s)\n", cfg.Ports.Policy, cfg.HID.Mode, cfg.XHCI.ID, cfg.XHCI.P2, cfg.XHCI.P3, devd.AssumeNote)
	printPorts(out, plan.Ports)
	for _, w := range plan.Warnings {
		fmt.Fprintln(out, "warning:", w)
	}
	fmt.Fprintf(out, "\n# QMP commands devd would send (%d), guest bus ports %d/%d used:\n", len(rec.Cmds), e.Alloc.Used(), max(cfg.XHCI.P2, cfg.XHCI.P3))
	for _, c := range rec.Cmds {
		fmt.Fprintln(out, c)
	}
	return err
}

// devdLearn prints one JSON line per USB device appearance: the connector path pair that was used.
// Read-only (uevent listener + sysfs scan).
func devdLearn(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("devd learn", flag.ContinueOnError)
	sysfs := fs.String("sysfs", "/", "host root")
	if err := fs.Parse(args); err != nil {
		return err
	}
	stop := make(chan struct{})
	ev, err := devd.ListenUevents(stop)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for u := range ev {
		if u.Subsystem != "usb" || u.DevType != "usb_device" || u.Action != "add" {
			continue
		}
		t, err := devd.Scan(*sysfs)
		if err != nil {
			continue
		}
		name := filepath.Base(u.DevPath)
		if seen[name] || t.Devices[name] == nil {
			continue
		}
		for _, c := range devd.BuildConnectors(t) {
			for _, p := range c.Paths {
				if p == name {
					d := t.Devices[name]
					json.NewEncoder(out).Encode(map[string]any{"connector": c.ID, "paths": c.Paths, "pair": c.Pair,
						"unverified": c.Unverified, "device": d.Product, "vidpid": d.VID + ":" + d.PID, "speed": d.Speed})
				}
			}
		}
	}
	return nil
}

func init() { m4Commands["devd"] = runDevd }

func timeNow() time.Time { return time.Now() }
