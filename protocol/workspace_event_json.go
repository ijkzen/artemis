package protocol

import "encoding/json"

// MarshalJSON writes WorkspaceCreatedData through Workspace's generated wire
// encoder. The server publishes event payloads with encoding/json.Marshal on
// the value struct; without this value-receiver method, encoding/json skips
// Workspace's pointer-receiver MarshalJSON for the non-addressable field and
// falls back to raw struct marshaling, which turns an unset OptString (model)
// into null that wire decoders reject.
func (d WorkspaceCreatedData) MarshalJSON() ([]byte, error) {
	ws, err := (&d.Workspace).MarshalJSON()
	if err != nil {
		return nil, err
	}
	return json.Marshal(struct {
		Workspace json.RawMessage `json:"workspace"`
	}{Workspace: ws})
}

// MarshalJSON writes WorkspaceUpdatedData through Workspace's generated wire
// encoder, for the same reason as WorkspaceCreatedData.MarshalJSON.
func (d WorkspaceUpdatedData) MarshalJSON() ([]byte, error) {
	ws, err := (&d.Workspace).MarshalJSON()
	if err != nil {
		return nil, err
	}
	return json.Marshal(struct {
		Workspace json.RawMessage `json:"workspace"`
	}{Workspace: ws})
}
