package store_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"ones.local/backend/internal/store"
)

func TestCurrentTenantProfileOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	must(t, store.BootstrapLocal(ctx, db))
	local, err := store.LocalBootstrapPrincipal(ctx, db)
	must(t, err)
	profile, err := repo.TenantProfile(ctx, local)
	must(t, err)
	id, err := uuid.Parse(profile.ID)
	must(t, err)
	if id.Version() != 7 || profile.ID != local.TenantID || profile.Name == "" || profile.Slug != "ones-local" ||
		profile.CreatedAt == nil || profile.UpdatedAt == nil || !profile.CreatedAt.Equal(*profile.UpdatedAt) ||
		profile.CreatedAt.Location() != time.UTC || profile.UpdatedAt.Location() != time.UTC {
		t.Fatalf("incorrect fresh tenant response: %+v", profile)
	}
	_, err = repo.TenantProfile(ctx, store.Principal{TenantID: local.TenantID, MemberID: store.DemoMemberID})
	requireDomainError(t, err, http.StatusForbidden, "tenant_membership_required")
	app := store.Principal{TenantID: local.TenantID, MemberID: local.MemberID, AppID: "test-app"}
	_, err = repo.TenantProfile(ctx, app)
	requireStatus(t, err, http.StatusForbidden)

	// The rows produced before the tenant timestamp migration may have unknown times.
	_, err = db.ExecContext(ctx, `UPDATE tenants SET created_at = NULL, updated_at = NULL WHERE id = $1`, store.DemoTenantID)
	must(t, err)
	member := store.Principal{TenantID: store.DemoTenantID, MemberID: "lin"}
	legacy, err := repo.TenantProfile(ctx, member)
	must(t, err)
	if legacy.ID != member.TenantID || legacy.CreatedAt != nil || legacy.UpdatedAt != nil {
		t.Fatalf("unknown timestamp was invented: %+v", legacy)
	}
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	_, err = repo.SetTenantMemberActive(ctx, owner, member.MemberID, false)
	must(t, err)
	_, err = repo.TenantProfile(ctx, member)
	requireDomainError(t, err, http.StatusForbidden, "tenant_membership_required")
}
