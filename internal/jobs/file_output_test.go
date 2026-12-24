//go:build unix

package jobs_test

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/jobs"
)

// TestJobFinishedOutputComesFromLogFileNotMemory proves finished jobs keep no
// in-memory output buffer: once the log file is gone Get returns an empty
// output while the retained snapshot metadata stays readable.
func TestJobFinishedOutputComesFromLogFileNotMemory(t *testing.T) {
	t.Parallel()
	f := newFixture(t, jobs.Limits{})
	f.start(t, "ses_1", "ws_1", "printf 'ok\\n'")
	completion := f.wait(t)
	if completion.Status != jobs.StatusCompleted {
		t.Fatalf("status = %s, want completed", completion.Status)
	}
	detail, err := f.manager.Get("ses_1", completion.ID)
	if err != nil {
		t.Fatalf("Get before removal: %v", err)
	}
	if detail.Output != "ok\n" {
		t.Fatalf("output = %q, want %q", detail.Output, "ok\n")
	}
	if err := os.Remove(completion.OutputPath); err != nil {
		t.Fatalf("remove log file: %v", err)
	}
	detail, err = f.manager.Get("ses_1", completion.ID)
	if err != nil {
		t.Fatalf("Get after removal: %v", err)
	}
	if detail.Output != "" {
		t.Fatalf("output after log removal = %q, want empty; a memory ring may still be retained", detail.Output)
	}
	if detail.ID != completion.ID || detail.Command != "printf 'ok\\n'" || detail.Status != jobs.StatusCompleted {
		t.Fatalf("snapshot metadata lost after finish: %+v", detail.Snapshot)
	}
	list := f.manager.List("ses_1")
	if len(list) != 1 || list[0].ID != completion.ID {
		t.Fatalf("list = %+v, want the finished job metadata retained", list)
	}
}

// TestJobOutputWindowIsLastBytes proves the Get output is the last RingBytes
// bytes of normalized output read from the log file, not the whole file.
func TestJobOutputWindowIsLastBytes(t *testing.T) {
	t.Parallel()
	f := newFixture(t, jobs.Limits{RingBytes: 128})
	f.start(t, "ses_1", "ws_1", "printf 'HEAD'; printf '%0200d' 0; printf 'TAIL'")
	completion := f.wait(t)
	if completion.Status != jobs.StatusCompleted {
		t.Fatalf("status = %s, want completed", completion.Status)
	}
	data, err := os.ReadFile(completion.OutputPath)
	if err != nil {
		t.Fatalf("read output file: %v", err)
	}
	if len(data) != len("HEAD")+200+len("TAIL") {
		t.Fatalf("file length = %d, want %d", len(data), len("HEAD")+200+len("TAIL"))
	}
	detail, err := f.manager.Get("ses_1", completion.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	want := string(data[len(data)-128:])
	if detail.Output != want {
		t.Fatalf("output = %q, want the last 128 file bytes %q", detail.Output, want)
	}
	if strings.Contains(detail.Output, "HEAD") {
		t.Fatalf("output = %q, must not contain the start of the log", detail.Output)
	}
	if !strings.HasSuffix(detail.Output, "TAIL") {
		t.Fatalf("output = %q, want the tail suffix", detail.Output)
	}
}

// TestJobRunningOutputIsReadableFromLogFile proves a running job's output is
// readable from the log before the process exits.
func TestJobRunningOutputIsReadableFromLogFile(t *testing.T) {
	t.Parallel()
	f := newFixture(t, jobs.Limits{})
	snapshot := f.start(t, "ses_1", "ws_1", "printf 'alpha\\n'; sleep 1; printf 'omega\\n'")
	deadline := time.Now().Add(5 * time.Second)
	for {
		detail, err := f.manager.Get("ses_1", snapshot.ID)
		if err != nil {
			t.Fatalf("Get while running: %v", err)
		}
		if detail.Output == "alpha\n" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("running output = %q, want %q", detail.Output, "alpha\n")
		}
		time.Sleep(10 * time.Millisecond)
	}
	completion := f.wait(t)
	if completion.Tail != "alpha\nomega\n" {
		t.Fatalf("tail = %q, want the full normalized output", completion.Tail)
	}
}

// TestJobTruncatedFileTail proves the documented truncated-file contract:
// output stops at the FileBytes cap ending with the truncation marker, and
// both Get and the completion tail are the bounded tail of that capped file.
func TestJobTruncatedFileTail(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		ringBytes int
	}{
		{name: "window smaller than file", ringBytes: 256},
		{name: "window covers file", ringBytes: 1024},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, jobs.Limits{RingBytes: tc.ringBytes, FileBytes: 1024})
			f.start(t, "ses_1", "ws_1", "printf '%02000d' 0")
			completion := f.wait(t)
			if completion.Status != jobs.StatusCompleted {
				t.Fatalf("status = %s, want completed", completion.Status)
			}
			if completion.ExitCode == nil || *completion.ExitCode != 0 {
				t.Fatalf("exit code = %v, want 0", completion.ExitCode)
			}
			if !completion.Truncated {
				t.Fatal("a 2000-byte output over a 1024-byte cap was not marked truncated")
			}
			data, err := os.ReadFile(completion.OutputPath)
			if err != nil {
				t.Fatalf("read output file: %v", err)
			}
			if len(data) != 1024 {
				t.Fatalf("file length = %d, want the 1024-byte cap", len(data))
			}
			if !strings.HasSuffix(string(data), "[output truncated]") {
				t.Fatalf("capped file does not end with the marker: %q", data)
			}
			want := string(data)
			if len(want) > tc.ringBytes {
				want = want[len(want)-tc.ringBytes:]
			}
			detail, err := f.manager.Get("ses_1", completion.ID)
			if err != nil {
				t.Fatalf("Get: %v", err)
			}
			if detail.Output != want {
				t.Fatalf("output = %q, want the file tail %q", detail.Output, want)
			}
			if !strings.HasSuffix(detail.Output, "[output truncated]") {
				t.Fatalf("output = %q, want the capped file's marker", detail.Output)
			}
			if completion.Tail != want {
				t.Fatalf("completion tail = %q, want the bounded file tail %q", completion.Tail, want)
			}
		})
	}
}

// TestJobCompletionTailHonorsLineAndByteCaps proves the completion tail keeps
// the existing 2,000-line and 50 KiB bounds over the file-read window.
func TestJobCompletionTailHonorsLineAndByteCaps(t *testing.T) {
	t.Parallel()
	t.Run("line cap", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, jobs.Limits{})
		f.start(t, "ses_1", "ws_1", `i=0; while [ $i -lt 2500 ]; do echo "line-$i"; i=$((i+1)); done`)
		completion := f.wait(t)
		if !strings.HasSuffix(completion.Tail, "line-2499\n") {
			t.Fatalf("tail does not end with the last line: %q", completion.Tail[len(completion.Tail)-40:])
		}
		if strings.Contains(completion.Tail, "line-400\n") {
			t.Fatal("tail contains early lines, want only the newest 2000")
		}
		if lines := strings.Split(completion.Tail, "\n"); len(lines) != 2000 {
			t.Fatalf("tail line entries = %d, want 2000", len(lines))
		}
	})
	t.Run("byte cap", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, jobs.Limits{})
		// Sixty 1,000-character lines stay below the per-line clamp, so the
		// 50 KiB tail byte bound is what trims the completion tail.
		f.start(t, "ses_1", "ws_1", `i=0; while [ $i -lt 60 ]; do printf '%01000d\n' 0; i=$((i+1)); done`)
		completion := f.wait(t)
		if len(completion.Tail) != 50<<10 {
			t.Fatalf("tail bytes = %d, want %d", len(completion.Tail), 50<<10)
		}
		if strings.Trim(completion.Tail, "0\n") != "" {
			t.Fatal("tail contains bytes other than the command output")
		}
		if !strings.HasSuffix(completion.Tail, "0\n") {
			t.Fatal("tail does not end with the last line")
		}
	})
}
