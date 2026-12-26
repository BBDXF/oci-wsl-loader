package fetch

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"omloader/internal/cache"
	"omloader/internal/config"
	"omloader/internal/simplestreams"
	"omloader/internal/snapmgr"
	"omloader/internal/wsldistro"
)

// ErrOffline is returned when the network is needed but offline mode (or policy.allow_online:false) forbids it.
var ErrOffline = errors.New("offline: not available in the cache")

// ErrDigest means downloaded bytes did not match the expected sha256 (the file is discarded).
var ErrDigest = errors.New("sha256 mismatch")

type Fetcher struct {
	Cfg     *config.Config
	Source  string
	Cache   *cache.Cache
	Offline bool // effective: --offline, cache.offline=on or policy.allow_online=false
	Warn    io.Writer
	Client  *http.Client
	Sleep   func(time.Duration)
	// Mirror overrides sources.<name>.mirror (official | auto | server id); "" = use the configuration.
	Mirror string
	// Verbose narrates what the fetcher does (catalog source, download source, cache hits, retries) as "info:" lines on Warn.
	Verbose bool

	src    config.Source
	mu     sync.Mutex
	ranked []string // server names, best first
}

// New prepares a fetcher for a configured source; it enforces policy.allowed_sources.
func New(cfg *config.Config, source string, offline bool, warn io.Writer) (*Fetcher, error) {
	s, ok := cfg.Sources[source]
	if !ok {
		return nil, fmt.Errorf("unknown source %q", source)
	}
	if !cfg.SourceAllowed(source) {
		return nil, fmt.Errorf("source %q is not in policy.allowed_sources", source)
	}
	if s.Type != "simplestreams" && s.Type != "http" && s.Type != "wsl-distros" && s.Type != "cloud-images" {
		return nil, fmt.Errorf("source %q has type %s: only simplestreams/wsl-distros/cloud-images/http sources are supported by pull", source, s.Type)
	}
	if warn == nil {
		warn = io.Discard
	}
	cl, err := NewClient(cfg.Network, s.Proxy)
	if err != nil {
		return nil, err
	}
	return &Fetcher{Cfg: cfg, Source: source, src: s, Cache: &cache.Cache{Dir: cfg.Cache.Path}, Warn: warn, Client: cl, Sleep: time.Sleep,
		Offline: offline || cfg.Cache.Offline == "on" || !cfg.Policy.AllowOnline}, nil
}

func (f *Fetcher) rewrite(u string) string {
	for _, r := range f.src.Rewrite {
		if strings.HasPrefix(u, r.From) {
			return r.To + strings.TrimPrefix(u, r.From)
		}
	}
	return u
}

// bases returns the candidate servers in configured order (rewrite rules of the source not yet applied).
func (f *Fetcher) bases() []config.Base {
	b, err := f.Cfg.SourceBases(f.Source, f.Mirror)
	if err != nil {
		fmt.Fprintf(f.Warn, "warning: %v; using the official server instead (the download itself is unaffected)\n", err)
		b, _ = f.Cfg.SourceBases(f.Source, config.MirrorOfficial)
	}
	return b
}

// docBases returns the servers a metadata document is read from: the selected bases plus
// every other enabled server of the source, deduplicated by URL. A catalog document is
// tiny and every server of a source can serve it, so they are all raced concurrently;
// the mirror selection still governs the (large) archives themselves.
func (f *Fetcher) docBases() []config.Base {
	var out []config.Base
	seen := map[string]bool{}
	add := func(bs []config.Base) {
		for _, b := range bs {
			if b.URL != "" && !seen[b.URL] {
				seen[b.URL] = true
				out = append(out, b)
			}
		}
	}
	add(f.bases())
	var extra []config.Base
	for _, id := range f.Cfg.ServerNames(f.Source) {
		if m := f.src.Servers[id]; m.IsEnabled() {
			extra = append(extra, config.Base{Name: id, Title: m.Title, URL: m.FullURL(), Rewrite: m.Rewrite})
		}
	}
	add(extra)
	return out
}

// ranking reports whether candidates are ordered by measured latency (mirror: auto or mirror_policy.strategy fastest).
func (f *Fetcher) ranking() bool {
	m := f.Mirror
	if m == "" {
		m = f.src.Mirror
	}
	return m == config.MirrorAuto || f.Cfg.MirrorPolicy.Strategy == "fastest"
}

// SetMirror selects the mirror (official | auto | server id) and fails early for an unknown one.
func (f *Fetcher) SetMirror(name string) error {
	if _, err := f.Cfg.SourceBases(f.Source, name); err != nil {
		return err
	}
	f.Mirror, f.ranked = name, nil
	return nil
}

func join(base, rel string) string {
	return strings.TrimRight(base, "/") + "/" + strings.TrimLeft(rel, "/")
}

// Probe is the health/timing result for one base URL.
type Probe struct {
	Name string // server id (official, extra#N, tuna, ...)
	Base string
	URL  string
	OK   bool
	Dur  time.Duration
	Err  error
}

// ProbeAll checks each base (primary + mirrors; mirror-only: mirrors) with a HEAD request for the index (or the base itself
// for plain http sources).
func (f *Fetcher) ProbeAll(ctx context.Context) []Probe {
	bs := f.bases()
	out := make([]Probe, len(bs))
	var wg sync.WaitGroup
	for i, bb := range bs {
		wg.Add(1)
		go func(i int, bb config.Base) {
			defer wg.Done()
			b := bb.URL
			u := f.rewrite(b)
			switch f.src.Type {
			case "simplestreams":
				u = f.rewrite(join(b, bb.Rel(simplestreams.IndexPath)))
			case "wsl-distros":
				u = f.rewrite(join(b, bb.Rel(wsldistro.Doc)))
			}
			p := Probe{Name: bb.Name, Base: b, URL: u}
			t0 := time.Now()
			req, err := http.NewRequestWithContext(ctx, http.MethodHead, u, nil)
			if err == nil {
				var resp *http.Response
				if resp, err = f.Client.Do(req); err == nil {
					resp.Body.Close()
					if resp.StatusCode >= 400 {
						err = fmt.Errorf("HTTP %d", resp.StatusCode)
					}
				}
			}
			p.Dur, p.Err, p.OK = time.Since(t0), err, err == nil
			out[i] = p
		}(i, bb)
	}
	wg.Wait()
	return out
}

// order returns the servers in the order to try them.
func (f *Fetcher) order(ctx context.Context) []config.Base {
	bs := f.bases()
	if !f.ranking() || len(bs) < 2 {
		return bs
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ranked == nil {
		ps := f.ProbeAll(ctx)
		sort.SliceStable(ps, func(i, j int) bool {
			if ps[i].OK != ps[j].OK {
				return ps[i].OK
			}
			return ps[i].Dur < ps[j].Dur
		})
		for _, p := range ps {
			f.ranked = append(f.ranked, p.Name)
		}
	}
	out := make([]config.Base, 0, len(bs))
	for _, n := range f.ranked {
		for _, b := range bs {
			if b.Name == n {
				out = append(out, b)
			}
		}
	}
	return out
}

func (f *Fetcher) retries() int { return f.Cfg.Network.Retries }

func (f *Fetcher) backoff(i int) {
	if f.Sleep != nil {
		f.Sleep(time.Duration(i) * 500 * time.Millisecond)
	}
}

type httpStatusErr int

func (e httpStatusErr) Error() string { return fmt.Sprintf("HTTP %d", int(e)) }

// retriable: network errors and 5xx/429; not 4xx or digest mismatches.
func retriable(err error) bool {
	var hs httpStatusErr
	if errors.As(err, &hs) {
		return int(hs) >= 500 || int(hs) == 429
	}
	return !errors.Is(err, ErrDigest)
}

// MetaDoc fetches a small metadata document (index/catalog) honouring cache TTL/offline modes.
// Metadata is NOT signature-verified (no GPG); only downloaded blobs are digest-checked against it.
// Every server is raced concurrently; the first valid JSON wins.
func (f *Fetcher) MetaDoc(ctx context.Context, rel string) ([]byte, error) {
	key := f.Source + "|" + rel
	cached, age, cerr := f.Cache.GetMeta(key)
	ttl := time.Duration(f.Cfg.MirrorPolicy.CacheTTLHours) * time.Hour
	if f.Offline {
		if cerr != nil {
			return nil, fmt.Errorf("%w: %s", ErrOffline, rel)
		}
		return cached, nil
	}
	if cerr == nil && f.Cfg.Cache.Offline == "auto" && age < ttl {
		f.infof("catalog %s: using the cached copy (%s old, refreshed after %s)", rel, age.Round(time.Second), ttl)
		return cached, nil
	}
	if f.Cache.MetaFailed(key) {
		if cerr == nil {
			f.infof("catalog %s: every server failed recently; using the cached copy (%s old)", rel, age.Round(time.Second))
			return cached, nil
		}
		return nil, fmt.Errorf("every server failed within the last %s and nothing is cached", cache.MetaFailTTL)
	}
	bs := f.docBases()
	cands := make([]urlCand, len(bs))
	for i, b := range bs {
		cands[i] = urlCand{b.Name, f.rewrite(join(b.URL, b.Rel(rel)))}
	}
	res := f.raceDocs(ctx, cands, func(u string, body []byte) error {
		if !json.Valid(body) {
			return fmt.Errorf("%s: not valid JSON", u)
		}
		return nil
	})
	if w := docWinner(res); w >= 0 {
		if w > 0 || bs[w].URL != f.src.URL {
			fmt.Fprintf(f.Warn, "note: catalog %s came from %s (%s); catalogs are not signature-verified, but every download is sha256-checked against them, so image integrity is not affected\n", rel, bs[w].Name, hostOf(cands[w].u))
		} else {
			f.infof("catalog %s loaded from %s (%s)", rel, bs[w].Name, hostOf(cands[w].u))
		}
		f.Cache.PutMeta(key, res[w].body)
		f.Cache.ClearMetaFail(key)
		return res[w].body, nil
	}
	f.Cache.PutMetaFail(key)
	if len(res) == 0 {
		return nil, errors.New("no mirror configured")
	}
	for _, r := range res {
		fmt.Fprintf(f.Warn, "warning: %s server could not deliver %s: %v\n", r.name, rel, r.err)
	}
	if cerr == nil {
		fmt.Fprintf(f.Warn, "warning: every catalog server failed (%v); using the cached %s from %s ago, so the list may be out of date\n", res[len(res)-1].err, rel, age.Round(time.Second))
		return cached, nil
	}
	return nil, res[len(res)-1].err
}

func (f *Fetcher) getAll(ctx context.Context, u string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	resp, err := f.Client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("%s: %w", u, httpStatusErr(resp.StatusCode))
	}
	return io.ReadAll(io.LimitReader(resp.Body, 256<<20))
}

// docResult is the outcome of one document candidate.
type docResult struct {
	name string // server/mirror label
	url  string
	body []byte
	err  error
}

// docWinner is the index of the first successful candidate, or -1.
func docWinner(res []docResult) int {
	for i, r := range res {
		if r.err == nil {
			return i
		}
	}
	return -1
}

// raceDocs fetches every candidate of one document CONCURRENTLY: the first
// success wins and the losers are cancelled (their retries stop too). Each
// candidate keeps its own retry budget, so a dead host costs its retries once
// while the others run — not once per candidate in sequence. validate, when
// set, checks each body; a failed validation counts as a retryable failure.
// Returns one result per candidate, in order.
func (f *Fetcher) raceDocs(ctx context.Context, cands []urlCand, validate func(u string, body []byte) error) []docResult {
	out := make([]docResult, len(cands))
	if len(cands) == 0 {
		return out
	}
	rctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var mu sync.Mutex
	won := false
	var wg sync.WaitGroup
	for i, c := range cands {
		wg.Add(1)
		go func(i int, c urlCand) {
			defer wg.Done()
			var body []byte
			var last error
			for try := 0; try <= f.retries(); try++ {
				if try > 0 {
					f.backoff(try)
				}
				body, last = f.getAll(rctx, c.u)
				if last == nil && validate != nil {
					if last = validate(c.u, body); last != nil {
						body = nil
					}
				}
				if last == nil || !retriable(last) || rctx.Err() != nil {
					break
				}
			}
			mu.Lock()
			out[i] = docResult{c.name, c.u, body, last}
			if last == nil && !won {
				won = true
				cancel() // the losers observe rctx.Err and stop retrying
			}
			mu.Unlock()
		}(i, c)
	}
	wg.Wait()
	return out
}

// Blob returns the path of the cached file with the given sha256, downloading rel (primary/mirrors, with
// retries + Range resume) when missing. Every mirror's bytes are digest-verified; a mismatch discards the file
// and moves on to the next candidate.
func (f *Fetcher) Blob(ctx context.Context, rel, sha string, size int64) (string, error) {
	sha = strings.ToLower(sha)
	if len(sha) != 64 {
		return "", fmt.Errorf("%s: missing/invalid sha256 in the index", rel)
	}
	if f.Cache.Has(sha) {
		f.infof("%s is already in the cache (sha256 %s…): no download needed", rel, sha[:12])
		return f.Cache.Blob(sha), nil
	}
	if f.Offline {
		return "", fmt.Errorf("%w: %s (sha256 %s)", ErrOffline, rel, sha[:12])
	}
	var last error
	bs := f.order(ctx)
	for bi, b := range bs {
		u := f.rewrite(join(b.URL, b.Rel(rel)))
		f.infof("downloading %s%s from %s (%s)", rel, sizeNote(size), b.Name, hostOf(u))
		if last = f.download(ctx, u, sha, size); last == nil {
			return f.Cache.Blob(sha), nil
		}
		fmt.Fprintf(f.Warn, "warning: download from %s (%s) failed: %v%s\n", b.Name, hostOf(u), last, nextHint(bs, bi, "the same file is fetched from"))
	}
	if last == nil {
		last = errors.New("no server configured")
	}
	return "", last
}

func fileSHA(p string) (string, int64, error) {
	fh, err := os.Open(p)
	if err != nil {
		return "", 0, err
	}
	defer fh.Close()
	h := sha256.New()
	n, err := io.Copy(h, fh)
	return hex.EncodeToString(h.Sum(nil)), n, err
}

func (f *Fetcher) download(ctx context.Context, u, sha string, size int64) error {
	return f.downloadWith(ctx, u, sha, size, func(part string) (string, error) {
		got, _, err := fileSHA(part)
		if err != nil {
			return "", err
		}
		if got != sha {
			os.Remove(part)
			return "", fmt.Errorf("%s: %w: got %s want %s", u, ErrDigest, got, sha)
		}
		return sha, nil
	})
}

// downloadWith downloads u into the resumable part file named after key and lets verify check it: verify returns the
// sha256 the verified file is committed to the cache under (or an error, after removing the part for a digest mismatch).
func (f *Fetcher) downloadWith(ctx context.Context, u, sha string, size int64, verify func(part string) (string, error)) error {
	part := f.Cache.Part(sha)
	if err := os.MkdirAll(filepath.Dir(part), 0o755); err != nil {
		return err
	}
	if size > 0 {
		var have int64
		if st, err := os.Stat(part); err == nil {
			have = st.Size()
		}
		if need := size - have; need > 0 {
			if _, free, err := snapmgr.RealStatfs(filepath.Dir(part)); err == nil && free < uint64(need) {
				return fmt.Errorf("not enough space on %s: need %.1f MiB, free %.1f MiB; free space, use an OMLOADER partition, or set --tmp / the cache dir on a larger filesystem",
					filepath.Dir(part), float64(need)/1048576, float64(free)/1048576)
			}
		}
	}
	var last error
	for try := 0; try <= f.retries(); try++ {
		if try > 0 {
			f.infof("retry %d/%d after: %v", try, f.retries(), last)
			f.backoff(try)
		}
		last = f.attempt(ctx, u, part, size)
		if last == nil {
			commit, err := verify(part)
			if err != nil {
				return err
			}
			return f.Cache.Commit(part, commit)
		}
		if ctx.Err() != nil || !retriable(last) {
			break
		}
	}
	return last
}

// attempt appends to the part file, resuming with a Range request when it already has bytes.
func (f *Fetcher) attempt(ctx context.Context, u, part string, size int64) error {
	var off int64
	if st, err := os.Stat(part); err == nil {
		off = st.Size()
	}
	if size > 0 && off > size {
		os.Remove(part)
		off = 0
	}
	if size > 0 && off == size {
		return nil // complete, verify in caller
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	if off > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", off))
	}
	resp, err := f.Client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	flags := os.O_CREATE | os.O_WRONLY
	switch resp.StatusCode {
	case http.StatusPartialContent:
		flags |= os.O_APPEND
	case http.StatusOK:
		flags |= os.O_TRUNC // server ignored Range: start over
	case http.StatusRequestedRangeNotSatisfiable:
		os.Remove(part)
		return fmt.Errorf("%s: %w", u, httpStatusErr(500)) // retry from scratch
	default:
		return fmt.Errorf("%s: %w", u, httpStatusErr(resp.StatusCode))
	}
	fh, err := os.OpenFile(part, flags, 0o644)
	if err != nil {
		return err
	}
	_, err = io.Copy(fh, resp.Body)
	if cerr := fh.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("%s: %w", u, err)
	}
	return nil
}

// infof logs a narration line when Verbose.
func (f *Fetcher) infof(format string, a ...any) {
	if f.Verbose {
		fmt.Fprintf(f.Warn, "info: "+format+"\n", a...)
	}
}

func hostOf(u string) string {
	if p, err := url.Parse(u); err == nil && p.Host != "" {
		return p.Host
	}
	return u
}

func sizeNote(n int64) string {
	if n <= 0 {
		return ""
	}
	return fmt.Sprintf(" (%.1f MiB)", float64(n)/1048576)
}

// nextHint says what happens after server bs[i] failed: the next candidate is tried, or nothing is left.
func nextHint(bs []config.Base, i int, what string) string {
	if i+1 < len(bs) {
		return fmt.Sprintf("; no harm done: %s %s next", what, bs[i+1].Name)
	}
	return ""
}
