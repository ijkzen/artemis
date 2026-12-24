// Package permission is the visible permission gate. It evaluates ordered
// {action, resource, effect} rules, keeps pending asks in memory, resolves the
// first reply, and saves durable workspace-scoped allow rules on "always".
//
// The gate is a guardrail, not a sandbox: an approved action runs with the
// server's authority.
package permission

import (
	"strings"
)

// Effect is a rule's outcome.
type Effect string

// Rule effects.
const (
	Allow Effect = "allow"
	Ask   Effect = "ask"
	Deny  Effect = "deny"
)

// Layer names where a rule came from. The evaluator applies layers in this
// order and the last matching rule wins across all of them.
type Layer int

// Rule layers, in evaluation order.
const (
	LayerBase Layer = iota
	LayerGlobal
	LayerProject
	LayerAgent
)

// Action names a permission action. Actions are open strings so a new tool
// does not need a protocol change; the constant set names the built-ins.
// Every MCP tool uses its model-visible <server>_<tool> name as its action, so
// an MCP call and its approval rule share one identifier.
const (
	ActionAll               = "*"
	ActionRead              = "read"
	ActionEdit              = "edit"
	ActionShell             = "shell"
	ActionExternalDirectory = "external_directory"
	// ActionGlob and ActionGrep check the search pattern (saved rule "*");
	// both tools also check ActionRead on the search root and
	// ActionExternalDirectory when the root is external.
	ActionGlob     = "glob"
	ActionGrep     = "grep"
	ActionSubagent = "subagent"
	ActionSkill    = "skill"
	ActionQuestion = "question"
	ActionTodo     = "todo"
	// Automation tool actions. Create, update, and delete ask by default;
	// list and pause-self stay on the base allow. CronPauseSelf only pauses
	// the automation whose run the model is in.
	ActionAutomationRead   = "automation.read"
	ActionAutomationCreate = "automation.create"
	ActionAutomationUpdate = "automation.update"
	ActionAutomationDelete = "automation.delete"
	ActionAutomationPause  = "automation.pause"
	// ActionMCPListResources names the built-in tool that lists resources and
	// resource templates from MCP servers. It checks one permission per server
	// (resource = server name) so per-server rules apply.
	ActionMCPListResources = "mcp_list_resources"
	// ActionMCPReadResource names the built-in tool that reads one MCP
	// resource. Its resource is "<server>:<uri>", so "<server>:*" is a valid
	// rule.
	ActionMCPReadResource = "mcp_read_resource"
)

// Reason is why a resource became ask. It travels on the pending request.
type Reason string

// Ask reasons.
const (
	ReasonDefault           Reason = "default"
	ReasonRule              Reason = "rule"
	ReasonSensitiveFile     Reason = "sensitive_file"
	ReasonExternalDirectory Reason = "external_directory"
	ReasonUnanalyzable      Reason = "unanalyzable"
	ReasonRequired          Reason = "required"
	// ReasonMCPTool marks an MCP tool call, which asks by default because no
	// base rule allows it.
	ReasonMCPTool Reason = "mcp_tool"
	// ReasonMCPChanged marks an MCP tool whose definition changed after it was
	// approved. The runtime forces the ask; the reason explains it.
	ReasonMCPChanged Reason = "mcp_changed"
)

// Rule is one ordered permission statement.
type Rule struct {
	Action   string
	Resource string
	Effect   Effect
	Layer    Layer
	// Sensitive marks a built-in credential-file ask. It changes the ask's
	// reason to sensitive_file; it does not change the effect.
	Sensitive bool
}

// Matches reports whether the rule applies to action and resource. Both are
// wildcard patterns, as in OpenCode: a pattern matches the whole value; "*"
// matches any run of characters including "/", and "?" matches one character.
func (r Rule) Matches(action string, candidates []string, foldCase bool) bool {
	if !matchPattern(r.Action, action, false) {
		return false
	}
	for _, candidate := range candidates {
		if matchPattern(r.Resource, candidate, foldCase) {
			return true
		}
	}
	return false
}

// matchPattern reports whether value matches pattern. A pattern ending in
// " *" also matches the bare prefix, so "git status *" covers "git status".
// Backslashes are normalized to "/" in both sides, like OpenCode's wildcard.
func matchPattern(pattern, value string, foldCase bool) bool {
	pattern, value = strings.ReplaceAll(pattern, `\`, "/"), strings.ReplaceAll(value, `\`, "/")
	if foldCase {
		pattern, value = strings.ToLower(pattern), strings.ToLower(value)
	}
	if strings.HasSuffix(pattern, " *") && value == pattern[:len(pattern)-2] {
		return true
	}
	return wildcard(pattern, value)
}

// wildcard matches pattern against value with "*" and "?" wildcards. "*"
// matches zero or more characters, including "/".
func wildcard(pattern, value string) bool {
	p, v := []rune(pattern), []rune(value)
	pi, vi := 0, 0
	star, starMatch := -1, 0
	for vi < len(v) {
		switch {
		case pi < len(p) && (p[pi] == '?' || p[pi] == v[vi]):
			pi++
			vi++
		case pi < len(p) && p[pi] == '*':
			star, starMatch = pi, vi
			pi++
		case star >= 0:
			pi = star + 1
			starMatch++
			vi = starMatch
		default:
			return false
		}
	}
	for pi < len(p) && p[pi] == '*' {
		pi++
	}
	return pi == len(p)
}

// DefaultRules is the built-in base layer, aligned with OpenCode V2's default
// agent: everything is allowed, external directories ask, and credential-
// bearing files ask. Shell commands run without an ask; unanalyzable commands
// still force a required ask from the scanner, and the plan profile keeps its
// own shell ask.
func DefaultRules() []Rule {
	rules := []Rule{
		{Action: ActionAll, Resource: "*", Effect: Allow, Layer: LayerBase},
		{Action: ActionExternalDirectory, Resource: "*", Effect: Ask, Layer: LayerBase},
		{Action: ActionAutomationCreate, Resource: "*", Effect: Ask, Layer: LayerBase},
		{Action: ActionAutomationUpdate, Resource: "*", Effect: Ask, Layer: LayerBase},
		{Action: ActionAutomationDelete, Resource: "*", Effect: Ask, Layer: LayerBase},
	}
	rules = append(rules, envRules()...)
	rules = append(rules, sensitiveRules()...)
	return rules
}

// envRules asks before reading or editing credential-bearing .env files while
// keeping the checked-in example allowed.
func envRules() []Rule {
	rules := make([]Rule, 0, 6)
	for _, action := range []string{ActionRead, ActionEdit} {
		rules = append(rules,
			Rule{Action: action, Resource: "*.env", Effect: Ask, Layer: LayerBase, Sensitive: true},
			Rule{Action: action, Resource: "*.env.*", Effect: Ask, Layer: LayerBase, Sensitive: true},
			Rule{Action: action, Resource: "*.env.example", Effect: Allow, Layer: LayerBase},
		)
	}
	return rules
}

// sensitiveFiles are the credential-bearing names the built-in policy asks
// about, relative to any directory. Each entry is expanded to both a bare and
// a nested pattern, because "*" matches across separators but a pattern must
// still start where the value starts.
var sensitiveFiles = []string{
	".netrc", ".npmrc", ".pypirc", ".git-credentials", ".envrc",
	".git/config", ".kube/config", ".docker/config.json",
	"*.tfvars", "*.tfstate",
	"*.p8", "*.pem", "*.key", "*.p12", "*.pfx", "*.jks", "*.keystore",
	"*.kdbx", "*.age",
	"*credentials.json", "*service-account*.json",
}

// privateKeyPatterns match the standard private-key file names anywhere in a
// path, including a suffixed backup copy.
var privateKeyPatterns = []string{"*id_rsa*", "*id_dsa*", "*id_ecdsa*", "*id_ed25519*"}

// sensitiveDirectories are the credential directories the built-in policy
// asks about.
var sensitiveDirectories = []string{".ssh", ".gnupg", ".aws", ".azure", ".config/gcloud"}

func sensitiveRules() []Rule {
	rules := make([]Rule, 0, 2*(len(sensitiveFiles)+len(sensitiveDirectories)))
	for _, action := range []string{ActionRead, ActionEdit} {
		for _, name := range sensitiveFiles {
			rules = append(rules,
				Rule{Action: action, Resource: name, Effect: Ask, Layer: LayerBase, Sensitive: true},
				Rule{Action: action, Resource: "*/" + name, Effect: Ask, Layer: LayerBase, Sensitive: true},
			)
		}
		for _, dir := range sensitiveDirectories {
			rules = append(rules,
				Rule{Action: action, Resource: dir + "/*", Effect: Ask, Layer: LayerBase, Sensitive: true},
				Rule{Action: action, Resource: "*/" + dir + "/*", Effect: Ask, Layer: LayerBase, Sensitive: true},
			)
		}
		for _, pattern := range privateKeyPatterns {
			rules = append(rules,
				Rule{Action: action, Resource: pattern, Effect: Ask, Layer: LayerBase, Sensitive: true},
			)
		}
	}
	return rules
}

// SensitivePath reports whether path names a credential-bearing file that the
// built-in policy asks about. It is the single classification the config
// loader uses to drop project instructions and skills that name secrets.
func SensitivePath(path string) bool {
	normalized := strings.ReplaceAll(path, `\`, "/")
	base := normalized
	if cut := strings.LastIndexByte(normalized, '/'); cut >= 0 {
		base = normalized[cut+1:]
	}
	// .env.example is a checked-in template, not a credential file. The
	// env rules match *.env and *.env.*, including a leading dot.
	if base != ".env.example" &&
		(strings.HasPrefix(base, ".env") || strings.HasSuffix(base, ".env") || strings.Contains(base, ".env.")) {
		return true
	}
	for _, name := range sensitiveFiles {
		if wildcard(name, base) || wildcard("*/"+name, normalized) || wildcard(name, normalized) {
			return true
		}
	}
	for _, dir := range sensitiveDirectories {
		if wildcard(dir+"/*", normalized) || wildcard("*/"+dir+"/*", normalized) {
			return true
		}
	}
	for _, pattern := range privateKeyPatterns {
		if wildcard(pattern, normalized) || wildcard(pattern, base) {
			return true
		}
	}
	return false
}

// readOnlyShellRules is the read-only command set a read-only agent profile
// re-allows after its own shell deny. It is not part of the base layer, which
// now allows shell like OpenCode V2.
func readOnlyShellRules() []Rule {
	commands := []string{
		"pwd",
		"ls *",
		"git status *",
		"git diff *",
		"git log *",
		"git show *",
		"git rev-parse *",
		"git ls-files *",
		"rg *",
		"grep *",
		"wc *",
		"file *",
		"stat *",
	}
	rules := make([]Rule, 0, len(commands))
	for _, command := range commands {
		rules = append(rules, Rule{Action: ActionShell, Resource: command, Effect: Allow, Layer: LayerBase})
	}
	return rules
}

// ReadOnlyShellRules returns a copy of the built-in read-only shell allowlist.
// A read-only agent profile layers it after its own shell deny, so the profile
// keeps exactly these commands runnable.
func ReadOnlyShellRules() []Rule {
	rules := readOnlyShellRules()
	out := make([]Rule, len(rules))
	copy(out, rules)
	return out
}
