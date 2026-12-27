package identity_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	identitydata "github.com/AsterLabsHQ/aster-server/internal/data/identity"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
)

func TestTenantMemberProfileIsolationOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	db := pgfixture.Open(t, ctx)
	identities := identitydata.NewService(platformdb.NewTxManager(db))
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "profile-first-tenant"}
	otherAdmin := otherTenantAdmin(t, db)
	otherAdmin.RequestID = "profile-second-tenant"
	const accountName = "Global Account"
	const contact = "shared-profile@example.test"
	userID := seedPersonalTestAccount(t, ctx, db, accountName, "Global Nickname")
	mustIdentity(t, identities.SetAccountContact(ctx, userID, "email", contact))
	localID := attachPersonalTestMember(t, ctx, db, admin.TenantID, userID)
	foreignID := attachPersonalTestMember(t, ctx, db, otherAdmin.TenantID, userID)
	local, err := identities.TenantMember(ctx, identitySubjectForTest(admin), localID)
	mustIdentity(t, err)
	foreign, err := identities.TenantMember(ctx, identitySubjectForTest(otherAdmin), foreignID)
	mustIdentity(t, err)
	if local.ID == foreign.ID || local.Revision != 1 || foreign.Revision != 1 || local.Status != "active" || local.JoinedAt.IsZero() || local.CreatedAt.IsZero() || local.UpdatedAt.IsZero() || local.LastLoginAt != nil {
		t.Fatalf("invalid newly provisioned memberships: local=%+v foreign=%+v", local, foreign)
	}
	var localAccount, foreignAccount, globalName, nickname string
	mustIdentity(t, db.QueryRowContext(ctx, `SELECT a.user_id, b.user_id, u.name, u.nickname
		FROM tenant_members a JOIN users u ON u.id = a.user_id,
		     tenant_members b WHERE (a.tenant_id, a.id) = ($1, $2) AND (b.tenant_id, b.id) = ($3, $4)`,
		local.TenantID, local.ID, foreign.TenantID, foreign.ID).Scan(&localAccount, &foreignAccount, &globalName, &nickname))
	if localAccount != foreignAccount || globalName != accountName || nickname != "Global Nickname" ||
		local.Name != nickname || foreign.Name != nickname {
		t.Fatalf("members do not share the expected name and nickname: %q %q %q %q", localAccount, foreignAccount, globalName, nickname)
	}

	value := func(value string) *string { return &value }
	firstProfile := identitybiz.TenantMemberProfile{
		Name: value(" Studio Member "), EmployeeNo: value("E-101"), JobTitle: value("Supervisor"),
		EmploymentType: value("employee"), WorkEmail: value("studio-private@example.test"), WorkPhone: value("+852 5555 0101"),
	}
	secondProfile := identitybiz.TenantMemberProfile{
		Name: value("Vendor Member"), EmployeeNo: value("E-101"),
		WorkEmail: value("vendor-private@example.test"), WorkPhone: value("+852 5555 0102"),
	}
	update := func(actor testworld.Actor, member identitybiz.TenantMember, profile identitybiz.TenantMemberProfile) (identitybiz.TenantMember, error) {
		t.Helper()
		return identities.UpdateTenantMemberProfile(ctx, identitySubjectForTest(actor), actor.RequestID, member.ID, identitybiz.UpdateTenantMemberProfileInput{Revision: member.Revision, Profile: &profile})
	}
	updated, err := update(admin, local, firstProfile)
	mustIdentity(t, err)
	otherUpdated, err := update(otherAdmin, foreign, secondProfile)
	mustIdentity(t, err)
	if updated.Name != "Studio Member" || updated.Revision != 2 || otherUpdated.Name != "Vendor Member" || otherUpdated.Revision != 2 {
		t.Fatalf("tenant-specific names or revisions changed unexpectedly: local=%+v foreign=%+v", updated, otherUpdated)
	}
	for _, entry := range []struct {
		actor  testworld.Actor
		member identitybiz.TenantMember
		email  string
		phone  string
	}{
		{admin, updated, *firstProfile.WorkEmail, *firstProfile.WorkPhone},
		{otherAdmin, otherUpdated, *secondProfile.WorkEmail, *secondProfile.WorkPhone},
	} {
		detail, err := identities.TenantMember(ctx, identitySubjectForTest(entry.actor), entry.member.ID)
		mustIdentity(t, err)
		if detail.Name != entry.member.Name || detail.Profile == nil || detail.Profile.EmployeeNo == nil || *detail.Profile.EmployeeNo != "E-101" ||
			detail.Profile.WorkEmail == nil || *detail.Profile.WorkEmail != entry.email || detail.Profile.WorkPhone == nil || *detail.Profile.WorkPhone != entry.phone {
			t.Fatalf("incorrect scoped member profile: %+v", detail)
		}
		listed, err := identities.TenantMembers(ctx, identitySubjectForTest(entry.actor))
		mustIdentity(t, err)
		seen := false
		for _, m := range listed {
			if m.Profile != nil || m.TenantID != entry.actor.TenantID {
				t.Fatalf("list exposed member profile or foreign data: %+v", m)
			}
			seen = seen || m.ID == entry.member.ID && m.Name == entry.member.Name
		}
		if !seen {
			t.Fatal("list did not use the tenant display name")
		}
	}
	_, err = update(otherAdmin, updated, firstProfile)
	requireIdentityError(t, err, http.StatusNotFound, "tenant_member_not_found")
	_, err = update(testworld.Actor{TenantID: admin.TenantID, MemberID: local.ID}, updated, firstProfile)
	requireIdentityError(t, err, http.StatusForbidden, "tenant_admin_required")
	_, err = update(admin, local, firstProfile)
	requireIdentityError(t, err, http.StatusConflict, "tenant_member_revision_conflict")
	unchanged, err := update(admin, updated, firstProfile)
	mustIdentity(t, err)
	if unchanged.Revision != updated.Revision || unchanged.UpdatedAt.IsZero() || updated.UpdatedAt.IsZero() || !unchanged.UpdatedAt.Equal(updated.UpdatedAt) {
		t.Fatalf("equivalent write changed revision or timestamp: before=%+v after=%+v", updated, unchanged)
	}
	duplicate, err := identities.CreateTenantMember(ctx, identitySubjectForTest(admin), admin.RequestID, identitybiz.CreateTenantMemberInput{
		Kind: identitydata.MemberKindHuman, Name: "Other account", Login: "profile-duplicate",
	})
	mustIdentity(t, err)
	_, err = update(admin, duplicate, secondProfile)
	requireIdentityError(t, err, http.StatusConflict, "tenant_member_employee_no_conflict")

	setup, err := identities.OperatorPersonalPasswordSetup(ctx, "email", contact)
	mustIdentity(t, err)
	const password = "a profile isolation test password"
	_, err = identities.CompleteAccountPasswordSetup(ctx, setup.Token, password)
	mustIdentity(t, err)
	login, err := identities.PasswordLogin(ctx, admin.TenantID, identitybiz.PasswordLoginInput{Login: contact, Password: password})
	mustIdentity(t, err)
	loggedIn, err := identities.TenantMember(ctx, identitySubjectForTest(admin), local.ID)
	mustIdentity(t, err)
	foreignAfterLogin, err := identities.TenantMember(ctx, identitySubjectForTest(otherAdmin), foreign.ID)
	mustIdentity(t, err)
	if login.Name != updated.Name || loggedIn.LastLoginAt == nil || foreignAfterLogin.LastLoginAt != nil ||
		loggedIn.Revision != updated.Revision || !loggedIn.UpdatedAt.Equal(updated.UpdatedAt) {
		t.Fatalf("login should only record a scoped timestamp: login=%+v local=%+v foreign=%+v", login.MemberSession, loggedIn, foreignAfterLogin)
	}
	var actorID, requestID, action, columnsJSON string
	var auditCount int
	mustIdentity(t, db.QueryRowContext(ctx, `SELECT actor_member_id, request_id, action, array_to_json(changed_fields)::text
		FROM tenant_member_audit_events WHERE (tenant_id, member_id, revision) = ($1, $2, 2)`,
		admin.TenantID, local.ID).Scan(&actorID, &requestID, &action, &columnsJSON))
	mustIdentity(t, db.QueryRowContext(ctx, `SELECT count(*) FROM tenant_member_audit_events
		WHERE (tenant_id, member_id) = ($1, $2)`, admin.TenantID, local.ID).Scan(&auditCount))
	var columns []string
	mustIdentity(t, json.Unmarshal([]byte(columnsJSON), &columns))
	if actorID != admin.MemberID || requestID != admin.RequestID || action != "profile_updated" || auditCount != 1 ||
		!slices.Equal(columns, []string{"name", "employeeNo", "jobTitle", "employmentType", "workEmail", "workPhone"}) {
		t.Fatalf("invalid member audit: actor=%q request=%q action=%q count=%d changed fields=%s", actorID, requestID, action, auditCount, columnsJSON)
	}
	mustIdentity(t, db.QueryRowContext(ctx, `SELECT name FROM users WHERE id = $1`, localAccount).Scan(&globalName))
	if globalName != accountName {
		t.Fatalf("tenant profile modified the global display name: %q", globalName)
	}
}
