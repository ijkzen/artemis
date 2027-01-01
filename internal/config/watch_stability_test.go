package config_test

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/config"
)

// TestWatcherNeverPublishesTornEmptyConfig proves a non-atomic writer caught
// between truncating artemis.json and writing its new bytes does not publish
// the transient empty-file revision (an empty config resolves with no
// diagnostics and a distinct revision, causing a real config flap).
func TestWatcherNeverPublishesTornEmptyConfig(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	ch := filepath.Join(dir, "config")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(ch, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(ch, "artemis.json")
	writeBody := func(body string) {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Error(err)
		}
	}
	writeBody(`{"model":"local/stable"}`)

	// Compute the empty-file revision on this exact path (revision hashes the
	// source path as well as its content).
	writeBody("")
	emptyM := config.New(config.Options{ConfigHome: ch, Home: home})
	emptyRev := string(emptyM.Global().Revision)
	emptyM.Close()

	writeBody(`{"model":"local/stable"}`)
	var mu sync.Mutex
	var published []string
	m := config.New(config.Options{
		ConfigHome: ch, Home: home, Debounce: 3 * time.Millisecond,
		Publish: func(e config.Event) {
			mu.Lock()
			published = append(published, string(e.Revision))
			mu.Unlock()
		},
	})
	m.Global()

	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		// Simulate non-atomic writers: truncate, pause (writer goroutine
		// scheduled out), then write the new payload.
		for i := 0; i < 400; i++ {
			select {
			case <-stop:
				return
			default:
			}
			f, err := os.OpenFile(path, os.O_WRONLY|os.O_TRUNC, 0o600)
			if err != nil {
				continue
			}
			time.Sleep(300 * time.Microsecond)
			_, _ = f.WriteString(`{"model":"local/stable"}`)
			_ = f.Close()
		}
	}()

	deadline := time.After(15 * time.Second)
	for {
		select {
		case <-done:
			goto finished
		case <-deadline:
			close(stop)
			<-done
			t.Fatal("writer did not finish within 15s")
		}
	}

finished:
	// Allow in-flight debounce windows to drain before inspecting outcomes.
	time.Sleep(300 * time.Millisecond)
	close(stop)
	m.Close()

	mu.Lock()
	defer mu.Unlock()
	torn := 0
	for _, rev := range published {
		if rev == emptyRev {
			torn++
		}
	}
	if torn > 0 {
		t.Errorf("published %d transient empty-file config updates (%d total publishes), want 0", torn, len(published))
	}
}
