package fetch

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"sort"
	"strings"
	"sync"
	"time"

	"omloader/internal/cache"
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
	cands := f.urlCandidates(ctx, url)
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

type urlCand struct{ name, u string }

// urlCandidates are the URLs an absolute archive URL is tried at: each server's rewrite of it (the selected mirror
// first), then the official URL (the source's own rewrite rules apply last).
func (f *Fetcher) urlCandidates(ctx context.Context, url string) []urlCand {
	var cands []urlCand
	seen := map[string]bool{}
	for _, b := range f.order(ctx) {
		if u := f.rewrite(b.Rel(url)); !seen[u] {
			seen[u] = true
			name := b.Name
			if u == f.rewrite(url) { // no rule of this server matched: the bytes come from the official host
				name = config.MirrorOfficial
			}
			cands = append(cands, urlCand{name, u})
		}
	}
	if u := f.rewrite(url); !seen[u] { // the official URL even when a mirror-only policy dropped it
		if f.Cfg.MirrorPolicy.Strategy != "mirror-only" || len(cands) == 0 {
			cands = append(cands, urlCand{config.MirrorOfficial, u})
		}
	}
	return cands
}

// BlobURLSum is BlobURL for an archive whose catalog gives a sha256, or only a sha512 (Debian): the download is
// verified against whichever is known and always cached under its sha256 (a sha512-only file gets a small
// sha512 -> sha256 index entry so the next pull finds it).
func (f *Fetcher) BlobURLSum(ctx context.Context, url, sha256hex, sha512hex string, size int64) (string, error) {
	if sha256hex != "" {
		return f.BlobURL(ctx, url, sha256hex, size)
	}
	sha512hex = strings.ToLower(sha512hex)
	if len(sha512hex) != 128 {
		return "", fmt.Errorf("%s: no usable checksum in the catalog", url)
	}
	mkey := "sha512:" + sha512hex
	if b, _, err := f.Cache.GetMeta(mkey); err == nil && f.Cache.Has(string(b)) {
		f.infof("%s is already in the cache (sha512 %s…): no download needed", path.Base(url), sha512hex[:12])
		return f.Cache.Blob(string(b)), nil
	}
	if f.Offline {
		return "", fmt.Errorf("%w: %s (sha512 %s)", ErrOffline, url, sha512hex[:12])
	}
	cands := f.urlCandidates(ctx, url)
	var last error
	for i, c := range cands {
		f.infof("downloading %s%s from %s (%s)", path.Base(c.u), sizeNote(size), c.name, hostOf(c.u))
		var got string
		last = f.downloadWith(ctx, c.u, sha512hex, size, func(part string) (string, error) {
			h5, h2 := sha512.New(), sha256.New()
			fh, err := os.Open(part)
			if err != nil {
				return "", err
			}
			defer fh.Close()
			if _, err := io.Copy(io.MultiWriter(h5, h2), fh); err != nil {
				return "", err
			}
			if hex.EncodeToString(h5.Sum(nil)) != sha512hex {
				os.Remove(part)
				return "", fmt.Errorf("%s: %w (sha512)", c.u, ErrDigest)
			}
			got = hex.EncodeToString(h2.Sum(nil))
			return got, nil
		})
		if last == nil {
			_ = f.Cache.PutMeta(mkey, []byte(got))
			return f.Cache.Blob(got), nil
		}
		next := ""
		if i+1 < len(cands) {
			next = fmt.Sprintf("; no harm done: the same file is fetched from %s next", cands[i+1].name)
		}
		fmt.Fprintf(f.Warn, "warning: download from %s (%s) failed: %v%s\n", c.name, hostOf(c.u), last, next)
	}
	return "", last
}

// GetDoc fetches a (non-JSON) document such as a CHECKSUM file with the same cache/TTL/offline rules as MetaDoc.
// The official URL is tried first (a lagging mirror must not describe files the official host does not have), the
// mirrors' rewrites of it after.
// GetDoc fetches the document at an absolute URL, racing every candidate
// (the official URL and each server's rewrite of it) CONCURRENTLY: the first
// success wins, so a slow or blocked host no longer delays the document
// behind its full retry budget. Cached like every other metadata document.
func (f *Fetcher) GetDoc(ctx context.Context, url string) ([]byte, error) {
	key := f.Source + "|doc|" + url
	cached, age, cerr := f.Cache.GetMeta(key)
	ttl := time.Duration(f.Cfg.MirrorPolicy.CacheTTLHours) * time.Hour
	if f.Offline {
		if cerr != nil {
			return nil, fmt.Errorf("%w: %s", ErrOffline, url)
		}
		return cached, nil
	}
	if cerr == nil && f.Cfg.Cache.Offline == "auto" && age < ttl {
		f.infof("document %s: using the cached copy (%s old)", path.Base(url), age.Round(time.Second))
		return cached, nil
	}
	if f.Cache.MetaFailed(key) {
		if cerr == nil {
			f.infof("document %s: every server failed recently; using the cached copy (%s old)", path.Base(url), age.Round(time.Second))
			return cached, nil
		}
		return nil, fmt.Errorf("every server failed within the last %s and nothing is cached", cache.MetaFailTTL)
	}
	cands := f.urlCandidates(ctx, url)
	// official first: when several candidates answer, the earliest in this order wins
	sort.SliceStable(cands, func(i, j int) bool {
		return cands[i].name == config.MirrorOfficial && cands[j].name != config.MirrorOfficial
	})
	res := f.raceDocs(ctx, cands, nil)
	if w := docWinner(res); w >= 0 {
		f.infof("document %s loaded from %s (%s)", path.Base(url), res[w].name, hostOf(res[w].url))
		f.Cache.PutMeta(key, res[w].body)
		f.Cache.ClearMetaFail(key)
		return res[w].body, nil
	}
	f.Cache.PutMetaFail(key)
	if len(res) == 0 {
		return nil, fmt.Errorf("no server configured")
	}
	for _, r := range res {
		fmt.Fprintf(f.Warn, "warning: %s could not deliver %s: %v\n", r.name, path.Base(url), r.err)
	}
	if cerr == nil {
		fmt.Fprintf(f.Warn, "warning: using the cached %s from %s ago because every server failed: %v\n", path.Base(url), age.Round(time.Second), res[len(res)-1].err)
		return cached, nil
	}
	return nil, res[len(res)-1].err
}
