package cloudimg

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
)

const ubuntuBase = "https://cloud-images.ubuntu.com"

// ubuntuStreamsPath is the simplestreams download index under the base URL.
const ubuntuStreamsPath = "/releases/streams/v1/com.ubuntu.cloud:released:download.json"

// ubuntuProductRe matches server product IDs like "com.ubuntu.cloud:server:24.04:amd64".
var ubuntuProductRe = regexp.MustCompile(`^com\.ubuntu\.cloud:server:([0-9]+(?:\.[0-9]+)+):amd64$`)

// ubuntuMinRelease is the oldest Ubuntu release the catalog exposes
// (supported LTS plus everything newer).
var ubuntuMinRelease = [2]int{20, 4}

type ubuntuResolver struct{ base string }

// newUbuntu returns a resolver for Ubuntu cloud images; base "" means the
// official host.
func newUbuntu(base string) Resolver {
	if base == "" {
		base = ubuntuBase
	}
	return &ubuntuResolver{base: base}
}

func (u *ubuntuResolver) Distro() string { return "ubuntu" }

func (u *ubuntuResolver) List(ctx context.Context, get Getter) ([]Image, error) {
	body, err := get(ctx, u.base+ubuntuStreamsPath)
	if err != nil {
		return nil, fmt.Errorf("cloudimg: ubuntu: fetch streams: %w", err)
	}
	doc, err := parseSimplestreams(body)
	if err != nil {
		return nil, fmt.Errorf("cloudimg: ubuntu: %w", err)
	}
	var images []Image
	for pid, prod := range doc.Products {
		m := ubuntuProductRe.FindStringSubmatch(pid)
		if m == nil {
			continue
		}
		rel := m[1]
		if !ubuntuVersionAtLeast(rel, ubuntuMinRelease) {
			continue
		}
		// Latest build of the product: newest version key with a disk1.img.
		bestKey, bestItem := "", ssItem{}
		for _, k := range slices.Sorted(maps.Keys(prod.Versions)) {
			it, ok := prod.Versions[k].Items["disk1.img"]
			if !ok || it.Path == "" || it.SHA256 == "" {
				continue
			}
			if bestKey == "" || k > bestKey {
				bestKey, bestItem = k, it
			}
		}
		if bestKey == "" {
			continue
		}
		images = append(images, Image{
			Distro:  "ubuntu",
			Release: rel,
			Variant: "cloud",
			Arch:    "amd64",
			Version: bestKey,
			URL:     joinURL(u.base, bestItem.Path),
			SHA256:  strings.ToLower(bestItem.SHA256),
			Size:    bestItem.Size,
		})
	}
	sort.SliceStable(images, func(i, j int) bool {
		return cmpRelease(images[i].Release, images[j].Release) > 0
	})
	return images, nil
}

// ubuntuVersionAtLeast reports whether "24.04" >= "20.04"-style.
func ubuntuVersionAtLeast(rel string, min [2]int) bool {
	parts := strings.SplitN(rel, ".", 2)
	if len(parts) != 2 {
		return false
	}
	maj, err1 := strconv.Atoi(parts[0])
	minr, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil {
		return false
	}
	if maj != min[0] {
		return maj > min[0]
	}
	return minr >= min[1]
}
