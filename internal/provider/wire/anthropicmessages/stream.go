package anthropicmessages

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
	calls     map[int]*callState
	callOrder []int
	usage     *anthropicUsage
	finish    string
	done      bool
	closed    bool
}

type callState struct {
	id   string
	name string
	args strings.Builder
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
	Type         string          `json:"type"`
	Index        int             `json:"index"`
	Message      *startMessage   `json:"message"`
	ContentBlock *contentBlock   `json:"content_block"`
	Delta        *delta          `json:"delta"`
	Usage        *anthropicUsage `json:"usage"`
	Error        *anthropicError `json:"error"`
	StopReason   string          `json:"stop_reason"`
}

type startMessage struct {
	Usage *anthropicUsage `json:"usage"`
}

type contentBlock struct {
	Type      string          `json:"type"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Thinking  string          `json:"thinking"`
	Signature string          `json:"signature"`
	Data      string          `json:"data"`
	Text      string          `json:"text"`
	Input     json.RawMessage `json:"input"`
}

type delta struct {
	Type        string `json:"type"`
	Text        string `json:"text"`
	Thinking    string `json:"thinking"`
	Signature   string `json:"signature"`
	PartialJSON string `json:"partial_json"`
	StopReason  string `json:"stop_reason"`
}

type anthropicError struct {
	Type    string `json:"type"`
	Message string `json:"message"`
}

type anthropicUsage struct {
	InputTokens              int64    `json:"input_tokens"`
	OutputTokens             int64    `json:"output_tokens"`
	CacheCreationInputTokens int64    `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int64    `json:"cache_read_input_tokens"`
	Cost                     *float64 `json:"cost"`
}

func (s *stream) consume(data []byte) error {
	var event event
	if err := json.Unmarshal(data, &event); err != nil {
		return &provider.Error{Code: provider.CodeIncompleteStream, Message: "provider stream chunk is not valid JSON", Retryable: true}
	}
	switch event.Type {
	case "message_start":
		if event.Message != nil && event.Message.Usage != nil {
			s.usage = event.Message.Usage
		}
	case "content_block_start":
		if event.ContentBlock == nil {
			return nil
		}
		switch event.ContentBlock.Type {
		case "text":
			if event.ContentBlock.Text != "" {
				s.queue = append(s.queue, &provider.TextDelta{Text: event.ContentBlock.Text})
			}
		case "thinking":
			if event.ContentBlock.Thinking != "" {
				s.queue = append(s.queue, &provider.ReasoningDelta{Text: event.ContentBlock.Thinking})
			}
		case "redacted_thinking":
			if event.ContentBlock.Data != "" {
				s.queue = append(s.queue, &provider.ReasoningDelta{Meta: s.meta(&provider.ProviderMeta{
					RedactedData: event.ContentBlock.Data,
				})})
			}
		case "tool_use":
			state := s.call(event.Index)
			state.id = event.ContentBlock.ID
			state.name = event.ContentBlock.Name
		}
	case "content_block_delta":
		if event.Delta == nil {
			return nil
		}
		switch event.Delta.Type {
		case "text_delta":
			if event.Delta.Text != "" {
				s.queue = append(s.queue, &provider.TextDelta{Text: event.Delta.Text})
			}
		case "thinking_delta":
			if event.Delta.Thinking != "" {
				s.queue = append(s.queue, &provider.ReasoningDelta{Text: event.Delta.Thinking})
			}
		case "signature_delta":
			if event.Delta.Signature != "" {
				s.queue = append(s.queue, &provider.ReasoningDelta{Meta: s.meta(&provider.ProviderMeta{
					Signature: event.Delta.Signature,
				})})
			}
		case "input_json_delta":
			s.call(event.Index).args.WriteString(event.Delta.PartialJSON)
		}
	case "content_block_stop":
		// The accumulated tool input is complete; the call is emitted at the
		// terminal event so every protocol emits one ToolCalls before Finish.
	case "message_delta":
		if event.Delta != nil && event.Delta.StopReason != "" {
			s.finish = normalizeStop(event.Delta.StopReason)
		}
		if event.StopReason != "" {
			s.finish = normalizeStop(event.StopReason)
		}
		if event.Usage != nil {
			s.usage = mergeUsage(s.usage, event.Usage)
		}
	case "message_stop":
		s.flush()
	case "error":
		if event.Error == nil {
			return wire.ErrorFromText("", "", "provider stream failed", s.adapter.client.Redactor())
		}
		return wire.ErrorFromText(event.Error.Type, event.Error.Type, event.Error.Message, s.adapter.client.Redactor())
	case "ping":
	}
	return nil
}

func (s *stream) meta(meta *provider.ProviderMeta) *provider.ProviderMeta {
	meta.ProviderID = s.adapter.config.Wire.ProviderID
	meta.ModelID = s.model
	meta.Protocol = provider.ProtocolAnthropicMessages
	return meta
}

func mergeUsage(base, update *anthropicUsage) *anthropicUsage {
	if base == nil {
		return update
	}
	if update.InputTokens != 0 {
		base.InputTokens = update.InputTokens
	}
	if update.OutputTokens != 0 {
		base.OutputTokens = update.OutputTokens
	}
	if update.CacheCreationInputTokens != 0 {
		base.CacheCreationInputTokens = update.CacheCreationInputTokens
	}
	if update.CacheReadInputTokens != 0 {
		base.CacheReadInputTokens = update.CacheReadInputTokens
	}
	if update.Cost != nil {
		base.Cost = update.Cost
	}
	return base
}

func normalizeStop(reason string) string {
	switch reason {
	case "end_turn", "stop_sequence", "pause_turn":
		return "stop"
	case "max_tokens":
		return "length"
	case "tool_use":
		return "tool_calls"
	case "refusal":
		return "content_filter"
	default:
		return reason
	}
}

func (s *stream) call(index int) *callState {
	state, ok := s.calls[index]
	if !ok {
		state = &callState{}
		s.calls[index] = state
		s.callOrder = append(s.callOrder, index)
	}
	return state
}

func (s *stream) flush() {
	if len(s.callOrder) > 0 {
		calls := make([]provider.ToolCall, 0, len(s.callOrder))
		for _, index := range s.callOrder {
			state := s.calls[index]
			input := state.args.String()
			if strings.TrimSpace(input) == "" {
				input = "{}"
			}
			calls = append(calls, provider.ToolCall{ID: state.id, Name: state.name, Input: input})
		}
		if len(calls) > 0 {
			s.queue = append(s.queue, &provider.ToolCalls{Calls: calls})
		}
	}
	if s.usage != nil {
		s.queue = append(s.queue, s.usage.normalized())
	}
	reason := s.finish
	if reason == "" {
		if len(s.callOrder) > 0 {
			reason = "tool_calls"
		} else {
			reason = "stop"
		}
	}
	s.queue = append(s.queue, &provider.Finish{Reason: reason})
	s.done = true
}

func (s *stream) synthesize(body io.ReadCloser) error {
	defer func() { _ = body.Close() }()
	var response struct {
		Content    []contentBlock  `json:"content"`
		StopReason string          `json:"stop_reason"`
		Usage      *anthropicUsage `json:"usage"`
	}
	if err := json.NewDecoder(io.LimitReader(body, 32<<20)).Decode(&response); err != nil {
		return &provider.Error{Code: provider.CodeIncompleteStream, Message: "provider response could not be decoded", Retryable: true}
	}
	for index, block := range response.Content {
		switch block.Type {
		case "text":
			if block.Text != "" {
				s.queue = append(s.queue, &provider.TextDelta{Text: block.Text})
			}
		case "thinking":
			s.queue = append(s.queue, &provider.ReasoningDelta{
				Text: block.Thinking,
				Meta: s.meta(&provider.ProviderMeta{Signature: block.Signature}),
			})
		case "redacted_thinking":
			s.queue = append(s.queue, &provider.ReasoningDelta{Meta: s.meta(&provider.ProviderMeta{RedactedData: block.Data})})
		case "tool_use":
			state := s.call(index)
			state.id = block.ID
			state.name = block.Name
			state.args.WriteString(string(block.Input))
		}
	}
	s.usage = response.Usage
	s.finish = normalizeStop(response.StopReason)
	s.flush()
	return nil
}

func (u *anthropicUsage) normalized() *provider.Usage {
	if u == nil {
		return nil
	}
	input := u.InputTokens + u.CacheCreationInputTokens + u.CacheReadInputTokens
	usage := &provider.Usage{
		InputTokens:          input,
		OutputTokens:         u.OutputTokens,
		CacheReadTokens:      u.CacheReadInputTokens,
		CacheWriteTokens:     u.CacheCreationInputTokens,
		TotalTokens:          input + u.OutputTokens,
		NonCachedInputTokens: u.InputTokens,
		CostUSD:              u.Cost,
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
