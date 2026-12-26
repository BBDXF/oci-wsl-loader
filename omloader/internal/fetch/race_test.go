package fetch

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"omloader/internal/config"
)

// slowDoc sleeps then serves body — a distributor host behind a slow route (or a
// blocked one whose TCP connect hangs): it must not hold up the document.
func slowDoc(body string, d time.Duration) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(d)
		w.Write([]byte(body))
	}))
}

func fastDoc(body string, hits *int32) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits != nil {
			atomic.AddInt32(hits, 1)
		}
		w.Write([]byte(body))
	}))
}

// TestGetDocRacesCandidates: every candidate of a document is fetched
// concurrently and the first success wins. A quick mirror beats a slow
// official server instead of waiting out its full retry budget — the
// raw.githubusercontent.com case that made the wsl-distros catalog take 67 s.
func TestGetDocRacesCandidates(t *testing.T) {
	slow := slowDoc("from slow official", 400*time.Millisecond)
	defer slow.Close()
	var hits int32
	fast := fastDoc("from fast mirror", &hits)
	defer fast.Close()
	c := mkCfg(t, slow.URL)
	c.Sources["lxc-images"] = config.Source{Type: "cloud-images", URL: slow.URL, Mirror: "m",
		Servers: map[string]config.Mirror{"m": {URL: deadURL(), Rewrite: []config.Rewrite{{From: slow.URL + "/official/", To: fast.URL + "/mirror/"}}}}}
	f := newF(t, c, false)
	t0 := time.Now()
	b, err := f.GetDoc(context.Background(), slow.URL+"/official/CHECKSUM")
	if err != nil || string(b) != "from fast mirror" {
		t.Fatalf("%q %v: the fast mirror must win the race (sequentially the slow official would answer first)", b, err)
	}
	if el := time.Since(t0); el > 350*time.Millisecond {
		t.Fatalf("took %s: the candidates must run concurrently", el)
	}
	if atomic.LoadInt32(&hits) == 0 {
		t.Fatal("the mirror was never asked")
	}
}

// TestMetaDocRacesServers: the same for the per-server catalog path (WSL
// distros, simplestreams indexes): the first server delivering valid JSON
// wins, and a server answering garbage does not win the race.
func TestMetaDocRacesServers(t *testing.T) {
	slow := slowDoc(`{"from":"slow official"}`, 400*time.Millisecond)
	defer slow.Close()
	fast := fastDoc(`{"from":"fast mirror"}`, nil)
	defer fast.Close()
	f := newF(t, mkCfg(t, slow.URL, fast.URL), false)
	b, err := f.MetaDoc(context.Background(), "index.json")
	if err != nil || string(b) != `{"from":"fast mirror"}` {
		t.Fatalf("%q %v: the fastest valid server must win", b, err)
	}
	// garbage from the fast server: it is rejected per attempt, the slow valid one wins
	bad := fastDoc("not json {", nil)
	defer bad.Close()
	f = newF(t, mkCfg(t, slow.URL, bad.URL), false)
	b, err = f.MetaDoc(context.Background(), "index.json")
	if err != nil || string(b) != `{"from":"slow official"}` {
		t.Fatalf("%q %v: invalid JSON must not win the race", b, err)
	}
}

// TestMetaDocRacesConfiguredServers: the mirror selection governs the archives,
// not the tiny catalog document — every enabled server of the source races for
// it. The wsl-distros case: a region-gated preset mirror (jsDelivr) must not
// keep the document on a slow official host just because mirror is "official".
func TestMetaDocRacesConfiguredServers(t *testing.T) {
	slow := slowDoc(`{"from":"slow official"}`, 400*time.Millisecond)
	defer slow.Close()
	fast := fastDoc(`{"from":"cdn"}`, nil)
	defer fast.Close()
	c := mkCfg(t, slow.URL)
	c.Sources["lxc-images"] = config.Source{Type: "simplestreams", URL: slow.URL, Mirror: "official",
		Servers: map[string]config.Mirror{"cdn": {URL: fast.URL}}}
	f := newF(t, c, false)
	b, err := f.MetaDoc(context.Background(), "index.json")
	if err != nil || string(b) != `{"from":"cdn"}` {
		t.Fatalf("%q %v: the configured server must race the official one", b, err)
	}
}

// TestGetDocFailureIsRemembered: a document that failed everywhere is not
// raced again within MetaFailTTL — a dead host stops costing its retry budget
// on every catalog load. Once the server recovers, the success clears the
// marker and the positive cache takes over.
func TestGetDocFailureIsRemembered(t *testing.T) {
	var ok, hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		if atomic.LoadInt32(&ok) == 1 {
			w.Write([]byte("recovered"))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	f := newF(t, mkCfg(t, srv.URL), false)
	key := f.Source + "|doc|" + srv.URL + "/CHECKSUM"
	url := srv.URL + "/CHECKSUM"
	// failing everywhere: error + marker
	if _, err := f.GetDoc(context.Background(), url); err == nil {
		t.Fatal("want failure")
	}
	if !f.Cache.MetaFailed(key) {
		t.Fatal("failure not recorded")
	}
	// second load: the marker short-circuits, no network
	if _, err := f.GetDoc(context.Background(), url); err == nil {
		t.Fatal("want the remembered failure")
	}
	if n := atomic.LoadInt32(&hits); n != 1 {
		t.Fatalf("hits = %d, want 1: the marked failure must skip the network", n)
	}
	// the marker expires (simulated by removing it): the race runs again and
	// the recovered server's document is cached
	meta := filepath.Join(f.Cache.Dir, "meta")
	entries, err := os.ReadDir(meta)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".fail") {
			os.Remove(filepath.Join(meta, e.Name()))
		}
	}
	atomic.StoreInt32(&ok, 1)
	if b, err := f.GetDoc(context.Background(), url); err != nil || string(b) != "recovered" {
		t.Fatalf("%q %v", b, err)
	}
	if f.Cache.MetaFailed(key) {
		t.Fatal("success must clear the failure marker")
	}
	// positive cache: no network
	if b, err := f.GetDoc(context.Background(), url); err != nil || string(b) != "recovered" || atomic.LoadInt32(&hits) != 2 {
		t.Fatalf("%q %v hits=%d", b, err, atomic.LoadInt32(&hits))
	}
}

// TestMetaDocFailureIsRemembered: the per-server catalog path records failures
// the same way.
func TestMetaDocFailureIsRemembered(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		http.NotFound(w, r)
	}))
	defer srv.Close()
	f := newF(t, mkCfg(t, srv.URL), false)
	if _, err := f.MetaDoc(context.Background(), "index.json"); err == nil {
		t.Fatal("want failure")
	}
	if !f.Cache.MetaFailed(f.Source + "|index.json") {
		t.Fatal("failure not recorded")
	}
	if _, err := f.MetaDoc(context.Background(), "index.json"); err == nil {
		t.Fatal("want the remembered failure")
	}
	if n := atomic.LoadInt32(&hits); n != 1 {
		t.Fatalf("hits = %d, want 1", n)
	}
}

// TestGetDocStaleCacheWhenAllFail: every candidate fails but a stale cached
// copy exists: the cache is used (the list may be out of date), not an error.
func TestGetDocStaleCacheWhenAllFail(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		http.NotFound(w, r)
	}))
	defer srv.Close()
	c := mkCfg(t, srv.URL)
	c.MirrorPolicy.CacheTTLHours = 24
	f := newF(t, c, false)
	key := f.Source + "|doc|" + srv.URL + "/CHECKSUM"
	if err := f.Cache.PutMeta(key, []byte("stale copy")); err != nil {
		t.Fatal(err)
	}
	meta := filepath.Join(f.Cache.Dir, "meta")
	entries, err := os.ReadDir(meta)
	if err != nil || len(entries) != 1 {
		t.Fatalf("meta dir: %v %v", entries, err)
	}
	old := time.Now().Add(-72 * time.Hour)
	if err := os.Chtimes(filepath.Join(meta, entries[0].Name()), old, old); err != nil {
		t.Fatal(err)
	}
	b, err := f.GetDoc(context.Background(), srv.URL+"/CHECKSUM")
	if err != nil || string(b) != "stale copy" {
		t.Fatalf("%q %v: the stale cache must carry the day", b, err)
	}
	if atomic.LoadInt32(&hits) == 0 {
		t.Fatal("the server should still have been tried")
	}
}
