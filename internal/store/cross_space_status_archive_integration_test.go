package store_test

import (
	"testing"
	"time"

	"ones.local/backend/internal/store"
)

func TestCrossSpaceStatusArchivesTargetOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	const direction = store.CrossSpaceSyncSourceToTarget
	project := func(name string, archive bool) store.Project {
		t.Helper()
		space, err := repo.CreateSpace(ctx, owner, name)
		must(t, err)
		definition := sampleSpaceConfiguration()
		definition.Revision = 1
		definition.Workflows[0].Statuses[1].ArchiveOnEnter = archive
		release := publishAccessPolicyRelease(t, repo, owner, space.ID, definition)
		result, err := createProjectFromDefinition(ctx, repo, owner, store.CreateProjectInput{Name: name, SpaceID: space.ID}, release.Revision)
		must(t, err)
		return result
	}
	source, target := project("归档联动发送", false), project("归档联动接收", true)
	relation, err := repo.CreateCrossSpaceRelation(ctx, owner, source.SpaceID, store.CreateCrossSpaceRelationInput{
		Name: "完成时联动归档", ReverseName: "归档来源",
		Source: store.CrossSpaceRelationEndpoint{SpaceID: source.SpaceID, ProjectID: source.ID, TypeID: "bug", WorkflowIDs: []string{"regular"}},
		Target: store.CrossSpaceRelationEndpoint{SpaceID: target.SpaceID, ProjectID: target.ID, TypeID: "bug", WorkflowIDs: []string{"regular"}},
	})
	must(t, err)
	relation, err = repo.AcceptCrossSpaceRelation(ctx, owner, target.SpaceID, relation.ID, relation.Revision)
	must(t, err)
	grant, err := repo.SetCrossSpaceFlowGrant(ctx, owner, source.SpaceID, relation.ID, direction,
		store.CrossSpaceFlowGrantInput{Enabled: true, WorkflowIDs: []string{"regular"}})
	must(t, err)
	_, err = repo.SetCrossSpaceFlowRules(ctx, owner, target.SpaceID, relation.ID, direction, store.CrossSpaceFlowRulesInput{
		Enabled: true, ExpectedGrantRevision: grant.Grant.Revision,
		Rules: []store.CrossSpaceFlowRule{{Name: "关闭接收工作项",
			Source: store.CrossSpaceFlowSource{Kind: store.CrossSpaceFlowStatusTransition, WorkflowID: "regular", FromStatusID: "open", ToStatusID: "closed"},
			Target: store.CrossSpaceFlowTarget{WorkflowID: "regular", FromStatusID: "open", ToStatusID: "closed"},
		}},
	})
	must(t, err)
	from, err := repo.CreateRecord(ctx, owner, source.ID, store.CreateRecordInput{TypeID: "bug", Title: "来源项"}, "")
	must(t, err)
	to, err := repo.CreateRecord(ctx, owner, target.ID, store.CreateRecordInput{TypeID: "bug", Title: "待联动归档项"}, "")
	must(t, err)
	_, err = repo.CreateCrossSpaceRecordLink(ctx, owner, source.ID, from.ID, store.CreateCrossSpaceRecordLinkInput{
		RelationID: relation.ID, TargetProjectID: target.ID, TargetRecordID: to.ID,
	})
	must(t, err)
	closed := "closed"
	_, err = repo.UpdateRecord(ctx, owner, source.ID, from.ID, store.UpdateRecordInput{Revision: from.Revision, Status: &closed})
	must(t, err)
	worked, err := repo.RunNextCrossSpaceSync(ctx)
	must(t, err)
	if !worked {
		t.Fatal("expected a pending cross-space transition job")
	}
	jobs, err := repo.ListCrossSpaceSyncRuns(ctx, owner, target.SpaceID, relation.ID, direction, store.RecordPageQuery{})
	must(t, err)
	if len(jobs.Items) != 1 || jobs.Items[0].Kind != "status_transition" || jobs.Items[0].Status != "succeeded" || jobs.Items[0].Code != "applied" {
		t.Fatalf("unexpected worker receipts: %+v", jobs.Items)
	}
	archive, err := repo.ArchivedRecords(ctx, owner, target.ID, store.RecordPageQuery{})
	must(t, err)
	if len(archive.Items) != 1 || archive.Items[0].ID != to.ID || archive.Items[0].Status != closed || archive.Items[0].Revision != to.Revision+1 || archive.Items[0].ArchivedAt == nil {
		t.Fatalf("worker did not commit status and archive together: %+v", archive.Items)
	}
	archived := archive.Items[0]
	rows, err := db.QueryContext(ctx, `SELECT a.event_type, a.request_id, a.actor_cross_space_sync_job_id,
		a.resource_revision, (a.details->>'archivedAt')::timestamptz, e.payload#>>'{actor,crossSpaceSyncJobId}', e.payload#>>'{actor,kind}',
		e.customer_payload IS NOT NULL, e.customer_payload ? 'actor'
		FROM audit_events a JOIN event_outbox e ON e.event_id=a.id
		WHERE (a.tenant_id,a.project_id,a.resource_id)=($1,$2,$3)
		AND a.event_type IN ('work_item.status_changed','work_item.archived') ORDER BY e.position`, owner.TenantID, target.ID, to.ID)
	must(t, err)
	defer rows.Close()
	for _, want := range []string{"work_item.status_changed", "work_item.archived"} {
		if !rows.Next() {
			must(t, rows.Err())
			t.Fatalf("missing worker event %s", want)
		}
		var kind, request, job, internalJob, internalActor string
		var revision int64
		var timestamp *time.Time
		var public, leakedActor bool
		must(t, rows.Scan(&kind, &request, &job, &revision, &timestamp, &internalJob, &internalActor, &public, &leakedActor))
		if kind != want || request != jobs.Items[0].ID || job != request || internalJob != job || internalActor != "system" ||
			revision != archived.Revision || !public || leakedActor {
			t.Fatalf("worker event %s lost ordered system provenance: kind=%s job=%s request=%s internal=%s/%s revision=%d public=%v leaked=%v",
				want, kind, job, request, internalActor, internalJob, revision, public, leakedActor)
		}
		if want == "work_item.archived" && (timestamp == nil || !timestamp.Equal(*archived.ArchivedAt)) {
			t.Fatalf("archive audit time %v differs from stored %v", timestamp, archived.ArchivedAt)
		}
	}
	if rows.Next() {
		t.Fatal("unexpected extra archive transition event")
	}
	must(t, rows.Err())
}
