package main

import (
	"flag"
	"fmt"
	"io"
	"strings"

	"omloader/internal/boot"
)

// runImagesCompress: omloader images compress NAME (lxd-vm base.raw -> base.raw.sqfs in place).
func runImagesCompress(args []string, out, errw io.Writer) int {
	fs := flag.NewFlagSet("images compress", flag.ContinueOnError)
	fs.SetOutput(errw)
	cfgp := fs.String("c", "", "global omloader.yaml")
	ir := fs.String("images-root", "", "images root (default storage.images.path)")
	sr := fs.String("snapshots-root", "", "snapshot store root (default storage.snapshots.path); tree.json base_sha256 is updated there")
	keep := fs.Bool("keep-raw", false, "keep base.raw after the conversion")
	pos, err := parse(fs, args)
	if err != nil {
		return 1
	}
	if len(pos) != 1 || strings.ContainsAny(pos[0], "/\\") || pos[0] == ".." {
		fmt.Fprint(errw, "usage: omloader images compress NAME [--images-root DIR] [--snapshots-root DIR] [--keep-raw]\n")
		return 1
	}
	c, err := loadCfg(*cfgp)
	if err != nil {
		fmt.Fprintln(errw, "error:", err)
		return 1
	}
	if *ir == "" {
		*ir = c.Storage.Images.Path
	}
	if *sr == "" {
		*sr = c.Storage.Snapshots.Path
	}
	ratio, err := boot.CompressImage(&boot.ExecRunner{}, boot.CompressOptions{ImagesRoot: *ir, SnapRoot: *sr, Image: pos[0], KeepRaw: *keep})
	if err != nil {
		fmt.Fprintln(errw, "error:", err)
		return 1
	}
	fmt.Fprintf(out, "compressed %s: %.0f%% of the raw size\n", pos[0], ratio*100)
	return 0
}
