// Package cloudimg is a catalog of the official cloud VM images (qcow2) of
// several distributions, discovered at runtime from the distributors' own
// checksum/catalog documents (simplestreams, releases.json, CHECKSUM files,
// SHA512SUMS, directory indexes). The loader can list and pull them as a
// "cloud-images" source.
//
// All HTTP goes through an injected Getter, so the whole package is
// unit-testable offline against fixtures in testdata/.
package cloudimg

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Getter returns the body of an http(s) document. The caller caches it.
type Getter func(ctx context.Context, url string) ([]byte, error)

// Image is one catalogued cloud image.
type Image struct {
	Distro  string // lowercase family: ubuntu, debian, fedora, arch, almalinux, rocky, centos, alpine, freebsd
	Release string // what the user picks: "24.04", "trixie", "44", "latest", "9", "9-stream", "3.22", "14.3" ...
	Variant string // "cloud" normally; e.g. "genericcloud"/"nocloud"/"cloudinit" when a distro has several
	Arch    string // "amd64" (only x86_64/amd64 is needed)
	Version string // build/version string from the file name or document ("" if none)
	URL     string // absolute https URL of the image file (the OFFICIAL host)
	SHA256  string // lowercase hex, 64 chars; "" when the distributor publishes only SHA512
	SHA512  string // lowercase hex, 128 chars; "" when none (at least one of SHA256/SHA512 MUST be set)
	Size    int64  // bytes if the documents state it, else 0
	// Compression is "" or "xz" (e.g. FreeBSD ships .qcow2.xz): the
	// downloaded file must be decompressed to get the qcow2.
	Compression string
}

// Resolver lists the images of one distribution.
type Resolver interface {
	Distro() string
	List(ctx context.Context, get Getter) ([]Image, error)
}

// Resolvers returns all nine resolvers, in catalog order:
// ubuntu, debian, fedora, arch, almalinux, rocky, centos, alpine, freebsd.
func Resolvers() []Resolver {
	return []Resolver{
		newUbuntu(ubuntuBase),
		newDebian(debianBase),
		newFedora(fedoraBase),
		newArch(archBase),
		newAlmaLinux(almalinuxBase),
		newRocky(rockyBase),
		newCentOS(centosBase),
		newAlpine(alpineBase),
		newFreeBSD(freeBSDBase),
	}
}

// ResolverBudget bounds how long a single resolver may take: a distributor
// whose host is unreachable (VPN off, CDN hiccup) then costs only itself — its
// error lands in errs and the other distributions are unaffected, instead of
// every resolver waiting for the dead one in sequence. <= 0 disables it.
var ResolverBudget = 20 * time.Second

// Catalog runs every resolver CONCURRENTLY, each with its own ResolverBudget,
// and returns the images sorted by distro (alphabetically) and then newest
// release first. A failing or timing-out resolver does not hide the others:
// its error lands in errs[distro]. Images without a usable SHA256 or SHA512
// are dropped.
func Catalog(ctx context.Context, get Getter) (images []Image, errs map[string]error) {
	rs := Resolvers()
	type result struct {
		imgs []Image
		err  error
	}
	results := make([]result, len(rs))
	var wg sync.WaitGroup
	for i, r := range rs {
		wg.Add(1)
		go func(i int, r Resolver) {
			defer wg.Done()
			rctx := ctx
			if ResolverBudget > 0 {
				var cancel context.CancelFunc
				rctx, cancel = context.WithTimeout(ctx, ResolverBudget)
				defer cancel()
			}
			imgs, err := r.List(rctx, get)
			if err != nil && ResolverBudget > 0 && errors.Is(err, context.DeadlineExceeded) {
				err = fmt.Errorf("no answer within %s", ResolverBudget)
			}
			results[i] = result{imgs, err}
		}(i, r)
	}
	wg.Wait()
	errs = map[string]error{}
	for i, r := range rs {
		if results[i].err != nil {
			errs[r.Distro()] = results[i].err
			continue
		}
		for _, im := range results[i].imgs {
			im = normalizeImage(im)
			if im.SHA256 == "" && im.SHA512 == "" {
				continue // distributor published neither: drop it
			}
			images = append(images, im)
		}
	}
	sort.SliceStable(images, func(i, j int) bool {
		a, b := images[i], images[j]
		if a.Distro != b.Distro {
			return a.Distro < b.Distro
		}
		if c := cmpRelease(a.Release, b.Release); c != 0 {
			return c > 0 // newest release first
		}
		if a.Version != b.Version {
			return a.Version > b.Version
		}
		return a.URL < b.URL
	})
	return images, errs
}

// Find returns the image for distro+release, matched case-insensitively.
func Find(images []Image, distro, release string) (Image, bool) {
	d := strings.ToLower(strings.TrimSpace(distro))
	r := strings.ToLower(strings.TrimSpace(release))
	for _, im := range images {
		if strings.ToLower(im.Distro) == d && strings.ToLower(im.Release) == r {
			return im, true
		}
	}
	return Image{}, false
}

// normalizeImage lowercases/trims fields and validates the checksums; an
// invalid hex string is treated as "not published".
func normalizeImage(im Image) Image {
	im.Distro = strings.ToLower(strings.TrimSpace(im.Distro))
	im.Release = strings.TrimSpace(im.Release)
	im.URL = strings.TrimSpace(im.URL)
	im.SHA256 = validHex(im.SHA256, 64)
	im.SHA512 = validHex(im.SHA512, 128)
	return im
}

func validHex(s string, n int) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if len(s) != n {
		return ""
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return ""
		}
	}
	return s
}

// joinURL joins a base URL and a path with exactly one slash.
func joinURL(base, path string) string {
	return strings.TrimRight(base, "/") + "/" + strings.TrimLeft(path, "/")
}

// codenameRank maps Debian codenames to their release numbers so that
// releases can be ordered across naming schemes.
var codenameRank = map[string]int{
	"stretch":  9,
	"buster":   10,
	"bullseye": 11,
	"bookworm": 12,
	"trixie":   13,
	"forky":    14,
	"sid":      15,
}

// releaseKey turns a release string into a comparable numeric tuple.
// Numeric releases ("24.04", "44", "14.5", "9-stream") compare by their
// numbers; known Debian codenames by their release number; anything unknown
// ("latest") sorts before all numbered releases.
func releaseKey(rel string) []int {
	s := strings.ToLower(strings.TrimSpace(rel))
	s = strings.TrimSuffix(s, "-stream")
	if s == "" || s == "latest" {
		return []int{0}
	}
	if r, ok := codenameRank[s]; ok {
		return []int{1, r}
	}
	key := []int{1}
	for _, p := range strings.Split(s, ".") {
		n, err := strconv.Atoi(strings.TrimSpace(p))
		if err != nil || n < 0 {
			return []int{1} // not numeric after all
		}
		key = append(key, n)
	}
	return key
}

// cmpRelease compares two release strings; negative means a is older.
func cmpRelease(a, b string) int {
	ka, kb := releaseKey(a), releaseKey(b)
	for i := 0; i < len(ka) || i < len(kb); i++ {
		var va, vb int
		if i < len(ka) {
			va = ka[i]
		}
		if i < len(kb) {
			vb = kb[i]
		}
		if va != vb {
			if va < vb {
				return -1
			}
			return 1
		}
	}
	return 0
}
