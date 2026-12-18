package wsldistro

import (
	"strings"
	"testing"
)

func sha(c string) string { return strings.Repeat(c, 64) }

var sample = `{"ModernDistributions":{
 "Ubuntu":[
  {"Name":"Ubuntu","FriendlyName":"Ubuntu","Default":true,"Amd64Url":{"Url":"https://x/ubuntu-26.wsl","Sha256":"` + sha("a") + `"},"Arm64Url":{"Url":"https://x/ubuntu-26-arm.wsl","Sha256":"` + sha("b") + `"}},
  {"Name":"Ubuntu-26.04","FriendlyName":"Ubuntu 26.04 LTS","Default":false,"Amd64Url":{"Url":"https://x/ubuntu-26.wsl","Sha256":"` + sha("a") + `"}},
  {"Name":"Ubuntu-24.04","FriendlyName":"Ubuntu 24.04 LTS","Default":false,"Amd64Url":{"Url":"https://x/ubuntu-24.wsl","Sha256":"` + sha("c") + `"}}],
 "openSUSE":[{"Name":"openSUSE-Tumbleweed","FriendlyName":"openSUSE Tumbleweed","Default":true,"Amd64Url":{"Url":"https://x/tw/openSUSE-Tumbleweed.x86_64.wsl","Sha256":"0x` + sha("d") + `"}}],
 "Broken":[{"Name":"NoSha","Amd64Url":{"Url":"https://x/y.wsl","Sha256":"zz"}},{"Name":"Http","Amd64Url":{"Url":"http://x/y.wsl","Sha256":"` + sha("e") + `"}}]
}}`

func TestParse(t *testing.T) {
	ds, err := Parse(strings.NewReader(sample), "amd64")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, d := range ds {
		names = append(names, d.Name)
	}
	// families sorted, the "Ubuntu" alias dropped, newest first inside a family, broken entries skipped
	if got := strings.Join(names, ","); got != "openSUSE-Tumbleweed,Ubuntu-26.04,Ubuntu-24.04" {
		t.Fatalf("names: %s", got)
	}
	if d, ok := Find(ds, "opensuse-tumbleweed"); !ok || strings.HasPrefix(d.SHA256, "0x") || len(d.SHA256) != 64 || d.File() != "openSUSE-Tumbleweed.x86_64.wsl" {
		t.Fatalf("%+v %v", d, ok)
	}
	arm, _ := Parse(strings.NewReader(sample), "arm64")
	if len(arm) != 1 || arm[0].Name != "Ubuntu" || arm[0].Arch != "arm64" { // no named sibling for arm64: the entry stays
		t.Fatalf("arm64: %+v", arm)
	}
	if _, err := Parse(strings.NewReader(`{}`), "amd64"); err == nil {
		t.Fatal("empty catalog must fail")
	}
}
