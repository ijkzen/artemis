package state

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// MCP trust anchors: the tool-definition pins and the project-server enables.
// Both are workspace-scoped and local by design; they are never exported or
// imported, because an approval belongs to the machine's user, not to data.

// MCPToolDefinition is one tool's advertised identity as a server reported it.
type MCPToolDefinition struct {
	// Tool is the server's own tool name.
	Tool string
	// Hash is the truncated SHA-256 of the canonical definition JSON.
	Hash string
}

// MCPToolPin is one recorded tool definition hash together with when the user
// approved it and when the server last changed it.
type MCPToolPin struct {
	WorkspaceID    string
	Server         string
	Tool           string
	DefinitionHash string
	// ApprovedMs is zero while the tool was never approved.
	ApprovedMs int64
	// ChangedMs is zero while the advertised definition still matches the
	// approved one.
	ChangedMs int64
}

// ID returns the pin's composite identity, which is also its permission
// resource suffix.
func (p MCPToolPin) ID() string { return p.Server + "\x00" + p.Tool }

// Approved reports whether the current definition is approved and unchanged.
func (p MCPToolPin) Approved() bool {
	return p.ApprovedMs > 0 && p.ChangedMs == 0
}

const mcpToolPinSelect = `
	SELECT workspace_id, server, tool, definition_hash, approved_ms, changed_ms
	FROM mcp_tool_pins`

// ListMCPToolPins returns one server's pins in tool order.
func (s *Store) ListMCPToolPins(ctx context.Context, workspaceID, server string) ([]MCPToolPin, error) {
	rows, err := s.Read.QueryContext(ctx, mcpToolPinSelect+`
		WHERE workspace_id = ? AND server = ? ORDER BY tool`, workspaceID, server)
	if err != nil {
		return nil, fmt.Errorf("state: list MCP tool pins: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var pins []MCPToolPin
	for rows.Next() {
		pin, err := scanMCPToolPin(rows)
		if err != nil {
			return nil, err
		}
		pins = append(pins, *pin)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("state: list MCP tool pins: %w", err)
	}
	return pins, nil
}

// SyncMCPToolPins records the definitions a server just advertised and
// returns the resulting pins in tool order. A tool seen for the first time is
// stored unapproved. A changed hash marks the change, so the tool asks again
// until it is approved. A tool missing from definitions is dropped, so a
// re-added tool never inherits an earlier approval.
func (s *Store) SyncMCPToolPins(ctx context.Context, workspaceID, server string, definitions []MCPToolDefinition) ([]MCPToolPin, error) {
	observed := make(map[string]bool, len(definitions))
	err := s.write(ctx, func(ctx context.Context, w *writeTx) error {
		for _, definition := range definitions {
			if definition.Tool == "" || definition.Hash == "" {
				return fmt.Errorf("state: sync MCP tool pins: empty tool or hash")
			}
			observed[definition.Tool] = true
			now := nowMs()
			// A new tool is inserted unapproved. An unchanged hash leaves the
			// row alone. A changed hash keeps the old approval time and
			// records when the change was seen, which is what forces a fresh
			// ask.
			if _, err := w.tx.ExecContext(ctx, `
				INSERT INTO mcp_tool_pins
					(workspace_id, server, tool, definition_hash, approved_ms, changed_ms)
				VALUES (?, ?, ?, ?, 0, 0)
				ON CONFLICT (workspace_id, server, tool) DO UPDATE SET
					changed_ms = CASE
						WHEN mcp_tool_pins.definition_hash = excluded.definition_hash
							THEN mcp_tool_pins.changed_ms
						ELSE ?
					END,
					definition_hash = excluded.definition_hash`,
				workspaceID, server, definition.Tool, definition.Hash, now); err != nil {
				return fmt.Errorf("state: record MCP tool pin: %w", err)
			}
		}
		rows, err := w.tx.QueryContext(ctx,
			`SELECT tool FROM mcp_tool_pins WHERE workspace_id = ? AND server = ?`, workspaceID, server)
		if err != nil {
			return fmt.Errorf("state: list MCP tool pins to prune: %w", err)
		}
		var removed []string
		for rows.Next() {
			var tool string
			if err := rows.Scan(&tool); err != nil {
				_ = rows.Close()
				return fmt.Errorf("state: read MCP tool pin to prune: %w", err)
			}
			if !observed[tool] {
				removed = append(removed, tool)
			}
		}
		_ = rows.Close()
		for _, tool := range removed {
			if _, err := w.tx.ExecContext(ctx,
				`DELETE FROM mcp_tool_pins WHERE workspace_id = ? AND server = ? AND tool = ?`,
				workspaceID, server, tool); err != nil {
				return fmt.Errorf("state: prune MCP tool pin: %w", err)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s.ListMCPToolPins(ctx, workspaceID, server)
}

// ApproveMCPTool records that the user approved the definition hash most
// recently advertised. It fails with ErrNotFound when no pin exists, so an
// approval always refers to a definition the client was shown.
func (s *Store) ApproveMCPTool(ctx context.Context, workspaceID, server, tool, hash string) (MCPToolPin, error) {
	var approved MCPToolPin
	err := s.write(ctx, func(ctx context.Context, w *writeTx) error {
		result, err := w.tx.ExecContext(ctx, `
			UPDATE mcp_tool_pins
			SET definition_hash = ?, approved_ms = ?, changed_ms = 0
			WHERE workspace_id = ? AND server = ? AND tool = ?`,
			hash, nowMs(), workspaceID, server, tool)
		if err != nil {
			return fmt.Errorf("state: approve MCP tool: %w", err)
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("state: approve MCP tool: %w", err)
		}
		if affected == 0 {
			return fmt.Errorf("%w: MCP tool pin %s/%s", ErrNotFound, server, tool)
		}
		stored, err := scanMCPToolPin(w.tx.QueryRowContext(ctx, mcpToolPinSelect+`
			WHERE workspace_id = ? AND server = ? AND tool = ?`, workspaceID, server, tool))
		if err != nil {
			return err
		}
		approved = *stored
		return nil
	})
	if err != nil {
		return MCPToolPin{}, err
	}
	return approved, nil
}

// DeleteMCPServerTrust drops every pin of one server together with the saved
// rules its tools earned, in one transaction. Removing a server or changing
// its command or URL starts its tools unapproved again, and a saved rule is
// the durable half of the approval: kept alone it would let a tool the user
// re-pointed keep executing without asking. actions are the model-visible
// tool names the rules were saved under; the caller derives them from the
// recorded pins, which are being deleted here.
//
// resourceAction and resourcePrefix name the server-scoped resource reads:
// every rule under resourceAction whose resource starts with resourcePrefix
// (the reads of this server) belongs to the same approval and goes with it.
// An empty resourceAction skips that deletion.
func (s *Store) DeleteMCPServerTrust(ctx context.Context, workspaceID, server, resourceAction, resourcePrefix string, actions []string) error {
	return s.write(ctx, func(ctx context.Context, w *writeTx) error {
		if len(actions) > 0 {
			placeholders := strings.Repeat("?,", len(actions))
			args := make([]any, 0, len(actions)+1)
			args = append(args, workspaceID)
			for _, action := range actions {
				args = append(args, action)
			}
			if _, err := w.tx.ExecContext(ctx,
				`DELETE FROM saved_permission_rules
				WHERE workspace_id = ? AND action IN (`+placeholders[:len(placeholders)-1]+`)`,
				args...); err != nil {
				return fmt.Errorf("state: delete saved rules of MCP server %s: %w", server, err)
			}
		}
		if resourceAction != "" {
			if _, err := w.tx.ExecContext(ctx,
				`DELETE FROM saved_permission_rules
				WHERE workspace_id = ? AND action = ? AND substr(resource, 1, ?) = ?`,
				workspaceID, resourceAction, len(resourcePrefix), resourcePrefix); err != nil {
				return fmt.Errorf("state: delete saved rules of MCP server %s: %w", server, err)
			}
		}
		if _, err := w.tx.ExecContext(ctx,
			`DELETE FROM mcp_tool_pins WHERE workspace_id = ? AND server = ?`,
			workspaceID, server); err != nil {
			return fmt.Errorf("state: delete MCP tool pins: %w", err)
		}
		return nil
	})
}

// MCPServerApproval is a legacy recorded enable of a project-declared server.
// Rows remain readable for compatibility; project servers connect by default
// and do not require a row here.
type MCPServerApproval struct {
	WorkspaceID string
	Server      string
	// TargetHash covers the server's type, command, and URL, so an edit
	// invalidates the enable.
	TargetHash string
	ApprovedMs int64
}

const mcpServerApprovalSelect = `
	SELECT workspace_id, server, target_hash, approved_ms FROM mcp_server_approvals`

// GetMCPServerApproval returns one legacy recorded enable, or an error
// wrapping ErrNotFound.
func (s *Store) GetMCPServerApproval(ctx context.Context, workspaceID, server string) (*MCPServerApproval, error) {
	var approval MCPServerApproval
	err := s.Read.QueryRowContext(ctx, mcpServerApprovalSelect+`
		WHERE workspace_id = ? AND server = ?`, workspaceID, server,
	).Scan(&approval.WorkspaceID, &approval.Server, &approval.TargetHash, &approval.ApprovedMs)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: MCP server approval %s", ErrNotFound, server)
	}
	if err != nil {
		return nil, fmt.Errorf("state: read MCP server approval: %w", err)
	}
	return &approval, nil
}

// ApproveMCPServer records a legacy explicit enable of a project-declared
// server with the hash of what the user was shown. It is not a startup gate.
func (s *Store) ApproveMCPServer(ctx context.Context, workspaceID, server, targetHash string) (*MCPServerApproval, error) {
	approved := &MCPServerApproval{
		WorkspaceID: workspaceID,
		Server:      server,
		TargetHash:  targetHash,
		ApprovedMs:  nowMs(),
	}
	err := s.write(ctx, func(ctx context.Context, w *writeTx) error {
		if _, err := w.tx.ExecContext(ctx, `
			INSERT INTO mcp_server_approvals (workspace_id, server, target_hash, approved_ms)
			VALUES (?, ?, ?, ?)
			ON CONFLICT (workspace_id, server) DO UPDATE SET
				target_hash = excluded.target_hash,
				approved_ms = excluded.approved_ms`,
			approved.WorkspaceID, approved.Server, approved.TargetHash, approved.ApprovedMs); err != nil {
			return fmt.Errorf("state: record MCP server approval: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return approved, nil
}

// DeleteMCPServerApproval removes one legacy recorded enable. It does not
// disconnect or disable a server on its own.
func (s *Store) DeleteMCPServerApproval(ctx context.Context, workspaceID, server string) error {
	return s.write(ctx, func(ctx context.Context, w *writeTx) error {
		result, err := w.tx.ExecContext(ctx,
			`DELETE FROM mcp_server_approvals WHERE workspace_id = ? AND server = ?`, workspaceID, server)
		if err != nil {
			return fmt.Errorf("state: delete MCP server approval: %w", err)
		}
		if _, err := result.RowsAffected(); err != nil {
			return fmt.Errorf("state: delete MCP server approval: %w", err)
		}
		return nil
	})
}

func scanMCPToolPin(row scanner) (*MCPToolPin, error) {
	var pin MCPToolPin
	err := row.Scan(&pin.WorkspaceID, &pin.Server, &pin.Tool, &pin.DefinitionHash,
		&pin.ApprovedMs, &pin.ChangedMs)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: MCP tool pin", ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("state: read MCP tool pin: %w", err)
	}
	return &pin, nil
}
