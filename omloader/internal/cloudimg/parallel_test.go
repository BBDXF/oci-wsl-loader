package cloudimg

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestCatalogRunsResolversConcurrently: the resolvers must overlap. A serial
// catalog pays the SUM of every distributor's latency (69 s on a slow or
// half-blocked network); a concurrent one pays the slowest single distributor.
func TestCatalogRunsResolversConcurrently(t *testing.T) {
	files := fullCatalogFiles(t)
	fg := fixtureGetter(files)
	var mu sync.Mutex
	live, maxLive := 0, 0
	get := func(ctx context.Context, url string) ([]byte, error) {
		mu.Lock()
		live++
		if live > maxLive {
			maxLive = live
		}
		mu.Unlock()
		time.Sleep(60 * time.Millisecond)
		mu.Lock()
		live--
		mu.Unlock()
		return fg(ctx, url)
	}
	images, errs := Catalog(context.Background(), get)
	if len(errs) != 0 {
		t.Fatalf("errs = %v, want none (all fixtures present)", errs)
	}
	if maxLive < 2 {
		t.Fatalf("max %d concurrent document fetches: the resolvers ran serially", maxLive)
	}
	// same result as the (reference) serial run
	base, baseErrs := Catalog(context.Background(), fg)
	if len(baseErrs) != 0 || len(images) != len(base) {
		t.Fatalf("concurrent catalog differs: %d vs %d images", len(images), len(base))
	}
}

// TestCatalogResolverBudget: a distributor whose host never answers costs only
// itself: its resolver hits the budget and lands in errs, the other eight are
// unaffected — instead of every resolver waiting behind the dead one.
func TestCatalogResolverBudget(t *testing.T) {
	files := fullCatalogFiles(t)
	fg := fixtureGetter(files)
	base, _ := Catalog(context.Background(), fg)
	want := 0
	for _, im := range base {
		if im.Distro == "alpine" {
			want++
		}
	}
	// Alpine's CDN hangs: its first document blocks until the context fires.
	get := func(ctx context.Context, url string) ([]byte, error) {
		if strings.Contains(url, "alpinelinux") {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return fg(ctx, url)
	}
	old := ResolverBudget
	ResolverBudget = 300 * time.Millisecond
	defer func() { ResolverBudget = old }()
	t0 := time.Now()
	images, errs := Catalog(context.Background(), get)
	if el := time.Since(t0); el > 3*time.Second {
		t.Fatalf("took %s: the dead distributor must not drag the catalog along", el)
	}
	if len(errs) != 1 || errs["alpine"] == nil {
		t.Fatalf("errs = %v, want exactly alpine", errs)
	}
	if !strings.Contains(errs["alpine"].Error(), "300ms") {
		t.Errorf("errs[alpine] = %v, want the budget to be named", errs["alpine"])
	}
	if len(images) != len(base)-want {
		t.Errorf("len = %d, want %d (everything but alpine's %d)", len(images), len(base)-want, want)
	}
}
