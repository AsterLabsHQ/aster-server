package store_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/identityfixture"
)

func TestTenantMemberProfileIsolationOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID, RequestID: "profile-first-tenant"}
	otherAdmin := otherTenantAdmin(t, db)
	otherAdmin.RequestID = "profile-second-tenant"
	identity := identityfixture.CreateTenantMemberInput{Kind: identityfixture.MemberKindHuman, Name: "Global Account", Nickname: " Global Nickname ", Issuer: "https://profiles.example.test", Subject: "shared-account"}
	local, err := identityServiceForTest(repo).CreateTenantMember(ctx, identitySubjectForTest(admin), admin.RequestID, identity)
	must(t, err)
	_, err = identityServiceForTest(repo).CreateTenantMember(ctx, identitySubjectForTest(otherAdmin), otherAdmin.RequestID, identity)
	requireDomainError(t, err, http.StatusConflict, "existing_account_profile")
	joining := identity
	joining.Nickname = ""
	foreign, err := identityServiceForTest(repo).CreateTenantMember(ctx, identitySubjectForTest(otherAdmin), otherAdmin.RequestID, joining)
	must(t, err)
	if local.ID == foreign.ID || local.Revision != 1 || foreign.Revision != 1 || local.Status != "active" || local.JoinedAt == nil || local.LastLoginAt != nil {
		t.Fatalf("invalid newly provisioned memberships: local=%+v foreign=%+v", local, foreign)
	}
	var localAccount, foreignAccount, accountName, nickname string
	must(t, db.QueryRowContext(ctx, `SELECT a.user_id, b.user_id, u.name, u.nickname
		FROM tenant_members a JOIN users u ON u.id = a.user_id,
		     tenant_members b WHERE (a.tenant_id, a.id) = ($1, $2) AND (b.tenant_id, b.id) = ($3, $4)`,
		local.TenantID, local.ID, foreign.TenantID, foreign.ID).Scan(&localAccount, &foreignAccount, &accountName, &nickname))
	if localAccount != foreignAccount || accountName != identity.Name || nickname != "Global Nickname" ||
		local.Name != nickname || foreign.Name != nickname {
		t.Fatalf("members do not share the expected name and nickname: %q %q %q %q", localAccount, foreignAccount, accountName, nickname)
	}

	value := func(value string) *string { return &value }
	firstProfile := identityfixture.TenantMemberProfile{
		Name: value(" Studio Member "), EmployeeNo: value("E-101"), JobTitle: value("Supervisor"),
		EmploymentType: value("employee"), WorkEmail: value("studio-private@example.test"), WorkPhone: value("+852 5555 0101"),
	}
	secondProfile := identityfixture.TenantMemberProfile{
		Name: value("Vendor Member"), EmployeeNo: value("E-101"),
		WorkEmail: value("vendor-private@example.test"), WorkPhone: value("+852 5555 0102"),
	}
	update := func(actor store.Principal, member identityfixture.TenantMember, profile identityfixture.TenantMemberProfile) (identityfixture.TenantMember, error) {
		t.Helper()
		return identityServiceForTest(repo).UpdateTenantMemberProfile(ctx, identitySubjectForTest(actor), actor.RequestID, member.ID, identityfixture.UpdateTenantMemberProfileInput{Revision: member.Revision, Profile: &profile})
	}
	updated, err := update(admin, local, firstProfile)
	must(t, err)
	otherUpdated, err := update(otherAdmin, foreign, secondProfile)
	must(t, err)
	if updated.Name != "Studio Member" || updated.Revision != 2 || otherUpdated.Name != "Vendor Member" || otherUpdated.Revision != 2 {
		t.Fatalf("tenant-specific names or revisions changed unexpectedly: local=%+v foreign=%+v", updated, otherUpdated)
	}
	for _, entry := range []struct {
		actor  store.Principal
		member identityfixture.TenantMember
		email  string
		phone  string
	}{
		{admin, updated, *firstProfile.WorkEmail, *firstProfile.WorkPhone},
		{otherAdmin, otherUpdated, *secondProfile.WorkEmail, *secondProfile.WorkPhone},
	} {
		detail, err := identityServiceForTest(repo).TenantMember(ctx, identitySubjectForTest(entry.actor), entry.member.ID)
		must(t, err)
		if detail.Name != entry.member.Name || detail.Profile == nil || detail.Profile.EmployeeNo == nil || *detail.Profile.EmployeeNo != "E-101" ||
			detail.Profile.WorkEmail == nil || *detail.Profile.WorkEmail != entry.email || detail.Profile.WorkPhone == nil || *detail.Profile.WorkPhone != entry.phone {
			t.Fatalf("incorrect scoped member profile: %+v", detail)
		}
		listed, err := identityServiceForTest(repo).TenantMembers(ctx, identitySubjectForTest(entry.actor))
		must(t, err)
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
	requireDomainError(t, err, http.StatusNotFound, "tenant_member_not_found")
	_, err = update(store.Principal{TenantID: admin.TenantID, MemberID: local.ID}, updated, firstProfile)
	requireDomainError(t, err, http.StatusForbidden, "tenant_admin_required")
	_, err = update(admin, local, firstProfile)
	requireDomainError(t, err, http.StatusConflict, "tenant_member_revision_conflict")
	unchanged, err := update(admin, updated, firstProfile)
	must(t, err)
	if unchanged.Revision != updated.Revision || unchanged.UpdatedAt == nil || updated.UpdatedAt == nil || !unchanged.UpdatedAt.Equal(*updated.UpdatedAt) {
		t.Fatalf("equivalent write changed revision or timestamp: before=%+v after=%+v", updated, unchanged)
	}
	otherIdentity := identity
	otherIdentity.Subject = "another-account"
	duplicate, err := identityServiceForTest(repo).CreateTenantMember(ctx, identitySubjectForTest(admin), admin.RequestID, otherIdentity)
	must(t, err)
	_, err = update(admin, duplicate, secondProfile)
	requireDomainError(t, err, http.StatusConflict, "tenant_member_employee_no_conflict")

	login, err := identityServiceForTest(repo).CreateMemberSession(ctx, admin.TenantID, identity.Issuer, identity.Subject, identityfixture.MemberSessionProvider{})
	must(t, err)
	loggedIn, err := identityServiceForTest(repo).TenantMember(ctx, identitySubjectForTest(admin), local.ID)
	must(t, err)
	foreignAfterLogin, err := identityServiceForTest(repo).TenantMember(ctx, identitySubjectForTest(otherAdmin), foreign.ID)
	must(t, err)
	if login.Name != updated.Name || loggedIn.LastLoginAt == nil || foreignAfterLogin.LastLoginAt != nil ||
		loggedIn.Revision != updated.Revision || !loggedIn.UpdatedAt.Equal(*updated.UpdatedAt) {
		t.Fatalf("login should only record a scoped timestamp: login=%+v local=%+v foreign=%+v", login.MemberSession, loggedIn, foreignAfterLogin)
	}
	var actorID, requestID, action, columnsJSON string
	var auditCount int
	must(t, db.QueryRowContext(ctx, `SELECT actor_member_id, request_id, action, array_to_json(changed_fields)::text
		FROM tenant_member_audit_events WHERE (tenant_id, member_id, revision) = ($1, $2, 2)`,
		admin.TenantID, local.ID).Scan(&actorID, &requestID, &action, &columnsJSON))
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM tenant_member_audit_events
		WHERE (tenant_id, member_id) = ($1, $2)`, admin.TenantID, local.ID).Scan(&auditCount))
	var columns []string
	must(t, json.Unmarshal([]byte(columnsJSON), &columns))
	if actorID != admin.MemberID || requestID != admin.RequestID || action != "profile_updated" || auditCount != 2 ||
		!slices.Equal(columns, []string{"name", "employeeNo", "jobTitle", "employmentType", "workEmail", "workPhone"}) {
		t.Fatalf("invalid member audit: actor=%q request=%q action=%q count=%d changed fields=%s", actorID, requestID, action, auditCount, columnsJSON)
	}
	must(t, db.QueryRowContext(ctx, `SELECT name FROM users WHERE id = $1`, localAccount).Scan(&accountName))
	if accountName != identity.Name {
		t.Fatalf("tenant profile modified the global display name: %q", accountName)
	}
}
