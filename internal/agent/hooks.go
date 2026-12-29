package agent

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math"
	"sort"
	"strings"

	"github.com/ijkzen/artemis/internal/hook"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/protocol"
)

// OpenCode's harness lowers provider requests to LLM messages whose content
// is a tagged part array. Artemis's provider contract keeps text, attachments,
// tool calls, reasoning, and tool results in named fields. These adapters
// convert between the two shapes for the session hooks and preserve the
// original structure across a hook round-trip with an internal part marker on
// attachment-derived parts.

const (
	partKindKey     = "artemisPartKind"
	partFilenameKey = "artemisPartFilename"
	partMIMEKey     = "artemisPartMIME"
	partSizeKey     = "artemisPartSize"
)

func modelRef(model string) hook.ModelRef {
	ref := hook.ModelRef{}
	if providerID, rest, ok := strings.Cut(model, "/"); ok {
		ref.ProviderID = providerID
		id, variant, hasVariant := strings.Cut(rest, "#")
		ref.ID = id
		if hasVariant {
			ref.Variant = variant
		}
		return ref
	}
	id, variant, hasVariant := strings.Cut(model, "#")
	ref.ID = id
	if hasVariant {
		ref.Variant = variant
	}
	return ref
}

func systemParts(system string) []hook.SystemPart {
	if system == "" {
		return []hook.SystemPart{}
	}
	return []hook.SystemPart{hook.NewTextSystemPart(system)}
}

// joinSystemParts matches OpenCode's ProviderShared.joinText.
func joinSystemParts(parts []hook.SystemPart) string {
	if len(parts) == 0 {
		return ""
	}
	texts := make([]string, len(parts))
	for i, part := range parts {
		texts[i] = part.Text
	}
	return strings.Join(texts, "\n")
}

func hookRequestOptions(request provider.Request) hook.SessionRequestOptions {
	options := hook.SessionRequestOptions{}
	if request.MaxOutputTokens > 0 {
		maxTokens := float64(request.MaxOutputTokens)
		options.MaxTokens = &maxTokens
	}
	if request.Options.Temperature != nil {
		value := *request.Options.Temperature
		options.Temperature = &value
	}
	if request.Options.TopP != nil {
		value := *request.Options.TopP
		options.TopP = &value
	}
	extra := map[string]any{}
	if request.Options.ReasoningEffort != "" {
		extra["reasoningEffort"] = request.Options.ReasoningEffort
	}
	if request.Options.Thinking != "" {
		extra["thinking"] = request.Options.Thinking
	}
	if request.Options.ThinkingBudgetTokens > 0 {
		extra["thinkingBudgetTokens"] = float64(request.Options.ThinkingBudgetTokens)
	}
	if len(extra) > 0 {
		options.Extra = extra
	}
	return options
}

func validOptionNumber(value float64) bool {
	return !math.IsNaN(value) && !math.IsInf(value, 0) && value >= 0
}

func applyHookRequestOptions(request *provider.Request, options hook.SessionRequestOptions) {
	if options.MaxTokens == nil {
		request.MaxOutputTokens = 0
	} else if validOptionNumber(*options.MaxTokens) {
		request.MaxOutputTokens = int64(math.Ceil(*options.MaxTokens))
	}
	if options.Temperature != nil {
		value := *options.Temperature
		request.Options.Temperature = &value
	} else {
		request.Options.Temperature = nil
	}
	if options.TopP != nil {
		value := *options.TopP
		request.Options.TopP = &value
	} else {
		request.Options.TopP = nil
	}
	extra := options.Extra
	if value, ok := extra["reasoningEffort"].(string); ok {
		request.Options.ReasoningEffort = value
	} else {
		request.Options.ReasoningEffort = ""
	}
	if value, ok := extra["thinking"].(string); ok {
		request.Options.Thinking = value
	} else {
		request.Options.Thinking = ""
	}
	switch value := extra["thinkingBudgetTokens"].(type) {
	case float64:
		if validOptionNumber(value) {
			request.Options.ThinkingBudgetTokens = int64(math.Ceil(value))
		} else {
			request.Options.ThinkingBudgetTokens = 0
		}
	case int:
		request.Options.ThinkingBudgetTokens = int64(value)
	case int64:
		request.Options.ThinkingBudgetTokens = value
	default:
		request.Options.ThinkingBudgetTokens = 0
	}
}

func providerMetaToHook(meta *provider.ProviderMeta) hook.ProviderMetadata {
	if meta == nil {
		return nil
	}
	record := map[string]any{}
	if meta.ProviderID != "" {
		record["providerID"] = meta.ProviderID
	}
	if meta.ModelID != "" {
		record["modelID"] = meta.ModelID
	}
	if meta.Protocol != "" {
		record["protocol"] = string(meta.Protocol)
	}
	if meta.Signature != "" {
		record["signature"] = meta.Signature
	}
	if meta.RedactedData != "" {
		record["redactedData"] = meta.RedactedData
	}
	if meta.ItemID != "" {
		record["itemID"] = meta.ItemID
	}
	if meta.EncryptedContent != "" {
		record["encryptedContent"] = meta.EncryptedContent
	}
	if len(record) == 0 {
		return nil
	}
	key := meta.ProviderID
	if key == "" {
		key = meta.ModelID
	}
	if key == "" {
		key = "artemis"
	}
	return hook.ProviderMetadata{key: record}
}

func hookMetaString(record map[string]any, key string) string {
	value, _ := record[key].(string)
	return value
}

func hookToProviderMeta(meta hook.ProviderMetadata) *provider.ProviderMeta {
	if len(meta) == 0 {
		return nil
	}
	keys := make([]string, 0, len(meta))
	for key := range meta {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		record := meta[key]
		out := &provider.ProviderMeta{
			ProviderID:       hookMetaString(record, "providerID"),
			ModelID:          hookMetaString(record, "modelID"),
			Protocol:         provider.Protocol(hookMetaString(record, "protocol")),
			Signature:        hookMetaString(record, "signature"),
			RedactedData:     hookMetaString(record, "redactedData"),
			ItemID:           hookMetaString(record, "itemID"),
			EncryptedContent: hookMetaString(record, "encryptedContent"),
		}
		if out.ProviderID == "" && out.ModelID == "" && out.Protocol == "" && out.Signature == "" &&
			out.RedactedData == "" && out.ItemID == "" && out.EncryptedContent == "" {
			continue
		}
		return out
	}
	return nil
}

func partMetadata(part provider.ContentPart) map[string]any {
	return map[string]any{
		partKindKey:     string(part.Kind),
		partFilenameKey: part.Filename,
		partMIMEKey:     part.MIME,
		partSizeKey:     float64(part.Size),
	}
}

func providerContentPartToHook(part provider.ContentPart, sourceMeta map[string]any) hook.ContentPart {
	if part.Kind == provider.ContentText || part.Kind == provider.ContentDirectory {
		return &hook.TextPart{Type: "text", Text: part.Text, Metadata: sourceMeta}
	}
	mime := part.MIME
	if mime == "" {
		mime = "application/octet-stream"
	}
	source := &hook.Base64MediaSource{
		Type:      "base64",
		Data:      base64.StdEncoding.EncodeToString(part.Data),
		MediaType: mime,
	}
	return &hook.MediaPart{
		Type:     "media",
		Media:    hook.MediaAsset{Source: source},
		Filename: part.Filename,
		Metadata: sourceMeta,
	}
}

func providerPartToToolContent(part provider.ContentPart) hook.ToolContent {
	if part.Kind == provider.ContentText || part.Kind == provider.ContentDirectory {
		return &hook.ToolTextContent{Type: "text", Text: part.Text}
	}
	mime := part.MIME
	if mime == "" {
		mime = "application/octet-stream"
	}
	uri := "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(part.Data)
	return &hook.ToolFileContent{Type: "file", URI: uri, MIME: mime, Name: part.Filename}
}

func kindForMIME(mime string) provider.ContentKind {
	lower := strings.ToLower(mime)
	switch {
	case strings.HasPrefix(lower, "image/"):
		return provider.ContentImage
	case lower == "application/pdf":
		return provider.ContentPDF
	case strings.HasPrefix(lower, "text/"):
		return provider.ContentText
	default:
		return provider.ContentBinary
	}
}

func contentPartFromMetadata(meta map[string]any, text string) (provider.ContentPart, bool) {
	kind, ok := meta[partKindKey].(string)
	if !ok || kind == "" {
		return provider.ContentPart{}, false
	}
	part := provider.ContentPart{Kind: provider.ContentKind(kind)}
	if value, ok := meta[partFilenameKey].(string); ok {
		part.Filename = value
	}
	if value, ok := meta[partMIMEKey].(string); ok {
		part.MIME = value
	}
	if value, ok := meta[partSizeKey].(float64); ok {
		part.Size = int64(value)
	}
	if part.Kind == provider.ContentText || part.Kind == provider.ContentDirectory {
		part.Text = text
	}
	return part, true
}

func hookMediaPartToProvider(part *hook.MediaPart) provider.ContentPart {
	var data []byte
	mime := ""
	switch source := part.Media.Source.(type) {
	case *hook.Base64MediaSource:
		data, _ = base64.StdEncoding.DecodeString(source.Data)
		mime = source.MediaType
	case *hook.BytesMediaSource:
		data, _ = base64.StdEncoding.DecodeString(source.Data)
		mime = source.MediaType
	case *hook.URLMediaSource:
		mime = source.MediaType
	case *hook.RefMediaSource:
		mime = source.MediaType
	}
	kind := kindForMIME(mime)
	out := provider.ContentPart{
		Kind: kind, Filename: part.Filename, MIME: mime, Data: data, Size: int64(len(data)),
	}
	if part.Metadata != nil {
		if marked, ok := contentPartFromMetadata(part.Metadata, ""); ok {
			// The marker restores fields the media JSON cannot carry (Kind,
			// original Size); the decoded bytes stay attached.
			marked.Data = data
			out = marked
		}
	}
	if out.Kind == provider.ContentText || out.Kind == provider.ContentDirectory {
		if out.Text == "" {
			out.Text = string(data)
		}
	}
	return out
}

func toolContentToProviderPart(item hook.ToolContent) provider.ContentPart {
	switch part := item.(type) {
	case *hook.ToolTextContent:
		return provider.ContentPart{Kind: provider.ContentText, Text: part.Text}
	case *hook.ToolFileContent:
		mime := part.MIME
		data := []byte(nil)
		if strings.HasPrefix(part.URI, "data:") {
			if comma := strings.IndexByte(part.URI, ','); comma >= 0 {
				meta := part.URI[:comma]
				payload := part.URI[comma+1:]
				if strings.HasSuffix(meta, ";base64") {
					if decoded, err := base64.StdEncoding.DecodeString(payload); err == nil {
						data = decoded
					}
				}
			}
		}
		kind := kindForMIME(mime)
		out := provider.ContentPart{
			Kind: kind, Filename: part.Name, MIME: mime, Data: data, Size: int64(len(data)),
		}
		if kind == provider.ContentText || kind == provider.ContentDirectory {
			out.Text = string(data)
		}
		return out
	default:
		return provider.ContentPart{}
	}
}

func providerMessagesToHook(messages []provider.Message) []hook.Message {
	out := make([]hook.Message, 0, len(messages))
	for _, message := range messages {
		role := hook.MessageRoleUser
		switch message.Role {
		case provider.RoleAssistant:
			role = hook.MessageRoleAssistant
		case provider.RoleTool:
			role = hook.MessageRoleTool
		}
		content := make([]hook.ContentPart, 0, 1+len(message.Parts)+len(message.ToolCalls)+len(message.Reasoning))
		if message.Role == provider.RoleTool {
			result := hook.ToolResultValue{Type: "text", Value: message.Text}
			if len(message.Parts) > 0 {
				items := make([]hook.ToolContent, 0, len(message.Parts)+1)
				if message.Text != "" {
					items = append(items, &hook.ToolTextContent{Type: "text", Text: message.Text})
				}
				for _, part := range message.Parts {
					items = append(items, providerPartToToolContent(part))
				}
				result = hook.ToolResultValue{Type: "content", Value: items}
			}
			content = append(content, &hook.ToolResultPart{
				Type: "tool-result", ID: message.ToolCallID, Name: "", Result: result,
			})
		} else {
			if message.Text != "" {
				content = append(content, &hook.TextPart{Type: "text", Text: message.Text})
			}
			for _, part := range message.Parts {
				content = append(content, providerContentPartToHook(part, partMetadata(part)))
			}
			for _, call := range message.ToolCalls {
				var input any
				if call.Input != "" {
					if err := json.Unmarshal([]byte(call.Input), &input); err != nil {
						input = call.Input
					}
				}
				content = append(content, &hook.ToolCallPart{
					Type: "tool-call", ID: call.ID, Name: call.Name, Input: input,
					ProviderMetadata: providerMetaToHook(call.Meta),
				})
			}
			for _, reasoning := range message.Reasoning {
				content = append(content, &hook.ReasoningPart{
					Type: "reasoning", Text: reasoning.Text,
					ProviderMetadata: providerMetaToHook(reasoning.Meta),
				})
			}
		}
		out = append(out, hook.Message{Role: role, Content: content})
	}
	return out
}

func hookMessageToProvider(message hook.Message) provider.Message {
	role := provider.RoleUser
	if message.Role == hook.MessageRoleAssistant {
		role = provider.RoleAssistant
	}
	out := provider.Message{Role: role}
	var text strings.Builder
	for _, item := range message.Content {
		switch part := item.(type) {
		case *hook.TextPart:
			if part.Metadata != nil {
				if converted, ok := contentPartFromMetadata(part.Metadata, part.Text); ok {
					out.Parts = append(out.Parts, converted)
					continue
				}
			}
			text.WriteString(part.Text)
		case *hook.MediaPart:
			out.Parts = append(out.Parts, hookMediaPartToProvider(part))
		case *hook.ToolCallPart:
			raw, err := json.Marshal(part.Input)
			if err != nil {
				raw = []byte("null")
			}
			out.ToolCalls = append(out.ToolCalls, provider.ToolCall{
				ID: part.ID, Name: part.Name, Input: string(raw),
				Meta: hookToProviderMeta(part.ProviderMetadata),
			})
		case *hook.ReasoningPart:
			out.Reasoning = append(out.Reasoning, provider.ReasoningPart{
				Text: part.Text, Meta: hookToProviderMeta(part.ProviderMetadata),
			})
		}
	}
	out.Text = text.String()
	return out
}

func hookToolMessageToProvider(message hook.Message) provider.Message {
	out := provider.Message{Role: provider.RoleTool}
	var text strings.Builder
	for _, item := range message.Content {
		switch part := item.(type) {
		case *hook.ToolResultPart:
			if out.ToolCallID == "" {
				out.ToolCallID = part.ID
			}
			if part.Result.Type == "content" {
				items, _ := part.Result.Value.([]hook.ToolContent)
				for _, entry := range items {
					switch content := entry.(type) {
					case *hook.ToolTextContent:
						text.WriteString(content.Text)
					case *hook.ToolFileContent:
						out.Parts = append(out.Parts, toolContentToProviderPart(content))
					}
				}
				continue
			}
			if value, ok := part.Result.Value.(string); ok {
				text.WriteString(value)
				continue
			}
			if part.Result.Value != nil {
				if raw, err := json.Marshal(part.Result.Value); err == nil {
					text.Write(raw)
				}
			}
		case *hook.TextPart:
			text.WriteString(part.Text)
		case *hook.MediaPart:
			out.Parts = append(out.Parts, hookMediaPartToProvider(part))
		}
	}
	out.Text = text.String()
	return out
}

func hookMessagesToProvider(messages []hook.Message) []provider.Message {
	out := make([]provider.Message, 0, len(messages))
	for _, message := range messages {
		if message.Role == hook.MessageRoleTool {
			out = append(out, hookToolMessageToProvider(message))
			continue
		}
		out = append(out, hookMessageToProvider(message))
	}
	return out
}

func toolDefinitionsToHook(definitions []provider.ToolDefinition) (map[string]*hook.SessionToolDefinition,
	map[*hook.SessionToolDefinition]provider.ToolDefinition) {
	tools := make(map[string]*hook.SessionToolDefinition, len(definitions))
	originals := make(map[*hook.SessionToolDefinition]provider.ToolDefinition, len(definitions))
	for _, definition := range definitions {
		input := map[string]any{}
		if len(definition.InputSchema) > 0 {
			var decoded map[string]any
			if err := json.Unmarshal(definition.InputSchema, &decoded); err == nil && decoded != nil {
				input = decoded
			}
		}
		entry := &hook.SessionToolDefinition{Description: definition.Description, Input: input}
		tools[definition.Name] = entry
		originals[entry] = definition
	}
	return tools, originals
}

// applyHookTools lowers a hook's tool map back to executable definitions.
// OpenCode matches each entry by object identity first and by key second and
// drops invented entries; a renamed key keeps its original executable under
// the new advertised name.
func applyHookTools(definitions []provider.ToolDefinition,
	tools map[string]*hook.SessionToolDefinition,
	originals map[*hook.SessionToolDefinition]provider.ToolDefinition) []provider.ToolDefinition {
	used := make(map[string]bool, len(tools))
	out := make([]provider.ToolDefinition, 0, len(definitions))
	emit := func(name string, entry *hook.SessionToolDefinition, fallback provider.ToolDefinition) {
		if entry == nil || used[name] {
			return
		}
		used[name] = true
		schema := fallback.InputSchema
		if entry.Input != nil {
			if raw, err := json.Marshal(entry.Input); err == nil {
				schema = raw
			}
		}
		out = append(out, provider.ToolDefinition{
			Name: name, Description: entry.Description, InputSchema: schema,
		})
	}
	for _, definition := range definitions {
		if entry, ok := tools[definition.Name]; ok {
			emit(definition.Name, entry, definition)
			continue
		}
		keys := make([]string, 0, len(tools))
		for key := range tools {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			entry := tools[key]
			original, ok := originals[entry]
			if ok && original.Name == definition.Name {
				emit(key, entry, original)
				break
			}
		}
	}
	return out
}

// hookSessionError builds the SessionError.Error a session.retry event
// carries from the classified failure.
func hookSessionError(err error, code, message string) hook.SessionError {
	out := hook.SessionError{Type: code, Message: message}
	var providerErr *provider.Error
	if errors.As(err, &providerErr) && providerErr.StatusCode >= 100 && providerErr.StatusCode <= 599 {
		status := providerErr.StatusCode
		out.Status = &status
	}
	return out
}

func executionAgentID(execution *activeExecution) string {
	if execution != nil && execution.agentID != "" {
		return execution.agentID
	}
	return protocol.DefaultAgentID
}

// newSessionRequestEvent builds the shared SessionRequest payload for the
// session request hooks.
func newSessionRequestEvent(sessionID, model string, request provider.Request) hook.SessionRequest {
	return hook.SessionRequest{
		SessionID: sessionID,
		Model:     modelRef(model),
		System:    systemParts(request.System),
		Messages:  providerMessagesToHook(request.Messages),
		Options:   hookRequestOptions(request),
	}
}

// applySessionRequest lowers the mutable request fields of a session hook
// event back to the provider request. Model is readonly in OpenCode and stays
// as sent.
func applySessionRequest(event *hook.SessionRequest, request *provider.Request) {
	request.System = joinSystemParts(event.System)
	request.Messages = hookMessagesToProvider(event.Messages)
	applyHookRequestOptions(request, event.Options)
}

// applySessionContext lowers a session.context event back to the request.
func applySessionContext(event *hook.SessionContext, request *provider.Request,
	originals map[*hook.SessionToolDefinition]provider.ToolDefinition) {
	request.System = joinSystemParts(event.System)
	request.Messages = hookMessagesToProvider(event.Messages)
	request.Tools = applyHookTools(request.Tools, event.Tools, originals)
	applyHookRequestOptions(request, event.Options)
}

// applySessionContextHook runs the session.context hook for one primary model
// request. The conversion happens only when a matching hook is registered, so
// the hook-free path keeps the exact provider request.
func (r *Runtime) applySessionContextHook(sessionID string, execution *activeExecution, request *provider.Request) {
	if r.opts.Hooks == nil {
		return
	}
	ref := modelRef(request.Model)
	if !r.opts.Hooks.Has(hook.DomainSession, hook.HookContext, ref.ProviderID) {
		return
	}
	tools, originals := toolDefinitionsToHook(request.Tools)
	event := &hook.SessionContext{
		SessionRequest: newSessionRequestEvent(sessionID, request.Model, *request),
		Agent:          executionAgentID(execution),
		Tools:          tools,
	}
	r.opts.Hooks.TriggerSessionContext(event)
	applySessionContext(event, request, originals)
}

// providerStream opens one provider stream with the session HTTP hook scope on
// the context, so every physical HTTP send of the request (including agent
// retries) triggers session http.request and http.response hooks with the
// matching kind and providerID.
func (r *Runtime) providerStream(ctx context.Context, sessionID, agentID string, kind hook.SessionRequestKind,
	request provider.Request) (provider.Stream, error) {
	if agentID == "" {
		agentID = protocol.DefaultAgentID
	}
	ref := modelRef(request.Model)
	providerID := ref.ProviderID
	if providerID == "" {
		providerID = "default"
	}
	kindStr := string(kind)
	ctx = provider.WithHTTPHookScope(ctx, provider.HTTPHookScope{
		SessionID:  sessionID,
		Agent:      agentID,
		ProviderID: ref.ProviderID,
		ModelID:    ref.ID,
		Variant:    ref.Variant,
		Kind:       kindStr,
	})

	var (
		ticket  *admissionTicket
		err     error
		strict  bool
		runID   string
		wsID    = request.WorkspaceID
		wsLimit = r.opts.ExecutionsProvider
		budget  *treeBudget
	)
	if meta := turnAdmissionMetaFromContext(ctx); meta != nil {
		strict = meta.class == admissionStrict
		runID = meta.runID
		if meta.wsID != "" {
			wsID = meta.wsID
		}
		if meta.wsLimit > 0 {
			wsLimit = meta.wsLimit
		}
		budget = meta.budget
	} else {
		// Out-of-turn stream (title after turn, GenerateSession, or manual
		// compaction outside runTurn): classify by session depth once.
		strict, runID = r.outOfTurnAdmissionClass(ctx, sessionID)
		if wsID != "" && r.opts.ExecutionsProviderForWorkspace != nil {
			if v := r.opts.ExecutionsProviderForWorkspace(ctx, wsID); v > 0 {
				wsLimit = v
			}
		}
	}

	if r.limiter != nil {
		if strict {
			if wsLimit <= 0 {
				wsLimit = r.opts.ExecutionsProvider
			}
			if runID == "" {
				runID = "session:" + sessionID
			}
			ticket, err = r.limiter.acquireStrict(ctx, providerID, runID, wsID, kindStr, wsLimit)
		} else {
			ticket, err = r.limiter.acquireObserver(providerID, kindStr)
		}
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if errors.Is(err, errProviderAdmissionClosed) {
				return nil, context.Canceled
			}
			return nil, err
		}
	}

	stream, err := r.opts.Provider.Stream(ctx, request)
	if err != nil {
		if ticket != nil {
			sig, ra := classifyAdmissionError(err, ctx.Err())
			ticket.settle(sig, ra)
		}
		return nil, err
	}
	if stream == nil {
		if ticket != nil {
			ticket.settle(admitSettleEnded, 0)
		}
		return nil, &provider.Error{Code: provider.CodeUnavailable, Message: "provider returned a nil stream"}
	}
	if ticket == nil && budget == nil {
		return stream, nil
	}
	return newGovernedStream(stream, ticket, context.WithoutCancel(ctx), wsID, request.Model, kindStr, budget), nil
}

// outOfTurnAdmissionClass classifies streams opened outside runTurn (title,
// generate, manual compaction): root sessions use observer admission like
// ZCode sidecars inheriting the main runtime's port; subagent sessions use the
// parent's strict subagent pool.
func (r *Runtime) outOfTurnAdmissionClass(ctx context.Context, sessionID string) (bool, string) {
	if r.store == nil || sessionID == "" {
		return false, observerRunID
	}
	s, err := r.store.GetSession(ctx, sessionID)
	if err != nil || s == nil {
		return false, observerRunID
	}
	if s.Depth > 0 || s.ParentID != "" {
		runID := subagentPoolRunPrefix + s.ParentID
		if s.ParentID == "" {
			runID = subagentPoolRunPrefix + sessionID
		}
		return true, runID
	}
	return false, observerRunID
}

// applyModelRequestHook runs session.model.request immediately before a model
// request is dispatched. Headers overlay the selected model and variant
// headers; BaseURL overrides the adapter's configured endpoint for this
// request. An empty hook BaseURL falls back to the configured endpoint.
func (r *Runtime) applyModelRequestHook(sessionID, agentID string, kind hook.SessionRequestKind, request *provider.Request) {
	if r.opts.Hooks == nil {
		return
	}
	ref := modelRef(request.Model)
	if !r.opts.Hooks.Has(hook.DomainSession, hook.HookModelRequest, ref.ProviderID) {
		return
	}
	if agentID == "" {
		agentID = protocol.DefaultAgentID
	}
	headers := make(map[string]string, len(request.Options.Headers))
	for name, value := range request.Options.Headers {
		headers[name] = value
	}
	var baseURL *string
	if request.BaseURL != "" {
		value := request.BaseURL
		baseURL = &value
	}
	event := &hook.SessionModelRequest{
		SessionID: sessionID,
		Agent:     agentID,
		Model:     ref,
		Kind:      kind,
		BaseURL:   baseURL,
		Headers:   headers,
	}
	r.opts.Hooks.TriggerSessionModelRequest(event)
	if len(event.Headers) == 0 {
		request.Options.Headers = nil
	} else {
		applied := make(map[string]string, len(event.Headers))
		for name, value := range event.Headers {
			applied[name] = value
		}
		request.Options.Headers = applied
	}
	if event.BaseURL == nil {
		request.BaseURL = ""
	} else {
		request.BaseURL = *event.BaseURL
	}
}
