package cloudimg

import (
	"context"
	"fmt"
	"regexp"
)

const centosBase = "https://cloud.centos.org/centos"

// centosStreams are the Stream releases with cloud images.
var centosStreams = []string{"9", "10"}

// centosDatedRe matches CentOS-Stream-GenericCloud-9-20261215.0.x86_64.qcow2
var centosDatedRe = regexp.MustCompile(`^CentOS-Stream-GenericCloud-[0-9]+-(\S+)\.x86_64\.qcow2$`)

type centosResolver struct {
	base    string
	streams []string
}

// newCentOS returns a resolver for CentOS Stream cloud images; base "" means
// the official cloud.centos.org host.
func newCentOS(base string) Resolver {
	if base == "" {
		base = centosBase
	}
	return &centosResolver{base: base, streams: centosStreams}
}

func (c *centosResolver) Distro() string { return "centos" }

func (c *centosResolver) List(ctx context.Context, get Getter) ([]Image, error) {
	var lastErr error
	var images []Image
	for _, stream := range c.streams {
		img, err := c.one(ctx, get, stream)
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

func (c *centosResolver) one(ctx context.Context, get Getter, stream string) (*Image, error) {
	dir := c.base + "/" + stream + "-stream/x86_64/images/"
	list, err := get(ctx, dir)
	if err != nil {
		return nil, fmt.Errorf("cloudimg: centos: %s-stream: fetch index: %w", stream, err)
	}
	target := "CentOS-Stream-GenericCloud-" + stream + "-latest.x86_64.qcow2"
	sumsBody, err := get(ctx, dir+"CHECKSUM")
	if err != nil {
		return nil, fmt.Errorf("cloudimg: centos: %s-stream: fetch CHECKSUM: %w", stream, err)
	}
	checksums := parseBSDChecksums(sumsBody)
	e, ok := checksums[target]
	if !ok || e.SHA256 == "" {
		return nil, nil // no GenericCloud latest for this stream
	}
	// Recover the dated build behind "latest" by matching the checksum.
	version := ""
	for _, f := range extractHTMLLinks(list) {
		m := centosDatedRe.FindStringSubmatch(f)
		if m == nil || m[1] == "latest" {
			continue
		}
		if s, ok := checksums[f]; ok && s.SHA256 == e.SHA256 {
			version = m[1]
			break
		}
	}
	return &Image{
		Distro:  "centos",
		Release: stream + "-stream",
		Variant: "genericcloud",
		Arch:    "amd64",
		Version: version,
		URL:     dir + target,
		SHA256:  e.SHA256,
		Size:    e.Size,
	}, nil
}
