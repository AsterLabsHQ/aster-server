package crossspace_test

import (
	"encoding/json"
	"net/http"
	"testing"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestCrossSpaceRecordFieldsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	crossSpace := world.CrossSpace
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	space, err := world.Definition.CreateSpace(ctx, definitionActor(admin), "跨空间字段来源")
	must(t, err)
	config := projectfixture.SampleDefinition()
	config.Types[0].CrossSpaceFields = []crossspacemodel.ProjectCrossSpaceFieldDefinition{{
		ID: "delivery", Name: "交付", Contexts: []string{"create", "detail"}, RequiredOnCreate: true, WorkflowIDs: []string{"regular"},
	}}
	config.Types = append(config.Types, configmodel.ProjectWorkItemType{
		ID: "create-only", Key: "create-only", Name: "创建后由管理员编辑",
		WorkflowIDs: []string{"regular"}, DefaultWorkflowID: "regular",
		CrossSpaceFields: config.Types[0].CrossSpaceFields,
		ActionPolicy: &configmodel.WorkItemActionPolicy{
			Create: &configmodel.WorkItemActionRule{ProjectEditors: true},
			Update: &configmodel.WorkItemActionRule{},
		},
	})
	source, err := createConfiguredProject(ctx, world.Definition, admin, configmodel.CreateProjectInput{Name: "跨空间字段来源", SpaceID: space.ID}, config)
	must(t, err)
	target := createLinkTestProject(t, world, admin, "跨空间字段对端")
	_, err = world.Definition.SetProjectMember(ctx, definitionActor(admin), source.ID, editor.MemberID, "editor")
	must(t, err)
	_, err = world.Definition.SetProjectMember(ctx, definitionActor(admin), target.ID, editor.MemberID, "viewer")
	must(t, err)

	form, err := world.WorkItems.CreateRecordForm(ctx, workItemActor(editor), source.ID, "bug")
	must(t, err)
	if len(form.CrossSpaceFields) != 1 || !form.CrossSpaceFields[0].ReadOnly || !form.CrossSpaceFields[0].Required ||
		form.CrossSpaceFields[0].RelationID != "" || form.CrossSpaceFieldBindingsRevision == nil || *form.CrossSpaceFieldBindingsRevision != 0 {
		t.Fatalf("unbound field leaked remote metadata or lost its requirement: %+v", form)
	}
	_, err = world.WorkItems.CreateWorkItem(ctx, workItemActor(editor), source.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "不可创建"}, "")
	requireDomainError(t, err, http.StatusConflict, "cross_space_field_unbound")
	_, err = world.WorkItems.CreateWorkItem(ctx, workItemActor(editor), source.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "另一工作流", WorkflowID: "hotfix"}, "")
	must(t, err)

	max := 1
	relation, err := crossSpace.CreateCrossSpaceRelation(ctx, crossSpaceActor(admin), source.SpaceID, crossspacemodel.CreateCrossSpaceRelationInput{
		Name: "交付", ReverseName: "需求", SourceMax: &max,
		Source: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: source.SpaceID, ProjectID: source.ID, TypeID: "bug", WorkflowIDs: []string{"regular"}},
		Target: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: target.SpaceID, ProjectID: target.ID, TypeID: "bug", WorkflowIDs: []string{"regular"}},
	})
	must(t, err)
	relation, err = crossSpace.AcceptCrossSpaceRelation(ctx, crossSpaceActor(admin), target.SpaceID, relation.ID, relation.Revision)
	must(t, err)
	binding, err := crossSpace.ReplaceProjectCrossSpaceFieldBindings(ctx, crossSpaceActor(admin), source.ID, crossspacemodel.ReplaceProjectCrossSpaceFieldBindingsInput{
		Bindings: []crossspacemodel.ProjectCrossSpaceFieldBinding{{TypeID: "bug", FieldID: "delivery", RelationID: relation.ID, CandidateScope: &crossspacemodel.CrossSpaceCandidateScope{}}},
	})
	must(t, err)
	makeTarget := func(title, workflow string) workitemmodel.Record {
		t.Helper()
		record, err := world.WorkItems.CreateWorkItem(ctx, workItemActor(admin), target.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: title, WorkflowID: workflow}, "")
		must(t, err)
		return record
	}
	peer := makeTarget("对端 常规", "regular")
	other := makeTarget("对端 另一", "regular")
	wrongFlow := makeTarget("对端 紧急", "hotfix")
	local, err := world.WorkItems.CreateWorkItem(ctx, workItemActor(admin), source.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "requirement", Title: "同项目需求", Values: map[string]json.RawMessage{"priority": json.RawMessage(`"urgent"`)},
	}, "")
	must(t, err)
	input := workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "跨空间交付管道",
		ExpectedCrossSpaceFieldBindingsRevision: &binding.Revision,
		CrossSpaceFieldValues:                   map[string][]crossspacemodel.CrossSpaceFieldValue{"delivery": {{ProjectID: target.ID, RecordID: peer.ID}}},
		InitialLinks:                            []workitemmodel.CreateRecordInitialLink{{RelationID: "issue_requirement", Direction: "forward", RecordID: local.ID}},
	}
	query := crossspacemodel.CrossSpaceFieldCandidateQueryInput{Search: "对端", Limit: 1}
	_, err = crossSpace.CrossSpaceFieldCandidates(ctx, crossSpaceActor(editor), source.ID, "bug", "delivery", query)
	requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
	_, err = world.WorkItems.CreateWorkItem(ctx, workItemActor(editor), source.ID, input, "cross-space-creation")
	requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")

	_, err = world.Definition.SetProjectMember(ctx, definitionActor(admin), target.ID, editor.MemberID, "editor")
	must(t, err)
	form, err = world.WorkItems.CreateRecordForm(ctx, workItemActor(editor), source.ID, "bug")
	must(t, err)
	if len(form.CrossSpaceFields) != 1 || form.CrossSpaceFields[0].ReadOnly || form.CrossSpaceFields[0].RelationID != relation.ID ||
		form.CrossSpaceFields[0].Max == nil || *form.CrossSpaceFields[0].Max != max {
		t.Fatalf("unexpected writable field projection: %+v", form)
	}
	page, err := crossSpace.CrossSpaceFieldCandidates(ctx, crossSpaceActor(editor), source.ID, "bug", "delivery", query)
	must(t, err)
	if len(page.Items) != 1 || page.NextCursor == "" || page.Items[0].ID == wrongFlow.ID {
		t.Fatalf("expected eligible paginated targets, got %+v", page)
	}
	query.Cursor = page.NextCursor
	next, err := crossSpace.CrossSpaceFieldCandidates(ctx, crossSpaceActor(editor), source.ID, "bug", "delivery", query)
	must(t, err)
	if len(next.Items) != 1 || next.Items[0].ID == page.Items[0].ID || next.Items[0].ID == wrongFlow.ID || next.NextCursor != "" {
		t.Fatalf("unexpected second candidate page: %+v", next)
	}
	_, err = crossSpace.CrossSpaceFieldCandidates(ctx, crossSpaceActor(editor), source.ID, "bug", "delivery", crossspacemodel.CrossSpaceFieldCandidateQueryInput{WorkflowID: "hotfix"})
	requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
	_, err = world.WorkItems.CreateWorkItem(ctx, workItemActor(editor), source.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "已绑定但缺失字段"}, "")
	requireDomainError(t, err, http.StatusBadRequest, "cross_space_field_required")
	configZero := int64(0)
	stale := input
	stale.ExpectedCrossSpaceFieldBindingsRevision = &configZero
	_, err = world.WorkItems.CreateWorkItem(ctx, workItemActor(editor), source.ID, stale, "cross-space-creation")
	requireDomainError(t, err, http.StatusConflict, "stale_cross_space_field_bindings_revision")

	// The first edge and all creation events are rolled back if a later edge
	// exceeds the relation's cardinality, including the idempotency receipt.
	both := input
	both.Title = "超出上限的事务"
	both.CrossSpaceFieldValues = map[string][]crossspacemodel.CrossSpaceFieldValue{
		"delivery": {{ProjectID: target.ID, RecordID: peer.ID}, {ProjectID: target.ID, RecordID: other.ID}},
	}
	var before, after int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM event_outbox`).Scan(&before))
	_, err = world.WorkItems.CreateWorkItem(ctx, workItemActor(editor), source.ID, both, "cross-space-creation")
	requireDomainError(t, err, http.StatusConflict, "relation_limit")
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM event_outbox`).Scan(&after))
	if after != before {
		t.Fatalf("failed cross-space creation leaked outbox events: %d -> %d", before, after)
	}
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM records WHERE project_id = $1 AND title = $2`, source.ID, both.Title).Scan(&after))
	if after != 0 {
		t.Fatal("failed cross-space creation left a record")
	}
	badTask := input
	badTask.Title = "无法套用工序的事务"
	badTask.TaskTemplate = &workitemmodel.CreateRecordTaskTemplateInput{ID: "not-available"}
	_, err = world.WorkItems.CreateWorkItem(ctx, workItemActor(editor), source.ID, badTask, "cross-space-creation")
	requireStatus(t, err, http.StatusNotFound)
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM event_outbox`).Scan(&after))
	if after != before {
		t.Fatalf("late task-selection failure leaked record or link events: %d -> %d", before, after)
	}
	created, err := world.WorkItems.CreateWorkItem(ctx, workItemActor(editor), source.ID, input, "cross-space-creation")
	must(t, err)
	replay, err := world.WorkItems.CreateWorkItem(ctx, workItemActor(editor), source.ID, stale, "cross-space-creation")
	must(t, err)
	if replay.ID != created.ID {
		t.Fatalf("same-key retry did not return initial record: %+v", replay)
	}
	links, err := crossSpace.ListCrossSpaceRecordLinks(ctx, crossSpaceActor(editor), source.ID, created.ID, crossspacemodel.CrossSpaceLinkQueryInput{})
	must(t, err)
	if len(links.Items) != 1 || links.Items[0].Record.ID != peer.ID {
		t.Fatalf("created field did not produce exactly one canonical edge: %+v", links)
	}
	detail, err := world.WorkItems.RecordDetailForm(ctx, workItemActor(editor), source.ID, created.ID)
	must(t, err)
	if len(detail.CrossSpaceFields) != 1 || detail.CrossSpaceFields[0].RelationID != relation.ID || detail.CrossSpaceFields[0].ReadOnly ||
		detail.CrossSpaceFieldBindingsRevision == nil || *detail.CrossSpaceFieldBindingsRevision != binding.Revision {
		t.Fatalf("creation field was not editable in detail: %+v", detail)
	}
	guard := crossspacemodel.CrossSpaceFieldLinkGuard{FieldID: "delivery", ExpectedConfigRevision: detail.ConfigRevision,
		ExpectedCrossSpaceFieldBindingsRevision: *detail.CrossSpaceFieldBindingsRevision}
	linkID := links.Items[0].ID
	reused, err := crossSpace.CreateCrossSpaceRecordLink(ctx, crossSpaceActor(editor), source.ID, created.ID, crossspacemodel.CreateCrossSpaceRecordLinkInput{
		RelationID: relation.ID, TargetProjectID: target.ID, TargetRecordID: peer.ID, Field: &guard,
	})
	must(t, err)
	if reused.ID != linkID {
		t.Fatalf("guarded link retry created another edge: %+v", reused)
	}
	alternateRelation, err := crossSpace.CreateCrossSpaceRelation(ctx, crossSpaceActor(admin), source.SpaceID, crossspacemodel.CreateCrossSpaceRelationInput{
		Name: "替代交付", ReverseName: "替代来源", Source: relation.Source, Target: relation.Target,
	})
	must(t, err)
	alternateRelation, err = crossSpace.AcceptCrossSpaceRelation(ctx, crossSpaceActor(admin), target.SpaceID, alternateRelation.ID, alternateRelation.Revision)
	must(t, err)
	remap := func(wanted string) {
		t.Helper()
		binding, err = crossSpace.ReplaceProjectCrossSpaceFieldBindings(ctx, crossSpaceActor(admin), source.ID, crossspacemodel.ReplaceProjectCrossSpaceFieldBindingsInput{
			ExpectedRevision: binding.Revision,
			Bindings:         []crossspacemodel.ProjectCrossSpaceFieldBinding{{TypeID: "bug", FieldID: "delivery", RelationID: wanted, CandidateScope: &crossspacemodel.CrossSpaceCandidateScope{}}},
		})
		must(t, err)
	}
	remap(alternateRelation.ID)
	_, err = crossSpace.CreateCrossSpaceRecordLink(ctx, crossSpaceActor(editor), source.ID, created.ID, crossspacemodel.CreateCrossSpaceRecordLinkInput{
		RelationID: relation.ID, TargetProjectID: target.ID, TargetRecordID: other.ID, Field: &guard,
	})
	requireDomainError(t, err, http.StatusConflict, "stale_cross_space_field_bindings_revision")
	err = crossSpace.DeleteCrossSpaceFieldRecordLink(ctx, crossSpaceActor(editor), source.ID, created.ID, linkID, guard)
	requireDomainError(t, err, http.StatusConflict, "stale_cross_space_field_bindings_revision")
	guard.ExpectedCrossSpaceFieldBindingsRevision = binding.Revision
	err = crossSpace.DeleteCrossSpaceFieldRecordLink(ctx, crossSpaceActor(editor), source.ID, created.ID, linkID, guard)
	requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
	links, err = crossSpace.ListCrossSpaceRecordLinks(ctx, crossSpaceActor(editor), source.ID, created.ID, crossspacemodel.CrossSpaceLinkQueryInput{})
	must(t, err)
	if len(links.Items) != 1 || links.Items[0].ID != linkID {
		t.Fatalf("remapping a field modified canonical historic edges: %+v", links)
	}
	remap(relation.ID)
	guard.ExpectedCrossSpaceFieldBindingsRevision = binding.Revision
	must(t, crossSpace.DeleteCrossSpaceFieldRecordLink(ctx, crossSpaceActor(editor), source.ID, created.ID, linkID, guard))

	credential := installLinkTestApplication(t, world, admin, source, "跨空间字段应用", "editor",
		[]string{openplatformbiz.ApplicationScopeWorkItemsRead, openplatformbiz.ApplicationScopeWorkItemsWrite})
	app := issueEventTestPrincipal(t, world, credential, nil)
	_, err = world.WorkItems.CreateWorkItem(ctx, workItemActor(app), source.ID, input, "cross-space-app")
	requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
	_, err = world.OpenPlatform.PutApplicationProjectGrant(ctx, actorSubject(admin), admin.RequestID, credential.Installation.ID, target.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "editor", AutomationAssign: false})
	must(t, err)
	writeOnly := issueEventTestPrincipal(t, world, credential, []string{openplatformbiz.ApplicationScopeWorkItemsWrite})
	_, err = crossSpace.CrossSpaceFieldCandidates(ctx, crossSpaceActor(writeOnly), source.ID, "bug", "delivery", crossspacemodel.CrossSpaceFieldCandidateQueryInput{})
	requireDomainError(t, err, http.StatusForbidden, "insufficient_scope")
	_, err = crossSpace.CrossSpaceFieldCandidates(ctx, crossSpaceActor(app), source.ID, "bug", "delivery", crossspacemodel.CrossSpaceFieldCandidateQueryInput{})
	must(t, err)
	appCreated, err := world.WorkItems.CreateWorkItem(ctx, workItemActor(app), source.ID, input, "cross-space-app")
	must(t, err)
	must(t, world.OpenPlatform.RemoveApplicationProjectGrant(ctx, actorSubject(admin), admin.RequestID, credential.Installation.ID, target.ID))
	appReplay, err := world.WorkItems.CreateWorkItem(ctx, workItemActor(app), source.ID, input, "cross-space-app")
	must(t, err)
	if appReplay.ID != appCreated.ID {
		t.Fatalf("peer grant change broke anchor-only replay: %+v", appReplay)
	}
	links, err = crossSpace.ListCrossSpaceRecordLinks(ctx, crossSpaceActor(app), source.ID, appCreated.ID, crossspacemodel.CrossSpaceLinkQueryInput{})
	must(t, err)
	if len(links.Items) != 0 || len(links.Relations) != 0 {
		t.Fatalf("peer grant revocation did not hide linked data: %+v", links)
	}
	_, err = crossSpace.RevokeCrossSpaceRelation(ctx, crossSpaceActor(admin), target.SpaceID, relation.ID, relation.Revision)
	must(t, err)
	_, err = world.WorkItems.CreateWorkItem(ctx, workItemActor(editor), source.ID, input, "cross-space-after-revocation")
	requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")

	createOnly, err := crossSpace.CreateCrossSpaceRelation(ctx, crossSpaceActor(admin), source.SpaceID, crossspacemodel.CreateCrossSpaceRelationInput{
		Name: "提交流程的必填关联", ReverseName: "待处理来源",
		Source: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: source.SpaceID, ProjectID: source.ID, TypeID: "create-only"},
		Target: relation.Target,
	})
	must(t, err)
	createOnly, err = crossSpace.AcceptCrossSpaceRelation(ctx, crossSpaceActor(admin), target.SpaceID, createOnly.ID, createOnly.Revision)
	must(t, err)
	binding, err = crossSpace.ReplaceProjectCrossSpaceFieldBindings(ctx, crossSpaceActor(admin), source.ID, crossspacemodel.ReplaceProjectCrossSpaceFieldBindingsInput{
		ExpectedRevision: binding.Revision,
		Bindings:         []crossspacemodel.ProjectCrossSpaceFieldBinding{{TypeID: "create-only", FieldID: "delivery", RelationID: createOnly.ID, CandidateScope: &crossspacemodel.CrossSpaceCandidateScope{}}},
	})
	must(t, err)
	fresh, err := world.WorkItems.CreateWorkItem(ctx, workItemActor(editor), source.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "create-only", Title: "创建权限允许初始必填关联",
		ExpectedCrossSpaceFieldBindingsRevision: &binding.Revision,
		CrossSpaceFieldValues: map[string][]crossspacemodel.CrossSpaceFieldValue{
			"delivery": {{ProjectID: target.ID, RecordID: peer.ID}},
		},
	}, "")
	must(t, err)
	detail, err = world.WorkItems.RecordDetailForm(ctx, workItemActor(editor), source.ID, fresh.ID)
	must(t, err)
	if len(detail.CrossSpaceFields) != 1 || !detail.CrossSpaceFields[0].ReadOnly {
		t.Fatalf("creation permission unexpectedly grants later detail edits: %+v", detail)
	}
	_, err = crossSpace.CreateCrossSpaceRecordLink(ctx, crossSpaceActor(editor), source.ID, fresh.ID, crossspacemodel.CreateCrossSpaceRecordLinkInput{
		RelationID: createOnly.ID, TargetProjectID: target.ID, TargetRecordID: other.ID,
	})
	requireDomainError(t, err, http.StatusForbidden, "record_action_forbidden")
	_, err = crossSpace.CreateCrossSpaceRecordLink(ctx, crossSpaceActor(editor), target.ID, peer.ID, crossspacemodel.CreateCrossSpaceRecordLinkInput{
		RelationID: createOnly.ID, TargetProjectID: source.ID, TargetRecordID: fresh.ID,
	})
	requireDomainError(t, err, http.StatusForbidden, "record_action_forbidden")
}
