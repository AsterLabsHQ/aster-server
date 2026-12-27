package automation_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"slices"
	"sync"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/openplatformfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestMain(m *testing.M) { os.Exit(pgfixture.Run(m)) }

func setWorkerProjectRecycled(t *testing.T, ctx context.Context, db *sql.DB, actor testworld.Actor, projectID string, deleted bool) {
	t.Helper()
	result, err := db.ExecContext(ctx, `UPDATE projects SET lifecycle_revision = lifecycle_revision + 1,
		deleted_at = CASE WHEN $4 THEN statement_timestamp() END,
		deleted_by_member_id = CASE WHEN $4 THEN $3::text END
		WHERE (tenant_id, id) = ($1, $2)`, actor.TenantID, projectID, actor.MemberID, deleted)
	must(t, err)
	if affected, err := result.RowsAffected(); err != nil || affected != 1 {
		t.Fatalf("set project tombstone affected %d rows: %v", affected, err)
	}
}

func setWorkerSpaceRecycled(t *testing.T, ctx context.Context, db *sql.DB, actor testworld.Actor, spaceID string, deleted bool) {
	t.Helper()
	_, err := db.ExecContext(ctx, `UPDATE spaces SET deleted_at = CASE WHEN $3 THEN statement_timestamp() END,
		deleted_by_member_id = CASE WHEN $3 THEN $4::text END, lifecycle_revision = lifecycle_revision + 1
		WHERE (tenant_id,id) = ($1,$2)`, actor.TenantID, spaceID, deleted, actor.MemberID)
	must(t, err)
}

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

func automationActor(actor testworld.Actor) automationmodel.Actor {
	return automationmodel.Actor{
		TenantID: actor.TenantID, MemberID: actor.MemberID, RequestID: actor.RequestID,
		AppID: actor.AppID, InstallationID: actor.InstallationID, TokenDigest: workItemActor(actor).Bearer.TokenDigest(),
	}
}

func installLinkTestApplication(t *testing.T, world *projectfixture.World, owner testworld.Actor,
	project definitionmodel.Project, name, role string, scopes []string,
) openplatformfixture.ApplicationInstallationCredential {
	t.Helper()
	ctx, subject := t.Context(), actorSubject(owner)
	must(t, world.BootstrapTenantAdmin(ctx, owner.TenantID, owner.MemberID))
	app, err := world.OpenPlatform.CreateApplication(ctx, subject, owner.RequestID, openplatformfixture.CreateApplicationInput{Name: name, Visibility: "private", Scopes: scopes})
	must(t, err)
	credential, err := world.OpenPlatform.InstallApplication(ctx, subject, owner.RequestID, openplatformfixture.InstallApplicationInput{ApplicationID: app.ID, Scopes: scopes})
	must(t, err)
	_, err = world.OpenPlatform.PutApplicationProjectGrant(ctx, subject, owner.RequestID, credential.Installation.ID, project.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: role, AutomationAssign: false})
	must(t, err)
	return credential
}

func installStatusAutomationApp(t *testing.T, world *projectfixture.World, admin testworld.Actor, project definitionmodel.Project) openplatformfixture.ApplicationInstallationCredential {
	t.Helper()
	return installLinkTestApplication(t, world, admin, project, "状态流转执行身份", "editor", automationmodel.ExecutorScopes())
}

func issueEventTestPrincipal(t *testing.T, world *projectfixture.World, credential openplatformfixture.ApplicationInstallationCredential, scopes []string) testworld.Actor {
	t.Helper()
	ctx := t.Context()
	token, err := world.OpenPlatform.IssueApplicationToken(ctx, credential.Installation.TenantID, credential.ClientID, credential.ClientSecret, scopes)
	must(t, err)
	bearer, err := world.OpenPlatform.ResolveApplicationToken(ctx, token.AccessToken)
	must(t, err)
	return testworld.ObserveActor(bearer.Subject(), bearer, "automation-integration")
}

func readAutomationProjectDefinition(t *testing.T, world *projectfixture.World, actor testworld.Actor, projectID string) configmodel.ProjectDefinition {
	t.Helper()
	draft, err := world.Definition.ProjectDefinitionDraft(t.Context(), definitionActor(actor), projectID)
	must(t, err)
	return draft.Configuration
}

func publishAutomationProjectDefinition(t *testing.T, world *projectfixture.World, actor testworld.Actor, projectID string, config configmodel.ProjectDefinition) configmodel.ProjectConfig {
	t.Helper()
	ctx, caller := t.Context(), definitionActor(actor)
	current, err := world.Definition.ProjectDefinitionDraft(ctx, caller, projectID)
	must(t, err)
	config.Revision = 0
	draft, err := world.Definition.SaveProjectDefinitionDraft(ctx, caller, projectID, configmodel.SaveProjectDefinitionDraftInput{
		Revision: current.Revision, BaseProjectRevision: current.BaseProjectRevision, Configuration: config,
	})
	must(t, err)
	published, err := world.Definition.PublishProjectDefinitionDraft(ctx, caller, projectID, configmodel.PublishProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision,
	})
	must(t, err)
	return published
}

func planActivityRevision(t *testing.T, world *projectfixture.World, actor testworld.Actor, projectID, rootID, activityID string) planningmodel.PlanActivityRevision {
	t.Helper()
	proof, err := world.Planning.RecordPlanActivityRevision(t.Context(), planningmodel.Actor{Subject: actorSubject(actor)}, projectID, rootID, activityID)
	must(t, err)
	return proof.Revision
}

func requireNodeState(t *testing.T, flow configmodel.RecordNodeFlow, nodeID, expected string) configmodel.RecordNode {
	t.Helper()
	index := slices.IndexFunc(flow.Nodes, func(node configmodel.RecordNode) bool { return node.NodeID == nodeID })
	if index < 0 || flow.Nodes[index].State != expected {
		t.Fatalf("expected node %s to be %s, got %+v", nodeID, expected, flow.Nodes)
	}
	return flow.Nodes[index]
}

func statusAutomationEventID(t *testing.T, db *sql.DB, admin testworld.Actor, project definitionmodel.Project, record workitemmodel.Record, eventType string) string {
	t.Helper()
	var id string
	must(t, db.QueryRowContext(t.Context(), `SELECT event_id FROM event_outbox WHERE (tenant_id,project_id,event_type)=($1,$2,$3)
		AND payload #>> '{resource,id}'=$4 AND (payload #>> '{resource,revision}')::bigint=$5`,
		admin.TenantID, project.ID, eventType, record.ID, record.Revision).Scan(&id))
	return id
}

func drainAutomation(t *testing.T, ctx context.Context, world *projectfixture.World) {
	t.Helper()
	const workers = 3
	var wg sync.WaitGroup
	errors := make(chan error, workers)
	for range workers {
		wg.Go(func() {
			for range 32 {
				advanced, err := world.Automation.RunNextAutomation(ctx)
				if err != nil || !advanced {
					errors <- err
					return
				}
			}
			errors <- context.DeadlineExceeded
		})
	}
	wg.Wait()
	close(errors)
	for err := range errors {
		must(t, err)
	}
	advanced, err := world.Automation.RunNextAutomation(ctx)
	must(t, err)
	if advanced {
		t.Fatal("automation did not drain its pending candidates")
	}
}
