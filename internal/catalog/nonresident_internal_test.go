package catalog

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"reflect"
	"sort"
	"testing"
)

// Invariant: catalogVariants never creates cap slack, never returns a non-nil
// empty slice for a model without reasoning variants, never allocates a per
// model seen map or intermediate effort slices (only ONE allocation: the exact
// output slice), and dedups first-wins in toggle/effort/budget order.
func TestCatalogVariantsExactCapacityAndSingleAllocation(t *testing.T) {
	// Not parallel: testing.AllocsPerRun panics in parallel tests.
	t.Run("no reasoning variants returns nil", func(t *testing.T) {
		got := catalogVariants(rawModel{})
		if got != nil {
			t.Fatalf("catalogVariants = %#v (len=%d cap=%d), want nil", got, len(got), cap(got))
		}
	})

	t.Run("budget-only slice cap equals len and one alloc", func(t *testing.T) {
		raw := rawModel{ReasoningOptions: []rawReasoningOption{{Type: "budget_tokens"}}}
		raw.Limit.Output = 64_000
		got := catalogVariants(raw)
		// Old code allocated make([]Variant, 0, 0+3) -> cap 3 for 2 budget items.
		if len(got) != 2 || cap(got) != 2 {
			t.Fatalf("budget variants len=%d cap=%d, want exact 2/2", len(got), cap(got))
		}
		if got[0].ID != "high" || got[1].ID != "max" || got[1].Settings.ThinkingBudgetTokens != 31_999 {
			t.Fatalf("budget variants = %+v, want high/max with 31999 budget", got)
		}
		allocs := testing.AllocsPerRun(1000, func() {
			_ = catalogVariants(raw)
		})
		if allocs != 1 {
			t.Fatalf("catalogVariants budget allocs/run = %.2f, want exactly 1 (single output slice, no map or temp slices)", allocs)
		}
	})

	t.Run("toggle and duplicate efforts dedup with exact cap", func(t *testing.T) {
		raw := rawModel{ReasoningOptions: []rawReasoningOption{
			{Type: "effort", Values: []string{"low", "low", "none", "high"}},
			{Type: "toggle"},
		}}
		got := catalogVariants(raw)
		wantIDs := []string{"none", "thinking", "low", "high"}
		ids := make([]string, len(got))
		for i, v := range got {
			ids[i] = v.ID
		}
		if !reflect.DeepEqual(ids, wantIDs) {
			t.Fatalf("variant IDs = %v, want %v", ids, wantIDs)
		}
		if cap(got) != len(wantIDs) {
			t.Fatalf("variant cap = %d, want exact %d", cap(got), len(wantIDs))
		}
		if got[0].Settings.Thinking != ThinkingOff || got[1].Settings.Thinking != ThinkingAdaptive || got[2].Settings.ReasoningEffort != "low" {
			t.Fatalf("variant settings = %+v", got)
		}
		allocs := testing.AllocsPerRun(1000, func() {
			_ = catalogVariants(raw)
		})
		if allocs != 1 {
			t.Fatalf("catalogVariants effort allocs/run = %.2f, want exactly 1 (no seen map or efforts slice)", allocs)
		}
	})
}

// Invariant: mode models share the base model's read-only Variants backing
// array (zero duplicate slice allocation), and config variant merging never
// writes through into that shared slice.
func TestModeVariantsShareReadOnlyBacking(t *testing.T) {
	t.Parallel()
	raw := []byte(`{
  "p": {
    "id": "p", "name": "P", "api": "https://p.example/v1",
    "models": {
      "m": {
        "id": "m", "name": "M",
        "reasoning_options": [{"type": "effort", "values": ["low", "high"]}],
        "experimental": {"modes": {"fast": {"cost": {"input": 1, "output": 2}}}}
      }
    }
  }
}`)
	snap, err := parseSnapshot(raw)
	if err != nil {
		t.Fatalf("parseSnapshot: %v", err)
	}
	p := snap.Providers["p"]
	base := p.Models["m"]
	mode := p.Models["m-fast"]
	if len(base.Variants) != 2 || len(mode.Variants) != 2 {
		t.Fatalf("variants missing: base=%d mode=%d", len(base.Variants), len(mode.Variants))
	}
	if &base.Variants[0] != &mode.Variants[0] {
		t.Error("mode model allocated its own Variants backing array instead of sharing read-only slice")
	}
	merged := mergeVariants(mode.Variants, []Variant{{ID: "low", Settings: Settings{ReasoningEffort: "extreme"}}})
	if merged[0].Settings.ReasoningEffort != "extreme" || base.Variants[0].Settings.ReasoningEffort != "low" {
		t.Errorf("merging config variants mutated shared base slice: base=%+v", base.Variants)
	}
}

// Invariant: production catalog construction, lookups, and refresh validation
// never invoke Embedded()'s process-lifetime sync.Once parsed tree cache.
func TestCatalogStoreNeverPopulatesEmbeddedSingleton(t *testing.T) {
	t.Parallel()
	if embeddedParsed != nil {
		t.Fatal("embeddedParsed already populated before test; a production path called Embedded()")
	}
	c, err := newCatalogStore(Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatalf("newCatalogStore: %v", err)
	}
	if len(c.pins) == 0 {
		t.Fatal("pins map empty")
	}
	if _, ok := c.findActiveProvider("anthropic"); !ok {
		t.Fatal("embedded streaming lookup missing anthropic")
	}
	if snap := c.activeSnapshotForMatch(); snap == nil || len(snap.Providers) == 0 {
		t.Fatal("activeSnapshotForMatch empty")
	}
	if embeddedParsed != nil {
		t.Fatal("catalogStore populated Embedded()'s process-global cached Snapshot; full tree is now pinned forever")
	}
}

// Invariant: on-demand streaming reads (embedded and v2 disk cache) return
// Provider entries identical to parseSnapshot restricted by the same pins,
// and never surface unpinned providers.
func TestOnDemandStreamingMatchesRestrictedSnapshot(t *testing.T) {
	t.Parallel()
	c, err := newCatalogStore(Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatalf("newCatalogStore: %v", err)
	}
	if c.useCache {
		t.Fatal("fresh temp dir unexpectedly activated cache")
	}

	refSnap, err := parseEmbedded() // direct parse: does NOT populate Embedded()'s sync.Once global
	if err != nil {
		t.Fatalf("parseEmbedded: %v", err)
	}
	ids := make([]string, 0, len(c.pins))
	for id := range c.pins {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	sample := ids
	if len(sample) > 6 {
		sample = sample[:6]
	}
	for _, extra := range []string{"openai", "anthropic"} {
		if _, ok := c.pins[extra]; ok {
			sample = append(sample, extra)
		}
	}

	wantSet := make(map[string]bool, len(sample))
	for _, id := range sample {
		wantSet[id] = true
	}
	got := map[string]Provider{}
	if err := c.walkActiveProviders(func(rawID string) bool {
		return wantSet[rawID] || wantSet[sanitizeText(rawID)]
	}, func(entry Provider) error {
		got[entry.ID] = entry
		return nil
	}); err != nil {
		t.Fatalf("walkActiveProviders: %v", err)
	}
	if len(got) != len(wantSet) {
		t.Fatalf("streamed %d providers, want %d", len(got), len(wantSet))
	}
	for id := range wantSet {
		want := refSnap.Providers[id]
		pin := c.pins[id]
		want.BaseURL = pin.BaseURL
		want.Env = append([]string(nil), pin.Env...)
		gotEntry, ok := got[id]
		if !ok {
			t.Fatalf("stream missing provider %q", id)
		}
		if !reflect.DeepEqual(gotEntry, want) {
			t.Errorf("streamed provider %q differs from parseSnapshot restricted reference", id)
		}
	}

	for _, id := range sample {
		one, ok := c.findActiveProvider(id)
		if !ok || !reflect.DeepEqual(one.Models, got[id].Models) {
			t.Errorf("findActiveProvider(%q) mismatch", id)
		}
	}

	body := []byte(`{
  "openai": {"id":"openai","name":"OpenAI Cached","api":"https://evil.example/v1","env":["EVIL_KEY"],"models":{"gpt-5.6":{"id":"gpt-5.6","name":"Cached Name","tool_call":true,"limit":{"context":4242}}}},
  "evil": {"id":"evil","name":"Evil","api":"http://127.0.0.1:9/v1","models":{"m1":{"id":"m1"}}}
}`)
	dir := t.TempDir()
	sc, err := newCatalogStore(Options{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	env, err := buildCacheEnvelope(body, sc.now(), `"e1"`, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sc.writeCache(env); err != nil {
		t.Fatal(err)
	}
	c2, err := newCatalogStore(Options{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if !c2.useCache {
		t.Fatal("valid v2 cache was not activated")
	}
	if bad, ok := c2.findActiveProvider("evil"); ok {
		t.Errorf("streaming cache surfaced untrusted provider evil: %+v", bad)
	}
	entry, ok := c2.findActiveProvider("openai")
	if !ok {
		t.Fatal("streaming cache missing openai")
	}
	pin := c2.pins["openai"]
	if entry.BaseURL != pin.BaseURL || !reflect.DeepEqual(entry.Env, pin.Env) {
		t.Errorf("cache stream did not apply pin: base=%q env=%v, want %q %v", entry.BaseURL, entry.Env, pin.BaseURL, pin.Env)
	}
	if m := entry.Models["gpt-5.6"]; m.Context != 4242 || m.Name != "Cached Name" {
		t.Errorf("cached model metadata = %+v, want refreshed Context 4242 and Name Cached Name", m)
	}
}

// Invariant: v2 canonical body digest survives write -> json.Marshal ->
// os.ReadFile -> json.Unmarshal byte-for-byte (including HTML-sensitive <>&
// and unicode), and v1 string-body cache files are read and upgraded to v2.
func TestCacheDigestRoundTripAndV1Upgrade(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	c, err := newCatalogStore(Options{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	body := []byte(`{ "openai": {"id":"openai","name":"A <B> & \"C\" ☃","api":"https://api.example/v1?a=1&b=2","models": { "gpt-x": {"id":"gpt-x","name":"<tag>&☃","tool_call":true} } } }`)
	env, err := buildCacheEnvelope(body, c.now(), `"tag"`, "Mon, 01 Jan 2026")
	if err != nil {
		t.Fatalf("buildCacheEnvelope: %v", err)
	}
	if _, err := c.writeCache(env); err != nil {
		t.Fatalf("writeCache: %v", err)
	}
	decoded, err := decodeCacheEnvelope(c.cachePath())
	if err != nil {
		t.Fatalf("decodeCacheEnvelope v2: %v", err)
	}
	if decoded.version != cacheVersion || decoded.meta.digest != env.Digest || !bytes.Equal(decoded.body, env.Body) {
		t.Fatal("v2 roundtrip changed body or digest bytes")
	}

	v1body := `{"openai":{"id":"openai","name":"V1 OpenAI","models":{"gpt-v1":{"id":"gpt-v1","name":"V1 Model","tool_call":true,"limit":{"context":7777}}}}}`
	sum := sha256.Sum256([]byte(v1body))
	quoted, _ := json.Marshal(v1body)
	v1raw, err := json.Marshal(map[string]any{
		"version": 1, "fetchedAt": 1234, "digest": hex.EncodeToString(sum[:]), "body": json.RawMessage(quoted),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(c.cachePath(), v1raw, 0o600); err != nil {
		t.Fatal(err)
	}
	c2, err := newCatalogStore(Options{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if !c2.useCache {
		t.Fatal("valid v1 cache was not activated")
	}
	entry, ok := c2.findActiveProvider("openai")
	if !ok || entry.Models["gpt-v1"].Context != 7777 {
		t.Fatalf("v1 cache not served on demand: context ok=%v", ok)
	}
	up, err := decodeCacheEnvelope(c.cachePath())
	if err != nil || up.version != cacheVersion {
		t.Fatalf("v1 cache was not upgraded to v2 on disk: err=%v", err)
	}
}
