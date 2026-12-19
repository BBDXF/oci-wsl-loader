package cloudimg

import (
	"context"
	"fmt"
	"regexp"
)

const rockyBase = "https://dl.rockylinux.org/pub/rocky"

// rockyReleases are the major releases with cloud images.
var rockyReleases = []string{"8", "9", "10"}

// rockyDatedRe matches Rocky-9-GenericCloud-Base-9.9-20261112.0.x86_64.qcow2
var rockyDatedRe = regexp.MustCompile(`^Rocky-[0-9]+-GenericCloud-Base-(\S+)\.x86_64\.qcow2$`)

type rockyResolver struct {
	base     string
	releases []string
}

// newRocky returns a resolver for Rocky Linux cloud images; base "" means the
// official download host.
func newRocky(base string) Resolver {
	if base == "" {
		base = rockyBase
	}
	return &rockyResolver{base: base, releases: rockyReleases}
}

func (r *rockyResolver) Distro() string { return "rocky" }

func (r *rockyResolver) List(ctx context.Context, get Getter) ([]Image, error) {
	var lastErr error
	var images []Image
	for _, rel := range r.releases {
		img, err := r.one(ctx, get, rel)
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

func (r *rockyResolver) one(ctx context.Context, get Getter, rel string) (*Image, error) {
	dir := r.base + "/" + rel + "/images/x86_64/"
	list, err := get(ctx, dir)
	if err != nil {
		return nil, fmt.Errorf("cloudimg: rocky: %s: fetch index: %w", rel, err)
	}
	target := "Rocky-" + rel + "-GenericCloud-Base.latest.x86_64.qcow2"
	sumsBody, err := get(ctx, dir+"CHECKSUM")
	if err != nil {
		return nil, fmt.Errorf("cloudimg: rocky: %s: fetch CHECKSUM: %w", rel, err)
	}
	checksums := parseBSDChecksums(sumsBody)
	e, ok := checksums[target]
	if !ok || e.SHA256 == "" {
		return nil, nil // no GenericCloud latest for this release
	}
	// Recover the dated build behind "latest" by matching the checksum.
	version := ""
	for _, f := range extractHTMLLinks(list) {
		m := rockyDatedRe.FindStringSubmatch(f)
		if m == nil || m[1] == "latest" {
			continue
		}
		if s, ok := checksums[f]; ok && s.SHA256 == e.SHA256 {
			version = m[1]
			break
		}
	}
	return &Image{
		Distro:  "rocky",
		Release: rel,
		Variant: "genericcloud",
		Arch:    "amd64",
		Version: version,
		URL:     dir + target,
		SHA256:  e.SHA256,
		Size:    e.Size,
	}, nil
}
