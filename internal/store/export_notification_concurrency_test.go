package store

import (
	"context"
	"database/sql"
	"time"
)

// Test the production writer after only a shared project lock has been acquired.
func WriteFollowerNotificationForConcurrencyTest(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, commentID, eventID string,
	occurredAt time.Time, recipients []string,
) error {
	return writeFollowerNotifications(ctx, tx, eventEnvelope{
		TenantID: tenantID, ProjectID: projectID, EventID: eventID, Type: recordCommentCreatedEvent, OccurredAt: occurredAt,
	}, followerNotificationSource{recordID: recordID, commentID: commentID}, recipients)
}

var LockMemberNotificationRecipientsForTest = lockMemberNotificationRecipients
