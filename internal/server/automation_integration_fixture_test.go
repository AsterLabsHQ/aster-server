package server_test

import (
	"context"
	"database/sql"
	"slices"
	"sync"
	"testing"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/openplatformfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func installAutomationApp(t *testing.T, world *projectfixture.World, owner testworld.Actor,
	project definitionmodel.Project, name, role string, scopes []string,
) openplatformfixture.ApplicationInstallationCredential {
	t.Helper()
	ctx, subject := t.Context(), identityTestSubject(t, owner)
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
	return installAutomationApp(t, world, admin, project, "状态流转执行身份", "editor", automationmodel.ExecutorScopes())
}

func statusAutomationEventID(t *testing.T, db *sql.DB, actor testworld.Actor, project definitionmodel.Project, record workitemmodel.Record, eventType string) string {
	t.Helper()
	var id string
	must(t, db.QueryRowContext(t.Context(), `SELECT event_id FROM event_outbox WHERE (tenant_id,project_id,event_type)=($1,$2,$3)
		AND payload #>> '{resource,id}'=$4 AND (payload #>> '{resource,revision}')::bigint=$5`, actor.TenantID, project.ID, eventType, record.ID, record.Revision).Scan(&id))
	return id
}

func workflowBatchAttempt(t *testing.T, flow configmodel.RecordNodeFlow, nodeID string, attempt int) configmodel.RecordNodeAttempt {
	t.Helper()
	for _, value := range flow.Attempts {
		if value.NodeID == nodeID && value.Attempt == attempt {
			return value
		}
	}
	t.Fatalf("missing node %s attempt %d in %+v", nodeID, attempt, flow.Attempts)
	return configmodel.RecordNodeAttempt{}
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

func automationActorForAPITest(t *testing.T, actor testworld.Actor) automationmodel.Actor {
	t.Helper()
	return automationmodel.Actor{
		TenantID: actor.TenantID, MemberID: actor.MemberID, RequestID: actor.RequestID,
		AppID: actor.AppID, InstallationID: actor.InstallationID, TokenDigest: workItemActorForAPITest(t, actor).Bearer.TokenDigest(),
	}
}

func automationPlanRootRevision(t *testing.T, world *projectfixture.World, actor testworld.Actor, projectID, recordID string) planningmodel.WorkItemRevision {
	t.Helper()
	return planningmodel.WorkItemRevision(currentWorkItemRevision(t, world, actor, projectID, recordID))
}

func automationPlanSettingsRevision(t *testing.T, world *projectfixture.World, actor testworld.Actor, projectID, recordID string) planningmodel.PlanSettingsRevision {
	t.Helper()
	plan, err := world.Planning.RecordPlan(t.Context(), planningActorForAPITest(t, actor), projectID, recordID)
	must(t, err)
	if plan.Settings.FullRevision == nil {
		t.Fatalf("missing plan settings revision for work item %s", recordID)
	}
	return *plan.Settings.FullRevision
}

func automationNodeActionRevision(t *testing.T, world *projectfixture.World, actor testworld.Actor, projectID, recordID, nodeID string) workitemmodel.RecordNodeRevision {
	t.Helper()
	flow, err := world.Nodes.RecordNodeFlow(t.Context(), workItemActorForAPITest(t, actor), projectID, recordID)
	must(t, err)
	node := requireNodeState(t, flow, nodeID, "active")
	if !node.ActionRevision.Valid() {
		t.Fatalf("missing action revision for node %s in work item %s", nodeID, recordID)
	}
	return node.ActionRevision
}

func automationNodeAssigneeRevision(t *testing.T, world *projectfixture.World, actor testworld.Actor, projectID, recordID, nodeID string) workitemmodel.RecordNodeRevision {
	t.Helper()
	flow, err := world.Nodes.RecordNodeFlow(t.Context(), workItemActorForAPITest(t, actor), projectID, recordID)
	must(t, err)
	index := slices.IndexFunc(flow.Nodes, func(node configmodel.RecordNode) bool { return node.NodeID == nodeID })
	if index < 0 || !flow.Nodes[index].AssigneeRevision.Valid() {
		t.Fatalf("missing assignee revision for node %s in work item %s", nodeID, recordID)
	}
	return flow.Nodes[index].AssigneeRevision
}

func drainAutomation(t *testing.T, ctx context.Context, world *projectfixture.World) {
	t.Helper()
	const workers = 3
	var wg sync.WaitGroup
	errCh := make(chan error, workers)
	for range workers {
		wg.Go(func() {
			for range 32 {
				advanced, err := world.Automation.RunNextAutomation(ctx)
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
	advanced, err := world.Automation.RunNextAutomation(ctx)
	must(t, err)
	if advanced {
		t.Fatal("automation did not drain its pending candidates")
	}
}
