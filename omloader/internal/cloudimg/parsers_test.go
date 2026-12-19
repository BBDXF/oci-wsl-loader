package cloudimg

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fixture reads testdata/<name>.
func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	return b
}

// fixtureGetter serves fixtures by exact URL; unknown URLs are errors.
func fixtureGetter(files map[string][]byte) Getter {
	return func(ctx context.Context, url string) ([]byte, error) {
		if b, ok := files[url]; ok {
			return b, nil
		}
		return nil, fmt.Errorf("fixture getter: no fixture for %s", url)
	}
}

// mustFixtureGetter fails the test on a missing fixture (compile-time sugar).
func mustFixtureGetter(t *testing.T, names map[string]string) map[string][]byte {
	t.Helper()
	files := make(map[string][]byte, len(names))
	for url, name := range names {
		files[url] = fixture(t, name)
	}
	return files
}

func TestParseSimplestreams(t *testing.T) {
	doc, err := parseSimplestreams(fixture(t, "ubuntu-download.json"))
	if err != nil {
		t.Fatalf("parseSimplestreams: %v", err)
	}
	p, ok := doc.Products["com.ubuntu.cloud:server:24.04:amd64"]
	if !ok {
		t.Fatalf("product 24.04 amd64 missing")
	}
	v, ok := p.Versions["20261213"]
	if !ok {
		t.Fatalf("version 20261213 missing")
	}
	it, ok := v.Items["disk1.img"]
	if !ok {
		t.Fatalf("disk1.img missing")
	}
	if it.SHA256 != "ce8aacfc51dca2628edf87901336f21d0443bb9961d8523e727f33d76c2c77e2" {
		t.Errorf("sha256 = %q", it.SHA256)
	}
	if it.Size != 607870464 {
		t.Errorf("size = %d", it.Size)
	}
	if it.Path != "server/releases/noble/release-20261213/ubuntu-24.04-server-cloudimg-amd64.img" {
		t.Errorf("path = %q", it.Path)
	}
	// invalid / empty documents
	if _, err := parseSimplestreams([]byte(`{"products":{}}`)); err == nil {
		t.Errorf("empty products: want error")
	}
	if _, err := parseSimplestreams([]byte(`{`)); err == nil {
		t.Errorf("bad json: want error")
	}
}

func TestParseFedoraReleases(t *testing.T) {
	entries, err := parseFedoraReleases(fixture(t, "fedora-releases.json"))
	if err != nil {
		t.Fatalf("parseFedoraReleases: %v", err)
	}
	if len(entries) == 0 {
		t.Fatalf("no entries")
	}
	var found bool
	for _, e := range entries {
		if e.Version == "44" && e.Variant == "Cloud" && e.Arch == "x86_64" && strings.Contains(e.Link, "Cloud-Base-Generic-44") {
			found = true
			if e.Size != "583729152" {
				t.Errorf("44 size = %q", e.Size)
			}
		}
	}
	if !found {
		t.Errorf("44 Cloud x86_64 entry missing")
	}
	if _, err := parseFedoraReleases([]byte(`[]`)); err == nil {
		t.Errorf("empty array: want error")
	}
	if _, err := parseFedoraReleases([]byte(`{`)); err == nil {
		t.Errorf("bad json: want error")
	}
}

func TestParseBSDChecksums(t *testing.T) {
	data := []byte(`# Rocky-9-GenericCloud-Base-9.9-20261112.0.x86_64.qcow2: 649199616 bytes
SHA256 (Rocky-9-GenericCloud-Base-9.9-20261112.0.x86_64.qcow2) = 4F88F4209DE50813D8054AB97309E7169A580206A0C4EA04F375D36C4846D50E
SHA512 (other.qcow2) = ` + repeatHex("ab", 64) + `
# no-bytes-comment.txt: 12 bytes
SHA256 (no-bytes-comment.txt) = ` + repeatHex("cd", 32) + `
not a checksum line
`)
	got := parseBSDChecksums(data)
	e, ok := got["Rocky-9-GenericCloud-Base-9.9-20261112.0.x86_64.qcow2"]
	if !ok {
		t.Fatalf("dated entry missing")
	}
	if e.SHA256 != "4f88f4209de50813d8054ab97309e7169a580206a0c4ea04f375d36c4846d50e" {
		t.Errorf("sha256 = %q (want lowercased)", e.SHA256)
	}
	if e.Size != 649199616 {
		t.Errorf("size = %d", e.Size)
	}
	if e.SHA512 != "" {
		t.Errorf("sha512 = %q", e.SHA512)
	}
	o := got["other.qcow2"]
	if o.SHA512 != repeatHex("ab", 64) {
		t.Errorf("sha512 = %q", o.SHA512)
	}
	if o.Size != 0 {
		t.Errorf("size = %d", o.Size)
	}
	n := got["no-bytes-comment.txt"]
	if n.SHA256 != repeatHex("cd", 32) || n.Size != 12 {
		t.Errorf("no-bytes entry = %+v", n)
	}
	if len(got) != 3 {
		t.Errorf("entries = %d, want 3", len(got))
	}
}

func TestParseGNUChecksums(t *testing.T) {
	data := []byte("0650fd8a139c4e27d0f2aff50dc748177311fb1788bf5c3192204d34159d1fa9090" +
		"3dc9d37edea6678e12d51c5246c6842a435e28d6a733610db2f350e741044  debian-13-azure-amd64.json\n" +
		"3DE1DE012F79D1A1F7B06BE245563F37074F02502361016419E3DCB35E64CB29  Arch-Linux-x86_64-cloudimg.qcow2\n" +
		repeatHex("11", 32) + "  binary-file.qcow2 *\n" +
		"tooshort  short.qcow2\n")
	got := parseGNUChecksums(data)
	if len(got) != 3 {
		t.Fatalf("entries = %d, want 3: %v", len(got), got)
	}
	if v := got["debian-13-azure-amd64.json"]; v != "0650fd8a139c4e27d0f2aff50dc748177311fb1788bf5c3192204d34159d1fa90903dc9d37edea6678e12d51c5246c6842a435e28d6a733610db2f350e741044" {
		t.Errorf("json line = %q", v)
	}
	if v := got["Arch-Linux-x86_64-cloudimg.qcow2"]; v != "3de1de012f79d1a1f7b06be245563f37074f02502361016419e3dcb35e64cb29" {
		t.Errorf("arch line = %q (want lowercased)", v)
	}
	if v := got["binary-file.qcow2"]; v != repeatHex("11", 32) {
		t.Errorf("binary marker line = %q", v)
	}
	if _, ok := got["short.qcow2"]; ok {
		t.Errorf("64-char minimum not enforced")
	}
}

func TestExtractHTMLLinks(t *testing.T) {
	got := extractHTMLLinks([]byte(`<a href="../">../</a>
<a href="bookworm/">bookworm/</a>
<a href="?C=N;O=D">sort</a>
<a href="mailto:x@y.z">mail</a>
<a href="trixie/">trixie/</a>
<a href="bookworm/">dup</a>
<a href="">empty</a>`))
	want := []string{"../", "bookworm/", "?C=N;O=D", "mailto:x@y.z", "trixie/"}
	if len(got) != len(want) {
		t.Fatalf("got %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}

func TestParseChecksumBlob(t *testing.T) {
	sha512 := repeatHex("ab", 64)
	sha256 := repeatHex("cd", 32)
	for _, tc := range []struct {
		name       string
		in         string
		wantSHA256 string
		wantSHA512 string
		wantErr    bool
	}{
		{"sha512 file", sha512 + "\n", "", sha512, false},
		{"sha256 file", sha256 + "\n", sha256, "", false},
		{"hex with name", sha512 + "  file.qcow2\n", "", sha512, false},
		{"uppercase", repeatHex("EF", 64), "", repeatHex("ef", 64), false},
		{"not hex", "hello\n", "", "", true},
		{"bad length", repeatHex("ab", 40), "", "", true},
		{"empty", "\n", "", "", true},
	} {
		got256, got512, err := parseChecksumBlob([]byte(tc.in))
		if tc.wantErr {
			if err == nil {
				t.Errorf("%s: want error", tc.name)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		if got256 != tc.wantSHA256 || got512 != tc.wantSHA512 {
			t.Errorf("%s: got (%q, %q)", tc.name, got256, got512)
		}
	}
}

func TestCmpRelease(t *testing.T) {
	// newest-first ordering of the releases used by the fixtures
	order := []string{"trixie", "bookworm", "bullseye", "buster"}
	for i := 0; i+1 < len(order); i++ {
		if cmpRelease(order[i], order[i+1]) <= 0 {
			t.Errorf("cmpRelease(%q, %q) = %d, want > 0", order[i], order[i+1], cmpRelease(order[i], order[i+1]))
		}
	}
	pairs := []struct {
		a, b string
		want int // sign of cmpRelease(a,b)
	}{
		{"24.04", "22.04", 1},
		{"26.04", "24.04", 1},
		{"20.04", "20.10", -1},
		{"44", "43", 1},
		{"14.5", "15.2", -1},
		{"9-stream", "10-stream", -1},
		{"3.22", "3.25", -1},
		{"latest", "3.22", -1}, // unknown sorts before numbered
		{"trixie", "bookworm", 1},
		{"24.04", "24.04", 0},
	}
	for _, p := range pairs {
		got := cmpRelease(p.a, p.b)
		if p.want > 0 && got <= 0 || p.want < 0 && got >= 0 || p.want == 0 && got != 0 {
			t.Errorf("cmpRelease(%q,%q) = %d, want sign %d", p.a, p.b, got, p.want)
		}
	}
}

func TestJoinURL(t *testing.T) {
	if got := joinURL("https://x.test/base/", "/rel/path"); got != "https://x.test/base/rel/path" {
		t.Errorf("got %q", got)
	}
}

func repeatHex(b string, n int) string {
	out := make([]byte, 0, n*2)
	for i := 0; i < n; i++ {
		out = append(out, b...)
	}
	return string(out)
}
