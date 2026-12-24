package agent

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	agentbiz "github.com/AsterLabsHQ/aster-server/internal/biz/agent"
	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzread"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

// Select only the triggerer's own instruction. Configuration contents,
// credentials, source fingerprints and raw activity payloads are private.
const runSelect = `SELECT id,project_id,record_id,agent_id,triggered_by,trigger_kind,
	COALESCE(source_event_id,''),COALESCE(comment_id::text,''),COALESCE(comment_revision,0),
	config_version,mode,CASE WHEN triggered_by=$3 THEN COALESCE(instruction,'') ELSE '' END,
	status,COALESCE(reason,''),revision,last_seq,attempt,created_at,ended_at
	FROM agent_runs WHERE tenant_id=$1 AND project_id=$2`

func scanRun(row platformdb.RowScanner) (agentbiz.Run, error) {
	var r agentbiz.Run
	err := row.Scan(&r.ID, &r.ProjectID, &r.RecordID, &r.AgentID, &r.TriggeredBy, &r.TriggerKind,
		&r.SourceEventID, &r.SourceCommentID, &r.CommentRevision, &r.ConfigVersion, &r.Mode, &r.Instruction,
		&r.Status, &r.Reason, &r.Revision, &r.LastSeq, &r.Attempt, &r.CreatedAt, &r.EndedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return agentbiz.Run{}, runNotFound()
	}
	return r, err
}

func (t runTarget) visible(ctx context.Context, tx *sql.Tx, viewer authz.Subject, role string, lifecycle authzsql.Lifecycle) (bool, error) {
	if _, err := authz.NewProjectContext(tx, viewer, t.tenant, t.project, "work_item.read"); err != nil {
		return false, err
	}
	var visible bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM records r
		WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3) AND `+
		authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(4), authzsql.Param(5), lifecycle)+`)`,
		t.tenant, t.project, t.record, viewer.MemberID(), role == "admin").Scan(&visible)
	return visible, err
}

func humanMember(ctx context.Context, tx *sql.Tx, tenantID, memberID string) (bool, error) {
	var human bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM tenant_members m
		JOIN users u ON u.id=m.user_id WHERE m.tenant_id=$1 AND m.id=$2
		AND m.kind='human' AND m.status='active' AND u.status='active')`, tenantID, memberID).Scan(&human)
	return human, err
}

// runDescriber adds what one viewer needs to act on the runs of a work item.
type runDescriber func([]agentbiz.Run) error

// The parent record and its runs are read from the same repeatable-read snapshot.
func (s *Service) readRuns(ctx context.Context, viewer authz.Subject, projectID, recordID, runID string, read func(tx *sql.Tx, run agentbiz.Run, describe runDescriber) error) error {
	if viewer.Kind() != authz.Member || !validate.ConfigIdentifier(projectID) ||
		(runID != "" && !platformid.IsValidUUIDv7(runID)) || (runID == "" && !platformid.IsValidUUIDv7(recordID)) {
		return runNotFound()
	}
	tenantID, memberID := viewer.TenantID(), viewer.MemberID()
	return s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		if _, err := authz.NewProjectContext(tx, viewer, tenantID, projectID, "agent_run.read"); err != nil {
			return err
		}
		human, err := humanMember(ctx, tx, tenantID, memberID)
		if err != nil {
			return err
		}
		if !human {
			return errs.Forbidden("human_member_required", "仅人类项目成员可查询执行记录")
		}
		_, role, err := authzread.ProjectRoleAccess(ctx, tx, viewer, projectID, false)
		if err != nil {
			return err
		}
		var run agentbiz.Run
		if runID != "" {
			run, err = scanRun(tx.QueryRowContext(ctx, runSelect+` AND id=$4`, tenantID, projectID, memberID, runID))
			if err != nil {
				return err
			}
			recordID = run.RecordID
		}
		target := runTarget{tenantID, projectID, recordID}
		visible, err := target.visible(ctx, tx, viewer, role, authzsql.NotDeleted)
		if err != nil {
			return err
		}
		if !visible {
			return runNotFound()
		}
		return read(tx, run, func(runs []agentbiz.Run) error {
			changeable, err := target.visible(ctx, tx, viewer, role, authzsql.Active)
			if err != nil {
				return err
			}
			return describeRuns(ctx, tx, viewer, projectID, role == "admin", changeable, runs)
		})
	})
}

func (s *Service) Run(ctx context.Context, viewer authz.Subject, projectID, runID string) (agentbiz.Run, error) {
	var result agentbiz.Run
	err := s.readRuns(ctx, viewer, projectID, "", runID, func(_ *sql.Tx, r agentbiz.Run, describe runDescriber) error {
		runs := []agentbiz.Run{r}
		if err := describe(runs); err != nil {
			return err
		}
		result = runs[0]
		return nil
	})
	return result, err
}

func invalidPage() error {
	return errs.Invalid("invalid_run_query", "执行记录查询参数无效")
}

func (s *Service) ListRuns(ctx context.Context, viewer authz.Subject, projectID string, f agentbiz.RunFilter) (agentbiz.RunPage, error) {
	if f.Limit == 0 {
		f.Limit = 50
	}
	if f.Limit < 1 || f.Limit > 200 || (f.Status != "" && !agentbiz.ValidRunStatus(f.Status)) ||
		(f.AgentID != "" && !validate.ConfigIdentifier(f.AgentID)) ||
		(f.TriggeredBy != "" && !validate.ConfigIdentifier(f.TriggeredBy)) ||
		(f.SourceCommentID != "" && !workitemmodel.ValidRecordCommentID(f.SourceCommentID)) ||
		(f.Cursor != "" && !platformid.IsValidUUIDv7(f.Cursor)) {
		return agentbiz.RunPage{}, invalidPage()
	}
	var page agentbiz.RunPage
	err := s.readRuns(ctx, viewer, projectID, f.RecordID, "", func(tx *sql.Tx, _ agentbiz.Run, describe runDescriber) error {
		rows, err := tx.QueryContext(ctx, runSelect+` AND record_id=$4 AND ($5='' OR agent_id=$5)
			AND ($6='' OR comment_id=NULLIF($6,'')::uuid) AND ($7='' OR triggered_by=$7)
			AND ($8='' OR status=$8) AND ($9='' OR id < NULLIF($9,'')::uuid)
			ORDER BY id DESC LIMIT $10`, viewer.TenantID(), projectID, viewer.MemberID(), f.RecordID,
			f.AgentID, f.SourceCommentID, f.TriggeredBy, f.Status, f.Cursor, f.Limit+1)
		if err != nil {
			return err
		}
		items, err := platformdb.ScanRows(rows, scanRun)
		if err != nil {
			return err
		}
		if len(items) > f.Limit {
			items = items[:f.Limit]
			page.NextCursor = items[len(items)-1].ID
		}
		page.Items = items
		return describe(items)
	})
	return page, err
}

func (s *Service) Activities(ctx context.Context, viewer authz.Subject, projectID, runID string, after int64, limit int) (agentbiz.ActivityPage, error) {
	if limit == 0 {
		limit = 50
	}
	if after < 0 || limit < 1 || limit > 200 {
		return agentbiz.ActivityPage{}, invalidPage()
	}
	var page agentbiz.ActivityPage
	err := s.readRuns(ctx, viewer, projectID, "", runID, func(tx *sql.Tx, run agentbiz.Run, _ runDescriber) error {
		rows, err := tx.QueryContext(ctx, `SELECT seq,attempt,kind,origin,
			CASE WHEN kind='state' THEN payload->>'status' ELSE '' END,
			CASE WHEN kind='state' THEN COALESCE(payload->>'reason','') ELSE '' END,created_at,
			CASE WHEN $6 THEN COALESCE(payload->>'summary','') ELSE '' END,
			CASE WHEN $6 THEN COALESCE(payload->>'question','') ELSE '' END,
			CASE WHEN $6 THEN COALESCE(payload->>'answer','') ELSE '' END,
			CASE WHEN kind='question' THEN seq WHEN kind='answer' THEN (payload->>'questionSeq')::bigint ELSE 0 END,
			CASE WHEN $6 THEN payload->'steps' END
			FROM agent_run_activities WHERE tenant_id=$1 AND project_id=$2 AND run_id=$3 AND seq>$4
			ORDER BY seq LIMIT $5`, viewer.TenantID(), projectID, runID, after, limit+1, run.TriggeredBy == viewer.MemberID())
		if err != nil {
			return err
		}
		items, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (agentbiz.Activity, error) {
			var a agentbiz.Activity
			var steps []byte
			err := row.Scan(&a.Seq, &a.Attempt, &a.Kind, &a.Origin, &a.Status, &a.Reason, &a.CreatedAt, &a.Summary, &a.Question, &a.Answer, &a.QuestionSeq, &steps)
			if err == nil && len(steps) != 0 {
				err = json.Unmarshal(steps, &a.Steps)
			}
			return a, err
		})
		if err != nil {
			return err
		}
		if len(items) > limit {
			items = items[:limit]
			page.NextCursor = items[len(items)-1].Seq
		}
		page.Items = items
		return nil
	})
	return page, err
}
