package config

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
)

// watchState owns the fsnotify watcher and the set of directories it monitors,
// mapped to the resolution keys that depend on them. Every mutation of the
// watch set goes through its mutex so a workspace registered on another
// goroutine can install its watches immediately.
type watchState struct {
	mu        sync.Mutex
	watcher   *fsnotify.Watcher
	dirKeys   map[string]map[string]bool
	specPaths map[string][]string
}

// newWatchState creates the filesystem watcher. A watcher that cannot be
// created leaves the manager on its bounded reconcile tick alone; construction
// of the manager still succeeds.
func newWatchState(logger *slog.Logger) *watchState {
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		logger.Warn("config: file watcher unavailable; falling back to periodic reconcile", "error", err)
		return nil
	}
	return &watchState{
		watcher:   watcher,
		dirKeys:   map[string]map[string]bool{},
		specPaths: map[string][]string{},
	}
}

func (w *watchState) close() error {
	if w == nil || w.watcher == nil {
		return nil
	}
	return w.watcher.Close()
}

func (w *watchState) events() <-chan fsnotify.Event {
	if w == nil || w.watcher == nil {
		return nil
	}
	return w.watcher.Events
}

func (w *watchState) errors() <-chan error {
	if w == nil || w.watcher == nil {
		return nil
	}
	return w.watcher.Errors
}

// sync installs the desired watch set and drops watches that no longer back
// any source. Directories that vanished between the scan and Add are skipped;
// a later event or reconcile installs them.
func (w *watchState) sync(desired map[string]map[string]bool, specPaths map[string][]string) {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for dir := range w.dirKeys {
		if _, keep := desired[dir]; !keep {
			_ = w.watcher.Remove(dir)
			delete(w.dirKeys, dir)
		}
	}
	for dir, keys := range desired {
		if _, keep := w.dirKeys[dir]; keep {
			w.dirKeys[dir] = keys
			continue
		}
		if err := w.watcher.Add(dir); err != nil {
			continue
		}
		w.dirKeys[dir] = keys
	}
	w.specPaths = specPaths
}

// handleEvent maps one filesystem event to the watch keys whose source
// fingerprint may have changed. It maintains dynamic directory watches:
// creating a directory inside a watched tree adds watches for the new
// subtree, and removing or renaming a watched directory drops its watches
// (the Create event on the surviving parent restores them if it reappears).
func (w *watchState) handleEvent(event fsnotify.Event) map[string]bool {
	if w == nil {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()

	name := filepath.Clean(event.Name)
	keys := w.keysForLocked(name)
	if event.Has(fsnotify.Remove) || event.Has(fsnotify.Rename) {
		w.dropSubtreeLocked(name)
	}
	if len(keys) == 0 {
		return nil
	}
	relevant := make(map[string]bool, len(keys))
	for key := range keys {
		if pathRelevant(name, w.specPaths[key]) {
			relevant[key] = true
		}
	}
	if len(relevant) == 0 {
		return nil
	}
	if event.Has(fsnotify.Create) {
		if info, err := os.Lstat(name); err == nil &&
			info.IsDir() && info.Mode()&os.ModeSymlink == 0 {
			w.addTreeLocked(name, relevant)
		}
	}
	return relevant
}

func (w *watchState) keysForLocked(name string) map[string]bool {
	keys := map[string]bool{}
	add := func(dir string) {
		for key := range w.dirKeys[dir] {
			keys[key] = true
		}
	}
	if _, ok := w.dirKeys[name]; ok {
		add(name)
	}
	for dir := filepath.Dir(name); ; dir = filepath.Dir(dir) {
		if _, ok := w.dirKeys[dir]; ok {
			add(dir)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
	}
	return keys
}

func (w *watchState) dropSubtreeLocked(dir string) {
	prefix := dir + string(os.PathSeparator)
	for watched := range w.dirKeys {
		if watched == dir || strings.HasPrefix(watched, prefix) {
			_ = w.watcher.Remove(watched)
			delete(w.dirKeys, watched)
		}
	}
}

func (w *watchState) addTreeLocked(root string, keys map[string]bool) {
	if len(keys) == 0 {
		return
	}
	info, err := os.Lstat(root)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return
	}
	add := func(dir string) {
		if existing, ok := w.dirKeys[dir]; ok {
			for key := range keys {
				existing[key] = true
			}
			return
		}
		if err := w.watcher.Add(dir); err != nil {
			return
		}
		owned := make(map[string]bool, len(keys))
		for key := range keys {
			owned[key] = true
		}
		w.dirKeys[dir] = owned
	}
	add(root)
	_ = filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil || path == root {
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if entry.IsDir() {
			add(path)
		}
		return nil
	})
}

// syncWatches recomputes the watched directory set from the current specs and
// brings the fsnotify watcher in line with it.
func (m *Manager) syncWatches() {
	if m.watch == nil {
		return
	}
	desired, specPaths := m.desiredWatches()
	m.watch.sync(desired, specPaths)
}

// desiredWatches returns the directory set to watch and, per key, the source
// paths an event must relate to before it dirties that key. Only directories
// that exist are returned: a missing source contributes its nearest existing
// ancestor directory so creating it fires a Create event.
func (m *Manager) desiredWatches() (map[string]map[string]bool, map[string][]string) {
	dirs := map[string]map[string]bool{}
	specPaths := map[string][]string{}
	addDir := func(dir, key string) {
		if dir == "" {
			return
		}
		if dirs[dir] == nil {
			dirs[dir] = map[string]bool{}
		}
		dirs[dir][key] = true
	}
	keys := append([]string{""}, m.WatchedRoots()...)
	for _, key := range keys {
		var paths []string
		bases := m.compatSkillBases(key)
		for _, base := range bases {
			base = filepath.Clean(base)
			paths = append(paths, base)
			if info, err := os.Lstat(base); err == nil &&
				info.IsDir() && info.Mode()&os.ModeSymlink == 0 {
				addTreeDirs(base, key, addDir)
			} else if dir := nearestExistingDir(filepath.Dir(base)); dir != "" {
				addDir(dir, key)
			}
		}
		for _, spec := range m.watchSpecs(key) {
			if spec.inMemory != nil {
				continue
			}
			path := filepath.Clean(spec.path)
			paths = append(paths, path)
			info, err := os.Lstat(path)
			switch {
			case err == nil && info.Mode()&os.ModeSymlink != 0:
				// A symlinked source is not followed out of the tree; the
				// containing directory is watched so replacing it fires.
				if dir := nearestExistingDir(filepath.Dir(path)); dir != "" {
					addDir(dir, key)
				}
			case err == nil && info.IsDir():
				addTreeDirs(path, key, addDir)
			default:
				if dir := nearestExistingDir(filepath.Dir(path)); dir != "" {
					addDir(dir, key)
				}
			}
		}
		specPaths[key] = paths
	}
	return dirs, specPaths
}

func (m *Manager) compatSkillBases(key string) []string {
	if key == "" {
		return []string{
			filepath.Join(m.opts.Home, ".claude", "skills"),
			filepath.Join(m.opts.Home, ".agents", "skills"),
		}
	}
	return []string{
		filepath.Join(key, ".claude", "skills"),
		filepath.Join(key, ".agents", "skills"),
	}
}

// addTreeDirs adds a directory tree to the desired set without descending
// through symlinks.
func addTreeDirs(root, key string, add func(string, string)) {
	info, err := os.Lstat(root)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return
	}
	add(root, key)
	_ = filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil || path == root {
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if entry.IsDir() {
			add(path, key)
		}
		return nil
	})
}

// nearestExistingDir walks up from dir to the closest existing real
// directory. It returns "" when no ancestor exists.
func nearestExistingDir(dir string) string {
	dir = filepath.Clean(dir)
	for {
		if info, err := os.Lstat(dir); err == nil &&
			info.IsDir() && info.Mode()&os.ModeSymlink == 0 {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

// pathRelevant reports whether an event path can affect one of a key's source
// paths: it is a source, below a source directory, or an ancestor that may
// bring a missing source into existence.
func pathRelevant(path string, specs []string) bool {
	path = filepath.Clean(path)
	sep := string(os.PathSeparator)
	for _, spec := range specs {
		spec = filepath.Clean(spec)
		if path == spec {
			return true
		}
		if strings.HasPrefix(path, spec+sep) {
			return true
		}
		if strings.HasPrefix(spec, path+sep) {
			return true
		}
	}
	return false
}

// watchLoop is the event-driven recursive watcher. fsnotify events mark the
// affected watch keys dirty, one debounce window coalesces a burst of edits,
// and the pre-refresh fingerprint check discards events that did not change
// any source (temporary files, chmod noise, duplicate deliveries). The
// reconcile ticker remains as a fallback for missed notifications.
func (m *Manager) watchLoop() {
	defer m.wg.Done()
	if m.watch != nil {
		defer func() { _ = m.watch.close() }()
	}
	events := m.watch.events()
	errs := m.watch.errors()

	reconcile := time.NewTicker(m.opts.ReconcileInterval)
	defer reconcile.Stop()

	dirty := map[string]bool{}
	stability := watchStability{candidates: map[string]string{}}
	// sourceReady reports whether a dirty key's source fingerprint has stayed
	// unchanged across one full debounce window relative to the last committed
	// fingerprint. Non-atomic writers truncate a file before writing it; only a
	// file state that persists for a whole debounce interval may be published.
	sourceReady := func(key string) (ready, wait bool) {
		fp := fingerprintSpecs(m.watchSpecs(key))
		m.mu.Lock()
		prev, seen := m.fingerprints[key]
		m.mu.Unlock()
		return stability.check(key, fp, prev, seen)
	}
	var timer *time.Timer
	var timerC <-chan time.Time
	stopTimer := func() {
		if timer == nil {
			return
		}
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timerC = nil
	}
	defer stopTimer()
	armTimer := func() {
		if timer == nil {
			timer = time.NewTimer(m.opts.Debounce)
		} else {
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(m.opts.Debounce)
		}
		timerC = timer.C
	}
	fullReconcile := func() {
		m.refresh("", ScopeGlobal, "", false)
		for _, root := range m.WatchedRoots() {
			m.refresh(root, ScopeProject, root, false)
		}
		m.syncWatches()
	}

	for {
		select {
		case <-m.ctx.Done():
			return
		case <-reconcile.C:
			// A missed notification or an overflow still converges.
			fullReconcile()
		case event, ok := <-events:
			if !ok {
				events = nil
				continue
			}
			keys := m.watch.handleEvent(event)
			if len(keys) == 0 {
				continue
			}
			added := false
			for key := range keys {
				if key != "" {
					m.mu.Lock()
					watched := m.watched[key]
					m.mu.Unlock()
					if !watched {
						continue
					}
				}
				dirty[key] = true
				added = true
			}
			if added {
				armTimer()
			}
		case err, ok := <-errs:
			if !ok {
				errs = nil
				continue
			}
			if errors.Is(err, fsnotify.ErrEventOverflow) {
				m.opts.Logger.Warn("config: watcher event overflow; reconciling", "error", err)
			} else {
				m.opts.Logger.Warn("config: watcher error; reconciling", "error", err)
			}
			dirty = map[string]bool{}
			stopTimer()
			fullReconcile()
		case <-timerC:
			timerC = nil
			pending := dirty
			dirty = map[string]bool{}
			globalRan := false
			retry := false
			if pending[""] {
				ready, wait := sourceReady("")
				if wait {
					dirty[""] = true
					retry = true
				}
				if ready {
					globalRan = true
					m.fingerprintChanged("")
					m.refresh("", ScopeGlobal, "", false)
					for _, root := range m.WatchedRoots() {
						m.refresh(root, ScopeProject, root, false)
						m.resetFingerprint(root)
					}
				}
				delete(pending, "")
			}
			if !globalRan && !retry && len(pending) > 0 {
				keys := make([]string, 0, len(pending))
				for key := range pending {
					keys = append(keys, key)
				}
				sort.Strings(keys)
				for _, key := range keys {
					m.mu.Lock()
					watched := m.watched[key]
					m.mu.Unlock()
					if !watched {
						stability.forget(key)
						continue
					}
					ready, wait := sourceReady(key)
					if wait {
						dirty[key] = true
						retry = true
					}
					if ready {
						m.fingerprintChanged(key)
						m.refresh(key, ScopeProject, key, false)
					}
				}
			}
			// Newly created directories or sources may have joined the watch
			// set during the debounce window.
			m.syncWatches()
			// Unchanged candidates need no fsnotify event to re-check; re-arm
			// the debounce until the file state stays stable for a window.
			if retry {
				armTimer()
			}
		}
	}
}

// fingerprintChanged records the current input fingerprint for key and
// reports whether it differed from the last recorded one. A key never seen
// before reports false so an initial observation is a baseline only.
func (m *Manager) fingerprintChanged(key string) bool {
	fingerprint := fingerprintSpecs(m.watchSpecs(key))
	m.mu.Lock()
	defer m.mu.Unlock()
	previous, seen := m.fingerprints[key]
	m.fingerprints[key] = fingerprint
	return seen && previous != fingerprint
}

// watchStability tracks candidate source fingerprints across debounce ticks.
// A changed fingerprint is promoted to ready only when it is identical at two
// consecutive ticks separated by a full debounce window; reverting to the
// committed fingerprint (or to another intermediate fingerprint) never
// promotes an intermediate state.
type watchStability struct {
	candidates map[string]string
}

func (s *watchStability) forget(key string) {
	delete(s.candidates, key)
}

func (s *watchStability) check(key, current, committed string, seenCommitted bool) (ready, wait bool) {
	if seenCommitted && committed == current {
		delete(s.candidates, key)
		return false, false
	}
	if prevCand, ok := s.candidates[key]; ok && prevCand == current {
		delete(s.candidates, key)
		return true, false
	}
	s.candidates[key] = current
	return false, true
}
