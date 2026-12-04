package protocol

// Protocol v1 constants. Clients read these values from GET /meta and refuse a
// server whose major version differs or whose client version is below the
// minimum.
const (
	// ProtocolVersion is the major.minor wire protocol version.
	ProtocolVersion = "1.0"
	// MinimumClientVersion is the oldest client allowed to connect.
	MinimumClientVersion = "0.0.0"
	// EventSchemaVersion is the version of the durable event schema.
	EventSchemaVersion int64 = 1
)
