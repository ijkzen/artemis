package clientui_test

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui"
)

// TestPairModelReferenceNeverEmitsOrphanVariant protects the pair invariant:
// a thought level without a model yields no reference at all, and default
// variants collapse to the bare model reference.
func TestPairModelReferenceNeverEmitsOrphanVariant(t *testing.T) {
	t.Parallel()
	cases := []struct {
		model, thought, want string
	}{
		{"p/m", "high", "p/m#high"},
		{"p/m", "", "p/m"},
		{"p/m", "default", "p/m"},
		{"", "high", ""},
		{"  ", "low", ""},
	}
	for _, tc := range cases {
		if got := clientui.PairModelReference(tc.model, tc.thought); got != tc.want {
			t.Errorf("PairModelReference(%q, %q) = %q, want %q", tc.model, tc.thought, got, tc.want)
		}
	}
}

// TestResolveLiveModelMatchesServerPriority protects the chip's displayed
// model+level resolution against the server's session/agent/default rules.
func TestResolveLiveModelMatchesServerPriority(t *testing.T) {
	t.Parallel()
	models := []clientui.ModelOption{
		{Reference: "p/ws", Title: "WS", ProviderID: "p", Levels: []string{"low", "high"}},
		{Reference: "p/a", Title: "Agent", ProviderID: "p", Levels: []string{"medium"}},
	}
	cases := []struct {
		name string
		in   clientui.LiveModelInput
		want string
	}{
		{
			name: "open session own manual pair wins over everything",
			in: clientui.LiveModelInput{
				SessionModel: "p/d#low", WorkspaceLast: "p/ws#high", AgentDefault: "p/a#medium", Models: models,
			},
			want: "p/d#low",
		},
		{
			name: "untouched historical session uses server resolved default, never later workspace pair or local agent preview",
			in: clientui.LiveModelInput{
				SessionModel: "", WorkspaceLast: "p/ws#high", AgentDefault: "p/a#medium", Models: models,
				ResolvedDefault: "p/cat#low", ResolvedDefaultReady: true,
			},
			want: "p/cat#low",
		},
		{
			name: "untouched session while server pending previews agent default not recent",
			in: clientui.LiveModelInput{
				SessionModel: "", AgentDefault: "p/a#medium", Models: models, ResolvedDefaultReady: false,
			},
			want: "p/a#medium",
		},
		{
			name: "draft with own pick uses it before workspace last pair",
			in: clientui.LiveModelInput{
				Draft: true, DraftModel: "p/a#medium", WorkspaceLast: "p/ws#high", AgentDefault: "p/a#medium", Models: models,
			},
			want: "p/a#medium",
		},
		{
			name: "draft without own pick uses workspace last pair verbatim",
			in: clientui.LiveModelInput{
				Draft: true, WorkspaceLast: "p/ws#high", AgentDefault: "p/a#medium", Models: models,
				ResolvedDefault: "p/cat#low", ResolvedDefaultReady: true,
			},
			want: "p/ws#high",
		},
		{
			name: "draft without workspace pair uses server resolved default when ready",
			in: clientui.LiveModelInput{
				Draft: true, WorkspaceLast: "", AgentDefault: "p/a#medium", Models: models,
				ResolvedDefault: "p/cat#low", ResolvedDefaultReady: true,
			},
			want: "p/cat#low",
		},
		{
			name: "draft without workspace pair previews agent default while server pending",
			in: clientui.LiveModelInput{
				Draft: true, WorkspaceLast: "", AgentDefault: "p/a#medium", Models: models,
			},
			want: "p/a#medium",
		},
		{
			name: "workspace last pair travels verbatim just like the server seed into session.model",
			in: clientui.LiveModelInput{
				Draft: true, WorkspaceLast: "p/ws#high", Models: models,
			},
			want: "p/ws#high",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := clientui.ResolveLiveModel(tc.in); got != tc.want {
				t.Errorf("ResolveLiveModel = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestModelPickerBodyInheritRowOnlyWhenConfigured renders the shared picker
// body directly to prove the composer (nil InheritRow) never mounts an inherit
// row while a settings body (non-nil InheritRow) shows one and applies "".
func TestModelPickerBodyInheritRowOnlyWhenConfigured(t *testing.T) {
	t.Parallel()
	models := []clientui.ModelOption{
		{Reference: "p/a", Title: "Alpha", ProviderID: "p", Levels: []string{"low", "high"}},
	}
	// Composer-shaped options: no InheritRow -> no inherit row, no Inherit text.
	composerState := &clientui.ModelPickerState{}
	composerCurrent := "p/a"
	tt := ui.NewTester(func(c *ui.Context) {
		ui.Column(c).Children(func() {
			clientui.ModelPickerBody(c, composerState, clientui.ModelPickerOptions{
				Models:    func() []clientui.ModelOption { return models },
				Current:   func() string { return composerCurrent },
				RowHeight: clientui.ModelPickerRowHeight,
				Apply:     func(string) { t.Error("composer body should not apply inherit") },
				Row:       func(clientui.ModelOption, bool) bool { return false },
			})
		})
	}, 360, 480)
	if hasAccessName(tt, "Inherit default") {
		t.Errorf("picker body without InheritRow mounted an inherit row")
	}

	// Settings-shaped options: InheritRow set -> row present, clicking applies "".
	settingsState := &clientui.ModelPickerState{}
	applied := ""
	settingsCurrent := "p/a#high"
	tt2 := ui.NewTester(func(c *ui.Context) {
		ui.Column(c).Children(func() {
			clientui.ModelPickerBody(c, settingsState, clientui.ModelPickerOptions{
				Models:  func() []clientui.ModelOption { return models },
				Current: func() string { return settingsCurrent },
				Apply: func(ref string) {
					applied = ref
					settingsCurrent = ref
				},
				RowHeight:  clientui.ModelPickerRowHeight,
				InheritRow: func(selected bool) bool { return clientui.MobileInheritRow(c, "Inherit default", selected, 32) },
				Row:        func(clientui.ModelOption, bool) bool { return false },
			})
		})
	}, 360, 480)
	info, ok := accessByName(tt2, "Inherit default")
	if !ok {
		t.Fatal("settings picker body with InheritRow is missing the inherit row")
	}
	tt2.ClickAt(info.Bounds.X+info.Bounds.W/2, info.Bounds.Y+info.Bounds.H/2)
	tt2.Frame()
	if applied != "" || settingsCurrent != "" {
		t.Errorf("clicking inherit applied %q (current %q), want empty pair reference", applied, settingsCurrent)
	}
}

func hasAccessName(tt *ui.Tester, name string) bool {
	_, ok := accessByName(tt, name)
	return ok
}

func accessByName(tt *ui.Tester, name string) (ui.AccessInfo, bool) {
	for _, info := range tt.AccessAll() {
		if info.Name == name && info.Bounds.W > 0 {
			return info, true
		}
	}
	return ui.AccessInfo{}, false
}

// TestModelResolutionStoreCoalescesAndCoolsDown proves one fetch per key at a
// time, cache hits after success, and a bounded retry cooldown after failure.
func TestModelResolutionStoreCoalescesAndCoolsDown(t *testing.T) {
	t.Parallel()
	var store clientui.ModelResolutionStore
	t0 := time.Unix(1_000, 0)
	if _, ok := store.Lookup("k"); ok {
		t.Fatal("empty store returned a cached value")
	}
	if !store.Begin("k", t0) {
		t.Fatal("first Begin was refused")
	}
	if store.Begin("k", t0) {
		t.Fatal("second Begin while in flight was allowed")
	}
	store.Complete("k", "p/m#high", true, t0)
	if v, ok := store.Lookup("k"); !ok || v != "p/m#high" {
		t.Fatalf("Lookup after Complete = %q (%v), want p/m#high", v, ok)
	}
	if store.Begin("k", t0.Add(time.Minute)) {
		t.Fatal("Begin for a cached key started another fetch")
	}

	if !store.Begin("k2", t0) {
		t.Fatal("Begin for fresh key k2 refused")
	}
	store.Complete("k2", "", false, t0)
	if _, ok := store.Lookup("k2"); ok {
		t.Fatal("failed fetch cached an empty value")
	}
	if store.Begin("k2", t0.Add(clientui.ModelResolutionRetryAfter-time.Second)) {
		t.Fatal("Begin inside failure cooldown was allowed")
	}
	if !store.Begin("k2", t0.Add(clientui.ModelResolutionRetryAfter+time.Second)) {
		t.Fatal("Begin after failure cooldown was refused")
	}
}
