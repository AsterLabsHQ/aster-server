package openplatform_test

import (
	"context"
	"database/sql"
	"net/http"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzread"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/openplatform"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
)

func TestAutomationAssignmentGrantOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	conn := pgfixture.Open(t, ctx)
	manager := platformdb.NewTxManager(conn)
	service := openplatform.NewService(manager)
	const tenantID, projectID = "assignment-home", "assignment-project"
	seedOpenPlatformTenant(t, ctx, conn, tenantID)
	owner := seedOpenPlatformMember(t, ctx, conn, tenantID, "owner", true)
	seedOpenPlatformProject(t, ctx, conn, owner, projectID)
	scopes := []string{"work_items:read", "work_items:write", "events:read"}
	app, err := service.CreateApplication(ctx, owner, "create", openplatformbiz.CreateApplicationInput{Name: "自动指派", Scopes: scopes})
	mustOpenPlatform(t, err)
	credential, err := service.InstallApplication(ctx, owner, "install", openplatformbiz.InstallApplicationInput{ApplicationID: app.ID, Scopes: scopes})
	mustOpenPlatform(t, err)
	installationID := credential.Installation.ID
	put := func(actor authz.Subject, role string, assign bool) (openplatformbiz.ApplicationProjectGrant, error) {
		return service.PutApplicationProjectGrant(ctx, actor, "grant", installationID, projectID,
			openplatformbiz.SetApplicationProjectGrantInput{Role: role, AutomationAssign: assign})
	}
	installation, err := authz.NewInstallationSubject(tenantID, app.ID, installationID)
	mustOpenPlatform(t, err)
	_, err = put(installation, "editor", true)
	requireOpenPlatformError(t, err, http.StatusForbidden, "tenant_admin_required")
	execOpenPlatform(t, ctx, conn, `INSERT INTO tenant_members (tenant_id,id,name,kind) VALUES ($1,'agent','Agent','agent')`, tenantID)
	execOpenPlatform(t, ctx, conn, `INSERT INTO tenant_admins (tenant_id,member_id,role) VALUES ($1,'agent','admin')`, tenantID)
	execOpenPlatform(t, ctx, conn, `INSERT INTO project_members (tenant_id,project_id,member_id,role) VALUES ($1,$2,'agent','admin')`, tenantID, projectID)
	agent, err := authz.NewMemberSubject(tenantID, "agent")
	mustOpenPlatform(t, err)
	_, err = put(agent, "editor", true)
	requireOpenPlatformError(t, err, http.StatusForbidden, "agent_token_read_only")
	_, err = put(owner, "viewer", true)
	requireOpenPlatformError(t, err, http.StatusBadRequest, "invalid_automation_assignment_grant")

	var authorizationID int64
	check := func(enabled bool, generation int64, audits int) {
		t.Helper()
		grants, err := service.ApplicationProjectGrants(ctx, owner, installationID)
		mustOpenPlatform(t, err)
		if len(grants) != 1 || grants[0].AutomationAssign != enabled {
			t.Fatalf("unexpected project grants: %+v", grants)
		}
		mustOpenPlatform(t, manager.ReadWrite(ctx, func(tx *sql.Tx) error {
			editors, err := authzread.ListApplicationProjectEditors(ctx, tx, tenantID, projectID, scopes)
			if err != nil {
				return err
			}
			if len(editors) != 1 || editors[0].ID != installationID || editors[0].AutomationAssign != enabled {
				t.Fatalf("unexpected automation executors: %+v", editors)
			}
			for _, lock := range []bool{false, true} {
				grant, err := authzread.ReadApplicationProjectEditorGrant(ctx, tx, tenantID, projectID, installationID, scopes, authorizationID, lock)
				if err != nil {
					return err
				}
				if authorizationID == 0 {
					authorizationID = grant.AuthorizationID
				}
				if grant.AuthorizationID != authorizationID || grant.AssignmentGeneration != generation {
					t.Fatalf("lock=%t grant=%+v, want authorization %d generation %d", lock, grant, authorizationID, generation)
				}
			}
			return nil
		}))
		var count int
		mustOpenPlatform(t, conn.QueryRowContext(ctx, `SELECT count(*) FROM application_management_audit
			WHERE (tenant_id,installation_id,project_id,event_type)=($1,$2,$3,'application.project_granted')
			AND details ? 'automationAssign'`, tenantID, installationID, projectID).Scan(&count))
		if count != audits {
			t.Fatalf("got %d grant audits, want %d", count, audits)
		}
	}
	_, err = service.PutApplicationProjectGrant(ctx, owner, "initial", installationID, projectID, openplatformbiz.SetApplicationProjectGrantInput{Role: "editor", AutomationAssign: false})
	mustOpenPlatform(t, err)
	check(false, 0, 1)
	grant, err := put(owner, "editor", true)
	mustOpenPlatform(t, err)
	if !grant.AutomationAssign {
		t.Fatal("explicit assignment grant missing from response")
	}
	_, err = put(owner, "editor", true)
	mustOpenPlatform(t, err)
	check(true, 1, 2)

	execOpenPlatform(t, ctx, conn, `ALTER TABLE application_management_audit ADD CONSTRAINT reject_assignment
		CHECK (event_type <> 'application.project_granted') NOT VALID`)
	if _, err := put(owner, "editor", false); err == nil {
		t.Fatal("failed audit did not roll back the assignment revocation")
	}
	execOpenPlatform(t, ctx, conn, `ALTER TABLE application_management_audit DROP CONSTRAINT reject_assignment`)
	check(true, 1, 2)
	grant, err = service.PutApplicationProjectGrant(ctx, owner, "omit", installationID, projectID, openplatformbiz.SetApplicationProjectGrantInput{Role: "editor", AutomationAssign: false})
	mustOpenPlatform(t, err)
	if grant.AutomationAssign {
		t.Fatal("omission did not revoke the assignment grant")
	}
	check(false, 0, 3)
	_, err = put(owner, "editor", false)
	mustOpenPlatform(t, err)
	check(false, 0, 3)
	_, err = put(owner, "editor", true)
	mustOpenPlatform(t, err)
	check(true, 3, 4)
	_, err = service.PutApplicationProjectGrant(ctx, owner, "downgrade", installationID, projectID, openplatformbiz.SetApplicationProjectGrantInput{Role: "viewer", AutomationAssign: false})
	mustOpenPlatform(t, err)
	_, err = service.PutApplicationProjectGrant(ctx, owner, "upgrade", installationID, projectID, openplatformbiz.SetApplicationProjectGrantInput{Role: "editor", AutomationAssign: false})
	mustOpenPlatform(t, err)
	check(false, 0, 6)
}
