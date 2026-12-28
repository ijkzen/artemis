package telemetry

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sync"
)

// JSONLExporter writes completed span batches as newline-delimited JSON on the
// recorder's background worker goroutine. It never runs on execution threads.
// The target must be a regular file (pipes/devices are rejected so a producer
// cannot point telemetry at a blocking special file) with 0600 permissions.
type JSONLExporter struct {
	mu     sync.Mutex
	file   *os.File
	writer *bufio.Writer
	closed bool
}

// OpenJSONLExporter opens path with O_CREATE|O_WRONLY|O_APPEND, enforces regular
// non-symlink file type and 0600 mode, and returns a JSONLExporter. Lstat runs
// before OpenFile so opening a FIFO can never block waiting for a reader.
func OpenJSONLExporter(path string) (*JSONLExporter, error) {
	if path == "" {
		return nil, fmt.Errorf("telemetry: spans file path must not be empty")
	}
	before, err := os.Lstat(path)
	if err != nil && !os.IsNotExist(err) {
		return nil, fmt.Errorf("telemetry: lstat spans file %s: %w", path, err)
	}
	if err == nil && !before.Mode().IsRegular() {
		return nil, fmt.Errorf("telemetry: spans file %s must be a regular file (not symlink or special file), got mode %s", path, before.Mode())
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, fmt.Errorf("telemetry: open spans file %s: %w", path, err)
	}
	ok := false
	defer func() {
		if !ok {
			_ = f.Close()
		}
	}()
	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("telemetry: stat spans file %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("telemetry: spans file %s must be a regular file, got mode %s", path, info.Mode())
	}
	if err := f.Chmod(0o600); err != nil {
		return nil, fmt.Errorf("telemetry: chmod spans file %s: %w", path, err)
	}
	ok = true
	return &JSONLExporter{
		file:   f,
		writer: bufio.NewWriterSize(f, 64<<10),
	}, nil
}

// ExportSpans implements SpanExporter. It runs on the background worker; each
// batch is bounded in size (BatchSize filtered attributes per span) and flushed
// once per batch, so no unbounded buffer or payload is written per call.
func (e *JSONLExporter) ExportSpans(_ context.Context, spans []SpanRecord) error {
	if e == nil || len(spans) == 0 {
		return nil
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return fmt.Errorf("telemetry: spans file exporter is closed")
	}
	enc := json.NewEncoder(e.writer)
	// Escape HTML characters: span attribute values are untrusted model/tool
	// identifiers and should not expand into markup in downstream viewers.
	enc.SetEscapeHTML(true)
	for _, span := range spans {
		if err := enc.Encode(span); err != nil {
			return fmt.Errorf("telemetry: encode span: %w", err)
		}
	}
	if err := e.writer.Flush(); err != nil {
		return fmt.Errorf("telemetry: flush spans file: %w", err)
	}
	return nil
}

// Close flushes and closes the underlying file. Idempotent.
func (e *JSONLExporter) Close() error {
	if e == nil {
		return nil
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return nil
	}
	e.closed = true
	var firstErr error
	if e.writer != nil {
		if err := e.writer.Flush(); err != nil {
			firstErr = err
		}
	}
	if e.file != nil {
		if err := e.file.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if firstErr != nil {
		return fmt.Errorf("telemetry: close spans file: %w", firstErr)
	}
	return nil
}
