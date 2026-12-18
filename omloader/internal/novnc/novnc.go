// Package novnc serves an embedded copy of the noVNC HTML5 VNC client so
// that a VM's desktop can be opened in a browser with no client install.
//
// QEMU exposes the VNC protocol over a websocket when started with
// -vnc 127.0.0.1:N,websocket=on (websocket port 5700+N). This package only
// serves the static client files; the generated index page at "/" redirects
// the browser to vnc.html configured for the given websocket port, taking
// the hostname from location.hostname so http://localhost:PORT works from
// any machine.
package novnc

import (
	"bytes"
	"embed"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"path"
	"strings"
	"time"
)

//go:embed all:web
var webFS embed.FS

// Handler returns an http.Handler that serves the embedded noVNC client
// from "/". The root path returns a small generated index page whose script
// redirects to vnc.html with autoconnect settings pointing at the VNC
// websocket on port wsPort. There are no directory listings.
func Handler(wsPort int) http.Handler { return HandlerPassword(wsPort, "") }

// HandlerPassword is Handler for a VNC server that needs a password: the generated index passes it to noVNC
// (the &password= query parameter) so the page connects without asking. The password is only meant for
// passwords that are public by design (the loader's default account password); leave it empty to make noVNC prompt.
func HandlerPassword(wsPort int, password string) http.Handler {
	web, err := fs.Sub(webFS, "web")
	if err != nil {
		// fs.Sub only fails for a root that is not a directory; webFS is
		// an embed.FS, so this is unreachable.
		return http.NotFoundHandler()
	}
	return &webHandler{fsys: web, wsPort: wsPort, password: password}
}

type webHandler struct {
	fsys     fs.FS
	wsPort   int
	password string
}

func (h *webHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "405 method not allowed", http.StatusMethodNotAllowed)
		return
	}

	p := r.URL.Path
	if p == "" {
		p = "/"
	}
	// Clean first so that ".." segments collapse before we look anything
	// up; ValidPath then rejects anything still escaping the root.
	name := strings.Trim(path.Clean(p), "/")
	if name == "" {
		serveIndex(w, r, h.wsPort, h.password)
		return
	}
	if !fs.ValidPath(name) {
		http.NotFound(w, r)
		return
	}

	f, err := h.fsys.Open(name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if info.IsDir() {
		// noVNC ships no index.html files: no directory listings.
		http.NotFound(w, r)
		return
	}

	data, err := io.ReadAll(f)
	if err != nil {
		http.Error(w, "500 internal server error", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", contentType(name, data))
	http.ServeContent(w, r, name, info.ModTime(), bytes.NewReader(data))
}

// indexTemplate is the generated page served at "/". The script redirects
// to the noVNC client with the websocket port baked in and the hostname
// taken from the browser.
const indexTemplate = `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>noVNC</title>
<style>
html, body { height: 100%%; margin: 0; }
body {
    display: flex;
    align-items: center;
    justify-content: center;
    background: #1c1c28;
    color: #e8e8f0;
    font-family: system-ui, sans-serif;
}
main { text-align: center; }
a { color: #6ea8fe; }
</style>
</head>
<body>
<main>
<h1>noVNC</h1>
<p>Opening the remote desktop&hellip;</p>
<p><a id="manual" href="vnc.html">Continue to noVNC</a></p>
</main>
<script>
(function () {
    var wsPort = %d;
    var password = %s;
    var target = "vnc.html?autoconnect=true&resize=scale&reconnect=true" +
        "&host=" + encodeURIComponent(location.hostname) +
        "&port=" + wsPort +
        "&path=" + (password ? "&password=" + encodeURIComponent(password) : "");
    document.getElementById("manual").href = target;
    location.replace(target);
})();
</script>
</body>
</html>
`

func serveIndex(w http.ResponseWriter, r *http.Request, wsPort int, password string) {
	pw, _ := json.Marshal(password)                          // a JS string literal
	pw = bytes.ReplaceAll(pw, []byte("<"), []byte(`\u003c`)) // never close the <script> element
	body := []byte(fmt.Sprintf(indexTemplate, wsPort, pw))
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	http.ServeContent(w, r, "index.html", time.Time{}, bytes.NewReader(body))
}

// contentTypes maps file extensions to Content-Types. The table exists so
// the server behaves identically on hosts (notably Windows) whose system
// MIME database lacks or misreports these types.
var contentTypes = map[string]string{
	".css":  "text/css; charset=utf-8",
	".html": "text/html; charset=utf-8",
	".ico":  "image/x-icon",
	".js":   "text/javascript; charset=utf-8",
	".json": "application/json",
	".mp3":  "audio/mpeg",
	".oga":  "audio/ogg",
	".png":  "image/png",
	".svg":  "image/svg+xml",
	".ttf":  "font/ttf",
	".txt":  "text/plain; charset=utf-8",
	".woff": "font/woff",
}

func contentType(name string, data []byte) string {
	if ct, ok := contentTypes[strings.ToLower(path.Ext(name))]; ok {
		return ct
	}
	return http.DetectContentType(data)
}

// Server is a running noVNC static file server.
type Server struct {
	// Addr is the actual listen address, in resolved form (e.g.
	// "127.0.0.1:6080" or "[::]:6080" when Serve was given ":0").
	Addr string

	srv *http.Server
}

// Serve starts a noVNC static file server on addr (e.g. "127.0.0.1:6080",
// or ":0" for an arbitrary free port) and returns once the listener is up.
// The server runs in the background until Close is called.
func Serve(addr string, wsPort int) (*Server, error) { return ServePassword(addr, wsPort, "") }

// ServePassword is Serve with the VNC password handed to the page (see HandlerPassword).
func ServePassword(addr string, wsPort int, password string) (*Server, error) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	s := &Server{
		Addr: ln.Addr().String(),
		srv:  &http.Server{Handler: HandlerPassword(wsPort, password)},
	}
	go s.srv.Serve(ln)
	return s, nil
}

// Close shuts the server down, closing its listener and any open
// connections.
func (s *Server) Close() error {
	return s.srv.Close()
}
