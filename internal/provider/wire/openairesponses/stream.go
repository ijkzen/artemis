package openairesponses

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"

	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/provider/wire"
)

type stream struct {
	adapter *Adapter
	ctx     context.Context
	model   string
	body    io.ReadCloser
	sse     *wire.SSE

	queue     []provider.Event
	calls     map[string]*callState
	callOrder []string
	seen      map[string]bool
	usage     *provider.Usage
	finish    string
	done      bool
	closed    bool
}

type callState struct {
	id   string
	name string
	args strings.Builder
	meta *provider.ProviderMeta
}

func (s *stream) Next(ctx context.Context) (provider.Event, error) {
	if len(s.queue) > 0 {
		event := s.queue[0]
		s.queue = s.queue[1:]
		return event, nil
	}
	if s.done {
		return nil, io.EOF
	}
	for {
		_, data, err := s.read(ctx)
		if err != nil {
			s.done = true
			return nil, s.streamError(err)
		}
		if len(data) == 0 {
			continue
		}
		if err := s.consume(data); err != nil {
			return nil, err
		}
		if len(s.queue) > 0 {
			event := s.queue[0]
			s.queue = s.queue[1:]
			return event, nil
		}
		if s.done {
			return nil, io.EOF
		}
	}
}

func (s *stream) read(ctx context.Context) (string, []byte, error) {
	type result struct {
		name string
		data []byte
		err  error
	}
	done := make(chan result, 1)
	go func() {
		name, data, err := s.sse.Next()
		done <- result{name: name, data: data, err: err}
	}()
	select {
	case <-ctx.Done():
		s.close()
		return "", nil, ctx.Err()
	case got := <-done:
		return got.name, got.data, got.err
	}
}

type event struct {
	Type              string           `json:"type"`
	Delta             string           `json:"delta"`
	ItemID            string           `json:"item_id"`
	Item              *item            `json:"item"`
	Response          *responsePayload `json:"response"`
	Code              string           `json:"code"`
	Message           string           `json:"message"`
	Error             *apiError        `json:"error"`
	IncompleteDetails *incomplete      `json:"incomplete_details"`
}

type incomplete struct {
	Reason string `json:"reason"`
}

type apiError struct {
	Code    string `json:"code"`
	Type    string `json:"type"`
	Message string `json:"message"`
}

type item struct {
	Type             string `json:"type"`
	ID               string `json:"id"`
	CallID           string `json:"call_id"`
	Name             string `json:"name"`
	Arguments        string `json:"arguments"`
	EncryptedContent string `json:"encrypted_content"`
	Role             string `json:"role"`
	Summary          []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"summary"`
	Content []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
}

type responsePayload struct {
	ID                string          `json:"id"`
	Status            string          `json:"status"`
	Output            []item          `json:"output"`
	Usage             *responsesUsage `json:"usage"`
	IncompleteDetails *incomplete     `json:"incomplete_details"`
	Error             *apiError       `json:"error"`
}

type responsesUsage struct {
	InputTokens        int64 `json:"input_tokens"`
	OutputTokens       int64 `json:"output_tokens"`
	TotalTokens        int64 `json:"total_tokens"`
	InputTokensDetails struct {
		CachedTokens     int64 `json:"cached_tokens"`
		CacheWriteTokens int64 `json:"cache_write_tokens"`
	} `json:"input_tokens_details"`
	OutputTokensDetails struct {
		ReasoningTokens int64 `json:"reasoning_tokens"`
		ThinkingTokens  int64 `json:"thinking_tokens"`
	} `json:"output_tokens_details"`
	Cost      *float64 `json:"cost"`
	TotalCost *float64 `json:"total_cost"`
}

func (s *stream) consume(data []byte) error {
	var event event
	if err := json.Unmarshal(data, &event); err != nil {
		return &provider.Error{Code: provider.CodeIncompleteStream, Message: "provider stream chunk is not valid JSON", Retryable: true}
	}
	switch event.Type {
	case "response.output_text.delta":
		if event.Delta != "" {
			s.queue = append(s.queue, &provider.TextDelta{Text: event.Delta})
		}
	case "response.refusal.delta":
		if event.Delta != "" {
			s.queue = append(s.queue, &provider.TextDelta{Text: event.Delta})
		}
		s.finish = "content_filter"
	case "response.reasoning_summary_text.delta", "response.reasoning_text.delta":
		if event.Delta != "" {
			s.queue = append(s.queue, &provider.ReasoningDelta{Text: event.Delta})
		}
	case "response.function_call_arguments.delta":
		state := s.call(event.ItemID)
		state.args.WriteString(event.Delta)
	case "response.function_call_arguments.done":
		state := s.call(event.ItemID)
		if event.Delta != "" {
			state.args.Reset()
			state.args.WriteString(event.Delta)
		}
	case "response.output_item.added":
		if event.Item != nil && event.Item.Type == "function_call" {
			state := s.call(itemKey(event.Item))
			if event.Item.CallID != "" {
				state.id = event.Item.CallID
			}
			if event.Item.Name != "" {
				state.name = event.Item.Name
			}
		}
	case "response.output_item.done":
		if event.Item != nil {
			s.applyItem(*event.Item, false)
		}
	case "response.completed", "response.incomplete":
		if event.Response != nil {
			s.applyResponse(event.Response)
		}
		s.flush()
	case "response.failed":
		return s.failed(event)
	case "error":
		return s.failed(event)
	}
	return nil
}

func (s *stream) failed(event event) error {
	code, kind, message := event.Code, event.Type, event.Message
	if event.Error != nil {
		code, kind, message = event.Error.Code, event.Error.Type, event.Error.Message
	}
	if event.Response != nil && event.Response.Error != nil {
		code = event.Response.Error.Code
		kind = event.Response.Error.Type
		message = event.Response.Error.Message
	}
	if message == "" {
		message = "provider stream failed"
	}
	return wire.ErrorFromText(code, kind, message, s.adapter.client.Redactor())
}

func (s *stream) applyResponse(response *responsePayload) {
	if response.Usage != nil {
		s.usage = response.Usage.normalized()
	}
	for _, output := range response.Output {
		s.applyItem(output, false)
	}
	switch response.Status {
	case "incomplete":
		s.finish = incompleteReason(response.IncompleteDetails)
	case "completed":
		if s.finish == "" {
			s.finish = completedReason(s.callOrder)
		}
	}
}

func incompleteReason(details *incomplete) string {
	if details == nil {
		return "length"
	}
	switch details.Reason {
	case "max_output_tokens":
		return "length"
	case "content_filter":
		return "content_filter"
	default:
		return details.Reason
	}
}

func completedReason(order []string) string {
	if len(order) > 0 {
		return "tool_calls"
	}
	return "stop"
}

func (s *stream) applyItem(output item, includeText bool) {
	switch output.Type {
	case "function_call":
		state := s.call(itemKey(&output))
		if output.CallID != "" {
			state.id = output.CallID
		}
		if output.Name != "" {
			state.name = output.Name
		}
		if output.Arguments != "" {
			state.args.Reset()
			state.args.WriteString(output.Arguments)
		}
		if output.ID != "" {
			state.meta = &provider.ProviderMeta{
				ProviderID: s.adapter.config.Wire.ProviderID,
				ModelID:    s.model,
				Protocol:   provider.ProtocolOpenAIResponses,
				ItemID:     output.ID,
			}
		}
	case "reasoning":
		if output.EncryptedContent == "" || seenKey(s.seen, output.ID) {
			return
		}
		s.seen[output.ID] = true
		meta := &provider.ProviderMeta{
			ProviderID:       s.adapter.config.Wire.ProviderID,
			ModelID:          s.model,
			Protocol:         provider.ProtocolOpenAIResponses,
			ItemID:           output.ID,
			EncryptedContent: output.EncryptedContent,
		}
		text := ""
		if includeText {
			text = summaryText(output)
		}
		s.queue = append(s.queue, &provider.ReasoningDelta{Text: text, Meta: meta})
	case "message":
		if includeText {
			if text := messageText(output); text != "" {
				s.queue = append(s.queue, &provider.TextDelta{Text: text})
			}
		}
	}
}

func (s *stream) call(key string) *callState {
	state, ok := s.calls[key]
	if !ok {
		state = &callState{}
		s.calls[key] = state
		s.callOrder = append(s.callOrder, key)
	}
	return state
}

func (s *stream) flush() {
	if len(s.callOrder) > 0 {
		calls := make([]provider.ToolCall, 0, len(s.callOrder))
		for _, key := range s.callOrder {
			state := s.calls[key]
			args := state.args.String()
			if strings.TrimSpace(args) == "" {
				args = "{}"
			}
			calls = append(calls, provider.ToolCall{ID: state.id, Name: state.name, Input: args, Meta: state.meta})
		}
		if len(calls) > 0 {
			s.queue = append(s.queue, &provider.ToolCalls{Calls: calls})
		}
	}
	if s.usage != nil {
		s.queue = append(s.queue, s.usage)
	}
	reason := s.finish
	if reason == "" {
		reason = completedReason(s.callOrder)
	}
	s.queue = append(s.queue, &provider.Finish{Reason: reason})
	s.done = true
}

func (s *stream) synthesize(body io.ReadCloser) error {
	defer func() { _ = body.Close() }()
	var response responsePayload
	if err := json.NewDecoder(io.LimitReader(body, 32<<20)).Decode(&response); err != nil {
		return &provider.Error{Code: provider.CodeIncompleteStream, Message: "provider response could not be decoded", Retryable: true}
	}
	if response.Error != nil {
		return wire.ErrorFromText(response.Error.Code, response.Error.Type, response.Error.Message, s.adapter.client.Redactor())
	}
	if response.Status == "failed" {
		return wire.ErrorFromText("", "", "provider response failed", s.adapter.client.Redactor())
	}
	for _, output := range response.Output {
		s.applyItem(output, true)
	}
	if response.Usage != nil {
		s.usage = response.Usage.normalized()
	}
	switch response.Status {
	case "incomplete":
		s.finish = incompleteReason(response.IncompleteDetails)
	case "completed", "":
		if s.finish == "" {
			s.finish = completedReason(s.callOrder)
		}
	default:
		s.finish = completedReason(s.callOrder)
	}
	s.flush()
	return nil
}

func summaryText(output item) string {
	var builder strings.Builder
	for _, summary := range output.Summary {
		builder.WriteString(summary.Text)
	}
	return builder.String()
}

func messageText(output item) string {
	var builder strings.Builder
	for _, part := range output.Content {
		if part.Type == "output_text" {
			builder.WriteString(part.Text)
		}
	}
	return builder.String()
}

func itemKey(output *item) string {
	if output.ID != "" {
		return output.ID
	}
	if output.CallID != "" {
		return output.CallID
	}
	return "call"
}

func seenKey(seen map[string]bool, key string) bool {
	if key == "" {
		return false
	}
	return seen[key]
}

func (u *responsesUsage) normalized() *provider.Usage {
	if u == nil {
		return nil
	}
	total := u.InputTokens + u.OutputTokens
	if total == 0 && u.TotalTokens > 0 {
		total = u.TotalTokens
	}
	nonCached := u.InputTokens - u.InputTokensDetails.CachedTokens - u.InputTokensDetails.CacheWriteTokens
	if nonCached < 0 {
		nonCached = 0
	}
	reasoning := u.OutputTokensDetails.ReasoningTokens
	if reasoning == 0 {
		reasoning = u.OutputTokensDetails.ThinkingTokens
	}
	usage := &provider.Usage{
		InputTokens:          u.InputTokens,
		OutputTokens:         u.OutputTokens,
		ReasoningTokens:      reasoning,
		CacheReadTokens:      u.InputTokensDetails.CachedTokens,
		CacheWriteTokens:     u.InputTokensDetails.CacheWriteTokens,
		TotalTokens:          total,
		NonCachedInputTokens: nonCached,
	}
	if u.Cost != nil {
		usage.CostUSD = u.Cost
	} else if u.TotalCost != nil {
		usage.CostUSD = u.TotalCost
	}
	return usage
}

func (s *stream) streamError(err error) error {
	if s.ctx.Err() != nil && errors.Is(err, s.ctx.Err()) {
		return err
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	var providerErr *provider.Error
	if errors.As(err, &providerErr) {
		return err
	}
	return &provider.Error{
		Code:      provider.CodeIncompleteStream,
		Message:   "provider stream ended without finishing",
		Retryable: true,
	}
}

func (s *stream) close() {
	if s.closed {
		return
	}
	s.closed = true
	_ = s.body.Close()
}

func (s *stream) Close() error {
	s.close()
	return nil
}
