package ui

import (
	"github.com/ijkzen/artemis/internal/clientcore"
)

// PendingCount is what the pending chip shows: the approvals and questions
// waiting on this session.
func PendingCount(proj *clientcore.SessionProjection) (approvals, questions int) {
	return len(proj.Permissions), len(proj.Questions)
}
