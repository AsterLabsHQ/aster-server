package agent

import (
	"context"
	"database/sql"
	"errors"
	"strconv"

	"ones.local/backend/internal/kernel/authz"
	platformdb "ones.local/backend/internal/platform/db"
)

// WorkItemEvent is the private, transaction-local projection of a work-item
// change. The producer supplies additions only for direct human commands.
// No comment text, record fields or customer event payload enter this boundary.
type WorkItemEvent struct {
	TenantID, ProjectID, RecordID, EventID string
	Kind, TriggeredBy, CommentID           string
	CommentRevision                        int64
	Added, Removed                         []string
	Deleted                                bool
}

// ApplyWorkItemEventTx runs after the work-item write, before commit. Source
// withdrawals remain effective even if there is no eligible human initiator.
func (s *Service) ApplyWorkItemEventTx(ctx context.Context, tx *sql.Tx, e WorkItemEvent) error {
	t := runTarget{e.TenantID, e.ProjectID, e.RecordID}
	// Check new candidates before locking runs for withdrawal. An assignment
	// can replace one agent with another in a single event.
	if len(e.Added) > 0 && e.TriggeredBy != "" && !e.Deleted {
		if err := s.enqueue(ctx, tx, t, e); err != nil {
			return err
		}
	}
	if len(e.Removed) > 0 || e.Deleted || e.Kind == "assignment" {
		return s.withdraw(ctx, tx, t, e)
	}
	return nil
}

func (s *Service) enqueue(ctx context.Context, tx *sql.Tx, t runTarget, e WorkItemEvent) error {
	// Keep ordinary assignments cheap and do not require a default agent.
	rows, err := tx.QueryContext(ctx, `SELECT agent_id FROM agents WHERE tenant_id=$1
		AND agent_id=ANY($2::text[]) ORDER BY agent_id COLLATE "C"`, t.tenant, e.Added)
	if err != nil {
		return err
	}
	ids, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	})
	if err != nil || len(ids) == 0 {
		return err
	}
	if err = t.lockMembers(ctx, tx, append(ids, e.TriggeredBy)); err != nil {
		return err
	}
	var kind string
	if err = tx.QueryRowContext(ctx, `SELECT kind FROM tenant_members WHERE tenant_id=$1 AND id=$2`,
		t.tenant, e.TriggeredBy).Scan(&kind); err != nil {
		return err
	}
	if kind != "human" {
		return nil
	}
	user, err := authz.NewMemberSubject(t.tenant, e.TriggeredBy)
	if err != nil {
		return err
	}
	actorErr := t.authorizeInitiator(ctx, tx, user, false)
	if actorErr != nil && !rejected(actorErr) {
		return actorErr
	}

	for _, id := range ids {
		r := Run{ProjectID: t.project, RecordID: t.record, AgentID: id, TriggeredBy: e.TriggeredBy,
			TriggerKind: e.Kind, SourceEventID: e.EventID, Mode: "execute", Status: "queued"}
		var present bool
		key := sourceKey(e.EventID)
		switch e.Kind {
		case "assignment":
			err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM record_assignees
				WHERE (tenant_id,project_id,record_id,member_id)=($1,$2,$3,$4))`,
				t.tenant, t.project, t.record, id).Scan(&present)
		case "mention":
			r.Mode, r.SourceCommentID, r.CommentRevision = "consult", e.CommentID, e.CommentRevision
			key = sourceKey(t.record, e.CommentID, strconv.FormatInt(e.CommentRevision, 10))
			err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM record_comments c
				JOIN record_comment_mentions m ON (m.tenant_id,m.project_id,m.record_id,m.comment_id)
					=(c.tenant_id,c.project_id,c.record_id,c.id)
				WHERE (c.tenant_id,c.project_id,c.record_id,c.id)=($1,$2,$3,$4) AND c.revision=$5
				AND c.deleted_at IS NULL AND m.member_id=$6 AND m.removed_at IS NULL)`,
				t.tenant, t.project, t.record, e.CommentID, e.CommentRevision, id).Scan(&present)
		default:
			return errors.New("unsupported agent trigger")
		}
		if err != nil {
			return err
		}
		if !present {
			continue
		}
		pin, err := t.pin(ctx, tx, id)
		if err != nil {
			return err
		}
		decision := actorErr
		if decision == nil {
			decision = t.authorizeAgent(ctx, tx, r, pin)
		}
		if decision != nil {
			if !rejected(decision) {
				return decision
			}
			r.Status, r.Reason = "failed", "trigger_denied"
		}
		inserted, err := t.insertRun(ctx, tx, r, pin, key, nil)
		if err == nil && inserted.Status == "failed" {
			err = s.notifyRunTx(ctx, tx, t.tenant, inserted)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// Recheck the final source so an old event cannot cancel a later assignment
// or a re-added mention. A manual consult does not depend on an assignment.
func (s *Service) withdraw(ctx context.Context, tx *sql.Tx, t runTarget, e WorkItemEvent) error {
	var rows *sql.Rows
	var err error
	switch e.Kind {
	case "assignment":
		rows, err = tx.QueryContext(ctx, `SELECT id,status,revision,attempt FROM agent_runs a
			WHERE (tenant_id,project_id,record_id)=($1,$2,$3) AND ended_at IS NULL AND mode='execute'
			AND NOT (SELECT count(*)=1 AND COALESCE(bool_and(s.member_id=a.agent_id),false)
				FROM record_assignees s WHERE (s.tenant_id,s.project_id,s.record_id)=($1,$2,$3))
			ORDER BY id FOR UPDATE OF a`, t.tenant, t.project, t.record)
	case "mention":
		rows, err = tx.QueryContext(ctx, `SELECT id,status,revision,attempt FROM agent_runs a
			WHERE (tenant_id,project_id,record_id,comment_id)=($1,$2,$3,$4)
			AND ended_at IS NULL AND trigger_kind='mention' AND comment_revision<=$5
			AND ($6 OR (agent_id=ANY($7::text[]) AND NOT EXISTS (
				SELECT 1 FROM record_comment_mentions m
				WHERE (m.tenant_id,m.project_id,m.record_id,m.comment_id)=($1,$2,$3,$4)
				AND m.member_id=a.agent_id AND m.removed_at IS NULL)))
			ORDER BY id FOR UPDATE OF a`, t.tenant, t.project, t.record, e.CommentID, e.CommentRevision, e.Deleted, e.Removed)
	default:
		return errors.New("unsupported agent withdrawal")
	}
	if err != nil {
		return err
	}
	runs, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (Run, error) {
		r := Run{ProjectID: t.project}
		err := row.Scan(&r.ID, &r.Status, &r.Revision, &r.Attempt)
		return r, err
	})
	if err != nil {
		return err
	}
	for _, r := range runs {
		if _, err = s.transitionTx(ctx, tx, t.tenant, r, "cancelled", "source_removed"); err != nil {
			return err
		}
	}
	return nil
}
