package server_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/provider/fake"
	"github.com/ijkzen/artemis/sdk"
)

// Byte-exact OpenCode v1.19.4 prompt bodies (trailing newline stripped, as with
// every built-in profile Prompt string in Artemis).
const auxExpectedTitlePrompt = `You are a title generator. You output ONLY a thread title. Nothing else.

<task>
Generate a brief title that would help the user find this conversation later.

Follow all rules in <rules>
Use the <examples> so you know what a good title looks like.
Your output must be:
- A single line
- ≤50 characters
- No explanations
</task>

<rules>
- you MUST use the same language as the user message you are summarizing
- Title must be grammatically correct and read naturally - no word salad
- Never include tool names in the title (e.g. "read tool", "bash tool", "edit tool")
- Focus on the main topic or question the user needs to retrieve
- Vary your phrasing - avoid repetitive patterns like always starting with "Analyzing"
- When a file is mentioned, focus on WHAT the user wants to do WITH the file, not just that they shared it
- Keep exact: technical terms, numbers, filenames, HTTP codes
- Remove: the, this, my, a, an
- Never assume tech stack
- Never use tools
- NEVER respond to questions, just generate a title for the conversation
- The title should NEVER include "summarizing" or "generating" when generating a title
- DO NOT SAY YOU CANNOT GENERATE A TITLE OR COMPLAIN ABOUT THE INPUT
- Always output something meaningful, even if the input is minimal.
- If the user message is short or conversational (e.g. "hello", "lol", "what's up", "hey"):
  → create a title that reflects the user's tone or intent (such as Greeting, Quick check-in, Light chat, Intro message, etc.)
</rules>

<examples>
"debug 500 errors in production" → Debugging production 500 errors
"refactor user service" → Refactoring user service
"why is app.js failing" → app.js failure investigation
"implement rate limiting" → Rate limiting implementation
"how do I connect postgres to my API" → Postgres API connection
"best practices for React hooks" → React hooks best practices
"@src/auth.ts can you add refresh token support" → Auth refresh token support
"@utils/parser.ts this is broken" → Parser bug fix
"look at @config.json" → Config review
"@App.tsx add dark mode toggle" → Dark mode toggle in App
</examples>`

const auxExpectedCompactionPrompt = `You are a context summarization agent. You are given a conversation between a user and an agent. Your goal is to produce a structured summary matching the format specified so another coding agent can continue the work.

Always follow the exact output structure requested by the user prompt. Keep every section, preserve exact file paths and identifiers when known, and prefer terse bullets over paragraphs.

Do not continue the conversation. Do not respond to any questions in the conversation. Only output the structured summary in the exact format requested by the user prompt. Respond in the same language as the conversation.`

func writeWorkspaceAgentsMarker(t *testing.T, root, token string) {
	t.Helper()
	path := filepath.Join(root, "AGENTS.md")
	if err := os.WriteFile(path, []byte("Rule carrying "+token+"\n"), 0o600); err != nil {
		t.Fatalf("write AGENTS.md: %v", err)
	}
}

// TestTitleRequestSystemIsOnlyTitleProfilePrompt proves through the real daemon
// wiring that a title request's system prompt is the title profile's own prompt
// alone — byte-exact OpenCode v1.19.4 title.txt with no <env>, AGENTS.md, or main
// agent prompt appended — while the main turn does carry AGENTS.md and <env>.
func TestTitleRequestSystemIsOnlyTitleProfilePrompt(t *testing.T) {
	t.Parallel()

	const agentsToken = "AGENTS_MD_TITLE_EXCLUSION_TOKEN_7K9Q"
	models := fake.New(
		fake.Step{Deltas: []string{"Hello!"}},
		fake.Step{Deltas: []string{"Greeting"}},
	)
	_, client := runtimeServer(t, t.TempDir(), agent.Options{Provider: models})
	workspace := createWorkspace(t, client)
	writeWorkspaceAgentsMarker(t, workspace.Root, agentsToken)
	session := createSession(t, client, workspace.ID, "")

	ctx := context.Background()
	if _, err := client.Prompt(ctx, session.ID, sdk.PromptRequest{Text: "hello"}); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	deadline := time.Now().Add(10 * time.Second)
	var title string
	for time.Now().Before(deadline) {
		stored, err := client.GetSession(ctx, session.ID)
		if err != nil {
			t.Fatalf("GetSession: %v", err)
		}
		if title = stored.Title; title != "" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if title != "Greeting" {
		t.Fatalf("generated session title = %q, want Greeting", title)
	}

	requests := models.Requests()
	var mainReq, titleReq *provider.Request
	for i := range requests {
		r := &requests[i]
		if len(r.Tools) == 0 {
			if titleReq != nil {
				t.Fatalf("more than one no-tool title request found")
			}
			titleReq = r
		} else {
			if mainReq != nil {
				t.Fatalf("more than one main tool-bearing request found")
			}
			mainReq = r
		}
	}
	if mainReq == nil || titleReq == nil {
		t.Fatalf("requests = %d, want one main tool request and one title no-tool request", len(requests))
	}

	if !strings.Contains(mainReq.System, agentsToken) || !strings.Contains(mainReq.System, "<env>") {
		t.Fatalf("control failed: main request system lacks AGENTS.md marker or <env>, cannot prove exclusion")
	}
	if titleReq.System != auxExpectedTitlePrompt {
		t.Errorf("title request system must equal title.txt verbatim:\ngot  %q\nwant %q", titleReq.System, auxExpectedTitlePrompt)
	}
	for _, forbidden := range []string{"<env>", "Working directory:", agentsToken, "You are Artemis", "Rule carrying"} {
		if strings.Contains(titleReq.System, forbidden) {
			t.Errorf("title request system leaked outer section %q", forbidden)
		}
	}
	if len(titleReq.Messages) != 1 || titleReq.Messages[0].Role != provider.RoleUser || titleReq.Messages[0].Text != "hello" {
		t.Errorf("title request messages changed = %+v, want single user prompt 'hello'", titleReq.Messages)
	}
}

// TestCompactionRequestSystemIsOnlyCompactionProfilePrompt proves through the
// real daemon wiring that a manual compaction summary request uses the
// compaction profile's prompt as its entire system prompt (not the session's
// build system prefix, no <env>/AGENTS.md), while keeping the existing
// buildSummaryPrompt trailing user message and summarized history boundary.
func TestCompactionRequestSystemIsOnlyCompactionProfilePrompt(t *testing.T) {
	t.Parallel()

	const agentsToken = "AGENTS_MD_COMPACT_EXCLUSION_TOKEN_4M2P"
	summary := validSummary("Compacted with compaction system prompt.")
	models := fake.New(
		fake.Step{Deltas: []string{"first answer"}},
		fake.Step{Deltas: []string{"second answer"}},
		fake.Step{Deltas: []string{summary}},
	)
	_, client := runtimeServer(t, t.TempDir(), agent.Options{
		Provider:             models,
		CompactionKeepTokens: 5,
	})
	workspace := createWorkspace(t, client)
	writeWorkspaceAgentsMarker(t, workspace.Root, agentsToken)
	// Non-empty title suppresses the background title side-call so model steps
	// map deterministically to main turns plus compaction.
	session := createSession(t, client, workspace.ID, "Compaction system test")

	ctx := context.Background()
	if _, err := client.Run(ctx, session.ID, "first question", sdk.RunOptions{}); err != nil {
		t.Fatalf("Run first: %v", err)
	}
	if _, err := client.Run(ctx, session.ID, "second question", sdk.RunOptions{}); err != nil {
		t.Fatalf("Run second: %v", err)
	}

	beforeCompact := models.Requests()
	if len(beforeCompact) != 2 {
		t.Fatalf("requests before compaction = %d, want exactly 2 main turns (no title side call)", len(beforeCompact))
	}
	if !strings.Contains(beforeCompact[0].System, agentsToken) ||
		!strings.Contains(beforeCompact[0].System, "<env>") ||
		!strings.Contains(beforeCompact[0].System, "You are Artemis, an interactive CLI tool") {
		t.Fatalf("control failed: session main system prompt does not carry build prompt + <env> + AGENTS.md marker")
	}

	if _, err := client.Compact(ctx, session.ID); err != nil {
		t.Fatalf("Compact: %v", err)
	}

	all := models.Requests()
	var compReq *provider.Request
	for i := range all {
		r := &all[i]
		if len(r.Messages) == 0 {
			continue
		}
		last := r.Messages[len(r.Messages)-1]
		if last.Role == provider.RoleUser && strings.Contains(last.Text, "You MUST use this format for your response") {
			if compReq != nil {
				t.Fatalf("more than one compaction summary request found")
			}
			compReq = r
		}
	}
	if compReq == nil {
		t.Fatal("compaction summary request not found among provider requests")
	}
	if compReq.System != auxExpectedCompactionPrompt {
		t.Errorf("compaction system prompt must equal compaction.txt verbatim:\ngot  %q\nwant %q", compReq.System, auxExpectedCompactionPrompt)
	}
	for _, forbidden := range []string{"<env>", "Working directory:", agentsToken, "You are Artemis", "# Tone and style"} {
		if strings.Contains(compReq.System, forbidden) {
			t.Errorf("compaction system prompt leaked session/outer section %q", forbidden)
		}
	}
	if len(compReq.Tools) != 0 {
		t.Errorf("compaction request tools = %d, want 0", len(compReq.Tools))
	}

	// User summary template and history assembly unchanged.
	lastMsg := compReq.Messages[len(compReq.Messages)-1].Text
	for _, want := range []string{"## Objective", "## Work State", "## Important Context", "Summarize only what the user and the assistant said and did."} {
		if !strings.Contains(lastMsg, want) {
			t.Errorf("compaction trailing user summary prompt missing %q", want)
		}
	}
	var historyText strings.Builder
	for _, m := range compReq.Messages[:len(compReq.Messages)-1] {
		historyText.WriteString(m.Text)
		historyText.WriteString("\n")
	}
	if !strings.Contains(historyText.String(), "first question") || !strings.Contains(historyText.String(), "first answer") {
		t.Errorf("compaction history lost summarized exchange: %q", historyText.String())
	}
	if strings.Contains(historyText.String(), "second question") {
		t.Errorf("compaction history included message after keep boundary")
	}
}
