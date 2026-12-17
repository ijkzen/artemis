// Command checki18n runs MyGo's catalog checker over the client message
// catalogs. MyGo's checker accepts only flat keys (letters, digits and _),
// while the client catalog uses dotted namespaces ("settings.title"), so
// this copies each catalog with dots rewritten to underscores into a temp
// directory and checks that copy. Line numbers stay the originals: the
// rewrite is line-for-line.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

// topLevelKey matches the key of one top-level JSON object entry, keeping
// the indentation and the rest of the line untouched.
var topLevelKey = regexp.MustCompile(`(?m)^(\s*)"([^"]+)"(\s*:[^\r\n]*)(\r?\n|$)`)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "checki18n:", err)
		os.Exit(1)
	}
}

func run() error {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		return fmt.Errorf("locate the repository root")
	}
	root := filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
	src := filepath.Join(root, "internal", "clienttext", "locales")
	entries, err := os.ReadDir(src)
	if err != nil {
		return fmt.Errorf("read %s: %w", src, err)
	}
	tmp, err := os.MkdirTemp("", "artemis-i18n-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	dir := filepath.Join(tmp, "locales")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(src, name))
		if err != nil {
			return err
		}
		flat := flatten(string(data))
		var object map[string]json.RawMessage
		if err := json.Unmarshal([]byte(flat), &object); err != nil {
			return fmt.Errorf("%s: rewrite the keys: %w", name, err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(flat), 0o644); err != nil {
			return err
		}
	}
	config := "{\n  \"i18n\": {\n    \"dir\": \"locales\",\n    \"source\": \"en\"\n  }\n}\n"
	if err := os.WriteFile(filepath.Join(tmp, "mygo.json"), []byte(config), 0o644); err != nil {
		return err
	}
	cmd := exec.Command("go", "tool", "mygo", "i18n", "check", tmp)
	cmd.Dir = root
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("mygo i18n check: %w", err)
	}
	return nil
}

// flatten rewrites dotted keys of one catalog to MyGo's flat key form,
// leaving metadata keys (@...) and all values as they are.
func flatten(text string) string {
	return topLevelKey.ReplaceAllStringFunc(text, func(line string) string {
		m := topLevelKey.FindStringSubmatch(line)
		key := m[2]
		if strings.HasPrefix(key, "@") {
			return line
		}
		return m[1] + `"` + strings.ReplaceAll(key, ".", "_") + `"` + m[3] + m[4]
	})
}
