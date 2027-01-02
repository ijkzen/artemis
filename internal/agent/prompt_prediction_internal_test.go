package agent

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf16"
)

// TestPromptPredictionParseAndDecisionInvariants protects the pure sidecar:
// JSON tolerance, single-line UTF-16 bound, dedupe, and the 0.8 cutoff.
func TestPromptPredictionParseAndDecisionInvariants(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		raw  string
		want int
	}{
		{"plain", `{"candidates":[{"text":"run tests","confidence":0.9}]}`, 1},
		{"think+fence+trailing comma", "<think>hm</think>\n```json\n{\"candidates\":[{\"text\":\"commit\",\"confidence\":0.85,},],}\n```\nextra prose", 1},
		{"empty candidates means silence", `{"candidates":[]}`, 0},
		{"garbage", `not json at all`, 0},
		{"skips missing confidence", `{"candidates":[{"text":"no conf"},{"text":"yes","confidence":0.9}]}`, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := parsePromptPredictionResponse(tc.raw)
			if len(got) != tc.want {
				t.Fatalf("parse(%q) count = %d, want %d", tc.raw, len(got), tc.want)
			}
		})
	}

	// 20 CJK + 11 emoji = 20 + 22 = 42 UTF-16 units -> must stop before 11th emoji.
	rawText := strings.Repeat("测", 20) + strings.Repeat("🙂", 12)
	s := promptPredictionSuggestionText(rawText)
	if units := len(utf16.Encode([]rune(s))); units != 40 {
		t.Fatalf("UTF-16 units = %d, want 40 (got %q)", units, s)
	}
	single := promptPredictionSuggestionText("  first\n\nsecond\r\nthird  ")
	if single != "first second third" {
		t.Fatalf("single line = %q", single)
	}

	// Dedupe against last 2 user inputs, candidate self-dedupe, clamp, 0.8 cutoff.
	out := decidePromptPrediction([]promptPredictionCandidateRaw{
		{text: "Run the Tests", confidence: 0.95}, // same as recent ignoring case/spaces
		{text: "commit this", confidence: 0.81},
		{text: "commit  this", confidence: 0.9}, // duplicate key -> higher wins
		{text: "push", confidence: 5},           // clamped to 1
	}, []string{"run the tests"}, 3)
	if out.Decision != PromptPredictionShow || out.TopConfidence != 1 {
		t.Fatalf("decision = %+v, want show with clamped top 1", out)
	}
	if len(out.Candidates) != 2 || out.Candidates[0].Text != "push" || out.Candidates[1].Text != "commit this" || out.Candidates[1].Confidence != 0.9 {
		t.Fatalf("candidates = %+v, want [push@1, commit this@0.9] sorted", out.Candidates)
	}

	// Boundary: 0.79 suppresses, exactly 0.8 shows.
	low := decidePromptPrediction([]promptPredictionCandidateRaw{{text: "maybe", confidence: 0.79}}, nil, 2)
	if low.Decision != PromptPredictionSuppressBelowThreshold {
		t.Fatalf("0.79 decision = %s, want suppress_below_threshold", low.Decision)
	}
	exact := decidePromptPrediction([]promptPredictionCandidateRaw{{text: "yes", confidence: 0.8}}, nil, 2)
	if exact.Decision != PromptPredictionShow {
		t.Fatalf("0.8 decision = %s, want show", exact.Decision)
	}

	// Too few turns -> suppress_no_context, and non-nil JSON slice for wire schema.
	short := decidePromptPrediction([]promptPredictionCandidateRaw{{text: "hi", confidence: 1}}, nil, 1)
	if short.Decision != PromptPredictionSuppressNoContext || short.Candidates == nil {
		t.Fatalf("short decision = %+v, want suppress_no_context with non-nil slice", short)
	}
	b, err := json.Marshal(struct {
		Candidates []PromptPredictionCandidate `json:"candidates"`
	}{short.Candidates})
	if err != nil || string(b) != `{"candidates":[]}` {
		t.Fatalf("empty candidates JSON = %s (err %v), want []", b, err)
	}
}
