package cloudimg

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"testing"
	"time"
)

// TestLiveCatalog runs the whole catalog against the real distributors and
// verifies that every image URL answers 200 (HEAD) or 206 (1-byte Range GET).
//
// Run with:
//
//	OMLOADER_NET_TESTS=1 go test ./internal/cloudimg -run Live -v
func TestLiveCatalog(t *testing.T) {
	if os.Getenv("OMLOADER_NET_TESTS") != "1" {
		t.Skip("set OMLOADER_NET_TESTS=1 to run the live catalog test")
	}
	client := &http.Client{Timeout: 120 * time.Second}
	get := func(ctx context.Context, url string) ([]byte, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return nil, err
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("%s: %s", url, resp.Status)
		}
		return io.ReadAll(resp.Body)
	}

	images, errs := Catalog(context.Background(), get)

	t.Logf("catalog: %d images, %d resolver errors", len(images), len(errs))
	distroErrs := make([]string, 0, len(errs))
	for d, err := range errs {
		distroErrs = append(distroErrs, fmt.Sprintf("%s: %v", d, err))
	}
	sort.Strings(distroErrs)
	for _, s := range distroErrs {
		t.Logf("resolver error: %s", s)
	}

	t.Logf("%-10s %-9s %-6s %-28s %-10s %s", "DISTRO", "RELEASE", "VARIANT", "VERSION", "CHECKSUM", "URL STATUS")
	bad := 0
	for _, im := range images {
		kind := "sha256"
		if im.SHA256 == "" {
			kind = "sha512"
		}
		status := probeURL(client, im.URL)
		mark := "OK"
		if status != 200 && status != 206 {
			mark = fmt.Sprintf("BAD (%d)", status)
			bad++
		}
		t.Logf("%-10s %-9s %-6s %-28s %-10s %d %s  size=%d %s",
			im.Distro, im.Release, im.Variant, im.Version, kind, status, mark, im.Size, im.Compression)
		t.Logf("           %s", im.URL)
	}
	if len(errs) > 0 {
		t.Errorf("%d resolver(s) failed: %v", len(errs), distroErrs)
	}
	if bad > 0 {
		t.Errorf("%d image URL(s) did not answer 200/206", bad)
	}
}

// probeURL HEADs the URL; if that does not yield 200/206 it falls back to a
// 1-byte Range GET (some hosts reject HEAD).
func probeURL(client *http.Client, url string) int {
	req, err := http.NewRequest(http.MethodHead, url, nil)
	if err != nil {
		return -1
	}
	if resp, err := client.Do(req); err == nil {
		resp.Body.Close()
		if resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusPartialContent {
			return resp.StatusCode
		}
	}
	req, err = http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return -1
	}
	req.Header.Set("Range", "bytes=0-0")
	resp, err := client.Do(req)
	if err != nil {
		return -1
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	return resp.StatusCode
}
