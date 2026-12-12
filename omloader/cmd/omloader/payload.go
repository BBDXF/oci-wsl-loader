package main

import (
	"flag"
	"fmt"
	"io"
	"os"

	"omloader/internal/payload"
)

func runPayload(args []string, out, errw io.Writer) int {
	fs := flag.NewFlagSet("payload", flag.ContinueOnError)
	fs.SetOutput(errw)
	o := fs.String("o", "omloader-payload.cpio.gz", "output file")
	src := fs.String("src", "build/payload/rootfs", "rootfs tree with the omloader-specific files (scripts, units, banner, autologin)")
	format := fs.String("format", "cpio.gz", "cpio.gz (default) or cpio (uncompressed newc)")
	force := fs.Bool("force", false, "overwrite the output file")
	add := fs.String("add", "", "optional directory copied into the live root without overwriting existing files (Debian live has no kexec: usr/sbin/kexec + libs)")
	sources := fs.String("sources", "configs/sources.yaml", "sources catalog installed as /etc/omloader/sources.yaml ('' = none)")
	if err := fs.Parse(args); err != nil {
		return 1
	}
	fail := func(err error) int { fmt.Fprintln(errw, "error:", err); return 1 }
	if *format != "cpio.gz" && *format != "cpio" {
		return fail(fmt.Errorf("--format must be cpio.gz or cpio"))
	}
	if _, err := os.Stat(*o); err == nil && !*force {
		return fail(fmt.Errorf("%s exists (use --force)", *o))
	}
	exe, err := os.Executable()
	if err != nil {
		return fail(err)
	}
	bin, err := os.ReadFile(exe)
	if err != nil {
		return fail(err)
	}
	var xf []payload.File
	if *add != "" {
		if xf, err = payload.TreeAt(*add, "extra"); err != nil {
			return fail(err)
		}
	}
	if *sources != "" {
		b, err := os.ReadFile(*sources)
		if err != nil {
			return fail(err)
		}
		xf = append(xf, payload.File{Path: payload.Dir + "/root/etc/omloader/sources.yaml", Mode: 0o644, Data: b})
	}
	b, err := payload.Build(*src, bin, *format == "cpio.gz", xf...)
	if err != nil {
		return fail(err)
	}
	if err := os.WriteFile(*o, b, 0o644); err != nil {
		return fail(err)
	}
	fmt.Fprintf(out, "wrote %s (%d bytes, %s)\n", *o, len(b), *format)
	return 0
}
