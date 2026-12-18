package novnc

import (
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHandlerIndex(t *testing.T) {
	srv := httptest.NewServer(Handler(5901))
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/")
	if err != nil {
		t.Fatalf("GET /: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Errorf("status = %d, want 200", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Errorf("Content-Type = %q, want text/html", ct)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	page := string(body)
	for _, want := range []string{"5901", "vnc.html", "autoconnect=true", "resize=scale", "reconnect=true", "location.hostname", "height: 100%;"} {
		if !strings.Contains(page, want) {
			t.Errorf("index page missing %q", want)
		}
	}
}

func TestServe(t *testing.T) {
	s, err := Serve(":0", 6080)
	if err != nil {
		t.Fatalf("Serve: %v", err)
	}
	defer s.Close()

	if s.Addr == "" {
		t.Fatal("Server.Addr is empty")
	}

	resp, err := http.Get("http://" + s.Addr + "/")
	if err != nil {
		t.Fatalf("GET %s: %v", s.Addr, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Errorf("status = %d, want 200", resp.StatusCode)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	page := string(body)
	if !strings.Contains(page, "6080") {
		t.Errorf("index page missing wsPort 6080")
	}
	if !strings.Contains(page, "vnc.html") {
		t.Errorf("index page missing vnc.html")
	}
}

func TestStaticFiles(t *testing.T) {
	srv := httptest.NewServer(Handler(5901))
	defer srv.Close()

	tests := []struct {
		path     string
		ctype    string // required Content-Type prefix
		contains string // optional substring of the body
	}{
		{"/vnc.html", "text/html", "<!DOCTYPE html>"},
		{"/core/rfb.js", "text/javascript", "class RFB"},
		{"/app/ui.js", "text/javascript", ""},
		{"/app/styles/base.css", "text/css", ""},
		{"/defaults.json", "application/json", "{}"},
	}
	for _, tc := range tests {
		t.Run(tc.path, func(t *testing.T) {
			resp, err := http.Get(srv.URL + tc.path)
			if err != nil {
				t.Fatalf("GET %s: %v", tc.path, err)
			}
			defer resp.Body.Close()

			if resp.StatusCode != http.StatusOK {
				t.Errorf("status = %d, want 200", resp.StatusCode)
			}
			if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, tc.ctype) {
				t.Errorf("Content-Type = %q, want prefix %q", ct, tc.ctype)
			}
			if tc.contains != "" {
				body, err := io.ReadAll(resp.Body)
				if err != nil {
					t.Fatalf("read body: %v", err)
				}
				if !strings.Contains(string(body), tc.contains) {
					t.Errorf("body missing %q", tc.contains)
				}
			}
		})
	}
}

func TestNotFound(t *testing.T) {
	srv := httptest.NewServer(Handler(5901))
	defer srv.Close()

	notFound := func(t *testing.T, path string) {
		t.Helper()
		resp, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s: status = %d, want 404", path, resp.StatusCode)
		}
	}

	// Missing files and path traversal attempts.
	for _, path := range []string{
		"/definitely-not-here.js",
		"/web/../etc/passwd",
		"/core/../../../../etc/passwd",
		"/%2e%2e/%2e%2e/etc/passwd",
	} {
		t.Run(path, func(t *testing.T) {
			notFound(t, path)
		})
	}

	// Directories: no index.html is shipped, so no directory listings.
	for _, path := range []string{"/core/", "/app/", "/core", "/vendor/"} {
		t.Run(path, func(t *testing.T) {
			notFound(t, path)
		})
	}
}

func TestTraversalDoesNotLeak(t *testing.T) {
	srv := httptest.NewServer(Handler(5901))
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/web/../etc/passwd")
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if strings.Contains(string(body), "root:") {
		t.Errorf("traversal response looks like /etc/passwd (status %d)", resp.StatusCode)
	}
}

func TestEmbeddedWebTree(t *testing.T) {
	// Sanity-check the vendored tree inside the binary.
	web, err := fs.Sub(webFS, "web")
	if err != nil {
		t.Fatalf("fs.Sub: %v", err)
	}

	version, err := fs.ReadFile(web, "NOVNC_VERSION")
	if err != nil {
		t.Fatalf("read NOVNC_VERSION: %v", err)
	}
	if !strings.HasPrefix(string(version), "v") {
		t.Errorf("NOVNC_VERSION = %q, want a v-prefixed tag", version)
	}

	for _, name := range []string{
		"vnc.html",
		"defaults.json",
		"mandatory.json",
		"LICENSE.txt",
		"app/ui.js",
		"app/localization.js",
		"app/styles/base.css",
		"core/rfb.js",
		"vendor/pako/lib/zlib/inflate.js",
		"licenses/LICENSE.MPL-2.0.txt",
	} {
		if _, err := fs.Stat(web, name); err != nil {
			t.Errorf("web/%s: %v", name, err)
		}
	}
}

func TestIndexPassesPassword(t *testing.T) {
	srv, err := ServePassword("127.0.0.1:0", 5701, `Oc</script>"i`)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	resp, err := http.Get("http://" + srv.Addr + "/")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	body := string(b)
	if !strings.Contains(body, "var wsPort = 5701;") || !strings.Contains(body, `&password=`) {
		t.Fatalf("index lacks the port/password wiring:\n%s", body)
	}
	if strings.Contains(body, "</script>\"i") || !strings.Contains(body, `\u003c`) {
		t.Fatalf("the password must not be able to close the script element:\n%s", body)
	}
	srv2, _ := Serve("127.0.0.1:0", 5702)
	defer srv2.Close()
	resp, _ = http.Get("http://" + srv2.Addr + "/")
	b, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(b), `var password = "";`) {
		t.Fatalf("no password: noVNC must prompt:\n%s", b)
	}
}
