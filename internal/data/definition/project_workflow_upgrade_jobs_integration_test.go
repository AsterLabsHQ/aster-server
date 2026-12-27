package definition_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestProjectWorkflowAutomaticUpgradeOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	actor := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(actor), "流程自动升级")
	must(t, err)
	definition := projectfixture.NodeFlowDefinition()
	graph := definition.Workflows[0].NodeFlow
	graph.Nodes = graph.Nodes[:3]
	graph.Nodes[0].FormID, graph.Nodes[2].FormID = "", ""
	graph.Edges = []configmodel.ProjectNodeEdge{{From: "intake", To: "build"}, {From: "build", To: "verify"}}
	release := publishDefinitionTemplate(t, repo, actor, space.ID, definition)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(actor), configmodel.CreateProjectInput{Name: "缺陷流程", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
	must(t, err)

	create := func(title string, completedNodes ...string) workitemmodel.Record {
		t.Helper()
		item, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(actor), project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: "delivery", Title: title, Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"已提交的验证记录"`)},
			RoleAssignments: map[string][]string{"lead": {actor.MemberID}, "developer": {actor.MemberID}, "qa": {actor.MemberID}},
		}, "")
		must(t, err)
		for _, node := range completedNodes {
			flow, err := repo.Nodes.ActOnRecordNode(ctx, workItemActor(actor), project.ID, item.ID, node, workitemmodel.RecordNodeActionInput{
				Revision: nodeActionFixtureRevision(t, repo.Nodes, actor, project.ID, item.ID, node), Attempt: 1, Action: "confirm",
			})
			must(t, err)
			item.Revision = flow.Revision
		}
		return item
	}
	intake := create("在提交")
	build := create("在修复", "intake")
	verify := create("在验证", "intake", "build")
	completed := create("已完成", "intake", "build", "verify")

	graph.Nodes = graph.Nodes[:2]
	graph.Edges = graph.Edges[:1]
	definition.Revision = 0
	current, err := repo.Definition.ProjectDefinitionDraft(ctx, definitionActorForTest(actor), project.ID)
	must(t, err)
	draft, err := repo.Definition.SaveProjectDefinitionDraft(ctx, definitionActorForTest(actor), project.ID, configmodel.SaveProjectDefinitionDraftInput{
		Revision: current.Revision, BaseProjectRevision: current.BaseProjectRevision, Configuration: definition,
	})
	must(t, err)
	input := configmodel.PreviewProjectDefinitionDraftInput{Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision}
	standard, err := repo.Definition.PreviewProjectDefinitionDraft(ctx, definitionActorForTest(actor), project.ID, input)
	must(t, err)
	input.AutoUpgradeUnfinished = true
	preview, err := repo.Definition.PreviewProjectDefinitionDraft(ctx, definitionActorForTest(actor), project.ID, input)
	must(t, err)
	want := configmodel.ProjectWorkflowUpgradeCounts{Eligible: 2, NeedsConfirmation: 1, Completed: 1}
	if !preview.CanPublish || preview.WorkflowUpgrade == nil || *preview.WorkflowUpgrade != want || preview.PreviewHash == standard.PreviewHash {
		t.Fatalf("unexpected automatic upgrade preview: %+v", preview)
	}
	publish := configmodel.PublishProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision, AutoUpgradeUnfinished: true, PreviewHash: standard.PreviewHash,
	}
	_, err = repo.Definition.PublishProjectDefinitionDraft(ctx, definitionActorForTest(actor), project.ID, publish)
	requireDomainError(t, err, http.StatusConflict, "stale_project_definition_preview")
	publish.PreviewHash = preview.PreviewHash
	published, err := repo.Definition.PublishProjectDefinitionDraft(ctx, definitionActorForTest(actor), project.ID, publish)
	must(t, err)
	_, err = editProjectDefinition(ctx, repo, actor, project.ID, func(current *configmodel.ProjectDefinition) {
		current.Fields[0].Name = "调整字段显示名称"
	})
	must(t, err)
	staged, err := repo.Definition.ProjectWorkflowUpgrade(ctx, definitionActorForTest(actor), project.ID, published.Revision, "", 10)
	must(t, err)
	if staged.State != "pending" || len(staged.Items) != 0 {
		t.Fatalf("upgrade ran before the worker claimed it: %+v", staged)
	}
	_, err = db.ExecContext(ctx, `ALTER TABLE audit_events ADD CONSTRAINT reject_automatic_upgrade_history
		CHECK (event_type <> 'work_item.workflow_migrated') NOT VALID`)
	must(t, err)
	processed, err := repo.Definition.RunNextProjectWorkflowUpgrade(ctx)
	if !processed || err == nil {
		t.Fatalf("worker did not report the failed transaction: %t, %v", processed, err)
	}
	var attempts int
	must(t, db.QueryRowContext(ctx, `SELECT attempts FROM project_workflow_upgrade_jobs
		WHERE (tenant_id,project_id,definition_revision)=($1,$2,$3)`, actor.TenantID, project.ID, published.Revision).Scan(&attempts))
	failed, err := repo.Definition.ProjectWorkflowUpgrade(ctx, definitionActorForTest(actor), project.ID, published.Revision, "", 10)
	must(t, err)
	old, err := repo.WorkItems.Record(ctx, workItemActor(actor), project.ID, intake.ID)
	must(t, err)
	if failed.State != "pending" || len(failed.Items) != 0 || attempts != 1 || old.Revision != intake.Revision {
		t.Fatalf("failed batch left partial writes or lost its retry: %+v, attempts=%d, revision=%d", failed, attempts, old.Revision)
	}
	_, err = db.ExecContext(ctx, "ALTER TABLE audit_events DROP CONSTRAINT reject_automatic_upgrade_history")
	must(t, err)
	_, err = db.ExecContext(ctx, `UPDATE project_workflow_upgrade_jobs SET available_at=clock_timestamp()
		WHERE (tenant_id,project_id,definition_revision)=($1,$2,$3)`, actor.TenantID, project.ID, published.Revision)
	must(t, err)
	_, err = db.ExecContext(ctx, `UPDATE background_job_leases SET available_at=clock_timestamp()
		WHERE (queue_kind,tenant_id,scope_id,job_key)=('workflow_upgrade',$1,$2,$3::bigint::text)`, actor.TenantID, project.ID, published.Revision)
	must(t, err)
	processed, err = repo.Definition.RunNextProjectWorkflowUpgrade(ctx)
	must(t, err)
	if !processed {
		t.Fatal("worker did not claim the requested upgrade")
	}
	page, err := repo.Definition.ProjectWorkflowUpgrade(ctx, definitionActorForTest(actor), project.ID, published.Revision, "", 2)
	must(t, err)
	if page.State != "finished" || page.Upgraded != 2 || page.NeedsConfirmation != 1 || page.Completed != 1 ||
		len(page.Items) != 2 || page.NextAfter == "" {
		t.Fatalf("unexpected upgrade result: %+v", page)
	}
	must(t, db.QueryRowContext(ctx, `SELECT attempts FROM project_workflow_upgrade_jobs
		WHERE (tenant_id,project_id,definition_revision)=($1,$2,$3)`, actor.TenantID, project.ID, published.Revision).Scan(&attempts))
	if attempts != 0 {
		t.Fatalf("successful batch left %d consecutive failures", attempts)
	}
	tail, err := repo.Definition.ProjectWorkflowUpgrade(ctx, definitionActorForTest(actor), project.ID, published.Revision, page.NextAfter, 2)
	must(t, err)
	if len(tail.Items) != 2 || tail.NextAfter != "" {
		t.Fatalf("unexpected second result page: %+v", tail)
	}
	results := make(map[string]string)
	for _, item := range append(page.Items, tail.Items...) {
		results[item.RecordID] = item.Status
	}
	for _, item := range []workitemmodel.Record{intake, build, verify, completed} {
		wantResult := "upgraded"
		switch item.ID {
		case verify.ID:
			wantResult = "needs_confirmation"
		case completed.ID:
			wantResult = "completed"
		}
		after, err := repo.WorkItems.Record(ctx, workItemActor(actor), project.ID, item.ID)
		must(t, err)
		if results[item.ID] != wantResult || after.HasNewWorkflowVersion != (wantResult != "upgraded") ||
			string(after.Values["evidence"]) != string(item.Values["evidence"]) {
			t.Fatalf("unexpected result for %q: %v, %+v", item.Title, results[item.ID], after)
		}
		history, err := repo.WorkItems.RecordHistory(ctx, workItemActor(actor), project.ID, item.ID, workitemmodel.RecordPageQuery{Limit: 30})
		must(t, err)
		migrated := slices.ContainsFunc(history.Items, func(entry workitemmodel.RecordHistoryEntry) bool {
			return entry.Type == "work_item.workflow_migrated" && entry.Actor.ID == actor.MemberID
		})
		if migrated != (wantResult == "upgraded") {
			t.Fatalf("unexpected workflow upgrade history for %q: %+v", item.Title, history)
		}
	}
	processed, err = repo.Definition.RunNextProjectWorkflowUpgrade(ctx)
	must(t, err)
	if processed {
		t.Fatal("finished upgrade was executed twice")
	}
	releases, err := repo.Definition.ProjectDefinitionReleases(ctx, definitionActorForTest(actor), project.ID, 0, 5)
	must(t, err)
	if !slices.ContainsFunc(releases.Items, func(release configmodel.ProjectDefinitionReleaseSummary) bool {
		return release.Revision == published.Revision && release.WorkflowUpgradeState == "finished"
	}) {
		t.Fatalf("published definition did not expose its upgrade result: %+v", releases)
	}
}

func TestProjectWorkflowUpgradeBlocksAfterConsecutiveFailuresOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	actor := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(actor), "流程升级重试")
	must(t, err)
	definition := projectfixture.SampleDefinition()
	template := publishDefinitionTemplate(t, repo, actor, space.ID, definition)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(actor), configmodel.CreateProjectInput{Name: "重试上限", SpaceID: space.ID, TemplateID: template.ID, TemplateRevision: template.Revision})
	must(t, err)
	item, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(actor), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "旧流程工作项"}, "")
	must(t, err)
	reviseWorkflow(&definition.Workflows[0])
	current, err := repo.Definition.ProjectDefinitionDraft(ctx, definitionActorForTest(actor), project.ID)
	must(t, err)
	draft, err := repo.Definition.SaveProjectDefinitionDraft(ctx, definitionActorForTest(actor), project.ID, configmodel.SaveProjectDefinitionDraftInput{
		Revision: current.Revision, BaseProjectRevision: current.BaseProjectRevision, Configuration: definition,
	})
	must(t, err)
	preview, err := repo.Definition.PreviewProjectDefinitionDraft(ctx, definitionActorForTest(actor), project.ID, configmodel.PreviewProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision, AutoUpgradeUnfinished: true,
	})
	must(t, err)
	published, err := repo.Definition.PublishProjectDefinitionDraft(ctx, definitionActorForTest(actor), project.ID, configmodel.PublishProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision,
		AutoUpgradeUnfinished: true, PreviewHash: preview.PreviewHash,
	})
	must(t, err)

	_, err = db.ExecContext(ctx, `ALTER TABLE audit_events ADD CONSTRAINT reject_automatic_upgrade_history
		CHECK (event_type <> 'work_item.workflow_migrated') NOT VALID`)
	must(t, err)
	_, err = db.ExecContext(ctx, `CREATE FUNCTION fixture_slow_workflow_upgrade() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF NEW.event_type='work_item.workflow_migrated' THEN PERFORM pg_sleep(20); END IF;
			RETURN NEW;
		END $$;
		CREATE TRIGGER fixture_slow_workflow_upgrade BEFORE INSERT ON audit_events
		FOR EACH ROW EXECUTE FUNCTION fixture_slow_workflow_upgrade()`)
	must(t, err)
	makeDue := func() {
		t.Helper()
		_, err := db.ExecContext(ctx, `UPDATE project_workflow_upgrade_jobs SET available_at=clock_timestamp()
			WHERE (tenant_id,project_id,definition_revision)=($1,$2,$3)`, actor.TenantID, project.ID, published.Revision)
		must(t, err)
		_, err = db.ExecContext(ctx, `UPDATE background_job_leases SET available_at=clock_timestamp()
			WHERE (queue_kind,tenant_id,scope_id,job_key)=('workflow_upgrade',$1,$2,$3::bigint::text)`, actor.TenantID, project.ID, published.Revision)
		must(t, err)
	}
	for attempt := 1; attempt <= 10; attempt++ {
		makeDue()
		runCtx, cancel := ctx, func() {}
		if attempt == 1 {
			runCtx, cancel = context.WithTimeout(ctx, time.Second)
		}
		processed, err := repo.Definition.RunNextProjectWorkflowUpgrade(runCtx)
		cancel()
		if !processed || err == nil {
			t.Fatalf("attempt %d did not report the migration failure: %t, %v", attempt, processed, err)
		}
		if attempt == 1 {
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("first attempt must persist its failure after timeout, got %v", err)
			}
			_, err := db.ExecContext(ctx, `DROP TRIGGER fixture_slow_workflow_upgrade ON audit_events`)
			must(t, err)
		}
		status, err := repo.Definition.ProjectWorkflowUpgrade(ctx, definitionActorForTest(actor), project.ID, published.Revision, "", 10)
		must(t, err)
		var attempts int
		var finished bool
		must(t, db.QueryRowContext(ctx, `SELECT attempts,finished_at IS NOT NULL FROM project_workflow_upgrade_jobs
			WHERE (tenant_id,project_id,definition_revision)=($1,$2,$3)`, actor.TenantID, project.ID, published.Revision).Scan(&attempts, &finished))
		wantState, wantCode := "pending", ""
		if attempt == 10 {
			wantState, wantCode = "blocked", "workflow_upgrade_retry_exhausted"
		}
		if attempts != attempt || finished != (attempt == 10) || status.State != wantState || status.ErrorCode != wantCode ||
			status.Upgraded != 0 || len(status.Items) != 0 {
			t.Fatalf("unexpected job after attempt %d: attempts=%d finished=%t status=%+v", attempt, attempts, finished, status)
		}
	}

	release, err := repo.Definition.ProjectDefinitionRelease(ctx, definitionActorForTest(actor), project.ID, published.Revision)
	must(t, err)
	if release.WorkflowUpgradeState != "blocked" {
		t.Fatalf("definition release did not expose blocked upgrade: %+v", release)
	}
	after, err := repo.WorkItems.Record(ctx, workItemActor(actor), project.ID, item.ID)
	must(t, err)
	if after.Revision != item.Revision || !after.HasNewWorkflowVersion {
		t.Fatalf("failed batches changed the work item: %+v", after)
	}
	_, err = db.ExecContext(ctx, "ALTER TABLE audit_events DROP CONSTRAINT reject_automatic_upgrade_history")
	must(t, err)
	makeDue()
	processed, err := repo.Definition.RunNextProjectWorkflowUpgrade(ctx)
	must(t, err)
	if processed {
		t.Fatal("blocked job was claimed again after the failure went away")
	}
}
