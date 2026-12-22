package main

import (
	"fmt"
	"go/ast"
	"go/token"
	"strings"
)

// Rule names. A designlint:allow directive names one or more of these and
// the reason the design accepts the breach.
const (
	RuleSpacing         = "spacing-scale"
	RuleColor           = "raw-color"
	RuleFontSize        = "font-size-scale"
	RuleSharedContainer = "shared-container"
	// RuleDirective marks a malformed allow directive; it is never allowed
	// by another directive, because a tool-usage error must be fixed.
	RuleDirective = "design-directive"
)

// knownRules are the rules an allow directive may name; anything else is a
// directive error.
var knownRules = map[string]bool{
	RuleSpacing:         true,
	RuleColor:           true,
	RuleFontSize:        true,
	RuleSharedContainer: true,
}

// directivePrefix marks a doc-comment line as an allow directive:
//
//	designlint:allow <rule>[,<rule>...]: <reason>
//
// The directive waives its rules' violations inside the function the
// comment documents, and a directive whose rules no longer fire fails the
// run, so allows may only shrink and travel with the code they forgive.
const directivePrefix = "designlint:allow"

// allow is one parsed directive: the rules it forgives and the reason.
type allow struct {
	line   int
	rules  []string
	reason string
}

// parseAllow reads a doc comment group's allow directives and reports each
// malformed one as a finding. An unknown rule or an empty reason is a
// directive error, never a forgivable breach.
func parseAllow(file string, group *ast.CommentGroup, lineOf func(token.Pos) int) (allows []allow, findings []violation) {
	if group == nil {
		return nil, nil
	}
	for _, comment := range group.List {
		text := strings.TrimSpace(strings.TrimPrefix(comment.Text, "//"))
		if !strings.HasPrefix(text, directivePrefix) {
			continue
		}
		body := strings.TrimSpace(strings.TrimPrefix(text, directivePrefix))
		line := lineOf(comment.Pos())
		spec, reason, err := cutDirective(body)
		if err != nil {
			findings = append(findings, violation{
				rule: RuleDirective, file: file, line: line,
				text: fmt.Sprintf("malformed %s directive: %v", directivePrefix, err),
			})
			continue
		}
		a := allow{line: line, reason: strings.TrimSpace(reason)}
		for _, rule := range strings.Split(spec, ",") {
			rule = strings.TrimSpace(rule)
			if !knownRules[rule] {
				findings = append(findings, violation{
					rule: RuleDirective, file: file, line: line,
					text: fmt.Sprintf("%s names the unknown rule %q; known rules: %s",
						directivePrefix, rule, strings.Join(knownRuleNames(), ", ")),
				})
				continue
			}
			a.rules = append(a.rules, rule)
		}
		if len(a.rules) > 0 {
			allows = append(allows, a)
		}
	}
	return allows, findings
}

// cutDirective splits "rule[,rule…]: reason". The reason is required: an
// allow without a written justification is not an allow.
func cutDirective(body string) (string, string, error) {
	spec, reason, ok := strings.Cut(body, ":")
	if !ok {
		return "", "", fmt.Errorf("the reason is missing: %s(<rule>: \"why\")", directivePrefix)
	}
	if strings.TrimSpace(reason) == "" {
		return "", "", fmt.Errorf("the reason is empty: %s(<rule>: \"why\")", directivePrefix)
	}
	if strings.TrimSpace(spec) == "" {
		return "", "", fmt.Errorf("no rule named: %s(<rule>: \"why\")", directivePrefix)
	}
	return spec, reason, nil
}

// knownRuleNames lists the rule names for the unknown-rule message.
func knownRuleNames() []string {
	return []string{RuleSpacing, RuleColor, RuleFontSize, RuleSharedContainer}
}
