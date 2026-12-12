package agent

import (
	"context"
	"database/sql"
	"errors"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/authzread"
	"ones.local/backend/internal/authzsql"
	"ones.local/backend/internal/platform/errs"
	"ones.local/backend/internal/workitemkit"
)

func triggerDenied() error {
	return errs.Forbidden("trigger_denied", "当前无法向该智能体发起执行")
}

// Only explicit policy outcomes can become a rejected automatic run. SQL,
// decoding and other unexpected failures must abort the originating command.
func rejected(err error) bool {
	e, ok := errs.As(err)
	if !ok {
		return false
	}
	switch e.Code {
	case "trigger_denied", "agent_run_not_found", "agent_not_found", "project_not_found",
		"agent_token_read_only", "agent_runtime_unavailable", "agent_config_unavailable", "config_digest_mismatch":
		return true
	}
	return false
}

func (t runTarget) lockMembers(ctx context.Context, tx *sql.Tx, ids []string) error {
	if _, err := tx.ExecContext(ctx, `SELECT id FROM tenants WHERE id=$1 FOR SHARE`, t.tenant); err != nil {
		return err
	}
	return authzread.ShareMemberIdentities(ctx, tx, t.tenant, ids...)
}

// Pin the same audience groups as a work-item write, then reevaluate both
// views. In an event transaction the record includes the just-written changes.
func (t runTarget) lockRecord(ctx context.Context, tx *sql.Tx, user authz.Subject, role string) error {
	var found string
	err := tx.QueryRowContext(ctx, `SELECT r.id FROM records r
		WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3) AND `+
		authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(4), authzsql.Param(5), authzsql.Active)+` FOR SHARE OF r`,
		t.tenant, t.project, t.record, user.MemberID(), role == "admin").Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return runNotFound()
	}
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `SELECT g.id FROM tenant_permission_groups g
		JOIN records r ON r.tenant_id=g.tenant_id
		JOIN entity_types kind ON (kind.tenant_id,kind.project_id,kind.id)=(r.tenant_id,r.project_id,r.type_id)
		WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3)
		AND g.id=ANY(kind.read_group_ids || `+authzsql.RecordAudienceGroupIDsSQL+`)
		ORDER BY g.id FOR SHARE OF g`, t.tenant, t.project, t.record)
	return err
}

type runPin struct {
	version    int64
	runtimeID  string
	digest     []byte
	maxSeconds int
}

// An unavailable binding is still an identifiable target of an automatic
// request. A member without a published configuration is not a candidate.
func (t runTarget) pin(ctx context.Context, tx *sql.Tx, agentID string) (runPin, error) {
	var pin runPin
	err := tx.QueryRowContext(ctx, `SELECT c.version,c.runtime_id,c.digest,LEAST(l.max_seconds,a.max_seconds)
		FROM agent_limits l JOIN agents a ON l.tenant_id=a.tenant_id
		JOIN agent_configs c ON (c.tenant_id,c.agent_id,c.version)=(a.tenant_id,a.agent_id,a.current_version)
		WHERE a.tenant_id=$1 AND a.agent_id=$2 FOR SHARE OF l,a`, t.tenant, agentID).
		Scan(&pin.version, &pin.runtimeID, &pin.digest, &pin.maxSeconds)
	return pin, err
}

func (t runTarget) authorizeInitiator(ctx context.Context, tx *sql.Tx, user authz.Subject, manual bool) error {
	if manual {
		if _, err := authz.NewProjectContext(tx, user, t.tenant, t.project, "agent_run.start"); err != nil {
			return err
		}
	}
	// Take the write locks before the Run. Two simultaneous tool calls
	// must never both hold shared locks and wait to upgrade them.
	var role string
	var err error
	if workitemkit.IsToolWrite(ctx) {
		_, role, err = authzread.ProjectRoleAccess(ctx, tx, user, t.project, true)
		if err == nil {
			_, err = tx.ExecContext(ctx, `SELECT id FROM records
				WHERE (tenant_id,project_id,id)=($1,$2,$3) FOR NO KEY UPDATE`, t.tenant, t.project, t.record)
		}
	} else {
		_, role, err = authzread.ShareProjectRoleAccess(ctx, tx, user, t.project)
	}
	if errs.HasCode(err, "project_not_found") {
		return runNotFound()
	}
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
	// Automatic delegations also originate in a write (assignment or
	// comment). A later downgrade to viewer must stop execution.
	if role != "editor" && role != "admin" {
		return triggerDenied()
	}
	return nil
}

func (t runTarget) authorizeParticipant(ctx context.Context, tx *sql.Tx, r Run) error {
	participant, err := authz.NewMemberSubject(t.tenant, r.AgentID)
	if err != nil {
		return err
	}
	_, role, err := authzread.ShareProjectParticipantRoleAccess(ctx, tx, participant, t.project)
	if err != nil {
		return err
	}
	visible, err := t.visible(ctx, tx, participant, role, authzsql.Active)
	if err != nil {
		return err
	}
	if !visible {
		return triggerDenied()
	}
	if r.Mode == "execute" {
		var sole bool
		err = tx.QueryRowContext(ctx, `SELECT count(*)=1 AND bool_and(member_id=$4)
			FROM record_assignees WHERE (tenant_id,project_id,record_id)=($1,$2,$3)`,
			t.tenant, t.project, t.record, r.AgentID).Scan(&sole)
		if err != nil {
			return err
		}
		if !sole {
			return triggerDenied()
		}
	}
	return nil
}

func (t runTarget) authorizeAgent(ctx context.Context, tx *sql.Tx, r Run, pin runPin) error {
	if err := t.authorizeParticipant(ctx, tx, r); err != nil {
		return err
	}
	current, err := scanAgent(tx.QueryRowContext(ctx, currentAgentSelect+` AND a.agent_id=$2`, t.tenant, r.AgentID))
	if err != nil {
		return err
	}
	if !current.Enabled || current.Version != pin.version || current.RuntimeID != pin.runtimeID {
		return triggerDenied()
	}
	return lockActiveRuntime(ctx, tx, t.tenant, pin.runtimeID)
}
