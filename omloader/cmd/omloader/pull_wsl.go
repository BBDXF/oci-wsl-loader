package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"text/tabwriter"

	"omloader/internal/boot"
	"omloader/internal/config"
	"omloader/internal/fetch"
	"omloader/internal/imgimport"
	"omloader/internal/imgsearch"
	"omloader/internal/wsldistro"
)

// WSL distro rootfs images: a "wsl-distros" source (Microsoft's WSL distribution
// catalog, the list behind `wsl --list --online`) is browsed and pulled like the
// simplestreams sources: catalog -> pick -> sha256-checked download into the cache
// -> import as a read-only base image (imgimport kind "wsl").

// wslImageName is the default image name of a pulled WSL distro: wsl-<name>.
func wslImageName(distro string) string { return "wsl-" + strings.ToLower(distro) }

var verRe = regexp.MustCompile(`\d+(?:\.\d+)+`)

// wslVersion is the version in the archive file name ("" when there is none).
func wslVersion(d wsldistro.Distro) string { return verRe.FindString(d.File()) }

// wslCatalog lists the distros of a wsl-distros source with their sizes.
func wslCatalog(ctx context.Context, fe *fetch.Fetcher, arch string) ([]wsldistro.Distro, []int64, error) {
	ds, err := fe.WSLCatalog(ctx, arch)
	if err != nil {
		return nil, nil, err
	}
	return ds, fe.WSLSizes(ctx, ds), nil
}

// isWSLSource reports whether the configured source is a wsl-distros catalog.
func isWSLSource(c *config.Config, name string) bool {
	s, ok := c.Sources[name]
	return ok && s.Type == "wsl-distros"
}

// listWSL prints `images list` for a wsl-distros source.
func listWSL(c *config.Config, fe *fetch.Fetcher, name, query, arch string, out io.Writer) error {
	ctx, cancel := ctxTimeout()
	defer cancel()
	ds, sizes, err := wslCatalog(ctx, fe, arch)
	if err != nil {
		return err
	}
	tw := tabwriter.NewWriter(out, 2, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "IMAGE\tTYPE\tVERSION\tSIZE")
	for _, k := range imgsearch.Filter(query, len(ds), func(n int) imgsearch.Item {
		d := ds[n]
		return imgsearch.Item{OS: d.Family, Release: d.Name, Variant: "wsl", Arch: d.Arch, Kind: "container"}
	}) {
		d := ds[k]
		size := "-"
		if sizes[k] > 0 {
			size = humanSize(sizes[k])
		}
		fmt.Fprintf(tw, "%s:%s/%s/wsl\tcontainer\t%s\t%s\n", specPrefix(c, name), strings.ToLower(d.Family), d.Name, wslVersion(d), size)
	}
	return tw.Flush()
}

type wslPull struct {
	src, mirror, release, arch, name, root, tmp string
	offline, force                              bool
}

// runPullWSL pulls one distro (release = its wsl name, e.g. Ubuntu-24.04).
func runPullWSL(c *config.Config, o wslPull, out, errw io.Writer) int {
	fail := func(err error) int { fmt.Fprintln(errw, "error:", err); return 1 }
	fe, err := newMirrorFetcher(c, o.src, o.mirror, o.offline, errw)
	if err != nil {
		return fail(err)
	}
	fe.Verbose = true
	fmt.Fprintf(out, "pull: source %s (WSL distribution catalog), mirror %s%s\n", o.src, mirrorLabel(fe), map[bool]string{true: ", offline (cache only)"}[fe.Offline])
	ctx, cancel := ctxTimeout()
	defer cancel()
	ds, err := fe.WSLCatalog(ctx, o.arch)
	if err != nil {
		return fail(err)
	}
	d, ok := wsldistro.Find(ds, o.release)
	if !ok {
		var names []string
		for _, x := range ds {
			names = append(names, x.Name)
		}
		return fail(fmt.Errorf("source %s has no WSL distro %q (available: %s)", o.src, o.release, strings.Join(names, ", ")))
	}
	if o.name == "" {
		o.name = wslImageName(d.Name)
	}
	var size int64
	if s := fe.WSLSizes(ctx, []wsldistro.Distro{d}); len(s) == 1 {
		size = s[0]
	}
	fmt.Fprintf(out, "pull: %s (%s) %s from source %s%s\n", d.Name, d.Friendly, humanSize(size), o.src, map[bool]string{true: " [offline]"}[fe.Offline])
	blob, err := fe.BlobURL(ctx, d.URL, d.SHA256, size)
	if err != nil {
		return fail(err)
	}
	fmt.Fprintln(out, "pull: sha256 verified:", d.SHA256[:16]+"…")
	root := resolveImagesRoot(c, o.root)
	if o.tmp != "" {
		if err := os.MkdirAll(o.tmp, 0o755); err != nil {
			return fail(err)
		}
	}
	dir, err := imgimport.Import(imgimport.Options{Kind: "wsl", Path: blob, Name: o.name, Out: root, TmpDir: o.tmp,
		Runner: &boot.ExecRunner{}, Warn: errw, Force: o.force})
	if err != nil {
		return fail(err)
	}
	fmt.Fprintln(out, "imported:", dir)
	return 0
}
