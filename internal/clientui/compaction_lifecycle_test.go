package clientui_test

import (
	"testing"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/protocol"
)

// A failed compaction renders its own visible failure marker; running rows in
// Compactions do not render as completed checkpoints.
func TestBuildTranscriptRendersFailedCompactionOutcome(t *testing.T) {
	t.Parallel()

	proj := clientcore.SessionProjection{
		Messages: []protocol.Message{
			{ID: "u1", Role: "user", Text: "work", Status: "complete", Created: 1000},
			{ID: "a1", Role: "assistant", Text: "done", Status: "complete", Created: 1100},
		},
		Compactions: []protocol.Compaction{
			{
				ID: "cmp_running", Created: 1200,
				Status: protocol.NewOptCompactionStatus(protocol.CompactionStatusRunning),
			},
			{
				ID: "cmp_failed", Created: 1300,
				Status: protocol.NewOptCompactionStatus(protocol.CompactionStatusFailed),
			},
		},
	}
	entries := clientui.BuildTranscript(&proj)
	var failedSeen, runningNoticeSeen, completedSeen int
	for _, entry := range entries {
		if entry.Notice == nil {
			continue
		}
		switch entry.Notice.Key {
		case "transcript.compactionFailed":
			failedSeen++
		case "transcript.compacting":
			runningNoticeSeen++
		case "transcript.compacted":
			completedSeen++
		}
	}
	if failedSeen != 1 || completedSeen != 0 || runningNoticeSeen != 0 {
		t.Errorf("notices failed=%d completed=%d running=%d, want one failed and no false completed markers", failedSeen, completedSeen, runningNoticeSeen)
	}
}
