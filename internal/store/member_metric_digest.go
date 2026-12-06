package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"ones.local/backend/internal/authz"
)

// RenderMemberNotificationMetricDigestTx reads each chart as the recipient
// within the snapshot that authorized the notification.
func RenderMemberNotificationMetricDigestTx(holidays RegionalHolidayReader) func(context.Context, *sql.Tx, authz.Subject, string, []byte, time.Time, string) (NotificationContent, error) {
	return func(ctx context.Context, tx *sql.Tx, subject authz.Subject, title string, raw []byte, scheduledFor time.Time, baseURL string) (NotificationContent, error) {
		var action AutomationAction
		if err := json.Unmarshal(raw, &action); err != nil {
			return NotificationContent{}, err
		}
		actor := Principal{TenantID: subject.TenantID(), MemberID: subject.MemberID()}
		return renderMemberMetricDigest(ctx, tx, holidays, actor, title, action.Charts, scheduledFor, baseURL)
	}
}
