package config_test

import (
	"path/filepath"
	"testing"

	"github.com/ijkzen/artemis/internal/config"
)

// Defaults and recursive project merging of compaction policy keys follow V2.
func TestCompactionPolicyDefaultsAndProjectMerge(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	defaults := config.DefaultSettings().Compaction
	if defaults.Auto == nil || !*defaults.Auto || defaults.Keep.Tokens == nil || *defaults.Keep.Tokens != 15_000 || defaults.Buffer != nil {
		t.Fatalf("default compaction settings = %+v, want auto=true keep=15000 buffer=nil", defaults)
	}

	writeFile(t, filepath.Join(f.configHome, "artemis.json"), `{
		"compaction": {"auto": false, "buffer": 20000, "keep": {"tokens": 8000}}
	}`)
	workspace := t.TempDir()
	writeFile(t, filepath.Join(workspace, "artemis.json"), `{
		"compaction": {"keep": {"tokens": 3000}}
	}`)
	manager := newManager(t, f, config.Options{})
	resolved := manager.Resolve(workspace)

	if resolved.Settings.Compaction.Auto == nil || *resolved.Settings.Compaction.Auto {
		t.Error("project keep override dropped global auto=false")
	}
	if resolved.Settings.Compaction.Buffer == nil || *resolved.Settings.Compaction.Buffer != 20000 {
		t.Error("project keep override dropped global buffer=20000")
	}
	if resolved.Settings.Compaction.Keep.Tokens == nil || *resolved.Settings.Compaction.Keep.Tokens != 3000 {
		t.Errorf("project keep.tokens = %+v, want 3,000", resolved.Settings.Compaction.Keep.Tokens)
	}
}

func TestCompactionPolicyValidationAndExplicitZero(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	writeFile(t, filepath.Join(f.configHome, "artemis.json"), `{
		"compaction": {"auto": true, "buffer": -1, "keep": {"tokens": 0, "extra": 1}, "type": "native"}
	}`)
	manager := newManager(t, f, config.Options{})
	resolved := manager.Global()
	compaction := resolved.Settings.Compaction
	if compaction.Auto == nil || !*compaction.Auto {
		t.Error("valid auto=true was lost")
	}
	if compaction.Buffer != nil {
		t.Errorf("negative buffer survived: %v", *compaction.Buffer)
	}
	if compaction.Keep.Tokens == nil || *compaction.Keep.Tokens != 0 {
		t.Errorf("explicit keep.tokens=0 was replaced by default: %+v", compaction.Keep.Tokens)
	}
	wantPaths := map[string]bool{"compaction.buffer": false, "compaction.keep.extra": false, "compaction.type": false}
	for _, d := range resolved.Diagnostics {
		if _, ok := wantPaths[d.Path]; ok {
			wantPaths[d.Path] = true
		}
	}
	for path, found := range wantPaths {
		if !found {
			t.Errorf("missing diagnostic for %s: %+v", path, resolved.Diagnostics)
		}
	}
}
