package definition_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestProjectDefinitionDraftPreviewOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: owner.TenantID, MemberID: "zhou"}
	otherAdmin := testworld.Actor{TenantID: owner.TenantID, MemberID: "chen"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(owner), "项目定义影响预检")
	must(t, err)
	reference := configmodel.ProjectWorkItemType{ID: "reference", Key: "reference", Name: "独立参考资料"}
	definition := projectfixture.NodeFlowDefinition()
	definition.Types = append(definition.Types, reference)
	release := publishDefinitionTemplate(t, repo, owner, space.ID, definition)
	createProject := func(name string) definitionmodel.Project {
		t.Helper()
		project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(owner), configmodel.CreateProjectInput{Name: name, SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
		must(t, err)
		return project
	}
	target, sibling := createProject("准备变更的交付项目"), createProject("保持原定义的项目")
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(owner), target.ID, editor.MemberID, "editor")
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(owner), target.ID, otherAdmin.MemberID, "admin")
	must(t, err)
	createRecord := func(project definitionmodel.Project, kind, title string) workitemmodel.Record {
		t.Helper()
		item, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(owner), project.ID, workitemmodel.CreateWorkItemInput{TypeID: kind, Title: title}, "")
		must(t, err)
		return item
	}
	active := createRecord(target, "delivery", "进行中的交付记录")
	archived := createRecord(target, "delivery", "已归档交付记录")
	archived, err = repo.WorkItems.SetRecordArchived(ctx, workItemActor(owner), target.ID, archived.ID, lifecycleFixtureRevision(t, repo, owner, target.ID, archived.ID), true)
	must(t, err)
	createRecord(sibling, "delivery", "同空间其他项目的交付记录")
	draft, err := repo.Definition.ProjectDefinitionDraft(ctx, definitionActorForTest(owner), target.ID)
	must(t, err)
	changed := projectLocalDefinitionFixture("按新审批规则交付")
	changed.Types = append(changed.Types, reference)
	changed.Fields = slices.DeleteFunc(changed.Fields, func(field configmodel.ProjectField) bool { return field.ID == "unbound" })
	draft, err = repo.Definition.SaveProjectDefinitionDraft(ctx, definitionActorForTest(owner), target.ID, configmodel.SaveProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision, Configuration: changed,
	})
	must(t, err)
	input := configmodel.PreviewProjectDefinitionDraftInput{Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision}
	_, err = repo.Definition.PreviewProjectDefinitionDraft(ctx, definitionActorForTest(editor), target.ID, input)
	requireDomainError(t, err, http.StatusForbidden, "project_admin_required")
	bad := input
	bad.Revision++
	_, err = repo.Definition.PreviewProjectDefinitionDraft(ctx, definitionActorForTest(owner), target.ID, bad)
	requireDomainError(t, err, http.StatusConflict, "stale_project_definition_draft")
	bad = input
	bad.BaseProjectRevision++
	_, err = repo.Definition.PreviewProjectDefinitionDraft(ctx, definitionActorForTest(owner), target.ID, bad)
	requireDomainError(t, err, http.StatusConflict, "stale_config_revision")

	snapshot := func() [4]int {
		t.Helper()
		var values [4]int
		must(t, db.QueryRowContext(ctx, `SELECT
			(SELECT count(*) FROM project_config_revisions WHERE tenant_id=$1 AND project_id=$2 AND definition_draft_revision IS NOT NULL),
			(SELECT count(*) FROM project_config_revisions WHERE tenant_id=$1 AND project_id=$2),
			(SELECT count(*) FROM audit_events WHERE tenant_id=$1 AND project_id=$2),
			(SELECT count(*) FROM event_outbox WHERE tenant_id=$1 AND project_id=$2)`, owner.TenantID, target.ID).
			Scan(&values[0], &values[1], &values[2], &values[3]))
		return values
	}
	before := snapshot()
	storedDraft, err := repo.Definition.ProjectDefinitionDraft(ctx, definitionActorForTest(owner), target.ID)
	must(t, err)
	preview, err := repo.Definition.PreviewProjectDefinitionDraft(ctx, definitionActorForTest(owner), target.ID, input)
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
		if !slices.ContainsFunc(preview.Changes, func(change configmodel.ProjectDefinitionPublishChange) bool {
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
	repeated, err := repo.Definition.PreviewProjectDefinitionDraft(ctx, definitionActorForTest(owner), target.ID, input)
	must(t, err)
	afterDraft, err := repo.Definition.ProjectDefinitionDraft(ctx, definitionActorForTest(owner), target.ID)
	must(t, err)
	if !reflect.DeepEqual(repeated, preview) || !reflect.DeepEqual(afterDraft, storedDraft) || snapshot() != before {
		t.Fatal("read-only preview changed the draft, releases, project revisions, audit or outbox")
	}
	previousHash := preview.PreviewHash
	createRecord(target, "reference", "无关类型新增工作项")
	preview, err = repo.Definition.PreviewProjectDefinitionDraft(ctx, definitionActorForTest(owner), target.ID, input)
	must(t, err)
	assertCounts(1, 1)
	if preview.PreviewHash != previousHash {
		t.Fatal("adding a record of an unaffected type invalidated the preview")
	}

	extra := createRecord(target, "delivery", "预检后新增的交付工作项")
	publication := configmodel.PublishProjectDefinitionDraftInput{Revision: input.Revision, BaseProjectRevision: input.BaseProjectRevision, PreviewHash: previousHash}
	before = snapshot()
	_, err = repo.Definition.PublishProjectDefinitionDraft(ctx, definitionActorForTest(owner), target.ID, publication)
	requireDomainError(t, err, http.StatusConflict, "stale_project_definition_preview")
	if snapshot() != before {
		t.Fatal("stale preview allowed publication side effects")
	}
	preview, err = repo.Definition.PreviewProjectDefinitionDraft(ctx, definitionActorForTest(owner), target.ID, input)
	must(t, err)
	assertCounts(2, 1)
	if preview.PreviewHash == previousHash || preview.DraftRevision != input.Revision || preview.BaseProjectRevision != input.BaseProjectRevision {
		t.Fatalf("record-only change did not update the preview digest: %+v", preview)
	}
	publication.PreviewHash = preview.PreviewHash
	extra, err = repo.WorkItems.SetRecordArchived(ctx, workItemActor(owner), target.ID, extra.ID, lifecycleFixtureRevision(t, repo, owner, target.ID, extra.ID), true)
	must(t, err)
	_, err = repo.Definition.PublishProjectDefinitionDraft(ctx, definitionActorForTest(owner), target.ID, publication)
	requireDomainError(t, err, http.StatusConflict, "stale_project_definition_preview")
	preview, err = repo.Definition.PreviewProjectDefinitionDraft(ctx, definitionActorForTest(owner), target.ID, input)
	must(t, err)
	assertCounts(1, 2)
	if preview.PreviewHash == publication.PreviewHash {
		t.Fatal("archive changed the active/archived split but did not invalidate the digest")
	}
	for _, deletion := range []struct {
		record                   workitemmodel.Record
		wantActive, wantArchived int64
	}{
		{record: extra, wantActive: 1, wantArchived: 1},
		{record: active, wantActive: 0, wantArchived: 1},
		{record: archived, wantActive: 0, wantArchived: 0},
	} {
		publication.PreviewHash = preview.PreviewHash
		must(t, repo.WorkItems.DeleteRecord(ctx, workItemActor(owner), target.ID, deletion.record.ID, lifecycleFixtureRevision(t, repo, owner, target.ID, deletion.record.ID)))
		before = snapshot()
		_, err = repo.Definition.PublishProjectDefinitionDraft(ctx, definitionActorForTest(owner), target.ID, publication)
		requireDomainError(t, err, http.StatusConflict, "stale_project_definition_preview")
		if snapshot() != before {
			t.Fatal("publishing with a pre-deletion digest changed the project")
		}
		preview, err = repo.Definition.PreviewProjectDefinitionDraft(ctx, definitionActorForTest(owner), target.ID, input)
		must(t, err)
		assertCounts(deletion.wantActive, deletion.wantArchived)
		if preview.PreviewHash == publication.PreviewHash {
			t.Fatal("deleting a work item did not invalidate the impact digest")
		}
	}

	publication.PreviewHash = preview.PreviewHash
	_, err = repo.Definition.PublishProjectDefinitionDraft(ctx, definitionActorForTest(otherAdmin), target.ID, publication)
	requireDomainError(t, err, http.StatusConflict, "stale_project_definition_preview")
	published, err := repo.Definition.PublishProjectDefinitionDraft(ctx, definitionActorForTest(owner), target.ID, publication)
	must(t, err)
	if published.Revision != input.BaseProjectRevision+1 {
		t.Fatalf("successful publication did not advance the config revision once: %+v", published)
	}
	createRecord(target, "delivery", "发布后新增的工作项")
	before = snapshot()
	replayed, err := repo.Definition.PublishProjectDefinitionDraft(ctx, definitionActorForTest(owner), target.ID, publication)
	must(t, err)
	publishedJSON, err := json.Marshal(published)
	must(t, err)
	replayedJSON, err := json.Marshal(replayed)
	must(t, err)
	if !bytes.Equal(publishedJSON, replayedJSON) || snapshot() != before {
		t.Fatal("exact preview retry did not replay the historical result without mutation")
	}
	_, err = repo.Definition.PublishProjectDefinitionDraft(ctx, definitionActorForTest(otherAdmin), target.ID, publication)
	requireDomainError(t, err, http.StatusConflict, "stale_project_definition_preview")
	publication.PreviewHash = strings.Repeat("0", 64)
	_, err = repo.Definition.PublishProjectDefinitionDraft(ctx, definitionActorForTest(owner), target.ID, publication)
	requireDomainError(t, err, http.StatusConflict, "stale_project_definition_preview")
	if snapshot() != before {
		t.Fatal("publishing with an incorrect preview digest changed the project")
	}
}

func TestProjectDefinitionDraftPreviewReportsBlockersOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	crossSpace := repo.CrossSpace
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(owner), "项目定义预检问题")
	must(t, err)
	release := publishDefinitionTemplate(t, repo, owner, space.ID, projectfixture.NodeFlowDefinition())
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(owner), configmodel.CreateProjectInput{Name: "待修复项目定义", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
	must(t, err)
	target := createLinkTestProject(t, repo, owner, "外部依赖项目")
	relation, err := crossSpace.CreateCrossSpaceRelation(ctx, crossSpaceActor(owner), space.ID, crossspacemodel.CreateCrossSpaceRelationInput{
		Name: "现有空间关系", ReverseName: "来源",
		Source: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: space.ID, ProjectID: project.ID, TypeID: "delivery"},
		Target: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: target.SpaceID, ProjectID: target.ID, TypeID: "bug"},
	})
	must(t, err)
	relation, err = crossSpace.AcceptCrossSpaceRelation(ctx, crossSpaceActor(owner), target.SpaceID, relation.ID, relation.Revision)
	must(t, err)
	origin, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(owner), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "交付"}, "")
	must(t, err)
	peer, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(owner), target.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "外部缺陷"}, "")
	must(t, err)
	_, err = crossSpace.CreateCrossSpaceRecordLink(ctx, crossSpaceActor(owner), project.ID, origin.ID, crossspacemodel.CreateCrossSpaceRecordLinkInput{
		RelationID: relation.ID, TargetProjectID: target.ID, TargetRecordID: peer.ID,
	})
	must(t, err)
	draft, err := repo.Definition.ProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID)
	must(t, err)
	draft.Configuration.Types[0].Key = "changed-type-key"
	draft, err = repo.Definition.SaveProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID, configmodel.SaveProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision, Configuration: draft.Configuration,
	})
	must(t, err)
	input := configmodel.PreviewProjectDefinitionDraftInput{Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision}
	preview, err := repo.Definition.PreviewProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID, input)
	must(t, err)
	if preview.CanPublish || preview.IssuesTruncated || preview.PreviewHash != "" || len(preview.Issues) == 0 {
		t.Fatalf("blocked preview should return its issues and no usable digest: %+v", preview)
	}
	codes := make([]string, 0, len(preview.Issues))
	for _, issue := range preview.Issues {
		codes = append(codes, issue.Code)
	}
	if !slices.Contains(codes, "immutable_type_key") {
		t.Fatalf("preview omitted the immutable-key blocker: %+v", preview.Issues)
	}
	_, err = repo.Definition.PublishProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID, configmodel.PublishProjectDefinitionDraftInput{Revision: input.Revision, BaseProjectRevision: input.BaseProjectRevision})
	var actual *errs.Error
	if !errors.As(err, &actual) || actual.Code != preview.Issues[0].Code || actual.Message != preview.Issues[0].Message {
		t.Fatalf("publication error %v does not match first diagnostic %+v", err, preview.Issues[0])
	}
	var releases, events int
	must(t, db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM project_config_revisions WHERE tenant_id=$1 AND project_id=$2 AND definition_draft_revision IS NOT NULL),
		(SELECT count(*) FROM event_outbox WHERE tenant_id=$1 AND project_id=$2 AND event_type='project.config_published')`,
		owner.TenantID, project.ID).Scan(&releases, &events))
	if releases != 0 || events != 0 {
		t.Fatalf("blocked preview or publication wrote releases (%d) or events (%d)", releases, events)
	}
}
