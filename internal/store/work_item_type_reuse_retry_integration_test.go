package store_test

import (
	"testing"

	"ones.local/backend/internal/store"
)

func TestWorkItemTypeReuseStopsAfterConsecutiveFailuresOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	actor := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	space, err := repo.CreateSpace(ctx, actor, "类型复用重试限制")
	must(t, err)
	source, err := repo.CreateProject(ctx, actor, store.CreateProjectInput{Name: "源项目", SpaceID: space.ID})
	must(t, err)
	target, err := repo.CreateProject(ctx, actor, store.CreateProjectInput{Name: "目标项目", SpaceID: space.ID})
	must(t, err)
	_, err = publishProjectDefinition(ctx, repo, actor, source.ID, sampleProjectDefinition())
	must(t, err)
	link, err := repo.CreateWorkItemTypeReuse(ctx, actor, target.ID, store.CreateWorkItemTypeReuseInput{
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
	publishSourceChange := func() {
		t.Helper()
		_, err := editProjectDefinition(ctx, repo, actor, source.ID, func(definition *store.ProjectDefinition) {
			for i := range definition.Types {
				if definition.Types[i].ID == "bug" {
					definition.Types[i].Name += "新版"
				}
			}
		})
		must(t, err)
	}

	draft, err := repo.ProjectDefinitionDraft(ctx, actor, target.ID)
	must(t, err)
	draft, err = repo.SaveProjectDefinitionDraft(ctx, actor, target.ID, store.SaveProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision, Configuration: draft.Configuration,
	})
	must(t, err)
	publishSourceChange()
	blocked := runWorkItemTypeReuse(t, ctx, db, repo, actor, target.ID, link.ID)
	if blocked.State != "blocked" || blocked.IssueCode != "work_item_type_reuse_local_draft" {
		t.Fatalf("temporary draft blocker lost its status: %+v", blocked)
	}
	assertSchedule(1, true)
	_, err = repo.PublishProjectDefinitionDraft(ctx, actor, target.ID, store.PublishProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision,
	})
	must(t, err)
	synced := runWorkItemTypeReuse(t, ctx, db, repo, actor, target.ID, link.ID)
	if synced.State != "active" || synced.IssueCode != "" || synced.SourceRevision <= link.SourceRevision {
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
		ran, err := repo.RunNextWorkItemTypeReuse(ctx)
		if !ran || err == nil {
			t.Fatalf("attempt %d did not report the audit failure: ran=%t, err=%v", attempt, ran, err)
		}
		assertSchedule(attempt, attempt < 10)
	}
	links, err := repo.WorkItemTypeReuses(ctx, actor, target.ID)
	must(t, err)
	if len(links) != 1 || links[0].State != "blocked" || links[0].IssueCode != "work_item_type_reuse_retry_exhausted" ||
		links[0].SourceRevision != synced.SourceRevision || links[0].TargetProjectRevision != synced.TargetProjectRevision {
		t.Fatalf("exhausted synchronization lost the last successful state: %+v", links)
	}
	targetConfig, err := repo.Config(ctx, actor, target.ID)
	must(t, err)
	if targetConfig.Revision != synced.TargetProjectRevision {
		t.Fatalf("failed sync left a partially committed project revision: %+v", targetConfig)
	}

	_, err = db.ExecContext(ctx, `ALTER TABLE audit_events DROP CONSTRAINT refuse_type_reuse_audit`)
	must(t, err)
	publishSourceChange()
	ran, err := repo.RunNextWorkItemTypeReuse(ctx)
	must(t, err)
	if ran {
		t.Fatal("publishing the source rescheduled an exhausted link")
	}
	assertSchedule(10, false)
}
