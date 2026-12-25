package agent

import (
	"strings"

	"github.com/ijkzen/artemis/internal/provider"
)

// bytesPerToken is the rough ratio used to estimate context size.
const bytesPerToken = 4

const (
	imageTokenEstimate int64 = 1_500
	pdfTokenEstimate   int64 = 2_000
)

// estimateTextTokens estimates text tokens at four characters per token.
func estimateTextTokens(text string) int64 {
	if text == "" {
		return 0
	}
	return int64((len(text) + bytesPerToken - 1) / bytesPerToken)
}

func estimateMediaTokens(mime string) int64 {
	switch strings.ToLower(mime) {
	case "application/pdf":
		return pdfTokenEstimate
	default:
		if strings.HasPrefix(strings.ToLower(mime), "image/") {
			return imageTokenEstimate
		}
		return 0
	}
}

// estimateMessageTokens estimates one provider message, including reasoning,
// tool calls, and upstream's flat image/PDF media costs.
func estimateMessageTokens(message provider.Message) int64 {
	tokens := estimateTextTokens(message.Text)
	for _, part := range message.Reasoning {
		tokens += estimateTextTokens(part.Text)
	}
	for _, part := range message.Parts {
		switch part.Kind {
		case provider.ContentText, provider.ContentDirectory:
			tokens += estimateTextTokens(part.Text)
		case provider.ContentImage:
			tokens += imageTokenEstimate
		case provider.ContentPDF:
			tokens += pdfTokenEstimate
		default:
			tokens += estimateMediaTokens(part.MIME)
		}
	}
	for _, call := range message.ToolCalls {
		tokens += estimateTextTokens(call.Name) + estimateTextTokens(call.Input)
	}
	return tokens
}

func estimateMessagesTokens(messages []provider.Message) int64 {
	var tokens int64
	for _, message := range messages {
		tokens += estimateMessageTokens(message)
	}
	return tokens
}

func estimateToolTokens(definitions []provider.ToolDefinition) int64 {
	var tokens int64
	for _, definition := range definitions {
		tokens += estimateTextTokens(definition.Name) +
			estimateTextTokens(definition.Description) +
			estimateTextTokens(string(definition.InputSchema))
	}
	return tokens
}

func estimateProviderRequestTokens(request provider.Request) int64 {
	return estimateTextTokens(request.System) + estimateToolTokens(request.Tools) +
		estimateMessagesTokens(request.Messages)
}
