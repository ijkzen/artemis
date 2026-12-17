package hook

// PermissionEffect is OpenCode's Permission.Effect.
type PermissionEffect string

// Permission effects.
const (
	PermissionEffectAllow PermissionEffect = "allow"
	PermissionEffectAsk   PermissionEffect = "ask"
	PermissionEffectDeny  PermissionEffect = "deny"
)

// PermissionSource is OpenCode's Permission.Source.
type PermissionSource struct {
	Type      string `json:"type"` // "tool"
	MessageID string `json:"messageID"`
	ID        string `json:"id"`
}

// PermissionEvaluation is the permission.evaluate hook event. It runs after
// configured rules are evaluated and may set Effect to allow, ask, or deny;
// Message appears in an escalated request or becomes the denial reason.
type PermissionEvaluation struct {
	SessionID string            `json:"sessionID"`
	Agent     string            `json:"agent,omitempty"`
	Action    string            `json:"action"`
	Resources []string          `json:"resources"`
	Metadata  map[string]any    `json:"metadata,omitempty"`
	Source    *PermissionSource `json:"source,omitempty"`
	Effect    PermissionEffect  `json:"effect"`
	Message   string            `json:"message,omitempty"`
}
