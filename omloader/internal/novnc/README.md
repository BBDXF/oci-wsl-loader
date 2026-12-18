# internal/novnc — embedded noVNC client

Tiny embedded web server that serves the [noVNC](https://github.com/novnc/noVNC)
HTML5 VNC client so a VM's desktop can be opened in a Windows browser at
`http://localhost:<port>/` with no client install.

QEMU provides the VNC websocket itself (`-vnc 127.0.0.1:N,websocket=on` ⇒
websocket on port 5700+N); this package only serves the static client files.
The generated index page at `/` redirects the browser to

```
vnc.html?autoconnect=true&resize=scale&reconnect=true&host=<location.hostname>&port=<wsPort>&path=
```

with the hostname taken from the browser (`location.hostname`), so
`http://localhost:6080/` works from any machine.

## Go API

```go
h := novnc.Handler(wsPort)                 // http.Handler, serves web/ from "/"
s, err := novnc.Serve("127.0.0.1:6080", wsPort) // (*novnc.Server, error)
s.Addr                                     // actual listen address
s.Close()
```

## Vendored files

- Origin: <https://github.com/novnc/noVNC>
- Version: **v1.7.0** (recorded in `web/NOVNC_VERSION`)
- Tarball: <https://github.com/novnc/noVNC/archive/refs/tags/v1.7.0.tar.gz>
- SHA-256: `b1003a11b6e6e8d8f7f5e5586daae7f8ca651d8aee0aa155ff9ac841c48f52c6`

Kept (what the browser needs, plus provenance):

| Path | Why |
| --- | --- |
| `web/vnc.html` | the client page |
| `web/defaults.json`, `web/mandatory.json` | fetched at runtime by `vnc.html` |
| `web/app/` | UI: `ui.js`, styles (incl. Orbitron font), images, locales, bell sounds |
| `web/core/` | RFB protocol implementation |
| `web/vendor/pako/` | zlib (deflate/inflate) used by `core/deflator.js`/`inflator.js` |
| `web/LICENSE.txt`, `web/AUTHORS`, `web/package.json` | upstream license/attribution/manifest |
| `web/licenses/` | third-party license texts (see below) |
| `web/NOVNC_VERSION` | the upstream tag |

Dropped from the upstream tree: `docs/`, `tests/`, `utils/`, `snap/`, `po/`,
`.github/`, `vnc_lite.html`, `eslint.config.mjs`, `karma.conf.cjs`,
`.gitignore`, `.gitmodules`, `README.md` (superseded by this file), and
`app/images/icons/{Makefile,novnc.ico,novnc-icon.svg,novnc-icon-sm.svg,novnc-ios-icon.svg}`.
The `.ico` alone is 304 KiB and is only a tab favicon; the SVGs are only
referenced by `vnc_lite.html`. `vnc.html`'s `<link rel="icon">` therefore
404s harmlessly. (Everything else `vnc.html` references is kept; all ES
module imports resolve inside the tree.)

## Licenses

- **noVNC itself: MPL-2.0** (`web/LICENSE.txt`). MPL-2.0 is a file-level
  copyleft license and is **GPL-3.0 compatible**: the GPL-3.0 permits
  combining with / incorporating MPL-2.0 code (see the GNU GPL FAQ,
  "Various Licenses and Comments About Them" — the MPL-2.0 is a
  GPL-3.0-compatible free software license; the combined work may be
  distributed under the GPL).
- `web/licenses/` holds the license texts noVNC ships for its vendored
  third-party files (they live under `docs/` upstream):
  - `LICENSE.MPL-2.0.txt` — same text as `web/LICENSE.txt`
  - `LICENSE.BSD-2-Clause.txt`, `LICENSE.BSD-3-Clause.txt` — templates for
    BSD-licensed vendored code (e.g. the Flashlight-VNC-derived DES in
    `core/crypto/des.js`, whose full attribution is in that file's header)
  - `LICENSE.OFL-1.1.txt` — SIL OFL 1.1 for the Orbitron font
    (`web/app/styles/Orbitron700.*`, from Google Fonts)
  - `LICENSE.pako-MIT.txt` — MIT for `vendor/pako`, fetched from upstream
    [`nodeca/pako` tag 1.0.3](https://github.com/nodeca/pako/tree/1.0.3)
    (noVNC's port does not ship a license file of its own)
- Bell sounds (`web/app/sounds/`): CC-BY 3.0, attribution in
  `web/app/sounds/CREDITS`.

## How to update

1. Find the newest tag:
   `curl -s https://api.github.com/repos/novnc/noVNC/releases/latest | grep tag_name`
2. Fetch and verify the tarball:
   ```sh
   curl -sSL -o novnc.tar.gz https://github.com/novnc/noVNC/archive/refs/tags/<TAG>.tar.gz
   sha256sum novnc.tar.gz
   tar xzf novnc.tar.gz
   ```
3. Rebuild `web/`: copy `vnc.html`, `defaults.json`, `mandatory.json`,
   `LICENSE.txt`, `AUTHORS`, `package.json`, `app/`, `core/`, `vendor/` out
   of the extracted tree, re-apply the prune list above (icons!), and
   refresh `web/licenses/` (the four `docs/LICENSE.*` files plus pako's MIT
   text if the vendored pako changed).
4. Update `web/NOVNC_VERSION` and this README (version, tarball URL,
   SHA-256).
5. Validate: `cd omloader && gofmt -l internal/novnc && go vet ./internal/novnc && go test ./internal/novnc`