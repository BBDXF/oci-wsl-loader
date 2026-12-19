package cloudimg

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

const fedoraBase = "https://fedoraproject.org"

// fedoraReleasesPath is releases.json under the base URL.
const fedoraReleasesPath = "/releases.json"

// fedoraBuildRe extracts the build string ("44-1.7") from a cloud image file
// name like Fedora-Cloud-Base-Generic-44-1.7.x86_64.qcow2.
var fedoraBuildRe = regexp.MustCompile(`^Fedora-Cloud-Base-[A-Za-z]+-([0-9]+(?:[.-][0-9]+)*)\.x86_64\.qcow2$`)

type fedoraResolver struct{ base string }

// newFedora returns a resolver for Fedora cloud images; base "" means the
// official host.
func newFedora(base string) Resolver {
	if base == "" {
		base = fedoraBase
	}
	return &fedoraResolver{base: base}
}

func (f *fedoraResolver) Distro() string { return "fedora" }

func (f *fedoraResolver) List(ctx context.Context, get Getter) ([]Image, error) {
	body, err := get(ctx, f.base+fedoraReleasesPath)
	if err != nil {
		return nil, fmt.Errorf("cloudimg: fedora: fetch releases.json: %w", err)
	}
	entries, err := parseFedoraReleases(body)
	if err != nil {
		return nil, fmt.Errorf("cloudimg: fedora: %w", err)
	}
	// One image per version: prefer the classic "Fedora-Cloud-Base-Generic"
	// over other Cloud variants (UEFI-UKI, ...); skip Beta/RC releases.
	byVersion := map[string]fedoraRelease{}
	for _, e := range entries {
		if e.Variant != "Cloud" || e.Arch != "x86_64" {
			continue
		}
		if !strings.HasSuffix(e.Link, ".qcow2") {
			continue
		}
		fields := strings.Fields(e.Version)
		if len(fields) == 0 {
			continue
		}
		ver := fields[0]
		if fedoraIsPreRelease(e.Version) {
			continue
		}
		prev, ok := byVersion[ver]
		if !ok || (strings.Contains(e.Link, "Cloud-Base-Generic-") && !strings.Contains(prev.Link, "Cloud-Base-Generic-")) {
			byVersion[ver] = e
		}
	}
	var images []Image
	for ver, e := range byVersion {
		size, _ := strconv.ParseInt(strings.TrimSpace(e.Size), 10, 64)
		version := ""
		if m := fedoraBuildRe.FindStringSubmatch(baseName(e.Link)); m != nil {
			version = m[1]
		}
		images = append(images, Image{
			Distro:  "fedora",
			Release: ver,
			Variant: "cloud",
			Arch:    "amd64",
			Version: version,
			URL:     e.Link,
			SHA256:  strings.ToLower(e.SHA256),
			Size:    size,
		})
	}
	sort.SliceStable(images, func(i, j int) bool {
		return cmpRelease(images[i].Release, images[j].Release) > 0
	})
	return images, nil
}

// fedoraIsPreRelease reports whether a version string like "45 Beta" or
// "44 RC1" marks a non-final release.
func fedoraIsPreRelease(version string) bool {
	for _, f := range strings.Fields(version) {
		l := strings.ToLower(f)
		if l == "beta" || l == "rc" || l == "alpha" || strings.HasPrefix(l, "rc") {
			return true
		}
	}
	return false
}

// baseName returns the last path element of a URL.
func baseName(url string) string {
	if i := strings.LastIndexByte(url, '/'); i >= 0 {
		return url[i+1:]
	}
	return url
}
