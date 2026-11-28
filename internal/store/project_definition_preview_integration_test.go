package store_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"ones.local/backend/internal/store"
)

func TestProjectDefinitionDraftPreviewOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: owner.TenantID, MemberID: "zhou"}
	otherAdmin := store.Principal{TenantID: owner.TenantID, MemberID: "chen"}
	space, err := repo.CreateSpace(ctx, owner, "项目定义影响预检")
	must(t, err)
	reference := store.SpaceType{ID: "reference", Key: "reference", Name: "独立参考资料"}
	definition := nodeFlowConfiguration()
	definition.Types = append(definition.Types, reference)
	release := publishAccessPolicyRelease(t, repo, owner, space.ID, definition)
	createProject := func(name string) store.Project {
		t.Helper()
		project, err := repo.CreateProject(ctx, owner, store.CreateProjectInput{Name: name, SpaceID: space.ID, SpaceReleaseRevision: release.Revision})
		must(t, err)
		return project
	}
	target, sibling := createProject("准备变更的交付项目"), createProject("保持原定义的项目")
	_, err = repo.SetProjectMember(ctx, owner, target.ID, editor.MemberID, "editor")
	must(t, err)
	_, err = repo.SetProjectMember(ctx, owner, target.ID, otherAdmin.MemberID, "admin")
	must(t, err)
	createRecord := func(project store.Project, kind, title string) store.Record {
		t.Helper()
		item, err := repo.CreateRecord(ctx, owner, project.ID, store.CreateRecordInput{TypeID: kind, Title: title}, "")
		must(t, err)
		return item
	}
	active := createRecord(target, "delivery", "进行中的交付记录")
	archived := createRecord(target, "delivery", "已归档交付记录")
	archived, err = repo.SetRecordArchived(ctx, owner, target.ID, archived.ID, archived.Revision, true)
	must(t, err)
	createRecord(sibling, "delivery", "同空间其他项目的交付记录")
	draft, err := repo.ProjectDefinitionDraft(ctx, owner, target.ID)
	must(t, err)
	changed := projectLocalDefinitionFixture("按新审批规则交付")
	changed.Types = append(changed.Types, reference)
	changed.Fields = slices.DeleteFunc(changed.Fields, func(field store.SpaceField) bool { return field.ID == "unbound" })
	draft, err = repo.SaveProjectDefinitionDraft(ctx, owner, target.ID, store.SaveProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision, Configuration: changed,
	})
	must(t, err)
	input := store.PreviewProjectDefinitionDraftInput{Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision}
	_, err = repo.PreviewProjectDefinitionDraft(ctx, editor, target.ID, input)
	requireDomainError(t, err, http.StatusForbidden, "project_admin_required")
	bad := input
	bad.Revision++
	_, err = repo.PreviewProjectDefinitionDraft(ctx, owner, target.ID, bad)
	requireDomainError(t, err, http.StatusConflict, "stale_project_definition_draft")
	bad = input
	bad.BaseProjectRevision++
	_, err = repo.PreviewProjectDefinitionDraft(ctx, owner, target.ID, bad)
	requireDomainError(t, err, http.StatusConflict, "stale_config_revision")

	snapshot := func() [4]int {
		t.Helper()
		var values [4]int
		must(t, db.QueryRowContext(ctx, `SELECT
			(SELECT count(*) FROM project_definition_releases WHERE tenant_id=$1 AND project_id=$2),
			(SELECT count(*) FROM project_config_revisions WHERE tenant_id=$1 AND project_id=$2),
			(SELECT count(*) FROM audit_events WHERE tenant_id=$1 AND project_id=$2),
			(SELECT count(*) FROM event_outbox WHERE tenant_id=$1 AND project_id=$2)`, owner.TenantID, target.ID).
			Scan(&values[0], &values[1], &values[2], &values[3]))
		return values
	}
	before := snapshot()
	storedDraft, err := repo.ProjectDefinitionDraft(ctx, owner, target.ID)
	must(t, err)
	preview, err := repo.PreviewProjectDefinitionDraft(ctx, owner, target.ID, input)
	must(t, err)
	if !preview.CanPublish || preview.ProjectID != target.ID || preview.DraftRevision != input.Revision || preview.BaseProjectRevision != input.BaseProjectRevision ||
		len(preview.PreviewHash) != 64 || len(preview.Issues) != 0 || preview.IssuesTruncated {
		t.Fatalf("valid definition did not produce an eligible preview: %+v", preview)
	}
	for _, want := range []struct{ kind, id, action string }{
		{"type", "delivery", "updated"}, {"type", "vendor", "added"}, {"field", "approval-note", "added"}, {"field", "unbound", "removed"},
		{"role", "release-manager", "added"}, {"form", "project-routing", "added"}, {"workflow", "delivery-flow", "updated"},
		{"workflow", "expedited", "added"}, {"relation", "vendor-delivery", "added"},
	} {
		if !slices.ContainsFunc(preview.Changes, func(change store.ProjectDefinitionPublishChange) bool {
			return change.Kind == want.kind && change.ID == want.id && change.Action == want.action && change.Name != ""
		}) {
			t.Fatalf("preview omitted change %+v: %+v", want, preview.Changes)
		}
	}
	assertCounts := func(wantActive, wantArchived int64) {
		t.Helper()
		foundDelivery := false
		for _, item := range preview.AffectedTypes {
			switch item.TypeID {
			case "delivery":
				if item.ActiveRecordCount != wantActive || item.ArchivedRecordCount != wantArchived {
					t.Fatalf("affected delivery counts are incorrect: %+v", item)
				}
				foundDelivery = true
			case "reference":
				t.Fatal("unchanged type was marked affected")
			}
		}
		if !foundDelivery {
			t.Fatal("affected types omitted updated delivery definition")
		}
	}
	assertCounts(1, 1)
	repeated, err := repo.PreviewProjectDefinitionDraft(ctx, owner, target.ID, input)
	must(t, err)
	afterDraft, err := repo.ProjectDefinitionDraft(ctx, owner, target.ID)
	must(t, err)
	if !reflect.DeepEqual(repeated, preview) || !reflect.DeepEqual(afterDraft, storedDraft) || snapshot() != before {
		t.Fatal("read-only preview changed the draft, releases, project revisions, audit or outbox")
	}
	previousHash := preview.PreviewHash
	createRecord(target, "reference", "无关类型新增工作项")
	preview, err = repo.PreviewProjectDefinitionDraft(ctx, owner, target.ID, input)
	must(t, err)
	assertCounts(1, 1)
	if preview.PreviewHash != previousHash {
		t.Fatal("adding a record of an unaffected type invalidated the preview")
	}

	extra := createRecord(target, "delivery", "预检后新增的交付工作项")
	publication := store.PublishProjectDefinitionDraftInput{Revision: input.Revision, BaseProjectRevision: input.BaseProjectRevision, PreviewHash: previousHash}
	before = snapshot()
	_, err = repo.PublishProjectDefinitionDraft(ctx, owner, target.ID, publication)
	requireDomainError(t, err, http.StatusConflict, "stale_project_definition_preview")
	if snapshot() != before {
		t.Fatal("stale preview allowed publication side effects")
	}
	preview, err = repo.PreviewProjectDefinitionDraft(ctx, owner, target.ID, input)
	must(t, err)
	assertCounts(2, 1)
	if preview.PreviewHash == previousHash || preview.DraftRevision != input.Revision || preview.BaseProjectRevision != input.BaseProjectRevision {
		t.Fatalf("record-only change did not update the preview digest: %+v", preview)
	}
	publication.PreviewHash = preview.PreviewHash
	extra, err = repo.SetRecordArchived(ctx, owner, target.ID, extra.ID, extra.Revision, true)
	must(t, err)
	_, err = repo.PublishProjectDefinitionDraft(ctx, owner, target.ID, publication)
	requireDomainError(t, err, http.StatusConflict, "stale_project_definition_preview")
	preview, err = repo.PreviewProjectDefinitionDraft(ctx, owner, target.ID, input)
	must(t, err)
	assertCounts(1, 2)
	if preview.PreviewHash == publication.PreviewHash {
		t.Fatal("archive changed the active/archived split but did not invalidate the digest")
	}
	for _, deletion := range []struct {
		record                   store.Record
		wantActive, wantArchived int64
	}{
		{record: extra, wantActive: 1, wantArchived: 1},
		{record: active, wantActive: 0, wantArchived: 1},
		{record: archived, wantActive: 0, wantArchived: 0},
	} {
		publication.PreviewHash = preview.PreviewHash
		must(t, repo.DeleteRecord(ctx, owner, target.ID, deletion.record.ID, deletion.record.Revision))
		before = snapshot()
		_, err = repo.PublishProjectDefinitionDraft(ctx, owner, target.ID, publication)
		requireDomainError(t, err, http.StatusConflict, "stale_project_definition_preview")
		if snapshot() != before {
			t.Fatal("publishing with a pre-deletion digest changed the project")
		}
		preview, err = repo.PreviewProjectDefinitionDraft(ctx, owner, target.ID, input)
		must(t, err)
		assertCounts(deletion.wantActive, deletion.wantArchived)
		if preview.PreviewHash == publication.PreviewHash {
			t.Fatal("deleting a work item did not invalidate the impact digest")
		}
	}

	publication.PreviewHash = preview.PreviewHash
	_, err = repo.PublishProjectDefinitionDraft(ctx, otherAdmin, target.ID, publication)
	requireDomainError(t, err, http.StatusConflict, "stale_project_definition_preview")
	published, err := repo.PublishProjectDefinitionDraft(ctx, owner, target.ID, publication)
	must(t, err)
	assertProjectDefinitionOwner(t, published.DefinitionSource, target.ID)
	if published.Revision != input.BaseProjectRevision+1 {
		t.Fatalf("successful publication did not advance the config revision once: %+v", published)
	}
	createRecord(target, "delivery", "发布后新增的工作项")
	before = snapshot()
	replayed, err := repo.PublishProjectDefinitionDraft(ctx, owner, target.ID, publication)
	must(t, err)
	publishedJSON, err := json.Marshal(published)
	must(t, err)
	replayedJSON, err := json.Marshal(replayed)
	must(t, err)
	if !bytes.Equal(publishedJSON, replayedJSON) || snapshot() != before {
		t.Fatal("exact preview retry did not replay the historical result without mutation")
	}
	_, err = repo.PublishProjectDefinitionDraft(ctx, otherAdmin, target.ID, publication)
	requireDomainError(t, err, http.StatusConflict, "stale_project_definition_preview")
	publication.PreviewHash = strings.Repeat("0", 64)
	_, err = repo.PublishProjectDefinitionDraft(ctx, owner, target.ID, publication)
	requireDomainError(t, err, http.StatusConflict, "stale_project_definition_preview")
	if snapshot() != before {
		t.Fatal("publishing with an incorrect preview digest changed the project")
	}
}

func TestProjectDefinitionDraftPreviewReportsBlockersOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	space, err := repo.CreateSpace(ctx, owner, "项目定义预检问题")
	must(t, err)
	release := publishAccessPolicyRelease(t, repo, owner, space.ID, nodeFlowConfiguration())
	project, err := repo.CreateProject(ctx, owner, store.CreateProjectInput{Name: "待修复项目定义", SpaceID: space.ID, SpaceReleaseRevision: release.Revision})
	must(t, err)
	target := createLinkTestProject(t, repo, owner, "外部依赖项目")
	relation, err := repo.CreateCrossSpaceRelation(ctx, owner, space.ID, store.CreateCrossSpaceRelationInput{
		Name: "现有空间关系", ReverseName: "来源",
		Source: store.CrossSpaceRelationEndpoint{SpaceID: space.ID, TypeID: "delivery"},
		Target: store.CrossSpaceRelationEndpoint{SpaceID: target.SpaceID, TypeID: "bug"},
	})
	must(t, err)
	relation, err = repo.AcceptCrossSpaceRelation(ctx, owner, target.SpaceID, relation.ID, relation.Revision)
	must(t, err)
	origin, err := repo.CreateRecord(ctx, owner, project.ID, store.CreateRecordInput{TypeID: "delivery", Title: "交付"}, "")
	must(t, err)
	peer, err := repo.CreateRecord(ctx, owner, target.ID, store.CreateRecordInput{TypeID: "bug", Title: "外部缺陷"}, "")
	must(t, err)
	_, err = repo.CreateCrossSpaceRecordLink(ctx, owner, project.ID, origin.ID, store.CreateCrossSpaceRecordLinkInput{
		RelationID: relation.ID, TargetProjectID: target.ID, TargetRecordID: peer.ID,
	})
	must(t, err)
	draft, err := repo.ProjectDefinitionDraft(ctx, owner, project.ID)
	must(t, err)
	draft.Configuration.Types[0].Key = "changed-type-key"
	draft, err = repo.SaveProjectDefinitionDraft(ctx, owner, project.ID, store.SaveProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision, Configuration: draft.Configuration,
	})
	must(t, err)
	input := store.PreviewProjectDefinitionDraftInput{Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision}
	preview, err := repo.PreviewProjectDefinitionDraft(ctx, owner, project.ID, input)
	must(t, err)
	if preview.CanPublish || preview.IssuesTruncated || preview.PreviewHash != "" || len(preview.Issues) < 2 {
		t.Fatalf("blocked preview should return independent issues and no usable digest: %+v", preview)
	}
	codes := make([]string, 0, len(preview.Issues))
	for _, issue := range preview.Issues {
		codes = append(codes, issue.Code)
	}
	if !slices.Contains(codes, "project_definition_cross_space_in_use") || !slices.Contains(codes, "immutable_type_key") {
		t.Fatalf("preview omitted cross-space or immutable-key blocker: %+v", preview.Issues)
	}
	_, err = repo.PublishProjectDefinitionDraft(ctx, owner, project.ID, store.PublishProjectDefinitionDraftInput{Revision: input.Revision, BaseProjectRevision: input.BaseProjectRevision})
	var actual *store.Error
	if !errors.As(err, &actual) || actual.Code != preview.Issues[0].Code || actual.Message != preview.Issues[0].Message {
		t.Fatalf("publication error %v does not match first diagnostic %+v", err, preview.Issues[0])
	}
	var releases, events int
	must(t, db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM project_definition_releases WHERE tenant_id=$1 AND project_id=$2),
		(SELECT count(*) FROM event_outbox WHERE tenant_id=$1 AND project_id=$2 AND event_type='project.config_published')`,
		owner.TenantID, project.ID).Scan(&releases, &events))
	if releases != 0 || events != 0 {
		t.Fatalf("blocked preview or publication wrote releases (%d) or events (%d)", releases, events)
	}
}

func TestProjectDefinitionPreviewResolvesLegacyFieldKeyCollisionOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	project, err := repo.CreateProject(ctx, owner, store.CreateProjectInput{Name: "修复历史字段键冲突"})
	must(t, err)
	legacy, err := repo.Config(ctx, owner, project.ID)
	must(t, err)
	legacy.Types = []store.Type{
		{ID: "brief", Key: "brief", Name: "简报", Fields: []store.Field{{ID: "brief-note", Key: "shared-note", Name: "简报备注", Kind: "text"}}},
		{ID: "task", Key: "task", Name: "任务"},
	}
	legacy, err = repo.PublishConfig(ctx, owner, project.ID, legacy)
	must(t, err)
	compatible, err := repo.ProjectDefinitionDraft(ctx, owner, project.ID)
	must(t, err)
	for index, kind := range legacy.Types {
		if kind.ID == "task" {
			legacy.Types[index].Fields = []store.Field{{ID: "task-note", Key: "shared-note", Name: "任务备注", Kind: "text"}}
		}
	}
	legacy, err = repo.PublishConfig(ctx, owner, project.ID, legacy)
	must(t, err)
	_, err = repo.ProjectDefinitionDraft(ctx, owner, project.ID)
	requireDomainError(t, err, http.StatusConflict, "space_import_field_conflict")

	create := func(typeID, title string) store.Record {
		t.Helper()
		item, err := repo.CreateRecord(ctx, owner, project.ID, store.CreateRecordInput{TypeID: typeID, Title: title}, "")
		must(t, err)
		return item
	}
	create("brief", "不受影响的简报")
	create("task", "运行中的任务")
	archived := create("task", "已归档任务")
	_, err = repo.SetRecordArchived(ctx, owner, project.ID, archived.ID, archived.Revision, true)
	must(t, err)

	draft, err := repo.SaveProjectDefinitionDraft(ctx, owner, project.ID, store.SaveProjectDefinitionDraftInput{
		Revision: compatible.Revision, BaseProjectRevision: legacy.Revision, Configuration: compatible.Configuration,
	})
	must(t, err)
	input := store.PreviewProjectDefinitionDraftInput{Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision}
	preview, err := repo.PreviewProjectDefinitionDraft(ctx, owner, project.ID, input)
	must(t, err)
	if !preview.CanPublish || len(preview.PreviewHash) != 64 || len(preview.Issues) != 0 {
		t.Fatalf("resolving draft was blocked by the conflicting legacy baseline: %+v", preview)
	}
	if !slices.ContainsFunc(preview.Changes, func(change store.ProjectDefinitionPublishChange) bool {
		return change.Kind == "field" && change.ID == "task-note" && change.Action == "removed"
	}) || slices.ContainsFunc(preview.Changes, func(change store.ProjectDefinitionPublishChange) bool {
		return change.Kind == "field" && change.ID == "brief-note"
	}) {
		t.Fatalf("preview used the duplicate key instead of the actual field IDs: %+v", preview.Changes)
	}
	if len(preview.AffectedTypes) != 1 || preview.AffectedTypes[0].TypeID != "task" ||
		preview.AffectedTypes[0].ActiveRecordCount != 1 || preview.AffectedTypes[0].ArchivedRecordCount != 1 {
		t.Fatalf("preview reported the wrong record counts for the affected type: %+v", preview.AffectedTypes)
	}
	published, err := repo.PublishProjectDefinitionDraft(ctx, owner, project.ID, store.PublishProjectDefinitionDraftInput{
		Revision: input.Revision, BaseProjectRevision: input.BaseProjectRevision, PreviewHash: preview.PreviewHash,
	})
	must(t, err)
	assertProjectDefinitionOwner(t, published.DefinitionSource, project.ID)
}
