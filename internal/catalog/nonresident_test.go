package catalog_test

import (
	"context"
	"runtime"
	"runtime/debug"
	"testing"

	"github.com/ijkzen/artemis/internal/catalog"
)

// Invariant: running Models listings, Lookups, and cross-provider Recommend
// (which materializes a transient snapshot for matching) leaves NO resident
// catalog Model/Snapshot tree behind once the call's results go out of scope
// and GC runs — retained heap stays within a tiny pin/metadata budget.
func TestCatalogServiceLeavesNoResidentModelTree(t *testing.T) {
	// Not parallel: measures process-wide runtime.MemStats.
	ctx := context.Background()
	service, err := catalog.New(catalog.Options{
		Dir:            t.TempDir(),
		DisableRefresh: true,
		Getenv:         func(string) string { return "" },
		Config:         configuredProvider("anthropic", "anthropic-messages", "https://api.anthropic.com"),
		Providers: func(context.Context, string) ([]catalog.Status, error) {
			return []catalog.Status{{
				ID: "anthropic", Protocol: "anthropic-messages",
				BaseURL: "https://api.anthropic.com", Available: true,
			}}, nil
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	ref, err := catalog.ParseReference("anthropic/claude-sonnet-5")
	if err != nil {
		t.Fatalf("ParseReference: %v", err)
	}
	forceGC := func() {
		runtime.GC()
		debug.FreeOSMemory()
		runtime.GC()
		debug.FreeOSMemory()
	}
	heapNow := func() uint64 {
		forceGC()
		var ms runtime.MemStats
		runtime.ReadMemStats(&ms)
		return ms.HeapAlloc
	}

	// Isolated work function so returned slices/maps go out of scope on return.
	work := func() {
		for i := 0; i < 5; i++ {
			list, err := service.Models(ctx, catalog.ListRequest{IncludeUnavailable: true})
			if err != nil {
				t.Fatalf("Models: %v", err)
			}
			if len(list.Models) == 0 {
				t.Fatal("Models returned no anthropic models from embedded catalog")
			}
			if _, _, err := service.Lookup(ctx, "", ref); err != nil {
				t.Fatalf("Lookup: %v", err)
			}
			rec := service.Recommend("claude-sonnet-5", "anthropic", "anthropic-messages")
			if !rec.Matched {
				t.Fatal("Recommend failed to match embedded model")
			}
			_ = service.ProviderEnv("openai")
			_, _ = service.ProviderDefaults("anthropic")
		}
	}

	work() // warm once so pin/map sizes are represented in baseline
	h0 := heapNow()
	work()
	h1 := heapNow()

	const budgetBytes = 2 * 1024 * 1024 // 2 MiB; old resident embedded snapshot alone was ~11.5 MB
	if delta := int64(h1) - int64(h0); delta > budgetBytes {
		t.Fatalf("retained heap grew by %.2f MiB after catalog calls; expected no resident catalog tree (<2 MiB, pins map only)", float64(delta)/(1024*1024))
	}
}
