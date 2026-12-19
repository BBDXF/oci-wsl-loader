package cloudimg

import (
	"context"
	"fmt"
	"regexp"
	"strings"
)

const debianBase = "https://cloud.debian.org/images/cloud"

// debianCodenameRe matches codename directories (bookworm, trixie, ...);
// "bookworm-backports", "OpenStack" etc. do not.
var debianCodenameRe = regexp.MustCompile(`^[a-z]+$`)

// debianFileRe matches the plain-VM cloud-init image for amd64:
// "debian-13-genericcloud-amd64.qcow2".
var debianFileRe = regexp.MustCompile(`^debian-[0-9]+-genericcloud-amd64\.qcow2$`)

// debianSkip lists codename directories that are never stable releases.
var debianSkip = map[string]bool{"sid": true, "ci": true}

type debianResolver struct{ base string }

// newDebian returns a resolver for Debian cloud images; base "" means the
// official host.
func newDebian(base string) Resolver {
	if base == "" {
		base = debianBase
	}
	return &debianResolver{base: base}
}

func (d *debianResolver) Distro() string { return "debian" }

func (d *debianResolver) List(ctx context.Context, get Getter) ([]Image, error) {
	idx, err := get(ctx, d.base+"/")
	if err != nil {
		return nil, fmt.Errorf("cloudimg: debian: fetch index: %w", err)
	}
	var lastErr error
	var images []Image
	for _, href := range extractHTMLLinks(idx) {
		codename := strings.TrimSuffix(href, "/")
		if !debianCodenameRe.MatchString(codename) || debianSkip[codename] {
			continue
		}
		img, err := d.one(ctx, get, codename)
		if err != nil {
			lastErr = err
			continue // a codename without images is not fatal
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

// one resolves <codename>/latest/ and returns its genericcloud amd64 image.
func (d *debianResolver) one(ctx context.Context, get Getter, codename string) (*Image, error) {
	dir := d.base + "/" + codename + "/latest/"
	list, err := get(ctx, dir)
	if err != nil {
		return nil, fmt.Errorf("cloudimg: debian: %s: fetch latest dir: %w", codename, err)
	}
	var file string
	for _, name := range extractHTMLLinks(list) {
		if debianFileRe.MatchString(name) {
			file = name
			break
		}
	}
	if file == "" {
		return nil, nil // codename exists but publishes no genericcloud image
	}
	sums, err := get(ctx, dir+"SHA512SUMS")
	if err != nil {
		return nil, fmt.Errorf("cloudimg: debian: %s: fetch SHA512SUMS: %w", codename, err)
	}
	sha512 := parseGNUChecksums(sums)[file]
	if sha512 == "" {
		return nil, fmt.Errorf("cloudimg: debian: %s: %s missing from SHA512SUMS", codename, file)
	}
	return &Image{
		Distro:  "debian",
		Release: codename,
		Variant: "genericcloud",
		Arch:    "amd64",
		URL:     dir + file,
		SHA512:  sha512, // Debian publishes SHA512SUMS only
	}, nil
}
