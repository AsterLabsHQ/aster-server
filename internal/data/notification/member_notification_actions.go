package notification

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/clock"
	notificationbiz "github.com/AsterLabsHQ/aster-server/internal/biz/notification"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

const notificationActionTTL = 5 * time.Minute

const memberNotificationActionCandidatesQuery = `SELECT notification.id,r.project_id,r.id,recipient.role,
	attempt.node_id,attempt.attempt,notification.action_seed
	` + memberNotificationFrom + `
	JOIN record_node_attempts attempt ON (attempt.tenant_id,attempt.project_id,attempt.record_id,attempt.current_node_id,attempt.attempt)=
		(r.tenant_id,r.project_id,r.id,COALESCE(automation.source_node_id,followed.source_node_id,personal.source_node_id),
			COALESCE(automation.source_node_attempt,followed.source_node_attempt,personal.source_node_attempt))
	WHERE notification.id=ANY($3::text[]) AND notification.action_seed IS NOT NULL
		AND recipient.role IN ('admin','editor') AND r.archived_at IS NULL AND r.deleted_at IS NULL
		AND r.terminated_at IS NULL AND r.frozen_at IS NULL
		AND attempt.snapshot->>'state'='active'
		AND (r.flow_key,r.flow_config_revision)=(COALESCE(automation.source_flow_key,followed.source_flow_key,personal.source_flow_key),
			COALESCE(automation.source_flow_config_revision,followed.source_flow_config_revision,personal.source_flow_config_revision))
		AND `

func scanNotificationActionCandidate(row platformdb.RowScanner) (notificationmodel.NodeActionCandidate, error) {
	var item notificationmodel.NodeActionCandidate
	err := row.Scan(&item.NotificationID, &item.ProjectID, &item.RecordID, &item.Role, &item.NodeID, &item.Attempt, &item.Seed)
	return item, err
}

func (s *Service) attachMemberNotificationActions(ctx context.Context, tx *sql.Tx, actor authz.Subject, items []notificationbiz.MemberNotification) error {
	selected := make([]string, 0, len(items))
	byID := make(map[string]*notificationbiz.MemberNotification, len(items))
	for i := range items {
		item := &items[i]
		if item.Content == nil || item.Content.Link == nil {
			continue
		}
		link := item.Content.Link
		if link.NodeID != "" && link.NodeAttempt > 0 && !link.Archived && !link.RecycleBin {
			selected = append(selected, item.ID)
			byID[item.ID] = item
		}
	}
	if len(selected) == 0 {
		return nil
	}
	visibility := memberNotificationVisibilityStart +
		authzsql.RowVisible(authzsql.Table("r"), authzsql.Ref("recipient.member_id"), authzsql.Ref("recipient.role='admin'"), authzsql.NotDeleted) +
		memberNotificationVisibilityDeleted +
		authzsql.RowVisible(authzsql.Table("r"), authzsql.Ref("recipient.member_id"), authzsql.Ref("recipient.role='admin'"), authzsql.Deleted) + `))))`
	rows, err := tx.QueryContext(ctx, memberNotificationActionCandidatesQuery+visibility, actor.TenantID(), actor.MemberID(), selected)
	if err != nil {
		return err
	}
	candidates, err := platformdb.ScanRows(rows, scanNotificationActionCandidate)
	if err != nil {
		return err
	}
	var eligible []notificationmodel.NodeActionCandidate
	for _, candidate := range candidates {
		link := byID[candidate.NotificationID].Content.Link
		if link.ProjectID == candidate.ProjectID && link.WorkItemID == candidate.RecordID &&
			link.NodeID == candidate.NodeID && link.NodeAttempt == candidate.Attempt {
			eligible = append(eligible, candidate)
		}
	}
	if len(eligible) == 0 {
		return nil
	}
	expires := clock.System().Now().Truncate(time.Second).Add(notificationActionTTL)
	actions, err := s.collaborators.Inbox.MintActions(ctx, tx, actor, eligible, expires)
	if err != nil {
		return err
	}
	for id, notifications := range actions {
		if len(notifications) > 0 {
			item := byID[id]
			item.Content.Actions, item.Actionable = notifications, true
		}
	}
	return nil
}

// NotificationActionSeedTx loads a visible receipt's signing seed under the
// project and source locks already held by workitem intent admission.
func NotificationActionSeedTx(ctx context.Context, tx *sql.Tx, subject authz.Subject, notificationID, projectID, recordID string) ([]byte, error) {
	visibility := memberNotificationVisibilityStart +
		authzsql.RowVisible(authzsql.Table("r"), authzsql.Ref("recipient.member_id"), authzsql.Ref("recipient.role='admin'"), authzsql.NotDeleted) +
		memberNotificationVisibilityDeleted +
		authzsql.RowVisible(authzsql.Table("r"), authzsql.Ref("recipient.member_id"), authzsql.Ref("recipient.role='admin'"), authzsql.Deleted) + `))))`
	var seed []byte
	err := tx.QueryRowContext(ctx, `SELECT notification.action_seed`+memberNotificationFrom+
		` WHERE `+visibility+` AND notification.id=$3
			AND (r.project_id,r.id)=($4,$5) AND notification.action_seed IS NOT NULL
			FOR SHARE OF notification`, subject.TenantID(), subject.MemberID(), notificationID, projectID, recordID).Scan(&seed)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, memberNotificationMissing()
	}
	return seed, err
}

// CheckNotificationActionCandidateTx rechecks the visible, active candidate's
// coordinates before a new workitem intent is queued.
func CheckNotificationActionCandidateTx(ctx context.Context, tx *sql.Tx, subject authz.Subject,
	notificationID, projectID, recordID, nodeID string, attempt int,
) error {
	visibility := memberNotificationVisibilityStart +
		authzsql.RowVisible(authzsql.Table("r"), authzsql.Ref("recipient.member_id"), authzsql.Ref("recipient.role='admin'"), authzsql.NotDeleted) +
		memberNotificationVisibilityDeleted +
		authzsql.RowVisible(authzsql.Table("r"), authzsql.Ref("recipient.member_id"), authzsql.Ref("recipient.role='admin'"), authzsql.Deleted) + `))))`
	candidate, err := scanNotificationActionCandidate(tx.QueryRowContext(ctx, memberNotificationActionCandidatesQuery+visibility,
		subject.TenantID(), subject.MemberID(), []string{notificationID}))
	if errors.Is(err, sql.ErrNoRows) {
		return memberNotificationMissing()
	}
	if err != nil {
		return err
	}
	if candidate.ProjectID != projectID || candidate.RecordID != recordID || candidate.NodeID != nodeID || candidate.Attempt != attempt {
		return memberNotificationMissing()
	}
	return nil
}
