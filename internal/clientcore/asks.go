package clientcore

import (
	"context"
	"net/http"
	"sort"

	"github.com/ijkzen/artemis/protocol"
)

// sessionAsks holds one session's OWN pending permissions and questions plus
// their reply overlay, independent of whether the session is focused. It never
// touches sessionState so unfocused child asks never masquerade as a loaded
// transcript projection.
type sessionAsks struct {
	proj    SessionProjection
	permGen uint64
	qGen    uint64
}

func (s *ServerCore) sessionAsksLocked(id protocol.ID) *sessionAsks {
	ap, ok := s.asks[id]
	if !ok {
		ap = &sessionAsks{}
		s.asks[id] = ap
	}
	return ap
}

// isSessionAskEvent reports whether the event mutates pending asks.
func isSessionAskEvent(eventType string) bool {
	switch eventType {
	case protocol.EventPermissionAsked, protocol.EventPermissionReplied,
		protocol.EventPermissionCancelled, protocol.EventQuestionAsked,
		protocol.EventQuestionReplied, protocol.EventQuestionCancelled:
		return true
	}
	return false
}

// applyAskEventLocked reduces one permission/question ask event into the
// owning session's ask bucket. It runs for both focused and unfocused
// sessions, so a subagent's approval never depends on its tab being open.
// Callers hold s.mu.
func (s *ServerCore) applyAskEventLocked(session protocol.ID, envelope protocol.EventEnvelope) {
	// A focused session receives transient events on both the global feed
	// and its own log stream; envelope ID dedupes across both streams and
	// survives focus changes.
	if !s.askDedup.firstTransient(envelope.ID) {
		return
	}
	version := protocol.EventVersion1
	if meta, ok := envelope.Durable.Get(); ok {
		version = meta.Version
	}
	data, err := protocol.DecodeEventData(envelope.Type, version, envelope.Data)
	if err != nil {
		return
	}
	ap := s.sessionAsksLocked(session)
	changed := false
	switch payload := data.(type) {
	case *protocol.QuestionAskedData:
		ap.proj.upsertQuestion(wireQuestion(payload.Question))
		ap.qGen++
		changed = true
	case *protocol.QuestionRepliedData:
		if !s.selfSettledLocked(session, payload.QuestionID) {
			ap.proj.recordQuestionResolution(payload)
		}
		removeQuestion(&ap.proj, protocol.ID(payload.QuestionID))
		ap.qGen++
		changed = true
	case *protocol.QuestionCancelledData:
		ap.proj.recordCancellation(protocol.ID(payload.QuestionID), payload.Reason)
		removeQuestion(&ap.proj, protocol.ID(payload.QuestionID))
		ap.qGen++
		changed = true
	case *protocol.PermissionAskedData:
		request := wirePermissionRequest(payload.Request)
		ap.proj.upsertPermission(request)
		if request.Required {
			ap.proj.markAlwaysUnavailable(request.ID)
		}
		ap.permGen++
		changed = true
	case *protocol.PermissionRepliedData:
		if !s.selfSettledLocked(session, payload.RequestID) {
			ap.proj.recordPermissionResolution(payload)
		}
		removePermission(&ap.proj, protocol.ID(payload.RequestID))
		ap.permGen++
		changed = true
	case *protocol.PermissionCancelledData:
		ap.proj.recordCancellation(protocol.ID(payload.RequestID), payload.Reason)
		removePermission(&ap.proj, protocol.ID(payload.RequestID))
		ap.permGen++
		changed = true
	}
	if changed {
		s.reconcileApprovalIntentLocked(session)
		s.pruneSessionAsksLocked(session)
	}
}

func applyPermissionList(ap *sessionAsks, list []protocol.PermissionRequest) {
	ap.proj.Permissions = append([]protocol.PermissionRequest(nil), list...)
	for _, request := range ap.proj.Permissions {
		if request.Required {
			ap.proj.markAlwaysUnavailable(request.ID)
		}
	}
	ap.proj.AlwaysUnavailable = retainRequestIDs(ap.proj.AlwaysUnavailable, ap.proj.Permissions)
	ap.permGen++
}

func applyQuestionList(ap *sessionAsks, list []protocol.Question) {
	ap.proj.Questions = append([]protocol.Question(nil), list...)
	ap.qGen++
}

// pruneSessionAsksLocked drops a bucket once nothing in it is observable.
func (s *ServerCore) pruneSessionAsksLocked(session protocol.ID) {
	ap, ok := s.asks[session]
	if !ok {
		return
	}
	if len(ap.proj.Permissions) == 0 && len(ap.proj.Questions) == 0 &&
		len(ap.proj.Resolved) == 0 && len(ap.proj.ReplyingRequests) == 0 {
		delete(s.asks, session)
	}
}

// parentOfLocked returns the parent session ID when known from the focused
// projection or the summary list. Session parentage never changes.
func (s *ServerCore) parentOfLocked(id protocol.ID) (protocol.ID, bool) {
	remember := func(parent protocol.ID) (protocol.ID, bool) {
		if parent == "" {
			return "", false
		}
		if s.parents == nil {
			s.parents = map[protocol.ID]protocol.ID{}
		}
		s.parents[id] = parent
		return parent, true
	}
	if st, ok := s.sessions[id]; ok && st.projection.Session.ID == id {
		if parent, has := st.projection.Session.ParentID.Get(); has && parent != "" {
			return remember(parent)
		}
		return "", false
	}
	for _, summary := range s.summaries.items {
		if summary.ID == id {
			parent, has := summary.ParentID.Get()
			if !has {
				return "", false
			}
			return remember(parent)
		}
	}
	if parent, ok := s.parents[id]; ok && parent != "" {
		return parent, true
	}
	return "", false
}

// rootSessionLocked walks parent links to the root session, bounded against
// malformed cycles.
func (s *ServerCore) rootSessionLocked(id protocol.ID) protocol.ID {
	cur := id
	for depth := 0; depth < 32; depth++ {
		parent, ok := s.parentOfLocked(cur)
		if !ok || parent == "" || parent == cur {
			return cur
		}
		cur = parent
	}
	return cur
}

// familyAsksIDsLocked returns rootID and the IDs of ask buckets belonging to
// rootID's subtree. For a non-root session it returns only the session itself:
// a child session's own view never aggregates its siblings.
func (s *ServerCore) familyAsksIDsLocked(id protocol.ID) []protocol.ID {
	if _, hasParent := s.parentOfLocked(id); hasParent {
		return []protocol.ID{id}
	}
	ids := []protocol.ID{id}
	for askID := range s.asks {
		if askID == id {
			continue
		}
		if _, hasParent := s.parentOfLocked(askID); hasParent && s.rootSessionLocked(askID) == id {
			ids = append(ids, askID)
		}
	}
	rest := ids[1:]
	sort.Slice(rest, func(i, j int) bool { return rest[i] < rest[j] })
	return ids
}

// mergedAsksLocked merges the five ask-owned fields from the given session
// buckets in a deterministic order. Slices and maps are freshly allocated.
func (s *ServerCore) mergedAsksLocked(ids []protocol.ID) SessionProjection {
	var out SessionProjection
	for _, id := range ids {
		ap, ok := s.asks[id]
		if !ok {
			continue
		}
		for _, request := range ap.proj.Permissions {
			out.upsertPermission(request)
		}
		for _, question := range ap.proj.Questions {
			out.upsertQuestion(question)
		}
		for id := range ap.proj.AlwaysUnavailable {
			out.markAlwaysUnavailable(id)
		}
		for id := range ap.proj.ReplyingRequests {
			out.markReplying(id)
		}
		for id, resolved := range ap.proj.Resolved {
			out.recordResolution(id, resolved)
		}
	}
	out.AlwaysUnavailable = retainRequestIDs(out.AlwaysUnavailable, out.Permissions)
	sort.SliceStable(out.Permissions, func(i, j int) bool {
		if out.Permissions[i].CreatedAt != out.Permissions[j].CreatedAt {
			return out.Permissions[i].CreatedAt < out.Permissions[j].CreatedAt
		}
		return out.Permissions[i].ID < out.Permissions[j].ID
	})
	sort.SliceStable(out.Questions, func(i, j int) bool {
		if out.Questions[i].CreatedAt != out.Questions[j].CreatedAt {
			return out.Questions[i].CreatedAt < out.Questions[j].CreatedAt
		}
		return out.Questions[i].ID < out.Questions[j].ID
	})
	return out
}

func (s *ServerCore) mergedAsksForViewLocked(id protocol.ID) SessionProjection {
	return s.mergedAsksLocked(s.familyAsksIDsLocked(id))
}

// reconcileApprovalIntentLocked keeps the approval attention on the ROOT
// session's family, never on a hidden child session row. When the root is
// open on a foreground window fireAttention suppresses the background
// notification and the ask card itself is already on screen.
func (s *ServerCore) reconcileApprovalIntentLocked(session protocol.ID) {
	root := s.rootSessionLocked(session)
	if root != session {
		s.core.clearAttentionKind(s.id, session, AttentionApproval)
	}
	s.reconcileRootApprovalIntentLocked(root)
}

func (s *ServerCore) reconcileRootApprovalIntentLocked(root protocol.ID) {
	merged := s.mergedAsksLocked(s.familyAsksIDsLocked(root))
	if len(merged.Permissions) > 0 || len(merged.Questions) > 0 {
		s.core.fireAttention(s, root, AttentionApproval, firstRequestID(&merged))
		return
	}
	s.core.clearAttentionKind(s.id, root, AttentionApproval)
}

// deleteSessionAsksLocked drops one deleted session's ask bucket and repairs
// its root's attention without letting a deleted root's leftover children
// recreate an intent for the dead root.
func (s *ServerCore) deleteSessionAsksLocked(session protocol.ID) {
	root := s.rootSessionLocked(session)
	delete(s.asks, session)
	s.core.clearAttentionKind(s.id, session, AttentionApproval)
	if root != session {
		s.reconcileRootApprovalIntentLocked(root)
	}
}

// refetchChildAsksLocked fetches pending asks for unfocused busy child
// sessions (cold start: the volatile feed never replays earlier asks) and for
// unfocused sessions that still hold ask buckets (reconnect gap repair).
// Generation counters stop an older HTTP response from clobbering a live
// event that landed after the fetch began. Callers hold s.mu on the owner
// goroutine.
func (s *ServerCore) refetchChildAsksLocked() {
	conn := s.conn
	if conn == nil {
		return
	}
	type target struct {
		id            protocol.ID
		permGen, qGen uint64
	}
	seen := map[protocol.ID]bool{}
	var targets []target
	add := func(id protocol.ID) {
		if id == "" || seen[id] || s.isFocused(id) {
			return
		}
		seen[id] = true
		ap := s.sessionAsksLocked(id)
		targets = append(targets, target{id: id, permGen: ap.permGen, qGen: ap.qGen})
	}
	for _, summary := range s.summaries.items {
		parent, hasParent := summary.ParentID.Get()
		if hasParent && parent != "" && summary.Status == protocol.SessionStatusBusy {
			add(summary.ID)
		}
	}
	for id, ap := range s.asks {
		if len(ap.proj.Permissions) > 0 || len(ap.proj.Questions) > 0 {
			add(id)
		}
	}
	if len(targets) == 0 {
		return
	}
	go func() {
		for _, tgt := range targets {
			plist, perr := conn.ListPermissions(context.Background(), tgt.id)
			qlist, qerr := conn.ListQuestions(context.Background(), tgt.id)
			s.enqueue(func() {
				s.mu.Lock()
				defer s.mu.Unlock()
				if s.conn != conn {
					return
				}
				ap := s.sessionAsksLocked(tgt.id)
				changed := false
				if ap.permGen == tgt.permGen {
					switch {
					case perr == nil && plist != nil:
						applyPermissionList(ap, plist.Requests)
						changed = true
					case isAPI(perr, http.StatusNotFound, ""):
						applyPermissionList(ap, nil)
						changed = true
					}
				}
				if ap.qGen == tgt.qGen {
					switch {
					case qerr == nil && qlist != nil:
						applyQuestionList(ap, qlist.Questions)
						changed = true
					case isAPI(qerr, http.StatusNotFound, ""):
						applyQuestionList(ap, nil)
						changed = true
					}
				}
				s.pruneSessionAsksLocked(tgt.id)
				if changed {
					s.reconcileApprovalIntentLocked(tgt.id)
					s.core.changed()
				}
			})
		}
	}()
}
