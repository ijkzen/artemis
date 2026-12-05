package wire

import (
	"bufio"
	"bytes"
	"errors"
	"io"
)

// SSE errors.
var (
	// ErrSSETooLarge reports one event above the bounded buffer.
	ErrSSETooLarge = errors.New("provider: SSE event too large")
)

// MaxSSEEventBytes bounds one event's data. A larger event is truncated into
// an error rather than growing memory without limit.
const MaxSSEEventBytes = 8 << 20

// SSE reads server-sent events. It ignores comments, unknown fields, and
// keep-alive lines, and returns one event's name and joined data per Next.
type SSE struct {
	reader *bufio.Reader
}

// NewSSE wraps a response body.
func NewSSE(r io.Reader) *SSE {
	return &SSE{reader: bufio.NewReaderSize(r, 64<<10)}
}

// Next returns the next event. A clean end of body returns io.EOF; an event
// that began but was cut off returns io.ErrUnexpectedEOF so adapters can
// classify a truncated stream as incomplete.
func (s *SSE) Next() (event string, data []byte, err error) {
	var name string
	var payload bytes.Buffer
	started := false
	for {
		line, err := s.reader.ReadBytes('\n')
		if len(line) > 0 {
			line = bytes.TrimSuffix(line, []byte("\n"))
			line = bytes.TrimSuffix(line, []byte("\r"))
			if len(line) == 0 {
				if payload.Len() > 0 || name != "" {
					return name, bytes.TrimSuffix(payload.Bytes(), []byte("\n")), nil
				}
				started = false
				continue
			}
			if line[0] != ':' {
				field, value, found := bytes.Cut(line, []byte(":"))
				if found {
					value = bytes.TrimPrefix(value, []byte(" "))
				}
				switch string(field) {
				case "event":
					name = string(value)
				case "data":
					if payload.Len()+len(value)+1 > MaxSSEEventBytes {
						return "", nil, ErrSSETooLarge
					}
					payload.Write(value)
					payload.WriteByte('\n')
				}
			}
			started = payload.Len() > 0 || name != ""
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				if payload.Len() > 0 {
					return name, bytes.TrimSuffix(payload.Bytes(), []byte("\n")), nil
				}
				if started {
					return "", nil, io.ErrUnexpectedEOF
				}
				return "", nil, io.EOF
			}
			return "", nil, err
		}
	}
}
