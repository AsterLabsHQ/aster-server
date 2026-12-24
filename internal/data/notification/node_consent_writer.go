package notification

import (
	"context"
	"database/sql"
	"slices"

	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
)

const nodeConsentRevokedTitle = "你的会签确认已失效"

// NotifyNodeConsentRevokedTx writes personal notices in the transaction that
// revoked the consent. A notice has no link back to the originating work item.
func NotifyNodeConsentRevokedTx(ctx context.Context, tx *sql.Tx, tenantID string, members []string) error {
	if len(members) == 0 {
		return nil
	}
	recipients := slices.Clone(members)
	slices.Sort(recipients)
	recipients = slices.Compact(recipients)
	ids := make([]string, len(recipients))
	for i := range ids {
		id, err := platformid.NewString()
		if err != nil {
			return err
		}
		ids[i] = id
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO member_notifications (tenant_id, id, recipient_member_id, kind, created_at, latest_at)
		SELECT member.tenant_id, delivery.id, member.id, $2, statement_timestamp(), statement_timestamp()
		FROM unnest($3::text[], $4::text[]) delivery(member_id, id)
		JOIN tenant_members member ON (member.tenant_id, member.id) = ($1, delivery.member_id)
		LEFT JOIN member_notification_preferences pref
			ON (pref.tenant_id, pref.member_id) = (member.tenant_id, member.id)
		WHERE NOT ($2 = ANY(COALESCE(pref.muted_kinds, '{}'::text[])))`,
		tenantID, notificationmodel.NodeConsentRevokedKind, recipients, ids)
	return err
}
