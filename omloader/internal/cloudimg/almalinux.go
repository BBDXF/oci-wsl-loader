package cloudimg

import (
	"context"
	"fmt"
	"regexp"
)

const almalinuxBase = "https://repo.almalinux.org/almalinux"

// almalinuxReleases are the major releases with cloud images.
var almalinuxReleases = []string{"8", "9", "10"}

// almalinuxDatedRe matches the dated GenericCloud image (not ext4, not
// OpenNebula, not "latest"): AlmaLinux-9-GenericCloud-9.9-20261130.x86_64.qcow2
// or AlmaLinux-10-GenericCloud-10.3-20261207.0.x86_64.qcow2
var almalinuxDatedRe = regexp.MustCompile(`^AlmaLinux-[0-9]+-GenericCloud-([0-9]+\.[0-9]+)-([0-9]{8}(?:\.[0-9]+)?)\.x86_64\.qcow2$`)

type almalinuxResolver struct {
	base     string
	releases []string
}

// newAlmaLinux returns a resolver for AlmaLinux cloud images; base "" means
// the official repo host.
func newAlmaLinux(base string) Resolver {
	if base == "" {
		base = almalinuxBase
	}
	return &almalinuxResolver{base: base, releases: almalinuxReleases}
}

func (a *almalinuxResolver) Distro() string { return "almalinux" }

func (a *almalinuxResolver) List(ctx context.Context, get Getter) ([]Image, error) {
	var lastErr error
	var images []Image
	for _, rel := range a.releases {
		img, err := a.one(ctx, get, rel)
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

func (a *almalinuxResolver) one(ctx context.Context, get Getter, rel string) (*Image, error) {
	dir := a.base + "/" + rel + "/cloud/x86_64/images/"
	list, err := get(ctx, dir)
	if err != nil {
		return nil, fmt.Errorf("cloudimg: almalinux: %s: fetch index: %w", rel, err)
	}
	sumsBody, err := get(ctx, dir+"CHECKSUM")
	if err != nil {
		return nil, fmt.Errorf("cloudimg: almalinux: %s: fetch CHECKSUM: %w", rel, err)
	}
	checksums := parseGNUChecksums(sumsBody) // AlmaLinux CHECKSUM is GNU style
	files := extractHTMLLinks(list)

	// Prefer the newest dated GenericCloud build; fall back to "latest".
	name, version := "", ""
	for _, f := range files {
		m := almalinuxDatedRe.FindStringSubmatch(f)
		if m == nil {
			continue
		}
		date := m[1] + "-" + m[2]
		if version == "" || date > version {
			if checksums[f] != "" {
				name, version = f, date
			}
		}
	}
	if name == "" {
		cand := "AlmaLinux-" + rel + "-GenericCloud-latest.x86_64.qcow2"
		if checksums[cand] != "" {
			name, version = cand, ""
		}
	}
	if name == "" {
		return nil, nil // no GenericCloud image with a checksum for this release
	}
	return &Image{
		Distro:  "almalinux",
		Release: rel,
		Variant: "genericcloud",
		Arch:    "amd64",
		Version: version,
		URL:     dir + name,
		SHA256:  checksums[name],
		// AlmaLinux's CHECKSUM states no sizes.
	}, nil
}
