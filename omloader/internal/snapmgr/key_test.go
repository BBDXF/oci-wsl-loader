package snapmgr

import (
	"strings"
	"testing"
)

// imageSet is a SplitKey/CheckInstance isImage over a fixed set of names.
func imageSet(names ...string) func(string) bool {
	m := map[string]bool{}
	for _, n := range names {
		m[n] = true
	}
	return func(s string) bool { return m[s] }
}

func TestKey(t *testing.T) {
	for _, tc := range []struct{ image, suffix, want string }{
		{"alpine", "", "alpine"},
		{"alpine", "1", "alpine-1"},
		{"alpine", "web", "alpine-web"},
		{"ubuntu-24-04", "2", "ubuntu-24-04-2"},
		{"ubuntu-24-04", "", "ubuntu-24-04"},
	} {
		if got := Key(tc.image, tc.suffix); got != tc.want {
			t.Errorf("Key(%q, %q) = %q, want %q", tc.image, tc.suffix, got, tc.want)
		}
	}
}

func TestValidSuffix(t *testing.T) {
	for _, ok := range []string{"", "0", "1", "42", "web", "Web1", "a1B2", strings.Repeat("a", 24)} {
		if !ValidSuffix(ok) {
			t.Errorf("ValidSuffix(%q) = false, want true", ok)
		}
	}
	for _, bad := range []string{"a-b", "a_b", "a.b", "a@b", " a", "a ", "ä", strings.Repeat("a", 25)} {
		if ValidSuffix(bad) {
			t.Errorf("ValidSuffix(%q) = true, want false", bad)
		}
	}
}

func TestCheckSuffix(t *testing.T) {
	if err := CheckSuffix("web"); err != nil {
		t.Fatal(err)
	}
	if err := CheckSuffix(""); err != nil {
		t.Fatal(err)
	}
	err := CheckSuffix("my-box")
	if err == nil || !strings.Contains(err.Error(), `invalid instance name "my-box": letters and digits only`) {
		t.Fatalf("bad chars: %v", err)
	}
	err = CheckSuffix(strings.Repeat("x", 25))
	if err == nil || !strings.Contains(err.Error(), "too long (max 24 characters)") {
		t.Fatalf("too long: %v", err)
	}
}

func TestNextSuffix(t *testing.T) {
	if s := NextSuffix(nil); s != "" {
		t.Errorf("free default must be \"\", got %q", s)
	}
	if s := NextSuffix(map[string]bool{"": true}); s != "1" {
		t.Errorf("got %q, want 1", s)
	}
	if s := NextSuffix(map[string]bool{"": true, "1": true, "3": true}); s != "2" {
		t.Errorf("got %q, want 2", s)
	}
	// names do not consume numbers
	if s := NextSuffix(map[string]bool{"": true, "1": true, "web": true}); s != "2" {
		t.Errorf("got %q, want 2", s)
	}
}

func TestSplitKey(t *testing.T) {
	images := imageSet("alpine", "ubuntu-24-04", "my-img")
	for _, tc := range []struct {
		key    string
		image  string
		suffix string
		ok     bool
	}{
		{"alpine", "alpine", "", true},                    // exact match: the default instance
		{"alpine-1", "alpine", "1", true},                 // number
		{"alpine-web", "alpine", "web", true},             // custom name
		{"ubuntu-24-04", "ubuntu-24-04", "", true},        // image name with dashes
		{"ubuntu-24-04-2", "ubuntu-24-04", "2", true},     // split at the LAST '-'
		{"ubuntu-24-04-web", "ubuntu-24-04", "web", true}, // same
		{"my-img-2", "my-img", "2", true},                 // image name ending in a digit segment
		{"alpine-a_b", "", "", false},                     // invalid suffix
		{"alpine-", "", "", false},                        // empty suffix after the split
		{"gone-1", "", "", false},                         // no such image: an orphan
		{"orphan", "", "", false},                         // no such image
		{"-1", "", "", false},                             // no prefix
	} {
		image, suffix, ok := SplitKey(tc.key, images)
		if image != tc.image || suffix != tc.suffix || ok != tc.ok {
			t.Errorf("SplitKey(%q) = (%q, %q, %v), want (%q, %q, %v)", tc.key, image, suffix, ok, tc.image, tc.suffix, tc.ok)
		}
	}
}

func TestCheckInstance(t *testing.T) {
	images := imageSet("alpine", "alpine-web")
	// valid: free name, no collision
	if err := CheckInstance("alpine", "dev", images, nil); err != nil {
		t.Fatal(err)
	}
	// the default instance is always a valid suffix (create refuses it elsewhere)
	if err := CheckInstance("alpine", "", images, nil); err != nil {
		t.Fatal(err)
	}
	// key collides with an existing base image
	err := CheckInstance("alpine", "web", images, nil)
	if err == nil || !strings.Contains(err.Error(), `instance key "alpine-web" is the name of the base image "alpine-web"`) {
		t.Fatalf("collision: %v", err)
	}
	// an existing instance is refused when taken is given
	taken := func(key string) bool { return key == "alpine-1" }
	err = CheckInstance("alpine", "1", images, taken)
	if err == nil || !strings.Contains(err.Error(), `instance "alpine-1" already exists`) {
		t.Fatalf("exists: %v", err)
	}
	// invalid name
	err = CheckInstance("alpine", "my-box", images, nil)
	if err == nil || !strings.Contains(err.Error(), "letters and digits only") {
		t.Fatalf("invalid: %v", err)
	}
}

func TestCheckImageName(t *testing.T) {
	images := imageSet("alpine")
	resolve := func(key string) (string, string, bool) { return SplitKey(key, images) }
	if err := CheckImageName("alpine", resolve); err != nil { // its own name: exact match wins
		t.Fatal(err)
	}
	if err := CheckImageName("debian", resolve); err != nil { // no collision
		t.Fatal(err)
	}
	err := CheckImageName("alpine-web", resolve) // an existing instance key of alpine
	if err == nil || !strings.Contains(err.Error(), `collides with instance key "alpine-web"`) {
		t.Fatalf("collision: %v", err)
	}
}

func TestFlatName(t *testing.T) {
	if got := FlatName("alpine", "golden"); got != "alpine-flat-golden" {
		t.Fatalf("got %q", got)
	}
	if got := FlatName("alpine-web", "golden"); got != "alpine-web-flat-golden" {
		t.Fatalf("got %q", got)
	}
}
