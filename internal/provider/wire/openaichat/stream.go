package openaichat

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"

	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/provider/wire"
)

// stream reads one Chat SSE body.
type stream struct {
	adapter *Adapter
	ctx     context.Context
	model   string
	body    io.ReadCloser
	sse     *wire.SSE

	queue  []provider.Event
	calls  map[int]*callState
	order  []int
	usage  *provider.Usage
	finish string
	done   bool
	closed bool
}

type callState struct {
	id   string
	name string
	args strings.Builder
}

// Next implements provider.Stream.
func (s *stream) Next(ctx context.Context) (provider.Event, error) {
	if len(s.queue) > 0 {
		event := s.queue[0]
		s.queue = s.queue[1:]
		return event, nil
	}
	if s.done {
		return nil, io.EOF
	}
	if s.sse == nil {
		s.done = true
		return nil, io.EOF
	}
	for {
		_, data, err := s.read(ctx)
		if err != nil {
			s.done = true
			return nil, s.streamError(err)
		}
		if strings.TrimSpace(string(data)) == "[DONE]" {
			s.finish = s.finishReason()
			s.flush()
			if len(s.queue) == 0 {
				s.done = true
				return nil, io.EOF
			}
			event := s.queue[0]
			s.queue = s.queue[1:]
			return event, nil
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
	}
}

// read reads one SSE event, aborting promptly when the read context ends.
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

type chatChunk struct {
	Choices []struct {
		Delta        chatDelta `json:"delta"`
		FinishReason *string   `json:"finish_reason"`
	} `json:"choices"`
	Usage *chatUsage         `json:"usage"`
	Error *chatErrorEnvelope `json:"error"`
}

type chatErrorEnvelope struct {
	Message string `json:"message"`
	Type    string `json:"type"`
	Code    string `json:"code"`
}

type chatDelta struct {
	Content          json.RawMessage `json:"content"`
	ReasoningContent string          `json:"reasoning_content"`
	Reasoning        string          `json:"reasoning"`
	ReasoningText    string          `json:"reasoning_text"`
	ToolCalls        []struct {
		Index    *int   `json:"index"`
		ID       string `json:"id"`
		Function struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		} `json:"function"`
	} `json:"tool_calls"`
}

type chatUsage struct {
	PromptTokens        int64 `json:"prompt_tokens"`
	CompletionTokens    int64 `json:"completion_tokens"`
	TotalTokens         int64 `json:"total_tokens"`
	PromptTokensDetails struct {
		CachedTokens     int64 `json:"cached_tokens"`
		CacheWriteTokens int64 `json:"cache_write_tokens"`
	} `json:"prompt_tokens_details"`
	CompletionTokensDetails struct {
		ReasoningTokens int64 `json:"reasoning_tokens"`
	} `json:"completion_tokens_details"`
	Cost      *float64 `json:"cost"`
	TotalCost *float64 `json:"total_cost"`
}

// consume applies one SSE data payload.
func (s *stream) consume(data []byte) error {
	var chunk chatChunk
	if err := json.Unmarshal(data, &chunk); err != nil {
		return &provider.Error{Code: provider.CodeIncompleteStream, Message: "provider stream chunk is not valid JSON", Retryable: true}
	}
	if chunk.Error != nil {
		return wire.ErrorFromText(chunk.Error.Code, chunk.Error.Type, chunk.Error.Message, s.adapter.client.Redactor())
	}
	if chunk.Usage != nil {
		s.usage = chunk.Usage.normalized()
	}
	for _, choice := range chunk.Choices {
		if text := rawText(choice.Delta.Content); text != "" {
			s.queue = append(s.queue, &provider.TextDelta{Text: text})
		}
		if reasoning := s.reasoning(choice.Delta); reasoning != "" {
			s.queue = append(s.queue, &provider.ReasoningDelta{
				Text: reasoning,
				Meta: s.adapter.reasoningMeta(s.model),
			})
		}
		for _, call := range choice.Delta.ToolCalls {
			index := 0
			if call.Index != nil {
				index = *call.Index
			}
			state, ok := s.calls[index]
			if !ok {
				state = &callState{}
				s.calls[index] = state
				s.order = append(s.order, index)
			}
			if call.ID != "" {
				state.id = call.ID
			}
			if call.Function.Name != "" {
				state.name += call.Function.Name
			}
			state.args.WriteString(rawText(call.Function.Arguments))
		}
		if choice.FinishReason != nil && *choice.FinishReason != "" {
			s.finish = normalizeFinish(*choice.FinishReason)
		}
	}
	return nil
}

// reasoning reads the configured capture field, or the common alternatives
// a compatible server may use when it is "auto".
func (s *stream) reasoning(delta chatDelta) string {
	switch s.adapter.config.ReasoningCaptureField {
	case "reasoning_content":
		return delta.ReasoningContent
	case "reasoning":
		return delta.Reasoning
	case "reasoning_text":
		return delta.ReasoningText
	case "":
		return ""
	default:
		return delta.ReasoningContent + delta.Reasoning + delta.ReasoningText
	}
}

// flush queues the accumulated tool calls, usage, and finish. Usage arrives in
// a final chunk after the finish reason, so it is emitted here.
func (s *stream) flush() {
	if len(s.order) > 0 {
		calls := make([]provider.ToolCall, 0, len(s.order))
		for _, index := range s.order {
			state := s.calls[index]
			input := state.args.String()
			if strings.TrimSpace(input) == "" {
				input = "{}"
			}
			// On an output-length cut, arguments can be truncated mid-string.
			// Never hand invalid JSON to the runtime as an executable tool call:
			// a dropped call with finish_reason=length lets the loop resume cleanly.
			if s.finish == "length" && !json.Valid([]byte(input)) {
				continue
			}
			calls = append(calls, provider.ToolCall{ID: state.id, Name: state.name, Input: input})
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
		reason = s.finishReason()
	}
	s.queue = append(s.queue, &provider.Finish{Reason: reason})
	s.done = true
}

func (s *stream) finishReason() string {
	if s.finish != "" {
		return s.finish
	}
	if len(s.order) > 0 {
		return "tool_calls"
	}
	return "stop"
}

func normalizeFinish(reason string) string {
	switch reason {
	case "stop":
		return "stop"
	case "length":
		return "length"
	case "tool_calls", "function_call":
		return "tool_calls"
	case "content_filter", "refusal":
		return "content_filter"
	default:
		return reason
	}
}

// rawText decodes a string or an object-shaped local argument value.
func rawText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		return text
	}
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "null" {
		return ""
	}
	return trimmed
}

// synthesize converts a non-streaming completion into the same event shape.
func (s *stream) synthesize(body io.ReadCloser) error {
	defer func() { _ = body.Close() }()
	var completion struct {
		Choices []struct {
			Message struct {
				Content          json.RawMessage `json:"content"`
				ReasoningContent string          `json:"reasoning_content"`
				Reasoning        string          `json:"reasoning"`
				ToolCalls        []struct {
					ID       string `json:"id"`
					Function struct {
						Name      string          `json:"name"`
						Arguments json.RawMessage `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Usage *chatUsage         `json:"usage"`
		Error *chatErrorEnvelope `json:"error"`
	}
	if err := json.NewDecoder(io.LimitReader(body, 32<<20)).Decode(&completion); err != nil {
		return &provider.Error{Code: provider.CodeIncompleteStream, Message: "provider response could not be decoded", Retryable: true}
	}
	if completion.Error != nil {
		return wire.ErrorFromText(completion.Error.Code, completion.Error.Type, completion.Error.Message, s.adapter.client.Redactor())
	}
	for _, choice := range completion.Choices {
		if text := rawText(choice.Message.Content); text != "" {
			s.queue = append(s.queue, &provider.TextDelta{Text: text})
		}
		if reasoning := choice.Message.ReasoningContent + choice.Message.Reasoning; reasoning != "" {
			s.queue = append(s.queue, &provider.ReasoningDelta{
				Text: reasoning,
				Meta: s.adapter.reasoningMeta(s.model),
			})
		}
		if len(choice.Message.ToolCalls) > 0 {
			calls := make([]provider.ToolCall, 0, len(choice.Message.ToolCalls))
			for _, call := range choice.Message.ToolCalls {
				input := rawText(call.Function.Arguments)
				if strings.TrimSpace(input) == "" {
					input = "{}"
				}
				calls = append(calls, provider.ToolCall{ID: call.ID, Name: call.Function.Name, Input: input})
			}
			s.queue = append(s.queue, &provider.ToolCalls{Calls: calls})
		}
		if choice.FinishReason != "" {
			s.finish = normalizeFinish(choice.FinishReason)
		}
	}
	if completion.Usage != nil {
		s.usage = completion.Usage.normalized()
		s.queue = append(s.queue, s.usage)
	}
	reason := s.finish
	if reason == "" {
		if len(s.queue) > 0 {
			reason = "tool_calls"
		} else {
			reason = "stop"
		}
	}
	s.queue = append(s.queue, &provider.Finish{Reason: reason})
	s.done = true
	return nil
}

func (u *chatUsage) normalized() *provider.Usage {
	if u == nil {
		return nil
	}
	total := u.PromptTokens + u.CompletionTokens
	if total == 0 && u.TotalTokens > 0 {
		total = u.TotalTokens
	}
	nonCached := u.PromptTokens - u.PromptTokensDetails.CachedTokens - u.PromptTokensDetails.CacheWriteTokens
	if nonCached < 0 {
		nonCached = 0
	}
	usage := &provider.Usage{
		InputTokens:          u.PromptTokens,
		OutputTokens:         u.CompletionTokens,
		ReasoningTokens:      u.CompletionTokensDetails.ReasoningTokens,
		CacheReadTokens:      u.PromptTokensDetails.CachedTokens,
		CacheWriteTokens:     u.PromptTokensDetails.CacheWriteTokens,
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

// streamError turns a read failure into the typed stream failure. A clean end
// of body without [DONE] is an incomplete stream; context cancellation is
// returned unchanged.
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

// Close implements provider.Stream.
func (s *stream) Close() error {
	s.close()
	return nil
}
