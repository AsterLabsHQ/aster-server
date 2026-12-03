package store

import (
	"context"
	"database/sql"
)

// NodeSubmissionProjectionForTest exercises the deferred form of both issuers
// without switching either official route away from its synchronous command.
func NodeSubmissionProjectionForTest(ctx context.Context, db *sql.DB, actor Principal, projectID, recordID string,
	notification MemberNotification,
) (RecordNodeFlow, MemberNotification, error) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return RecordNodeFlow{}, MemberNotification{}, err
	}
	defer tx.Rollback()
	access, _, err := authorizeRecordResourceRead(ctx, tx, actor, projectID, "node_attempt.read")
	if err != nil {
		return RecordNodeFlow{}, MemberNotification{}, err
	}
	if err := access.requireVisible(ctx, recordID); err != nil {
		return RecordNodeFlow{}, MemberNotification{}, err
	}
	flow, err := loadNotificationActionFlow(ctx, access, recordID)
	if err != nil {
		return RecordNodeFlow{}, MemberNotification{}, err
	}
	items := []MemberNotification{notification}
	if notification.Content != nil {
		content := *notification.Content
		content.Actions = nil
		items[0].Content, items[0].Actionable = &content, false
	}
	if err := attachMemberNotificationActions(ctx, tx, actor, items); err != nil {
		return RecordNodeFlow{}, MemberNotification{}, err
	}
	return flow, items[0], tx.Commit()
}

func AdmitRecordNodeSubmissionForTest(ctx context.Context, db *sql.DB, actor Principal, projectID, recordID, nodeID string,
	input RecordNodeActionInput, batch bool,
) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	access, _, err := loadNodeActionMemberAccess(ctx, tx, actor, projectID)
	if err != nil {
		return err
	}
	_, err = access.admitRecordNodeAction(ctx, recordID, nodeID, input, batch)
	return err
}
