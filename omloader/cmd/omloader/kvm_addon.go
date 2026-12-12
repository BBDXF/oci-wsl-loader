package main

import (
	"flag"
	"fmt"
	"io"

	"omloader/internal/boot"
	"omloader/internal/kvm"
)

// runKVMAddon implements `omloader kvm addon attach|detach|status [--file PATH]` (L5). Dispatched from runKVM (kvm.go).
func runKVMAddon(args []string, out, errw io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(errw, "usage: omloader kvm addon attach|detach|status [--file kvm.sqfs]")
		return 1
	}
	fs := flag.NewFlagSet("kvm addon "+args[0], flag.ContinueOnError)
	fs.SetOutput(errw)
	file := fs.String("file", "", "path of kvm.sqfs (default: <data partition>/"+kvm.AddonRel+")")
	if err := fs.Parse(args[1:]); err != nil {
		return 1
	}
	a := kvm.NewAddon(&boot.ExecRunner{}, out)
	switch args[0] {
	case "attach":
		if err := a.Attach(*file); err != nil {
			fmt.Fprintln(errw, "error:", err)
			return 1
		}
	case "detach":
		if err := a.Detach(); err != nil {
			fmt.Fprintln(errw, "error:", err)
			return 1
		}
	case "status":
		s := a.Status(*file)
		fmt.Fprint(out, kvm.FormatStatus(s))
		if s.Problem != "" && s.State.SquashMounted {
			return 1
		}
	default:
		fmt.Fprintf(errw, "error: unknown addon command %q (attach|detach|status)\n", args[0])
		return 1
	}
	return 0
}
