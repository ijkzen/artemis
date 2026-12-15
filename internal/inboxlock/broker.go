// Package inboxlock holds the session inbox items' edit locks in memory. One
// editor at a time may rewrite a queued item: the lock is what every other
// client sees as "being edited elsewhere", and any client may release it. A
// lock disappears when the server restarts, like the asks the question broker
// holds; a queue item outlives the restart, so a held item is never stranded.
package inboxlock

import (
	"errors"
	"log/slog"
	"strings"
	"sync"

	"github.com/ijkzen/artemis/protocol"
)

// Errors the lock calls return, matched with errors.Is.
var (
	// ErrLocked reports that another editor holds the item's lock.
	ErrLocked = errors.New("inboxlock: the item is locked by another editor")
	// ErrHeld reports that the editor already holds a lock.
	ErrHeld = errors.New("inboxlock: the editor already holds a lock")
)

// Options configures a broker.
type Options struct {
	// Logger receives release diagnostics. Nil logs nowhere.
	Logger *slog.Logger
	// Publish emits the transient lock events. Nil keeps the lock invisible
	// to event subscribers, which is the embedded build's behavior.
	Publish func(eventType, sessionID, workspaceID string, data protocol.EventData)
	// WorkspaceOf resolves the workspace an event publishes under. Nil
	// publishes with an empty workspace.
	WorkspaceOf func(sessionID string) string
}

// Broker holds pending edit locks in memory, keyed by session and item.
type Broker struct {
	opts Options

	mu   sync.Mutex
	held map[string]string // "session\x1fitem" -> editor
}

// NewBroker returns a broker. Callers create one per server.
func NewBroker(opts Options) *Broker {
	return &Broker{opts: opts, held: map[string]string{}}
}

func key(sessionID, itemID string) string {
	return sessionID + "\x1f" + itemID
}

// Lock takes the item's edit lock for the editor and publishes the transient
// inbox.locked. Another editor's lock is ErrLocked; a second lock for the
// same editor is ErrHeld, so one editor edits one item at a time.
func (b *Broker) Lock(sessionID, itemID, editor string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	k := key(sessionID, itemID)
	if current, ok := b.held[k]; ok {
		if current == editor {
			return ErrHeld
		}
		return ErrLocked
	}
	for _, held := range b.held {
		if held == editor {
			return ErrHeld
		}
	}
	b.held[k] = editor
	b.publishLocked(sessionID, itemID, editor)
	return nil
}

// Release drops the item's edit lock, whoever holds it, and publishes the
// transient inbox.unlocked. It reports whether a lock was held; releasing an
// unlocked item succeeds all the same, so an orphaned lock is always
// recoverable.
func (b *Broker) Release(sessionID, itemID string) bool {
	b.mu.Lock()
	k := key(sessionID, itemID)
	editor, ok := b.held[k]
	if ok {
		delete(b.held, k)
	}
	b.mu.Unlock()
	if ok {
		b.publishUnlocked(sessionID, itemID)
		if b.opts.Logger != nil {
			b.opts.Logger.Debug("inboxlock: released", "session", sessionID, "item", itemID, "editor", editor)
		}
	}
	return ok
}

// Held returns the editor holding the item's lock, empty when none does. The
// queue consults it before delivering an item.
func (b *Broker) Held(sessionID, itemID string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.held[key(sessionID, itemID)]
}

// SessionLocks returns the session's held item IDs, unordered.
func (b *Broker) SessionLocks(sessionID string) []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	prefix := sessionID + "\x1f"
	var items []string
	for k := range b.held {
		if item, ok := strings.CutPrefix(k, prefix); ok {
			items = append(items, item)
		}
	}
	return items
}

// Edit runs apply while the broker holds its lock table, so a concurrent
// release cannot interleave between the ownership check and the item's
// durable append. It reports whether the editor held the lock.
func (b *Broker) Edit(sessionID, itemID, editor string, apply func() error) (bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.held[key(sessionID, itemID)] != editor {
		return false, nil
	}
	return true, apply()
}

// EditAndRelease runs apply while the broker holds its lock table and drops
// the item's lock in the same critical section when the apply lands: the
// edit replaced the content, so the lock's purpose is served, and releasing
// it any later would race a lock another editor took in between.
func (b *Broker) EditAndRelease(sessionID, itemID, editor string, apply func() error) (bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.held[key(sessionID, itemID)] != editor {
		return false, nil
	}
	err := apply()
	if err == nil {
		delete(b.held, key(sessionID, itemID))
		b.publishUnlocked(sessionID, itemID)
	}
	return true, err
}

func (b *Broker) publishLocked(sessionID, itemID, editor string) {
	if b.opts.Publish == nil {
		return
	}
	b.opts.Publish(protocol.EventInboxLocked, sessionID, b.workspace(sessionID),
		&protocol.InboxLockedData{ItemID: itemID, Editor: editor})
}

func (b *Broker) publishUnlocked(sessionID, itemID string) {
	if b.opts.Publish == nil {
		return
	}
	b.opts.Publish(protocol.EventInboxUnlocked, sessionID, b.workspace(sessionID),
		&protocol.InboxUnlockedData{ItemID: itemID})
}

func (b *Broker) workspace(sessionID string) string {
	if b.opts.WorkspaceOf == nil {
		return ""
	}
	return b.opts.WorkspaceOf(sessionID)
}
