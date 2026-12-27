package server_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/openplatform"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestApplicationIdentityOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "integration"}
	otherOwner := otherTenantAdmin(t, db)
	otherOwner.RequestID = "foreign-tenant-admin"
	projectMember := testworld.Actor{TenantID: owner.TenantID, MemberID: "zhou", RequestID: "project-member"}
	project, human := createApplicationNodeProject(t, world, owner, "第一租户的流程项目")
	otherProject, otherHuman := createApplicationNodeProject(t, world, otherOwner, "第二租户的流程项目")
	deniedProject, _ := createApplicationNodeProject(t, world, owner, "同租户未授权项目")
	_, err := world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), project.ID, projectMember.MemberID, "admin")
	must(t, err)
	const (
		projectsRead = "projects:read"
		itemsRead    = "work_items:read"
		itemsWrite   = "work_items:write"
	)
	full := []string{projectsRead, itemsRead, itemsWrite}
	readOnly := []string{projectsRead, itemsRead}
	sharedInput := openplatformbiz.CreateApplicationInput{Name: "跨租户部署应用", Visibility: "shared", Scopes: full}
	_, err = world.OpenPlatform.CreateApplication(ctx, identityTestSubject(t, projectMember), projectMember.RequestID, sharedInput)
	requireStatus(t, err, http.StatusForbidden)
	must(t, world.BootstrapTenantAdmin(ctx, owner.TenantID, owner.MemberID))
	must(t, world.BootstrapTenantAdmin(ctx, otherOwner.TenantID, otherOwner.MemberID))
	sharedApp, err := world.OpenPlatform.CreateApplication(ctx, identityTestSubject(t, owner), owner.RequestID, sharedInput)
	must(t, err)
	privateApp, err := world.OpenPlatform.CreateApplication(ctx, identityTestSubject(t, owner), owner.RequestID, openplatformbiz.CreateApplicationInput{Name: "租户内部应用", Scopes: full})
	must(t, err)
	foreignCatalog, err := world.OpenPlatform.Applications(ctx, identityTestSubject(t, otherOwner))
	must(t, err)
	if len(foreignCatalog) != 0 {
		t.Fatalf("owned application catalog listed foreign definitions: %+v", foreignCatalog)
	}
	_, err = world.OpenPlatform.InstallApplication(ctx, identityTestSubject(t, projectMember), projectMember.RequestID, openplatformbiz.InstallApplicationInput{ApplicationID: sharedApp.ID, Scopes: full})
	requireStatus(t, err, http.StatusForbidden)
	_, err = world.OpenPlatform.InstallApplication(ctx, identityTestSubject(t, otherOwner), otherOwner.RequestID, openplatformbiz.InstallApplicationInput{ApplicationID: privateApp.ID, Scopes: readOnly})
	requireStatus(t, err, http.StatusNotFound)
	_, err = world.OpenPlatform.InstallApplication(ctx, identityTestSubject(t, otherOwner), otherOwner.RequestID, openplatformbiz.InstallApplicationInput{ApplicationID: sharedApp.ID, Scopes: []string{"invalid:scope"}})
	requireStatus(t, err, http.StatusBadRequest)
	first, err := world.OpenPlatform.InstallApplication(ctx, identityTestSubject(t, owner), owner.RequestID, openplatformbiz.InstallApplicationInput{ApplicationID: sharedApp.ID, Scopes: full})
	must(t, err)
	second, err := world.OpenPlatform.InstallApplication(ctx, identityTestSubject(t, otherOwner), otherOwner.RequestID, openplatformbiz.InstallApplicationInput{ApplicationID: sharedApp.ID, Scopes: readOnly})
	must(t, err)
	if first.Installation.ID == second.Installation.ID || first.ClientID == second.ClientID || first.ClientSecret == second.ClientSecret ||
		first.ClientID == "" || first.ClientSecret == "" || second.ClientID == "" || second.ClientSecret == "" {
		t.Fatal("shared application did not issue independent installation credentials")
	}
	_, err = world.OpenPlatform.PutApplicationProjectGrant(ctx, identityTestSubject(t, projectMember), projectMember.RequestID, first.Installation.ID, project.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "editor", AutomationAssign: false})
	requireDomainError(t, err, http.StatusForbidden, "tenant_admin_required")
	_, err = world.OpenPlatform.PutApplicationProjectGrant(ctx, identityTestSubject(t, owner), owner.RequestID, first.Installation.ID, otherProject.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "editor", AutomationAssign: false})
	requireStatus(t, err, http.StatusNotFound)
	_, err = world.OpenPlatform.PutApplicationProjectGrant(ctx, identityTestSubject(t, otherOwner), otherOwner.RequestID, first.Installation.ID, otherProject.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "editor", AutomationAssign: false})
	requireStatus(t, err, http.StatusNotFound)
	_, err = world.OpenPlatform.PutApplicationProjectGrant(ctx, identityTestSubject(t, owner), owner.RequestID, first.Installation.ID, project.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "admin", AutomationAssign: false})
	requireStatus(t, err, http.StatusBadRequest)
	_, err = world.OpenPlatform.PutApplicationProjectGrant(ctx, identityTestSubject(t, owner), owner.RequestID, first.Installation.ID, project.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "editor", AutomationAssign: false})
	must(t, err)
	_, err = world.OpenPlatform.PutApplicationProjectGrant(ctx, identityTestSubject(t, otherOwner), otherOwner.RequestID, second.Installation.ID, otherProject.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "editor", AutomationAssign: false})
	must(t, err)
	must(t, world.BootstrapTenantAdmin(ctx, projectMember.TenantID, projectMember.MemberID))
	_, err = world.OpenPlatform.PutApplicationProjectGrant(ctx, identityTestSubject(t, projectMember), projectMember.RequestID, first.Installation.ID, deniedProject.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "editor", AutomationAssign: false})
	requireStatus(t, err, http.StatusNotFound)
	grants, err := world.OpenPlatform.ApplicationProjectGrants(ctx, identityTestSubject(t, owner), first.Installation.ID)
	must(t, err)
	if len(grants) != 1 || grants[0].ProjectID != project.ID || grants[0].Role != "editor" {
		t.Fatalf("unexpected first-tenant grants: %+v", grants)
	}
	_, err = world.OpenPlatform.ApplicationProjectGrants(ctx, identityTestSubject(t, owner), second.Installation.ID)
	requireDomainError(t, err, http.StatusNotFound, "application_installation_not_found")

	issue := func(credential openplatformbiz.ApplicationInstallationCredential, scopes []string) openplatformbiz.ApplicationAccessToken {
		t.Helper()
		token, err := world.OpenPlatform.IssueApplicationToken(ctx, credential.Installation.TenantID, credential.ClientID, credential.ClientSecret, scopes)
		must(t, err)
		if token.AccessToken == "" || token.AccessToken == credential.ClientSecret || token.TokenType != "Bearer" || token.ExpiresIn != 900 {
			t.Fatal("unexpected access token metadata")
		}
		return token
	}
	resolve := func(token openplatformbiz.ApplicationAccessToken) testworld.Actor {
		t.Helper()
		actor, err := resolveApplicationTestActor(ctx, world.OpenPlatform, token.AccessToken)
		must(t, err)
		if !actor.IsApplication() || actor.MemberID != "" {
			t.Fatal("resolved application identity contains a human member")
		}
		actor.RequestID = "application-integration"
		return actor
	}
	_, err = world.OpenPlatform.IssueApplicationToken(ctx, first.Installation.TenantID, first.ClientID, second.ClientSecret, full)
	requireDomainError(t, err, http.StatusUnauthorized, "invalid_client")
	_, err = world.OpenPlatform.IssueApplicationToken(ctx, second.Installation.TenantID, second.ClientID, second.ClientSecret, full)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_scope")
	firstToken := issue(first, nil)
	secondToken := issue(second, nil)
	narrowToken := issue(first, []string{projectsRead})
	if !slices.Equal(strings.Fields(firstToken.Scope), []string{projectsRead, itemsRead, itemsWrite}) ||
		!slices.Equal(strings.Fields(secondToken.Scope), readOnly) || narrowToken.Scope != projectsRead {
		t.Fatal("issued scopes did not match tenant authorization and requested narrowing")
	}
	firstActor, secondActor, narrowActor := resolve(firstToken), resolve(secondToken), resolve(narrowToken)
	if firstActor.TenantID != owner.TenantID || secondActor.TenantID != otherOwner.TenantID ||
		firstActor.AppID != sharedApp.ID || secondActor.AppID != sharedApp.ID ||
		firstActor.InstallationID != first.Installation.ID || secondActor.InstallationID != second.Installation.ID {
		t.Fatal("resolved application identities were not scoped to their installations")
	}
	identity, err := world.OpenPlatform.ApplicationIdentity(ctx, testBearer(narrowActor))
	must(t, err)
	if identity.Kind != "application" || identity.ApplicationID != sharedApp.ID || identity.InstallationID != first.Installation.ID ||
		identity.TenantID != owner.TenantID || !slices.Equal(identity.Scopes, []string{projectsRead}) {
		t.Fatalf("application identity omitted its installation or reported scopes outside the token: %+v", identity)
	}
	for _, test := range []struct {
		actor     testworld.Actor
		projectID string
	}{{firstActor, project.ID}, {narrowActor, project.ID}, {secondActor, otherProject.ID}} {
		projects, err := world.Definition.Projects(ctx, definitionActorForAPITest(t, test.actor))
		must(t, err)
		if len(projects) != 1 || projects[0].ID != test.projectID {
			t.Fatalf("project catalog leaked projects: %+v", projects)
		}
	}
	_, err = world.WorkItems.Record(ctx, workItemActorForAPITest(t, secondActor), otherProject.ID, otherHuman.ID)
	must(t, err)
	_, err = world.WorkItems.Record(ctx, workItemActorForAPITest(t, secondActor), project.ID, human.ID)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	_, err = world.WorkItems.Record(ctx, workItemActorForAPITest(t, firstActor), deniedProject.ID, human.ID)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	_, err = world.WorkItems.Record(ctx, workItemActorForAPITest(t, narrowActor), project.ID, human.ID)
	requireDomainError(t, err, http.StatusForbidden, "insufficient_scope")
	createForm, err := world.WorkItems.CreateRecordForm(ctx, workItemActorForAPITest(t, firstActor), project.ID, "delivery")
	must(t, err)
	if createForm.Context != "create" || createForm.CanAssignRoles || len(createForm.Fields) == 0 {
		t.Fatalf("application did not get the permitted creation form: %+v", createForm)
	}
	_, err = world.WorkItems.CreateRecordForm(ctx, workItemActorForAPITest(t, secondActor), otherProject.ID, "delivery")
	requireDomainError(t, err, http.StatusForbidden, "insufficient_scope")
	_, err = world.WorkItems.RecordDetailForm(ctx, workItemActorForAPITest(t, narrowActor), project.ID, human.ID)
	requireDomainError(t, err, http.StatusForbidden, "insufficient_scope")
	detailForm, err := world.WorkItems.RecordDetailForm(ctx, workItemActorForAPITest(t, secondActor), otherProject.ID, otherHuman.ID)
	must(t, err)
	if detailForm.Context != "detail" || detailForm.CanAssignRoles || len(detailForm.Fields) == 0 ||
		slices.ContainsFunc(detailForm.Fields, func(field workitemmodel.RecordFormField) bool { return !field.ReadOnly }) {
		t.Fatalf("read-only app received edit capabilities: %+v", detailForm)
	}
	otherHuman, err = world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, otherOwner), otherProject.ID, otherHuman.ID, lifecycleFixtureRevision(t, world, otherOwner, otherProject.ID, otherHuman.ID), true)
	must(t, err)
	_, err = world.WorkItems.RecordDetailForm(ctx, workItemActorForAPITest(t, secondActor), otherProject.ID, otherHuman.ID)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	otherHuman, err = world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, otherOwner), otherProject.ID, otherHuman.ID, lifecycleFixtureRevision(t, world, otherOwner, otherProject.ID, otherHuman.ID), false)
	must(t, err)
	_, err = createAPITestRecord(t, world.WorkItems, ctx, secondActor, otherProject.ID, workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "令牌不能新增"}, "app-replay")
	requireDomainError(t, err, http.StatusForbidden, "insufficient_scope")
	_, err = world.OpenPlatform.CreateApplication(ctx, identityTestSubject(t, firstActor), firstActor.RequestID, sharedInput)
	requireDomainError(t, err, http.StatusForbidden, "tenant_admin_required")
	mixed, err := authz.NewDelegatedSubject(identityTestSubject(t, firstActor), identityTestSubject(t, owner))
	must(t, err)
	_, err = world.OpenPlatform.Applications(ctx, mixed)
	requireDomainError(t, err, http.StatusForbidden, "tenant_admin_required")
	_, err = world.Identity.TenantMembers(ctx, mixed)
	requireDomainError(t, err, http.StatusForbidden, "tenant_admin_required")
	_, err = world.OpenPlatform.RotateApplicationSecret(ctx, mixed, firstActor.RequestID, first.Installation.ID)
	requireDomainError(t, err, http.StatusForbidden, "tenant_admin_required")
	err = world.OpenPlatform.RemoveApplicationProjectGrant(ctx, mixed, firstActor.RequestID, first.Installation.ID, project.ID)
	requireDomainError(t, err, http.StatusForbidden, "tenant_admin_required")
	_, err = world.Identity.MemberAccessTokens(ctx, mixed, owner.MemberID)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")

	creation := workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "应用创建的工作项", WorkflowID: "delivery-flow",
		Values: map[string]json.RawMessage{"extended": json.RawMessage("false")}}
	const replayKey = "app-test-human-record"
	created, err := createAPITestRecord(t, world.WorkItems, ctx, firstActor, project.ID, creation, replayKey)
	must(t, err)
	if created.ID == human.ID || !created.HasNodeFlow || created.Status != "draft" || len(created.RoleAssignments) != 0 {
		t.Fatalf("app creation inherited a member replay, member assignment or changed flow initialization: %+v", created)
	}
	replayed, err := createAPITestRecord(t, world.WorkItems, ctx, firstActor, project.ID, creation, replayKey)
	must(t, err)
	createdJSON, err := json.Marshal(created)
	must(t, err)
	replayedJSON, err := json.Marshal(replayed)
	must(t, err)
	if !bytes.Equal(replayedJSON, createdJSON) {
		t.Fatalf("same installation could not replay its own record creation: first=%+v replay=%+v", created, replayed)
	}
	private, err := world.OpenPlatform.InstallApplication(ctx, identityTestSubject(t, owner), owner.RequestID, openplatformbiz.InstallApplicationInput{ApplicationID: privateApp.ID, Scopes: full})
	must(t, err)
	_, err = world.OpenPlatform.PutApplicationProjectGrant(ctx, identityTestSubject(t, owner), owner.RequestID, private.Installation.ID, project.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "editor", AutomationAssign: false})
	must(t, err)
	privateActor := resolve(issue(private, nil))
	privateCreated, err := createAPITestRecord(t, world.WorkItems, ctx, privateActor, project.ID, creation, replayKey)
	must(t, err)
	if privateCreated.ID == created.ID || privateCreated.ID == human.ID {
		t.Fatal("idempotency result crossed an actor boundary inside a granted project")
	}
	for _, input := range []workitemmodel.CreateWorkItemInput{
		{AssigneeIDs: []string{owner.MemberID}}, {RoleAssignments: map[string][]string{"lead": {owner.MemberID}}},
	} {
		input.TypeID, input.Title = "delivery", "禁止应用代替成员写入的字段"
		_, err = createAPITestRecord(t, world.WorkItems, ctx, firstActor, project.ID, input, "")
		requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	}
	title := "应用更新后的标题"
	updated, err := updateAPITestRecord(t, world.WorkItems, ctx, firstActor, project.ID, created.ID, workitemtx.UpdateRecordTxInput{
		Revision: created.Revision, Title: &title, Values: map[string]json.RawMessage{"extended": json.RawMessage("true")},
	})
	must(t, err)
	if updated.Title != title || string(updated.Values["extended"]) != "true" || updated.Revision != created.Revision+1 || updated.Status != created.Status {
		t.Fatalf("ordinary application patch changed state or missed requested fields: %+v", updated)
	}
	task, err := createAPITestRecord(t, world.WorkItems, ctx, firstActor, project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "app-task", Title: "应用排期的子任务", OwnerID: human.ID, Schedule: &workitemmodel.Schedule{StartDate: "2026-11-25"},
	}, "")
	must(t, err)
	if task.OwnerID != human.ID || task.Schedule == nil || task.Schedule.StartDate != "2026-11-25" {
		t.Fatalf("application task lost its owner or schedule: %+v", task)
	}
	task, err = updateAPITestRecord(t, world.WorkItems, ctx, firstActor, project.ID, task.ID, workitemtx.UpdateRecordTxInput{
		Revision: task.Revision, Schedule: &workitemmodel.Schedule{StartDate: "2026-11-26"},
	})
	must(t, err)
	if task.Schedule == nil || task.Schedule.StartDate != "2026-11-26" || task.OwnerID != human.ID {
		t.Fatalf("application schedule update lost its task owner or dates: %+v", task)
	}
	status := "released"
	for _, input := range []workitemtx.UpdateRecordTxInput{
		{Status: &status}, {AssigneeIDs: []string{owner.MemberID}}, {RoleAssignments: map[string][]string{"lead": {owner.MemberID}}},
		{TransitionValues: map[string]json.RawMessage{"extended": json.RawMessage("true")}},
	} {
		input.Revision = human.Revision
		_, err = updateAPITestRecord(t, world.WorkItems, ctx, firstActor, project.ID, human.ID, input)
		requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	}
	_, err = world.Nodes.RecordNodeFlow(ctx, workItemActorForAPITest(t, firstActor), project.ID, human.ID)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	_, err = world.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, firstActor), project.ID, human.ID, "intake", workitemmodel.RecordNodeActionInput{
		Revision: mismatchedApplicationNodeRevision, Attempt: 1, Action: "confirm", Values: map[string]json.RawMessage{"extended": json.RawMessage("true")},
	})
	requireStatus(t, err, http.StatusForbidden)
	_, err = world.WorkItems.RecordHistory(ctx, workItemActorForAPITest(t, firstActor), project.ID, human.ID, workitemmodel.RecordPageQuery{})
	requireStatus(t, err, http.StatusForbidden)
	unchanged, err := world.WorkItems.Record(ctx, workItemActorForAPITest(t, owner), project.ID, human.ID)
	must(t, err)
	if unchanged.Revision != human.Revision || unchanged.Status != human.Status || !reflect.DeepEqual(unchanged.RoleAssignments, human.RoleAssignments) {
		t.Fatalf("rejected app writes modified a human workflow: %+v", unchanged)
	}
	assertApplicationAudit(t, db, world, owner, firstActor, project.ID, created.ID)
	assertApplicationCredentialDigests(t, db, world, owner, first, firstToken)
	narrowDigest := sha256.Sum256([]byte(narrowToken.AccessToken))
	_, err = db.ExecContext(ctx, `UPDATE application_access_tokens SET expires_at = clock_timestamp() - interval '1 second' WHERE digest = $1`, narrowDigest[:])
	must(t, err)
	_, err = resolveApplicationTestActor(ctx, world.OpenPlatform, narrowToken.AccessToken)
	requireDomainError(t, err, http.StatusUnauthorized, "invalid_token")
	_, err = world.Definition.Projects(ctx, definitionActorForAPITest(t, narrowActor))
	requireDomainError(t, err, http.StatusUnauthorized, "invalid_token")

	_, err = world.OpenPlatform.PutApplicationProjectGrant(ctx, identityTestSubject(t, owner), owner.RequestID, first.Installation.ID, project.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "viewer", AutomationAssign: false})
	must(t, err)
	_, err = world.WorkItems.Record(ctx, workItemActorForAPITest(t, firstActor), project.ID, human.ID)
	must(t, err)
	_, err = createAPITestRecord(t, world.WorkItems, ctx, firstActor, project.ID, creation, replayKey)
	requireDomainError(t, err, http.StatusForbidden, "project_read_only")
	must(t, world.OpenPlatform.RemoveApplicationProjectGrant(ctx, identityTestSubject(t, owner), owner.RequestID, first.Installation.ID, project.ID))
	_, err = world.WorkItems.Record(ctx, workItemActorForAPITest(t, firstActor), project.ID, human.ID)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	_, err = world.WorkItems.Record(ctx, workItemActorForAPITest(t, privateActor), project.ID, human.ID)
	must(t, err)
	_, err = world.WorkItems.Record(ctx, workItemActorForAPITest(t, secondActor), otherProject.ID, otherHuman.ID)
	must(t, err)
	_, err = world.OpenPlatform.PutApplicationProjectGrant(ctx, identityTestSubject(t, owner), owner.RequestID, first.Installation.ID, project.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "editor", AutomationAssign: false})
	must(t, err)

	_, err = db.ExecContext(ctx, `ALTER TABLE application_management_audit ADD CONSTRAINT reject_application_rotation
	  CHECK (event_type <> 'application.secret_rotated') NOT VALID`)
	must(t, err)
	_, rotationErr := world.OpenPlatform.RotateApplicationSecret(ctx, identityTestSubject(t, owner), owner.RequestID, first.Installation.ID)
	_, err = db.ExecContext(ctx, `ALTER TABLE application_management_audit DROP CONSTRAINT reject_application_rotation`)
	must(t, err)
	if rotationErr == nil {
		t.Fatal("expected credential rotation to reject a failed management audit write")
	}
	_, err = world.WorkItems.Record(ctx, workItemActorForAPITest(t, firstActor), project.ID, human.ID)
	must(t, err)
	issue(first, nil)

	rotated, err := world.OpenPlatform.RotateApplicationSecret(ctx, identityTestSubject(t, owner), owner.RequestID, first.Installation.ID)
	must(t, err)
	if rotated.ClientID != first.ClientID || rotated.ClientSecret == first.ClientSecret ||
		rotated.Installation.CredentialRevision != first.Installation.CredentialRevision+1 {
		t.Fatal("secret rotation did not retain installation or increment credential revision")
	}
	_, err = world.OpenPlatform.IssueApplicationToken(ctx, first.Installation.TenantID, first.ClientID, first.ClientSecret, nil)
	requireDomainError(t, err, http.StatusUnauthorized, "invalid_client")
	_, err = resolveApplicationTestActor(ctx, world.OpenPlatform, firstToken.AccessToken)
	requireDomainError(t, err, http.StatusUnauthorized, "invalid_token")
	_, err = world.WorkItems.Record(ctx, workItemActorForAPITest(t, firstActor), project.ID, human.ID)
	requireDomainError(t, err, http.StatusUnauthorized, "invalid_token")
	rotatedToken := issue(rotated, nil)
	rotatedActor := resolve(rotatedToken)
	stillReplay, err := createAPITestRecord(t, world.WorkItems, ctx, rotatedActor, project.ID, creation, replayKey)
	must(t, err)
	if stillReplay.ID != created.ID {
		t.Fatal("credential rotation changed the idempotency namespace of the installation")
	}
	must(t, world.OpenPlatform.UninstallApplication(ctx, identityTestSubject(t, owner), owner.RequestID, first.Installation.ID))
	_, err = resolveApplicationTestActor(ctx, world.OpenPlatform, rotatedToken.AccessToken)
	requireDomainError(t, err, http.StatusUnauthorized, "invalid_token")
	_, err = world.WorkItems.Record(ctx, workItemActorForAPITest(t, rotatedActor), project.ID, human.ID)
	requireDomainError(t, err, http.StatusUnauthorized, "invalid_token")
	_, err = world.OpenPlatform.IssueApplicationToken(ctx, rotated.Installation.TenantID, rotated.ClientID, rotated.ClientSecret, nil)
	requireDomainError(t, err, http.StatusUnauthorized, "invalid_client")
	_, err = world.WorkItems.Record(ctx, workItemActorForAPITest(t, secondActor), otherProject.ID, otherHuman.ID)
	must(t, err)
	reinstalled, err := world.OpenPlatform.InstallApplication(ctx, identityTestSubject(t, owner), owner.RequestID, openplatformbiz.InstallApplicationInput{ApplicationID: sharedApp.ID, Scopes: full})
	must(t, err)
	if reinstalled.Installation.ID == first.Installation.ID {
		t.Fatal("reinstallation reused the revoked installation identity")
	}
	reinstalledActor := resolve(issue(reinstalled, nil))
	_, err = world.WorkItems.Record(ctx, workItemActorForAPITest(t, reinstalledActor), project.ID, human.ID)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	_, err = world.OpenPlatform.PutApplicationProjectGrant(ctx, identityTestSubject(t, owner), owner.RequestID, reinstalled.Installation.ID, project.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "editor", AutomationAssign: false})
	must(t, err)
	newIdentityCreated, err := createAPITestRecord(t, world.WorkItems, ctx, reinstalledActor, project.ID, creation, replayKey)
	must(t, err)
	if newIdentityCreated.ID == created.ID || newIdentityCreated.ID == privateCreated.ID {
		t.Fatal("a new installation reused the revoked actor's idempotency result")
	}
	assertApplicationAudit(t, db, world, owner, firstActor, project.ID, created.ID)
}

func assertApplicationAudit(t *testing.T, db *sql.DB, world *projectfixture.World, owner, app testworld.Actor, projectID, recordID string) {
	t.Helper()
	ctx := t.Context()
	var events, correctActors int
	must(t, db.QueryRowContext(ctx, `SELECT count(*), count(*) FILTER (WHERE a.actor_member_id IS NULL
	  AND a.actor_application_id = $4 AND a.actor_installation_id = $5
	  AND e.payload->'actor' = jsonb_build_object('kind','application','applicationId',$4::text,'installationId',$5::text))
	  FROM audit_events a JOIN event_outbox e ON e.event_id = a.id
	  WHERE a.tenant_id = $1 AND a.project_id = $2 AND a.resource_id = $3`, owner.TenantID, projectID, recordID,
		app.AppID, app.InstallationID).Scan(&events, &correctActors))
	if events != 3 || correctActors != events {
		t.Fatalf("expected exactly the create, node activation and update events under the installation identity, got %d/%d", correctActors, events)
	}
	history, err := world.WorkItems.RecordHistory(ctx, workItemActorForAPITest(t, owner), projectID, recordID, workitemmodel.RecordPageQuery{})
	must(t, err)
	if len(history.Items) != events {
		t.Fatalf("human history cannot see all application writes: %+v", history.Items)
	}
	for _, event := range history.Items {
		actor := event.Actor
		if actor.Kind != "application" || actor.Name == "" || actor.ID != app.InstallationID ||
			actor.ApplicationID != app.AppID || actor.InstallationID != app.InstallationID {
			t.Fatalf("human history omitted application actor attribution: %+v", actor)
		}
	}
}

func assertApplicationCredentialDigests(t *testing.T, db *sql.DB, world *projectfixture.World, actor testworld.Actor,
	credential openplatformbiz.ApplicationInstallationCredential, token openplatformbiz.ApplicationAccessToken) {
	t.Helper()
	ctx := t.Context()
	var secretSize, tokenSize int
	var installationJSON, tokenJSON, managementAuditJSON string
	var expiry time.Time
	must(t, db.QueryRowContext(ctx, `SELECT octet_length(secret_digest), row_to_json(installation)::text
	  FROM application_installations installation WHERE id = $1`, credential.Installation.ID).Scan(&secretSize, &installationJSON))
	digest := sha256.Sum256([]byte(token.AccessToken))
	must(t, db.QueryRowContext(ctx, `SELECT octet_length(digest), expires_at, row_to_json(access_token)::text
	  FROM application_access_tokens access_token WHERE digest = $1`, digest[:]).Scan(&tokenSize, &expiry, &tokenJSON))
	must(t, db.QueryRowContext(ctx, `SELECT COALESCE(jsonb_agg(to_jsonb(audit)), '[]'::jsonb)::text FROM application_management_audit audit
	  WHERE tenant_id = $1 AND installation_id = $2`, actor.TenantID, credential.Installation.ID).Scan(&managementAuditJSON))
	if remaining := time.Until(expiry); secretSize != 32 || tokenSize != 32 || remaining < 14*time.Minute || remaining > 16*time.Minute {
		t.Fatalf("unexpected stored digest sizes or token lifetime: %d/%d/%s", secretSize, tokenSize, remaining)
	}
	installations, err := world.OpenPlatform.ApplicationInstallations(ctx, identityTestSubject(t, actor))
	must(t, err)
	listed, err := json.Marshal(installations)
	must(t, err)
	for _, value := range []string{installationJSON, tokenJSON, managementAuditJSON, string(listed)} {
		if strings.Contains(value, credential.ClientSecret) || strings.Contains(value, token.AccessToken) {
			t.Fatal("application registry or storage exposes raw credentials")
		}
	}
}

func createApplicationNodeProject(t *testing.T, world *projectfixture.World, owner testworld.Actor, name string) (definitionmodel.Project, workitemmodel.Record) {
	t.Helper()
	ctx := t.Context()
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, owner), name)
	must(t, err)
	config := projectfixture.NodeFlowDefinition()
	config.Types = append(config.Types, configmodel.ProjectWorkItemType{ID: "app-task", Key: "app-task", Name: "计划任务", IsTask: true})
	template := publishAPITestTemplate(t, world, owner, space.ID, config)
	project, err := createAPITestProjectFromTemplate(t, ctx, world, owner, configmodel.CreateProjectInput{Name: name, SpaceID: space.ID}, template)
	must(t, err)
	item, err := createAPITestRecord(t, world.WorkItems, ctx, owner, project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "delivery", Title: "人类成员创建的工作项", RoleAssignments: map[string][]string{"lead": {owner.MemberID}},
	}, "app-test-human-record")
	must(t, err)
	return project, item
}

const mismatchedApplicationNodeRevision workitemmodel.RecordNodeRevision = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"

func resolveApplicationTestActor(ctx context.Context, service *openplatform.Service, rawToken string) (testworld.Actor, error) {
	bearer, err := service.ResolveApplicationToken(ctx, rawToken)
	if err != nil {
		return testworld.Actor{}, err
	}
	return testworld.ObserveActor(bearer.Subject(), bearer, "application-integration"), nil
}
