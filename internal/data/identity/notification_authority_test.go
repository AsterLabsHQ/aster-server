package identity_test

import (
	"database/sql"
	"errors"
	"net/http"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/data/identity"
)

func TestNotificationPreferenceAuthorityOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openIdentityTestDB(t, ctx)
	const tenant = "pref-tenant"
	seedIdentityTenant(t, ctx, db, tenant)
	member := seedIdentityMember(t, ctx, db, tenant, "member", false)
	missing, err := authz.NewMemberSubject(tenant, "missing")
	mustIdentity(t, err)

	for _, tc := range []struct {
		permission string
		write      bool
	}{
		{"member_notification_preferences.read", false},
		{"member_notification_preferences.update", true},
		{"member_notification.acknowledge", true},
	} {
		t.Run(tc.permission, func(t *testing.T) {
			tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: !tc.write})
			mustIdentity(t, err)
			defer tx.Rollback()
			_, err = identity.AuthorizeMemberNotificationTx(ctx, tx, member, tc.permission)
			mustIdentity(t, err)

			// Probe the directory from another connection without waiting for a lock.
			var id string
			err = db.QueryRowContext(ctx, `SELECT id FROM tenants WHERE id=$1 FOR NO KEY UPDATE SKIP LOCKED`, tenant).Scan(&id)
			if tc.write {
				if !errors.Is(err, sql.ErrNoRows) {
					t.Fatalf("directory write was not excluded: id=%q err=%v", id, err)
				}
			} else {
				mustIdentity(t, err)
			}
			_, err = identity.AuthorizeMemberNotificationTx(ctx, tx, missing, tc.permission)
			requireIdentityError(t, err, http.StatusForbidden, "tenant_membership_required")
		})
	}
}
