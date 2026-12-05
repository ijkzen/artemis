package agent

import "github.com/ijkzen/artemis/internal/provider"

// bytesPerToken is the rough ratio used to estimate context size. No tokenizer
// is bundled yet (#52); the estimate only has to keep the automatic ceiling
// conservative, so it rounds up and counts every content part.
const bytesPerToken = 4

// estimateTextTokens returns the estimated token count of text.
func estimateTextTokens(text string) int64 {
	if text == "" {
		return 0
	}
	return int64((len(text) + bytesPerToken - 1) / bytesPerToken)
}

// estimateMessageTokens returns the estimated token count of one provider
// message, including its tool calls and content parts.
func estimateMessageTokens(message provider.Message) int64 {
	tokens := estimateTextTokens(message.Text)
	for _, part := range message.Parts {
		switch part.Kind {
		case provider.ContentText, provider.ContentDirectory:
			tokens += estimateTextTokens(part.Text)
		default:
			// Binary media is not counted by bytes; a media part is charged a
			// flat per-kilobyte estimate so a large attachment cannot silently
			// fill the window.
			tokens += (part.Size + 1023) / 1024
		}
	}
	for _, call := range message.ToolCalls {
		tokens += estimateTextTokens(call.Name) + estimateTextTokens(call.Input)
	}
	return tokens
}

// estimateMessagesTokens returns the estimated token count of a request's
// messages.
func estimateMessagesTokens(messages []provider.Message) int64 {
	var tokens int64
	for _, message := range messages {
		tokens += estimateMessageTokens(message)
	}
	return tokens
}

// estimateToolTokens returns the estimated token count of the advertised tool
// definitions.
func estimateToolTokens(definitions []provider.ToolDefinition) int64 {
	var tokens int64
	for _, definition := range definitions {
		tokens += estimateTextTokens(definition.Name) +
			estimateTextTokens(definition.Description) +
			estimateTextTokens(string(definition.InputSchema))
	}
	return tokens
}
