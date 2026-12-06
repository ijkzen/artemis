package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/ijkzen/artemis/internal/config"
)

// runImport parses the import flags, selects at least one scope, opens the
// credential store when asked, and exits 1 when conflicts need --force.
func TestRunImportUsageRequiresScope(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(t.TempDir(), "cfg"))

	if code := runImport([]string{}); code != 2 {
		t.Errorf("no scope exit = %d, want 2", code)
	}
	if code := runImport([]string{"--workspace", filepath.Join(t.TempDir(), "missing")}); code != 2 {
		t.Errorf("missing workspace exit = %d, want 2", code)
	}
}

func TestRunImportJSONReport(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	configHome := filepath.Join(t.TempDir(), "cfg")
	t.Setenv("XDG_CONFIG_HOME", configHome)
	t.Setenv("XDG_DATA_HOME", filepath.Join(t.TempDir(), "data"))

	opencode := filepath.Join(configHome, "opencode")
	if err := os.MkdirAll(filepath.Join(opencode, "agent"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(opencode, "opencode.json"),
		[]byte(`{"agent": {"review": {"description": "Reviews", "prompt": "Review it."}}}`), 0o600); err != nil {
		t.Fatalf("write opencode.json: %v", err)
	}
	if err := os.WriteFile(filepath.Join(opencode, "agent", "reviewer.md"),
		[]byte("---\ndescription: Reviews files\n---\nReview them.\n"), 0o600); err != nil {
		t.Fatalf("write agent: %v", err)
	}

	output := ""
	code := 0
	report := config.OpenCodeImportReport{}
	code, output = captureStdout(t, func() int { return runImport([]string{"--global", "--json"}) })
	if code != 0 {
		t.Errorf("clean import exit = %d, want 0", code)
	}
	if err := json.Unmarshal([]byte(output), &report); err != nil {
		t.Fatalf("decode report %q: %v", output, err)
	}
	if !report.Global || len(report.Written) == 0 {
		t.Errorf("report = %+v", report)
	}

	// A conflicting definition turns the exit code to 1. The Artemis config
	// home is the platform UserConfigDir, not XDG_CONFIG_HOME.
	userConfig, err := os.UserConfigDir()
	if err != nil {
		t.Fatalf("UserConfigDir: %v", err)
	}
	artemisHome := filepath.Join(userConfig, "artemis")
	if err := os.MkdirAll(filepath.Join(artemisHome, "agents"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(artemisHome, "agents", "reviewer.md"),
		[]byte("---\ndescription: Different\n---\nOther.\n"), 0o600); err != nil {
		t.Fatalf("write conflicting target: %v", err)
	}
	report = config.OpenCodeImportReport{}
	code, output = captureStdout(t, func() int { return runImport([]string{"--global", "--json"}) })
	if code != 1 {
		t.Errorf("conflict exit = %d, want 1", code)
	}
	if err := json.Unmarshal([]byte(output), &report); err != nil {
		t.Fatalf("decode conflict report %q: %v", output, err)
	}
	if len(report.Conflicts) != 1 || report.Conflicts[0].ID != "reviewer" {
		t.Errorf("conflict report = %+v", report)
	}
}
