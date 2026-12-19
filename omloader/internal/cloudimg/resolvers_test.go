package cloudimg

import (
	"context"
	"testing"
)

func TestUbuntuResolver(t *testing.T) {
	streamsURL := ubuntuBase + ubuntuStreamsPath
	get := fixtureGetter(map[string][]byte{
		streamsURL: fixture(t, "ubuntu-download.json"),
	})
	images, err := newUbuntu(ubuntuBase).List(context.Background(), get)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	// 26.04, 24.04, 22.04 newest first; 18.04 filtered (< 20.04),
	// arm64 filtered, version entries without disk1.img ignored.
	if len(images) != 3 {
		t.Fatalf("len = %d, want 3: %+v", len(images), images)
	}
	want := []Image{
		{
			Distro: "ubuntu", Release: "26.04", Variant: "cloud", Arch: "amd64",
			Version: "20261212",
			URL:     ubuntuBase + "/server/releases/resolute/release-20261212/ubuntu-26.04-server-cloudimg-amd64.img",
			SHA256:  "3deac6366b7ab3a2f0c60e96292362ec707ea245c8a5d3cbdff02f5afaa6f1c0",
			Size:    846237696,
		},
		{
			Distro: "ubuntu", Release: "24.04", Variant: "cloud", Arch: "amd64",
			Version: "20261213",
			URL:     ubuntuBase + "/server/releases/noble/release-20261213/ubuntu-24.04-server-cloudimg-amd64.img",
			SHA256:  "ce8aacfc51dca2628edf87901336f21d0443bb9961d8523e727f33d76c2c77e2",
			Size:    607870464,
		},
		{
			Distro: "ubuntu", Release: "22.04", Variant: "cloud", Arch: "amd64",
			Version: "20261213",
			URL:     ubuntuBase + "/server/releases/jammy/release-20261213/ubuntu-22.04-server-cloudimg-amd64.img",
			SHA256:  "3b788f8261b332ecda073aae2d3eed458b54a824479c045a4902bc4861932143",
			Size:    704048128,
		},
	}
	for i := range want {
		if images[i] != want[i] {
			t.Errorf("image %d:\n got %+v\nwant %+v", i, images[i], want[i])
		}
	}
}

func TestDebianResolver(t *testing.T) {
	get := fixtureGetter(mustFixtureGetter(t, map[string]string{
		debianBase + "/":                           "debian-index.html",
		debianBase + "/buster/latest/":             "debian-buster-latest.html",
		debianBase + "/buster/latest/SHA512SUMS":   "debian-buster-SHA512SUMS",
		debianBase + "/bullseye/latest/":           "debian-bullseye-latest.html",
		debianBase + "/bullseye/latest/SHA512SUMS": "debian-bullseye-SHA512SUMS",
		debianBase + "/bookworm/latest/":           "debian-bookworm-latest.html",
		debianBase + "/bookworm/latest/SHA512SUMS": "debian-bookworm-SHA512SUMS",
		debianBase + "/trixie/latest/":             "debian-trixie-latest.html",
		debianBase + "/trixie/latest/SHA512SUMS":   "debian-trixie-SHA512SUMS",
		// forky/sid/stretch have no fixtures: the getter errors and they
		// are skipped.
	}))
	images, err := newDebian(debianBase).List(context.Background(), get)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	byRel := map[string]Image{}
	for _, im := range images {
		byRel[im.Release] = im
	}
	if len(images) != 4 {
		t.Fatalf("len = %d, want 4: %+v", len(images), images)
	}
	wantSHA := map[string]string{
		"buster":   "416bca009f83884ceab49bf8ad944c9fe0091ac90cf80856fcb5d2a8300a949b3f19573b27c34d3e6d44224e716c122c4b884071d1f1634c5ce52c4dc109c5d1",
		"bullseye": "eca21286cadc03444eba75c35c30869707c39867b7cd4a78fa315a021243e21898d2675f5de2c5d8bd1e33753d01a7364cd1f479dbcbd7ea83d72612219ffda5",
		"bookworm": "13fdbdd402156a8ba32e985c5fdf25288d6be4e0adb24a99ae3201335d0ccc960cdb484dcb9378ed7706cf56f3294bba74a4e81e2def278f3e7881abbd16d368",
		"trixie":   "95353a3ba8480eb3560ccbb6cff82738d9d0fb066cc30fff9ce8d6978468f8cb82d5b935b8f150d3f481f33dba62be6b2236e7a79111e33569762269867a2e42",
	}
	wantFile := map[string]string{
		"buster":   "debian-10-genericcloud-amd64.qcow2",
		"bullseye": "debian-11-genericcloud-amd64.qcow2",
		"bookworm": "debian-12-genericcloud-amd64.qcow2",
		"trixie":   "debian-13-genericcloud-amd64.qcow2",
	}
	for rel, im := range byRel {
		if im.Distro != "debian" {
			t.Errorf("%s: distro = %q", rel, im.Distro)
		}
		if im.Variant != "genericcloud" {
			t.Errorf("%s: variant = %q", rel, im.Variant)
		}
		if im.Arch != "amd64" {
			t.Errorf("%s: arch = %q", rel, im.Arch)
		}
		if im.Version != "" || im.Size != 0 || im.SHA256 != "" {
			t.Errorf("%s: version/size/sha256 = %q/%d/%q, want empty", rel, im.Version, im.Size, im.SHA256)
		}
		if im.SHA512 != wantSHA[rel] {
			t.Errorf("%s: sha512 = %q", rel, im.SHA512)
		}
		if want := debianBase + "/" + rel + "/latest/" + wantFile[rel]; im.URL != want {
			t.Errorf("%s: url = %q, want %q", rel, im.URL, want)
		}
	}
}

func TestFedoraResolver(t *testing.T) {
	get := fixtureGetter(map[string][]byte{
		fedoraBase + fedoraReleasesPath: fixture(t, "fedora-releases.json"),
	})
	images, err := newFedora(fedoraBase).List(context.Background(), get)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	byRel := map[string]Image{}
	for _, im := range images {
		byRel[im.Release] = im
	}
	if len(images) != 3 {
		t.Fatalf("len = %d, want 3 (43,44,45; Beta skipped): %+v", len(images), images)
	}
	want := map[string]Image{
		"43": {
			Distro: "fedora", Release: "43", Variant: "cloud", Arch: "amd64", Version: "43-1.6",
			URL:    "https://download.fedoraproject.org/pub/fedora/linux/releases/43/Cloud/x86_64/images/Fedora-Cloud-Base-Generic-43-1.6.x86_64.qcow2",
			SHA256: "846574c8a97cd2d8dc1f231062d73107cc85cbbbda56335e264a46e3a6c8ab2f",
			Size:   583335936,
		},
		"44": {
			Distro: "fedora", Release: "44", Variant: "cloud", Arch: "amd64", Version: "44-1.7",
			URL:    "https://download.fedoraproject.org/pub/fedora/linux/releases/44/Cloud/x86_64/images/Fedora-Cloud-Base-Generic-44-1.7.x86_64.qcow2",
			SHA256: "28680fe5b371a5a82ebf43a31926e086a168e59949d03969c5093e7071f90b7f",
			Size:   583729152,
		},
		"45": {
			Distro: "fedora", Release: "45", Variant: "cloud", Arch: "amd64", Version: "45-1.4",
			URL:    "https://download.fedoraproject.org/pub/fedora/linux/releases/45/Cloud/x86_64/images/Fedora-Cloud-Base-Generic-45-1.4.x86_64.qcow2",
			SHA256: "50bdc5e70f6a24f540932d15411c1c6ae9fcfa40fb990d876d83c5cc823b2ad0",
			Size:   606732288,
		},
	}
	for rel, w := range want {
		got, ok := byRel[rel]
		if !ok {
			t.Errorf("release %s missing", rel)
			continue
		}
		if got != w {
			t.Errorf("release %s:\n got %+v\nwant %+v", rel, got, w)
		}
	}
	// resolver output is sorted newest first
	if images[0].Release != "45" || images[2].Release != "43" {
		t.Errorf("order = %s,...,%s", images[0].Release, images[len(images)-1].Release)
	}
}

func TestArchResolver(t *testing.T) {
	get := fixtureGetter(map[string][]byte{
		archBase + "/": fixture(t, "arch-index.html"),
		archBase + "/Arch-Linux-x86_64-cloudimg.qcow2.SHA256": fixture(t, "arch-cloudimg.qcow2.SHA256"),
	})
	images, err := newArch(archBase).List(context.Background(), get)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(images) != 1 {
		t.Fatalf("len = %d, want 1", len(images))
	}
	want := Image{
		Distro:  "arch",
		Release: "latest",
		Variant: "cloudimg",
		Arch:    "amd64",
		Version: "20261215.640028",
		URL:     archBase + "/Arch-Linux-x86_64-cloudimg.qcow2",
		SHA256:  "3de1de012f79d1a1f7b06be245563f37074f02502361016419e3dcb35e64cb29",
	}
	if images[0] != want {
		t.Errorf("got %+v\nwant %+v", images[0], want)
	}
}

// TestArchResolverCustomBase proves the base URL is injectable: the same
// fixtures served under a different base produce URLs under that base.
func TestArchResolverCustomBase(t *testing.T) {
	const base = "https://mirror.test/images/latest"
	get := fixtureGetter(map[string][]byte{
		base + "/": fixture(t, "arch-index.html"),
		base + "/Arch-Linux-x86_64-cloudimg.qcow2.SHA256": fixture(t, "arch-cloudimg.qcow2.SHA256"),
	})
	images, err := newArch(base).List(context.Background(), get)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(images) != 1 {
		t.Fatalf("len = %d, want 1", len(images))
	}
	if images[0].URL != base+"/Arch-Linux-x86_64-cloudimg.qcow2" {
		t.Errorf("url = %q", images[0].URL)
	}
}

func TestAlmaLinuxResolver(t *testing.T) {
	get := fixtureGetter(mustFixtureGetter(t, map[string]string{
		almalinuxBase + "/9/cloud/x86_64/images/":          "almalinux-9-index.html",
		almalinuxBase + "/9/cloud/x86_64/images/CHECKSUM":  "almalinux-9-CHECKSUM",
		almalinuxBase + "/10/cloud/x86_64/images/":         "almalinux-10-index.html",
		almalinuxBase + "/10/cloud/x86_64/images/CHECKSUM": "almalinux-10-CHECKSUM",
		// release 8 has no fixture: skipped without failing the resolver.
	}))
	images, err := newAlmaLinux(almalinuxBase).List(context.Background(), get)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	byRel := map[string]Image{}
	for _, im := range images {
		byRel[im.Release] = im
	}
	if len(images) != 2 {
		t.Fatalf("len = %d, want 2: %+v", len(images), images)
	}
	want9 := Image{
		Distro: "almalinux", Release: "9", Variant: "genericcloud", Arch: "amd64",
		Version: "9.9-20261130",
		URL:     almalinuxBase + "/9/cloud/x86_64/images/AlmaLinux-9-GenericCloud-9.9-20261130.x86_64.qcow2",
		SHA256:  "8d1aefbea25472d141055c2aa0a9da383fae2a948d676de8a689b47f74c1ee5b",
	}
	want10 := Image{
		Distro: "almalinux", Release: "10", Variant: "genericcloud", Arch: "amd64",
		Version: "10.3-20261207.0",
		URL:     almalinuxBase + "/10/cloud/x86_64/images/AlmaLinux-10-GenericCloud-10.3-20261207.0.x86_64.qcow2",
		SHA256:  "b8efabfc602bc911b9345a004906b4bcc42e8ef164f9f207076ccd3305020c78",
	}
	if byRel["9"] != want9 {
		t.Errorf("9:\n got %+v\nwant %+v", byRel["9"], want9)
	}
	if byRel["10"] != want10 {
		t.Errorf("10:\n got %+v\nwant %+v", byRel["10"], want10)
	}
}

func TestRockyResolver(t *testing.T) {
	get := fixtureGetter(mustFixtureGetter(t, map[string]string{
		rockyBase + "/9/images/x86_64/":         "rocky-9-index.html",
		rockyBase + "/9/images/x86_64/CHECKSUM": "rocky-9-CHECKSUM",
		// releases 8 and 10 have no fixtures: skipped.
	}))
	images, err := newRocky(rockyBase).List(context.Background(), get)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(images) != 1 {
		t.Fatalf("len = %d, want 1: %+v", len(images), images)
	}
	want := Image{
		Distro: "rocky", Release: "9", Variant: "genericcloud", Arch: "amd64",
		Version: "9.9-20261112.0", // recovered from the dated build via checksum match
		URL:     rockyBase + "/9/images/x86_64/Rocky-9-GenericCloud-Base.latest.x86_64.qcow2",
		SHA256:  "4f88f4209de50813d8054ab97309e7169a580206a0c4ea04f375d36c4846d50e",
		Size:    649199616,
	}
	if images[0] != want {
		t.Errorf("got %+v\nwant %+v", images[0], want)
	}
}

func TestCentOSResolver(t *testing.T) {
	get := fixtureGetter(mustFixtureGetter(t, map[string]string{
		centosBase + "/9-stream/x86_64/images/":         "centos-9-index.html",
		centosBase + "/9-stream/x86_64/images/CHECKSUM": "centos-9-CHECKSUM",
		// stream 10 has no fixture: skipped.
	}))
	images, err := newCentOS(centosBase).List(context.Background(), get)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(images) != 1 {
		t.Fatalf("len = %d, want 1: %+v", len(images), images)
	}
	want := Image{
		Distro: "centos", Release: "9-stream", Variant: "genericcloud", Arch: "amd64",
		Version: "20261215.0", // recovered from the dated build via checksum match
		URL:     centosBase + "/9-stream/x86_64/images/CentOS-Stream-GenericCloud-9-latest.x86_64.qcow2",
		SHA256:  "fd6b277f092cef6552f7163b8bcafa51e89e7b0524f029fea09f76e845afc7ca",
		Size:    1275723776,
	}
	if images[0] != want {
		t.Errorf("got %+v\nwant %+v", images[0], want)
	}
}

func TestAlpineResolver(t *testing.T) {
	get := fixtureGetter(mustFixtureGetter(t, map[string]string{
		alpineBase + "/v3.22/releases/cloud/":                                                    "alpine-v3.22-index.html",
		alpineBase + "/v3.22/releases/cloud/alpine-3.22.8-x86_64-uefi-cloudinit-r0.qcow2.sha512": "alpine-3.22.8-x86_64-uefi-cloudinit-r0.qcow2.sha512",
		// branches v3.23..v3.25 have no fixtures: skipped.
	}))
	images, err := newAlpine(alpineBase).List(context.Background(), get)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(images) != 1 {
		t.Fatalf("len = %d, want 1: %+v", len(images), images)
	}
	want := Image{
		Distro: "alpine", Release: "3.22", Variant: "cloudinit", Arch: "amd64",
		Version: "3.22.8", // newest of 3.22.6/3.22.7/3.22.8 in the fixture
		URL:     alpineBase + "/v3.22/releases/cloud/alpine-3.22.8-x86_64-uefi-cloudinit-r0.qcow2",
		SHA512:  "b7cc65d68d7f69b88190bbc4601c8055b1a16dcab9d25919e1f9992a02a0bc50bbe4d56aedbb4779970bdd9aae10b434da1438955987001e79a32e9319ff5825",
	}
	if images[0] != want {
		t.Errorf("got %+v\nwant %+v", images[0], want)
	}
}

func TestFreeBSDResolver(t *testing.T) {
	get := fixtureGetter(mustFixtureGetter(t, map[string]string{
		freeBSDBase + "/": "freebsd-index.html",
		freeBSDBase + "/14.5-RELEASE/amd64/Latest/":                "freebsd-14.5-latest.html",
		freeBSDBase + "/14.5-RELEASE/amd64/Latest/CHECKSUM.SHA256": "freebsd-14.5-CHECKSUM.SHA256",
		freeBSDBase + "/15.2-RELEASE/amd64/Latest/":                "freebsd-15.2-latest.html",
		freeBSDBase + "/15.2-RELEASE/amd64/Latest/CHECKSUM.SHA256": "freebsd-15.2-CHECKSUM.SHA256",
	}))
	images, err := newFreeBSD(freeBSDBase).List(context.Background(), get)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(images) != 2 {
		t.Fatalf("len = %d, want 2: %+v", len(images), images)
	}
	byRel := map[string]Image{}
	for _, im := range images {
		byRel[im.Release] = im
	}
	// 14.5 has the plain amd64.qcow2.xz; 15.2 dropped it, so the ufs
	// variant is used. Both are xz-compressed and SHA256 is of the .xz.
	want145 := Image{
		Distro: "freebsd", Release: "14.5", Variant: "cloud", Arch: "amd64",
		Version:     "14.5-RELEASE",
		URL:         freeBSDBase + "/14.5-RELEASE/amd64/Latest/FreeBSD-14.5-RELEASE-amd64.qcow2.xz",
		SHA256:      "a027c3a9deafa5af07a8f910c38aed3a58e9adefa18ffb040bc512ecfbc1799a",
		Compression: "xz",
	}
	want152 := Image{
		Distro: "freebsd", Release: "15.2", Variant: "cloud", Arch: "amd64",
		Version:     "15.2-RELEASE",
		URL:         freeBSDBase + "/15.2-RELEASE/amd64/Latest/FreeBSD-15.2-RELEASE-amd64-ufs.qcow2.xz",
		SHA256:      "0f2a348a891b60fd9c3c48589b7f0a142e056104739eea1ff92a1a90642a978d",
		Compression: "xz",
	}
	if byRel["14.5"] != want145 {
		t.Errorf("14.5:\n got %+v\nwant %+v", byRel["14.5"], want145)
	}
	if byRel["15.2"] != want152 {
		t.Errorf("15.2:\n got %+v\nwant %+v", byRel["15.2"], want152)
	}
	// newest release first
	if images[0].Release != "15.2" {
		t.Errorf("order: first = %s, want 15.2", images[0].Release)
	}
}
