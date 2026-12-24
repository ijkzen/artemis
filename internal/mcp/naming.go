// Package mcp is the MCP client: it connects to stdio and Streamable HTTP
// servers with dual-era protocol negotiation, exposes their tools as ordinary
// model tools named <server>_<tool>, and pins every tool definition so a
// changed definition forces re-approval.
//
// Artemis has no OAuth and no MCP prompts. It uses direct tool calling and does
// not adopt Code Mode (execute, catalog search, in-code calls). Tools ask by
// default, and every result is untrusted content: it is bounded, sanitized, and
// never promoted to instructions.
package mcp

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"sort"
	"strings"
)

// Model-visible naming and definition pinning.

const (
	// MaxToolNameBytes is the longest model-visible MCP tool name. It keeps a
	// name well under the provider limit while leaving room for a hash suffix.
	MaxToolNameBytes = 64
	// suffixBytes is the space a collision or long-name suffix needs: one
	// underscore plus eight hex characters.
	suffixBytes  = 9
	nameHeadSize = MaxToolNameBytes - suffixBytes
)

// invalidNameRun matches every run of characters a provider-safe name cannot
// contain. A run collapses to one underscore.
var invalidNameRun = regexp.MustCompile(`[^A-Za-z0-9_-]+`)

// normalizeName maps a server or tool name onto the provider-safe alphabet.
func normalizeName(value string) string {
	normalized := invalidNameRun.ReplaceAllString(value, "_")
	return strings.Trim(normalized, "_")
}

// Pair names one server's tool.
type Pair struct {
	Server string
	Tool   string
}

// shortHash is the eight hex characters appended to disambiguate a name.
func shortHash(server, tool string) string {
	sum := sha256.Sum256([]byte(server + "\x00" + tool))
	return hex.EncodeToString(sum[:4])
}

// head returns the longest prefix of name that fits before a suffix.
func head(name string) string {
	if len(name) <= nameHeadSize {
		return name
	}
	return name[:nameHeadSize]
}

// ModelName returns the model-visible name of one tool with no collision
// handling: "<server>_<tool>", both parts normalized, hashed when too long.
// An empty result means the tool has no provider-safe name and is skipped.
func ModelName(server, tool string) string {
	serverPart, toolPart := normalizeName(server), normalizeName(tool)
	if serverPart == "" || toolPart == "" {
		// A tool whose name normalizes away has no meaningful model-visible
		// identity; it is skipped with a diagnostic rather than exposed under
		// a name that drops its tool part.
		return ""
	}
	base := serverPart + "_" + toolPart
	if len(base) <= MaxToolNameBytes {
		return base
	}
	return head(base) + "_" + shortHash(server, tool)
}

// AssignNames assigns every tool its model-visible name, resolving collisions
// deterministically. When two distinct pairs land on the same normalized name,
// every member of that group gains a shared suffix derived from its own pair,
// so no tool silently shadows another. Pairs with no safe name are omitted.
//
// The result is keyed by pair and is stable regardless of the input order.
func AssignNames(pairs []Pair) map[Pair]string {
	byName := make(map[string][]Pair, len(pairs))
	names := make(map[Pair]string, len(pairs))
	for _, pair := range pairs {
		name := ModelName(pair.Server, pair.Tool)
		if name == "" {
			continue
		}
		byName[name] = append(byName[name], pair)
	}
	for name, group := range byName {
		if len(group) == 1 {
			names[group[0]] = name
			continue
		}
		// Sort so the assignment is independent of map and input order.
		sort.Slice(group, func(i, j int) bool {
			if group[i].Server != group[j].Server {
				return group[i].Server < group[j].Server
			}
			return group[i].Tool < group[j].Tool
		})
		for _, pair := range group {
			names[pair] = head(name) + "_" + shortHash(pair.Server, pair.Tool)
		}
	}
	return names
}

// Definition is one tool definition as a server advertised it.
type Definition struct {
	// Server is the configured server name.
	Server string
	// Tool is the server's own tool name.
	Tool string
	// ModelName is the provider-safe name the model sees.
	ModelName string
	// Description is passed through verbatim, or synthesized when empty.
	Description string
	// InputSchema is the server's JSON Schema, validated and bounded.
	InputSchema json.RawMessage
	// ReadOnly is the untrusted readOnlyHint. It classifies concurrency only
	// and never authorizes a call.
	ReadOnly bool
}

// DefinitionHash is the truncated SHA-256 of the canonical
// {name, description, inputSchema} triple. It is what a saved approval covers:
// a different hash means the server changed what the user approved.
func DefinitionHash(name, description string, schema json.RawMessage) string {
	payload := struct {
		Name        string          `json:"name"`
		Description string          `json:"description"`
		InputSchema json.RawMessage `json:"inputSchema"`
	}{
		Name:        name,
		Description: description,
		InputSchema: canonicalJSON(schema),
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		// The payload is a plain struct of strings and one raw message that
		// was already canonicalized.
		encoded = []byte(name + "\x00" + description)
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

// canonicalJSON rewrites JSON with sorted object keys so two equivalent
// schemas hash identically. An unparsable value becomes the JSON null literal;
// a caller never stores its hash, because a malformed schema suspends the
// server before any pin is recorded.
func canonicalJSON(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return json.RawMessage("null")
	}
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return json.RawMessage("null")
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return json.RawMessage("null")
	}
	return encoded
}
