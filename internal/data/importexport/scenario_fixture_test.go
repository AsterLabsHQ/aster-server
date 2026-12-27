package importexport_test

import (
	"context"
	"os"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	importexportbiz "github.com/AsterLabsHQ/aster-server/internal/biz/importexport"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/openplatformfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/workitemqueryfixture"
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

func definitionActorForTest(actor testworld.Actor) configmodel.Actor {
	return configmodel.Actor{Subject: testSubject(actor), Bearer: testBearer(actor), RequestID: actor.RequestID}
}

func importExportActorForTest(t *testing.T, actor testworld.Actor) importexportbiz.Actor {
	t.Helper()
	subject, err := actor.AuthorizationSubject()
	must(t, err)
	var bearer authz.InstallationBearer
	if actor.IsApplication() {
		bearer, err = actor.InstallationBearer()
		must(t, err)
	}
	return importexportbiz.Actor{Subject: subject, Bearer: bearer, RequestID: actor.RequestID}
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

func testSubject(actor testworld.Actor) authz.Subject {
	subject, _ := actor.AuthorizationSubject()
	return subject
}

func testBearer(actor testworld.Actor) authz.InstallationBearer {
	bearer, _ := actor.InstallationBearer()
	return bearer
}

func eventActor(actor testworld.Actor) openplatformfixture.EventActor {
	return openplatformfixture.EventActor{Subject: testSubject(actor), Bearer: testBearer(actor)}
}

func resolveInstallation(ctx context.Context, world *projectfixture.World, rawToken string) (testworld.Actor, error) {
	bearer, err := world.OpenPlatform.ResolveApplicationToken(ctx, rawToken)
	if err != nil {
		return testworld.Actor{}, err
	}
	return testworld.ObserveActor(bearer.Subject(), bearer, ""), nil
}

func issueEventTestPrincipal(t *testing.T, world *projectfixture.World, credential openplatformfixture.ApplicationInstallationCredential, scopes []string) testworld.Actor {
	t.Helper()
	ctx := t.Context()
	token, err := world.OpenPlatform.IssueApplicationToken(ctx, credential.Installation.TenantID, credential.ClientID, credential.ClientSecret, scopes)
	must(t, err)
	actor, err := resolveInstallation(ctx, world, token.AccessToken)
	must(t, err)
	actor.RequestID = "event-subscription-integration"
	return actor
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

func workItemQueryCaller(actor testworld.Actor) workitemqueryfixture.Caller {
	if actor.IsApplication() {
		bearer := testBearer(actor)
		return workitemqueryfixture.InstallationCaller(bearer.Subject(), bearer.TokenDigest())
	}
	return workitemqueryfixture.MemberCaller(testSubject(actor))
}

func lifecycleFixtureRevision(t *testing.T, world *projectfixture.World, actor testworld.Actor, projectID, recordID string) workitemmodel.WorkItemRevision {
	t.Helper()
	ctx := t.Context()
	current, err := world.WorkItems.Record(ctx, workItemActor(actor), projectID, recordID)
	if err == nil {
		if !current.WorkItemRevision.Valid() {
			t.Fatalf("active work item has no valid revision: %s", recordID)
		}
		return current.WorkItemRevision
	}

	var cursor string
	for {
		page, err := world.WorkItems.ArchivedRecords(ctx, workItemActor(actor), projectID, workitemmodel.RecordPageQuery{Cursor: cursor})
		must(t, err)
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
			t.Fatalf("cannot find archived work item %s", recordID)
		}
	}
}

func createApplicationImportProject(t *testing.T, world *projectfixture.World, owner testworld.Actor, name string) definitionmodel.Project {
	t.Helper()
	ctx := t.Context()
	actor := definitionActorForTest(owner)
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
	template, err := projectfixture.PublishTemplate(ctx, world.Definition, actor, space.ID, draft)
	must(t, err)
	project, err := world.Definition.CreateProject(ctx, actor, configmodel.CreateProjectInput{
		Name: name, SpaceID: space.ID, TemplateID: template.ID, TemplateRevision: template.Revision,
	})
	must(t, err)
	return project
}
