package identity

import (
	"context"
	"database/sql"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
)

// AuthorizeMemberNotificationTx checks current membership and serializes
// acknowledgment against directory changes in the notification transaction.
func AuthorizeMemberNotificationTx(ctx context.Context, tx *sql.Tx, subject authz.Subject, permissionID string) (authz.Context[sql.Tx], error) {
	if subject.Kind() != authz.Member {
		return authz.Context[sql.Tx]{}, applicationOperationForbidden()
	}
	if permissionID == "member_notification.acknowledge" {
		if err := lockTenantDirectory(ctx, tx, subject.TenantID(), false); err != nil {
			return authz.Context[sql.Tx]{}, err
		}
	}
	if err := requireTenantMember(ctx, tx, subject); err != nil {
		return authz.Context[sql.Tx]{}, err
	}
	return authz.NewTenantContext(tx, subject, subject.TenantID(), permissionID)
}
