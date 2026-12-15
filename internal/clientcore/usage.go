package clientcore

import "github.com/ijkzen/artemis/protocol"

// TurnUsage is one turn's normalized token counts, the fields a context
// card breaks down, plus the provider and model the turn ran on: the usage
// report names them, which is how a session without its own selection still
// resolves the window its context rides in. Plain data, so the shells carry
// it without touching the protocol.
type TurnUsage struct {
	Input      int64
	Output     int64
	Reasoning  int64
	CacheRead  int64
	CacheWrite int64
	ProviderID string
	ModelID    string
}

// LastTurnUsage finds the newest assistant message that carries a
// normalized usage report, which names the context the next request
// carries: that request's input is this turn's context, and its output
// rides in it. ok=false when no turn has reported yet.
func LastTurnUsage(messages []protocol.Message) (TurnUsage, bool) {
	for i := len(messages) - 1; i >= 0; i-- {
		message := messages[i]
		if message.Role != protocol.MessageRoleAssistant || !message.Usage.IsSet() {
			continue
		}
		usage, _ := message.Usage.Get()
		return TurnUsage{
			Input:      usage.InputTokens,
			Output:     usage.OutputTokens,
			Reasoning:  usage.ReasoningTokens,
			CacheRead:  usage.CacheReadTokens,
			CacheWrite: usage.CacheWriteTokens,
			ProviderID: usage.ProviderID.Or(""),
			ModelID:    usage.ModelID.Or(""),
		}, true
	}
	return TurnUsage{}, false
}
