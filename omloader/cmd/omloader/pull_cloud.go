package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"text/tabwriter"

	"omloader/internal/boot"
	"omloader/internal/cloudimg"
	"omloader/internal/config"
	"omloader/internal/fetch"
	"omloader/internal/imgimport"
	"omloader/internal/imgsearch"
	"omloader/internal/tui"
)

// Cloud VM images: a "cloud-images" source lists the distributors' OFFICIAL cloud images (qcow2) — Ubuntu, Debian, Fedora, Arch,
// AlmaLinux, Rocky, CentOS Stream, Alpine, FreeBSD — discovered at runtime from their own catalog / checksum documents. A pull
// downloads the file from the distributor (or a mirror rewrite of its URL), verifies its checksum and imports it as the qcow2 base
// of a VM image (snapshots.mode qcow2-chain), run by QEMU/KVM like every other VM on WSL.

func isCloudSource(c *config.Config, name string) bool {
	s, ok := c.Sources[name]
	return ok && s.Type == "cloud-images"
}

var cloudNameRe = regexp.MustCompile(`[^a-z0-9.]+`)

// cloudImageName is the default image name of a pulled cloud image: cloud-<distro>-<release> (cloud-fedora-45).
func cloudImageName(distro, release string) string {
	return strings.Trim(cloudNameRe.ReplaceAllString("cloud-"+strings.ToLower(distro)+"-"+strings.ToLower(release), "-"), "-")
}

// cloudCatalog loads the catalog; a distro whose documents cannot be read is reported as a warning and skipped.
func cloudCatalog(ctx context.Context, fe *fetch.Fetcher, warn io.Writer) []cloudimg.Image {
	imgs, errs := cloudimg.Catalog(ctx, fe.GetDoc)
	var names []string
	for d := range errs {
		names = append(names, d)
	}
	sort.Strings(names)
	for _, d := range names {
		fmt.Fprintf(warn, "warning: the %s catalog is unavailable (%v): its images are not listed; the other distributions are unaffected\n", d, errs[d])
	}
	if len(imgs) == 0 && len(errs) > 0 {
		fmt.Fprintln(warn, "warning: no cloud image catalog could be read (offline? the first run needs the network)")
	}
	return imgs
}

// cloudItems is the TUI catalog of a cloud-images source.
func cloudItems(ctx context.Context, fe *fetch.Fetcher) ([]tui.CatalogItem, error) {
	imgs := cloudCatalog(ctx, fe, io.Discard)
	if len(imgs) == 0 {
		return nil, fmt.Errorf("the cloud image catalogs could not be read (network?)")
	}
	out := make([]tui.CatalogItem, 0, len(imgs))
	for _, i := range imgs {
		out = append(out, tui.CatalogItem{OS: i.Distro, Release: i.Release, Variant: i.Variant, Arch: i.Arch, Kind: "vm", Version: i.Version, Size: i.Size,
			Name: cloudImageName(i.Distro, i.Release)})
	}
	return out, nil
}

// listCloud prints `images list` for a cloud-images source.
func listCloud(c *config.Config, fe *fetch.Fetcher, name, query string, out, errw io.Writer) error {
	ctx, cancel := ctxTimeout()
	defer cancel()
	imgs := cloudCatalog(ctx, fe, errw)
	if len(imgs) == 0 {
		return fmt.Errorf("no cloud images found")
	}
	tw := tabwriter.NewWriter(out, 2, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "IMAGE\tTYPE\tVERSION\tSIZE")
	for _, k := range imgsearch.Filter(query, len(imgs), func(n int) imgsearch.Item {
		i := imgs[n]
		return imgsearch.Item{OS: i.Distro, Release: i.Release, Variant: i.Variant, Arch: i.Arch, Kind: "vm"}
	}) {
		i := imgs[k]
		size := "-"
		if i.Size > 0 {
			size = humanSize(i.Size)
		}
		fmt.Fprintf(tw, "%s:%s/%s/%s\tvm\t%s\t%s\n", specPrefix(c, name), i.Distro, i.Release, i.Variant, i.Version, size)
	}
	return tw.Flush()
}

type cloudPull struct {
	src, mirror, distro, release, arch, name, root, tmp string
	offline, force                                      bool
}

// runPullCloud pulls one cloud image (distro + release from the catalog).
func runPullCloud(c *config.Config, o cloudPull, out, errw io.Writer) int {
	fail := func(err error) int { fmt.Fprintln(errw, "error:", err); return 1 }
	if !inWSL() {
		return fail(fmt.Errorf("cloud images are imported as qcow2 snapshot chains, which only the WSL loader boots (this system uses device-mapper snapshots for VMs)"))
	}
	if _, err := exec.LookPath("qemu-img"); err != nil {
		return fail(fmt.Errorf("qemu-img is required to import a VM disk (this distro was built without the QEMU bundle)"))
	}
	fe, err := newMirrorFetcher(c, o.src, o.mirror, o.offline, errw)
	if err != nil {
		return fail(err)
	}
	fe.Verbose = true
	fmt.Fprintf(out, "pull: source %s (official cloud images), mirror %s%s\n", o.src, mirrorLabel(fe), map[bool]string{true: ", offline (cache only)"}[fe.Offline])
	ctx, cancel := ctxTimeout()
	defer cancel()
	imgs := cloudCatalog(ctx, fe, errw)
	img, ok := cloudimg.Find(imgs, o.distro, o.release)
	if !ok {
		var have []string
		for _, i := range imgs {
			if strings.EqualFold(i.Distro, o.distro) {
				have = append(have, i.Release)
			}
		}
		if len(have) == 0 {
			return fail(fmt.Errorf("source %s has no cloud images of %q (or its catalog could not be read)", o.src, o.distro))
		}
		return fail(fmt.Errorf("source %s has no %s release %q (available: %s)", o.src, o.distro, o.release, strings.Join(have, ", ")))
	}
	if o.name == "" {
		o.name = cloudImageName(img.Distro, img.Release)
	}
	sum := "sha256"
	if img.SHA256 == "" {
		sum = "sha512"
	}
	fmt.Fprintf(out, "pull: %s %s %s (%s), checksum %s\n", img.Distro, img.Release, img.Version, humanSize(img.Size), sum)
	blob, err := fe.BlobURLSum(ctx, img.URL, img.SHA256, img.SHA512, img.Size)
	if err != nil {
		return fail(err)
	}
	fmt.Fprintf(out, "pull: %s verified\n", sum)
	work, err := os.MkdirTemp(o.tmp, "omloader-cloud.")
	if err != nil {
		return fail(err)
	}
	defer os.RemoveAll(work)
	disk := blob
	if img.Compression == "xz" {
		disk = filepath.Join(work, "disk.img")
		fmt.Fprintln(out, "import: decompressing the image (xz)")
		cmd := exec.CommandContext(ctx, "xz", "-dc", blob)
		f, err := os.Create(disk)
		if err != nil {
			return fail(err)
		}
		cmd.Stdout, cmd.Stderr = f, errw
		err = cmd.Run()
		f.Close()
		if err != nil {
			return fail(fmt.Errorf("xz -d: %w", err))
		}
	}
	dir, err := imgimport.Import(imgimport.Options{Kind: "vm-disk", Path: disk, Name: o.name, Out: resolveImagesRoot(c, o.root), TmpDir: o.tmp,
		Runner: &boot.ExecRunner{}, Warn: errw, Force: o.force})
	if err != nil {
		return fail(err)
	}
	fmt.Fprintln(out, "imported:", dir)
	return 0
}
