package protocol

// ToolContentFrom maps a tool result's durable content parts to the wire's
// read-model parts. The event payload's shape predates the read model, and
// the mapping between them is the protocol's to own.
func ToolContentFrom(parts []ToolContentPart) []ToolContent {
	if len(parts) == 0 {
		return nil
	}
	out := make([]ToolContent, 0, len(parts))
	for _, part := range parts {
		item := ToolContent{Type: part.Type}
		if part.Text != "" {
			item.Text = NewOptString(part.Text)
		}
		if part.AttachmentID != "" {
			item.AttachmentID = NewOptString(part.AttachmentID)
		}
		if part.MIME != "" {
			item.Mime = NewOptString(part.MIME)
		}
		if part.Name != "" {
			item.Name = NewOptString(part.Name)
		}
		out = append(out, item)
	}
	return out
}
