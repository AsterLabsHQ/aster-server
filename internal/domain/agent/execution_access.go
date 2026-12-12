package agent

import (
	"context"
	"database/sql"
	"slices"
	"time"

	"ones.local/backend/internal/kernel/authz"
	"ones.local/backend/internal/platform/errs"
)

type executionLock struct {
	resume   *ResumeInfo
	Run      Run
	Config   Agent
	Deadline time.Time
	Denied   bool
	limits   Limits
	capable  bool
}

func (t runTarget) authorizeExecution(ctx context.Context, tx *sql.Tx, r Run) error {
	if err := t.lockMembers(ctx, tx, []string{r.TriggeredBy, r.AgentID}); err != nil {
		return err
	}
	user, err := authz.NewMemberSubject(t.tenant, r.TriggeredBy)
	if err != nil {
		return err
	}
	if err = t.authorizeInitiator(ctx, tx, user, r.TriggerKind == "manual"); err != nil {
		return err
	}
	if err = t.authorizeParticipant(ctx, tx, r); err != nil {
		return err
	}
	if r.TriggerKind == "mention" {
		var present bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM record_comments c
			JOIN record_comment_mentions m ON (m.tenant_id,m.project_id,m.record_id,m.comment_id)
				=(c.tenant_id,c.project_id,c.record_id,c.id)
			WHERE (c.tenant_id,c.project_id,c.record_id,c.id)=($1,$2,$3,$4)
			AND c.revision>=$5 AND c.deleted_at IS NULL AND m.member_id=$6 AND m.removed_at IS NULL)`,
			t.tenant, t.project, t.record, r.SourceCommentID, r.CommentRevision, r.AgentID).Scan(&present)
		if err != nil {
			return err
		}
		if !present {
			return triggerDenied()
		}
	}
	return nil
}

func (in RegisterInput) supports(c Agent) bool {
	if !slices.Contains(in.Profiles, c.Profile) || !slices.Contains(in.Models, c.Model) {
		return false
	}
	for _, tool := range c.MCP.Tools {
		if !slices.Contains(in.Tools, tool) {
			return false
		}
	}
	return true
}

// Discover immutable coordinates first. Order locks as for a work-item command,
// then limits → agent → runtime → Run. Only admission takes an exclusive
// tenant limit lock. Attempt zero is reserved for an uncommitted new claim.
func (s *Service) lockExecution(ctx context.Context, tx *sql.Tx, cmd RuntimeCommand, ref AttemptRef) (executionLock, error) {
	var live executionLock
	tenant := cmd.Subject.TenantID()
	admission := ref.Attempt == 0
	r, err := scanRun(tx.QueryRowContext(ctx, runSelect+` AND id=$4 AND runtime_id=$5`,
		tenant, ref.ProjectID, "", ref.RunID, cmd.Subject.RuntimeID()))
	if err != nil {
		return live, err
	}
	t := runTarget{tenant, r.ProjectID, r.RecordID}
	decision := t.authorizeExecution(ctx, tx, r)
	if decision != nil && !rejected(decision) {
		return live, decision
	}
	const limits = `SELECT max_parallel,max_seconds FROM agent_limits WHERE tenant_id=$1`
	var locked *sql.Row
	if admission {
		locked = tx.QueryRowContext(ctx, limits+` FOR UPDATE`, tenant)
	} else {
		locked = tx.QueryRowContext(ctx, limits+` FOR SHARE`, tenant)
	}
	if err = locked.Scan(&live.limits.MaxParallel, &live.limits.MaxSeconds); err != nil {
		return live, err
	}
	var digest string
	err = tx.QueryRowContext(ctx, `SELECT encode(config_digest,'hex') FROM agent_runs
		WHERE tenant_id=$1 AND project_id=$2 AND id=$3`, tenant, r.ProjectID, r.ID).Scan(&digest)
	if err != nil {
		return live, err
	}
	if decision == nil {
		live.Config, decision = s.LoadPinnedConfigTx(ctx, tx, tenant, r.AgentID, r.ConfigVersion, digest)
		if decision != nil && !rejected(decision) {
			return live, decision
		}
	}
	caps, err := s.lockBinding(ctx, tx, cmd, admission)
	if err != nil {
		return live, err
	}
	live.capable = caps.supports(live.Config)
	live.Denied = decision != nil || (!admission && !live.capable)
	if admission {
		live.Run, err = scanRun(tx.QueryRowContext(ctx, runSelect+` AND id=$4 AND status='queued'
			AND ready_at<=clock_timestamp() FOR UPDATE SKIP LOCKED`, tenant, r.ProjectID, r.TriggeredBy, r.ID))
		if errs.HasCode(err, "agent_run_not_found") {
			return executionLock{}, sql.ErrNoRows
		}
	} else {
		live.Run, err = scanRun(tx.QueryRowContext(ctx, runSelect+` AND id=$4 FOR UPDATE`, tenant, r.ProjectID, r.TriggeredBy, r.ID))
	}
	if err != nil {
		return live, err
	}
	var deadline sql.NullTime
	var info ResumeInfo
	err = tx.QueryRowContext(ctx, `SELECT r.deadline_at,COALESCE(q.question_seq,0),COALESCE(q.answer_seq,0),
		COALESCE(ask.payload->>'question',''),COALESCE(reply.payload->>'answer','')
		FROM agent_runs r LEFT JOIN LATERAL (
			SELECT question_seq,answer_seq FROM agent_questions
			WHERE tenant_id=$1 AND project_id=$2 AND run_id=$3 AND answer_seq IS NOT NULL
			ORDER BY question_seq DESC LIMIT 1
		) q ON true
		LEFT JOIN agent_run_activities ask ON (ask.tenant_id,ask.project_id,ask.run_id,ask.seq)=($1,$2,$3,q.question_seq)
		LEFT JOIN agent_run_activities reply ON (reply.tenant_id,reply.project_id,reply.run_id,reply.seq)=($1,$2,$3,q.answer_seq)
		WHERE r.tenant_id=$1 AND r.project_id=$2 AND r.id=$3`, tenant, r.ProjectID, r.ID).
		Scan(&deadline, &info.QuestionSeq, &info.AnswerSeq, &info.Question, &info.Answer)
	if info.AnswerSeq > 0 {
		live.resume = &info
	}
	live.Deadline = deadline.Time
	return live, err
}

// A reduction applies also to running attempts. Serialize against admission
// under the same parent lock and never restore time on a later increase.
func shortenDeadlines(ctx context.Context, tx *sql.Tx, tenant, agent string, seconds int) error {
	_, err := tx.ExecContext(ctx, `WITH shorter AS MATERIALIZED (
		SELECT r.project_id,r.id,first.claimed_at + $3 * interval '1 second' AS cutoff
		FROM agent_runs r JOIN agent_attempts first ON (first.tenant_id,first.project_id,first.run_id,first.attempt)
			=(r.tenant_id,r.project_id,r.id,1)
		WHERE r.tenant_id=$1 AND ($2='' OR r.agent_id=$2) AND r.ended_at IS NULL
		AND r.deadline_at>first.claimed_at + $3 * interval '1 second'
		ORDER BY r.id FOR UPDATE OF r)
		UPDATE agent_runs r SET deadline_at=LEAST(r.deadline_at,x.cutoff)
		FROM shorter x WHERE r.tenant_id=$1 AND (r.project_id,r.id)=(x.project_id,x.id) AND r.ended_at IS NULL`,
		tenant, agent, seconds)
	return err
}
