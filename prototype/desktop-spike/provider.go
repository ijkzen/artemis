package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/egoist/mygo/ui"
)

// providerForm is the P6 provider editor spike: a MyGo form over the
// provider write contract. The server does not exist yet, so the spike
// exercises the JSONC comment-preserving edit primitive and the revision
// conflict path locally.
type providerForm struct {
	ID, BaseURL, Protocol, Model string
	Result                       string
	Revision                     int
	Path                         string
}

func newProviderForm() providerForm {
	return providerForm{
		ID:       "custom-openai",
		BaseURL:  "https://api.example.com/v1",
		Protocol: "openai-chat",
		Model:    "gpt-5",
		Revision: 1,
	}
}

func (f *providerForm) docPath() string {
	if f.Path != "" {
		return f.Path
	}
	return filepath.Join(os.TempDir(), "artemis-spike-config", "artemis.jsonc")
}

const seedConfig = `{
  // Artemis global config (spike)
  "$schema": "https://artemis.dev/schema.json",
  "model": "custom-openai/gpt-5", // default model
  "providers": {
    // keep the comment attached to this provider
    "existing": {
      "name": "Existing",
      "protocol": "openai-chat",
      "baseURL": "https://existing.example.com/v1"
    }
  },
  "agents": {
    "reviewer": {
      "model": "custom-openai/gpt-5" // reviewer override
    }
  }
}
`

func (f *providerForm) ensureDoc() (string, error) {
	path := f.docPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", err
	}
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		if err := os.WriteFile(path, []byte(seedConfig), 0o600); err != nil {
			return "", err
		}
	}
	b, err := os.ReadFile(path)
	return string(b), err
}

func (f *providerForm) save() {
	src, err := f.ensureDoc()
	if err != nil {
		f.Result = "read: " + err.Error()
		return
	}
	provider := map[string]any{
		"name":     f.ID,
		"protocol": f.Protocol,
		"baseURL":  f.BaseURL,
		"models":   []string{f.Model},
	}
	val, err := json.MarshalIndent(provider, "", "  ")
	if err != nil {
		f.Result = "marshal: " + err.Error()
		return
	}
	before := commentCount(src)
	out, err := jsoncSetProvider(src, f.ID, val)
	if err != nil {
		f.Result = "jsonc: " + err.Error()
		return
	}
	after := commentCount(out)
	var doc map[string]any
	if err := parseJSONC(out, &doc); err != nil {
		f.Result = "parse after edit: " + err.Error()
		return
	}
	tmp := f.docPath() + ".tmp"
	if err := os.WriteFile(tmp, []byte(out), 0o600); err != nil {
		f.Result = "write: " + err.Error()
		return
	}
	if err := os.Rename(tmp, f.docPath()); err != nil {
		f.Result = "rename: " + err.Error()
		return
	}
	f.Revision++
	f.Result = fmt.Sprintf("saved revision %d · comments %d/%d · parse ok · %d bytes",
		f.Revision, after, before, len(out))
}

func (f *providerForm) conflict() {
	f.Result = fmt.Sprintf("409 config_revision_conflict: loaded revision %d, server has %d (simulated)", f.Revision-1, f.Revision)
}

// jsoncSetProvider writes one provider entry into the top-level
// "providers" object, replacing its value if it exists. Comments outside
// that value (including other providers' comments) are untouched.
func jsoncSetProvider(src, id string, value []byte) (string, error) {
	open, close, ok := findTopLevelObject(src, "providers")
	if !ok {
		return "", errors.New("no top-level providers object")
	}
	if vs, ve, found := findMember(src, open+1, close, id); found {
		return src[:vs] + indentJSON(value, "    ") + src[ve:], nil
	}
	sep := ""
	if hasMember(src, open+1, close) {
		sep = ","
	}
	ins := sep + "\n    " + strconv.Quote(id) + ": " + indentJSON(value, "    ")
	// Keep the closing brace's indentation.
	lineStart := strings.LastIndexByte(src[:close], '\n')
	if lineStart < 0 {
		return src[:close] + ins + "\n" + src[close:], nil
	}
	return src[:lineStart] + ins + "\n" + src[lineStart:], nil
}

func indentJSON(b []byte, prefix string) string {
	lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	for i := range lines {
		if i > 0 {
			lines[i] = prefix + lines[i]
		}
	}
	return strings.Join(lines, "\n")
}

// findTopLevelObject returns the span of the value of a top-level key that
// is an object: [open, close) where close is the index of '}'.
func findTopLevelObject(src, key string) (int, int, bool) {
	i := skipSpaceComments(src, 0)
	if i >= len(src) || src[i] != '{' {
		return 0, 0, false
	}
	i++
	for i < len(src) {
		i = skipSpaceComments(src, i)
		if i >= len(src) || src[i] == '}' {
			return 0, 0, false
		}
		if src[i] != '"' {
			return 0, 0, false
		}
		ke := scanStringEnd(src, i)
		k, err := strconv.Unquote(src[i:ke])
		if err != nil {
			return 0, 0, false
		}
		i = skipSpaceComments(src, ke)
		if i >= len(src) || src[i] != ':' {
			return 0, 0, false
		}
		i = skipSpaceComments(src, i+1)
		ve := scanValueEnd(src, i)
		if k == key && i < len(src) && src[i] == '{' {
			return i, ve - 1, true
		}
		i = skipSpaceComments(src, ve)
		if i < len(src) && src[i] == ',' {
			i++
		}
	}
	return 0, 0, false
}

func hasMember(src string, start, close int) bool {
	i := skipSpaceComments(src, start)
	return i < close && src[i] != '}'
}

// findMember returns the value span of a member of the object that starts
// at open+1 and ends at close.
func findMember(src string, start, close int, key string) (int, int, bool) {
	i := start
	for i < close {
		i = skipSpaceComments(src, i)
		if i >= close || src[i] == '}' {
			return 0, 0, false
		}
		if src[i] == ',' {
			i++
			continue
		}
		if src[i] != '"' {
			return 0, 0, false
		}
		ke := scanStringEnd(src, i)
		k, err := strconv.Unquote(src[i:ke])
		if err != nil {
			return 0, 0, false
		}
		i = skipSpaceComments(src, ke)
		if i >= close || src[i] != ':' {
			return 0, 0, false
		}
		i = skipSpaceComments(src, i+1)
		ve := scanValueEnd(src, i)
		if k == key {
			return i, ve, true
		}
		i = ve
	}
	return 0, 0, false
}

func skipSpaceComments(src string, i int) int {
	for i < len(src) {
		switch {
		case src[i] == ' ' || src[i] == '\t' || src[i] == '\r' || src[i] == '\n':
			i++
		case strings.HasPrefix(src[i:], "//"):
			if n := strings.IndexByte(src[i:], '\n'); n >= 0 {
				i += n + 1
			} else {
				i = len(src)
			}
		case strings.HasPrefix(src[i:], "/*"):
			if n := strings.Index(src[i+2:], "*/"); n >= 0 {
				i += n + 4
			} else {
				i = len(src)
			}
		default:
			return i
		}
	}
	return i
}

func scanStringEnd(src string, i int) int {
	// src[i] is the opening quote.
	i++
	for i < len(src) {
		switch src[i] {
		case '\\':
			i += 2
		case '"':
			return i + 1
		default:
			i++
		}
	}
	return len(src)
}

func scanValueEnd(src string, i int) int {
	i = skipSpaceComments(src, i)
	if i >= len(src) {
		return i
	}
	switch src[i] {
	case '"':
		return scanStringEnd(src, i)
	case '{', '[':
		open, closer := src[i], byte('}')
		if src[i] == '[' {
			closer = ']'
		}
		depth := 0
		for i < len(src) {
			switch {
			case src[i] == '"':
				i = scanStringEnd(src, i)
				continue
			case strings.HasPrefix(src[i:], "//"), strings.HasPrefix(src[i:], "/*"):
				i = skipSpaceComments(src, i)
				continue
			case src[i] == open:
				depth++
			case src[i] == closer:
				depth--
				if depth == 0 {
					return i + 1
				}
			}
			i++
		}
		return i
	default:
		for i < len(src) && !strings.ContainsRune(",}] \t\r\n", rune(src[i])) {
			i++
		}
		return i
	}
}

func commentCount(src string) int {
	n := 0
	i := 0
	for i < len(src) {
		switch {
		case src[i] == '"':
			i = scanStringEnd(src, i)
		case strings.HasPrefix(src[i:], "//"):
			n++
			i = skipSpaceComments(src, i)
		case strings.HasPrefix(src[i:], "/*"):
			n++
			i = skipSpaceComments(src, i)
		default:
			i++
		}
	}
	return n
}

// parseJSONC strips comments and trailing commas, then decodes.
func parseJSONC(src string, dst any) error {
	var b strings.Builder
	i := 0
	for i < len(src) {
		switch {
		case src[i] == '"':
			end := scanStringEnd(src, i)
			b.WriteString(src[i:end])
			i = end
		case strings.HasPrefix(src[i:], "//"):
			i = skipSpaceComments(src, i)
		case strings.HasPrefix(src[i:], "/*"):
			i = skipSpaceComments(src, i)
		default:
			b.WriteByte(src[i])
			i++
		}
	}
	s := b.String()
	// Drop trailing commas.
	for {
		j := strings.Index(s, ",}")
		k := strings.Index(s, ",]")
		if j < 0 && k < 0 {
			break
		}
		if j >= 0 && (k < 0 || j < k) {
			s = s[:j] + s[j+1:]
		} else {
			s = s[:k] + s[k+1:]
		}
	}
	return json.Unmarshal([]byte(s), dst)
}

func (a *app) p6Page(c *ui.Context) {
	t := c.Theme()
	ui.Column(c).Grow(1).Padding(16, 20).Gap(10).Children(func() {
		ui.Text(c, "P6 · provider editor").Bold().FontSize(20)
		ui.Text(c, "App-owned form over the provider write contract. The spike proves the JSONC comment-preserving edit, "+
			"the atomic write, and the revision conflict path. Credential values are never part of the form.").
			TextColor(t.TextMuted).MaxWidth(780)
		ui.Row(c).Gap(10).Children(func() {
			ui.Column(c).Width(260).Gap(6).Children(func() {
				ui.Text(c, "Provider ID").TextColor(t.TextMuted).FontSize(12)
				ui.TextInput(c, &a.provider.ID)
				ui.Text(c, "Base URL").TextColor(t.TextMuted).FontSize(12)
				ui.TextInput(c, &a.provider.BaseURL)
			})
			ui.Column(c).Width(260).Gap(6).Children(func() {
				ui.Text(c, "Protocol").TextColor(t.TextMuted).FontSize(12)
				ui.TextInput(c, &a.provider.Protocol)
				ui.Text(c, "Model").TextColor(t.TextMuted).FontSize(12)
				ui.TextInput(c, &a.provider.Model)
			})
			ui.Column(c).Gap(6).Children(func() {
				ui.Spacer(c)
				if ui.PrimaryButton(c, "Save with baseRevision").Clicked() {
					a.provider.save()
				}
				if ui.Button(c, "Simulate conflict").Clicked() {
					a.provider.conflict()
				}
				if ui.Button(c, "Reset doc").Clicked() {
					_ = os.Remove(a.provider.docPath())
					a.provider.Result = "doc removed; next save reseeds it"
				}
			})
		})
		if a.provider.Result != "" {
			ui.Text(c, a.provider.Result).TextColor(t.Success)
		}
		ui.Text(c, "Document: "+a.provider.docPath()).TextColor(t.TextMuted).FontSize(12)
		ui.Text(c, "Comments preserved outside the replaced provider value. The real server owns schema validation, "+
			"credential writes, and 409 handling (#13/#15 amendment).").TextColor(t.TextMuted).FontSize(12)
	})
}
