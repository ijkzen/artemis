package definition

import (
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/ijkzen/artemis/internal/config"
)

// loadSkill reads one skill file. A SKILL.md directory contributes its
// supporting files; a flat Markdown file does not.
func loadSkill(def config.Definition) (Skill, *defFailure) {
	data, sensitive, err := readDefinition(def.Path)
	if sensitive {
		return Skill{}, unreadable("skill definition resolves to a sensitive file")
	}
	if err != nil {
		return Skill{}, unreadable("skill definition could not be read")
	}
	base := filepath.Base(def.Path)
	id := def.ID
	skill, ok := parseSkill(id, def.Path, filepath.Dir(def.Path), data)
	if !ok {
		return Skill{}, invalid("skill definition is invalid")
	}
	skill.Scope = def.Scope
	skill.ReadOnly = def.Source == config.SourceCompat
	if base == "SKILL.md" {
		skill.Paths = supportingPaths(filepath.Dir(def.Path))
	}
	return skill, nil
}

// parseSkill validates a Markdown skill and extracts its frontmatter.
func parseSkill(id, path, baseDir string, data []byte) (Skill, bool) {
	meta, body, err := splitFrontmatter(data)
	if err != nil {
		return Skill{}, false
	}
	name := strings.TrimSpace(scalarString(meta["name"]))
	if name == "" {
		name = id
	}
	description := strings.TrimSpace(scalarString(meta["description"]))
	if description == "" {
		description = firstLine(body)
	}
	body = strings.TrimSpace(body)
	if body == "" {
		return Skill{}, false
	}
	return Skill{
		ID:          id,
		Name:        name,
		Description: description,
		Body:        body,
		Path:        path,
		BaseDir:     baseDir,
	}, true
}

// firstLine returns a bounded description from a body with no frontmatter.
func firstLine(body string) string {
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(strings.TrimLeft(line, "#"))
		if line == "" || strings.HasPrefix(line, "```") {
			continue
		}
		if len(line) > 200 {
			line = line[:200]
		}
		return line
	}
	return ""
}

// supportingPaths lists the files below a skill directory, relative to it and
// slash-separated. SKILL.md itself is not a supporting file.
func supportingPaths(dir string) []string {
	var paths []string
	_ = filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return nil
		}
		relative, err := filepath.Rel(dir, path)
		if err != nil {
			return nil
		}
		relative = filepath.ToSlash(relative)
		if relative == "SKILL.md" {
			return nil
		}
		paths = append(paths, relative)
		return nil
	})
	sort.Strings(paths)
	return paths
}

// SkillPath returns a supporting file as an absolute path under the skill's
// base directory, refusing a path that escapes it.
func (s Skill) SkillPath(relative string) (string, bool) {
	if s.BaseDir == "" {
		return "", false
	}
	cleaned := filepath.Clean(filepath.FromSlash(relative))
	if cleaned == "." || strings.HasPrefix(cleaned, "..") || filepath.IsAbs(cleaned) {
		return "", false
	}
	joined := filepath.Join(s.BaseDir, cleaned)
	if !strings.HasPrefix(joined, s.BaseDir+string(os.PathSeparator)) && joined != s.BaseDir {
		return "", false
	}
	return joined, true
}
