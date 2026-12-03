package store_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"ones.local/backend/internal/store"
)

func TestRecordRecycleBinOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID, RequestID: "work-item-recycle-integration"}
	project, err := createProjectInOwnSpace(repo, ctx, admin, store.CreateProjectInput{Name: "工作项回收站", TemplateID: "content"})
	must(t, err)
	otherProject, err := createProjectInOwnSpace(repo, ctx, admin, store.CreateProjectInput{Name: "其他回收站", TemplateID: "content"})
	must(t, err)
	viewer := store.Principal{TenantID: admin.TenantID, MemberID: "fang"}
	editor := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	otherAdmin := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	for _, member := range []struct {
		actor store.Principal
		role  string
	}{{viewer, "viewer"}, {editor, "editor"}, {otherAdmin, "admin"}} {
		_, err = repo.SetProjectMember(ctx, admin, project.ID, member.actor.MemberID, member.role)
		must(t, err)
	}
	assetMinutes := 40
	assetInput := store.CreateRecordInput{
		TypeID: "asset", Title: "准备删除的素材", AssigneeIDs: []string{editor.MemberID},
		Values:   map[string]json.RawMessage{"asset_class": json.RawMessage(`"character"`)},
		Schedule: &store.Schedule{StartDate: "2026-12-01", EstimateMinutes: &assetMinutes},
	}
	asset, err := repo.CreateRecord(ctx, admin, project.ID, assetInput, "")
	must(t, err)
	assetInput.Title = "准备删除的已归档素材"
	archived, err := repo.CreateRecord(ctx, admin, project.ID, assetInput, "")
	must(t, err)
	archived, err = repo.SetRecordArchived(ctx, admin, project.ID, archived.ID, archived.Revision, true)
	must(t, err)
	shot, err := repo.CreateRecord(ctx, admin, project.ID, store.CreateRecordInput{TypeID: "shot", Title: "引用待删素材的镜头"}, "")
	must(t, err)
	_, err = repo.CreateLink(ctx, admin, project.ID, store.Link{RelationID: "cast", SourceID: shot.ID, TargetID: asset.ID})
	must(t, err)

	app := store.Principal{TenantID: admin.TenantID, AppID: "fixture-app", InstallationID: "fixture-installation"}
	foreign := store.Principal{TenantID: "other-tenant", MemberID: admin.MemberID}
	for _, denied := range []struct {
		actor  store.Principal
		status int
		code   string
	}{
		{viewer, http.StatusForbidden, "project_admin_required"},
		{editor, http.StatusForbidden, "project_admin_required"},
		{app, http.StatusForbidden, "application_operation_forbidden"},
		{foreign, http.StatusNotFound, "project_not_found"},
	} {
		requireDomainError(t, repo.DeleteRecord(ctx, denied.actor, project.ID, asset.ID, asset.Revision), denied.status, denied.code)
		_, err = repo.RecordRecycleBin(ctx, denied.actor, project.ID, store.RecordPageQuery{})
		requireDomainError(t, err, denied.status, denied.code)
		_, err = repo.RestoreRecordFromRecycleBin(ctx, denied.actor, project.ID, asset.ID, asset.Revision)
		requireDomainError(t, err, denied.status, denied.code)
	}
	requireDomainError(t, repo.DeleteRecord(ctx, admin, project.ID, asset.ID, asset.Revision+1), http.StatusConflict, "stale_revision")
	requireDomainError(t, repo.DeleteRecord(ctx, admin, otherProject.ID, asset.ID, asset.Revision), http.StatusNotFound, "record_not_found")
	_, err = repo.RestoreRecordFromRecycleBin(ctx, admin, project.ID, asset.ID, asset.Revision)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")

	must(t, repo.DeleteRecord(ctx, admin, project.ID, asset.ID, asset.Revision))
	must(t, repo.DeleteRecord(ctx, admin, project.ID, archived.ID, archived.Revision))
	requireDomainError(t, repo.DeleteRecord(ctx, admin, project.ID, asset.ID, asset.Revision+1), http.StatusNotFound, "record_not_found")
	_, err = repo.Record(ctx, admin, project.ID, asset.ID)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	archivePage, err := repo.ArchivedRecords(ctx, admin, project.ID, store.RecordPageQuery{})
	must(t, err)
	if len(archivePage.Items) != 0 {
		t.Fatalf("an archived tombstone was in the ordinary archive: %+v", archivePage.Items)
	}
	links, err := repo.ListRecordLinks(ctx, admin, project.ID, shot.ID, store.RecordLinkQueryInput{})
	must(t, err)
	if len(links.Items) != 0 {
		t.Fatalf("ordinary link exposed a deleted endpoint: %+v", links.Items)
	}

	assertEntry := func(entry store.RecordRecycleBinEntry, record store.Record, revision int64) {
		t.Helper()
		if entry.ID != record.ID || entry.TypeID != record.TypeID || entry.Title != record.Title || entry.DisplayCode != record.DisplayCode ||
			entry.Revision != revision || entry.DeletedAt.IsZero() || entry.DeletedByMemberID != admin.MemberID ||
			(entry.ArchivedAt == nil) != (record.ArchivedAt == nil) ||
			(entry.ArchivedAt != nil && !entry.ArchivedAt.Equal(*record.ArchivedAt)) {
			t.Fatalf("incorrect recycle entry for %s revision %d: %+v", record.ID, revision, entry)
		}
	}
	first, err := repo.RecordRecycleBin(ctx, admin, project.ID, store.RecordPageQuery{Limit: 1})
	must(t, err)
	if len(first.Items) != 1 || first.NextCursor == "" {
		t.Fatalf("recycle list did not paginate: %+v", first)
	}
	assertEntry(first.Items[0], archived, archived.Revision+1)
	second, err := repo.RecordRecycleBin(ctx, admin, project.ID, store.RecordPageQuery{Limit: 1, Cursor: first.NextCursor})
	must(t, err)
	if len(second.Items) != 1 || second.NextCursor != "" {
		t.Fatalf("unexpected second recycle page: %+v", second)
	}
	assertEntry(second.Items[0], asset, asset.Revision+1)
	for _, denied := range []struct {
		actor     store.Principal
		projectID string
	}{{admin, otherProject.ID}, {otherAdmin, project.ID}} {
		_, err = repo.RecordRecycleBin(ctx, denied.actor, denied.projectID, store.RecordPageQuery{Cursor: first.NextCursor})
		requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	}
	_, err = repo.RecordRecycleBin(ctx, admin, project.ID, store.RecordPageQuery{Limit: 101})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_limit")
	_, err = repo.RestoreRecordFromRecycleBin(ctx, admin, project.ID, asset.ID, asset.Revision)
	requireDomainError(t, err, http.StatusConflict, "stale_revision")
	_, err = repo.RestoreRecordFromRecycleBin(ctx, admin, otherProject.ID, asset.ID, asset.Revision+1)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")

	recovered, err := repo.RestoreRecordFromRecycleBin(ctx, admin, project.ID, asset.ID, asset.Revision+1)
	must(t, err)
	assertEntry(recovered, asset, asset.Revision+2)
	if !recovered.DeletedAt.Equal(second.Items[0].DeletedAt) {
		t.Fatalf("recovery changed the receipt's deletion timestamp: %+v", recovered)
	}
	links, err = repo.ListRecordLinks(ctx, admin, project.ID, shot.ID, store.RecordLinkQueryInput{})
	must(t, err)
	if len(links.Items) != 1 || links.Items[0].Record.ID != asset.ID {
		t.Fatalf("recovery lost the original link: %+v", links.Items)
	}
	active, err := repo.Record(ctx, editor, project.ID, asset.ID)
	must(t, err)
	if active.ID != asset.ID || active.DisplayCode != asset.DisplayCode || active.ArchivedAt != nil || active.Revision != recovered.Revision ||
		active.Status != asset.Status || active.WorkflowID != asset.WorkflowID || !slices.Equal(active.AssigneeIDs, asset.AssigneeIDs) ||
		string(active.Values["asset_class"]) != `"character"` || active.Schedule == nil || active.Schedule.StartDate != "2026-12-01" ||
		active.Schedule.EstimateMinutes == nil || *active.Schedule.EstimateMinutes != assetMinutes {
		t.Fatalf("recovery did not preserve the original work item: %+v", active)
	}
	backToArchive, err := repo.RestoreRecordFromRecycleBin(ctx, admin, project.ID, archived.ID, archived.Revision+1)
	must(t, err)
	assertEntry(backToArchive, archived, archived.Revision+2)
	archivePage, err = repo.ArchivedRecords(ctx, admin, project.ID, store.RecordPageQuery{})
	must(t, err)
	if len(archivePage.Items) != 1 || archivePage.Items[0].ID != archived.ID || archivePage.Items[0].ArchivedAt == nil ||
		!archivePage.Items[0].ArchivedAt.Equal(*archived.ArchivedAt) {
		t.Fatalf("recovering into the archive lost the original state: %+v", archivePage.Items)
	}
	empty, err := repo.RecordRecycleBin(ctx, admin, project.ID, store.RecordPageQuery{})
	must(t, err)
	if len(empty.Items) != 0 || empty.NextCursor != "" {
		t.Fatalf("recovered work items remained in the recycle bin: %+v", empty)
	}

	var audited, enqueued, publicEvents int
	must(t, db.QueryRowContext(ctx, `SELECT count(*),count(e.event_id),count(e.event_id) FILTER (WHERE e.customer_visible)
		FROM audit_events a LEFT JOIN event_outbox e ON e.event_id=a.id AND e.event_type=a.event_type
		WHERE (a.tenant_id,a.project_id,a.resource_id)=($1,$2,$3) AND a.actor_member_id=$4 AND a.request_id=$5
		AND ((a.event_type='work_item.deleted' AND a.resource_revision=$6) OR
		     (a.event_type='work_item.recovered' AND a.resource_revision=$7))`, admin.TenantID, project.ID,
		asset.ID, admin.MemberID, admin.RequestID, asset.Revision+1, asset.Revision+2).Scan(&audited, &enqueued, &publicEvents))
	if audited != 2 || enqueued != 2 || publicEvents != 2 {
		t.Fatalf("unexpected visible lifecycle audit/outbox counts: %d/%d/%d", audited, enqueued, publicEvents)
	}

	t.Run("transaction rollback when outbox rejects deletion or recovery", func(t *testing.T) {
		const constraint = "test_failed_record_recycle_event"
		for _, event := range []string{"work_item.deleted", "work_item.recovered"} {
			_, err := db.ExecContext(ctx, `ALTER TABLE event_outbox ADD CONSTRAINT `+constraint+` CHECK (event_type <> '`+event+`') NOT VALID`)
			must(t, err)

			var mutationErr error
			if event == "work_item.deleted" {
				mutationErr = repo.DeleteRecord(ctx, admin, project.ID, asset.ID, recovered.Revision)
			} else {
				must(t, repo.DeleteRecord(ctx, admin, project.ID, asset.ID, recovered.Revision))
				_, mutationErr = repo.RestoreRecordFromRecycleBin(ctx, admin, project.ID, asset.ID, recovered.Revision+1)
			}
			_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox DROP CONSTRAINT `+constraint)
			must(t, err)
			if mutationErr == nil || !strings.Contains(mutationErr.Error(), constraint) {
				t.Fatalf("expected outbox failure on %s, got %v", event, mutationErr)
			}
			var revision int64
			var marked bool
			must(t, db.QueryRowContext(ctx, `SELECT revision,deleted_at IS NOT NULL FROM records
				WHERE (tenant_id,project_id,id)=($1,$2,$3)`, admin.TenantID, project.ID, asset.ID).Scan(&revision, &marked))
			wantRevision, wantMarked := recovered.Revision, event == "work_item.recovered"
			if wantMarked {
				wantRevision++
			}
			if revision != wantRevision || marked != wantMarked {
				t.Fatalf("failed %s changed row revision/marker: %d/%v", event, revision, marked)
			}
			var remainingAudit int
			must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM audit_events
				WHERE (tenant_id,project_id,resource_id,resource_revision,event_type)=($1,$2,$3,$4,$5)`,
				admin.TenantID, project.ID, asset.ID, wantRevision+1, event).Scan(&remainingAudit))
			if remainingAudit != 0 {
				t.Fatalf("failed %s left an audit event: %d", event, remainingAudit)
			}
		}
	})

	t.Run("project member removal clears assignments from tombstones", func(t *testing.T) {
		ctx := t.Context()
		project, err := createProjectInOwnSpace(repo, ctx, admin, store.CreateProjectInput{Name: "回收站成员退出", TemplateID: "content"})
		must(t, err)
		for _, memberID := range []string{editor.MemberID, otherAdmin.MemberID} {
			_, err = repo.SetProjectMember(ctx, admin, project.ID, memberID, "editor")
			must(t, err)
		}
		input := assetInput
		input.Title = "仅回收站中还有指派的工作项"
		input.AssigneeIDs = []string{editor.MemberID, otherAdmin.MemberID}
		item, err := repo.CreateRecord(ctx, admin, project.ID, input, "")
		must(t, err)
		must(t, repo.DeleteRecord(ctx, admin, project.ID, item.ID, item.Revision))
		must(t, repo.RemoveProjectMember(ctx, admin, project.ID, editor.MemberID))

		_, err = repo.Record(ctx, admin, project.ID, item.ID)
		requireDomainError(t, err, http.StatusNotFound, "record_not_found")
		_, err = repo.RestoreRecordFromRecycleBin(ctx, admin, project.ID, item.ID, item.Revision+1)
		requireDomainError(t, err, http.StatusConflict, "stale_revision")
		page, err := repo.RecordRecycleBin(ctx, admin, project.ID, store.RecordPageQuery{})
		must(t, err)
		if len(page.Items) != 1 {
			t.Fatalf("membership cleanup must retain the tombstone: %+v", page.Items)
		}
		assertEntry(page.Items[0], item, item.Revision+2)
		recovered, err := repo.RestoreRecordFromRecycleBin(ctx, admin, project.ID, item.ID, page.Items[0].Revision)
		must(t, err)
		active, err := repo.Record(ctx, otherAdmin, project.ID, item.ID)
		must(t, err)
		if active.Revision != recovered.Revision || !slices.Equal(active.AssigneeIDs, []string{otherAdmin.MemberID}) {
			t.Fatalf("recovery must preserve only the remaining project member's assignment: %+v", active)
		}
		_, err = repo.Record(ctx, editor, project.ID, item.ID)
		requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	})
}

func TestRecordRecycleBinDependencyBlocksOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	project, err := createProjectInOwnSpace(repo, ctx, admin, store.CreateProjectInput{Name: "回收站依赖", TemplateID: "software"})
	must(t, err)
	parent, err := repo.CreateRecord(ctx, admin, project.ID, store.CreateRecordInput{TypeID: "requirement", Title: "拥有子任务的需求"}, "")
	must(t, err)
	pack, err := repo.ApplyTaskTemplate(ctx, admin, project.ID, parent.ID, "requirement_delivery", store.ApplyTaskTemplateInput{})
	must(t, err)
	predecessor, successor := pack.Items[0], pack.Items[1]
	assertBlocked := func(record store.Record) {
		t.Helper()
		requireDomainError(t, repo.DeleteRecord(ctx, admin, project.ID, record.ID, record.Revision), http.StatusConflict, "record_delete_blocked")
	}
	assertBlocked(parent)
	assertBlocked(predecessor)

	successor, err = repo.SetRecordArchived(ctx, admin, project.ID, successor.ID, successor.Revision, true)
	must(t, err)
	assertBlocked(predecessor)
	predecessor, err = repo.SetRecordArchived(ctx, admin, project.ID, predecessor.ID, predecessor.Revision, true)
	must(t, err)
	assertBlocked(parent)
	page, err := repo.RecordRecycleBin(ctx, admin, project.ID, store.RecordPageQuery{})
	must(t, err)
	if len(page.Items) != 0 {
		t.Fatalf("blocked deletion wrote tombstones: %+v", page.Items)
	}
	for _, record := range []store.Record{successor, predecessor, parent} {
		must(t, repo.DeleteRecord(ctx, admin, project.ID, record.ID, record.Revision))
	}
	_, err = repo.RestoreRecordFromRecycleBin(ctx, admin, project.ID, successor.ID, successor.Revision+1)
	requireDomainError(t, err, http.StatusConflict, "record_restore_blocked")
	_, err = repo.RestoreRecordFromRecycleBin(ctx, admin, project.ID, predecessor.ID, predecessor.Revision+1)
	requireDomainError(t, err, http.StatusConflict, "record_restore_blocked")
	_, err = repo.RestoreRecordFromRecycleBin(ctx, admin, project.ID, parent.ID, parent.Revision+1)
	must(t, err)
	_, err = repo.RestoreRecordFromRecycleBin(ctx, admin, project.ID, successor.ID, successor.Revision+1)
	requireDomainError(t, err, http.StatusConflict, "record_restore_blocked")
	for _, record := range []store.Record{predecessor, successor} {
		recoverEntry, err := repo.RestoreRecordFromRecycleBin(ctx, admin, project.ID, record.ID, record.Revision+1)
		must(t, err)
		if recoverEntry.ArchivedAt == nil || !recoverEntry.ArchivedAt.Equal(*record.ArchivedAt) {
			t.Fatalf("dependency-safe recovery did not return %s to its archive: %+v", record.ID, recoverEntry)
		}
	}

	t.Run("cross-project plan reference and retained workflow", func(t *testing.T) {
		ctx := t.Context()
		space, err := repo.CreateSpace(ctx, admin, "回收站流程空间")
		must(t, err)
		release := publishDefinitionFixture(t, repo, admin, space.ID, nodeFlowConfiguration())
		create := func(name string) (store.Project, store.Record) {
			t.Helper()
			project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{
				Name: name, SpaceID: space.ID}, release.Revision)
			must(t, err)
			record, err := repo.CreateRecord(ctx, admin, project.ID, store.CreateRecordInput{
				Title: name, TypeID: "delivery", RoleAssignments: map[string][]string{
					"lead": {admin.MemberID}, "developer": {admin.MemberID}, "qa": {admin.MemberID},
				},
			}, "")
			must(t, err)
			return project, record
		}
		sourceProject, source := create("上游计划")
		targetProject, target := create("下游计划")
		beforeFlow, err := repo.RecordNodeFlow(ctx, admin, sourceProject.ID, source.ID)
		must(t, err)
		if beforeFlow.WorkflowID == "" || len(beforeFlow.Attempts) == 0 {
			t.Fatalf("fixture needs a pinned workflow and an existing attempt: %+v", beforeFlow)
		}
		dependency := store.UpdateCrossProjectPlanDependencyInput{
			TargetID: "node:" + target.ID + ":build", Revision: planActivityRevisionFixture(t, repo, admin, targetProject.ID, target.ID, "node:"+target.ID+":build"), Kind: "finish_to_finish",
			Predecessor: store.CrossProjectPlanEndpoint{
				ProjectID: sourceProject.ID, RootRecordID: source.ID, ActivityID: "node:" + source.ID + ":intake",
			},
		}
		added, err := repo.UpdateCrossProjectPlanDependency(ctx, admin, targetProject.ID, target.ID, dependency)
		must(t, err)
		requireDomainError(t, repo.DeleteRecord(ctx, admin, sourceProject.ID, source.ID, source.Revision), http.StatusConflict, "record_delete_blocked")
		requireDomainError(t, repo.DeleteRecord(ctx, admin, targetProject.ID, target.ID, added.Revision), http.StatusConflict, "record_delete_blocked")
		dependency.Kind, dependency.Revision, dependency.Remove = "", added.ActivityRevision, true
		_, err = repo.UpdateCrossProjectPlanDependency(ctx, admin, targetProject.ID, target.ID, dependency)
		must(t, err)

		must(t, repo.DeleteRecord(ctx, admin, sourceProject.ID, source.ID, source.Revision))
		_, err = repo.RecordNodeFlow(ctx, admin, sourceProject.ID, source.ID)
		requireDomainError(t, err, http.StatusNotFound, "record_not_found")
		recovered, err := repo.RestoreRecordFromRecycleBin(ctx, admin, sourceProject.ID, source.ID, source.Revision+1)
		must(t, err)
		afterFlow, err := repo.RecordNodeFlow(ctx, admin, sourceProject.ID, source.ID)
		must(t, err)
		if afterFlow.Revision != recovered.Revision || afterFlow.WorkflowID != beforeFlow.WorkflowID || !reflect.DeepEqual(afterFlow.Attempts, beforeFlow.Attempts) {
			t.Fatalf("recovery changed the pinned workflow or its attempts: before=%+v after=%+v", beforeFlow, afterFlow)
		}
	})

	t.Run("cross-space links block until explicitly unlinked", func(t *testing.T) {
		ctx := t.Context()
		sourceProject := createLinkTestProject(t, repo, admin, "跨空间回收来源")
		targetProject := createLinkTestProject(t, repo, admin, "跨空间回收目标")
		source, err := repo.CreateRecord(ctx, admin, sourceProject.ID, store.CreateRecordInput{TypeID: "bug", Title: "跨空间上游", WorkflowID: "regular"}, "")
		must(t, err)
		target, err := repo.CreateRecord(ctx, admin, targetProject.ID, store.CreateRecordInput{TypeID: "bug", Title: "跨空间下游", WorkflowID: "regular"}, "")
		must(t, err)
		relation, err := repo.CreateCrossSpaceRelation(ctx, admin, sourceProject.SpaceID, store.CreateCrossSpaceRelationInput{
			Name: "下游关系", ReverseName: "上游关系",
			Source: store.CrossSpaceRelationEndpoint{SpaceID: sourceProject.SpaceID, ProjectID: sourceProject.ID, TypeID: "bug", WorkflowIDs: []string{"regular"}},
			Target: store.CrossSpaceRelationEndpoint{SpaceID: targetProject.SpaceID, ProjectID: targetProject.ID, TypeID: "bug", WorkflowIDs: []string{"regular"}},
		})
		must(t, err)
		relation, err = repo.AcceptCrossSpaceRelation(ctx, admin, targetProject.SpaceID, relation.ID, relation.Revision)
		must(t, err)
		link, err := repo.CreateCrossSpaceRecordLink(ctx, admin, sourceProject.ID, source.ID, store.CreateCrossSpaceRecordLinkInput{
			RelationID: relation.ID, TargetProjectID: targetProject.ID, TargetRecordID: target.ID,
		})
		must(t, err)
		requireDomainError(t, repo.DeleteRecord(ctx, admin, sourceProject.ID, source.ID, source.Revision), http.StatusConflict, "record_delete_blocked")
		requireDomainError(t, repo.DeleteRecord(ctx, admin, targetProject.ID, target.ID, target.Revision), http.StatusConflict, "record_delete_blocked")
		must(t, repo.DeleteCrossSpaceRecordLink(ctx, admin, sourceProject.ID, source.ID, link.ID))
		must(t, repo.DeleteRecord(ctx, admin, sourceProject.ID, source.ID, source.Revision))
	})
}
