package main

import (
	"flag"
	"fmt"
	"io"
	"path/filepath"

	"omloader/internal/config"
	"omloader/internal/kvm"
)

const kvmUsage = `usage: omloader kvm <command>

  run IMAGE [--snapshot S] [--ephemeral] [--ro] [--dry-run]
                               boot a kvm-vm image (same as 'omloader boot --image IMAGE'); --dry-run prints
                               the resource plan, snapshot stack, QEMU command line and devd.json, changes nothing
  plan IMAGE                   resource plan (vCPUs, topology, memory, governor) for this host
  doctor                       preflight: /dev/kvm, CPU flags, add-on, qemu, cage/SDL libs, OVMF, virtiofsd
  addon attach|detach|status   mount/unmount the kvm.sqfs add-on onto /usr (L5)
  ports list|assign|remove|show  USB port table helper (L4/L3, optional)

kvm-vm images boot via 'omloader boot --image NAME' (type: kvm-vm).
`

// kvmSub lists the skeleton subcommands; lanes replace the "not implemented" bodies (see internal/kvm doc index).
var kvmSub = map[string]string{"ports": "L3/L4"}

func runKVM(args []string, out, errw io.Writer) int {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprint(out, kvmUsage)
		return 0
	}
	if args[0] == "addon" { // L5: cmd/omloader/kvm_addon.go
		return runKVMAddon(args[1:], out, errw)
	}
	switch args[0] {
	case "run":
		return runKVMRun(args[1:], out, errw)
	case "plan":
		return runKVMPlan(args[1:], out, errw)
	case "doctor":
		return runKVMDoctor(args[1:], out, errw)
	}
	lane, ok := kvmSub[args[0]]
	if !ok {
		fmt.Fprintf(errw, "error: unknown kvm command %q\n%s", args[0], kvmUsage)
		return 1
	}
	fmt.Fprintf(errw, "error: omloader kvm %s: not implemented yet (lane %s)\n", args[0], lane)
	return 1
}

func init() { m4Commands["kvm"] = runKVM }

// kvmBootArgs parses the flags shared by run/plan and fills the default roots from the global config.
func kvmBootArgs(name string, args []string, errw io.Writer) (kvm.BootArgs, *flag.FlagSet, error) {
	fs := flag.NewFlagSet("kvm "+name, flag.ContinueOnError)
	fs.SetOutput(errw)
	snap := fs.String("snapshot", "", "current | base | <snapshot label>")
	eph := fs.Bool("ephemeral", false, "throwaway boot")
	ro := fs.Bool("ro", false, "with --snapshot base: read-only base")
	dry := fs.Bool("dry-run", false, "print plan, command line and devd.json; change nothing")
	cfg := fs.String("c", "", "global omloader.yaml")
	ir := fs.String("images-root", "", "images root (default storage.images.path)")
	sr := fs.String("snap-root", "", "snapshots root (default storage.snapshots.path)")
	pos, err := parse(fs, args)
	if err != nil {
		return kvm.BootArgs{}, fs, err
	}
	if len(pos) != 1 {
		return kvm.BootArgs{}, fs, fmt.Errorf("usage: omloader kvm %s IMAGE [flags]", name)
	}
	g, err := config.Load(*cfg, "")
	if err != nil {
		return kvm.BootArgs{}, fs, err
	}
	if *ir == "" {
		*ir = g.Config.Storage.Images.Path
	}
	if *sr == "" {
		*sr = g.Config.Storage.Snapshots.Path
	}
	res, err := config.Load(*cfg, filepath.Join(*ir, pos[0], "image.yaml"))
	if err != nil {
		return kvm.BootArgs{}, fs, err
	}
	if res.Image == nil || res.Image.Type != config.TypeKVMVM {
		return kvm.BootArgs{}, fs, fmt.Errorf("image %s is not a kvm-vm image", pos[0])
	}
	return kvm.BootArgs{Image: pos[0], Snapshot: *snap, Ephemeral: *eph, DryRun: *dry, RO: *ro, ConfigPath: *cfg, ImagesRoot: *ir, SnapRoot: *sr, ImageCfg: res.Image}, fs, nil
}

func runKVMRun(args []string, out, errw io.Writer) int {
	a, _, err := kvmBootArgs("run", args, errw)
	if err != nil {
		fmt.Fprintln(errw, "error:", err)
		return 1
	}
	return kvm.RunBoot(a, out, errw)
}

func runKVMPlan(args []string, out, errw io.Writer) int {
	a, _, err := kvmBootArgs("plan", args, errw)
	if err != nil {
		fmt.Fprintln(errw, "error:", err)
		return 1
	}
	a.DryRun = true
	p, err := kvm.NewEnv(out, errw).Prepare(a)
	if err != nil {
		fmt.Fprintln(errw, "error:", err)
		return 1
	}
	fmt.Fprintf(out, "host: %d threads / %d cores / %d sockets", p.Detected.Threads, p.Detected.Cores, p.Detected.Sockets)
	if p.Detected.PCoreThreads > 0 {
		fmt.Fprintf(out, " (%d P-core threads)", p.Detected.PCoreThreads)
	}
	fmt.Fprintf(out, ", %d MiB available\n%s", p.Detected.MemAvailMiB, p.Plan.Format())
	return 0
}

func runKVMDoctor(args []string, out, errw io.Writer) int {
	fs := flag.NewFlagSet("kvm doctor", flag.ContinueOnError)
	fs.SetOutput(errw)
	if err := fs.Parse(args); err != nil {
		return 1
	}
	e := kvm.NewEnv(out, errw)
	cs := e.Preflight(kvm.PreflightOpts{Img: config.KVMImage{}.Resolved(), Accel: "kvm", Local: true, Share: true, DryRun: true, NeedLibs: true})
	for _, c := range cs {
		fmt.Fprintln(out, c)
	}
	if d, err := kvm.Detect(""); err == nil {
		fmt.Fprintf(out, "host: %d threads / %d cores / %d sockets, %d MiB RAM available\n", d.Threads, d.Cores, d.Sockets, d.MemAvailMiB)
	}
	if kvm.Failed(cs) {
		fmt.Fprintln(out, "doctor: problems found")
		return 1
	}
	fmt.Fprintln(out, "doctor: ok")
	return 0
}
