package registry

import (
	"testing"

	"github.com/ijkzen/artemis/internal/config"
)

// Invariant: chat reasoning replay defaults to "reasoning_content" for
// compatible OpenAI endpoints and disabled for official OpenAI/Azure OpenAI
// endpoints; explicit provider reasoningField (including "") always wins.
func TestChatReasoningFieldDefaultsAndOverrides(t *testing.T) {
	t.Parallel()

	strptr := func(s string) *string { return &s }
	cases := []struct {
		name string
		p    config.Provider
		want string
	}{
		{name: "custom endpoint default replays reasoning_content", p: config.Provider{ID: "bench", BaseURL: "http://127.0.0.1:4011/v1"}, want: "reasoning_content"},
		{name: "deepseek https default replays", p: config.Provider{ID: "deepseek", BaseURL: "https://api.deepseek.com/v1"}, want: "reasoning_content"},
		{name: "official openai default no replay", p: config.Provider{ID: "openai", BaseURL: "https://api.openai.com/v1"}, want: ""},
		{name: "azure openai default no replay", p: config.Provider{ID: "azure", BaseURL: "https://example.openai.azure.com/openai/v1"}, want: ""},
		{name: "openai id with catalog default url no replay", p: config.Provider{ID: "openai"}, want: ""},
		{name: "explicit empty disables on custom endpoint", p: config.Provider{ID: "bench", BaseURL: "https://gw.example.com/v1", ReasoningField: strptr("")}, want: ""},
		{name: "explicit custom field name wins on official host too when requested", p: config.Provider{ID: "openai", BaseURL: "https://api.openai.com/v1", ReasoningField: strptr("reasoning_content")}, want: "reasoning_content"},
		{name: "explicit custom field name on custom server", p: config.Provider{ID: "local", BaseURL: "http://127.0.0.1:1234/v1", ReasoningField: strptr("reasoning")}, want: "reasoning"},
	}
	for _, tc := range cases {
		if got := chatReasoningField(tc.p); got != tc.want {
			t.Errorf("%s: chatReasoningField() = %q, want %q", tc.name, got, tc.want)
		}
	}
}
