package snapshot

import (
	"context"
	"fmt"
	"strconv"
	"strings"
)

// MaxFileDiffBytes bounds one file's diff in a Changes result. The counts
// always cover the whole change; only the textual diff is clipped.
const MaxFileDiffBytes = 64 << 10

// FileChangeDetail is one file a worktree changed relative to a snapshot,
// with its per-file line counts and diff.
type FileChangeDetail struct {
	Path    string
	Status  string
	Added   int
	Removed int
	Binary  bool
	Diff    string
}

// Changes lists the files that differ between two trees, in tree order,
// each with its added and removed line counts and its own unified diff.
// Binary files carry no diff text, only the Binary mark. A file whose diff
// exceeds maxFileDiffBytes keeps its counts and carries a clipped diff.
func (m *Manager) Changes(ctx context.Context, workspaceID, dir, fromTree, toTree string) ([]FileChangeDetail, error) {
	repo, err := m.repository(ctx, workspaceID, dir)
	if err != nil {
		return nil, err
	}
	env, err := m.shadowEnv(repo, "")
	if err != nil {
		return nil, err
	}
	stats, err := m.numstat(ctx, repo.worktree, env, fromTree, toTree)
	if err != nil {
		return nil, err
	}
	// The patch run and the numstat run read the same two trees, so every
	// stat names a section the patch carries, binaries included.
	patch, err := m.run(ctx, repo.worktree, env, nil,
		"diff-tree", "-r", "-p", "--no-commit-id", "--no-renames", "--no-color",
		"--no-ext-diff", "--no-textconv", fromTree, toTree)
	if err != nil {
		return nil, fmt.Errorf("snapshot: diff trees: %w", err)
	}
	sections := splitPatchSections(string(patch))
	details := make([]FileChangeDetail, 0, len(stats))
	for _, stat := range stats {
		section, ok := sections[stat.path]
		if !ok {
			// A stat without a section cannot happen for one tree pair;
			// keep the counts and say nothing about the text.
			section = ""
		}
		details = append(details, FileChangeDetail{
			Path:    stat.path,
			Status:  sectionStatus(section),
			Added:   stat.added,
			Removed: stat.removed,
			Binary:  stat.binary,
			Diff:    clipFileDiff(section),
		})
	}
	return details, nil
}

// numstatEntry is one numstat record: the changed path with its added and
// removed line counts, or the Binary mark when either is "-".
type numstatEntry struct {
	path    string
	added   int
	removed int
	binary  bool
}

// numstat reads the tree pair's per-file line counts. With -z the records
// are NUL-terminated and the paths stay unquoted.
func (m *Manager) numstat(ctx context.Context, dir string, env []string, fromTree, toTree string) ([]numstatEntry, error) {
	out, err := m.run(ctx, dir, env, nil,
		"diff-tree", "-r", "-z", "--no-renames", "--numstat", fromTree, toTree)
	if err != nil {
		return nil, fmt.Errorf("snapshot: numstat: %w", err)
	}
	records := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	entries := make([]numstatEntry, 0, len(records))
	for _, record := range records {
		if record == "" {
			continue
		}
		added, rest, err := cutNumstatField(record)
		if err != nil {
			return nil, err
		}
		removed, path, err := cutNumstatField(rest)
		if err != nil {
			return nil, err
		}
		entry := numstatEntry{path: path}
		if added == "-" || removed == "-" {
			entry.binary = true
		} else {
			if entry.added, err = strconv.Atoi(added); err != nil {
				return nil, fmt.Errorf("snapshot: malformed numstat record %q", record)
			}
			if entry.removed, err = strconv.Atoi(removed); err != nil {
				return nil, fmt.Errorf("snapshot: malformed numstat record %q", record)
			}
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

// cutNumstatField splits one tab-delimited field off a numstat record.
func cutNumstatField(record string) (field, rest string, err error) {
	field, rest, ok := strings.Cut(record, "\t")
	if !ok || field == "" || strings.Contains(field, "\n") {
		return "", "", fmt.Errorf("snapshot: malformed numstat record %q", record)
	}
	return field, rest, nil
}

// splitPatchSections maps each file's patch section by its post-image path,
// the "b/"-stripped header path, so an added file names itself. The parse
// mirrors the client's splitDiffGroups in internal/ui/panel.go; the server
// needs its own because the wire carries per-file diffs.
func splitPatchSections(patch string) map[string]string {
	sections := map[string]string{}
	var file, body strings.Builder
	flush := func() {
		if file.Len() == 0 {
			return
		}
		sections[file.String()] = body.String()
		file.Reset()
		body.Reset()
	}
	for _, line := range strings.Split(patch, "\n") {
		if header, ok := patchFileHeader(line); ok {
			flush()
			file.WriteString(header)
		} else if file.Len() == 0 {
			continue
		}
		body.WriteString(line)
		body.WriteString("\n")
	}
	flush()
	return sections
}

// patchFileHeader reads one patch section header's post-image path,
// "b/"-stripped, reporting whether the line is a section header at all.
func patchFileHeader(line string) (string, bool) {
	if !strings.HasPrefix(line, "diff --git ") {
		return "", false
	}
	parts := strings.Split(strings.TrimPrefix(line, "diff --git "), " ")
	if len(parts) < 2 {
		return "", false
	}
	return strings.TrimPrefix(parts[len(parts)-1], "b/"), true
}

// sectionStatus reads a patch section's change status from its mode lines.
func sectionStatus(section string) string {
	switch {
	case strings.Contains(section, "\nnew file mode") || strings.HasPrefix(section, "new file mode"):
		return "added"
	case strings.Contains(section, "\ndeleted file mode") || strings.HasPrefix(section, "deleted file mode"):
		return "deleted"
	}
	return "modified"
}

// clipFileDiff bounds one file's diff text at MaxFileDiffBytes.
func clipFileDiff(diff string) string {
	if len(diff) <= MaxFileDiffBytes {
		return diff
	}
	return diff[:MaxFileDiffBytes] + "\n[... diff truncated ...]\n"
}
