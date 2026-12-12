package api_test

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	queryworkitem "ones.local/backend/internal/app/query/workitem"
	"ones.local/backend/internal/contracts/definitioncontract"
	"ones.local/backend/internal/contracts/planningcontract"
	"ones.local/backend/internal/contracts/viewscontract"
	"ones.local/backend/internal/domain/planning"
	"ones.local/backend/internal/kernel/authz"
	"ones.local/backend/internal/kernel/configmodel"
	"ones.local/backend/internal/platform/errs"
	"ones.local/backend/internal/tools/testworld"
	"ones.local/backend/internal/tools/testworld/metricsfixture"
	"ones.local/backend/internal/tools/testworld/openplatformfixture"
	"ones.local/backend/internal/tools/testworld/pgfixture"
	"ones.local/backend/internal/tools/testworld/projectfixture"
)

func openViewIntegrationDB(t *testing.T, ctx context.Context) *sql.DB {
	t.Helper()
	return pgfixture.Open(t, ctx)
}

func metricsQueryInput(input viewscontract.PanoramaMetricQueryInput) *viewscontract.PanoramaMetricQueryInput {
	return &input
}

func issueViewFixtureApp(t *testing.T, world *projectfixture.World, credential openplatformfixture.ApplicationInstallationCredential, scopes []string) testworld.Actor {
	t.Helper()
	ctx := t.Context()
	token, err := world.OpenPlatform.IssueApplicationToken(ctx, credential.Installation.TenantID, credential.ClientID, credential.ClientSecret, scopes)
	must(t, err)
	bearer, err := world.OpenPlatform.ResolveApplicationToken(ctx, token.AccessToken)
	must(t, err)
	return testworld.ObserveActor(bearer.Subject(), bearer, "views-integration")
}

func installViewFixtureApp(t *testing.T, world *projectfixture.World, owner testworld.Actor, project definitioncontract.Project, name, role string, scopes []string) openplatformfixture.ApplicationInstallationCredential {
	t.Helper()
	ctx := t.Context()
	subject := identityTestSubject(t, owner)
	must(t, world.BootstrapTenantAdmin(ctx, owner.TenantID, owner.MemberID))
	app, err := world.OpenPlatform.CreateApplication(ctx, subject, owner.RequestID, openplatformfixture.CreateApplicationInput{
		Name: name, Visibility: "private", Scopes: scopes,
	})
	must(t, err)
	credential, err := world.OpenPlatform.InstallApplication(ctx, subject, owner.RequestID, openplatformfixture.InstallApplicationInput{ApplicationID: app.ID, Scopes: scopes})
	must(t, err)
	_, err = world.OpenPlatform.SetApplicationProjectGrant(ctx, subject, owner.RequestID, credential.Installation.ID, project.ID, role)
	must(t, err)
	return credential
}

func viewFixtureMetricCaller(t *testing.T, actor testworld.Actor) metricsfixture.Caller {
	t.Helper()
	if actor.IsApplication() {
		return metricsfixture.InstallationSubjectCaller(viewFixtureSubject(t, actor), testBearer(actor).TokenDigest())
	}
	return metricsfixture.MemberSubjectCaller(identityTestSubject(t, actor))
}

func delegatedViewActorWithoutBearer(t *testing.T, application, member testworld.Actor) viewscontract.Actor {
	t.Helper()
	subject, err := authz.NewDelegatedSubject(identityTestSubject(t, application), identityTestSubject(t, member))
	must(t, err)
	return viewscontract.Actor{Subject: subject, RequestID: application.RequestID}
}

func createViewFixtureProjectFromTemplate(ctx context.Context, world *projectfixture.World, actor configmodel.Actor, input configmodel.CreateProjectInput,
	template configmodel.Template,
) (definitioncontract.Project, error) {
	input.TemplateID, input.TemplateRevision = template.ID, template.Revision
	return world.Definition.CreateProject(ctx, actor, input)
}

func viewFixtureSubject(t *testing.T, actor testworld.Actor) authz.Subject {
	t.Helper()
	if actor.IsApplication() && actor.InstallationID == "" {
		actor.InstallationID = "test-installation"
	}
	return identityTestSubject(t, actor)
}

func viewFixtureActor(t *testing.T, actor testworld.Actor) viewscontract.Actor {
	t.Helper()
	return viewscontract.Actor{Subject: viewFixtureSubject(t, actor), Bearer: testBearer(actor), RequestID: actor.RequestID}
}

func testBearer(actor testworld.Actor) authz.InstallationBearer {
	bearer, _ := actor.InstallationBearer()
	return bearer
}

func viewFixtureWorkItemCaller(t *testing.T, actor testworld.Actor) queryworkitem.Caller {
	t.Helper()
	if actor.IsApplication() {
		bearer, err := actor.InstallationBearer()
		if err != nil {
			return queryworkitem.Caller{InstallationTokenDigest: [32]byte{1}}
		}
		return queryworkitem.InstallationCaller(bearer.Subject(), bearer.TokenDigest())
	}
	subject, _ := actor.AuthorizationSubject()
	return queryworkitem.MemberCaller(subject)
}

func viewFixtureProject(t *testing.T, world *projectfixture.World, ctx context.Context, actor testworld.Actor, input configmodel.CreateProjectInput) (definitioncontract.Project, error) {
	t.Helper()
	owner := definitionActorForAPITest(t, actor)
	if input.SpaceID == "" {
		space, err := world.Definition.CreateSpace(ctx, owner, strings.TrimSpace(input.Name))
		if err != nil {
			return definitioncontract.Project{}, err
		}
		input.SpaceID = space.ID
	}
	return world.Definition.CreateProject(ctx, owner, input)
}

func publishViewFixtureTemplate(t *testing.T, world *projectfixture.World, owner testworld.Actor, spaceID string, definition configmodel.ProjectDefinition) configmodel.Template {
	t.Helper()
	template, err := projectfixture.PublishTemplate(t.Context(), world.Definition, definitionActorForAPITest(t, owner), spaceID, definition)
	must(t, err)
	return template
}

func viewFixtureLinkProject(t *testing.T, world *projectfixture.World, owner testworld.Actor, name string) definitioncontract.Project {
	t.Helper()
	ctx := t.Context()
	actor := definitionActorForAPITest(t, owner)
	space, err := world.Definition.CreateSpace(ctx, actor, name)
	must(t, err)
	draft := projectfixture.SampleDefinition()
	draft.Types = append(draft.Types, configmodel.ProjectWorkItemType{ID: "private-case", Key: "private-case", Name: "仅参与者案件",
		Visibility: "participants", RoleIDs: []string{"qa"}})
	draft.Relations = append(draft.Relations,
		configmodel.Relation{ID: "aa_private", Name: "受限案件", ReverseName: "关联缺陷", SourceTypeID: "bug", TargetTypeID: "private-case"},
		configmodel.Relation{ID: "ab_archive", Name: "历史需求", ReverseName: "关联缺陷", SourceTypeID: "bug", TargetTypeID: "requirement"},
		configmodel.Relation{ID: "yy_related", Name: "类似缺陷", ReverseName: "被关联缺陷", SourceTypeID: "bug", TargetTypeID: "bug"},
		configmodel.Relation{ID: "zz_secondary", Name: "次要缺陷", ReverseName: "次要关联", SourceTypeID: "bug", TargetTypeID: "bug"},
	)
	template := publishViewFixtureTemplate(t, world, owner, space.ID, draft)
	project, err := createViewFixtureProjectFromTemplate(ctx, world, actor, configmodel.CreateProjectInput{Name: name, SpaceID: space.ID}, template)
	must(t, err)
	return project
}

func viewFixtureHierarchyDefinition() configmodel.ProjectDefinition {
	return configmodel.ProjectDefinition{
		Types: []configmodel.ProjectWorkItemType{
			{ID: "issue", Key: "issue", Name: "工作项"},
			{ID: "task", Key: "task", Name: "任务", IsTask: true},
		},
		Relations: []configmodel.Relation{{ID: "sub-issue", Name: "子项", ReverseName: "父项",
			SourceTypeID: "issue", TargetTypeID: "issue", Hierarchy: true}},
		HierarchyTrees: []configmodel.ProjectHierarchyTree{
			{ID: "delivery", Name: "交付层级", RootTypeID: "issue", Levels: []configmodel.ProjectHierarchyTreeLevel{
				{Kind: "hierarchy", TypeID: "issue", RelationID: "sub-issue"},
				{Kind: "hierarchy", TypeID: "issue", RelationID: "sub-issue"},
				{Kind: "task", TypeID: "task"},
			}},
			{ID: "single", Name: "根层工作项", RootTypeID: "issue", Levels: []configmodel.ProjectHierarchyTreeLevel{}},
		},
	}
}

func viewFixturePlanRootRevision(t *testing.T, world *projectfixture.World, actor testworld.Actor, projectID, recordID string) planningcontract.WorkItemRevision {
	t.Helper()
	record, err := world.WorkItems.Record(t.Context(), workItemActorForAPITest(t, actor), projectID, recordID)
	must(t, err)
	return planningcontract.WorkItemRevision(record.WorkItemRevision)
}

func viewFixturePlanSettingsRevision(t *testing.T, world *projectfixture.World, actor testworld.Actor, projectID, recordID string) planning.PlanSettingsRevision {
	t.Helper()
	plan, err := world.Planning.RecordPlan(t.Context(), planningActorForAPITest(t, actor), projectID, recordID)
	must(t, err)
	if plan.Settings.FullRevision == nil {
		t.Fatal("plan did not expose its settings revision")
	}
	return *plan.Settings.FullRevision
}

func requireViewStatus(t *testing.T, err error, status int) {
	t.Helper()
	failure, ok := errs.As(err)
	if !ok || failure.Status != status {
		t.Fatalf("got %v, want HTTP status %d", err, status)
	}
}

func publishViewFixtureTemplateToProject(t *testing.T, ctx context.Context, world *projectfixture.World, owner testworld.Actor,
	projectID string, template configmodel.Template,
) (configmodel.ProjectConfig, error) {
	t.Helper()
	actor := definitionActorForAPITest(t, owner)
	release, err := world.Definition.TemplateRelease(ctx, actor, template.ID, template.Revision)
	if err != nil {
		return configmodel.ProjectConfig{}, err
	}
	if release.Definition == nil {
		t.Fatal("expected a release with a project definition")
	}
	return publishAPITestDefinition(ctx, world.Definition, actor, projectID, *release.Definition)
}

func viewFixtureCurrentDefinition(ctx context.Context, world *projectfixture.World, actor configmodel.Actor, projectID string) (configmodel.ProjectDefinition, error) {
	draft, err := world.Definition.ProjectDefinitionDraft(ctx, actor, projectID)
	return draft.Configuration, err
}

func editViewFixtureDefinition(t *testing.T, ctx context.Context, world *projectfixture.World, owner testworld.Actor, projectID string,
	edit func(*configmodel.ProjectDefinition),
) (configmodel.ProjectConfig, error) {
	t.Helper()
	actor := definitionActorForAPITest(t, owner)
	draft, err := viewFixtureCurrentDefinition(ctx, world, actor, projectID)
	if err != nil {
		return configmodel.ProjectConfig{}, err
	}
	edit(&draft)
	return publishAPITestDefinition(ctx, world.Definition, actor, projectID, draft)
}
