package openplatform_test

import (
	"context"
	"database/sql"
	"net/http"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/openplatform"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
)

func TestMain(m *testing.M) {
	os.Exit(pgfixture.Run(m))
}

func mustOpenPlatform(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func execOpenPlatform(t *testing.T, ctx context.Context, db *sql.DB, query string, args ...any) {
	t.Helper()
	_, err := db.ExecContext(ctx, query, args...)
	mustOpenPlatform(t, err)
}

func requireOpenPlatformError(t *testing.T, err error, status int, code string) {
	t.Helper()
	got, ok := errs.As(err)
	if !ok || got.Status != status || got.Code != code {
		t.Fatalf("got error %v, want %d %s", err, status, code)
	}
}

func seedOpenPlatformTenant(t *testing.T, ctx context.Context, db *sql.DB, id string) {
	t.Helper()
	execOpenPlatform(t, ctx, db, `INSERT INTO tenants (id, slug, name) VALUES ($1,$1,$1)`, id)
}

func seedOpenPlatformMember(t *testing.T, ctx context.Context, db *sql.DB, tenantID, memberID string, admin bool) authz.Subject {
	t.Helper()
	userID, err := platformid.NewString()
	mustOpenPlatform(t, err)
	execOpenPlatform(t, ctx, db, `INSERT INTO users (id,name) VALUES ($1::uuid,$2)`, userID, memberID)
	execOpenPlatform(t, ctx, db, `INSERT INTO tenant_members (tenant_id,id,user_id,name) VALUES ($1,$2,$3::uuid,$2)`, tenantID, memberID, userID)
	if admin {
		execOpenPlatform(t, ctx, db, `INSERT INTO tenant_admins (tenant_id, member_id, role) VALUES ($1, $2, 'owner')`, tenantID, memberID)
	}
	subject, err := authz.NewMemberSubject(tenantID, memberID)
	mustOpenPlatform(t, err)
	return subject
}

func seedOpenPlatformProject(t *testing.T, ctx context.Context, db *sql.DB, owner authz.Subject, id string) {
	t.Helper()
	tenantID, spaceID := owner.TenantID(), "space-"+id
	execOpenPlatform(t, ctx, db, `INSERT INTO spaces (tenant_id,id,name) VALUES ($1,$2,$2)`, tenantID, spaceID)
	execOpenPlatform(t, ctx, db, `INSERT INTO projects (tenant_id,id,name,space_id) VALUES ($1,$2,$2,$3)`, tenantID, id, spaceID)
	execOpenPlatform(t, ctx, db, `INSERT INTO project_members (tenant_id,project_id,member_id,role) VALUES ($1,$2,$3,'admin')`,
		tenantID, id, owner.MemberID())
}

func TestApplicationLifecycleAndGrantRevocationOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	conn := pgfixture.Open(t, ctx)
	service := openplatform.NewService(platformdb.NewTxManager(conn))

	const tenantID, otherTenantID, projectID = "openplatform-home", "openplatform-other", "openplatform-project"
	const requestID = "application-management-fixture-request"
	seedOpenPlatformTenant(t, ctx, conn, tenantID)
	seedOpenPlatformTenant(t, ctx, conn, otherTenantID)
	owner := seedOpenPlatformMember(t, ctx, conn, tenantID, "owner", true)
	foreignAdmin := seedOpenPlatformMember(t, ctx, conn, otherTenantID, "owner", true)
	projectEditor := seedOpenPlatformMember(t, ctx, conn, tenantID, "editor", true)
	projectAdmin := seedOpenPlatformMember(t, ctx, conn, tenantID, "project-admin", false)
	inactiveAdmin := seedOpenPlatformMember(t, ctx, conn, tenantID, "inactive-admin", true)
	seedOpenPlatformProject(t, ctx, conn, owner, projectID)
	execOpenPlatform(t, ctx, conn, `INSERT INTO project_members (tenant_id,project_id,member_id,role)
		VALUES ($1,$2,$3,'editor'),($1,$2,$4,'admin'),($1,$2,$5,'admin')`,
		tenantID, projectID, projectEditor.MemberID(), projectAdmin.MemberID(), inactiveAdmin.MemberID())
	execOpenPlatform(t, ctx, conn, `UPDATE tenant_members SET disabled_at=clock_timestamp() WHERE (tenant_id,id)=($1,$2)`,
		tenantID, inactiveAdmin.MemberID())

	scopes := []string{"projects:read", "events:read"}
	input := openplatformbiz.CreateApplicationInput{Name: "Private application", Scopes: scopes}
	_, err := service.CreateApplication(ctx, projectAdmin, requestID, input)
	requireOpenPlatformError(t, err, http.StatusForbidden, "tenant_admin_required")
	_, err = service.CreateApplication(ctx, inactiveAdmin, requestID, input)
	requireOpenPlatformError(t, err, http.StatusForbidden, "tenant_admin_required")
	app, err := service.CreateApplication(ctx, owner, requestID, input)
	mustOpenPlatform(t, err)
	if !platformid.IsValidUUIDv7(app.ID) || app.OwnerTenantID != tenantID || app.Visibility != "private" {
		t.Fatalf("invalid default application identity or tenant visibility: %s, %s, %s", app.ID, app.OwnerTenantID, app.Visibility)
	}
	otherApps, err := service.Applications(ctx, foreignAdmin)
	mustOpenPlatform(t, err)
	if len(otherApps) != 0 {
		t.Fatal("the application catalog disclosed a foreign tenant's private app")
	}
	installInput := openplatformbiz.InstallApplicationInput{ApplicationID: app.ID, Scopes: scopes}
	_, err = service.InstallApplication(ctx, foreignAdmin, requestID, installInput)
	requireOpenPlatformError(t, err, http.StatusNotFound, "application_not_found")
	installed, err := service.InstallApplication(ctx, owner, requestID, installInput)
	mustOpenPlatform(t, err)
	installationID := installed.Installation.ID
	if !platformid.IsValidUUIDv7(installationID) || installed.ClientID != installationID || installed.Installation.CredentialRevision != 1 {
		t.Fatal("installation did not retain its generated UUIDv7 and initial credential revision")
	}
	_, err = service.InstallApplication(ctx, owner, requestID, installInput)
	requireOpenPlatformError(t, err, http.StatusConflict, "application_already_installed")
	_, err = service.ApplicationProjectGrants(ctx, foreignAdmin, installationID)
	requireOpenPlatformError(t, err, http.StatusNotFound, "application_installation_not_found")
	_, err = service.PutApplicationProjectGrant(ctx, projectEditor, requestID, installationID, projectID, openplatformbiz.SetApplicationProjectGrantInput{Role: "viewer", AutomationAssign: false})
	requireOpenPlatformError(t, err, http.StatusForbidden, "project_admin_required")
	_, err = service.PutApplicationProjectGrant(ctx, projectAdmin, requestID, installationID, projectID, openplatformbiz.SetApplicationProjectGrantInput{Role: "viewer", AutomationAssign: false})
	requireOpenPlatformError(t, err, http.StatusForbidden, "tenant_admin_required")
	_, err = service.PutApplicationProjectGrant(ctx, inactiveAdmin, requestID, installationID, projectID, openplatformbiz.SetApplicationProjectGrantInput{Role: "viewer", AutomationAssign: false})
	requireOpenPlatformError(t, err, http.StatusForbidden, "tenant_admin_required")

	grant, err := service.PutApplicationProjectGrant(ctx, owner, requestID, installationID, projectID, openplatformbiz.SetApplicationProjectGrantInput{Role: "viewer", AutomationAssign: false})
	mustOpenPlatform(t, err)
	if grant.Role != "viewer" || grant.ProjectID != projectID || grant.InstallationID != installationID {
		t.Fatalf("unexpected project authorization: %+v", grant)
	}
	_, err = service.PutApplicationProjectGrant(ctx, owner, requestID, installationID, projectID, openplatformbiz.SetApplicationProjectGrantInput{Role: "viewer", AutomationAssign: false})
	mustOpenPlatform(t, err)
	var grantAuditCount int
	mustOpenPlatform(t, conn.QueryRowContext(ctx, `SELECT count(*) FROM application_management_audit
		WHERE (tenant_id,application_id,installation_id,project_id,event_type)=($1,$2,$3,$4,'application.project_granted')`,
		tenantID, app.ID, installationID, projectID).Scan(&grantAuditCount))
	if grantAuditCount != 1 {
		t.Fatalf("repeating the same role produced %d project grant audit entries", grantAuditCount)
	}

	currentEpoch := func(t *testing.T) int64 {
		t.Helper()
		var epoch int64
		mustOpenPlatform(t, conn.QueryRowContext(ctx, `SELECT authorization_id FROM application_project_grants
			WHERE (tenant_id,installation_id,project_id)=($1,$2,$3)`, tenantID, installationID, projectID).Scan(&epoch))
		return epoch
	}
	epoch := currentEpoch(t)
	insertSubscription := func(t *testing.T, authorizationID int64, id string) {
		t.Helper()
		// Seed the subscription so grant revocation and uninstall can exercise it.
		execOpenPlatform(t, ctx, conn, `INSERT INTO event_subscriptions
			(tenant_id,id,project_id,installation_id,authorization_id,event_types,endpoint_url,signing_seed,cursor_key,start_sequence,state,activated_at)
			VALUES ($1,$2,$3,$4,$5,ARRAY['work_item.created'],'https://app.example.com/callback',
				decode(repeat('11',32),'hex'),decode(repeat('22',32),'hex'),0,'active',clock_timestamp())`,
			tenantID, id, projectID, installationID, authorizationID)
	}
	requireSubscriptionStatus := func(t *testing.T, id, expectedState string, expectedEpoch int64) {
		t.Helper()
		var (
			state                             string
			authorizedEpoch                   int64
			secretRemoved, revokedAtIsPresent bool
		)
		mustOpenPlatform(t, conn.QueryRowContext(ctx, `SELECT state, authorization_id, signing_seed IS NULL, revoked_at IS NOT NULL
			FROM event_subscriptions WHERE (tenant_id,id)=($1,$2)`, tenantID, id).
			Scan(&state, &authorizedEpoch, &secretRemoved, &revokedAtIsPresent))
		revoked := expectedState == "revoked"
		if state != expectedState || authorizedEpoch != expectedEpoch || secretRemoved != revoked || revokedAtIsPresent != revoked {
			t.Fatalf("subscription %s: state=%s epoch=%d secretRemoved=%t revoked=%t, want %s at epoch %d",
				id, state, authorizedEpoch, secretRemoved, revokedAtIsPresent, expectedState, expectedEpoch)
		}
	}
	insertSubscription(t, epoch, "first-subscription")
	execOpenPlatform(t, ctx, conn, `ALTER TABLE application_management_audit ADD CONSTRAINT reject_grant_audit
		CHECK (event_type <> 'application.project_grant_removed') NOT VALID`)
	if err := service.RemoveApplicationProjectGrant(ctx, owner, requestID, installationID, projectID); err == nil {
		t.Fatal("the failed grant audit should abort the revocation transaction")
	}
	execOpenPlatform(t, ctx, conn, `ALTER TABLE application_management_audit DROP CONSTRAINT reject_grant_audit`)
	if unchanged := currentEpoch(t); unchanged != epoch {
		t.Fatalf("failed audit changed the grant epoch: %d -> %d", epoch, unchanged)
	}
	requireSubscriptionStatus(t, "first-subscription", "active", epoch)
	mustOpenPlatform(t, service.RemoveApplicationProjectGrant(ctx, owner, requestID, installationID, projectID))
	requireSubscriptionStatus(t, "first-subscription", "revoked", epoch)
	grants, err := service.ApplicationProjectGrants(ctx, owner, installationID)
	mustOpenPlatform(t, err)
	if len(grants) != 0 {
		t.Fatal("removed grant is still listed")
	}
	_, err = service.PutApplicationProjectGrant(ctx, owner, requestID, installationID, projectID, openplatformbiz.SetApplicationProjectGrantInput{Role: "editor", AutomationAssign: false})
	mustOpenPlatform(t, err)
	nextEpoch := currentEpoch(t)
	if nextEpoch <= epoch {
		t.Fatalf("regrant reused its authorization epoch: %d -> %d", epoch, nextEpoch)
	}
	requireSubscriptionStatus(t, "first-subscription", "revoked", epoch)
	insertSubscription(t, nextEpoch, "second-subscription")

	_, err = service.IssueApplicationToken(ctx, installed.Installation.TenantID, installed.ClientID, installed.ClientSecret, []string{"work_items:write"})
	requireOpenPlatformError(t, err, http.StatusBadRequest, "invalid_scope")
	issued, err := service.IssueApplicationToken(ctx, installed.Installation.TenantID, installed.ClientID, installed.ClientSecret, []string{"events:read"})
	mustOpenPlatform(t, err)
	if issued.TokenType != "Bearer" || issued.Scope != "events:read" || issued.ExpiresIn != 900 {
		t.Fatal("application token changed its approved scope or TTL")
	}
	bearer, err := service.ResolveApplicationToken(ctx, issued.AccessToken)
	mustOpenPlatform(t, err)
	identity, err := service.ApplicationIdentity(ctx, bearer)
	mustOpenPlatform(t, err)
	if identity.Kind != "application" || identity.TenantID != tenantID || identity.InstallationID != installationID ||
		identity.ApplicationID != app.ID || !slices.Equal(identity.Scopes, []string{"events:read"}) {
		t.Fatalf("resolved application identity or scope does not match its token: %+v", identity)
	}
	rotated, err := service.RotateApplicationSecret(ctx, owner, requestID, installationID)
	mustOpenPlatform(t, err)
	if rotated.ClientID != installed.ClientID || rotated.Installation.CredentialRevision != 2 || rotated.ClientSecret == installed.ClientSecret {
		t.Fatal("secret rotation lost installation identity or reused its old credential")
	}
	_, err = service.ResolveApplicationToken(ctx, issued.AccessToken)
	requireOpenPlatformError(t, err, http.StatusUnauthorized, "invalid_token")
	_, err = service.ApplicationIdentity(ctx, bearer)
	requireOpenPlatformError(t, err, http.StatusUnauthorized, "invalid_token")
	_, err = service.IssueApplicationToken(ctx, installed.Installation.TenantID, installed.ClientID, installed.ClientSecret, nil)
	requireOpenPlatformError(t, err, http.StatusUnauthorized, "invalid_client")
	newToken, err := service.IssueApplicationToken(ctx, rotated.Installation.TenantID, rotated.ClientID, rotated.ClientSecret, nil)
	mustOpenPlatform(t, err)

	mustOpenPlatform(t, service.UninstallApplication(ctx, owner, requestID, installationID))
	mustOpenPlatform(t, service.UninstallApplication(ctx, owner, requestID, installationID))
	_, err = service.ResolveApplicationToken(ctx, newToken.AccessToken)
	requireOpenPlatformError(t, err, http.StatusUnauthorized, "invalid_token")
	requireSubscriptionStatus(t, "second-subscription", "revoked", nextEpoch)
	_, err = service.ApplicationProjectGrants(ctx, owner, installationID)
	requireOpenPlatformError(t, err, http.StatusNotFound, "application_installation_not_found")

	rows, err := conn.QueryContext(ctx, `SELECT event_type,request_id,actor_member_id FROM application_management_audit
		WHERE (tenant_id,application_id)=($1,$2) ORDER BY position`, tenantID, app.ID)
	mustOpenPlatform(t, err)
	defer rows.Close()
	var actions []string
	for rows.Next() {
		var action, loggedRequestID, memberID string
		mustOpenPlatform(t, rows.Scan(&action, &loggedRequestID, &memberID))
		if loggedRequestID != requestID || memberID != owner.MemberID() {
			t.Fatalf("audit entry %s lost request or actor correlation", action)
		}
		actions = append(actions, action)
	}
	mustOpenPlatform(t, rows.Err())
	expectedActions := []string{"application.created", "application.installed", "application.project_granted",
		"application.project_grant_removed", "application.project_granted", "application.secret_rotated", "application.uninstalled"}
	if !slices.Equal(actions, expectedActions) {
		t.Fatalf("audit contains uncommitted or duplicate actions: %v, want %v", actions, expectedActions)
	}
}
