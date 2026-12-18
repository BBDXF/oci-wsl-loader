package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestPullWSLCatalog: a wsl-distros source lists the distros of the catalog
// document (sizes from HEAD), pulls name the available ones on a typo, and the
// default image name is wsl-<name>.
func TestPullWSLCatalog(t *testing.T) {
	d := t.TempDir()
	t.Setenv("OML_SOURCES", "")
	sha := strings.Repeat("a", 64)
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/d/DistributionInfo.json":
			w.Write([]byte(`{"ModernDistributions":{"Debian":[{"Name":"Debian","FriendlyName":"Debian GNU/Linux","Default":true,"Amd64Url":{"Url":"` +
				strings.Replace(srv.URL, "http://", "https://", 1) + `/Debian_WSL_AMD64_v1.2.3.4.wsl","Sha256":"` + sha + `"}}]}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	cfg := filepath.Join(d, "omloader.yaml")
	os.WriteFile(cfg, []byte("network:\n  retries: 0\n  timeout_sec: 2\ncache:\n  path: "+d+"/cache\n"), 0o644)
	os.WriteFile(filepath.Join(d, "sources.yaml"), []byte("sources:\n  wsltest:\n    type: wsl-distros\n    url: "+srv.URL+"/d\n"), 0o644)
	var o, e bytes.Buffer
	if rc := run([]string{"images", "list", "--source", "wsltest", "-c", cfg}, &o, &e); rc != 0 {
		t.Fatal(rc, e.String())
	}
	if out := o.String(); !strings.Contains(out, "wsltest:debian/Debian/wsl") || !strings.Contains(out, "1.2.3.4") || !strings.Contains(out, "container") {
		t.Fatalf("list:\n%s", out)
	}
	o.Reset()
	e.Reset()
	if rc := run([]string{"pull", "wsltest:debian/Debia/wsl", "--source", "wsltest", "--out", filepath.Join(d, "img"), "-c", cfg}, &o, &e); rc == 0 || !strings.Contains(e.String(), `no WSL distro "Debia"`) || !strings.Contains(e.String(), "Debian") {
		t.Fatalf("typo must list the available names: rc=%d %s", rc, e.String())
	}
	if wslImageName("Ubuntu-24.04") != "wsl-ubuntu-24.04" {
		t.Fatal(wslImageName("Ubuntu-24.04"))
	}
}
