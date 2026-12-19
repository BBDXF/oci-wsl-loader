package cloudimg

import (
	"context"
	"fmt"
	"regexp"
)

const archBase = "https://geo.mirror.pkgbuild.com/images/latest"

// archImage is the rolling cloud image file name.
const archImage = "Arch-Linux-x86_64-cloudimg.qcow2"

// archDatedRe matches the dated build file name to recover the build version.
var archDatedRe = regexp.MustCompile(`^Arch-Linux-x86_64-cloudimg-([0-9]+\.[0-9]+)\.qcow2$`)

type archResolver struct{ base string }

// newArch returns a resolver for the Arch Linux cloud image; base "" means
// the official geo mirror's latest-images directory.
func newArch(base string) Resolver {
	if base == "" {
		base = archBase
	}
	return &archResolver{base: base}
}

func (a *archResolver) Distro() string { return "arch" }

func (a *archResolver) List(ctx context.Context, get Getter) ([]Image, error) {
	body, err := get(ctx, a.base+"/")
	if err != nil {
		return nil, fmt.Errorf("cloudimg: arch: fetch index: %w", err)
	}
	files := extractHTMLLinks(body)
	if !containsString(files, archImage) {
		return nil, fmt.Errorf("cloudimg: arch: %s not listed", archImage)
	}
	sumsBody, err := get(ctx, a.base+"/"+archImage+".SHA256")
	if err != nil {
		return nil, fmt.Errorf("cloudimg: arch: fetch SHA256: %w", err)
	}
	sha256 := parseGNUChecksums(sumsBody)[archImage]
	if sha256 == "" {
		return nil, fmt.Errorf("cloudimg: arch: %s missing from SHA256 file", archImage)
	}
	// The directory also lists the dated build of the same image; use it for
	// Version when present.
	version := ""
	for _, f := range files {
		if m := archDatedRe.FindStringSubmatch(f); m != nil {
			if version == "" || m[1] > version {
				version = m[1]
			}
		}
	}
	return []Image{{
		Distro:  "arch",
		Release: "latest",
		Variant: "cloudimg",
		Arch:    "amd64",
		Version: version,
		URL:     a.base + "/" + archImage,
		SHA256:  sha256,
	}}, nil
}
