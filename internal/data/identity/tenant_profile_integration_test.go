package identity_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestCurrentTenantProfileOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	identities := projectfixture.New(db).Identity
	local := otherTenantAdmin(t, db)
	profile, err := identities.TenantProfile(ctx, identitySubjectForTest(local))
	mustIdentity(t, err)
	id, err := uuid.Parse(profile.ID)
	mustIdentity(t, err)
	if id.Version() != 7 || profile.ID != local.TenantID || profile.Name == "" || !strings.HasPrefix(profile.Slug, "studio-") ||
		profile.CreatedAt == nil || profile.UpdatedAt == nil || !profile.CreatedAt.Equal(*profile.UpdatedAt) ||
		profile.CreatedAt.Location() != time.UTC || profile.UpdatedAt.Location() != time.UTC {
		t.Fatalf("incorrect fresh tenant response: %+v", profile)
	}
	_, err = identities.TenantProfile(ctx, identitySubjectForTest(testworld.Actor{TenantID: local.TenantID, MemberID: schema.DemoMemberID}))
	requireIdentityError(t, err, http.StatusForbidden, "tenant_membership_required")
	app := testworld.Actor{TenantID: local.TenantID, MemberID: local.MemberID, AppID: "test-app"}
	_, err = identities.TenantProfile(ctx, identitySubjectForTest(app))
	requireIdentityStatus(t, err, http.StatusForbidden)

	// The rows produced before the tenant timestamp migration may have unknown times.
	_, err = db.ExecContext(ctx, `UPDATE tenants SET created_at = NULL, updated_at = NULL WHERE id = $1`, schema.DemoTenantID)
	mustIdentity(t, err)
	member := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: "lin"}
	legacy, err := identities.TenantProfile(ctx, identitySubjectForTest(member))
	mustIdentity(t, err)
	if legacy.ID != member.TenantID || legacy.CreatedAt != nil || legacy.UpdatedAt != nil {
		t.Fatalf("unknown timestamp was invented: %+v", legacy)
	}
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	_, err = identities.SetTenantMemberActive(ctx, identitySubjectForTest(owner), owner.RequestID, member.MemberID, false)
	mustIdentity(t, err)
	_, err = identities.TenantProfile(ctx, identitySubjectForTest(member))
	requireIdentityError(t, err, http.StatusForbidden, "tenant_membership_required")
}
