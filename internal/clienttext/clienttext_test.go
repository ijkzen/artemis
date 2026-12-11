package clienttext

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"unicode"
)

// clientDirs are the shells and shared widgets the text lint scans, relative
// to this package.
var clientDirs = []string{"../ui", "../mobileui", "../clientui"}

// textCalls are the UI constructors whose argument at the index is text the
// user reads.
var textCalls = map[string]int{
	"Text":          1,
	"Button":        1,
	"PrimaryButton": 1,
	"MenuButton":    1,
	"Collapsible":   1,
	"TextInput":     0,
	"TextArea":      0,
}

// variadicTextCalls are constructors whose text arguments start at the index
// and run to the end.
var variadicTextCalls = map[string]int{"Tabs": 2}

// textMethods are element methods whose first argument is user-visible text.
var textMethods = map[string]bool{
	"Placeholder": true,
	"Label":       true,
	"Tooltip":     true,
}

// allowedTexts are literals that need no translation, each with the reason.
var allowedTexts = map[string]string{
	"Artemis": "product name",
	"MCP":     "protocol name",
	// Example values in settings forms: a command and an environment
	// variable name are not language.
	"npx\n-y\nserver": "example command",
	"OPENAI_API_KEY":  "example environment variable",
}

// TestClientTextIsLocalized is the guardrail against hardcoded chrome: every
// literal handed to a text-bearing UI call must go through the catalog. It
// parses the shells' sources, so it sees a new page the moment it is written.
func TestClientTextIsLocalized(t *testing.T) {
	var problems []string
	forEachClientFile(t, func(fset *token.FileSet, file *ast.File) {
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			for _, lit := range textLiterals(call) {
				value, err := strconv.Unquote(lit.Value)
				if err != nil || !needsTranslation(value) {
					continue
				}
				problems = append(problems,
					fset.Position(lit.Pos()).String()+": "+strconv.Quote(value))
			}
			return true
		})
	})
	if len(problems) > 0 {
		t.Fatalf("%d user-visible literals bypass the message catalog:\n  %s\n"+
			"Wrap each in msg(c, key, nil) and add the key to clienttext/locales.",
			len(problems), strings.Join(problems, "\n  "))
	}
}

// TestMessageKeysExist catches a msg call whose key is not in the catalog:
// the running app would show the key itself.
func TestMessageKeysExist(t *testing.T) {
	en := loadLocale(t, "en.json")
	var missing []string
	forEachClientFile(t, func(fset *token.FileSet, file *ast.File) {
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			ident, ok := call.Fun.(*ast.Ident)
			if !ok || (ident.Name != "msg" && ident.Name != "msgNow") || len(call.Args) == 0 {
				return true
			}
			lit, ok := stringLiteral(call.Args[0])
			if !ok {
				return true
			}
			key, _ := strconv.Unquote(lit.Value)
			if _, ok := en[key]; !ok {
				missing = append(missing, fset.Position(lit.Pos()).String()+": "+key)
			}
			return true
		})
	})
	if len(missing) > 0 {
		t.Fatalf("%d message keys are not in the catalog:\n  %s",
			len(missing), strings.Join(missing, "\n  "))
	}
}

// TestLocalesStayInSync keeps the written languages complete: the same keys
// in every file, no empty translation.
func TestLocalesStayInSync(t *testing.T) {
	en := loadLocale(t, "en.json")
	zh := loadLocale(t, "zh-Hans.json")
	for key := range en {
		if _, ok := zh[key]; !ok {
			t.Errorf("zh-Hans is missing %q", key)
		}
	}
	for key := range zh {
		if _, ok := en[key]; !ok {
			t.Errorf("zh-Hans has %q, which en does not", key)
		}
	}
	for key, value := range zh {
		if key != "@@locale" && strings.TrimSpace(value) == "" {
			t.Errorf("zh-Hans has an empty message for %q", key)
		}
	}
	if languages := Languages(); len(languages) < 2 {
		t.Errorf("the catalog registered %d languages, want at least 2: %v", len(languages), languages)
	}
}

// forEachClientFile parses every non-test Go file of the two shells.
func forEachClientFile(t *testing.T, fn func(fset *token.FileSet, file *ast.File)) {
	t.Helper()
	for _, dir := range clientDirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("read %s: %v", dir, err)
		}
		for _, entry := range entries {
			name := entry.Name()
			if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				continue
			}
			path := filepath.Join(dir, name)
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
			if err != nil {
				t.Fatalf("parse %s: %v", path, err)
			}
			fn(fset, file)
		}
	}
}

// textLiterals collects the string literals one call passes as user-visible
// text.
func textLiterals(call *ast.CallExpr) []*ast.BasicLit {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return nil
	}
	name := sel.Sel.Name
	if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "ui" {
		if index, ok := textCalls[name]; ok {
			if lit, ok := stringArg(call, index); ok {
				return []*ast.BasicLit{lit}
			}
			return nil
		}
		if start, ok := variadicTextCalls[name]; ok {
			var lits []*ast.BasicLit
			for _, arg := range call.Args[start:] {
				if lit, ok := stringLiteral(arg); ok {
					lits = append(lits, lit)
				}
			}
			return lits
		}
		return nil
	}
	if textMethods[name] {
		if lit, ok := stringArg(call, 0); ok {
			return []*ast.BasicLit{lit}
		}
	}
	return nil
}

// stringArg is the string literal at one argument index, if it is one.
func stringArg(call *ast.CallExpr, index int) (*ast.BasicLit, bool) {
	if index >= len(call.Args) {
		return nil, false
	}
	return stringLiteral(call.Args[index])
}

// stringLiteral reports whether the expression is a string literal.
func stringLiteral(expr ast.Expr) (*ast.BasicLit, bool) {
	lit, ok := expr.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return nil, false
	}
	return lit, true
}

// needsTranslation reports whether a literal carries words: symbols, spacing
// and allowed proper nouns do not need a catalog entry.
func needsTranslation(value string) bool {
	if _, ok := allowedTexts[value]; ok {
		return false
	}
	for _, r := range value {
		if unicode.IsLetter(r) {
			return true
		}
	}
	return false
}

// loadLocale reads one locale file into its key-value pairs.
func loadLocale(t *testing.T, name string) map[string]string {
	t.Helper()
	data, err := fs.ReadFile(localeFiles(), name)
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatalf("decode %s: %v", name, err)
	}
	out := make(map[string]string, len(raw))
	for key, value := range raw {
		if text, ok := value.(string); ok {
			out[key] = text
		}
	}
	return out
}
