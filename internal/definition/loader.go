package definition

import (
	"io"

	"github.com/ijkzen/artemis/internal/pathjail"
	"github.com/ijkzen/artemis/internal/permission"
)

// readDefinition resolves path through the path jail and reads one definition
// file. A target whose canonical path names a sensitive file is refused: a
// repository cannot route a secret into an agent prompt, command template, or
// skill body through a symlink, matching the read tool's ask for sensitive
// files. It reports whether the resolved path was sensitive so the caller can
// say why the definition is gone.
func readDefinition(path string) (data []byte, sensitive bool, err error) {
	target, err := pathjail.Document(path)
	if err != nil {
		return nil, false, err
	}
	if permission.SensitivePath(target.Canonical) {
		return nil, true, nil
	}
	file, _, err := target.Open()
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = file.Close() }()
	data, err = io.ReadAll(file)
	if err != nil {
		return nil, false, err
	}
	return data, false, nil
}
