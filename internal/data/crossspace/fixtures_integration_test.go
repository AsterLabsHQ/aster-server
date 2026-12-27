package crossspace_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/definition"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestMain(m *testing.M) { os.Exit(pgfixture.Run(m)) }

const primaryCrossSpaceViewSource = "primary"

const unmatchedReviewNodeRevision workitemmodel.RecordNodeRevision = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func requireDomainError(t *testing.T, err error, status int, code string) {
	t.Helper()
	var domain *errs.Error
	if !errors.As(err, &domain) || domain.Status != status || domain.Code != code {
		t.Fatalf("wanted %s (%d), got %v", code, status, err)
	}
}

func requireStatus(t *testing.T, err error, status int) {
	t.Helper()
	var domain *errs.Error
	if !errors.As(err, &domain) || domain.Status != status {
		t.Fatalf("expected domain error with status %d, got %v", status, err)
	}
}

func setWorkerProjectRecycled(t *testing.T, ctx context.Context, db *sql.DB, actor testworld.Actor, projectID string, deleted bool) {
	t.Helper()
	result, err := db.ExecContext(ctx, `UPDATE projects SET lifecycle_revision = lifecycle_revision + 1,
		deleted_at = CASE WHEN $4 THEN statement_timestamp() END,
		deleted_by_member_id = CASE WHEN $4 THEN $3::text END
		WHERE (tenant_id, id) = ($1, $2)`, actor.TenantID, projectID, actor.MemberID, deleted)
	must(t, err)
	affected, err := result.RowsAffected()
	must(t, err)
	if affected != 1 {
		t.Fatalf("set project tombstone affected %d rows", affected)
	}
}

func setWorkerSpaceRecycled(t *testing.T, ctx context.Context, db *sql.DB, actor testworld.Actor, spaceID string, deleted bool) {
	t.Helper()
	_, err := db.ExecContext(ctx, `UPDATE spaces SET deleted_at = CASE WHEN $3 THEN statement_timestamp() END,
		deleted_by_member_id = CASE WHEN $3 THEN $4::text END, lifecycle_revision = lifecycle_revision + 1
		WHERE (tenant_id,id) = ($1,$2)`, actor.TenantID, spaceID, deleted, actor.MemberID)
	must(t, err)
}

func actorSubject(actor testworld.Actor) authz.Subject {
	subject, err := actor.AuthorizationSubject()
	if err != nil {
		panic(err)
	}
	return subject
}

func definitionActor(actor testworld.Actor) configmodel.Actor {
	return configmodel.Actor{Subject: actorSubject(actor), RequestID: actor.RequestID}
}

func crossSpaceActor(actor testworld.Actor) crossspacemodel.Actor {
	return crossspacemodel.Actor{
		TenantID: actor.TenantID, MemberID: actor.MemberID, RequestID: actor.RequestID,
		AppID: actor.AppID, InstallationID: actor.InstallationID, TokenDigest: workItemActor(actor).Bearer.TokenDigest(),
	}
}

func workItemActor(actor testworld.Actor) workitemmodel.Actor {
	caller := workitemmodel.Actor{Subject: actorSubject(actor), RequestID: actor.RequestID}
	if actor.IsApplication() {
		bearer, err := actor.InstallationBearer()
		if err != nil {
			panic(err)
		}
		caller.Bearer = bearer
	}
	return caller
}

func createConfiguredProject(ctx context.Context, definitions *definition.Service, actor testworld.Actor,
	input configmodel.CreateProjectInput, config configmodel.ProjectDefinition,
) (definitionmodel.Project, error) {
	return projectfixture.CreateConfiguredProject(ctx, definitions, definitionActor(actor), input, config)
}

func publishProjectDefinition(ctx context.Context, definitions *definition.Service, actor testworld.Actor, projectID string, config configmodel.ProjectDefinition) (configmodel.ProjectConfig, error) {
	caller := definitionActor(actor)
	current, err := definitions.ProjectDefinitionDraft(ctx, caller, projectID)
	if err != nil {
		return configmodel.ProjectConfig{}, err
	}
	config.Revision = 0
	draft, err := definitions.SaveProjectDefinitionDraft(ctx, caller, projectID, configmodel.SaveProjectDefinitionDraftInput{
		Revision: current.Revision, BaseProjectRevision: current.BaseProjectRevision, Configuration: config,
	})
	if err != nil {
		return configmodel.ProjectConfig{}, err
	}
	return definitions.PublishProjectDefinitionDraft(ctx, caller, projectID, configmodel.PublishProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision,
	})
}

func readProjectDefinition(t *testing.T, world *projectfixture.World, actor testworld.Actor, projectID string) configmodel.ProjectDefinition {
	t.Helper()
	draft, err := world.Definition.ProjectDefinitionDraft(t.Context(), definitionActor(actor), projectID)
	must(t, err)
	return draft.Configuration
}

func currentWorkItemRevision(t *testing.T, world *projectfixture.World, actor testworld.Actor, projectID, recordID string) workitemmodel.WorkItemRevision {
	t.Helper()
	item, err := world.WorkItems.Record(t.Context(), workItemActor(actor), projectID, recordID)
	must(t, err)
	if !item.WorkItemRevision.Valid() {
		t.Fatalf("work item %s has no revision", recordID)
	}
	return item.WorkItemRevision
}

func recycleRevision(t *testing.T, world *projectfixture.World, actor testworld.Actor, projectID, recordID string) workitemmodel.WorkItemRevision {
	t.Helper()
	var cursor string
	for {
		page, err := world.WorkItems.RecordRecycleBin(t.Context(), workItemActor(actor), projectID, workitemmodel.RecordPageQuery{Cursor: cursor})
		must(t, err)
		for _, item := range page.Items {
			if item.ID == recordID {
				return item.Revision
			}
		}
		cursor = page.NextCursor
		if cursor == "" {
			t.Fatalf("recycle bin has no work item %s", recordID)
		}
	}
}

func nodeAssigneeRevision(t *testing.T, world *projectfixture.World, actor testworld.Actor, projectID, recordID, nodeID string) workitemmodel.RecordNodeRevision {
	t.Helper()
	flow, err := world.Nodes.RecordNodeFlow(t.Context(), workItemActor(actor), projectID, recordID)
	must(t, err)
	index := slices.IndexFunc(flow.Nodes, func(node configmodel.RecordNode) bool { return node.NodeID == nodeID })
	if index < 0 || !flow.Nodes[index].AssigneeRevision.Valid() {
		t.Fatalf("work item %s has no assignee revision for node %s", recordID, nodeID)
	}
	return flow.Nodes[index].AssigneeRevision
}

func linkTestDefinition() configmodel.ProjectDefinition {
	draft := projectfixture.SampleDefinition()
	draft.Types = append(draft.Types, configmodel.ProjectWorkItemType{
		ID: "private-case", Key: "private-case", Name: "仅参与者案件", Visibility: "participants", RoleIDs: []string{"qa"},
	})
	draft.Relations = append(draft.Relations,
		configmodel.Relation{ID: "aa_private", Name: "受限案件", ReverseName: "关联缺陷", SourceTypeID: "bug", TargetTypeID: "private-case"},
		configmodel.Relation{ID: "ab_archive", Name: "历史需求", ReverseName: "关联缺陷", SourceTypeID: "bug", TargetTypeID: "requirement"},
		configmodel.Relation{ID: "yy_related", Name: "类似缺陷", ReverseName: "被关联缺陷", SourceTypeID: "bug", TargetTypeID: "bug"},
		configmodel.Relation{ID: "zz_secondary", Name: "次要缺陷", ReverseName: "次要关联", SourceTypeID: "bug", TargetTypeID: "bug"},
	)
	return draft
}

func createLinkTestProject(t *testing.T, world *projectfixture.World, owner testworld.Actor, name string) definitionmodel.Project {
	t.Helper()
	ctx := t.Context()
	space, err := world.Definition.CreateSpace(ctx, definitionActor(owner), name)
	must(t, err)
	project, err := createConfiguredProject(ctx, world.Definition, owner, configmodel.CreateProjectInput{Name: name, SpaceID: space.ID}, linkTestDefinition())
	must(t, err)
	return project
}

func installLinkTestApplication(t *testing.T, world *projectfixture.World, owner testworld.Actor, project definitionmodel.Project, name, role string, scopes []string) openplatformbiz.ApplicationInstallationCredential {
	t.Helper()
	ctx := t.Context()
	must(t, world.BootstrapTenantAdmin(ctx, owner.TenantID, owner.MemberID))
	subject := actorSubject(owner)
	app, err := world.OpenPlatform.CreateApplication(ctx, subject, owner.RequestID, openplatformbiz.CreateApplicationInput{Name: name, Visibility: "private", Scopes: scopes})
	must(t, err)
	credential, err := world.OpenPlatform.InstallApplication(ctx, subject, owner.RequestID, openplatformbiz.InstallApplicationInput{ApplicationID: app.ID, Scopes: scopes})
	must(t, err)
	_, err = world.OpenPlatform.PutApplicationProjectGrant(ctx, subject, owner.RequestID, credential.Installation.ID, project.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: role, AutomationAssign: false})
	must(t, err)
	return credential
}

func issueEventTestPrincipal(t *testing.T, world *projectfixture.World, credential openplatformbiz.ApplicationInstallationCredential, scopes []string) testworld.Actor {
	t.Helper()
	ctx := t.Context()
	token, err := world.OpenPlatform.IssueApplicationToken(ctx, credential.Installation.TenantID, credential.ClientID, credential.ClientSecret, scopes)
	must(t, err)
	actor, err := resolveOpenPlatformTestPrincipal(ctx, world, token.AccessToken)
	must(t, err)
	return actor
}

func resolveOpenPlatformTestPrincipal(ctx context.Context, world *projectfixture.World, token string) (testworld.Actor, error) {
	bearer, err := world.OpenPlatform.ResolveApplicationToken(ctx, token)
	if err != nil {
		return testworld.Actor{}, err
	}
	return testworld.ObserveActor(bearer.Subject(), bearer, "event-subscription-integration"), nil
}

func openPlatformEventActor(actor testworld.Actor) openplatformbiz.EventActor {
	caller := workItemActor(actor)
	return openplatformbiz.EventActor{Subject: caller.Subject, Bearer: caller.Bearer}
}

func installConfigurationTestApp(t *testing.T, world *projectfixture.World, admin testworld.Actor, name string) testworld.Actor {
	t.Helper()
	ctx := t.Context()
	scopes := []string{openplatformbiz.ApplicationScopeProjectsRead}
	subject := actorSubject(admin)
	app, err := world.OpenPlatform.CreateApplication(ctx, subject, admin.RequestID, openplatformbiz.CreateApplicationInput{Name: name, Visibility: "private", Scopes: scopes})
	must(t, err)
	credential, err := world.OpenPlatform.InstallApplication(ctx, subject, admin.RequestID, openplatformbiz.InstallApplicationInput{ApplicationID: app.ID, Scopes: scopes})
	must(t, err)
	return issueEventTestPrincipal(t, world, credential, nil)
}

func publishCrossSpaceTestModule(t *testing.T, world *projectfixture.World, actor testworld.Actor, project definitionmodel.Project, typeID string) int64 {
	t.Helper()
	ctx, caller := t.Context(), definitionActor(actor)
	config, err := world.Definition.Config(ctx, caller, project.ID)
	must(t, err)
	modules := append(config.Modules, configmodel.Module{ID: "content-module", TypeID: typeID, Name: "项目模块"})
	published, err := world.Definition.PublishConfig(ctx, caller, project.ID, configmodel.ProjectContentInput{Revision: config.Revision, Modules: modules})
	must(t, err)
	if published.Revision <= config.Revision {
		t.Fatalf("module edit did not advance project revision: %d -> %d", config.Revision, published.Revision)
	}
	return published.Revision
}

func requireNodeState(t *testing.T, flow workitemmodel.RecordNodeFlow, nodeID, expected string) configmodel.RecordNode {
	t.Helper()
	index := slices.IndexFunc(flow.Nodes, func(item configmodel.RecordNode) bool { return item.NodeID == nodeID })
	if index < 0 || flow.Nodes[index].State != expected {
		t.Fatalf("expected node %s to be %s, got %+v", nodeID, expected, flow.Nodes)
	}
	return flow.Nodes[index]
}

func crossSpaceViewDetailForm(id string, views ...configmodel.ProjectDetailRelatedView) configmodel.ProjectForm {
	return configmodel.ProjectForm{ID: id, Key: id, Name: id, Context: "detail", TypeID: "bug",
		DetailLayout: &configmodel.ProjectDetailLayout{Tabs: []configmodel.ProjectDetailLayoutTab{{ID: "related", Name: "关联", RelatedViews: views}}},
	}
}
