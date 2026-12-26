// Instance keys, shared by oci-wsl-loader and oci-metal-loader: one BASE image
// (read-only) spawns several INSTANCES, each with its own snapshot tree, data
// volumes and hostname. This file is copied verbatim between the two repos
// (package snapmgr) — change it in both, keep the tests identical. The
// contract is documented in /tmp/opencode/parity-api.md.
//
// Key format: <image>-<suffix>
//
//	suffix ""    the default instance: the key IS the image name (zero migration)
//	suffix "N"   a number >= 1: auto-allocated (lowest free)
//	suffix NAME  a custom name: [A-Za-z0-9]{1,24} — no '-', '_' or '.'
//
// Image names may contain '-' (e.g. ubuntu-24-04), so a key is resolved by
// SplitKey: an exact match with an existing base image wins (that image's
// default instance); otherwise the key splits at its LAST '-'.
package snapmgr

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// MaxSuffixLen is the maximum length of a custom instance name.
const MaxSuffixLen = 24

var suffixRe = regexp.MustCompile(`^[A-Za-z0-9]{1,24}$`)

// Key returns the snapshot key of an instance: the image itself for the
// default instance (suffix ""), <image>-<suffix> otherwise.
func Key(image, suffix string) string {
	if suffix == "" {
		return image
	}
	return image + "-" + suffix
}

// ValidSuffix reports whether suffix is a valid instance suffix: "" (default
// instance), a number, or a custom name of letters and digits (max
// MaxSuffixLen characters).
func ValidSuffix(suffix string) bool { return suffix == "" || suffixRe.MatchString(suffix) }

// CheckSuffix validates one instance suffix (used by CheckInstance first).
func CheckSuffix(suffix string) error {
	if ValidSuffix(suffix) {
		return nil
	}
	if len(suffix) > MaxSuffixLen {
		return fmt.Errorf("instance name %q is too long (max %d characters)", suffix, MaxSuffixLen)
	}
	return fmt.Errorf("invalid instance name %q: letters and digits only (no '-', '_' or '@')", suffix)
}

// NextSuffix returns the lowest free suffix: "" while the default instance is
// free, else the lowest free number "1", "2", ... (used maps taken suffixes).
func NextSuffix(used map[string]bool) string {
	if !used[""] {
		return ""
	}
	for n := 1; ; n++ {
		if s := strconv.Itoa(n); !used[s] {
			return s
		}
	}
}

// SplitKey resolves a snapshot key back into (image, suffix). An exact match
// with an existing base image wins — that is the image's default instance
// (suffix ""); otherwise the key splits at its LAST '-': the prefix must be an
// existing base image and the suffix must be valid. isImage reports base image
// names. ok is false for a key that belongs to no image (an orphan).
func SplitKey(key string, isImage func(string) bool) (image, suffix string, ok bool) {
	if isImage(key) {
		return key, "", true
	}
	if i := strings.LastIndexByte(key, '-'); i > 0 {
		if pre, sfx := key[:i], key[i+1:]; sfx != "" && isImage(pre) && ValidSuffix(sfx) {
			return pre, sfx, true
		}
	}
	return "", "", false
}

// CheckInstance validates creating instance `suffix` of `image`: the suffix
// must be valid, its key must not be the name of an existing base image (its
// snapshot tree would collide), and — when taken is not nil — the instance
// must not exist yet. isImage reports base image names, taken reports existing
// instance keys; either may be nil to skip that check.
func CheckInstance(image, suffix string, isImage func(string) bool, taken func(key string) bool) error {
	if err := CheckSuffix(suffix); err != nil {
		return err
	}
	key := Key(image, suffix)
	if suffix != "" && isImage != nil && isImage(key) {
		return fmt.Errorf("instance key %q is the name of the base image %q: choose another instance name", key, key)
	}
	if taken != nil && taken(key) {
		return fmt.Errorf("instance %q already exists", key)
	}
	return nil
}

// CheckImageName is the import-side check: an image name that is also an
// existing instance key "<image>-<suffix>" would make that key ambiguous
// (SplitKey's exact match would hide it from the listing side). resolve
// resolves a key like SplitKey does (exact match first).
func CheckImageName(name string, resolve func(key string) (image, suffix string, ok bool)) error {
	if img, sfx, ok := resolve(name); ok && img != name {
		return fmt.Errorf("image name %q collides with instance key %q: image and instance names share one key space, rename one of them", name, Key(img, sfx))
	}
	return nil
}

// FlatName is the default name of a flattened image: <key>-flat-<label>.
func FlatName(key, label string) string { return key + "-flat-" + label }
