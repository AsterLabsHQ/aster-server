package server_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/workitemfixture"
)

func TestRecordSoftDeleteVisibilityOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	project, err := viewFixtureProject(t, repo, ctx, admin, configmodel.CreateProjectInput{Name: "工作项删除可见性", TemplateID: "content"})
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, editor.MemberID, "editor")
	must(t, err)

	create := func(typeID, title string) workitemmodel.Record {
		t.Helper()
		input := workitemmodel.CreateWorkItemInput{TypeID: typeID, Title: title}
		if typeID == "asset" {
			minutes := 40
			input.Values = map[string]json.RawMessage{"asset_class": json.RawMessage(`"character"`)}
			input.Schedule = &workitemmodel.Schedule{StartDate: "2026-11-30", EstimateMinutes: &minutes}
		}
		record, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, input, "")
		must(t, err)
		return record
	}
	liveSource := create("shot", "可见的关系源")
	deletedTarget := create("asset", "待删除的关系目标")
	deletedSource := create("shot", "待删除的关系源")
	liveTarget := create("asset", "可见的关系目标")
	archivedControl := create("asset", "仍在归档中的工作项")
	deletedArchived := create("asset", "已归档且待删除的工作项")

	outbound := workitemmodel.Link{RelationID: "cast", SourceID: liveSource.ID, TargetID: deletedTarget.ID}
	inbound := workitemmodel.Link{RelationID: "cast", SourceID: deletedSource.ID, TargetID: liveTarget.ID}
	for _, link := range []workitemmodel.Link{outbound, inbound} {
		_, err = repo.WorkItems.CreateLink(ctx, workItemActorForAPITest(t, admin), project.ID, link)
		must(t, err)
	}
	for _, record := range []workitemmodel.Record{archivedControl, deletedArchived} {
		_, err = repo.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, admin), project.ID, record.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, record.ID), true)
		must(t, err)
	}
	before, err := repo.WorkItems.ListRecordLinks(ctx, workItemActorForAPITest(t, editor), project.ID, liveSource.ID, workitemfixture.RecordLinkQueryInput{})
	must(t, err)
	if len(before.Items) != 1 || before.Items[0].Record.ID != deletedTarget.ID {
		t.Fatalf("relation fixture was not readable before deletion: %+v", before)
	}

	marked, err := db.ExecContext(ctx, `UPDATE records
		SET deleted_at=clock_timestamp(),deleted_by_member_id=$4,revision=revision+1
		WHERE (tenant_id,project_id)=($1,$2) AND id=ANY($3::uuid[])`,
		admin.TenantID, project.ID, []string{deletedTarget.ID, deletedSource.ID, deletedArchived.ID}, admin.MemberID)
	must(t, err)
	count, err := marked.RowsAffected()
	must(t, err)
	if count != 3 {
		t.Fatalf("expected three tombstones, got %d", count)
	}

	for _, actor := range []testworld.Actor{admin, editor} {
		for _, record := range []workitemmodel.Record{deletedTarget, deletedSource, deletedArchived} {
			_, err := repo.WorkItems.Record(ctx, workItemActorForAPITest(t, actor), project.ID, record.ID)
			requireDomainError(t, err, http.StatusNotFound, "record_not_found")
			_, err = repo.WorkItems.RecordHistory(ctx, workItemActorForAPITest(t, actor), project.ID, record.ID, workitemmodel.RecordPageQuery{})
			requireDomainError(t, err, http.StatusNotFound, "record_not_found")
		}
		page, err := repo.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, actor), project.ID, workitemquery.RecordQueryInput{})
		must(t, err)
		ids := make([]string, 0, len(page.Items))
		for _, item := range page.Items {
			ids = append(ids, item.ID)
		}
		slices.Sort(ids)
		expected := []string{liveSource.ID, liveTarget.ID}
		slices.Sort(expected)
		if !slices.Equal(ids, expected) {
			t.Fatalf("active query crossed the deletion boundary for %s: got %v, want %v", actor.MemberID, ids, expected)
		}
		archived, err := repo.WorkItems.ArchivedRecords(ctx, workItemActorForAPITest(t, actor), project.ID, workitemmodel.RecordPageQuery{})
		must(t, err)
		if len(archived.Items) != 1 || archived.Items[0].ID != archivedControl.ID {
			t.Fatalf("archived list crossed the deletion boundary for %s: %+v", actor.MemberID, archived.Items)
		}
		for _, anchor := range []workitemmodel.Record{liveSource, liveTarget} {
			links, err := repo.WorkItems.ListRecordLinks(ctx, workItemActorForAPITest(t, actor), project.ID, anchor.ID, workitemfixture.RecordLinkQueryInput{})
			must(t, err)
			if len(links.Items) != 0 {
				t.Fatalf("a relation exposed a deleted opposite endpoint for %s: %+v", actor.MemberID, links.Items)
			}
		}
		_, err = repo.WorkItems.ListRecordLinks(ctx, workItemActorForAPITest(t, actor), project.ID, deletedSource.ID, workitemfixture.RecordLinkQueryInput{})
		requireDomainError(t, err, http.StatusNotFound, "record_not_found")
		changedTitle := "删除后不能修改名称"
		_, err = updateAPITestRecord(t, repo.WorkItems, ctx, actor, project.ID, deletedTarget.ID, workitemtx.UpdateRecordTxInput{
			Revision: deletedTarget.Revision + 1, Title: &changedTitle,
		})
		requireDomainError(t, err, http.StatusNotFound, "record_not_found")
		_, err = repo.WorkItems.CreateLink(ctx, workItemActorForAPITest(t, actor), project.ID, outbound)
		requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	}
	for _, link := range []workitemmodel.Link{outbound, inbound} {
		requireDomainError(t, repo.WorkItems.DeleteLink(ctx, workItemActorForAPITest(t, editor), project.ID, link), http.StatusNotFound, "record_not_found")
	}

	var retainedID, title, assetClass, startDate, deletingMemberID string
	var retainedMinutes int
	must(t, db.QueryRowContext(ctx, `SELECT id::text,title,attributes->>'asset_class',planned_start_date::text,
		estimate_minutes,deleted_by_member_id FROM records
		WHERE (tenant_id,project_id,id)=($1,$2,$3) AND deleted_at IS NOT NULL`,
		admin.TenantID, project.ID, deletedTarget.ID).Scan(&retainedID, &title, &assetClass, &startDate, &retainedMinutes, &deletingMemberID))
	if retainedID != deletedTarget.ID || title != deletedTarget.Title || assetClass != "character" || startDate != "2026-11-30" ||
		retainedMinutes != 40 || deletingMemberID != admin.MemberID {
		t.Fatalf("deletion altered stored identity, fields or schedule: %s, %s, %s, %s, %d, %s",
			retainedID, title, assetClass, startDate, retainedMinutes, deletingMemberID)
	}
	var retainedArchived bool
	must(t, db.QueryRowContext(ctx, `SELECT archived_at IS NOT NULL AND deleted_at IS NOT NULL FROM records
		WHERE (tenant_id,project_id,id)=($1,$2,$3)`, admin.TenantID, project.ID, deletedArchived.ID).Scan(&retainedArchived))
	if !retainedArchived {
		t.Fatal("deletion changed the independently stored archive state")
	}
	retainedLinkCount := func() int {
		t.Helper()
		var count int
		must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM record_links
			WHERE (tenant_id,project_id,relation_id)=($1,$2,'cast')
			AND ((source_id,target_id)=($3,$4) OR (source_id,target_id)=($5,$6))`,
			admin.TenantID, project.ID, outbound.SourceID, outbound.TargetID, inbound.SourceID, inbound.TargetID).Scan(&count))
		return count
	}
	if retainedLinks := retainedLinkCount(); retainedLinks != 2 {
		t.Fatalf("deletion or an ordinary relation command changed retained links: %d", retainedLinks)
	}
	for _, link := range []workitemmodel.Link{outbound, inbound} {
		must(t, repo.WorkItems.DeleteLink(ctx, workItemActorForAPITest(t, admin), project.ID, link))
	}
	if retainedLinks := retainedLinkCount(); retainedLinks != 0 {
		t.Fatalf("project admin could not clear the recycled endpoint links: %d", retainedLinks)
	}
}
