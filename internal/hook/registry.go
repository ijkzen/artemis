package hook

import "sync"

// Domains and hook names, as OpenCode names them.
const (
	DomainSession    = "session"
	DomainPermission = "permission"
	DomainShell      = "shell"
	DomainTool       = "tool"
	DomainAISDK      = "aisdk"

	HookPrompt        = "prompt"
	HookContext       = "context"
	HookCompaction    = "compaction"
	HookGenerate      = "generate"
	HookTitle         = "title"
	HookModelRequest  = "model.request"
	HookHTTPRequest   = "http.request"
	HookHTTPResponse  = "http.response"
	HookWSHandshake   = "experimental.ws.handshake"
	HookWSSend        = "experimental.ws.send"
	HookWSReceive     = "experimental.ws.receive"
	HookRetry         = "retry"
	HookStop          = "stop"
	HookEvaluate      = "evaluate"
	HookCreateBefore  = "create.before"
	HookExecuteBefore = "execute.before"
	HookExecuteAfter  = "execute.after"
	HookSDK           = "sdk"
	HookLanguage      = "language"
)

// ModelHookOption limits a model-scoped hook to one provider. An empty
// ProviderID applies the hook to every provider, matching OpenCode's
// ModelHookOptions.
type ModelHookOption struct {
	ProviderID string
}

type hookKey struct {
	domain string
	name   string
}

type entry struct {
	providerID string
	callback   any
}

// Registry holds hook registrations. A nil Registry is valid and no-ops, so
// callers need no nil checks. It is safe for concurrent registration,
// disposal, and triggering.
type Registry struct {
	mu      sync.RWMutex
	entries map[hookKey][]*entry
}

// NewRegistry returns an empty registry.
func NewRegistry() *Registry {
	return &Registry{entries: map[hookKey][]*entry{}}
}

// Registration is the handle returned by an On* method. Dispose is idempotent
// and removes only this registration, in the same spirit as OpenCode's
// Registration.dispose.
type Registration struct {
	registry *Registry
	key      hookKey
	target   *entry
}

// Dispose removes the registration. Calling it more than once is a no-op.
func (r *Registration) Dispose() {
	if r == nil || r.registry == nil || r.target == nil {
		return
	}
	r.registry.remove(r.key, r.target)
}

func providerFrom(options []ModelHookOption) string {
	providerID := ""
	for _, option := range options {
		if option.ProviderID != "" {
			providerID = option.ProviderID
		}
	}
	return providerID
}

func registerEvent[E any](r *Registry, key hookKey, callback func(*E), options []ModelHookOption) *Registration {
	if r == nil || callback == nil {
		return &Registration{}
	}
	return registerCallback(r, key, callback, providerFrom(options))
}

func registerCallback(r *Registry, key hookKey, callback any, providerID string) *Registration {
	item := &entry{providerID: providerID, callback: callback}
	r.mu.Lock()
	if r.entries == nil {
		r.entries = map[hookKey][]*entry{}
	}
	r.entries[key] = append(r.entries[key], item)
	r.mu.Unlock()
	return &Registration{registry: r, key: key, target: item}
}

func (r *Registry) remove(key hookKey, target *entry) {
	r.mu.Lock()
	defer r.mu.Unlock()
	list := r.entries[key]
	for i, item := range list {
		if item != target {
			continue
		}
		next := append(append([]*entry(nil), list[:i]...), list[i+1:]...)
		if len(next) == 0 {
			delete(r.entries, key)
		} else {
			r.entries[key] = next
		}
		return
	}
}

func (r *Registry) snapshot(key hookKey) []*entry {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	list := r.entries[key]
	if len(list) == 0 {
		return nil
	}
	// Copy so a callback that registers or disposes cannot mutate the slice
	// being iterated, and so the lock is not held while user code runs.
	out := make([]*entry, len(list))
	copy(out, list)
	return out
}

func runEvent[E any](r *Registry, key hookKey, event *E, providerID string) *E {
	if r == nil || event == nil {
		return event
	}
	for _, item := range r.snapshot(key) {
		if item.providerID != "" && item.providerID != providerID {
			continue
		}
		item.callback.(func(*E))(event)
	}
	return event
}

func runEventError[E any](r *Registry, key hookKey, event *E) error {
	if r == nil || event == nil {
		return nil
	}
	for _, item := range r.snapshot(key) {
		if err := item.callback.(func(*E) error)(event); err != nil {
			return err
		}
	}
	return nil
}

// Has reports whether any registration matches domain, name, and providerID.
// An empty providerID matches only unscoped registrations for model hooks;
// callers that do not know the provider may pass "" to check for an unscoped
// registration only, so callers driving a request pass the model's provider.
func (r *Registry) Has(domain, name, providerID string) bool {
	if r == nil {
		return false
	}
	for _, item := range r.snapshot(hookKey{domain: domain, name: name}) {
		if item.providerID == "" || item.providerID == providerID {
			return true
		}
	}
	return false
}

// Session hooks.

// OnSessionPrompt registers a session.prompt hook. The event carries no
// model, so it takes no provider option.
func (r *Registry) OnSessionPrompt(callback func(*SessionPrompt)) *Registration {
	return registerEvent(r, hookKey{DomainSession, HookPrompt}, callback, nil)
}

// OnSessionContext registers a session.context hook.
func (r *Registry) OnSessionContext(callback func(*SessionContext), options ...ModelHookOption) *Registration {
	return registerEvent(r, hookKey{DomainSession, HookContext}, callback, options)
}

// OnSessionCompaction registers a session.compaction hook.
func (r *Registry) OnSessionCompaction(callback func(*SessionCompaction), options ...ModelHookOption) *Registration {
	return registerEvent(r, hookKey{DomainSession, HookCompaction}, callback, options)
}

// OnSessionGenerate registers a session.generate hook.
func (r *Registry) OnSessionGenerate(callback func(*SessionGenerate), options ...ModelHookOption) *Registration {
	return registerEvent(r, hookKey{DomainSession, HookGenerate}, callback, options)
}

// OnSessionTitle registers a session.title hook.
func (r *Registry) OnSessionTitle(callback func(*SessionTitle), options ...ModelHookOption) *Registration {
	return registerEvent(r, hookKey{DomainSession, HookTitle}, callback, options)
}

// OnSessionModelRequest registers a session.model.request hook.
func (r *Registry) OnSessionModelRequest(callback func(*SessionModelRequest), options ...ModelHookOption) *Registration {
	return registerEvent(r, hookKey{DomainSession, HookModelRequest}, callback, options)
}

// OnSessionHTTPRequest registers a session.http.request hook.
func (r *Registry) OnSessionHTTPRequest(callback func(*SessionHTTPRequest), options ...ModelHookOption) *Registration {
	return registerEvent(r, hookKey{DomainSession, HookHTTPRequest}, callback, options)
}

// OnSessionHTTPResponse registers a session.http.response hook.
func (r *Registry) OnSessionHTTPResponse(callback func(*SessionHTTPResponse), options ...ModelHookOption) *Registration {
	return registerEvent(r, hookKey{DomainSession, HookHTTPResponse}, callback, options)
}

// OnSessionWebSocketHandshake registers an experimental.ws.handshake hook.
func (r *Registry) OnSessionWebSocketHandshake(callback func(*SessionWebSocketHandshake), options ...ModelHookOption) *Registration {
	return registerEvent(r, hookKey{DomainSession, HookWSHandshake}, callback, options)
}

// OnSessionWebSocketSend registers an experimental.ws.send hook.
func (r *Registry) OnSessionWebSocketSend(callback func(*SessionWebSocketSend), options ...ModelHookOption) *Registration {
	return registerEvent(r, hookKey{DomainSession, HookWSSend}, callback, options)
}

// OnSessionWebSocketReceive registers an experimental.ws.receive hook.
func (r *Registry) OnSessionWebSocketReceive(callback func(*SessionWebSocketReceive), options ...ModelHookOption) *Registration {
	return registerEvent(r, hookKey{DomainSession, HookWSReceive}, callback, options)
}

// OnSessionRetry registers a session.retry hook.
func (r *Registry) OnSessionRetry(callback func(*SessionRetry), options ...ModelHookOption) *Registration {
	return registerEvent(r, hookKey{DomainSession, HookRetry}, callback, options)
}

// OnSessionStop registers a session.stop hook (Artemis delivery-gate extension).
func (r *Registry) OnSessionStop(callback func(*SessionStop), options ...ModelHookOption) *Registration {
	return registerEvent(r, hookKey{DomainSession, HookStop}, callback, options)
}

// Permission hooks.

// OnPermissionEvaluate registers a permission.evaluate hook.
func (r *Registry) OnPermissionEvaluate(callback func(*PermissionEvaluation)) *Registration {
	return registerEvent(r, hookKey{DomainPermission, HookEvaluate}, callback, nil)
}

// Shell hooks.

// OnShellCreateBefore registers a shell.create.before hook.
func (r *Registry) OnShellCreateBefore(callback func(*ShellCreateBefore)) *Registration {
	return registerEvent(r, hookKey{DomainShell, HookCreateBefore}, callback, nil)
}

// Tool hooks.

// OnToolExecuteBefore registers a tool.execute.before hook. Returning a
// *ToolError rejects the call before the tool runs; any other error is also
// treated as a tool failure.
func (r *Registry) OnToolExecuteBefore(callback func(*ToolExecuteBefore) error) *Registration {
	if r == nil || callback == nil {
		return &Registration{}
	}
	return registerCallback(r, hookKey{DomainTool, HookExecuteBefore}, callback, "")
}

// OnToolExecuteAfter registers a tool.execute.after hook.
func (r *Registry) OnToolExecuteAfter(callback func(*ToolExecuteAfter)) *Registration {
	return registerEvent(r, hookKey{DomainTool, HookExecuteAfter}, callback, nil)
}

// AISDK hooks.

// OnAISDKSDK registers an aisdk.sdk hook.
func (r *Registry) OnAISDKSDK(callback func(*AISDKSDK), options ...ModelHookOption) *Registration {
	return registerEvent(r, hookKey{DomainAISDK, HookSDK}, callback, options)
}

// OnAISDKLanguage registers an aisdk.language hook.
func (r *Registry) OnAISDKLanguage(callback func(*AISDKLanguage), options ...ModelHookOption) *Registration {
	return registerEvent(r, hookKey{DomainAISDK, HookLanguage}, callback, options)
}

// Trigger methods. Each runs matching callbacks in registration order and
// returns the mutated event.

// TriggerSessionPrompt runs session.prompt hooks.
func (r *Registry) TriggerSessionPrompt(event *SessionPrompt) *SessionPrompt {
	return runEvent(r, hookKey{DomainSession, HookPrompt}, event, "")
}

// TriggerSessionContext runs session.context hooks.
func (r *Registry) TriggerSessionContext(event *SessionContext) *SessionContext {
	if event == nil {
		return event
	}
	return runEvent(r, hookKey{DomainSession, HookContext}, event, event.Model.ProviderID)
}

// TriggerSessionCompaction runs session.compaction hooks.
func (r *Registry) TriggerSessionCompaction(event *SessionCompaction) *SessionCompaction {
	if event == nil {
		return event
	}
	return runEvent(r, hookKey{DomainSession, HookCompaction}, event, event.Model.ProviderID)
}

// TriggerSessionGenerate runs session.generate hooks.
func (r *Registry) TriggerSessionGenerate(event *SessionGenerate) *SessionGenerate {
	if event == nil {
		return event
	}
	return runEvent(r, hookKey{DomainSession, HookGenerate}, event, event.Model.ProviderID)
}

// TriggerSessionTitle runs session.title hooks.
func (r *Registry) TriggerSessionTitle(event *SessionTitle) *SessionTitle {
	if event == nil {
		return event
	}
	return runEvent(r, hookKey{DomainSession, HookTitle}, event, event.Model.ProviderID)
}

// TriggerSessionModelRequest runs session.model.request hooks.
func (r *Registry) TriggerSessionModelRequest(event *SessionModelRequest) *SessionModelRequest {
	if event == nil {
		return event
	}
	return runEvent(r, hookKey{DomainSession, HookModelRequest}, event, event.Model.ProviderID)
}

// TriggerSessionHTTPRequest runs session.http.request hooks.
func (r *Registry) TriggerSessionHTTPRequest(event *SessionHTTPRequest) *SessionHTTPRequest {
	if event == nil {
		return event
	}
	return runEvent(r, hookKey{DomainSession, HookHTTPRequest}, event, event.Model.ProviderID)
}

// TriggerSessionHTTPResponse runs session.http.response hooks.
func (r *Registry) TriggerSessionHTTPResponse(event *SessionHTTPResponse) *SessionHTTPResponse {
	if event == nil {
		return event
	}
	return runEvent(r, hookKey{DomainSession, HookHTTPResponse}, event, event.Model.ProviderID)
}

// TriggerSessionWebSocketHandshake runs experimental.ws.handshake hooks.
func (r *Registry) TriggerSessionWebSocketHandshake(event *SessionWebSocketHandshake) *SessionWebSocketHandshake {
	if event == nil {
		return event
	}
	return runEvent(r, hookKey{DomainSession, HookWSHandshake}, event, event.Model.ProviderID)
}

// TriggerSessionWebSocketSend runs experimental.ws.send hooks.
func (r *Registry) TriggerSessionWebSocketSend(event *SessionWebSocketSend) *SessionWebSocketSend {
	if event == nil {
		return event
	}
	return runEvent(r, hookKey{DomainSession, HookWSSend}, event, event.Model.ProviderID)
}

// TriggerSessionWebSocketReceive runs experimental.ws.receive hooks.
func (r *Registry) TriggerSessionWebSocketReceive(event *SessionWebSocketReceive) *SessionWebSocketReceive {
	if event == nil {
		return event
	}
	return runEvent(r, hookKey{DomainSession, HookWSReceive}, event, event.Model.ProviderID)
}

// TriggerSessionRetry runs session.retry hooks.
func (r *Registry) TriggerSessionRetry(event *SessionRetry) *SessionRetry {
	if event == nil {
		return event
	}
	return runEvent(r, hookKey{DomainSession, HookRetry}, event, event.Model.ProviderID)
}

// TriggerSessionStop runs session.stop hooks (Artemis extension).
func (r *Registry) TriggerSessionStop(event *SessionStop) *SessionStop {
	if event == nil {
		return event
	}
	return runEvent(r, hookKey{DomainSession, HookStop}, event, event.Model.ProviderID)
}

// TriggerPermissionEvaluate runs permission.evaluate hooks.
func (r *Registry) TriggerPermissionEvaluate(event *PermissionEvaluation) *PermissionEvaluation {
	return runEvent(r, hookKey{DomainPermission, HookEvaluate}, event, "")
}

// TriggerShellCreateBefore runs shell.create.before hooks.
func (r *Registry) TriggerShellCreateBefore(event *ShellCreateBefore) *ShellCreateBefore {
	return runEvent(r, hookKey{DomainShell, HookCreateBefore}, event, "")
}

// TriggerToolExecuteBefore runs tool.execute.before hooks. The first non-nil
// error stops the chain; earlier hooks' mutations remain on the event.
func (r *Registry) TriggerToolExecuteBefore(event *ToolExecuteBefore) error {
	return runEventError(r, hookKey{DomainTool, HookExecuteBefore}, event)
}

// TriggerToolExecuteAfter runs tool.execute.after hooks.
func (r *Registry) TriggerToolExecuteAfter(event *ToolExecuteAfter) *ToolExecuteAfter {
	return runEvent(r, hookKey{DomainTool, HookExecuteAfter}, event, "")
}

// TriggerAISDKSDK runs aisdk.sdk hooks.
func (r *Registry) TriggerAISDKSDK(event *AISDKSDK) *AISDKSDK {
	if event == nil {
		return event
	}
	return runEvent(r, hookKey{DomainAISDK, HookSDK}, event, event.Model.ProviderID)
}

// TriggerAISDKLanguage runs aisdk.language hooks.
func (r *Registry) TriggerAISDKLanguage(event *AISDKLanguage) *AISDKLanguage {
	if event == nil {
		return event
	}
	return runEvent(r, hookKey{DomainAISDK, HookLanguage}, event, event.Model.ProviderID)
}
