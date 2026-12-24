package notification

import (
	"context"
	"database/sql"

	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
)

// The caller holds the Run lock and has already written the activity. Resolve
// the recipient from that Run. Only the coordinates enter the inbox, never
// instructions, questions, answers, errors or model output.
func notifyAgentRunTx(ctx context.Context, tx *sql.Tx, tenant, project, runID string, seq int64, status string) error {
	var kind string
	switch status {
	case "waiting_input":
		kind = notificationmodel.AgentQuestionKind
	case "completed":
		kind = notificationmodel.AgentCompletedKind
	case "failed":
		kind = notificationmodel.AgentFailedKind
	default:
		return nil
	}
	id, err := platformid.NewString()
	if err != nil {
		return err
	}
	statement := `WITH inserted AS (
		INSERT INTO member_notifications (tenant_id,id,recipient_member_id,kind,created_at,latest_at)
		SELECT a.tenant_id,$5,a.triggered_by,$6,statement_timestamp(),statement_timestamp()
		FROM agent_runs a
		JOIN agent_run_activities activity ON (activity.tenant_id,activity.project_id,activity.run_id,activity.seq)
			=(a.tenant_id,a.project_id,a.id,$4)
		JOIN records item ON (item.tenant_id,item.project_id,item.id)=(a.tenant_id,a.project_id,a.record_id)
		JOIN project_members recipient ON (recipient.tenant_id,recipient.project_id,recipient.member_id)
			=(a.tenant_id,a.project_id,a.triggered_by)
		JOIN tenant_members m ON (m.tenant_id,m.id)=(a.tenant_id,a.triggered_by)
		JOIN users u ON u.id=m.user_id
		LEFT JOIN member_notification_preferences pref
			ON (pref.tenant_id,pref.member_id)=(a.tenant_id,a.triggered_by)
		WHERE (a.tenant_id,a.project_id,a.id)=($1,$2,$3) AND a.status=$7
			AND ((a.status='waiting_input' AND activity.kind='question' AND activity.seq=a.last_seq-1)
				OR (activity.kind='state' AND activity.payload->>'status'=a.status AND activity.seq=a.last_seq))
			AND m.kind='human' AND m.status='active' AND u.status='active'
			AND project_scope_is_active(a.tenant_id,a.project_id)
			AND NOT ($6=ANY(COALESCE(pref.muted_kinds,'{}'::text[])))
			AND ($6='` + notificationmodel.AgentQuestionKind + `' OR NOT (a.project_id=ANY(COALESCE(pref.muted_project_ids,'{}'::text[]))))
			AND ` + authzsql.RowVisible(authzsql.Table("item"), authzsql.Ref("recipient.member_id"), authzsql.Ref("recipient.role='admin'"), authzsql.NotDeleted) + `
			AND NOT EXISTS (SELECT FROM member_agent_notifications prior
				WHERE (prior.tenant_id,prior.project_id,prior.run_id,prior.activity_seq)=($1,$2,$3,$4))
		RETURNING tenant_id,id,recipient_member_id,kind
	)
	INSERT INTO member_agent_notifications (tenant_id,notification_id,recipient_member_id,kind,project_id,run_id,activity_seq)
	SELECT tenant_id,id,recipient_member_id,kind,$2,$3,$4 FROM inserted`
	_, err = tx.ExecContext(ctx, statement, tenant, project, runID, seq, id, kind, status)
	return err
}
