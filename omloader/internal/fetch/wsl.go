package fetch

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"path"
	"strings"
	"sync"
	"time"

	"omloader/internal/config"
	"omloader/internal/wsldistro"
)

// WSLCatalog loads the WSL distribution catalog of a wsl-distros source (the
// DistributionInfo.json below the source base URL or the selected mirror; cached
// like every other metadata document) for one architecture.
func (f *Fetcher) WSLCatalog(ctx context.Context, arch string) ([]wsldistro.Distro, error) {
	b, err := f.MetaDoc(ctx, wsldistro.Doc)
	if err != nil {
		return nil, err
	}
	return wsldistro.Parse(bytes.NewReader(b), arch)
}

// WSLSizes fills in the archive sizes with parallel HEAD requests (best effort:
// the catalog itself carries no sizes; failures and offline mode leave 0).
func (f *Fetcher) WSLSizes(ctx context.Context, ds []wsldistro.Distro) []int64 {
	sizes := make([]int64, len(ds))
	if f.Offline {
		return sizes
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	for i := range ds {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			req, err := http.NewRequestWithContext(ctx, http.MethodHead, f.rewrite(ds[i].URL), nil)
			if err != nil {
				return
			}
			resp, err := f.Client.Do(req)
			if err != nil {
				return
			}
			resp.Body.Close()
			if resp.StatusCode < 400 && resp.ContentLength > 0 {
				sizes[i] = resp.ContentLength
			}
		}(i)
	}
	wg.Wait()
	return sizes
}

// BlobURL downloads an archive from an absolute URL (WSL distro archives live on
// the distributors' own hosts, not below the source base), verifying its sha256
// against the catalog and caching it by digest like Blob.
//
// Mirrors work by URL-prefix rewrites: the `rewrite` rules of the selected server
// (sources.<name>.servers.<id>.rewrite) are applied to the archive URL, e.g.
// https://releases.ubuntu.com/ -> https://mirrors.tuna.tsinghua.edu.cn/ubuntu-releases/.
// A server without a matching rule contributes nothing, the official URL is
// always tried too (after the mirror), and the source's own rewrite rules apply last.
func (f *Fetcher) BlobURL(ctx context.Context, url, sha string, size int64) (string, error) {
	sha = strings.ToLower(sha)
	if len(sha) != 64 {
		return "", fmt.Errorf("%s: missing/invalid sha256 in the catalog", url)
	}
	if f.Cache.Has(sha) {
		f.infof("%s is already in the cache (sha256 %s…): no download needed", path.Base(url), sha[:12])
		return f.Cache.Blob(sha), nil
	}
	if f.Offline {
		return "", fmt.Errorf("%w: %s (sha256 %s)", ErrOffline, url, sha[:12])
	}
	type cand struct{ name, u string }
	var cands []cand
	seen := map[string]bool{}
	for _, b := range f.order(ctx) {
		if u := f.rewrite(b.Rel(url)); !seen[u] {
			seen[u] = true
			cands = append(cands, cand{b.Name, u})
		}
	}
	if u := f.rewrite(url); !seen[u] { // the official URL even when a mirror-only policy dropped it
		if f.Cfg.MirrorPolicy.Strategy != "mirror-only" || len(cands) == 0 {
			cands = append(cands, cand{config.MirrorOfficial, u})
		}
	}
	var last error
	for i, c := range cands {
		f.infof("downloading %s%s from %s (%s)", path.Base(c.u), sizeNote(size), c.name, hostOf(c.u))
		if last = f.download(ctx, c.u, sha, size); last == nil {
			return f.Cache.Blob(sha), nil
		}
		next := ""
		if i+1 < len(cands) {
			next = fmt.Sprintf("; no harm done: the same file is fetched from %s next", cands[i+1].name)
		}
		fmt.Fprintf(f.Warn, "warning: download from %s (%s) failed: %v%s\n", c.name, hostOf(c.u), last, next)
	}
	return "", last
}
