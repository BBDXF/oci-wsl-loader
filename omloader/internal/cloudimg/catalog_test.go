package cloudimg

import (
	"context"
	"strings"
	"testing"
)

// fullCatalogFiles returns every fixture URL the nine resolvers fetch with
// the real base URLs.
func fullCatalogFiles(t *testing.T) map[string][]byte {
	t.Helper()
	files := map[string][]byte{
		ubuntuBase + ubuntuStreamsPath:                        fixture(t, "ubuntu-download.json"),
		debianBase + "/":                                      fixture(t, "debian-index.html"),
		debianBase + "/buster/latest/":                        fixture(t, "debian-buster-latest.html"),
		debianBase + "/buster/latest/SHA512SUMS":              fixture(t, "debian-buster-SHA512SUMS"),
		debianBase + "/bullseye/latest/":                      fixture(t, "debian-bullseye-latest.html"),
		debianBase + "/bullseye/latest/SHA512SUMS":            fixture(t, "debian-bullseye-SHA512SUMS"),
		debianBase + "/bookworm/latest/":                      fixture(t, "debian-bookworm-latest.html"),
		debianBase + "/bookworm/latest/SHA512SUMS":            fixture(t, "debian-bookworm-SHA512SUMS"),
		debianBase + "/trixie/latest/":                        fixture(t, "debian-trixie-latest.html"),
		debianBase + "/trixie/latest/SHA512SUMS":              fixture(t, "debian-trixie-SHA512SUMS"),
		fedoraBase + fedoraReleasesPath:                       fixture(t, "fedora-releases.json"),
		archBase + "/":                                        fixture(t, "arch-index.html"),
		archBase + "/Arch-Linux-x86_64-cloudimg.qcow2.SHA256": fixture(t, "arch-cloudimg.qcow2.SHA256"),
		almalinuxBase + "/9/cloud/x86_64/images/":             fixture(t, "almalinux-9-index.html"),
		almalinuxBase + "/9/cloud/x86_64/images/CHECKSUM":     fixture(t, "almalinux-9-CHECKSUM"),
		almalinuxBase + "/10/cloud/x86_64/images/":            fixture(t, "almalinux-10-index.html"),
		almalinuxBase + "/10/cloud/x86_64/images/CHECKSUM":    fixture(t, "almalinux-10-CHECKSUM"),
		rockyBase + "/9/images/x86_64/":                       fixture(t, "rocky-9-index.html"),
		rockyBase + "/9/images/x86_64/CHECKSUM":               fixture(t, "rocky-9-CHECKSUM"),
		centosBase + "/9-stream/x86_64/images/":               fixture(t, "centos-9-index.html"),
		centosBase + "/9-stream/x86_64/images/CHECKSUM":       fixture(t, "centos-9-CHECKSUM"),
		alpineBase + "/v3.22/releases/cloud/":                 fixture(t, "alpine-v3.22-index.html"),
		alpineBase + "/v3.22/releases/cloud/alpine-3.22.8-x86_64-uefi-cloudinit-r0.qcow2.sha512": fixture(t, "alpine-3.22.8-x86_64-uefi-cloudinit-r0.qcow2.sha512"),
		freeBSDBase + "/": fixture(t, "freebsd-index.html"),
		freeBSDBase + "/14.5-RELEASE/amd64/Latest/":                fixture(t, "freebsd-14.5-latest.html"),
		freeBSDBase + "/14.5-RELEASE/amd64/Latest/CHECKSUM.SHA256": fixture(t, "freebsd-14.5-CHECKSUM.SHA256"),
		freeBSDBase + "/15.2-RELEASE/amd64/Latest/":                fixture(t, "freebsd-15.2-latest.html"),
		freeBSDBase + "/15.2-RELEASE/amd64/Latest/CHECKSUM.SHA256": fixture(t, "freebsd-15.2-CHECKSUM.SHA256"),
	}
	return files
}

func TestResolversOrder(t *testing.T) {
	want := []string{"ubuntu", "debian", "fedora", "arch", "almalinux", "rocky", "centos", "alpine", "freebsd"}
	got := Resolvers()
	if len(got) != len(want) {
		t.Fatalf("len = %d, want %d", len(got), len(want))
	}
	for i, r := range got {
		if r.Distro() != want[i] {
			t.Errorf("resolver %d = %q, want %q", i, r.Distro(), want[i])
		}
	}
}

func TestCatalogSorting(t *testing.T) {
	images, errs := Catalog(context.Background(), fixtureGetter(fullCatalogFiles(t)))
	if len(errs) != 0 {
		t.Fatalf("errs = %v", errs)
	}
	// almalinux, arch, centos, debian, fedora, freebsd, rocky, ubuntu;
	// newest release first within each distro.
	wantOrder := [][2]string{
		{"almalinux", "10"}, {"almalinux", "9"},
		{"alpine", "3.22"},
		{"arch", "latest"},
		{"centos", "9-stream"},
		{"debian", "trixie"}, {"debian", "bookworm"}, {"debian", "bullseye"}, {"debian", "buster"},
		{"fedora", "45"}, {"fedora", "44"}, {"fedora", "43"},
		{"freebsd", "15.2"}, {"freebsd", "14.5"},
		{"rocky", "9"},
		{"ubuntu", "26.04"}, {"ubuntu", "24.04"}, {"ubuntu", "22.04"},
	}
	if len(images) != len(wantOrder) {
		t.Fatalf("len = %d, want %d:\n%+v", len(images), len(wantOrder), images)
	}
	for i, w := range wantOrder {
		if images[i].Distro != w[0] || images[i].Release != w[1] {
			t.Errorf("position %d = %s/%s, want %s/%s", i, images[i].Distro, images[i].Release, w[0], w[1])
		}
	}
	// every image carries at least one valid checksum
	for _, im := range images {
		if im.SHA256 == "" && im.SHA512 == "" {
			t.Errorf("%s/%s: no checksum", im.Distro, im.Release)
		}
		if len(im.SHA256) != 0 && len(im.SHA256) != 64 {
			t.Errorf("%s/%s: sha256 length %d", im.Distro, im.Release, len(im.SHA256))
		}
		if len(im.SHA512) != 0 && len(im.SHA512) != 128 {
			t.Errorf("%s/%s: sha512 length %d", im.Distro, im.Release, len(im.SHA512))
		}
	}
}

func TestCatalogPartialFailure(t *testing.T) {
	// Break rocky (all its URLs) and arch (index only): the errors land in
	// errs and must not hide the other distros.
	files := fullCatalogFiles(t)
	for u := range files {
		if strings.HasPrefix(u, rockyBase) || u == archBase+"/" {
			delete(files, u)
		}
	}
	images, errs := Catalog(context.Background(), fixtureGetter(files))
	if len(errs) != 2 {
		t.Fatalf("errs = %v, want rocky+arch", errs)
	}
	if errs["rocky"] == nil || !strings.Contains(errs["rocky"].Error(), "rocky") {
		t.Errorf("errs[rocky] = %v", errs["rocky"])
	}
	if errs["arch"] == nil {
		t.Errorf("errs[arch] = nil")
	}
	for _, im := range images {
		if im.Distro == "rocky" || im.Distro == "arch" {
			t.Errorf("broken distro %s leaked into the catalog", im.Distro)
		}
	}
	// the other 7 distros are unaffected: 18 - 1 (arch) - 1 (rocky) = 16
	if len(images) != 16 {
		t.Errorf("len = %d, want 16", len(images))
	}
}

func TestCatalogDropsChecksumlessImages(t *testing.T) {
	// A Fedora releases.json where release 42 publishes no sha256 and
	// release 43 publishes an uppercase one: 42 must be dropped by Catalog,
	// 43 must survive with a lowercased checksum.
	doc := `[
 {"version":"43","arch":"x86_64","variant":"Cloud","link":"https://download.fedoraproject.org/pub/fedora/linux/releases/43/Cloud/x86_64/images/Fedora-Cloud-Base-Generic-43-1.1.x86_64.qcow2","sha256":"846574C8A97CD2D8DC1F231062D73107CC85CBBBDA56335E264A46E3A6C8AB2F","size":"100"},
 {"version":"42","arch":"x86_64","variant":"Cloud","link":"https://download.fedoraproject.org/pub/fedora/linux/releases/42/Cloud/x86_64/images/Fedora-Cloud-Base-Generic-42-1.1.x86_64.qcow2","sha256":"","size":"100"}
]`
	files := fullCatalogFiles(t)
	files[fedoraBase+fedoraReleasesPath] = []byte(doc)
	images, errs := Catalog(context.Background(), fixtureGetter(files))
	if len(errs) != 0 {
		t.Fatalf("errs = %v", errs)
	}
	found43, found42 := false, false
	for _, im := range images {
		if im.Distro != "fedora" {
			continue
		}
		switch im.Release {
		case "43":
			found43 = true
			if im.SHA256 != "846574c8a97cd2d8dc1f231062d73107cc85cbbbda56335e264a46e3a6c8ab2f" {
				t.Errorf("43 sha256 = %q, want lowercased", im.SHA256)
			}
		case "42":
			found42 = true
		}
	}
	if !found43 {
		t.Errorf("43 missing")
	}
	if found42 {
		t.Errorf("checksumless 42 was not dropped")
	}
}

func TestFind(t *testing.T) {
	images, errs := Catalog(context.Background(), fixtureGetter(fullCatalogFiles(t)))
	if len(errs) != 0 {
		t.Fatalf("errs = %v", errs)
	}
	cases := []struct {
		distro, release string
		wantDistro      string
		wantRelease     string
		ok              bool
	}{
		{"ubuntu", "24.04", "ubuntu", "24.04", true},
		{"Ubuntu", "24.04", "ubuntu", "24.04", true}, // case-insensitive distro
		{"UBUNTU", " 24.04 ", "ubuntu", "24.04", true},
		{"debian", "trixie", "debian", "trixie", true},
		{"DEBIAN", "Trixie", "debian", "trixie", true},
		{"freebsd", "15.2", "freebsd", "15.2", true},
		{"centos", "9-stream", "centos", "9-stream", true},
		{"alpine", "3.22", "alpine", "3.22", true},
		{"arch", "latest", "arch", "latest", true},
		{"rocky", "9", "rocky", "9", true},
		{"almalinux", "10", "almalinux", "10", true},
		{"fedora", "45", "fedora", "45", true},
		{"ubuntu", "20.04", "", "", false}, // not in the fixtures
		{"suse", "15.6", "", "", false},
	}
	for _, c := range cases {
		im, ok := Find(images, c.distro, c.release)
		if ok != c.ok {
			t.Errorf("Find(%q, %q): ok = %v, want %v", c.distro, c.release, ok, c.ok)
			continue
		}
		if ok && (im.Distro != c.wantDistro || im.Release != c.wantRelease) {
			t.Errorf("Find(%q, %q) = %s/%s, want %s/%s", c.distro, c.release, im.Distro, im.Release, c.wantDistro, c.wantRelease)
		}
	}
}

func TestNormalizeImage(t *testing.T) {
	in := Image{
		Distro: " Ubuntu ", Release: " 24.04 ",
		URL:    " https://x.test/i.qcow2 ",
		SHA256: strings.ToUpper(repeatHex("ab", 32)), // 64 uppercase hex
		SHA512: "zz" + repeatHex("cd", 63),           // 128 chars but invalid hex
	}
	got := normalizeImage(in)
	if got.Distro != "ubuntu" || got.Release != "24.04" || got.URL != "https://x.test/i.qcow2" {
		t.Errorf("trim: %+v", got)
	}
	if got.SHA256 != repeatHex("ab", 32) {
		t.Errorf("sha256 = %q", got.SHA256)
	}
	if got.SHA512 != "" {
		t.Errorf("invalid sha512 kept: %q", got.SHA512)
	}
}
