package store

import (
	"context"
	"database/sql"

	"ones.local/backend/internal/testworld/notificationfixture"
	"ones.local/backend/internal/testworld/workitemfixture"
	"ones.local/backend/internal/workitemkit"
)

// NodeSubmissionProjectionForTest pairs the deferred work-item projection with the
// notification already read through the inbox's production action issuer.
func NodeSubmissionProjectionForTest(ctx context.Context, db *sql.DB, actor Principal, projectID, recordID string,
	notification notificationfixture.MemberNotification,
) (RecordNodeFlow, notificationfixture.MemberNotification, error) {
	ctx = workitemkit.WithWriter(ctx, workitemkit.Writer{RecordPipeline: workitemfixture.New(db).Pipeline()})
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return RecordNodeFlow{}, notificationfixture.MemberNotification{}, err
	}
	defer tx.Rollback()
	access, _, err := authorizeRecordResourceRead(ctx, tx, actor, projectID, "node_attempt.read")
	if err != nil {
		return RecordNodeFlow{}, notificationfixture.MemberNotification{}, err
	}
	if err := access.requireVisible(ctx, recordID); err != nil {
		return RecordNodeFlow{}, notificationfixture.MemberNotification{}, err
	}
	flow, err := loadNotificationActionFlow(ctx, access, recordID)
	if err != nil {
		return RecordNodeFlow{}, notificationfixture.MemberNotification{}, err
	}
	return flow, notification, tx.Commit()
}

func AdmitRecordNodeSubmissionForTest(ctx context.Context, db *sql.DB, actor Principal, projectID, recordID, nodeID string,
	input RecordNodeActionInput, batch bool,
) error {
	svc := workitemfixture.New(db)
	return mapWorkItemTestError(workitemfixture.NewNativeNodeFixture(svc).AdmitRecordNodeSubmission(ctx, WorkItemActorForTest(actor), projectID, recordID, nodeID, input, batch))
}
