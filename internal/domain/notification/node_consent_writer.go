package notification

import (
	"context"
	"database/sql"
	"slices"

	"ones.local/backend/internal/contracts/notificationcontract"
	platformid "ones.local/backend/internal/platform/id"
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
		JOIN tenant_members member ON (member.tenant_id, member.id) = ($1, delivery.member_id)`,
		tenantID, notificationcontract.NodeConsentRevokedKind, recipients, ids)
	return err
}
