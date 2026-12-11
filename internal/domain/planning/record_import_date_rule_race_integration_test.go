package planning_test

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"ones.local/backend/internal/definitionkit"
	"ones.local/backend/internal/definitionkit/configmodel"
	"ones.local/backend/internal/planningkit"
	"ones.local/backend/internal/platform/schema"
	"ones.local/backend/internal/testworld"
	"ones.local/backend/internal/testworld/importexportfixture"
	"ones.local/backend/internal/testworld/pgfixture"
	"ones.local/backend/internal/testworld/projectfixture"
	"ones.local/backend/internal/workitemkit"
)

func TestRecordImportReplicasDoNotCreateRowsWithoutDateRuleDiscoveryOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	pause := &importDateRuleDiscoveryPause{reached: make(chan struct{}), resume: make(chan struct{})}
	world := projectfixture.New(pgfixture.OpenWithTracer(t, ctx, pause))
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	owner := definitionActorForTest(admin)
	space, err := world.Definition.CreateSpace(ctx, owner, "Concurrent import date rules")
	must(t, err)
	definition := projectfixture.NodeFlowDefinition()
	definition.Types = append(definition.Types, configmodel.ProjectWorkItemType{
		ID: "peer-task", Key: "peer-task", Name: "Peer task", IsTask: true,
	})
	workflow := definition.Workflows[0].ID
	definition.Workflows[0].NodeFlow.CrossProjectDateRulePresets = []configmodel.ProjectCrossProjectDateRulePreset{
		{ID: "input", PeerKey: "upstream", NodeID: "build", Direction: "peer_to_local", SourceDate: "finish", TargetDate: "start"},
	}
	release := publishPlanTemplate(t, world, admin, space.ID, definition)
	newProject := func(name string) definitionkit.Project {
		t.Helper()
		project, err := world.Definition.CreateProject(ctx, owner, configmodel.CreateProjectInput{
			Name: name, SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision,
		})
		must(t, err)
		return project
	}
	source, target := newProject("Date source"), newProject("Import destination")
	upstream, err := world.WorkItems.CreateRecord(ctx, workItemActor(admin), source.ID, workitemkit.CreateWorkItemInput{
		TypeID: "peer-task", Title: "Upstream milestone",
		Schedule: &workitemkit.Schedule{StartDate: "2026-12-07", DueDate: "2026-12-07"},
	}, "")
	must(t, err)
	_, err = world.Planning.ReplaceProjectCrossProjectDateRuleBindings(ctx, planningActor(admin), target.ID, planningkit.ReplaceProjectCrossProjectDateRuleBindingsInput{
		ExpectedRevision: 0,
		Bindings: []planningkit.ProjectCrossProjectDateRuleBinding{
			{WorkflowID: workflow, Key: "upstream", CrossProjectPlanEndpoint: planningkit.CrossProjectPlanEndpoint{
				ProjectID: source.ID, RootRecordID: upstream.ID, ActivityID: "record:" + upstream.ID,
			}},
		},
	})
	must(t, err)
	subject, err := admin.AuthorizationSubject()
	must(t, err)
	actor := importexportfixture.Actor{Subject: subject}
	importer := world.ImportExport
	session, err := importer.CreateRecordImport(ctx, actor, target.ID, importexportfixture.CreateRecordImportInput{
		TypeID: "delivery", FileName: "replicas.csv", Content: strings.NewReader("__title\nFirst\nSecond\nThird\n"),
	})
	must(t, err)
	preview, err := importer.PreviewRecordImport(ctx, actor, target.ID, session.ID)
	must(t, err)
	if preview.CreatableRows != 3 {
		t.Fatalf("expected 3 creatable rows, got %+v", preview)
	}
	_, err = importer.ApplyRecordImport(ctx, actor, target.ID, session.ID, importexportfixture.ApplyRecordImportInput{
		PreviewHash: preview.PreviewHash, IdempotencyKey: "replica-date-discovery",
	})
	must(t, err)

	type result struct {
		worked bool
		err    error
	}
	first := make(chan result, 1)
	go func() {
		delayed := context.WithValue(ctx, importDateRulePausedReplica{}, true)
		worked, err := importer.RunNextRecordImportWithLimits(delayed, 2, time.Minute)
		first <- result{worked: worked, err: err}
	}()
	select {
	case <-pause.reached:
	case out := <-first:
		t.Fatalf("first replica finished before its queued batch lock: %+v", out)
	case <-ctx.Done():
		t.Fatal("first replica did not reach its queued batch lock")
	}
	worked, err := importer.RunNextRecordImportWithLimits(ctx, 1, time.Minute)
	must(t, err)
	if !worked {
		t.Fatal("second replica did not create the first row")
	}
	close(pause.resume)
	out := <-first
	must(t, out.err)
	if !out.worked {
		t.Fatal("first replica did not create its remaining prepared row")
	}
	session, err = importer.RecordImport(ctx, actor, target.ID, session.ID)
	must(t, err)
	if session.CreatedRows != 2 || session.Status != importexportfixture.RecordImportStatusRunning {
		t.Fatalf("first replica must defer the undiscovered third row: %+v", session)
	}
	worked, err = importer.RunNextRecordImportWithLimits(ctx, 2, time.Minute)
	must(t, err)
	if !worked {
		t.Fatal("fresh discovery did not create the deferred row")
	}
	workspace, err := world.WorkItems.Workspace(ctx, workItemActor(admin), target.ID)
	must(t, err)
	if len(workspace.Records) != 3 {
		t.Fatalf("created %d records, want 3", len(workspace.Records))
	}
	for _, record := range workspace.Records {
		plan, err := world.Planning.RecordPlan(ctx, planningActor(admin), target.ID, record.ID)
		must(t, err)
		if plan.PendingCrossProjectDateRules != nil || len(plan.Settings.NodeSchedules) != 1 ||
			plan.Settings.NodeSchedules[0].NodeID != "build" || plan.Settings.NodeSchedules[0].Schedule.StartDate != "2026-12-08" {
			t.Fatalf("%q upstream plan: schedules=%+v, pending=%+v", record.Title, plan.Settings.NodeSchedules, plan.PendingCrossProjectDateRules)
		}
	}
}

type importDateRulePausedReplica struct{}

type importDateRuleDiscoveryPause struct {
	reached chan struct{}
	resume  chan struct{}
	waiting atomic.Bool
}

func (p *importDateRuleDiscoveryPause) TraceQueryStart(ctx context.Context, _ *pgx.Conn, q pgx.TraceQueryStartData) context.Context {
	if ctx.Value(importDateRulePausedReplica{}) == true && q.SQL == "SELECT id FROM tenants WHERE id = $1 FOR SHARE" &&
		p.waiting.CompareAndSwap(false, true) {
		close(p.reached)
		select {
		case <-p.resume:
		case <-ctx.Done():
		}
	}
	return ctx
}

func (*importDateRuleDiscoveryPause) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {
}
