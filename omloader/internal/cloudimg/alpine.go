package cloudimg

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

const alpineBase = "https://dl-cdn.alpinelinux.org/alpine"

// alpineBranches are the recent stable release branches with cloud images.
var alpineBranches = []string{"v3.22", "v3.23", "v3.24", "v3.25"}

// alpineFileRe matches the x86_64 cloud-init qcow2 (UEFI variant, with or
// without the legacy "uefi-" token):
//
//	alpine-3.22.8-x86_64-uefi-cloudinit-r0.qcow2   (<= 3.23)
//	alpine-3.25.1-x86_64-cloudinit-r0.qcow2        (>= 3.24)
//
// Prefixed provider images (generic_/nocloud_/oci_/aws_) and "metal"/"tiny"/
// "bios" variants do not match.
var alpineFileRe = regexp.MustCompile(`^alpine-([0-9]+)\.([0-9]+)\.([0-9]+)-x86_64-(?:uefi-)?cloudinit-r([0-9]+)\.qcow2$`)

type alpineResolver struct {
	base     string
	branches []string
}

// newAlpine returns a resolver for Alpine cloud images; base "" means the
// official CDN.
func newAlpine(base string) Resolver {
	if base == "" {
		base = alpineBase
	}
	return &alpineResolver{base: base, branches: alpineBranches}
}

func (a *alpineResolver) Distro() string { return "alpine" }

func (a *alpineResolver) List(ctx context.Context, get Getter) ([]Image, error) {
	var lastErr error
	var images []Image
	for _, branch := range a.branches {
		img, err := a.one(ctx, get, branch)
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
	return images, nil
}

func (a *alpineResolver) one(ctx context.Context, get Getter, branch string) (*Image, error) {
	dir := a.base + "/" + branch + "/releases/cloud/"
	list, err := get(ctx, dir)
	if err != nil {
		return nil, fmt.Errorf("cloudimg: alpine: %s: fetch index: %w", branch, err)
	}
	files := extractHTMLLinks(list)
	available := make(map[string]bool, len(files))
	for _, f := range files {
		available[f] = true
	}

	// Newest x86_64 cloud-init image of the branch.
	bestFile, bestRev := "", ""
	bestVer := [3]int{}
	for _, f := range files {
		m := alpineFileRe.FindStringSubmatch(f)
		if m == nil {
			continue
		}
		var v [3]int
		for i := range v {
			v[i], _ = strconv.Atoi(m[i+1])
		}
		if bestFile == "" || compareAlpineVer(v, bestVer) > 0 ||
			(compareAlpineVer(v, bestVer) == 0 && greaterInt(m[4], bestRev)) {
			bestFile, bestVer, bestRev = f, v, m[4]
		}
	}
	if bestFile == "" {
		return nil, nil // branch publishes no x86_64 cloud-init image
	}

	// Sidecar checksum: .sha512 preferred, .sha256 as fallback.
	sidecar := ""
	for _, ext := range []string{".sha512", ".sha256"} {
		if available[bestFile+ext] {
			sidecar = bestFile + ext
			break
		}
	}
	if sidecar == "" {
		return nil, fmt.Errorf("cloudimg: alpine: %s: no checksum sidecar", bestFile)
	}
	blob, err := get(ctx, dir+sidecar)
	if err != nil {
		return nil, fmt.Errorf("cloudimg: alpine: fetch %s: %w", sidecar, err)
	}
	sha256, sha512, err := parseChecksumBlob(blob)
	if err != nil {
		return nil, fmt.Errorf("cloudimg: alpine: %s: %w", sidecar, err)
	}

	rel := strings.TrimPrefix(branch, "v") // "3.22"
	version := fmt.Sprintf("%d.%d.%d", bestVer[0], bestVer[1], bestVer[2])
	return &Image{
		Distro:  "alpine",
		Release: rel,
		Variant: "cloudinit",
		Arch:    "amd64",
		Version: version,
		URL:     dir + bestFile,
		SHA256:  sha256,
		SHA512:  sha512,
	}, nil
}

// compareAlpineVer compares two [3]int version tuples.
func compareAlpineVer(a, b [3]int) int {
	for i := range a {
		if a[i] != b[i] {
			if a[i] < b[i] {
				return -1
			}
			return 1
		}
	}
	return 0
}

// greaterInt compares two decimal strings numerically.
func greaterInt(a, b string) bool {
	x, err1 := strconv.Atoi(a)
	y, err2 := strconv.Atoi(b)
	if err1 != nil || err2 != nil {
		return a > b
	}
	return x > y
}
