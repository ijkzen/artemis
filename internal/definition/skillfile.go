// Skill definition files: the naming rules, the renderer, and the atomic
// writes behind the skills settings page's user-skill create and delete. The
// renderer writes the same document shape the loader reads — YAML frontmatter
// with a name and description over the body — so a file the page saves parses
// back into the skill it created. A skill is a directory under the skills
// root with a SKILL.md, the layout the loader gives supporting files to.

package definition

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/ijkzen/artemis/internal/config"
)

// Skill file naming. The lowercased name is both the directory name and the
// runtime ID, so "My-Skill" and "my-skill" are one skill.
var skillNamePattern = regexp.MustCompile(`^[A-Za-z0-9-]+$`)

// The bounds a user skill's name must fit.
const (
	SkillNameMinLength = 3
	SkillNameMaxLength = 50
	// SkillFileName is the one file name a skill directory carries.
	SkillFileName = "SKILL.md"
)

// Skill file write failures.
var (
	// ErrSkillFileExists reports a create that would overwrite a definition
	// file or directory.
	ErrSkillFileExists = errors.New("definition: skill file already exists")
)

// SkillDirName maps a user skill's name to its definition directory name.
func SkillDirName(name string) string {
	return strings.ToLower(strings.TrimSpace(name))
}

// CheckSkillName validates a user skill's name. Skills have no built-in
// profiles, so only the shape and bounds apply.
func CheckSkillName(name string) error {
	trimmed := strings.TrimSpace(name)
	length := utf8.RuneCountInString(trimmed)
	if length < SkillNameMinLength || length > SkillNameMaxLength {
		return fmt.Errorf("a skill name must be %d to %d characters", SkillNameMinLength, SkillNameMaxLength)
	}
	if !skillNamePattern.MatchString(trimmed) {
		return errors.New("a skill name may only contain letters, digits, and hyphens")
	}
	return nil
}

// LoadSkill reads one skill definition for the settings pages. The error
// carries the loader's rejection reason.
func LoadSkill(def config.Definition) (Skill, error) {
	skill, failure := loadSkill(def)
	if failure != nil {
		return Skill{}, errors.New(failure.message)
	}
	return skill, nil
}

// SkillFileSpec is one skill definition file's content.
type SkillFileSpec struct {
	Name        string
	Description string
	Body        string
}

// RenderSkillMarkdown renders one skill definition file: YAML frontmatter
// for the name and description and the body as the instructions.
func RenderSkillMarkdown(spec SkillFileSpec) (string, error) {
	name := strings.TrimSpace(spec.Name)
	description := strings.TrimSpace(spec.Description)
	body := strings.TrimSpace(spec.Body)
	if name == "" {
		return "", errors.New("a skill needs a name")
	}
	if description == "" {
		return "", errors.New("a skill needs a description")
	}
	if body == "" {
		return "", errors.New("a skill needs a body")
	}
	lines := []string{
		"---",
		"name: " + yamlScalar(name),
		"description: " + yamlScalar(description),
		"---",
		"",
		body,
		"",
	}
	return strings.Join(lines, "\n"), nil
}

// ValidateSkill parses back one rendered skill file, the check a write runs
// before it persists, so a renderer regression cannot persist an
// unparseable skill.
func ValidateSkill(def config.Definition, data []byte) bool {
	_, ok := parseSkill(def.ID, def.Path, filepath.Dir(def.Path), data)
	return ok
}

// WriteSkill writes one user skill: the lowercased name's directory under
// the skills root with its SKILL.md. An existing file or directory — any
// shape the discoverer would read — is refused, so a create never replaces
// one. The file lands atomically, as the agent files do.
func WriteSkill(dir, name, markdown string) error {
	root := filepath.Join(dir, SkillDirName(name))
	entries, err := os.ReadDir(dir)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("definition: read skills directory: %w", err)
	}
	for _, entry := range entries {
		if !strings.EqualFold(entry.Name(), SkillDirName(name)) {
			continue
		}
		return fmt.Errorf("%w: %s", ErrSkillFileExists, entry.Name())
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return fmt.Errorf("definition: create skill directory: %w", err)
	}
	return writeAgentFile(filepath.Join(root, SkillFileName), []byte(markdown))
}

// RemoveSkill deletes one skill's definition: the whole directory when the
// path is a SKILL.md, the file otherwise. A path that is already gone is not
// an error: the caller's delete is idempotent.
func RemoveSkill(path string) error {
	if filepath.Base(path) == SkillFileName {
		if err := os.RemoveAll(filepath.Dir(path)); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}
