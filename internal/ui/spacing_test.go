package ui

import (
	"bufio"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// The spacing scale guard covers every client UI source, not only settings:
// the DESIGN.md §4.1 scale is a product rule, and a page cannot escape it by
// living outside settings/. Existing off-scale literals are recorded in
// testdata/layout_spacing_baseline.txt as a ratchet: a file may only shrink
// its count, and a new file must start clean.

var spacingScale = map[string]bool{
	"0": true, "2": true, "4": true, "6": true, "8": true, "10": true,
	"12": true, "16": true, "20": true, "24": true, "32": true, "40": true,
	"48": true, "64": true,
}

// spacingRoots maps each scan directory (relative to internal/ui) to the
// repository-relative prefix used in the baseline.
var spacingRoots = map[string]string{
	".":           "internal/ui",
	"../clientui": "internal/clientui",
	"../mobileui": "internal/mobileui",
}

// spacingMethods are every MyGo spacing setter. Gap and Padding are the
// common pair; the directional variants must not be a way around the scale.
var spacingMethods = map[string]bool{
	"Gap": true, "GapX": true, "GapY": true,
	"Margin": true, "MarginX": true, "MarginY": true,
	"MarginTop": true, "MarginRight": true, "MarginBottom": true, "MarginLeft": true,
	"MarginStart": true, "MarginEnd": true,
	"Padding": true, "PaddingX": true, "PaddingY": true,
	"PaddingTop": true, "PaddingRight": true, "PaddingBottom": true, "PaddingLeft": true,
	"PaddingStart": true, "PaddingEnd": true,
}

const spacingBaselinePath = "testdata/layout_spacing_baseline.txt"

// TestUISpacingUsesTheScale fails when a client UI file adds a Padding or Gap
// literal outside the scale. Run with ARTEMIS_UI_SPACING_BASELINE=update after
// removing legacy literals to lower the baseline; never raise it.
func TestUISpacingUsesTheScale(t *testing.T) {
	current := currentSpacingViolations(t)
	if os.Getenv("ARTEMIS_UI_SPACING_BASELINE") == "update" {
		// The baseline may only shrink. Refuse an update that would bless a
		// new literal, even when a developer asks for one.
		if _, err := os.Stat(spacingBaselinePath); err == nil {
			existing := readSpacingBaseline(t)
			for file, violations := range current {
				if len(violations) > existing[file] {
					t.Fatalf("%s would raise the ratchet from %d to %d; fix the literal instead:\n%s",
						file, existing[file], len(violations), strings.Join(violations, "\n"))
				}
			}
		}
		writeSpacingBaseline(t, current)
		return
	}
	baseline := readSpacingBaseline(t)
	currentFiles := make([]string, 0, len(current))
	for file := range current {
		currentFiles = append(currentFiles, file)
	}
	sort.Strings(currentFiles)
	for _, file := range currentFiles {
		violations := current[file]
		allowed, ok := baseline[file]
		if !ok {
			t.Errorf("%s adds %d off-scale spacing value(s), and has no baseline:\n%s",
				file, len(violations), strings.Join(violations, "\n"))
			continue
		}
		if len(violations) > allowed {
			t.Errorf("%s has %d off-scale spacing value(s), up from the baseline's %d:\n%s",
				file, len(violations), allowed, strings.Join(violations, "\n"))
		}
		if len(violations) < allowed {
			t.Errorf("%s has %d off-scale spacing value(s), down from the baseline's %d; lower the baseline to %d",
				file, len(violations), allowed, len(violations))
		}
	}
	baseFiles := make([]string, 0, len(baseline))
	for file := range baseline {
		baseFiles = append(baseFiles, file)
	}
	sort.Strings(baseFiles)
	for _, file := range baseFiles {
		if _, ok := current[file]; !ok {
			t.Errorf("%s is clean now; remove its baseline entry (was %d)", file, baseline[file])
		}
	}
}

// currentSpacingViolations maps each repo-relative source file to the literals
// it passes to Padding or Gap outside the spacing scale.
func currentSpacingViolations(t *testing.T) map[string][]string {
	t.Helper()
	current := make(map[string][]string)
	for root, prefix := range spacingRoots {
		files, err := filepath.Glob(filepath.Join(root, "*.go"))
		if err != nil {
			t.Fatalf("list %s: %v", root, err)
		}
		for _, file := range files {
			if strings.HasSuffix(file, "_test.go") {
				continue
			}
			key := filepath.ToSlash(filepath.Join(prefix, filepath.Base(file)))
			if violations := spacingViolations(t, file); len(violations) > 0 {
				current[key] = violations
			}
		}
	}
	return current
}

// spacingViolations parses one source file and collects its off-scale
// Padding/Gap arguments.
func spacingViolations(t *testing.T, file string) []string {
	t.Helper()
	fset := token.NewFileSet()
	source, err := parser.ParseFile(fset, file, nil, 0)
	if err != nil {
		t.Fatalf("%s: %v", file, err)
	}
	var out []string
	ast.Inspect(source, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		selector, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || !spacingMethods[selector.Sel.Name] {
			return true
		}
		for _, arg := range call.Args {
			literal, ok := arg.(*ast.BasicLit)
			if !ok || literal.Kind != token.INT || spacingScale[literal.Value] {
				continue
			}
			out = append(out, fmt.Sprintf("  %s:%d: %s(%s)",
				file, fset.Position(literal.Pos()).Line, selector.Sel.Name, literal.Value))
		}
		return true
	})
	return out
}

// readSpacingBaseline parses "path count" lines, ignoring comments and blanks.
func readSpacingBaseline(t *testing.T) map[string]int {
	t.Helper()
	baseline := make(map[string]int)
	file, err := os.Open(spacingBaselinePath)
	if err != nil {
		t.Fatalf("open the spacing baseline: %v", err)
	}
	defer func() {
		if err := file.Close(); err != nil {
			t.Errorf("close the spacing baseline: %v", err)
		}
	}()
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 2 {
			t.Fatalf("malformed spacing baseline line: %q", line)
		}
		count, err := strconv.Atoi(fields[1])
		if err != nil {
			t.Fatalf("malformed spacing baseline count: %q", line)
		}
		baseline[fields[0]] = count
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("read the spacing baseline: %v", err)
	}
	return baseline
}

// writeSpacingBaseline rewrites the ratchet from the current tree. It is only
// reached with ARTEMIS_UI_SPACING_BASELINE=update.
func writeSpacingBaseline(t *testing.T, current map[string][]string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(spacingBaselinePath), 0o755); err != nil {
		t.Fatalf("create the baseline directory: %v", err)
	}
	names := make([]string, 0, len(current))
	for name := range current {
		names = append(names, name)
	}
	sort.Strings(names)
	var body strings.Builder
	body.WriteString("# Off-scale Padding/Gap literals that predate the layout guard.\n")
	body.WriteString("# This ratchet may only shrink: fix a literal and lower its count.\n")
	for _, name := range names {
		fmt.Fprintf(&body, "%s %d\n", name, len(current[name]))
	}
	if err := os.WriteFile(spacingBaselinePath, []byte(body.String()), 0o644); err != nil {
		t.Fatalf("write the spacing baseline: %v", err)
	}
}
