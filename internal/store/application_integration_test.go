package store_test

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/openplatformfixture"
)

func exerciseApplicationIdentity(t *testing.T, db *sql.DB, repo *store.Store, owner store.Principal) {
	t.Helper()
	ctx := t.Context()
	otherOwner := otherTenantAdmin(t, db)
	otherOwner.RequestID = "foreign-tenant-admin"
	projectMember := store.Principal{TenantID: owner.TenantID, MemberID: "zhou", RequestID: "project-member"}
	project, human := createApplicationNodeProject(t, repo, owner, "第一租户的流程项目")
	otherProject, otherHuman := createApplicationNodeProject(t, repo, otherOwner, "第二租户的流程项目")
	deniedProject, _ := createApplicationNodeProject(t, repo, owner, "同租户未授权项目")
	_, err := definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), project.ID, projectMember.MemberID, "admin")
	must(t, err)
	const (
		projectsRead = "projects:read"
		itemsRead    = "work_items:read"
		itemsWrite   = "work_items:write"
	)
	full := []string{projectsRead, itemsRead, itemsWrite}
	readOnly := []string{projectsRead, itemsRead}
	sharedInput := openplatformfixture.CreateApplicationInput{Name: "跨租户部署应用", Visibility: "shared", Scopes: full}
	_, err = openPlatformTestService(repo).CreateApplication(ctx, openPlatformSubject(projectMember), projectMember.RequestID, sharedInput)
	requireStatus(t, err, http.StatusForbidden)
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, owner.TenantID, owner.MemberID))
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, otherOwner.TenantID, otherOwner.MemberID))
	sharedApp, err := openPlatformTestService(repo).CreateApplication(ctx, openPlatformSubject(owner), owner.RequestID, sharedInput)
	must(t, err)
	privateApp, err := openPlatformTestService(repo).CreateApplication(ctx, openPlatformSubject(owner), owner.RequestID, openplatformfixture.CreateApplicationInput{Name: "租户内部应用", Scopes: full})
	must(t, err)
	foreignCatalog, err := openPlatformTestService(repo).Applications(ctx, openPlatformSubject(otherOwner))
	must(t, err)
	if len(foreignCatalog) != 0 {
		t.Fatalf("owned application catalog listed foreign definitions: %+v", foreignCatalog)
	}
	_, err = openPlatformTestService(repo).InstallApplication(ctx, openPlatformSubject(projectMember), projectMember.RequestID, openplatformfixture.InstallApplicationInput{ApplicationID: sharedApp.ID, Scopes: full})
	requireStatus(t, err, http.StatusForbidden)
	_, err = openPlatformTestService(repo).InstallApplication(ctx, openPlatformSubject(otherOwner), otherOwner.RequestID, openplatformfixture.InstallApplicationInput{ApplicationID: privateApp.ID, Scopes: readOnly})
	requireStatus(t, err, http.StatusNotFound)
	_, err = openPlatformTestService(repo).InstallApplication(ctx, openPlatformSubject(otherOwner), otherOwner.RequestID, openplatformfixture.InstallApplicationInput{ApplicationID: sharedApp.ID, Scopes: []string{"invalid:scope"}})
	requireStatus(t, err, http.StatusBadRequest)
	first, err := openPlatformTestService(repo).InstallApplication(ctx, openPlatformSubject(owner), owner.RequestID, openplatformfixture.InstallApplicationInput{ApplicationID: sharedApp.ID, Scopes: full})
	must(t, err)
	second, err := openPlatformTestService(repo).InstallApplication(ctx, openPlatformSubject(otherOwner), otherOwner.RequestID, openplatformfixture.InstallApplicationInput{ApplicationID: sharedApp.ID, Scopes: readOnly})
	must(t, err)
	if first.Installation.ID == second.Installation.ID || first.ClientID == second.ClientID || first.ClientSecret == second.ClientSecret ||
		first.ClientID == "" || first.ClientSecret == "" || second.ClientID == "" || second.ClientSecret == "" {
		t.Fatal("shared application did not issue independent installation credentials")
	}
	_, err = openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(projectMember), projectMember.RequestID, first.Installation.ID, project.ID, "editor")
	requireDomainError(t, err, http.StatusForbidden, "tenant_admin_required")
	_, err = openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(owner), owner.RequestID, first.Installation.ID, otherProject.ID, "editor")
	requireStatus(t, err, http.StatusNotFound)
	_, err = openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(otherOwner), otherOwner.RequestID, first.Installation.ID, otherProject.ID, "editor")
	requireStatus(t, err, http.StatusNotFound)
	_, err = openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(owner), owner.RequestID, first.Installation.ID, project.ID, "admin")
	requireStatus(t, err, http.StatusBadRequest)
	_, err = openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(owner), owner.RequestID, first.Installation.ID, project.ID, "editor")
	must(t, err)
	_, err = openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(otherOwner), otherOwner.RequestID, second.Installation.ID, otherProject.ID, "editor")
	must(t, err)
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, projectMember.TenantID, projectMember.MemberID))
	_, err = openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(projectMember), projectMember.RequestID, first.Installation.ID, deniedProject.ID, "editor")
	requireStatus(t, err, http.StatusNotFound)
	grants, err := openPlatformTestService(repo).ApplicationProjectGrants(ctx, openPlatformSubject(owner), first.Installation.ID)
	must(t, err)
	if len(grants) != 1 || grants[0].ProjectID != project.ID || grants[0].Role != "editor" {
		t.Fatalf("unexpected first-tenant grants: %+v", grants)
	}
	_, err = openPlatformTestService(repo).ApplicationProjectGrants(ctx, openPlatformSubject(owner), second.Installation.ID)
	requireDomainError(t, err, http.StatusNotFound, "application_installation_not_found")

	issue := func(credential openplatformfixture.ApplicationInstallationCredential, scopes []string) openplatformfixture.ApplicationAccessToken {
		t.Helper()
		token, err := openPlatformTestService(repo).IssueApplicationToken(ctx, credential.ClientID, credential.ClientSecret, scopes)
		must(t, err)
		if token.AccessToken == "" || token.AccessToken == credential.ClientSecret || token.TokenType != "Bearer" || token.ExpiresIn != 900 {
			t.Fatal("unexpected access token metadata")
		}
		return token
	}
	resolve := func(token openplatformfixture.ApplicationAccessToken) store.Principal {
		t.Helper()
		actor, err := resolveOpenPlatformTestPrincipal(ctx, repo, token.AccessToken)
		must(t, err)
		if !actor.IsApplication() || actor.MemberID != "" {
			t.Fatal("resolved application identity contains a human member")
		}
		actor.RequestID = "application-integration"
		return actor
	}
	_, err = openPlatformTestService(repo).IssueApplicationToken(ctx, first.ClientID, second.ClientSecret, full)
	requireDomainError(t, err, http.StatusUnauthorized, "invalid_client")
	_, err = openPlatformTestService(repo).IssueApplicationToken(ctx, second.ClientID, second.ClientSecret, full)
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
	identity, err := openPlatformTestService(repo).ApplicationIdentity(ctx, openPlatformBearer(narrowActor))
	must(t, err)
	if identity.Kind != "application" || identity.ApplicationID != sharedApp.ID || identity.InstallationID != first.Installation.ID ||
		identity.TenantID != owner.TenantID || !slices.Equal(identity.Scopes, []string{projectsRead}) {
		t.Fatalf("application identity omitted its installation or reported scopes outside the token: %+v", identity)
	}
	for _, test := range []struct {
		actor     store.Principal
		projectID string
	}{{firstActor, project.ID}, {narrowActor, project.ID}, {secondActor, otherProject.ID}} {
		projects, err := definitionServiceForTest(repo).Projects(ctx, definitionActorForTest(test.actor))
		must(t, err)
		if len(projects) != 1 || projects[0].ID != test.projectID {
			t.Fatalf("project catalog leaked projects: %+v", projects)
		}
	}
	_, err = readWorkItemRecord(repo, ctx, secondActor, otherProject.ID, otherHuman.ID)
	must(t, err)
	_, err = readWorkItemRecord(repo, ctx, secondActor, project.ID, human.ID)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	_, err = readWorkItemRecord(repo, ctx, firstActor, deniedProject.ID, human.ID)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	_, err = readWorkItemRecord(repo, ctx, narrowActor, project.ID, human.ID)
	requireDomainError(t, err, http.StatusForbidden, "insufficient_scope")
	createForm, err := readWorkItemCreateRecordForm(repo, ctx, firstActor, project.ID, "delivery")
	must(t, err)
	if createForm.Context != "create" || createForm.CanAssignRoles || len(createForm.Fields) == 0 {
		t.Fatalf("application did not get the permitted creation form: %+v", createForm)
	}
	_, err = readWorkItemCreateRecordForm(repo, ctx, secondActor, otherProject.ID, "delivery")
	requireDomainError(t, err, http.StatusForbidden, "insufficient_scope")
	_, err = readWorkItemRecordDetailForm(repo, ctx, narrowActor, project.ID, human.ID)
	requireDomainError(t, err, http.StatusForbidden, "insufficient_scope")
	detailForm, err := readWorkItemRecordDetailForm(repo, ctx, secondActor, otherProject.ID, otherHuman.ID)
	must(t, err)
	if detailForm.Context != "detail" || detailForm.CanAssignRoles || len(detailForm.Fields) == 0 ||
		slices.ContainsFunc(detailForm.Fields, func(field store.RecordFormField) bool { return !field.ReadOnly }) {
		t.Fatalf("read-only app received edit capabilities: %+v", detailForm)
	}
	otherHuman, err = setWorkItemArchived(repo, ctx, otherOwner, otherProject.ID, otherHuman.ID, lifecycleFixtureRevision(t, repo, otherOwner, otherProject.ID, otherHuman.ID), true)
	must(t, err)
	_, err = readWorkItemRecordDetailForm(repo, ctx, secondActor, otherProject.ID, otherHuman.ID)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	otherHuman, err = setWorkItemArchived(repo, ctx, otherOwner, otherProject.ID, otherHuman.ID, lifecycleFixtureRevision(t, repo, otherOwner, otherProject.ID, otherHuman.ID), false)
	must(t, err)
	_, err = createRecordForTest(repo, ctx, secondActor, otherProject.ID, store.CreateRecordInput{TypeID: "delivery", Title: "令牌不能新增"}, "app-replay")
	requireDomainError(t, err, http.StatusForbidden, "insufficient_scope")
	_, err = openPlatformTestService(repo).CreateApplication(ctx, openPlatformSubject(firstActor), firstActor.RequestID, sharedInput)
	requireDomainError(t, err, http.StatusForbidden, "tenant_admin_required")
	mixed := firstActor
	mixed.MemberID = owner.MemberID
	_, err = openPlatformTestService(repo).Applications(ctx, openPlatformSubject(mixed))
	requireDomainError(t, err, http.StatusForbidden, "tenant_admin_required")
	_, err = identityServiceForTest(repo).TenantMembers(ctx, identitySubjectForTest(mixed))
	requireDomainError(t, err, http.StatusForbidden, "tenant_admin_required")
	_, err = openPlatformTestService(repo).RotateApplicationSecret(ctx, openPlatformSubject(mixed), mixed.RequestID, first.Installation.ID)
	requireDomainError(t, err, http.StatusForbidden, "tenant_admin_required")
	err = openPlatformTestService(repo).RemoveApplicationProjectGrant(ctx, openPlatformSubject(mixed), mixed.RequestID, first.Installation.ID, project.ID)
	requireDomainError(t, err, http.StatusForbidden, "tenant_admin_required")
	_, err = identityServiceForTest(repo).MemberAccessTokens(ctx, identitySubjectForTest(mixed), owner.MemberID)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")

	creation := store.CreateRecordInput{TypeID: "delivery", Title: "应用创建的工作项", WorkflowID: "delivery-flow",
		Values: map[string]json.RawMessage{"extended": json.RawMessage("false")}}
	const replayKey = "app-test-human-record"
	created, err := createRecordForTest(repo, ctx, firstActor, project.ID, creation, replayKey)
	must(t, err)
	if created.ID == human.ID || !created.HasNodeFlow || created.Status != "draft" || len(created.RoleAssignments) != 0 {
		t.Fatalf("app creation inherited a member replay, member assignment or changed flow initialization: %+v", created)
	}
	replayed, err := createRecordForTest(repo, ctx, firstActor, project.ID, creation, replayKey)
	must(t, err)
	createdJSON, err := json.Marshal(created)
	must(t, err)
	replayedJSON, err := json.Marshal(replayed)
	must(t, err)
	if !bytes.Equal(replayedJSON, createdJSON) {
		t.Fatalf("same installation could not replay its own record creation: first=%+v replay=%+v", created, replayed)
	}
	private, err := openPlatformTestService(repo).InstallApplication(ctx, openPlatformSubject(owner), owner.RequestID, openplatformfixture.InstallApplicationInput{ApplicationID: privateApp.ID, Scopes: full})
	must(t, err)
	_, err = openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(owner), owner.RequestID, private.Installation.ID, project.ID, "editor")
	must(t, err)
	privateActor := resolve(issue(private, nil))
	privateCreated, err := createRecordForTest(repo, ctx, privateActor, project.ID, creation, replayKey)
	must(t, err)
	if privateCreated.ID == created.ID || privateCreated.ID == human.ID {
		t.Fatal("idempotency result crossed an actor boundary inside a granted project")
	}
	for _, input := range []store.CreateRecordInput{
		{AssigneeIDs: []string{owner.MemberID}}, {RoleAssignments: map[string][]string{"lead": {owner.MemberID}}},
	} {
		input.TypeID, input.Title = "delivery", "禁止应用代替成员写入的字段"
		_, err = createRecordForTest(repo, ctx, firstActor, project.ID, input, "")
		requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	}
	title := "应用更新后的标题"
	updated, err := updateRecordForTest(repo, ctx, firstActor, project.ID, created.ID, store.UpdateRecordInput{
		Revision: created.Revision, Title: &title, Values: map[string]json.RawMessage{"extended": json.RawMessage("true")},
	})
	must(t, err)
	if updated.Title != title || string(updated.Values["extended"]) != "true" || updated.Revision != created.Revision+1 || updated.Status != created.Status {
		t.Fatalf("ordinary application patch changed state or missed requested fields: %+v", updated)
	}
	task, err := createRecordForTest(repo, ctx, firstActor, project.ID, store.CreateRecordInput{
		TypeID: "app-task", Title: "应用排期的子任务", OwnerID: human.ID, Schedule: &store.Schedule{StartDate: "2026-11-25"},
	}, "")
	must(t, err)
	if task.OwnerID != human.ID || task.Schedule == nil || task.Schedule.StartDate != "2026-11-25" {
		t.Fatalf("application task lost its owner or schedule: %+v", task)
	}
	task, err = updateRecordForTest(repo, ctx, firstActor, project.ID, task.ID, store.UpdateRecordInput{
		Revision: task.Revision, Schedule: &store.Schedule{StartDate: "2026-11-26"},
	})
	must(t, err)
	if task.Schedule == nil || task.Schedule.StartDate != "2026-11-26" || task.OwnerID != human.ID {
		t.Fatalf("application schedule update lost its task owner or dates: %+v", task)
	}
	status := "released"
	for _, input := range []store.UpdateRecordInput{
		{Status: &status}, {AssigneeIDs: []string{owner.MemberID}}, {RoleAssignments: map[string][]string{"lead": {owner.MemberID}}},
		{TransitionValues: map[string]json.RawMessage{"extended": json.RawMessage("true")}},
	} {
		input.Revision = human.Revision
		_, err = updateRecordForTest(repo, ctx, firstActor, project.ID, human.ID, input)
		requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	}
	_, err = repo.RecordNodeFlow(ctx, firstActor, project.ID, human.ID)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	_, err = repo.ActOnRecordNode(ctx, firstActor, project.ID, human.ID, "intake", store.RecordNodeActionInput{
		Revision: unrelatedNodeFixtureRevision, Attempt: 1, Action: "confirm", Values: map[string]json.RawMessage{"extended": json.RawMessage("true")},
	})
	requireStatus(t, err, http.StatusForbidden)
	_, err = readWorkItemRecordHistory(repo, ctx, firstActor, project.ID, human.ID, store.RecordPageQuery{})
	requireStatus(t, err, http.StatusForbidden)
	unchanged, err := readWorkItemRecord(repo, ctx, owner, project.ID, human.ID)
	must(t, err)
	if unchanged.Revision != human.Revision || unchanged.Status != human.Status || !reflect.DeepEqual(unchanged.RoleAssignments, human.RoleAssignments) {
		t.Fatalf("rejected app writes modified a human workflow: %+v", unchanged)
	}
	assertApplicationAudit(t, db, repo, owner, firstActor, project.ID, created.ID)
	assertApplicationCredentialDigests(t, db, repo, owner, first, firstToken)
	narrowDigest := sha256.Sum256([]byte(narrowToken.AccessToken))
	_, err = db.ExecContext(ctx, `UPDATE application_access_tokens SET expires_at = clock_timestamp() - interval '1 second' WHERE digest = $1`, narrowDigest[:])
	must(t, err)
	_, err = resolveOpenPlatformTestPrincipal(ctx, repo, narrowToken.AccessToken)
	requireDomainError(t, err, http.StatusUnauthorized, "invalid_token")
	_, err = definitionServiceForTest(repo).Projects(ctx, definitionActorForTest(narrowActor))
	requireDomainError(t, err, http.StatusUnauthorized, "invalid_token")

	_, err = openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(owner), owner.RequestID, first.Installation.ID, project.ID, "viewer")
	must(t, err)
	_, err = readWorkItemRecord(repo, ctx, firstActor, project.ID, human.ID)
	must(t, err)
	_, err = createRecordForTest(repo, ctx, firstActor, project.ID, creation, replayKey)
	requireDomainError(t, err, http.StatusForbidden, "project_read_only")
	must(t, openPlatformTestService(repo).RemoveApplicationProjectGrant(ctx, openPlatformSubject(owner), owner.RequestID, first.Installation.ID, project.ID))
	_, err = readWorkItemRecord(repo, ctx, firstActor, project.ID, human.ID)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	_, err = readWorkItemRecord(repo, ctx, privateActor, project.ID, human.ID)
	must(t, err)
	_, err = readWorkItemRecord(repo, ctx, secondActor, otherProject.ID, otherHuman.ID)
	must(t, err)
	_, err = openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(owner), owner.RequestID, first.Installation.ID, project.ID, "editor")
	must(t, err)

	_, err = db.ExecContext(ctx, `ALTER TABLE application_management_audit ADD CONSTRAINT reject_application_rotation
	  CHECK (event_type <> 'application.secret_rotated') NOT VALID`)
	must(t, err)
	_, rotationErr := openPlatformTestService(repo).RotateApplicationSecret(ctx, openPlatformSubject(owner), owner.RequestID, first.Installation.ID)
	_, err = db.ExecContext(ctx, `ALTER TABLE application_management_audit DROP CONSTRAINT reject_application_rotation`)
	must(t, err)
	if rotationErr == nil {
		t.Fatal("expected credential rotation to reject a failed management audit write")
	}
	_, err = readWorkItemRecord(repo, ctx, firstActor, project.ID, human.ID)
	must(t, err)
	issue(first, nil)

	rotated, err := openPlatformTestService(repo).RotateApplicationSecret(ctx, openPlatformSubject(owner), owner.RequestID, first.Installation.ID)
	must(t, err)
	if rotated.ClientID != first.ClientID || rotated.ClientSecret == first.ClientSecret ||
		rotated.Installation.CredentialRevision != first.Installation.CredentialRevision+1 {
		t.Fatal("secret rotation did not retain installation or increment credential revision")
	}
	_, err = openPlatformTestService(repo).IssueApplicationToken(ctx, first.ClientID, first.ClientSecret, nil)
	requireDomainError(t, err, http.StatusUnauthorized, "invalid_client")
	_, err = resolveOpenPlatformTestPrincipal(ctx, repo, firstToken.AccessToken)
	requireDomainError(t, err, http.StatusUnauthorized, "invalid_token")
	_, err = readWorkItemRecord(repo, ctx, firstActor, project.ID, human.ID)
	requireDomainError(t, err, http.StatusUnauthorized, "invalid_token")
	rotatedToken := issue(rotated, nil)
	rotatedActor := resolve(rotatedToken)
	stillReplay, err := createRecordForTest(repo, ctx, rotatedActor, project.ID, creation, replayKey)
	must(t, err)
	if stillReplay.ID != created.ID {
		t.Fatal("credential rotation changed the idempotency namespace of the installation")
	}
	must(t, openPlatformTestService(repo).UninstallApplication(ctx, openPlatformSubject(owner), owner.RequestID, first.Installation.ID))
	_, err = resolveOpenPlatformTestPrincipal(ctx, repo, rotatedToken.AccessToken)
	requireDomainError(t, err, http.StatusUnauthorized, "invalid_token")
	_, err = readWorkItemRecord(repo, ctx, rotatedActor, project.ID, human.ID)
	requireDomainError(t, err, http.StatusUnauthorized, "invalid_token")
	_, err = openPlatformTestService(repo).IssueApplicationToken(ctx, rotated.ClientID, rotated.ClientSecret, nil)
	requireDomainError(t, err, http.StatusUnauthorized, "invalid_client")
	_, err = readWorkItemRecord(repo, ctx, secondActor, otherProject.ID, otherHuman.ID)
	must(t, err)
	reinstalled, err := openPlatformTestService(repo).InstallApplication(ctx, openPlatformSubject(owner), owner.RequestID, openplatformfixture.InstallApplicationInput{ApplicationID: sharedApp.ID, Scopes: full})
	must(t, err)
	if reinstalled.Installation.ID == first.Installation.ID {
		t.Fatal("reinstallation reused the revoked installation identity")
	}
	reinstalledActor := resolve(issue(reinstalled, nil))
	_, err = readWorkItemRecord(repo, ctx, reinstalledActor, project.ID, human.ID)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	_, err = openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(owner), owner.RequestID, reinstalled.Installation.ID, project.ID, "editor")
	must(t, err)
	newIdentityCreated, err := createRecordForTest(repo, ctx, reinstalledActor, project.ID, creation, replayKey)
	must(t, err)
	if newIdentityCreated.ID == created.ID || newIdentityCreated.ID == privateCreated.ID {
		t.Fatal("a new installation reused the revoked actor's idempotency result")
	}
	assertApplicationAudit(t, db, repo, owner, firstActor, project.ID, created.ID)
}

func assertApplicationAudit(t *testing.T, db *sql.DB, repo *store.Store, owner, app store.Principal, projectID, recordID string) {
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
	history, err := readWorkItemRecordHistory(repo, ctx, owner, projectID, recordID, store.RecordPageQuery{})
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

func assertApplicationCredentialDigests(t *testing.T, db *sql.DB, repo *store.Store, actor store.Principal,
	credential openplatformfixture.ApplicationInstallationCredential, token openplatformfixture.ApplicationAccessToken) {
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
	installations, err := openPlatformTestService(repo).ApplicationInstallations(ctx, openPlatformSubject(actor))
	must(t, err)
	listed, err := json.Marshal(installations)
	must(t, err)
	for _, value := range []string{installationJSON, tokenJSON, managementAuditJSON, string(listed)} {
		if strings.Contains(value, credential.ClientSecret) || strings.Contains(value, token.AccessToken) {
			t.Fatal("application registry or storage exposes raw credentials")
		}
	}
}

func createApplicationNodeProject(t *testing.T, repo *store.Store, owner store.Principal, name string) (store.Project, store.Record) {
	t.Helper()
	ctx := t.Context()
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(owner), name)
	must(t, err)
	config := nodeFlowConfiguration()
	config.Types = append(config.Types, store.ProjectWorkItemType{ID: "app-task", Key: "app-task", Name: "计划任务", IsTask: true})
	draft, err := saveDefinitionFixtureDraft(ctx, repo, owner, space.ID, config)
	must(t, err)
	release, err := publishDefinitionFixtureDraft(ctx, repo, owner, space.ID, draft.Revision)
	must(t, err)
	project, err := createProjectFromDefinition(ctx, repo, owner, store.CreateProjectInput{Name: name, SpaceID: space.ID}, release.Revision)
	must(t, err)
	item, err := createRecordForTest(repo, ctx, owner, project.ID, store.CreateRecordInput{
		TypeID: "delivery", Title: "人类成员创建的工作项", RoleAssignments: map[string][]string{"lead": {owner.MemberID}},
	}, "app-test-human-record")
	must(t, err)
	return project, item
}
