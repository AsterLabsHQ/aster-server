package definition_test

import (
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestWorkItemTypeReuseStopsAfterConsecutiveFailuresOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	actor := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(actor), "类型复用重试限制")
	must(t, err)
	source, err := repo.Definition.CreateProject(ctx, definitionActorForTest(actor), configmodel.CreateProjectInput{Name: "源项目", SpaceID: space.ID})
	must(t, err)
	target, err := repo.Definition.CreateProject(ctx, definitionActorForTest(actor), configmodel.CreateProjectInput{Name: "目标项目", SpaceID: space.ID})
	must(t, err)
	_, err = publishProjectDefinition(ctx, repo, actor, source.ID, projectfixture.SampleDefinition())
	must(t, err)
	link, err := repo.Definition.CreateWorkItemTypeReuse(ctx, definitionActorForTest(actor), target.ID, configmodel.CreateWorkItemTypeReuseInput{
		SourceProjectID: source.ID, SourceTypeID: "bug",
	})
	must(t, err)
	link = runWorkItemTypeReuse(t, ctx, db, repo, actor, target.ID, link.ID)
	assertSchedule := func(wantFailures int, wantScheduled bool) {
		t.Helper()
		var failures int
		var scheduled bool
		must(t, db.QueryRowContext(ctx, `SELECT consecutive_failures,next_attempt_at IS NOT NULL FROM work_item_type_reuses
			WHERE (tenant_id,target_project_id,id)=($1,$2,$3)`, actor.TenantID, target.ID, link.ID).Scan(&failures, &scheduled))
		if failures != wantFailures || scheduled != wantScheduled {
			t.Fatalf("reuse failures and schedule = %d, %t, want %d, %t", failures, scheduled, wantFailures, wantScheduled)
		}
	}
	readLink := func() configmodel.WorkItemTypeReuse {
		t.Helper()
		links, err := repo.Definition.WorkItemTypeReuses(ctx, definitionActorForTest(actor), target.ID)
		must(t, err)
		if len(links) != 1 || links[0].ID != link.ID {
			t.Fatalf("unexpected reuse links: %+v", links)
		}
		return links[0]
	}
	runScheduled := func() configmodel.WorkItemTypeReuse {
		t.Helper()
		ran, err := repo.Definition.RunNextWorkItemTypeReuse(ctx)
		must(t, err)
		if !ran {
			t.Fatal("publication did not schedule reuse")
		}
		return readLink()
	}
	publishSourceChange := func() {
		t.Helper()
		_, err := editProjectDefinition(ctx, repo, actor, source.ID, func(definition *configmodel.ProjectDefinition) {
			for i := range definition.Types {
				if definition.Types[i].ID == "bug" {
					definition.Types[i].Name += "新版"
				}
			}
		})
		must(t, err)
	}

	draft, err := repo.Definition.ProjectDefinitionDraft(ctx, definitionActorForTest(actor), target.ID)
	must(t, err)
	draft, err = repo.Definition.SaveProjectDefinitionDraft(ctx, definitionActorForTest(actor), target.ID, configmodel.SaveProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision, Configuration: draft.Configuration,
	})
	must(t, err)
	publishSourceChange()
	for attempt := 1; attempt <= 12; attempt++ {
		waiting := runWorkItemTypeReuse(t, ctx, db, repo, actor, target.ID, link.ID)
		if waiting.State != "blocked" || waiting.IssueCode != "work_item_type_reuse_local_draft" || waiting.SyncStopped {
			t.Fatalf("attempt %d stopped while waiting for a draft: %+v", attempt, waiting)
		}
		assertSchedule(0, true)
	}
	_, err = repo.Definition.PublishProjectDefinitionDraft(ctx, definitionActorForTest(actor), target.ID, configmodel.PublishProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision,
	})
	must(t, err)
	synced := runScheduled()
	if synced.State != "active" || synced.IssueCode != "" || synced.SyncStopped || synced.SourceRevision <= link.SourceRevision {
		t.Fatalf("temporary blocker did not recover: %+v", synced)
	}
	assertSchedule(0, true)

	_, err = db.ExecContext(ctx, `ALTER TABLE audit_events ADD CONSTRAINT refuse_type_reuse_audit
		CHECK (event_type NOT IN ('project.type_reuse_synced','project.type_reuse_blocked')) NOT VALID`)
	must(t, err)
	publishSourceChange()
	for attempt := 1; attempt <= 10; attempt++ {
		_, err := db.ExecContext(ctx, `UPDATE work_item_type_reuses SET next_attempt_at=clock_timestamp()
			WHERE (tenant_id,target_project_id,id)=($1,$2,$3)`, actor.TenantID, target.ID, link.ID)
		must(t, err)
		ran, err := repo.Definition.RunNextWorkItemTypeReuse(ctx)
		if !ran || err == nil {
			t.Fatalf("attempt %d did not report the audit failure: ran=%t, err=%v", attempt, ran, err)
		}
		assertSchedule(attempt, attempt < 10)
	}
	stopped := readLink()
	if stopped.State != "blocked" || !stopped.SyncStopped || stopped.IssueCode != "work_item_type_reuse_retry_exhausted" ||
		stopped.SourceRevision != synced.SourceRevision || stopped.TargetProjectRevision != synced.TargetProjectRevision {
		t.Fatalf("exhausted synchronization lost the last successful state: %+v", stopped)
	}
	targetConfig, err := repo.Definition.Config(ctx, definitionActorForTest(actor), target.ID)
	must(t, err)
	if targetConfig.Revision != synced.TargetProjectRevision {
		t.Fatalf("failed sync left a partially committed project revision: %+v", targetConfig)
	}

	_, err = db.ExecContext(ctx, `ALTER TABLE audit_events DROP CONSTRAINT refuse_type_reuse_audit`)
	must(t, err)
	ran, err := repo.Definition.RunNextWorkItemTypeReuse(ctx)
	must(t, err)
	if ran {
		t.Fatal("worker retried an exhausted link without a new release")
	}
	assertSchedule(10, false)

	_, err = editProjectDefinition(ctx, repo, actor, target.ID, func(definition *configmodel.ProjectDefinition) {
		definition.Types = append(definition.Types, configmodel.ProjectWorkItemType{ID: "local-task", Key: "local-task", Name: "本地工作项"})
	})
	must(t, err)
	assertSchedule(0, true)
	if readLink().SyncStopped {
		t.Fatal("rescheduled link still reports stopped")
	}
	if resumed := runScheduled(); resumed.State != "active" || resumed.SourceRevision <= stopped.SourceRevision {
		t.Fatalf("target publication did not restore synchronization: %+v", resumed)
	}

	// A previously stopped link can still carry a domain reason from the old
	// worker, such as an unpublished draft. Its scheduling flag is independent.
	_, err = db.ExecContext(ctx, `UPDATE work_item_type_reuses SET state='blocked', next_attempt_at=NULL,
		consecutive_failures=10,last_issue_code='work_item_type_reuse_local_draft'
		WHERE (tenant_id,target_project_id,id)=($1,$2,$3)`, actor.TenantID, target.ID, link.ID)
	must(t, err)
	stopped = readLink()
	if !stopped.SyncStopped || stopped.IssueCode != "work_item_type_reuse_local_draft" {
		t.Fatalf("missing stopped flag alongside the domain reason: %+v", stopped)
	}
	publishSourceChange()
	assertSchedule(0, true)
	if resumed := runScheduled(); resumed.State != "active" || resumed.SyncStopped || resumed.SourceRevision <= stopped.SourceRevision {
		t.Fatalf("source project publication did not restore synchronization: %+v", resumed)
	}
}

func TestWorkItemTypeReuseSourceTemplatePublicationResumesStoppedSyncOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	actor := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(actor), "模板源复用恢复")
	must(t, err)
	definition := projectfixture.SampleDefinition()
	template := publishDefinitionTemplate(t, repo, actor, space.ID, definition)
	custom, err := repo.Definition.CreateProject(ctx, definitionActorForTest(actor), configmodel.CreateProjectInput{Name: "模板来源项目", SpaceID: space.ID, TemplateID: template.ID, TemplateRevision: template.Revision})
	must(t, err)
	source, err := projectfixture.CaptureTemplate(ctx, repo.Definition, definitionActorForTest(actor), configmodel.CreateTemplateInput{ProjectID: custom.ID, Name: "可复用模板"})
	must(t, err)
	target, err := repo.Definition.CreateProject(ctx, definitionActorForTest(actor), configmodel.CreateProjectInput{Name: "模板复用目标", SpaceID: space.ID})
	must(t, err)
	link, err := repo.Definition.CreateWorkItemTypeReuse(ctx, definitionActorForTest(actor), target.ID, configmodel.CreateWorkItemTypeReuseInput{
		SourceTemplateID: source.ID, SourceTypeID: "bug",
	})
	must(t, err)
	link = runWorkItemTypeReuse(t, ctx, db, repo, actor, target.ID, link.ID)
	_, err = db.ExecContext(ctx, `UPDATE work_item_type_reuses SET state='blocked',next_attempt_at=NULL,
		consecutive_failures=10,last_issue_code='work_item_type_reuse_retry_exhausted'
		WHERE (tenant_id,target_project_id,id)=($1,$2,$3)`, actor.TenantID, target.ID, link.ID)
	must(t, err)
	draft, err := repo.Definition.TemplateDraft(ctx, definitionActorForTest(actor), source.ID)
	must(t, err)
	definition.Types[0].Name = "新版缺陷"
	saved, err := repo.Definition.SaveTemplateDraft(ctx, definitionActorForTest(actor), source.ID, configmodel.SaveProjectTemplateDraftInput{
		DraftRevision: draft.DraftRevision, Name: source.Name, Definition: &definition,
	})
	must(t, err)
	release, err := repo.Definition.PublishTemplateDraft(ctx, definitionActorForTest(actor), source.ID, configmodel.PublishProjectTemplateDraftInput{
		DraftRevision: saved.DraftRevision,
	})
	must(t, err)
	var attempts int
	var scheduled bool
	must(t, db.QueryRowContext(ctx, `SELECT consecutive_failures,next_attempt_at<=clock_timestamp()
		FROM work_item_type_reuses WHERE (tenant_id,target_project_id,id)=($1,$2,$3)`,
		actor.TenantID, target.ID, link.ID).Scan(&attempts, &scheduled))
	if attempts != 0 || !scheduled {
		t.Fatalf("template publication left failures=%d and due=%t", attempts, scheduled)
	}
	ran, err := repo.Definition.RunNextWorkItemTypeReuse(ctx)
	must(t, err)
	if !ran {
		t.Fatal("worker did not resume the stopped template reuse")
	}
	links, err := repo.Definition.WorkItemTypeReuses(ctx, definitionActorForTest(actor), target.ID)
	must(t, err)
	if len(links) != 1 || links[0].SourceRevision != release.Revision || links[0].TargetTypeID != link.TargetTypeID ||
		links[0].State != "active" || links[0].SyncStopped {
		t.Fatalf("unexpected template reuse after publication: %+v", links)
	}
}
