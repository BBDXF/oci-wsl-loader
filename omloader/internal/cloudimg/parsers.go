package cloudimg

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// ---------------------------------------------------------------- simplestreams (Ubuntu)

type ssItem struct {
	Ftype  string `json:"ftype"`
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

type ssVersion struct {
	Items map[string]ssItem `json:"items"`
}

type ssProduct struct {
	Arch     string               `json:"arch"`
	Versions map[string]ssVersion `json:"versions"`
}

type ssDoc struct {
	Products map[string]ssProduct `json:"products"`
}

// parseSimplestreams parses the Ubuntu cloud-images simplestreams document
// (com.ubuntu.cloud:released:download.json).
func parseSimplestreams(data []byte) (ssDoc, error) {
	var d ssDoc
	if err := json.Unmarshal(data, &d); err != nil {
		return d, fmt.Errorf("cloudimg: simplestreams: %w", err)
	}
	if len(d.Products) == 0 {
		return d, errors.New("cloudimg: simplestreams: no products")
	}
	return d, nil
}

// ---------------------------------------------------------------- Fedora releases.json

type fedoraRelease struct {
	Version    string `json:"version"`
	Arch       string `json:"arch"`
	Link       string `json:"link"`
	Variant    string `json:"variant"`
	Subvariant string `json:"subvariant"`
	SHA256     string `json:"sha256"`
	Size       string `json:"size"` // JSON string, e.g. "583335936"
}

// parseFedoraReleases parses fedoraproject.org/releases.json (a JSON array).
func parseFedoraReleases(data []byte) ([]fedoraRelease, error) {
	var out []fedoraRelease
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, fmt.Errorf("cloudimg: releases.json: %w", err)
	}
	if len(out) == 0 {
		return nil, errors.New("cloudimg: releases.json: empty")
	}
	return out, nil
}

// ---------------------------------------------------------------- BSD-style CHECKSUM files

// bsdSum holds the checksums and (comment-stated) size of one file.
type bsdSum struct {
	SHA256 string
	SHA512 string
	Size   int64
}

var (
	// "SHA256 (name) = hex" / "SHA512 (name) = hex"
	bsdSumRe = regexp.MustCompile(`(?m)^SHA(256|512) \(([^)]+)\) = ([0-9a-fA-F]+)[ \t]*$`)
	// "# name: 123456 bytes" size comments (Rocky/CentOS CHECKSUM)
	bsdSizeRe = regexp.MustCompile(`(?m)^#[ \t]+(.+): ([0-9]+) bytes[ \t]*$`)
)

// parseBSDChecksums parses BSD-style checksum files ("SHA256 (file) = hex"),
// picking up sizes from "# file: N bytes" comment lines.
func parseBSDChecksums(data []byte) map[string]bsdSum {
	out := map[string]bsdSum{}
	for _, m := range bsdSizeRe.FindAllSubmatch(data, -1) {
		name := strings.TrimSpace(string(m[1]))
		n, err := strconv.ParseInt(string(m[2]), 10, 64)
		if err != nil {
			continue
		}
		e := out[name]
		e.Size = n
		out[name] = e
	}
	for _, m := range bsdSumRe.FindAllSubmatch(data, -1) {
		kind, name := string(m[1]), strings.TrimSpace(string(m[2]))
		hex := strings.ToLower(string(m[3]))
		e := out[name]
		if kind == "256" {
			e.SHA256 = hex
		} else {
			e.SHA512 = hex
		}
		out[name] = e
	}
	return out
}

// ---------------------------------------------------------------- GNU sums files

// gnuSumRe matches "hex  name" lines (two or more spaces); a trailing " *"
// binary-mode marker is tolerated.
var gnuSumRe = regexp.MustCompile(`(?m)^([0-9a-fA-F]{64,128})[ \t]+(.+?)[ \t]*$`)

// parseGNUChecksums parses GNU-style sums files ("hex  name"), returning
// name -> lowercase hex.
func parseGNUChecksums(data []byte) map[string]string {
	out := map[string]string{}
	for _, m := range gnuSumRe.FindAllSubmatch(data, -1) {
		name := strings.TrimSpace(string(m[2]))
		name = strings.TrimSuffix(name, " *")
		name = strings.TrimSuffix(name, "*")
		out[name] = strings.ToLower(string(m[1]))
	}
	return out
}

// ---------------------------------------------------------------- HTML directory indexes

var hrefRe = regexp.MustCompile(`(?i)href\s*=\s*"([^"]*)"`)

// extractHTMLLinks returns the href values of an HTML directory index,
// deduplicated, in document order.
func extractHTMLLinks(data []byte) []string {
	seen := map[string]bool{}
	var out []string
	for _, m := range hrefRe.FindAllSubmatch(data, -1) {
		h := strings.TrimSpace(string(m[1]))
		if h == "" || seen[h] {
			continue
		}
		seen[h] = true
		out = append(out, h)
	}
	return out
}

// ---------------------------------------------------------------- single-hex sidecar files

// parseChecksumBlob parses a sidecar file that contains only a checksum hex
// (e.g. Alpine's .sha512 files, optionally with a file name after it).
func parseChecksumBlob(data []byte) (sha256, sha512 string, err error) {
	s := strings.TrimSpace(string(data))
	if i := strings.IndexAny(s, " \t"); i >= 0 {
		s = s[:i]
	}
	s = strings.ToLower(s)
	if !isHex(s) {
		return "", "", fmt.Errorf("cloudimg: checksum blob: not hex (%d chars)", len(s))
	}
	switch len(s) {
	case 64:
		return s, "", nil
	case 128:
		return "", s, nil
	}
	return "", "", fmt.Errorf("cloudimg: checksum blob: bad length %d", len(s))
}

func isHex(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// containsString reports whether list contains s.
func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
