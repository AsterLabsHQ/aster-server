package planning_test

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/identityfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/openplatformfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/workitemfixture"
)

func TestMain(m *testing.M) {
	os.Exit(pgfixture.Run(m))
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func requireStatus(t *testing.T, err error, status int) {
	t.Helper()
	var domain *errs.Error
	if !errors.As(err, &domain) || domain.Status != status {
		t.Fatalf("expected domain error with status %d, got %v", status, err)
	}
}

func testSubject(actor testworld.Actor) authz.Subject {
	subject, _ := actor.AuthorizationSubject()
	return subject
}

func testBearer(actor testworld.Actor) authz.InstallationBearer {
	bearer, _ := actor.InstallationBearer()
	return bearer
}

func definitionActorForTest(actor testworld.Actor) configmodel.Actor {
	return configmodel.Actor{Subject: testSubject(actor), Bearer: testBearer(actor), RequestID: actor.RequestID}
}

func planningActor(actor testworld.Actor) planningmodel.Actor {
	return planningmodel.Actor{Subject: testSubject(actor), Bearer: testBearer(actor), RequestID: actor.RequestID}
}

func workItemActor(actor testworld.Actor) workitemmodel.Actor {
	return workitemmodel.Actor{Subject: testSubject(actor), Bearer: testBearer(actor), RequestID: actor.RequestID}
}

func automationActor(actor testworld.Actor) automationmodel.Actor {
	return automationmodel.Actor{TenantID: actor.TenantID, MemberID: actor.MemberID, AppID: actor.AppID,
		InstallationID: actor.InstallationID, RequestID: actor.RequestID, TokenDigest: testBearer(actor).TokenDigest()}
}

func crossSpaceActor(actor testworld.Actor) crossspacemodel.Actor {
	return crossspacemodel.Actor{TenantID: actor.TenantID, MemberID: actor.MemberID, AppID: actor.AppID,
		InstallationID: actor.InstallationID, RequestID: actor.RequestID, TokenDigest: testBearer(actor).TokenDigest()}
}

func publishPlanTemplate(t *testing.T, world *projectfixture.World, owner testworld.Actor, spaceID string, draft configmodel.ProjectDefinition) configmodel.ProjectTemplateRelease {
	t.Helper()
	ctx := t.Context()
	actor := definitionActorForTest(owner)
	template, err := projectfixture.PublishTemplate(ctx, world.Definition, actor, spaceID, draft)
	must(t, err)
	release, err := world.Definition.TemplateRelease(ctx, actor, template.ID, template.Revision)
	must(t, err)
	return release
}

func readProjectDefinition(t *testing.T, world *projectfixture.World, owner testworld.Actor, projectID string) configmodel.ProjectDefinition {
	t.Helper()
	draft, err := world.Definition.ProjectDefinitionDraft(t.Context(), definitionActorForTest(owner), projectID)
	must(t, err)
	return draft.Configuration
}

func adoptPlanDefinition(ctx context.Context, world *projectfixture.World, owner testworld.Actor, projectID string, expectedRevision int64, configuration configmodel.ProjectDefinition) (configmodel.ProjectConfig, error) {
	actor := definitionActorForTest(owner)
	draft, err := world.Definition.ProjectDefinitionDraft(ctx, actor, projectID)
	if err != nil {
		return configmodel.ProjectConfig{}, err
	}
	draft, err = world.Definition.SaveProjectDefinitionDraft(ctx, actor, projectID, configmodel.SaveProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: expectedRevision, Configuration: configuration,
	})
	if err != nil {
		return configmodel.ProjectConfig{}, err
	}
	return world.Definition.PublishProjectDefinitionDraft(ctx, actor, projectID, configmodel.PublishProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision,
	})
}

func nodeActionFixtureRevision(t *testing.T, nodes workitemfixture.NativeNodeFixture, actor testworld.Actor, projectID, recordID, nodeID string) workitemmodel.RecordNodeRevision {
	t.Helper()
	flow, err := nodes.RecordNodeFlow(t.Context(), workItemActor(actor), projectID, recordID)
	must(t, err)
	revision := requireNodeState(t, flow, nodeID, "active").ActionRevision
	if !revision.Valid() {
		t.Fatalf("fixture has no action revision for %s / %s and member %s", recordID, nodeID, actor.MemberID)
	}
	return revision
}

func requireNodeState(t *testing.T, flow workitemmodel.RecordNodeFlow, nodeID, expected string) configmodel.RecordNode {
	t.Helper()
	index := slices.IndexFunc(flow.Nodes, func(item configmodel.RecordNode) bool { return item.NodeID == nodeID })
	if index < 0 || flow.Nodes[index].State != expected {
		t.Fatalf("expected node %s to be %s, got %+v", nodeID, expected, flow.Nodes)
	}
	return flow.Nodes[index]
}

func reviseWorkflow(workflow *configmodel.ProjectWorkflow) {
	workflow.Statuses = slices.Clone(workflow.Statuses)
	workflow.Statuses[0].Name += "（新版）"
}

const unmatchedWorkItemRevision workitemmodel.WorkItemRevision = "ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"

func currentWorkItemRevision(t *testing.T, world *projectfixture.World, actor testworld.Actor, projectID, recordID string) workitemmodel.WorkItemRevision {
	t.Helper()
	item, err := world.WorkItems.Record(t.Context(), workItemActor(actor), projectID, recordID)
	must(t, err)
	if !item.WorkItemRevision.Valid() {
		t.Fatalf("no valid work item revision for %s", recordID)
	}
	return item.WorkItemRevision
}

func lifecycleFixtureRevision(t *testing.T, world *projectfixture.World, actor testworld.Actor, projectID, recordID string) workitemmodel.WorkItemRevision {
	t.Helper()
	if actor.IsApplication() {
		return unmatchedWorkItemRevision
	}
	ctx := t.Context()
	current, err := world.WorkItems.Record(ctx, workItemActor(actor), projectID, recordID)
	if err == nil {
		if !current.WorkItemRevision.Valid() {
			t.Fatalf("active work item has no valid revision: %s", recordID)
		}
		return current.WorkItemRevision
	}
	allowFixtureDeniedError(t, err)
	var cursor string
	for {
		page, err := world.WorkItems.ArchivedRecords(ctx, workItemActor(actor), projectID, workitemmodel.RecordPageQuery{Cursor: cursor})
		if err != nil {
			allowFixtureDeniedError(t, err)
			return unmatchedWorkItemRevision
		}
		for _, record := range page.Items {
			if record.ID == recordID {
				if !record.WorkItemRevision.Valid() {
					t.Fatalf("archived work item has no valid revision: %s", recordID)
				}
				return record.WorkItemRevision
			}
		}
		cursor = page.NextCursor
		if cursor == "" {
			return unmatchedWorkItemRevision
		}
	}
}

func allowFixtureDeniedError(t *testing.T, err error) {
	t.Helper()
	var domain *errs.Error
	if !errors.As(err, &domain) || (domain.Status != http.StatusNotFound && domain.Status != http.StatusForbidden) {
		t.Fatal(err)
	}
}

func installLinkTestApplication(t *testing.T, world *projectfixture.World, owner testworld.Actor, project definitionmodel.Project,
	name, role string, scopes []string,
) openplatformfixture.ApplicationInstallationCredential {
	t.Helper()
	ctx := t.Context()
	must(t, world.BootstrapTenantAdmin(ctx, owner.TenantID, owner.MemberID))
	app, err := world.OpenPlatform.CreateApplication(ctx, testSubject(owner), owner.RequestID,
		openplatformfixture.CreateApplicationInput{Name: name, Visibility: "private", Scopes: scopes})
	must(t, err)
	credential, err := world.OpenPlatform.InstallApplication(ctx, testSubject(owner), owner.RequestID,
		openplatformfixture.InstallApplicationInput{ApplicationID: app.ID, Scopes: scopes})
	must(t, err)
	_, err = world.OpenPlatform.PutApplicationProjectGrant(ctx, testSubject(owner), owner.RequestID, credential.Installation.ID, project.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: role, AutomationAssign: false})
	must(t, err)
	return credential
}

func issueEventTestPrincipal(t *testing.T, world *projectfixture.World, credential openplatformfixture.ApplicationInstallationCredential, scopes []string) testworld.Actor {
	t.Helper()
	ctx := t.Context()
	token, err := world.OpenPlatform.IssueApplicationToken(ctx, credential.Installation.TenantID, credential.ClientID, credential.ClientSecret, scopes)
	must(t, err)
	bearer, err := world.OpenPlatform.ResolveApplicationToken(ctx, token.AccessToken)
	must(t, err)
	return testworld.ObserveActor(bearer.Subject(), bearer, "event-subscription-integration")
}

func batchWorkflowMigrationConfiguration() configmodel.ProjectDefinition {
	return configmodel.ProjectDefinition{
		Revision: 1,
		Types: []configmodel.ProjectWorkItemType{
			{ID: "delivery", Key: "delivery", Name: "交付事项", FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "evidence"}},
				RoleIDs: []string{"lead", "qa"}, WorkflowIDs: []string{"delivery-flow"}, DefaultWorkflowID: "delivery-flow"},
			{ID: "issue", Key: "issue", Name: "缺陷", WorkflowIDs: []string{"issue-flow"}, DefaultWorkflowID: "issue-flow"},
		},
		Fields: []configmodel.ProjectField{{ID: "evidence", Key: "evidence", Name: "验证记录", Kind: "text"}},
		Roles: []configmodel.ProjectRoleDefinition{
			{ID: "lead", Key: "lead", Name: "负责人"},
			{ID: "qa", Key: "qa", Name: "验证人", Multiple: true},
		},
		Workflows: []configmodel.ProjectWorkflow{
			{ID: "delivery-flow", Key: "delivery-flow", Name: "交付流程", InitialStatusID: "draft", Statuses: []configmodel.WorkflowStatus{
				{ID: "draft", Name: "待开始", Category: "todo"}, {ID: "building", Name: "处理中", Category: "in_progress"},
				{ID: "released", Name: "已交付", Category: "done"},
			}, NodeFlow: &configmodel.ProjectNodeFlow{
				StartNodeID: "intake", InProgressStatusID: "building", CompletedStatusID: "released",
				Nodes: []configmodel.ProjectWorkflowNode{
					{ID: "intake", Name: "受理", Completion: "any", RoleIDs: []string{"lead"}},
					{ID: "review", Name: "会签", Completion: "all", RoleIDs: []string{"qa"}},
				},
				Edges: []configmodel.ProjectNodeEdge{{From: "intake", To: "review"}},
			}},
			{ID: "issue-flow", Key: "issue-flow", Name: "缺陷流程", InitialStatusID: "open", Statuses: []configmodel.WorkflowStatus{
				{ID: "open", Name: "待处理", Category: "todo"}, {ID: "reviewing", Name: "验证中", Category: "in_progress"},
				{ID: "closed", Name: "已关闭", Category: "done"},
			}, Transitions: []configmodel.ProjectWorkflowTransition{{From: "open", To: "reviewing"}, {From: "reviewing", To: "closed"}}},
		},
		Forms: []configmodel.ProjectForm{{ID: "evidence-form", Key: "evidence-form", Name: "验证记录表单", TypeID: "delivery",
			Context: "transition", Fields: []configmodel.ProjectFormField{{FieldID: "evidence", Required: true}}}},
	}
}

const unrelatedNodeFixtureRevision workitemmodel.RecordNodeRevision = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"

func editProjectDefinition(ctx context.Context, world *projectfixture.World, owner testworld.Actor, projectID string, edit func(*configmodel.ProjectDefinition)) (configmodel.ProjectConfig, error) {
	actor := definitionActorForTest(owner)
	draft, err := world.Definition.ProjectDefinitionDraft(ctx, actor, projectID)
	if err != nil {
		return configmodel.ProjectConfig{}, err
	}
	edit(&draft.Configuration)
	return adoptPlanDefinition(ctx, world, owner, projectID, draft.BaseProjectRevision, draft.Configuration)
}

func foreignCalendarAdmin(t *testing.T, world *projectfixture.World) testworld.Actor {
	t.Helper()
	studioID := uuid.NewString()
	got, err := world.Identity.CreateTenant(t.Context(), identityfixture.CreateTenantInput{
		Slug: "studio-" + studioID, Name: "另一家工作室",
		OwnerEmail: "admin-" + studioID + "@studio.example", OwnerName: "另一位管理员",
	})
	must(t, err)
	return testworld.Actor{TenantID: got.TenantID, MemberID: got.MemberID}
}

func workflowBatchAttempt(t *testing.T, flow configmodel.RecordNodeFlow, id string, attempt int) configmodel.RecordNodeAttempt {
	t.Helper()
	for _, value := range flow.Attempts {
		if value.NodeID == id && value.Attempt == attempt {
			return value
		}
	}
	t.Fatalf("missing node %s attempt %d in %+v", id, attempt, flow.Attempts)
	return configmodel.RecordNodeAttempt{}
}

func createReplacementTestLink(t *testing.T, repo *projectfixture.World, admin testworld.Actor, projectID, relationID, sourceID, targetID string) workitemmodel.Link {
	t.Helper()
	link, err := repo.WorkItems.CreateLink(t.Context(), workItemActor(admin), projectID, workitemmodel.CreateLinkInput{RelationID: relationID, SourceID: sourceID, TargetID: targetID})
	must(t, err)
	return link
}

func assertReplacementLinks(t *testing.T, repo *projectfixture.World, admin testworld.Actor, projectID, anchorID, direction string, want ...workitemmodel.Link) {
	t.Helper()
	page, err := repo.WorkItems.ListRecordLinks(t.Context(), workItemActor(admin), projectID, anchorID, workitemfixture.RecordLinkQueryInput{Direction: direction})
	must(t, err)
	got := make([]workitemmodel.Link, 0, len(page.Items))
	for _, item := range page.Items {
		got = append(got, item.Link)
	}
	if page.NextCursor != "" || !slices.Equal(got, want) {
		t.Fatalf("links after replacement = %+v, want %+v", got, want)
	}
}

func assertPermissionGroupRevocationOverlap(t *testing.T, db *sql.DB, editor testworld.Actor, projectID, groupID string, status int, code string, write func(context.Context) error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	before := actionPolicyCounts(t, db, editor.TenantID, projectID)
	// Hold the group writer's row lock while staging a roster removal so the
	// record command's first statement can still see the old membership.
	revocation, err := db.BeginTx(ctx, nil)
	must(t, err)
	defer revocation.Rollback()
	var blocker int
	must(t, revocation.QueryRowContext(ctx, `SELECT pg_backend_pid() FROM tenant_permission_groups
		WHERE (tenant_id,id)=($1,$2) FOR UPDATE`, editor.TenantID, groupID).Scan(&blocker))
	_, err = revocation.ExecContext(ctx, `DELETE FROM tenant_permission_group_members
		WHERE (tenant_id,group_id,member_id)=($1,$2,$3)`, editor.TenantID, groupID, editor.MemberID)
	must(t, err)
	result := make(chan error, 1)
	go func() {
		result <- write(ctx)
	}()

	poll := time.NewTicker(20 * time.Millisecond)
	defer poll.Stop()
	for {
		var waiting bool
		must(t, db.QueryRowContext(ctx, `SELECT EXISTS (
			SELECT 1 FROM pg_stat_activity WHERE $1::int = ANY(pg_blocking_pids(pid)))`, blocker).Scan(&waiting))
		if waiting {
			break
		}
		select {
		case err := <-result:
			t.Fatalf("record command did not wait for group authorization: %v", err)
		case <-ctx.Done():
			t.Fatalf("could not observe record command waiting for group authorization: %v", ctx.Err())
		case <-poll.C:
		}
	}
	must(t, revocation.Commit())
	select {
	case err := <-result:
		requireDomainError(t, err, status, code)
	case <-ctx.Done():
		t.Fatalf("record command did not finish after group revocation: %v", ctx.Err())
	}
	if after := actionPolicyCounts(t, db, editor.TenantID, projectID); after != before {
		t.Fatalf("write racing with permission revocation committed side effects: %v -> %v", before, after)
	}
}

func actionPolicyCounts(t *testing.T, db *sql.DB, tenantID, projectID string) [4]int {
	t.Helper()
	var result [4]int
	must(t, db.QueryRowContext(t.Context(), `SELECT
		(SELECT count(*) FROM records WHERE (tenant_id,project_id)=($1,$2)),
		(SELECT count(*) FROM audit_events WHERE (tenant_id,project_id)=($1,$2)),
		(SELECT count(*) FROM event_outbox WHERE (tenant_id,project_id)=($1,$2)),
		(SELECT count(*) FROM task_template_applications WHERE (tenant_id,project_id)=($1,$2))`, tenantID, projectID).
		Scan(&result[0], &result[1], &result[2], &result[3]))
	return result
}

func drainAutomation(t *testing.T, ctx context.Context, repo *projectfixture.World) {
	t.Helper()
	const workers = 3
	var wg sync.WaitGroup
	errCh := make(chan error, workers)
	for range workers {
		wg.Go(func() {
			for range 32 {
				advanced, err := repo.Automation.RunNextAutomation(ctx)
				if err != nil || !advanced {
					errCh <- err
					return
				}
			}
			errCh <- context.DeadlineExceeded
		})
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		must(t, err)
	}
	advanced, err := repo.Automation.RunNextAutomation(ctx)
	must(t, err)
	if advanced {
		t.Fatal("automation did not drain its pending candidates")
	}
}
