// Command designlint checks the client UI sources against the design
// system's machine-checkable rules: spacing literals on the 4/8 scale, no
// raw colors outside the theme's token files, font sizes within the type
// scale, and the shared containers' edge insets intact. The rule set is
// fixed: a page can grow without growing the checks, because the rules run
// over every scanned file and anchor on the shared containers every page
// goes through.
//
// A case the design accepts on review carries an allow directive in the
// offending function's doc comment —
//
//	designlint:allow raw-color: the reference's scrim
//
// — which waives that rule inside that function only. A directive whose
// rules no longer fire fails the run, so allows may only shrink, and they
// travel with the code they forgive.
package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

func main() {
	if err := run(os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// scanRoots are the client UI layers, from the repository root the
// makefile runs from.
var scanRoots = []string{"internal/ui", "internal/clientui", "internal/mobileui"}

// run lints every scanned root and prints one line per surviving
// violation. A non-nil error means the run failed.
func run(out io.Writer) error {
	var violations []violation
	satisfied := map[int]bool{}
	for _, root := range scanRoots {
		files, err := filepath.Glob(filepath.Join(root, "*.go"))
		if err != nil {
			return fmt.Errorf("list %s: %w", root, err)
		}
		for _, file := range files {
			if strings.HasSuffix(file, "_test.go") || strings.HasSuffix(file, "_bench_test.go") {
				continue
			}
			violations = append(violations, lintFile(file, sharedContainers, satisfied)...)
		}
	}
	sort.Slice(violations, func(i, j int) bool {
		if violations[i].file != violations[j].file {
			return violations[i].file < violations[j].file
		}
		if violations[i].line != violations[j].line {
			return violations[i].line < violations[j].line
		}
		return violations[i].text < violations[j].text
	})
	for _, v := range violations {
		_ = v.print(out)
	}
	if len(violations) > 0 {
		return fmt.Errorf("designlint: %d violation(s)", len(violations))
	}
	return nil
}

// lintFile parses one source file, runs every rule over its functions,
// applies each function's allow directives, and reports the anchors this
// file owns that the source no longer satisfies.
func lintFile(path string, anchors []sharedContainer, satisfied map[int]bool) []violation {
	fset := token.NewFileSet()
	source, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
	if err != nil {
		// A file the build rejects is lint's and the build's problem; say so
		// rather than pass silently.
		return []violation{{rule: "parse", file: path, line: 1, text: err.Error()}}
	}
	slash := filepath.ToSlash(path)
	var mine []int
	for i, anchor := range anchors {
		if filepath.ToSlash(anchor.file) == slash {
			mine = append(mine, i)
		}
	}
	lineOf := func(pos token.Pos) int { return fset.Position(pos).Line }
	anchorLines := map[int]int{}
	var violations []violation
	for _, decl := range source.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		fnName := funcName(fn)
		for _, i := range mine {
			if anchors[i].fn == fnName {
				anchorLines[i] = fset.Position(fn.Pos()).Line
			}
		}
		allows, findings := parseAllow(slash, fn.Doc, lineOf)
		violations = append(violations, findings...)
		var breaches []violation
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			selector, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			line := fset.Position(call.Pos()).Line
			for _, i := range mine {
				if anchors[i].fn == fnName && anchorMatches(anchors[i], selector, call) {
					satisfied[i] = true
				}
			}
			breaches = append(breaches, spacingViolations(slash, line, call, selector)...)
			breaches = append(breaches, colorViolations(slash, line, call, selector)...)
			breaches = append(breaches, fontSizeViolations(slash, line, call, selector)...)
			return true
		})
		for _, v := range breaches {
			if !allowed(allows, v.rule) {
				v.fn = fnName
				violations = append(violations, v)
			}
		}
		// A directive whose rule fired nothing anymore is stale: the breach
		// it forgave is fixed, so the comment must go too.
		reported := map[string]bool{}
		for _, a := range allows {
			for _, rule := range a.rules {
				key := fmt.Sprintf("%d\x00%s", a.line, rule)
				if reported[key] {
					continue
				}
				reported[key] = true
				if !fired(breaches, rule) {
					violations = append(violations, violation{
						rule: RuleDirective, file: slash, line: a.line, fn: fnName,
						text: fmt.Sprintf("stale %s for %s: %s; delete it", directivePrefix, rule, a.reason),
					})
				}
			}
		}
	}
	for _, i := range mine {
		if satisfied[i] {
			continue
		}
		line := anchorLines[i]
		if line == 0 {
			line = 1 // the anchor's function is gone entirely
		}
		violations = append(violations, violation{
			rule: RuleSharedContainer, file: slash, line: line,
			text: anchorText(anchors[i]),
		})
	}
	return violations
}

// allowed reports whether any directive in the function forgives the rule.
func allowed(allows []allow, rule string) bool {
	for _, a := range allows {
		for _, r := range a.rules {
			if r == rule {
				return true
			}
		}
	}
	return false
}

// fired reports whether the rule breached inside the function.
func fired(breaches []violation, rule string) bool {
	for _, v := range breaches {
		if v.rule == rule {
			return true
		}
	}
	return false
}

// funcName renders a declaration's name with its receiver, as the anchors
// name them.
func funcName(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return fn.Name.Name
	}
	if star, ok := fn.Recv.List[0].Type.(*ast.StarExpr); ok {
		if ident, ok := star.X.(*ast.Ident); ok {
			return fmt.Sprintf("(*%s).%s", ident.Name, fn.Name.Name)
		}
	}
	return fn.Name.Name
}

// violation is one rule breach, reported with its enclosing function so an
// allow directive can be placed on it.
type violation struct {
	rule string
	file string
	line int
	fn   string
	text string
}

// print writes one report line.
func (v violation) print(out io.Writer) error {
	_, err := fmt.Fprintf(out, "%s:%d: [%s] %s: %s\n", v.file, v.line, v.rule, v.fn, v.text)
	return err
}
