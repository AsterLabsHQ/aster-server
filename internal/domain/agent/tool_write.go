package agent

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/eventkit"
	"ones.local/backend/internal/platform/errs"
	"ones.local/backend/internal/platform/id"
	"ones.local/backend/internal/workitemkit"
)

type ToolWriter interface {
	RecheckToolTx(context.Context, *sql.Tx, authz.Subject, string, string, []workitemkit.ToolEdge, workitemkit.ToolWriteInput) error
	WriteToolTx(context.Context, *sql.Tx, authz.Subject, string, string, []workitemkit.ToolEdge, workitemkit.ToolWriteInput) error
}

func (s Service) WithToolWriter(writer ToolWriter) *Service {
	s.writer = writer
	return &s
}

type toolAuditKey struct{}

// This proof exists only inside one authorized callback. In particular,
// passing a member ID or a client-supplied request ID cannot create it.
type toolAudit struct {
	tx                        *sql.Tx
	subject                   authz.Subject
	request, record, tool, to string
	result                    ActionResult
}

func (s *Service) WriteTool(ctx context.Context, subject authz.Subject, token, key string, in workitemkit.ToolWriteInput) (ActionResult, error) {
	var result ActionResult
	ctx = workitemkit.WithToolWrite(ctx)
	err := s.withTool(ctx, subject, token, in.Tool, func(tx *sql.Tx, a *attemptLock) error {
		edges, err := authorizeToolWrite(ctx, tx, subject, in.Tool, len(in.Form) != 0)
		if err != nil {
			return err
		}
		if s.writer == nil {
			return errors.New("missing work item tool writer")
		}
		// All attempts of a Run share one idempotency scope. Reauthorize
		// retries before consulting the minimal receipt.
		tenant := subject.TenantID()
		scope := sourceKey(a.Run.ProjectID, a.Run.ID)
		replay := true
		result, err = actionReceipt(ctx, tx, tenant, "agent:"+a.Run.AgentID, scope, in.Tool, key, in, func() (ActionResult, error) {
			replay = false
			request, err := id.NewRequestID()
			if err != nil {
				return ActionResult{}, err
			}
			audit := &toolAudit{tx: tx, subject: subject, request: request, record: a.Run.RecordID, tool: in.Tool, to: in.To}
			writeCtx := context.WithValue(ctx, toolAuditKey{}, audit)
			if err = s.writer.WriteToolTx(writeCtx, tx, subject, request, a.Run.RecordID, edges, in); err != nil {
				return ActionResult{}, err
			}
			if audit.result.EventID == "" {
				return ActionResult{}, errs.Unprocessable("no_changes", "工具没有产生实际改动")
			}
			// A transition with form changes emits two audits but one activity.
			err = appendActivityTx(ctx, tx, tenant, &a.Run, "tool", "server",
				map[string]string{"tool": in.Tool, "eventId": audit.result.EventID, "recordId": a.Run.RecordID})
			return audit.result, err
		})
		if err == nil && replay {
			return s.writer.RecheckToolTx(ctx, tx, subject, a.Run.RecordID, result.EventID, edges, in)
		}
		return err
	})
	if err != nil {
		return ActionResult{}, err
	}
	return result, nil
}

// AttributeToolEventTx runs after the work-item audit has assigned a real
// event ID and before any synchronous consumer can advance another record.
func AttributeToolEventTx(ctx context.Context, tx *sql.Tx, request string, event eventkit.ProjectEvent) error {
	a, ok := ctx.Value(toolAuditKey{}).(*toolAudit)
	if !ok || a.tx != tx || a.request != request || a.subject.TenantID() != event.TenantID ||
		a.subject.ProjectID() != event.ProjectID || event.Actor != (eventkit.ProjectEventActor{Kind: "member", MemberID: a.subject.MemberID()}) {
		return authz.ErrInvalidSubject
	}
	res := event.Resource
	blocked := errs.Forbidden("agent_effect_forbidden", "不能通过智能体命令产生此变更")
	if res.Revision < 1 || a.result.EventID != "" {
		return blocked
	}
	primary := true
	switch event.Type {
	case "work_item.comment_created":
		comment, ok := event.Data.(workitemkit.RecordCommentEventData)
		if a.tool != "comment_add" || res.Type != "record_comment" || !ok || comment.RecordID != a.record || comment.CommentID != res.ID {
			return blocked
		}
		a.result.CommentID = res.ID
	case "work_item.updated":
		if res.Type != "work_item" || res.ID != a.record || (a.tool != "record_patch" && a.tool != "record_transition") {
			return blocked
		}
		primary = a.tool == "record_patch"
	case "work_item.status_changed":
		data, ok := event.Data.(map[string]any)
		if a.tool != "record_transition" || res.Type != "work_item" || res.ID != a.record || !ok || data["status"] != a.to {
			return blocked
		}
	default:
		return blocked
	}
	if primary {
		a.result.EventID = event.EventID
	}
	auditID, err := id.NewString()
	if err != nil {
		return err
	}
	target, err := json.Marshal(map[string]any{
		"projectId": event.ProjectID, "recordId": a.record, "representedMemberId": a.subject.RepresentedMemberID(),
		"runId": a.subject.RunID(), "attempt": a.subject.Attempt(), "resource": res, "primary": primary,
	})
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO agent_audits
		(tenant_id,id,event_id,actor_id,operation,request_id,target) VALUES ($1,$2,$3,$4,$5,$6,$7)`,
		event.TenantID, auditID, event.EventID, a.subject.MemberID(), a.tool, request, target)
	return err
}
