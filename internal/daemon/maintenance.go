package daemon

import (
	"context"
	"errors"
	"net/http"

	"github.com/ijkzen/artemis/internal/apierr"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// RunProjectionMaintenance implements POST /api/v1/maintenance/projections.
//
// The operation runs inside the daemon, so it already holds the
// state-directory lock and shares the runtime's write serialization. `check`
// reads a consistent snapshot and never mutates live data; `rebuild` replaces
// drifted projections and skips a session whose execution is active.
func (h *Handler) RunProjectionMaintenance(ctx context.Context, req *protocol.ProjectionMaintenanceRequest) (*protocol.ProjectionMaintenanceReport, error) {
	if req == nil {
		return nil, apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
			"invalid_body", "a maintenance request is required")
	}
	sessionID := ""
	if req.SessionID.Set {
		sessionID = string(req.SessionID.Value)
	}
	all := req.All.Set && req.All.Value
	if (sessionID == "") == !all {
		return nil, apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
			"invalid_body", "exactly one of sessionID and all must be set")
	}
	target := state.ProjectionTarget{SessionID: sessionID, All: all}

	var report state.ProjectionReport
	var err error
	switch req.Mode {
	case protocol.ProjectionMaintenanceRequestModeCheck:
		report, err = h.store.CheckProjections(ctx, target)
	case protocol.ProjectionMaintenanceRequestModeRebuild:
		report, err = h.store.RebuildProjections(ctx, target)
	default:
		return nil, apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
			"invalid_body", "mode must be check or rebuild")
	}
	if err != nil {
		if errors.Is(err, state.ErrNotFound) {
			return nil, notFound(err, "session_not_found", "session not found")
		}
		if errors.Is(err, state.ErrInvalidProjectionTarget) {
			return nil, apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
				"invalid_body", "exactly one of sessionID and all must be set")
		}
		h.logger.Error("daemon: projection maintenance", "mode", req.Mode, "error", err)
		return nil, apierr.Internal()
	}
	return maintenanceReport(report), nil
}

// maintenanceReport converts the state report to its wire shape.
func maintenanceReport(report state.ProjectionReport) *protocol.ProjectionMaintenanceReport {
	out := &protocol.ProjectionMaintenanceReport{
		Mode:     protocol.ProjectionMaintenanceReportMode(report.Mode),
		Sessions: int64(report.Sessions),
		Drift:    make([]protocol.ProjectionDrift, 0, len(report.Drift)),
		Repaired: int64(report.Repaired),
		Clean:    report.Clean,
	}
	for _, drift := range report.Drift {
		item := protocol.ProjectionDrift{
			SessionID: protocol.ID(drift.SessionID),
			Table:     drift.Table,
			Key:       drift.Key,
			Kind:      protocol.ProjectionDriftKind(drift.Kind),
		}
		if drift.Field != "" {
			item.Field = protocol.NewOptString(drift.Field)
		}
		item.LiveValue = protocol.NewOptString(drift.LiveValue)
		item.RebuiltValue = protocol.NewOptString(drift.RebuiltValue)
		out.Drift = append(out.Drift, item)
	}
	for _, skip := range report.Skipped {
		out.Skipped = append(out.Skipped, protocol.ProjectionSkip{
			SessionID: protocol.ID(skip.SessionID),
			Reason:    protocol.ProjectionSkipReason(skip.Reason),
		})
	}
	for _, failure := range report.Failures {
		out.Failures = append(out.Failures, protocol.ProjectionFailure{
			SessionID: protocol.ID(failure.SessionID),
			Error:     failure.Error,
		})
	}
	return out
}
