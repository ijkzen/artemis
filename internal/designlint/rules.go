package main

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"path/filepath"
	"strings"
)

// spacingScale is the 4/8 ladder DESIGN.md §4.1 fixes for every client UI
// source. The set is the ratchet's, migrated unchanged.
var spacingScale = map[string]bool{
	"0": true, "2": true, "4": true, "6": true, "8": true, "10": true,
	"12": true, "16": true, "20": true, "24": true, "32": true, "40": true,
	"48": true, "64": true,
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

// colorConstructors are the raw color spellings. Only the theme's token
// files may use them; a view reaches a color through a token.
var colorConstructors = map[string]bool{"Hex": true, "RGB": true, "RGBA": true}

// tokenFiles are the files allowed to spell raw colors: the files whose
// job includes defining the tokens themselves — the theme, the tooltips,
// the mention badges' and the terminal's own palettes.
var tokenFiles = map[string]bool{
	"internal/clientui/theme.go":   true,
	"internal/clientui/tooltip.go": true,
	"internal/clientui/mention.go": true,
	"internal/ui/terminal.go":      true,
}

// fontSizeScale is the type scale DESIGN.md §3.1's roles admit across both
// platforms: metadata 11–12, secondary 12–14, body 13–17, emphasis 15–16,
// block 18, empty state 20–22, page 22–28, display 28–34. A size built from
// the scale — FontSize(13 * scale) — is an expression, not a literal, and
// is not checked here.
var fontSizeScale = map[string]bool{
	"11": true, "12": true, "13": true, "14": true, "15": true, "16": true,
	"17": true, "18": true, "20": true, "22": true, "28": true, "34": true,
}

// sharedContainer pins one construction site of the measured design spec:
// the file and function that build it, the spacing/size call, and the exact
// argument source at each position. The shared builders carry the values
// the old per-page geometry tests asserted; pages go through these
// containers, so the rule set does not grow with the pages. Editing a
// pinned expression fails the anchor first, which makes the change a
// conscious review.
type sharedContainer struct {
	file   string
	fn     string   // the enclosing function, receiver-qualified
	method string   // the spacing or size call
	args   []string // each argument's source, in order
	what   string   // the site's name for the message
}

// sharedContainers are the pinned construction sites: the shell's shared
// containers and the shared builders whose constants carry the measured
// spec.
var sharedContainers = []sharedContainer{
	{
		file:   "internal/ui/settings.go",
		fn:     "(*Desktop).settingsPage",
		method: "Padding",
		args:   []string{"clientui.SettingsPanelInset", "clientui.SettingsPanelInset", "clientui.SettingsPanelInset", "0"},
		what:   "the settings pane's edge inset",
	},
	{
		file:   "internal/mobileui/settings.go",
		fn:     "(*Mobile).settingsSheet",
		method: "Padding",
		args:   []string{"clientui.Space4", "clientui.Space16", "clientui.Space16", "clientui.Space16"},
		what:   "the settings sheet's content inset",
	},
	{
		file:   "internal/mobileui/sessionpage.go",
		fn:     "(*Mobile).sessionPageView",
		method: "Padding",
		args:   []string{"0", "clientui.Space16"},
		what:   "the session page's content inset",
	},
	{
		file:   "internal/clientui/approval.go",
		fn:     "ApprovalCard",
		method: "Gap",
		args:   []string{"ApprovalSectionGap"},
		what:   "the approval card's section gap",
	},
	{
		file:   "internal/clientui/approval.go",
		fn:     "ApprovalCard",
		method: "Gap",
		args:   []string{"ApprovalRowGap"},
		what:   "the approval options list's row gap",
	},
	{
		file:   "internal/clientui/approval.go",
		fn:     "approvalOptionRow",
		method: "Padding",
		args:   []string{"ApprovalRowInsetY", "ApprovalRowInsetX"},
		what:   "the approval option row's inset",
	},
	{
		file:   "internal/clientui/approval.go",
		fn:     "approvalOptionRow",
		method: "Gap",
		args:   []string{"ApprovalRowGapX"},
		what:   "the approval option row's inline gap",
	},
	{
		file:   "internal/clientui/approval.go",
		fn:     "approvalFooter",
		method: "Padding",
		args:   []string{"0", "ApprovalRowInsetY"},
		what:   "the approval footer's inset",
	},
	{
		file:   "internal/clientui/question.go",
		fn:     "QuestionCard",
		method: "Gap",
		args:   []string{"QuestionRowGap"},
		what:   "the question options list's row gap",
	},
	{
		file:   "internal/clientui/question.go",
		fn:     "QuestionCard",
		method: "Gap",
		args:   []string{"QuestionRowGapX"},
		what:   "the question header's inline gap",
	},
	{
		file:   "internal/clientui/question.go",
		fn:     "questionOptionRow",
		method: "Padding",
		args:   []string{"QuestionRowInsetY", "QuestionRowInsetX"},
		what:   "the question option row's inset",
	},
	{
		file:   "internal/clientui/question.go",
		fn:     "questionOptionRow",
		method: "Width",
		args:   []string{"QuestionIndexWidth * scale"},
		what:   "the question index column's width",
	},
	{
		file:   "internal/clientui/question.go",
		fn:     "questionOtherRow",
		method: "Padding",
		args:   []string{"QuestionRowInsetY", "QuestionRowInsetX"},
		what:   "the question free-text row's inset",
	},
	{
		file:   "internal/clientui/transcript_view.go",
		fn:     "TranscriptTurnView",
		method: "Gap",
		args:   []string{"TranscriptTurnGap"},
		what:   "the transcript turn's gap",
	},
	{
		file:   "internal/clientui/transcript_view.go",
		fn:     "transcriptPromptRow",
		method: "Padding",
		args:   []string{"UserBubbleInsetY", "UserBubbleInsetX"},
		what:   "the prompt bubble's inset",
	},
	{
		file:   "internal/clientui/settings.go",
		fn:     "SettingsRow",
		method: "Padding",
		args:   []string{"SettingsRowInsetY", "SettingsRowInsetX"},
		what:   "the settings row's inset",
	},
	{
		file:   "internal/clientui/settings.go",
		fn:     "SettingsListRow",
		method: "Padding",
		args:   []string{"SettingsRowInsetY", "SettingsRowInsetX"},
		what:   "the settings list row's inset",
	},
}

// spacingViolations flags spacing literals off the scale. An argument that
// is not an integer literal — a named constant or an expression such as
// "13 * scale" — is not a literal to check.
func spacingViolations(file string, line int, call *ast.CallExpr, sel *ast.SelectorExpr) []violation {
	if !spacingMethods[sel.Sel.Name] {
		return nil
	}
	var out []violation
	for _, arg := range call.Args {
		lit, ok := arg.(*ast.BasicLit)
		if !ok || lit.Kind != token.INT || spacingScale[lit.Value] {
			continue
		}
		out = append(out, violation{
			rule: RuleSpacing, file: file, line: line,
			text: fmt.Sprintf("%s(%s) is off the spacing scale", sel.Sel.Name, lit.Value),
		})
	}
	return out
}

// colorViolations flags raw color spellings outside the token files.
func colorViolations(file string, line int, call *ast.CallExpr, sel *ast.SelectorExpr) []violation {
	if !colorConstructors[sel.Sel.Name] {
		return nil
	}
	pkg, ok := sel.X.(*ast.Ident)
	if !ok || pkg.Name != "ui" {
		return nil
	}
	if tokenFiles[filepath.ToSlash(file)] {
		return nil
	}
	return []violation{{
		rule: RuleColor, file: file, line: line,
		text: fmt.Sprintf("raw color ui.%s(%s): use a theme token or record a reviewed waiver",
			sel.Sel.Name, argsText(call)),
	}}
}

// fontSizeViolations flags integer font sizes off the type scale. A glyph
// size on ui.Icon is exempt: the scale governs text, and an icon's glyph
// sizes to its control.
func fontSizeViolations(file string, line int, call *ast.CallExpr, sel *ast.SelectorExpr) []violation {
	if sel.Sel.Name != "FontSize" || len(call.Args) != 1 {
		return nil
	}
	lit, ok := call.Args[0].(*ast.BasicLit)
	if !ok || lit.Kind != token.INT || fontSizeScale[lit.Value] || iconGlyph(call) {
		return nil
	}
	return []violation{{
		rule: RuleFontSize, file: file, line: line,
		text: fmt.Sprintf("FontSize(%s) is off the type scale", lit.Value),
	}}
}

// iconGlyph reports whether the call sizes an icon's glyph: the method
// chain roots at a ui.Icon call.
func iconGlyph(call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	expr := sel.X
	for {
		e, ok := expr.(*ast.CallExpr)
		if !ok {
			return false
		}
		fun, ok := e.Fun.(*ast.SelectorExpr)
		if !ok {
			return false
		}
		pkg, ok := fun.X.(*ast.Ident)
		if !ok {
			// A method on another chain step; keep unwrapping.
			expr = fun.X
			continue
		}
		return pkg.Name == "ui" && fun.Sel.Name == "Icon"
	}
}

// anchorMatches reports whether one call satisfies one anchor: same method,
// each argument's source equal, position by position.
func anchorMatches(anchor sharedContainer, sel *ast.SelectorExpr, call *ast.CallExpr) bool {
	if sel.Sel.Name != anchor.method || len(call.Args) != len(anchor.args) {
		return false
	}
	for i, arg := range call.Args {
		if types.ExprString(arg) != anchor.args[i] {
			return false
		}
	}
	return true
}

// anchorText is the message an unsatisfied anchor reports.
func anchorText(anchor sharedContainer) string {
	return fmt.Sprintf("%s is missing or changed: want %s(%s)", anchor.what, anchor.method, strings.Join(anchor.args, ", "))
}

// argsText renders a call's arguments as source, the stable fragment a
// waiver matches on.
func argsText(call *ast.CallExpr) string {
	parts := make([]string, 0, len(call.Args))
	for _, arg := range call.Args {
		parts = append(parts, types.ExprString(arg))
	}
	return strings.Join(parts, ", ")
}
