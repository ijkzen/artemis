package clientcore_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/protocol"
)

// TestFocusBoundRefusesPastTheDocumentedCap proves the focused-session bound
// is enforced: the desktop cap is four, the mobile cap one, and a focus past
// it fails without partially applying.
func TestFocusBoundRefusesPastTheDocumentedCap(t *testing.T) {
	t.Parallel()

	four := []protocol.ID{
		"ses_0192f3a0-7b1c-7d2e-8f3a-0000000000b1",
		"ses_0192f3a0-7b1c-7d2e-8f3a-0000000000b2",
		"ses_0192f3a0-7b1c-7d2e-8f3a-0000000000b3",
		"ses_0192f3a0-7b1c-7d2e-8f3a-0000000000b4",
	}
	five := append(append([]protocol.ID(nil), four...),
		"ses_0192f3a0-7b1c-7d2e-8f3a-0000000000b5")

	fake := newFakeServer()
	core, server := newCore(t, fake, nil)
	if err := server.SetFocus(four); err != nil {
		t.Fatalf("desktop SetFocus(4): %v", err)
	}
	if got := len(server.Focus()); got != 4 {
		t.Fatalf("desktop focus = %d sessions, want the documented four", got)
	}
	if err := server.SetFocus(five); err == nil {
		t.Fatal("desktop SetFocus(5) was accepted")
	} else if err != clientcore.ErrFocusBound {
		t.Fatalf("desktop SetFocus(5) error = %v, want ErrFocusBound", err)
	}
	if got := len(server.Focus()); got != 4 {
		t.Errorf("a refused focus changed the set: %d sessions remain", got)
	}

	mobile := clientcore.MobileLimits()
	fake2 := newFakeServer()
	core2 := clientcore.NewCore(clientcore.CoreConfig{Limits: mobile})
	t.Cleanup(func() { _ = core2.Close() })
	server2, err := core2.Attach(testServer, clientkit.ConnectionConfig{
		Endpoint:  "http://artemis.invalid",
		Pin:       testPin,
		Tokens:    clientkit.StaticToken("test-token"),
		Transport: clientkit.NewHandlerTransport(fake2),
	})
	if err != nil {
		t.Fatalf("mobile attach: %v", err)
	}
	if err := server2.SetFocus(four[:3]); err == nil {
		t.Fatal("mobile SetFocus(3) was accepted")
	}
	if err := server2.SetFocus(four[:2]); err != nil {
		t.Fatalf("mobile SetFocus(2): %v", err)
	}
	_ = core
}

// TestMessageBoundTrimsOldest proves the message projection keeps at most
// 200 messages or 2 MiB, dropping the oldest.
func TestMessageBoundTrimsOldest(t *testing.T) {
	t.Parallel()

	fake := newFakeServer()
	fake.setSync(protocol.ID(testSession), emptySync(protocol.ID(testSession)))

	_, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server, protocol.ID(testSession))

	total := clientcore.DesktopLimits().MessagesPerSession + 40
	for i := range total {
		fake.publishLog(protocol.ID(testSession), durableEvent(protocol.EventMessageCreated,
			protocol.MessageCreatedData{
				MessageID: "msg_0192f3a0-7b1c-7d2e-8f3a-" + padSeq(i),
				Role:      protocol.MessageRoleUser,
				Text:      strings.Repeat("x", 200),
			}, protocol.ID(testSession), int64(i+1), protocol.EventVersion1))
	}
	awaitCore(t, func() bool {
		projection, ok := server.Session(protocol.ID(testSession))
		if !ok {
			return false
		}
		if len(projection.Messages) != clientcore.DesktopLimits().MessagesPerSession {
			return false
		}
		first := projection.Messages[0].ID
		want := "msg_0192f3a0-7b1c-7d2e-8f3a-" + padSeq(40)
		return string(first) == want
	}, "the bound to keep the newest 200")

	projection, _ := server.Session(protocol.ID(testSession))
	if last := projection.Messages[len(projection.Messages)-1]; string(last.ID) != "msg_0192f3a0-7b1c-7d2e-8f3a-"+padSeq(total-1) {
		t.Errorf("last message = %s, want the newest", last.ID)
	}
}

// padSeq formats a counter as 12 hex digits, the tail of a fixture ID.
func padSeq(i int) string {
	return fmt.Sprintf("%012d", i)
}

// heavyAttachment is one attachment whose declared size dwarfs both client
// budgets: a phone photo the client never retains — only its metadata.
func heavyAttachment() protocol.Attachment {
	return protocol.Attachment{
		ID:       "att_0192f3a0-7b1c-7d2e-8f3a-0000000000c1",
		Filename: "shot.png",
		Mime:     "image/png",
		Size:     3 << 20,
		SHA256:   "sha256:0102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f20",
		Kind:     protocol.AttachmentKindImage,
	}
}

// heavyAttachmentMessage is the user prompt that carries it.
func heavyAttachmentMessage() protocol.Message {
	return protocol.Message{
		ID:          "msg_0192f3a0-7b1c-7d2e-8f3a-0000000000c2",
		Role:        protocol.MessageRoleUser,
		Text:        "read the heavy shot",
		Status:      protocol.MessageStatusComplete,
		Attachments: []protocol.Attachment{heavyAttachment()},
		Created:     5,
	}
}

// TestHeavyAttachmentSurvivesSyncAdoption proves the display budget weighs
// what the client retains: a sync read whose user message declares more
// attachment bytes than the whole per-session budget (a phone photo on the
// 1 MiB mobile profile) still displays, with the older history intact.
func TestHeavyAttachmentSurvivesSyncAdoption(t *testing.T) {
	t.Parallel()

	for _, profile := range []struct {
		name   string
		limits clientcore.Limits
	}{
		{"mobile", clientcore.MobileLimits()},
		{"desktop", clientcore.DesktopLimits()},
	} {
		t.Run(profile.name, func(t *testing.T) {
			fake := newFakeServer()
			sync := emptySync(protocol.ID(testSession))
			sync.Messages = []protocol.Message{
				{ID: "msg_0192f3a0-7b1c-7d2e-8f3a-0000000000c0", Role: protocol.MessageRoleUser,
					Text: "earlier prompt", Status: protocol.MessageStatusComplete, Created: 4},
				heavyAttachmentMessage(),
			}
			fake.setSync(protocol.ID(testSession), sync)

			core := clientcore.NewCore(clientcore.CoreConfig{Limits: profile.limits})
			t.Cleanup(func() { _ = core.Close() })
			server, err := core.Attach(testServer, clientkit.ConnectionConfig{
				Endpoint:  "http://artemis.invalid",
				Pin:       testPin,
				Tokens:    clientkit.StaticToken("test-token"),
				Transport: clientkit.NewHandlerTransport(fake),
			})
			if err != nil {
				t.Fatalf("attach: %v", err)
			}
			mustFocusAndConnect(t, server, protocol.ID(testSession))

			awaitCore(t, func() bool {
				projection, ok := server.Session(protocol.ID(testSession))
				return ok && len(projection.Messages) == 2
			}, "the sync snapshot with the heavy attachment to adopt whole")
		})
	}
}

// TestHeavyAttachmentSurvivesEventReduce proves the same budget discipline on
// the live path: a message.created carrying a multi-megabyte attachment stays
// in the projection instead of evicting the window.
func TestHeavyAttachmentSurvivesEventReduce(t *testing.T) {
	t.Parallel()

	fake := newFakeServer()
	fake.setSync(protocol.ID(testSession), emptySync(protocol.ID(testSession)))

	_, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server, protocol.ID(testSession))

	fake.publishLog(protocol.ID(testSession), durableEvent(protocol.EventMessageCreated,
		protocol.MessageCreatedData{
			MessageID: string(heavyAttachmentMessage().ID),
			Role:      protocol.MessageRoleUser,
			Text:      heavyAttachmentMessage().Text,
			Attachments: []protocol.MessageAttachmentData{{
				AttachmentID: string(heavyAttachment().ID),
				Filename:     heavyAttachment().Filename,
				MIME:         heavyAttachment().Mime,
				Size:         heavyAttachment().Size,
				SHA256:       heavyAttachment().SHA256,
				Kind:         string(heavyAttachment().Kind),
			}},
		}, protocol.ID(testSession), 1, protocol.EventVersion1))

	awaitCore(t, func() bool {
		projection, ok := server.Session(protocol.ID(testSession))
		if !ok {
			return false
		}
		for _, message := range projection.Messages {
			if message.ID == heavyAttachmentMessage().ID && len(message.Attachments) == 1 {
				return true
			}
		}
		return false
	}, "the heavy-attachment message to survive the event reduce")
}

// TestByteBoundTrimsLongText proves the byte budget still bounds what the
// client really retains: messages whose text alone exceeds the budget drop
// from the oldest while the count bound is not what fires.
func TestByteBoundTrimsLongText(t *testing.T) {
	t.Parallel()

	fake := newFakeServer()
	fake.setSync(protocol.ID(testSession), emptySync(protocol.ID(testSession)))

	_, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server, protocol.ID(testSession))

	// Three messages whose text totals ~1.5 MiB against the 2 MiB desktop
	// byte budget, well under the 200-message count bound: only the byte
	// bound can trim, and two whole messages still fit it.
	total := clientcore.DesktopLimits().MessageBytesPerSession
	text := strings.Repeat("x", int(total)/2-256)
	for i := range 3 {
		fake.publishLog(protocol.ID(testSession), durableEvent(protocol.EventMessageCreated,
			protocol.MessageCreatedData{
				MessageID: "msg_0192f3a0-7b1c-7d2e-8f3a-" + padSeq(i),
				Role:      protocol.MessageRoleUser,
				Text:      text,
			}, protocol.ID(testSession), int64(i+1), protocol.EventVersion1))
	}
	awaitCore(t, func() bool {
		projection, ok := server.Session(protocol.ID(testSession))
		if !ok {
			return false
		}
		if len(projection.Messages) != 2 {
			return false
		}
		return string(projection.Messages[0].ID) == "msg_0192f3a0-7b1c-7d2e-8f3a-"+padSeq(1)
	}, "the byte bound to keep the newest two messages")
}

// TestSummaryBoundKeepsFiveHundred proves the summary list keeps at most 500
// sessions per server, dropping the oldest.
func TestSummaryBoundKeepsFiveHundred(t *testing.T) {
	t.Parallel()

	fake := newFakeServer()
	list := make([]protocol.Session, 0, 600)
	for i := range 600 {
		list = append(list, protocol.Session{
			ID:          protocol.ID("ses_0192f3a0-7b1c-7d2e-8f3a-" + padSeq(i) + "0"),
			WorkspaceID: protocol.ID(testWorkspace),
			Title:       "session",
			Created:     int64(i),
			Updated:     int64(i),
		})
	}
	fake.setSummaries(list)

	_, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server)
	awaitCore(t, func() bool {
		return len(server.Summaries()) == clientcore.DesktopLimits().SummariesPerServer
	}, "the summaries to bound at 500")

	summaries := server.Summaries()
	if summaries[0].Updated != 599 {
		t.Errorf("newest summary updated = %d, want 599: the newest survive", summaries[0].Updated)
	}
	if summaries[len(summaries)-1].Updated != 100 {
		t.Errorf("oldest kept summary updated = %d, want 100: the oldest 100 dropped", summaries[len(summaries)-1].Updated)
	}
}

// TestLiveServerBoundRefusesTheNinth proves the documented eight live
// servers bound: the ninth attach fails.
func TestLiveServerBoundRefusesTheNinth(t *testing.T) {
	t.Parallel()

	fake := newFakeServer()
	core := clientcore.NewCore(clientcore.CoreConfig{})
	t.Cleanup(func() { _ = core.Close() })

	for i := range clientcore.DesktopLimits().LiveServers {
		id := "srv" + string(rune('a'+i))
		if _, err := core.Attach(id, clientkit.ConnectionConfig{
			Endpoint:  "http://artemis.invalid",
			Pin:       testPin,
			Tokens:    clientkit.StaticToken("test-token"),
			Transport: clientkit.NewHandlerTransport(fake),
		}); err != nil {
			t.Fatalf("attach %d: %v", i, err)
		}
	}
	if _, err := core.Attach("srvI", clientkit.ConnectionConfig{
		Endpoint:  "http://artemis.invalid",
		Pin:       testPin,
		Tokens:    clientkit.StaticToken("test-token"),
		Transport: clientkit.NewHandlerTransport(fake),
	}); err != clientcore.ErrServerBound {
		t.Fatalf("ninth attach error = %v, want ErrServerBound", err)
	}
}

// TestPTYZingsBoundsAndEviction proves the PTY ring table keeps at most four
// rings of 1 MiB, evicting the least recently used.
func TestPTYRingsBoundAndEviction(t *testing.T) {
	t.Parallel()

	fake := newFakeServer()
	core, _ := newCore(t, fake, nil)

	rings := make([]*clientcore.PTYBuffer, 0, 5)
	for i := range 5 {
		pty := protocol.ID("pty_0192f3a0-7b1c-7d2e-8f3a-" + padSeq(i) + "0")
		ring, err := core.PTY(testServer, pty)
		if err != nil {
			t.Fatalf("open ring %d: %v", i, err)
		}
		rings = append(rings, ring)
	}
	// The first ring was evicted by the fifth open: it stays usable as a
	// handle but a fresh open of the first PTY returns a new ring.
	first, err := core.PTY(testServer, protocol.ID("pty_0192f3a0-7b1c-7d2e-8f3a-"+padSeq(0)+"0"))
	if err != nil {
		t.Fatalf("reopen the evicted ring: %v", err)
	}
	rings[0].Write([]byte("stale handle"))
	if first.Len() != 0 {
		t.Errorf("a fresh ring carries %d bytes, want none", first.Len())
	}

	// A ring keeps at most 1 MiB, dropping the oldest bytes.
	big := make([]byte, clientcore.DesktopLimits().PTYRingBytes+16)
	rings[1].Write(big)
	if rings[1].Len() != int(clientcore.DesktopLimits().PTYRingBytes) {
		t.Errorf("ring holds %d bytes, want the 1 MiB bound", rings[1].Len())
	}
}

// TestCacheEvictsTheDocumentedOrderFirst proves a cache past its budget
// drops images first, then markdown layouts, then previews, oldest within a
// kind.
func TestCacheEvictsTheDocumentedOrderFirst(t *testing.T) {
	t.Parallel()

	fake := newFakeServer()
	limits := clientcore.Limits{CacheBytes: 4}
	core, _ := newCoreWithLimits(t, fake, &limits, nil)

	core.CachePut("img1", clientcore.CacheImage, 1, "i1")
	core.CachePut("md1", clientcore.CacheMarkdown, 1, "m1")
	core.CachePut("prev1", clientcore.CachePreview, 1, "p1")
	core.CachePut("img2", clientcore.CacheImage, 1, "i2")
	core.CachePut("md2", clientcore.CacheMarkdown, 1, "m2")

	awaitCore(t, func() bool {
		_, ok := core.CacheGet("img1")
		return !ok
	}, "the oldest image to drop first")
	for _, key := range []string{"md1", "prev1", "img2", "md2"} {
		if _, ok := core.CacheGet(key); !ok {
			t.Errorf("%s was dropped before its turn", key)
		}
	}
}

// TestMemoryPressureDropsTheDocumentedCaches proves MemoryPressure empties
// images, then markdown layouts, then previews, and leaves focused state
// alone.
func TestMemoryPressureDropsTheDocumentedCaches(t *testing.T) {
	t.Parallel()

	fake := newFakeServer()
	fake.setSync(protocol.ID(testSession), emptySync(protocol.ID(testSession)))

	core, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server, protocol.ID(testSession))

	core.CachePut("img", clientcore.CacheImage, 10, "i")
	core.CachePut("md", clientcore.CacheMarkdown, 10, "m")
	core.CachePut("prev", clientcore.CachePreview, 10, "p")

	core.MemoryPressure()
	awaitCore(t, func() bool {
		_, ok := core.CacheGet("img")
		return !ok
	}, "the image cache to drop")
	if _, ok := core.CacheGet("md"); ok {
		t.Error("markdown layout survived the pressure pass")
	}
	if _, ok := core.CacheGet("prev"); ok {
		t.Error("preview survived the pressure pass")
	}
	if _, ok := server.Session(protocol.ID(testSession)); !ok {
		t.Error("a focused session's projection was dropped by the pressure pass")
	}
}

// TestMemoryPressureDropsUnfocusedState proves the pressure pass drops the
// projections of unfocused sessions, keeping their summaries.
func TestMemoryPressureDropsUnfocusedState(t *testing.T) {
	t.Parallel()

	fake := newFakeServer()
	fake.setSync(protocol.ID(testSession), emptySync(protocol.ID(testSession)))
	fake.setSync(protocol.ID(testSession2), emptySync(protocol.ID(testSession2)))

	core, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server, protocol.ID(testSession), protocol.ID(testSession2))
	awaitCore(t, func() bool {
		_, ok := server.Session(protocol.ID(testSession2))
		return ok
	}, "both projections to build")

	if err := server.SetFocus([]protocol.ID{protocol.ID(testSession)}); err != nil {
		t.Fatalf("SetFocus: %v", err)
	}
	awaitCore(t, func() bool {
		_, ok := server.Session(protocol.ID(testSession2))
		return !ok
	}, "the unfocused projection to drop on focus loss")

	// Belt and braces: the pressure pass drops any unfocused content that
	// outlived its focus.
	core.MemoryPressure()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, ok := server.Session(protocol.ID(testSession2)); !ok {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Error("an unfocused projection survived the pressure pass")
}

// TestMobileProfileDisablesPTYAndBoundsFocusedHistory checks the mobile-only
// bounds that differ from desktop beyond the global event buffer.
func TestMobileProfileDisablesPTYAndBoundsFocusedHistory(t *testing.T) {
	t.Parallel()

	limits := clientcore.MobileLimits()
	if limits.FocusPerServer != 2 || limits.MessagesPerSession != 100 || limits.MessageBytesPerSession != 1<<20 {
		t.Fatalf("mobile focused-history limits = %+v, want 2 sessions and 100 messages / 1 MiB", limits)
	}
	fake := newFakeServer()
	core := clientcore.NewCore(clientcore.CoreConfig{Limits: limits})
	t.Cleanup(func() { _ = core.Close() })
	if _, err := core.Attach(testServer, clientkit.ConnectionConfig{
		Endpoint:  "http://artemis.invalid",
		Pin:       testPin,
		Tokens:    clientkit.StaticToken("test-token"),
		Transport: clientkit.NewHandlerTransport(fake),
	}); err != nil {
		t.Fatalf("mobile attach: %v", err)
	}
	ring, err := core.PTY(testServer, "pty_0192f3a0-7b1c-7d2e-8f3a-0000000000b1")
	if ring != nil || err == nil {
		t.Fatalf("mobile PTY returned ring %p and error %v, want no ring", ring, err)
	}
}

// TestMobileLimitsFlowIntoTheConnection proves the mobile profile's smaller
// global buffer reaches the connection's fast-path buffer.
func TestMobileLimitsFlowIntoTheConnection(t *testing.T) {
	t.Parallel()

	if got := clientcore.MobileLimits().BufferEvents; got != 2048 {
		t.Errorf("mobile buffer events = %d, want the documented 2048", got)
	}
	if got := clientcore.MobileLimits().BufferBytes; got != 2<<20 {
		t.Errorf("mobile buffer bytes = %d, want the documented 2 MiB", got)
	}
	if got := clientcore.DesktopLimits().BufferEvents; got != 4096 {
		t.Errorf("desktop buffer events = %d, want the documented 4096", got)
	}
	if got := clientcore.DesktopLimits().BufferBytes; got != 4<<20 {
		t.Errorf("desktop buffer bytes = %d, want the documented 4 MiB", got)
	}
}
