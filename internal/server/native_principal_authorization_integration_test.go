package server_test

import (
	"errors"
	"net/http"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestRecordAuthorizationRejectsMixedAndUnverifiedSubjectsOnPostgres(t *testing.T) {
	ctx := t.Context()
	world := projectfixture.New(pgfixture.Open(t, ctx))
	member := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	project, err := viewFixtureProject(t, world, ctx, member, configmodel.CreateProjectInput{Name: "Direct record authorization"})
	must(t, err)
	_, err = publishAPITestDefinition(ctx, world.Definition, definitionActorForAPITest(t, member), project.ID, projectfixture.SampleDefinition())
	must(t, err)
	record, err := createAPITestRecord(t, world.WorkItems, ctx, member, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "Readable work item"}, "")
	must(t, err)

	scopes := []string{openplatformbiz.ApplicationScopeWorkItemsRead}
	credential := installViewFixtureApp(t, world, member, project, "Record reader", "viewer", scopes)
	installation := issueViewFixtureApp(t, world, credential, scopes)
	memberActor := workItemActorForAPITest(t, member)
	installationActor := workItemActorForAPITest(t, installation)
	for _, actor := range []workitemmodel.Actor{memberActor, installationActor} {
		actual, err := world.WorkItems.Record(ctx, actor, project.ID, record.ID)
		must(t, err)
		if actual.ID != record.ID {
			t.Fatalf("unexpected record: %s", actual.ID)
		}
		for _, projectID := range []string{"", " " + project.ID} {
			_, err := world.WorkItems.Record(ctx, actor, projectID, record.ID)
			requireDomainError(t, err, http.StatusNotFound, "project_not_found")
		}
	}

	if _, err := authz.NewInstallationBearer(memberActor.Subject, installationActor.Bearer.TokenDigest()); !errors.Is(err, authz.ErrInvalidSubject) {
		t.Fatalf("installation credential accepted with a member subject: %v", err)
	}
	if _, err := authz.NewInstallationSubject(installation.TenantID, installation.AppID, ""); !errors.Is(err, authz.ErrInvalidSubject) {
		t.Fatalf("incomplete installation subject accepted: %v", err)
	}
	wrongInstallation, err := authz.NewInstallationSubject(installation.TenantID, installation.AppID, "unrelated-installation")
	must(t, err)
	for _, actor := range []workitemmodel.Actor{
		{Subject: installationActor.Subject},
		{Subject: wrongInstallation, Bearer: installationActor.Bearer},
	} {
		_, err := world.WorkItems.Record(ctx, actor, project.ID, record.ID)
		requireDomainError(t, err, http.StatusUnauthorized, "invalid_token")
	}
	_, err = world.WorkItems.Record(ctx, workitemmodel.Actor{}, project.ID, record.ID)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
}
