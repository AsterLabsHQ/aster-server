package agent

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"unicode/utf8"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/platform/errs"
	"ones.local/backend/internal/platform/id"
	"ones.local/backend/internal/platform/validate"
	"ones.local/backend/internal/workitemkit"
)

// ToolReader runs under the same transaction and locks as credential validation.
type ToolReader interface {
	ReadToolTx(context.Context, *sql.Tx, authz.Subject, workitemkit.ToolReadInput) (workitemkit.ToolReadResult, error)
}

func (s Service) WithToolReader(reader ToolReader) *Service {
	s.reader = reader
	return &s
}

func availableTools(a *attemptLock) []string {
	tools := []string{}
	for _, name := range a.Config.MCP.Tools {
		switch name {
		case "record_read", "record_search", "comment_read", "ask_human", "comment_add":
			tools = append(tools, name)
		case "record_patch", "record_transition":
			if a.Run.Mode == "execute" {
				tools = append(tools, name)
			}
		}
	}
	return tools
}

func (s *Service) ListTools(ctx context.Context, subject authz.Subject, token string) ([]string, error) {
	tools := []string{}
	err := s.withTool(ctx, subject, token, "", func(tx *sql.Tx, a *attemptLock) error {
		for _, name := range availableTools(a) {
			switch name {
			case "comment_add", "record_patch", "record_transition":
				if _, err := authorizeToolWrite(ctx, tx, subject, name, false); err != nil {
					if errs.HasCode(err, "agent_write_forbidden") {
						continue
					}
					return err
				}
			}
			tools = append(tools, name)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return tools, nil
}

// The HTTP subject selects no resources. Rebuild it from the credential,
// including its attempt and the server-side token epoch, before dispatch.
func (s *Service) withTool(ctx context.Context, subject authz.Subject, token, name string, call func(*sql.Tx, *attemptLock) error) error {
	if subject.Kind() != authz.AgentDelegated {
		return runNotFound()
	}
	tenant := subject.TenantID()
	var revoked bool
	_, err := s.withRunToken(ctx, tenant, token, func(tx *sql.Tx, current authz.Subject, a *attemptLock) error {
		if current != subject {
			return runNotFound()
		}
		if _, err := authz.NewProjectContext(tx, current, tenant, current.ProjectID(), "agent_run.mcp"); err != nil {
			return err
		}
		if name != "" && !slices.Contains(availableTools(a), name) {
			return errs.Forbidden("tool_forbidden", "本次执行未启用该工具")
		}
		if workitemkit.IsToolWrite(ctx) {
			if _, err := tx.ExecContext(ctx, `SAVEPOINT agent_tool`); err != nil {
				return err
			}
		}
		if err := call(tx, a); err != nil {
			// A late audience check can deny a mutation after SQL has run.
			// Undo its effects before committing the loss of authority.
			if e, ok := errs.As(err); ok && (e.Status == 403 || e.Status == 404) {
				if workitemkit.IsToolWrite(ctx) {
					if _, err := tx.ExecContext(ctx, `ROLLBACK TO SAVEPOINT agent_tool`); err != nil {
						return err
					}
				}
				revoked = true
				return s.loseAttempt(ctx, tx, tenant, a.Run, "access_revoked")
			}
			return err
		}
		if err := tx.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&a.now); err != nil {
			return err
		}
		if !a.now.Before(*a.tokenExpires) || a.lossReason(false) != "" {
			return errs.Conflict("lease_lost", "工具调用期间执行凭据已失效")
		}
		return nil
	})
	if err == nil && revoked {
		return errs.Forbidden("access_revoked", "本次执行已停止")
	}
	return err
}

func validRead(in workitemkit.ToolReadInput) bool {
	if in.Limit < 0 || in.Limit > 50 || len(in.Cursor) > 512 {
		return false
	}
	switch in.Tool {
	case "record_read":
		return id.IsValidUUIDv7(in.RecordID) && in.Query == "" && in.Limit == 0 && in.Cursor == "" &&
			validate.ValidDefinitionIDs(in.Fields, 50)
	case "record_search":
		return len(in.Fields) == 0 && in.RecordID == "" && strings.TrimSpace(in.Query) != "" &&
			utf8.ValidString(in.Query) && !strings.ContainsRune(in.Query, 0) && utf8.RuneCountInString(in.Query) <= 200
	case "comment_read":
		return id.IsValidUUIDv7(in.RecordID) && len(in.Fields) == 0 && in.Query == ""
	}
	return false
}

func (s *Service) ReadTool(ctx context.Context, subject authz.Subject, token string, in workitemkit.ToolReadInput) (workitemkit.ToolReadResult, error) {
	var result workitemkit.ToolReadResult
	if !validRead(in) {
		return result, errs.Unprocessable("invalid_arguments", "读取参数无效")
	}
	if in.Limit == 0 && in.Tool != "record_read" {
		in.Limit = 20
	}
	err := s.withTool(ctx, subject, token, in.Tool, func(tx *sql.Tx, a *attemptLock) error {
		if s.reader == nil {
			return errors.New("missing work item tool reader")
		}
		var err error
		result, err = s.reader.ReadToolTx(ctx, tx, subject, in)
		if err != nil {
			return err
		}
		return appendActivityTx(ctx, tx, subject.TenantID(), &a.Run, "tool", "server", readEvidence(in, result))
	})
	if err != nil {
		return workitemkit.ToolReadResult{}, err
	}
	return result, nil
}

// Preserve only coordinates actually disclosed. Never persist search text,
// field values, comment bodies, cursors or authorization decisions.
func readEvidence(in workitemkit.ToolReadInput, result workitemkit.ToolReadResult) map[string]any {
	payload := map[string]any{"tool": in.Tool}
	if in.RecordID != "" {
		payload["recordId"] = in.RecordID
	}
	if r := result.Record; r != nil {
		fields := make([]string, 0, len(r.Values))
		for field := range r.Values {
			fields = append(fields, field)
		}
		slices.Sort(fields)
		payload["fields"], payload["revision"] = fields, r.WorkItemRevision
	}
	versions := make(map[string]int64)
	for _, record := range result.Records {
		versions[record.RecordID] = record.HeaderRevision
	}
	for _, comment := range result.Comments {
		versions[comment.CommentID] = comment.Revision
	}
	if len(versions) > 0 {
		payload["versions"] = versions
	}
	return payload
}
