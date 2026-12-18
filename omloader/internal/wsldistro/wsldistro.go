// Package wsldistro reads Microsoft's WSL distribution catalog
// (microsoft/WSL distributions/DistributionInfo.json, the list behind
// `wsl --list --online`): every ModernDistributions entry points at a ".wsl"
// rootfs archive (a gzip/xz tar of a plain rootfs) with its sha256.
package wsldistro

import (
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"path"
	"sort"
	"strings"
)

// Doc is the catalog document name below the source base URL.
const Doc = "DistributionInfo.json"

// Distro is one downloadable WSL rootfs.
type Distro struct {
	Family   string // catalog group (Ubuntu, Debian, archlinux, ...)
	Name     string // wsl --install name (Ubuntu-24.04)
	Friendly string // display name (Ubuntu 24.04 LTS)
	Default  bool   // the family's default entry
	Arch     string // amd64 | arm64
	URL      string
	SHA256   string // lowercase hex, 64 chars
}

// File is the archive file name of the download.
func (d Distro) File() string {
	if u, err := url.Parse(d.URL); err == nil {
		return path.Base(u.Path)
	}
	return path.Base(d.URL)
}

type artifact struct {
	URL    string `json:"Url"`
	Sha256 string `json:"Sha256"`
}

type entry struct {
	Name         string    `json:"Name"`
	FriendlyName string    `json:"FriendlyName"`
	Default      bool      `json:"Default"`
	Amd64        *artifact `json:"Amd64Url"`
	Arm64        *artifact `json:"Arm64Url"`
}

// Parse reads the catalog and returns the distros available for arch ("amd64" or
// "arm64"), sorted by family then name. Aliases (an entry that only repeats the
// archive of a named sibling, like "Ubuntu" = "Ubuntu-26.04") are dropped; entries
// without a valid sha256 or URL are skipped.
func Parse(r io.Reader, arch string) ([]Distro, error) {
	var doc struct {
		Modern map[string][]entry `json:"ModernDistributions"`
	}
	if err := json.NewDecoder(r).Decode(&doc); err != nil {
		return nil, fmt.Errorf("WSL distribution catalog: %w", err)
	}
	if len(doc.Modern) == 0 {
		return nil, fmt.Errorf("WSL distribution catalog: no ModernDistributions")
	}
	var out []Distro
	for fam, list := range doc.Modern {
		var got []Distro
		for _, e := range list {
			a := e.Amd64
			if arch == "arm64" {
				a = e.Arm64
			}
			if a == nil || e.Name == "" || !strings.HasPrefix(a.URL, "https://") {
				continue
			}
			sha := strings.ToLower(strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(a.Sha256), "0x"), "0X"))
			if len(sha) != 64 {
				continue
			}
			got = append(got, Distro{Family: fam, Name: e.Name, Friendly: e.FriendlyName, Default: e.Default, Arch: arch, URL: a.URL, SHA256: sha})
		}
		// an alias repeats the archive of another entry whose name is longer (Ubuntu vs Ubuntu-26.04)
		for _, d := range got {
			alias := false
			for _, o := range got {
				if o.Name != d.Name && o.URL == d.URL && len(o.Name) > len(d.Name) && strings.HasPrefix(o.Name, d.Name) {
					alias = true
				}
			}
			if !alias {
				out = append(out, d)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Family != out[j].Family {
			return strings.ToLower(out[i].Family) < strings.ToLower(out[j].Family)
		}
		return out[i].Name > out[j].Name // newest release (higher number) first
	})
	return out, nil
}

// Find looks a distro up by name, case-insensitively.
func Find(ds []Distro, name string) (Distro, bool) {
	for _, d := range ds {
		if strings.EqualFold(d.Name, name) {
			return d, true
		}
	}
	return Distro{}, false
}
