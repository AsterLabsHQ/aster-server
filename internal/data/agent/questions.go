package agent

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strconv"

	agentbiz "github.com/AsterLabsHQ/aster-server/internal/biz/agent"
	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	"github.com/AsterLabsHQ/aster-server/internal/data/jobs"
)

// Ask is the only delegated operation. Reauthenticate inside the writing
// transaction even when the HTTP layer just resolved the same secret.
func (s *Service) Ask(ctx context.Context, subject authz.Subject, token, key, projectID, runID string, in agentbiz.AskInput) (agentbiz.ActionResult, error) {
	if subject.Kind() != authz.AgentDelegated || subject.ProjectID() != projectID || subject.RunID() != runID {
		return agentbiz.ActionResult{}, runNotFound()
	}
	if !agentbiz.ValidInstruction(in.Question) {
		return agentbiz.ActionResult{}, errs.Unprocessable("invalid_question", "问题为空、过长或包含敏感信息")
	}
	tenant := subject.TenantID()
	var out agentbiz.ActionResult
	_, err := s.withRunToken(ctx, tenant, token, func(tx *sql.Tx, current authz.Subject, a *attemptLock) error {
		if subject != current {
			return runNotFound()
		}
		if _, err := authz.NewProjectContext(tx, current, tenant, projectID, "agent_run.ask"); err != nil {
			return err
		}
		if !slices.Contains(a.Config.MCP.Tools, "ask_human") {
			return errs.Forbidden("access_revoked", "智能体没有提问权限")
		}
		scope := sourceKey(projectID, runID, strconv.Itoa(current.Attempt()))
		var err error
		out, err = actionReceipt(ctx, tx, tenant, "agent:"+current.MemberID(), scope, "agent_run.ask", key, in, func() (agentbiz.ActionResult, error) {
			r := a.Run
			if err := appendActivityTx(ctx, tx, tenant, &r, "question", "daemon", in); err != nil {
				return agentbiz.ActionResult{}, err
			}
			seq := r.LastSeq
			_, err := tx.ExecContext(ctx, `INSERT INTO agent_questions(tenant_id,project_id,run_id,question_seq)
				VALUES($1,$2,$3,$4)`, tenant, projectID, runID, seq)
			if err != nil {
				return agentbiz.ActionResult{}, err
			}
			if err = s.leases.Complete(ctx, tx, &a.lease); errors.Is(err, jobs.ErrLeaseLost) {
				return agentbiz.ActionResult{}, errs.Conflict("lease_lost", "执行租约已失效")
			} else if err != nil {
				return agentbiz.ActionResult{}, err
			}
			r, err = s.transitionTx(ctx, tx, tenant, r, "waiting_input", "")
			if err != nil {
				return agentbiz.ActionResult{}, err
			}
			if err = s.notifyRunTx(ctx, tx, tenant, r); err != nil {
				return agentbiz.ActionResult{}, err
			}
			return agentbiz.ActionResult{QuestionSeq: seq, Status: r.Status, Revision: r.Revision, Stop: true}, nil
		})
		if err != nil {
			return err
		}
		// A slow inbox write or receipt must not outlive the original authority.
		if err = tx.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&a.now); err != nil {
			return err
		}
		if !a.now.Before(*a.tokenExpires) || a.lossReason(false) != "" {
			return errs.Conflict("lease_lost", "提问期间执行凭据已失效")
		}
		return nil
	})
	if err != nil {
		return agentbiz.ActionResult{}, err
	}
	return out, nil
}
