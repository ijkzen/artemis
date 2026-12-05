package tool

import (
	"fmt"
	"strings"
)

// maxPatchBytes caps one FileDiff patch. A patch above it is omitted and the
// caller reports only counts, as the core-tool contract requires.
const maxPatchBytes = 100 * 1024

// maxDiffEdits bounds the Myers diff's edit distance. A rewrite beyond it is
// reported with counts only instead of allocating an unbounded trace.
const maxDiffEdits = 1000

// diffContext is the number of unchanged lines shown around a hunk.
const diffContext = 3

// FileDiff is the unified-diff preview carried in tool metadata and in a
// permission ask's metadata.files.
type FileDiff struct {
	File           string `json:"file"`
	Status         string `json:"status"`
	Additions      int    `json:"additions"`
	Deletions      int    `json:"deletions"`
	Patch          string `json:"patch"`
	PatchTruncated bool   `json:"patchTruncated,omitempty"`
}

// diffOp is one line of a line diff. Kind is ' ' for context, '-' for a
// deletion, and '+' for an addition. Text keeps its line terminator so the
// renderer can report a missing final newline.
type diffOp struct {
	kind byte
	text string
}

// buildFileDiff computes counts and a bounded unified diff.
func buildFileDiff(file, before, after, status string) FileDiff {
	diff := FileDiff{File: file, Status: status}
	oldLines := splitDiffLines(before)
	newLines := splitDiffLines(after)

	prefix := 0
	for prefix < len(oldLines) && prefix < len(newLines) && oldLines[prefix] == newLines[prefix] {
		prefix++
	}
	suffix := 0
	for suffix < len(oldLines)-prefix && suffix < len(newLines)-prefix &&
		oldLines[len(oldLines)-1-suffix] == newLines[len(newLines)-1-suffix] {
		suffix++
	}
	oldMiddle := oldLines[prefix : len(oldLines)-suffix]
	newMiddle := newLines[prefix : len(newLines)-suffix]

	var middle []diffOp
	switch {
	case len(oldMiddle) == 0 && len(newMiddle) == 0:
		return diff
	case len(oldMiddle) == 0:
		for _, line := range newMiddle {
			middle = append(middle, diffOp{kind: '+', text: line})
		}
	case len(newMiddle) == 0:
		for _, line := range oldMiddle {
			middle = append(middle, diffOp{kind: '-', text: line})
		}
	default:
		ops, ok := myersDiff(oldMiddle, newMiddle)
		if !ok {
			diff.Additions = len(newMiddle)
			diff.Deletions = len(oldMiddle)
			diff.PatchTruncated = true
			return diff
		}
		middle = ops
	}

	ops := make([]diffOp, 0, len(oldLines)+len(newLines))
	for _, line := range oldLines[:prefix] {
		ops = append(ops, diffOp{kind: ' ', text: line})
	}
	ops = append(ops, middle...)
	for _, line := range oldLines[len(oldLines)-suffix:] {
		ops = append(ops, diffOp{kind: ' ', text: line})
	}
	for _, op := range ops {
		switch op.kind {
		case '+':
			diff.Additions++
		case '-':
			diff.Deletions++
		}
	}
	patch := renderUnifiedDiff(file, ops)
	if len(patch) > maxPatchBytes {
		diff.PatchTruncated = true
		return diff
	}
	diff.Patch = patch
	return diff
}

// splitDiffLines splits a value into lines that keep their newline, so a
// final line without one differs from a terminated line.
func splitDiffLines(value string) []string {
	if value == "" {
		return nil
	}
	lines := strings.SplitAfter(value, "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

// myersDiff returns the line diff of two non-empty line slices. It reports
// false when the edit distance exceeds maxDiffEdits.
func myersDiff(a, b []string) ([]diffOp, bool) {
	n, m := len(a), len(b)
	limit := n + m
	if limit > maxDiffEdits {
		limit = maxDiffEdits
	}
	offset := limit + 1
	v := make([]int32, 2*limit+3)
	v[offset+1] = 0
	trace := make([][]int32, 0, limit+1)

	done := -1
	for d := 0; d <= limit && done < 0; d++ {
		snapshot := make([]int32, len(v))
		copy(snapshot, v)
		trace = append(trace, snapshot)
		for k := -d; k <= d; k += 2 {
			var x int
			if k == -d || (k != d && v[offset+k-1] < v[offset+k+1]) {
				x = int(v[offset+k+1])
			} else {
				x = int(v[offset+k-1]) + 1
			}
			y := x - k
			for x < n && y < m && a[x] == b[y] {
				x++
				y++
			}
			v[offset+k] = int32(x)
			if x >= n && y >= m {
				done = d
				break
			}
		}
	}
	if done < 0 {
		return nil, false
	}

	x, y := n, m
	reverse := make([]diffOp, 0, n+m)
	for d := len(trace) - 1; d > 0; d-- {
		prev := trace[d]
		k := x - y
		var prevK int
		if k == -d || (k != d && prev[offset+k-1] < prev[offset+k+1]) {
			prevK = k + 1
		} else {
			prevK = k - 1
		}
		prevX := int(prev[offset+prevK])
		prevY := prevX - prevK
		for x > prevX && y > prevY {
			reverse = append(reverse, diffOp{kind: ' ', text: a[x-1]})
			x--
			y--
		}
		if x == prevX {
			reverse = append(reverse, diffOp{kind: '+', text: b[y-1]})
			y--
		} else {
			reverse = append(reverse, diffOp{kind: '-', text: a[x-1]})
			x--
		}
	}
	for x > 0 && y > 0 {
		reverse = append(reverse, diffOp{kind: ' ', text: a[x-1]})
		x--
		y--
	}

	ops := make([]diffOp, len(reverse))
	for i := range reverse {
		ops[len(reverse)-1-i] = reverse[i]
	}
	return ops, true
}

// renderUnifiedDiff renders the changed regions with three lines of context.
func renderUnifiedDiff(file string, ops []diffOp) string {
	changes := make([]int, 0)
	for i, op := range ops {
		if op.kind != ' ' {
			changes = append(changes, i)
		}
	}
	if len(changes) == 0 {
		return ""
	}

	oldBefore := make([]int, len(ops)+1)
	newBefore := make([]int, len(ops)+1)
	for i, op := range ops {
		oldBefore[i+1] = oldBefore[i]
		newBefore[i+1] = newBefore[i]
		switch op.kind {
		case ' ':
			oldBefore[i+1]++
			newBefore[i+1]++
		case '-':
			oldBefore[i+1]++
		case '+':
			newBefore[i+1]++
		}
	}

	var patch strings.Builder
	fmt.Fprintf(&patch, "--- %s\n+++ %s\n", file, file)
	for group := 0; group < len(changes); {
		end := group
		for end+1 < len(changes) && changes[end+1]-changes[end] <= 2*diffContext {
			end++
		}
		start := changes[group] - diffContext
		if start < 0 {
			start = 0
		}
		stop := changes[end] + diffContext + 1
		if stop > len(ops) {
			stop = len(ops)
		}
		writeHunk(&patch, ops[start:stop], oldBefore[start], newBefore[start])
		group = end + 1
	}
	return patch.String()
}

// writeHunk emits one @@ header and its body.
func writeHunk(patch *strings.Builder, ops []diffOp, oldAt, newAt int) {
	oldCount, newCount := 0, 0
	for _, op := range ops {
		switch op.kind {
		case ' ':
			oldCount++
			newCount++
		case '-':
			oldCount++
		case '+':
			newCount++
		}
	}
	oldStart, newStart := oldAt+1, newAt+1
	if oldCount == 0 {
		oldStart = oldAt
	}
	if newCount == 0 {
		newStart = newAt
	}
	fmt.Fprintf(patch, "@@ -%d,%d +%d,%d @@\n", oldStart, oldCount, newStart, newCount)
	for _, op := range ops {
		patch.WriteByte(op.kind)
		line := strings.TrimSuffix(op.text, "\n")
		line = strings.TrimSuffix(line, "\r")
		patch.WriteString(line)
		patch.WriteByte('\n')
		if !strings.HasSuffix(op.text, "\n") {
			patch.WriteString("\\ No newline at end of file\n")
		}
	}
}
