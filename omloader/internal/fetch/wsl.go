package fetch

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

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
// against the catalog and caching it by digest like Blob. The source's rewrite
// rules apply to the URL.
func (f *Fetcher) BlobURL(ctx context.Context, url, sha string, size int64) (string, error) {
	sha = strings.ToLower(sha)
	if len(sha) != 64 {
		return "", fmt.Errorf("%s: missing/invalid sha256 in the catalog", url)
	}
	if f.Cache.Has(sha) {
		return f.Cache.Blob(sha), nil
	}
	if f.Offline {
		return "", fmt.Errorf("%w: %s (sha256 %s)", ErrOffline, url, sha[:12])
	}
	u := f.rewrite(url)
	if err := f.download(ctx, u, sha, size); err != nil {
		return "", err
	}
	return f.Cache.Blob(sha), nil
}
