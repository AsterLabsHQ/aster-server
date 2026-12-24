package agent

import (
	"context"
	"database/sql"
	"encoding/json"

	agentbiz "github.com/AsterLabsHQ/aster-server/internal/biz/agent"
	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

// describeRuns adds the start, the plan, the open question and the actions of
// the viewer to runs of one work item. role is the viewer's role in the project,
// and changeable tells whether the work item is still active.
func describeRuns(ctx context.Context, tx *sql.Tx, viewer authz.Subject, projectID, role string, changeable bool, runs []agentbiz.Run) error {
	if len(runs) == 0 {
		return nil
	}
	ids, byID := make([]string, len(runs)), make(map[string]*agentbiz.Run, len(runs))
	for i := range runs {
		ids[i], byID[runs[i].ID] = runs[i].ID, &runs[i]
	}
	rows, err := tx.QueryContext(ctx, `SELECT r.id,attempts.started_at,COALESCE(attempts.unstopped,false),
		asked.seq,COALESCE(asked.payload->>'question',''),plan.attempt,plan.created_at,plan.payload->'steps'
		FROM agent_runs r
		CROSS JOIN LATERAL (SELECT min(a.started_at) AS started_at,
				bool_or(a.started_at IS NOT NULL AND a.stopped_at IS NULL) AS unstopped
			FROM agent_attempts a WHERE (a.tenant_id,a.project_id,a.run_id)=(r.tenant_id,r.project_id,r.id)) attempts
		LEFT JOIN agent_questions q ON (q.tenant_id,q.project_id,q.run_id)=(r.tenant_id,r.project_id,r.id)
			AND q.answer_seq IS NULL AND r.ended_at IS NULL
		LEFT JOIN agent_run_activities asked ON (asked.tenant_id,asked.project_id,asked.run_id,asked.seq)
			=(q.tenant_id,q.project_id,q.run_id,q.question_seq)
		LEFT JOIN agent_run_activities plan ON (plan.tenant_id,plan.project_id,plan.run_id,plan.seq)
			=(r.tenant_id,r.project_id,r.id,r.plan_seq)
		WHERE r.tenant_id=$1 AND r.project_id=$2 AND r.id=ANY($3::uuid[])`, viewer.TenantID(), projectID, ids)
	if err != nil {
		return err
	}
	_, err = platformdb.ScanRows(rows, func(row platformdb.RowScanner) (struct{}, error) {
		var id, question string
		var unstopped bool
		var questionSeq, attempt sql.NullInt64
		var started, planned sql.NullTime
		var steps []byte
		if err := row.Scan(&id, &started, &unstopped, &questionSeq, &question, &attempt, &planned, &steps); err != nil {
			return struct{}{}, err
		}
		run := byID[id]
		owner := run.TriggeredBy == viewer.MemberID()
		if started.Valid {
			run.StartedAt = &started.Time
		}
		if questionSeq.Valid {
			run.PendingQuestion = &agentbiz.PendingQuestion{Seq: questionSeq.Int64}
			if owner {
				run.PendingQuestion.Question = question
			}
		}
		if len(steps) != 0 {
			plan := agentbiz.RunPlan{Attempt: int(attempt.Int64), UpdatedAt: planned.Time}
			if err := json.Unmarshal(steps, &plan.Steps); err != nil {
				return struct{}{}, err
			}
			plan.Summarize()
			if !owner {
				plan.Steps = nil
			}
			run.Plan = &plan
		}
		run.Actions = []string{}
		if changeable {
			run.Actions = run.AllowedActions(agentbiz.RunControl{
				Owner: owner, Admin: role == "admin", Editor: role == "admin" || role == "editor", Unstopped: unstopped})
		}
		return struct{}{}, nil
	})
	return err
}
