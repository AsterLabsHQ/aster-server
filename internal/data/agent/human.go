package agent

import (
	"context"
	"database/sql"
	"errors"

	agentbiz "github.com/AsterLabsHQ/aster-server/internal/biz/agent"
	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzread"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
)

func (s *Service) ActOnRun(ctx context.Context, cmd agentbiz.Command, project, runID, action string, in agentbiz.ActionInput) (agentbiz.ActionResult, error) {
	user := cmd.Subject
	tenant := user.TenantID()
	if user.Kind() != authz.Member || !validate.ConfigIdentifier(project) || !platformid.IsValidUUIDv7(runID) {
		return agentbiz.ActionResult{}, runNotFound()
	}
	permission := "agent_run.control"
	switch action {
	case "answer":
		permission = "agent_run.answer"
		if in.QuestionSeq <= 0 || !agentbiz.ValidInstruction(in.Answer) {
			return agentbiz.ActionResult{}, errs.Unprocessable("invalid_answer", "请提供有效的问题序号和回复")
		}
	case "confirm-stopped":
		permission = "project.manage"
		if in.Attempt < 1 || !agentbiz.ValidInstruction(in.Reason) {
			return agentbiz.ActionResult{}, errs.Unprocessable("invalid_confirmation", "请说明已核实进程退出的依据")
		}
	case "resume", "cancel", "suspend":
	default:
		return agentbiz.ActionResult{}, runNotFound()
	}
	if in.ExpectedRevision < 1 {
		return agentbiz.ActionResult{}, revisionConflict()
	}
	var out agentbiz.ActionResult
	var denial error
	err := s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		if _, err := authz.NewProjectContext(tx, user, tenant, project, permission); err != nil {
			return err
		}
		const byID = runSelect + ` AND id=$4`
		r, err := scanRun(tx.QueryRowContext(ctx, byID, tenant, project, user.MemberID(), runID))
		if err != nil {
			return err
		}
		t := runTarget{tenant, project, r.RecordID}
		if err = t.lockMembers(ctx, tx, []string{user.MemberID(), r.AgentID, r.TriggeredBy}); err != nil {
			return err
		}
		_, role, err := authzread.ShareProjectRoleAccess(ctx, tx, user, project)
		if err != nil {
			return err
		}
		if err = t.lockRecord(ctx, tx, user, role); err != nil {
			return err
		}
		visible, err := t.visible(ctx, tx, user, role, authzsql.Active)
		if err != nil {
			return err
		}
		if !visible {
			return runNotFound()
		}
		owner := r.TriggeredBy == user.MemberID()
		if (!owner && role != "admin") || (action == "answer" && !owner) || (action == "confirm-stopped" && role != "admin") {
			return actionDenied()
		}
		// Cancellation and stopping must still work after the executor loses
		// access. Only actions which authorize further work require both views.
		var decision error
		if action == "answer" || action == "resume" {
			decision = t.authorizeExecution(ctx, tx, r)
			if decision == nil {
				var digest string
				if err = tx.QueryRowContext(ctx, `SELECT encode(config_digest,'hex') FROM agent_runs
					WHERE tenant_id=$1 AND project_id=$2 AND id=$3`, tenant, project, runID).Scan(&digest); err != nil {
					return err
				}
				_, decision = s.LoadPinnedConfigTx(ctx, tx, tenant, r.AgentID, r.ConfigVersion, digest)
			}
			if decision != nil && !rejected(decision) {
				return decision
			}
		}
		r, err = scanRun(tx.QueryRowContext(ctx, byID+` FOR UPDATE`, tenant, project, user.MemberID(), runID))
		if err != nil {
			return err
		}
		if decision != nil {
			denial = actionDenied()
			if agentbiz.RunActive(r.Status) {
				return s.loseAttempt(ctx, tx, tenant, r, "access_revoked")
			}
			return nil
		}
		if agentbiz.RunActive(r.Status) && action != "confirm-stopped" {
			var expired string
			err = tx.QueryRowContext(ctx, `SELECT `+expiryReason+expiryFrom+` AND (r.tenant_id,r.project_id,r.id)=($1,$2,$3)`, tenant, project, runID).Scan(&expired)
			if err != nil {
				return err
			}
			if expired == "deadline_exceeded" || expired == "queue_expired" || expired == "runtime_revoked" {
				denial = errs.Conflict("run_closed", "执行已过期")
				return s.loseAttempt(ctx, tx, tenant, r, expired)
			}
		}
		out, err = actionReceipt(ctx, tx, tenant, "member:"+user.MemberID(), sourceKey(project, runID), "agent_run."+action, cmd.IdempotencyKey, in, func() (agentbiz.ActionResult, error) {
			return s.changeRun(ctx, tx, tenant, user.MemberID(), r, action, in)
		})
		return err
	})
	if err != nil {
		return agentbiz.ActionResult{}, err
	}
	if denial != nil {
		return agentbiz.ActionResult{}, denial
	}
	return out, nil
}

func actionDenied() error {
	return errs.Forbidden("access_revoked", "无权处理此执行")
}

func (s *Service) changeRun(ctx context.Context, tx *sql.Tx, tenant, actor string, r agentbiz.Run, action string, in agentbiz.ActionInput) (agentbiz.ActionResult, error) {
	var out agentbiz.ActionResult
	var pending int64
	if action == "answer" || action == "resume" {
		err := tx.QueryRowContext(ctx, `SELECT question_seq FROM agent_questions
			WHERE tenant_id=$1 AND project_id=$2 AND run_id=$3 AND answer_seq IS NULL`, tenant, r.ProjectID, r.ID).Scan(&pending)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return out, err
		}
		if action == "answer" && (r.Status != "waiting_input" || pending != in.QuestionSeq) {
			return out, errs.Conflict("question_closed", "该问题已关闭或暂停")
		}
	}
	if r.Revision != in.ExpectedRevision {
		return out, revisionConflict()
	}
	invalid := errs.Conflict("invalid_state", "当前状态不允许此操作")
	to, reason := "queued", ""
	switch action {
	case "confirm-stopped":
		res, err := tx.ExecContext(ctx, `UPDATE agent_attempts SET stopped_at=clock_timestamp()
			WHERE tenant_id=$1 AND project_id=$2 AND run_id=$3 AND attempt=$4 AND started_at IS NOT NULL
			AND released_at IS NOT NULL AND stopped_at IS NULL`, tenant, r.ProjectID, r.ID, in.Attempt)
		if err != nil {
			return out, err
		}
		if n, err := res.RowsAffected(); err != nil {
			return out, err
		} else if n != 1 {
			return out, invalid
		}
		err = appendActivityTx(ctx, tx, tenant, &r, "stop_confirmed", "human", map[string]any{"actor": actor, "reason": in.Reason, "attempt": in.Attempt})
		return agentbiz.ActionResult{Status: r.Status, Revision: r.Revision, LastSeq: r.LastSeq}, err
	case "cancel":
		to, reason = "cancelled", "cancelled_by_user"
	case "suspend":
		to, reason = "suspended", "suspended_by_user"
	case "resume":
		if r.Status != "suspended" {
			return out, invalid
		}
		var cleanup bool
		err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT FROM agent_attempts
			WHERE tenant_id=$1 AND project_id=$2 AND run_id=$3 AND started_at IS NOT NULL AND stopped_at IS NULL)`,
			tenant, r.ProjectID, r.ID).Scan(&cleanup)
		if err != nil {
			return out, err
		}
		if cleanup {
			return out, errs.Conflict("cleanup_required", "请先确认旧进程已停止")
		}
		if pending != 0 {
			to = "waiting_input"
			out.QuestionSeq = pending
		}
	case "answer":
		err := appendActivityTx(ctx, tx, tenant, &r, "answer", "human", map[string]any{"questionSeq": pending, "answer": in.Answer})
		if err != nil {
			return out, err
		}
		_, err = tx.ExecContext(ctx, `UPDATE agent_questions SET answer_seq=$5,answered_by=$6
			WHERE tenant_id=$1 AND project_id=$2 AND run_id=$3 AND question_seq=$4 AND answer_seq IS NULL`, tenant, r.ProjectID, r.ID, pending, r.LastSeq, actor)
		if err != nil {
			return out, err
		}
		out.QuestionSeq, out.AnswerSeq = pending, r.LastSeq
	}
	next, err := s.transitionTx(ctx, tx, tenant, r, to, reason)
	out.Status, out.Revision = next.Status, next.Revision
	return out, err
}
