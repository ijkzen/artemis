package definition_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/config"
	"github.com/ijkzen/artemis/internal/definition"
)

// commandSpec is a spec with every field the renderer writes, for the
// round-trip tests to mutate.
func commandSpec() definition.CommandFileSpec {
	return definition.CommandFileSpec{
		Description:  "Review the working tree",
		ArgumentHint: "[scope]",
		Agent:        "plan",
		Model:        "local/main",
		Prompt:       "Review the diff. Focus:\n$ARGUMENTS",
	}
}

// The renderer writes the same document shape the loader reads: a round trip
// through a file returns the spec's fields, and the fields the page does not
// edit survive a save.
func TestRenderCommandMarkdownRoundTrips(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	spec := commandSpec()
	markdown, err := definition.RenderCommandMarkdown(spec)
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "review.md"), []byte(markdown), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	command, err := definition.LoadCommand(config.Definition{
		ID: "review", Kind: config.DefinitionCommand, Scope: config.ScopeGlobal,
		Path: filepath.Join(dir, "review.md"),
	})
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if command.Description != spec.Description || command.ArgumentHint != spec.ArgumentHint ||
		command.Agent != spec.Agent || command.Model != spec.Model ||
		command.Template != spec.Prompt {
		t.Errorf("round trip = %+v, want the spec's fields", command)
	}
}

// A command without frontmatter renders as the bare template, the shape a
// hand-written command file most often has, and the loader reads it back.
func TestRenderCommandMarkdownWithoutFrontmatter(t *testing.T) {
	t.Parallel()

	spec := definition.CommandFileSpec{Prompt: "Just the prompt."}
	markdown, err := definition.RenderCommandMarkdown(spec)
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	if strings.Contains(markdown, "---") {
		t.Errorf("a frontmatter-less command rendered a delimiter:\n%s", markdown)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "bare.md")
	if err := os.WriteFile(path, []byte(markdown), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	command, err := definition.LoadCommand(config.Definition{
		ID: "bare", Kind: config.DefinitionCommand, Scope: config.ScopeGlobal, Path: path,
	})
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if command.Template != "Just the prompt." || command.Description != "" {
		t.Errorf("loaded = %+v, want the bare template", command)
	}
}

// A prompt-less spec is refused: the template is the command.
func TestRenderCommandMarkdownNeedsAPrompt(t *testing.T) {
	t.Parallel()

	if _, err := definition.RenderCommandMarkdown(definition.CommandFileSpec{}); err == nil {
		t.Fatal("an empty spec rendered")
	}
}

// WriteCommand refuses to overwrite a create, replaces on a save, and cleans
// up with RemoveCommand.
func TestWriteAndRemoveCommand(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	if err := definition.WriteCommand(dir, "review", "---\ndescription: A\n---\n\nFirst.\n", false); err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := definition.WriteCommand(dir, "review", "---\ndescription: B\n---\n\nSecond.\n", false); !errors.Is(err, definition.ErrCommandFileExists) {
		t.Errorf("duplicate create = %v, want ErrCommandFileExists", err)
	}
	if err := definition.WriteCommand(dir, "review", "---\ndescription: B\n---\n\nSecond.\n", true); err != nil {
		t.Fatalf("replace: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "review.md"))
	if err != nil || string(data) != "---\ndescription: B\n---\n\nSecond.\n" {
		t.Errorf("file = %q (%v), want the replaced content", data, err)
	}
	if err := definition.RemoveCommand(dir, "review"); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if err := definition.RemoveCommand(dir, "review"); err != nil {
		t.Errorf("idempotent remove = %v, want nil", err)
	}
}

// The name rules are the reference's: letters, digits, hyphens, and
// underscores, one to fifty characters, and the built-in IDs reserved.
func TestCheckCommandName(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"review", "my-command", "Fix_Bug-2", strings.Repeat("a", 50)} {
		if err := definition.CheckCommandName(name); err != nil {
			t.Errorf("CheckCommandName(%q) = %v, want nil", name, err)
		}
	}
	for _, name := range []string{"", "has/slash", "has.dot", "has space", strings.Repeat("a", 51), "init"} {
		err := definition.CheckCommandName(name)
		if err == nil {
			t.Errorf("CheckCommandName(%q) = nil, want an error", name)
			continue
		}
		if name == "init" && !errors.Is(err, definition.ErrCommandNameReserved) {
			t.Errorf("CheckCommandName(init) = %v, want ErrCommandNameReserved", err)
		}
	}
}

// LoadCommands resolves the files and the inline configuration commands by
// ID, skips the agents and skills, and reserves the built-in IDs.
func TestLoadCommands(t *testing.T) {
	t.Parallel()

	commands := t.TempDir()
	writeFile(t, filepath.Join(commands, "review.md"),
		"---\ndescription: Review the diff\n---\n\nReview the working tree.\n")
	// A file sharing the built-in's ID cannot replace it.
	writeFile(t, filepath.Join(commands, "init.md"),
		"---\ndescription: My own init\n---\n\nMy own init.\n")

	settings := config.Settings{
		Commands: map[string]config.Command{
			"note": {ID: "note", Description: "Take a note", Template: "Note: $ARGUMENTS"},
		},
	}
	set := definition.LoadCommands(definition.Options{
		Settings: settings,
		Definitions: []config.Definition{
			{ID: "review", Kind: config.DefinitionCommand, Scope: config.ScopeGlobal,
				Path: filepath.Join(commands, "review.md")},
			{ID: "init", Kind: config.DefinitionCommand, Scope: config.ScopeGlobal,
				Path: filepath.Join(commands, "init.md")},
		},
	})
	if _, ok := set.Commands["init"]; !ok || !set.Commands["init"].Builtin {
		t.Errorf("init = %+v, want the built-in kept", set.Commands["init"])
	}
	review, ok := set.Commands["review"]
	if !ok || review.Description != "Review the diff" || review.Template != "Review the working tree." {
		t.Errorf("review = %+v, want the file's own fields", review)
	}
	note, ok := set.Commands["note"]
	if !ok || note.Template != "Note: $ARGUMENTS" {
		t.Errorf("note = %+v, want the inline command", note)
	}
	if len(set.Commands) != 3 {
		t.Errorf("commands = %d, want exactly review, note, and init: %v", len(set.Commands), set.Commands)
	}
}
