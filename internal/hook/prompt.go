package hook

// PromptMention is OpenCode's Prompt.Mention: a span of prompt text naming an
// attachment.
type PromptMention struct {
	Start float64 `json:"start"`
	End   float64 `json:"end"`
	Text  string  `json:"text"`
}

// PromptInputFileAttachment is OpenCode's PromptInput.FileAttachment.
type PromptInputFileAttachment struct {
	URI         string         `json:"uri"`
	Name        string         `json:"name,omitempty"`
	Description string         `json:"description,omitempty"`
	Mention     *PromptMention `json:"mention,omitempty"`
}

// PromptAgentAttachment is OpenCode's Prompt.AgentAttachment.
type PromptAgentAttachment struct {
	Name    string         `json:"name"`
	Mention *PromptMention `json:"mention,omitempty"`
}

// PromptSkillAttachment is OpenCode's PromptInput.SkillAttachment.
type PromptSkillAttachment struct {
	ID      string         `json:"id"`
	Mention *PromptMention `json:"mention,omitempty"`
}

// PromptInput is OpenCode's PromptInput.Prompt.
type PromptInput struct {
	Text   string                      `json:"text"`
	Files  []PromptInputFileAttachment `json:"files,omitempty"`
	Agents []PromptAgentAttachment     `json:"agents,omitempty"`
	Skills []PromptSkillAttachment     `json:"skills,omitempty"`
}

// Delivery is OpenCode's Session.Inbox.Delivery.
type Delivery string

// Inbox delivery modes.
const (
	DeliverySteer Delivery = "steer"
	DeliveryQueue Delivery = "queue"
)

// SessionPrompt is the session.prompt hook event. It runs before attachment
// and skill resolution and durable inbox admission.
type SessionPrompt struct {
	SessionID string         `json:"sessionID"`
	MessageID string         `json:"messageID"`
	Prompt    PromptInput    `json:"prompt"`
	Metadata  map[string]any `json:"metadata,omitempty"`
	Delivery  Delivery       `json:"delivery"`
}
