package cloudimg

import (
	"context"
	"fmt"
	"regexp"
	"sort"
)

const freeBSDBase = "https://download.freebsd.org/releases/VM-IMAGES"

// freebsdVersionRe matches the release directories ("14.5-RELEASE/").
var freebsdVersionRe = regexp.MustCompile(`^([0-9]+\.[0-9]+)-RELEASE/$`)

type freebsdResolver struct{ base string }

// newFreeBSD returns a resolver for FreeBSD VM images; base "" means the
// official download host.
func newFreeBSD(base string) Resolver {
	if base == "" {
		base = freeBSDBase
	}
	return &freebsdResolver{base: base}
}

func (f *freebsdResolver) Distro() string { return "freebsd" }

func (f *freebsdResolver) List(ctx context.Context, get Getter) ([]Image, error) {
	idx, err := get(ctx, f.base+"/")
	if err != nil {
		return nil, fmt.Errorf("cloudimg: freebsd: fetch index: %w", err)
	}
	var versions []string
	seen := map[string]bool{}
	for _, href := range extractHTMLLinks(idx) {
		if m := freebsdVersionRe.FindStringSubmatch(href); m != nil && !seen[m[1]] {
			seen[m[1]] = true
			versions = append(versions, m[1])
		}
	}
	sort.Slice(versions, func(i, j int) bool {
		return cmpRelease(versions[i], versions[j]) < 0
	})

	var lastErr error
	var images []Image
	for _, ver := range versions {
		img, err := f.one(ctx, get, ver)
		if err != nil {
			lastErr = err
			continue
		}
		if img != nil {
			images = append(images, *img)
		}
	}
	if len(images) == 0 && lastErr != nil {
		return nil, lastErr
	}
	// Newest release first.
	sort.SliceStable(images, func(i, j int) bool {
		return cmpRelease(images[i].Release, images[j].Release) > 0
	})
	return images, nil
}

func (f *freebsdResolver) one(ctx context.Context, get Getter, ver string) (*Image, error) {
	dir := f.base + "/" + ver + "-RELEASE/amd64/Latest/"
	list, err := get(ctx, dir)
	if err != nil {
		return nil, fmt.Errorf("cloudimg: freebsd: %s: fetch Latest dir: %w", ver, err)
	}
	files := extractHTMLLinks(list)
	// The plain amd64 image is the reference; 15.x dropped it in favour of
	// the ufs/zfs split, then added the BASIC-CLOUDINIT variants.
	file := ""
	for _, cand := range []string{
		"FreeBSD-" + ver + "-RELEASE-amd64.qcow2.xz",
		"FreeBSD-" + ver + "-RELEASE-amd64-ufs.qcow2.xz",
		"FreeBSD-" + ver + "-RELEASE-amd64-BASIC-CLOUDINIT-ufs.qcow2.xz",
	} {
		if containsString(files, cand) {
			file = cand
			break
		}
	}
	if file == "" {
		return nil, nil // no qcow2 for this release
	}
	sumsBody, err := get(ctx, dir+"CHECKSUM.SHA256")
	if err != nil {
		return nil, fmt.Errorf("cloudimg: freebsd: %s: fetch CHECKSUM.SHA256: %w", ver, err)
	}
	e, ok := parseBSDChecksums(sumsBody)[file]
	if !ok || e.SHA256 == "" {
		return nil, fmt.Errorf("cloudimg: freebsd: %s: %s missing from CHECKSUM.SHA256", ver, file)
	}
	return &Image{
		Distro:  "freebsd",
		Release: ver,
		Variant: "cloud",
		Arch:    "amd64",
		Version: ver + "-RELEASE",
		URL:     dir + file,
		SHA256:  e.SHA256, // checksum of the compressed file as downloaded
		// FreeBSD's CHECKSUM.SHA256 states no sizes.
		Compression: "xz",
	}, nil
}
