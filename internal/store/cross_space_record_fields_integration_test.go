package store_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"ones.local/backend/internal/store"
)

func TestCrossSpaceRecordFieldsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.CrossSpaceStoreForTest(db)
	crossSpace := store.CrossSpaceServiceForTest(repo)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "跨空间字段来源")
	must(t, err)
	config := sampleProjectDefinition()
	config.Revision = 1
	config.Types[0].CrossSpaceFields = []store.ProjectCrossSpaceFieldDefinition{{
		ID: "delivery", Name: "交付", Contexts: []string{"create", "detail"}, RequiredOnCreate: true, WorkflowIDs: []string{"regular"},
	}}
	config.Types = append(config.Types, store.ProjectWorkItemType{
		ID: "create-only", Key: "create-only", Name: "创建后由管理员编辑",
		WorkflowIDs: []string{"regular"}, DefaultWorkflowID: "regular",
		CrossSpaceFields: config.Types[0].CrossSpaceFields,
		ActionPolicy: &store.WorkItemActionPolicy{
			Create: &store.WorkItemActionRule{ProjectEditors: true},
			Update: &store.WorkItemActionRule{},
		},
	})
	release := publishDefinitionFixture(t, repo, admin, space.ID, config)
	source, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "跨空间字段来源", SpaceID: space.ID}, release.Revision)
	must(t, err)
	target := createLinkTestProject(t, repo, admin, "跨空间字段对端")
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), source.ID, editor.MemberID, "editor")
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), target.ID, editor.MemberID, "viewer")
	must(t, err)

	form, err := readWorkItemCreateRecordForm(repo, ctx, editor, source.ID, "bug")
	must(t, err)
	if len(form.CrossSpaceFields) != 1 || !form.CrossSpaceFields[0].ReadOnly || !form.CrossSpaceFields[0].Required ||
		form.CrossSpaceFields[0].RelationID != "" || form.CrossSpaceFieldBindingsRevision == nil || *form.CrossSpaceFieldBindingsRevision != 0 {
		t.Fatalf("unbound field leaked remote metadata or lost its requirement: %+v", form)
	}
	_, err = createRecordForTest(repo, ctx, editor, source.ID, store.CreateRecordInput{TypeID: "bug", Title: "不可创建"}, "")
	requireDomainError(t, err, http.StatusConflict, "cross_space_field_unbound")
	_, err = createRecordForTest(repo, ctx, editor, source.ID, store.CreateRecordInput{TypeID: "bug", Title: "另一工作流", WorkflowID: "hotfix"}, "")
	must(t, err)

	max := 1
	relation, err := crossSpace.CreateCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(admin), source.SpaceID, store.CreateCrossSpaceRelationInput{
		Name: "交付", ReverseName: "需求", SourceMax: &max,
		Source: store.CrossSpaceRelationEndpoint{SpaceID: source.SpaceID, ProjectID: source.ID, TypeID: "bug", WorkflowIDs: []string{"regular"}},
		Target: store.CrossSpaceRelationEndpoint{SpaceID: target.SpaceID, ProjectID: target.ID, TypeID: "bug", WorkflowIDs: []string{"regular"}},
	})
	must(t, err)
	relation, err = crossSpace.AcceptCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(admin), target.SpaceID, relation.ID, relation.Revision)
	must(t, err)
	binding, err := crossSpace.ReplaceProjectCrossSpaceFieldBindings(ctx, store.CrossSpaceActorForTest(admin), source.ID, store.ReplaceProjectCrossSpaceFieldBindingsInput{
		Bindings: []store.ProjectCrossSpaceFieldBinding{{TypeID: "bug", FieldID: "delivery", RelationID: relation.ID}},
	})
	must(t, err)
	makeTarget := func(title, workflow string) store.Record {
		t.Helper()
		record, err := createRecordForTest(repo, ctx, admin, target.ID, store.CreateRecordInput{TypeID: "bug", Title: title, WorkflowID: workflow}, "")
		must(t, err)
		return record
	}
	peer := makeTarget("对端 常规", "regular")
	other := makeTarget("对端 另一", "regular")
	wrongFlow := makeTarget("对端 紧急", "hotfix")
	local, err := createRecordForTest(repo, ctx, admin, source.ID, store.CreateRecordInput{
		TypeID: "requirement", Title: "同项目需求", Values: map[string]json.RawMessage{"priority": json.RawMessage(`"urgent"`)},
	}, "")
	must(t, err)
	input := store.CreateRecordInput{TypeID: "bug", Title: "跨空间交付管道",
		ExpectedCrossSpaceFieldBindingsRevision: &binding.Revision,
		CrossSpaceFieldValues:                   map[string][]store.CrossSpaceFieldValue{"delivery": {{ProjectID: target.ID, RecordID: peer.ID}}},
		InitialLinks:                            []store.CreateRecordInitialLink{{RelationID: "issue_requirement", Direction: "forward", RecordID: local.ID}},
	}
	query := store.CrossSpaceFieldCandidateQueryInput{Search: "对端", Limit: 1}
	_, err = crossSpace.CrossSpaceFieldCandidates(ctx, store.CrossSpaceActorForTest(editor), source.ID, "bug", "delivery", query)
	requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
	_, err = createRecordForTest(repo, ctx, editor, source.ID, input, "cross-space-creation")
	requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")

	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), target.ID, editor.MemberID, "editor")
	must(t, err)
	form, err = readWorkItemCreateRecordForm(repo, ctx, editor, source.ID, "bug")
	must(t, err)
	if len(form.CrossSpaceFields) != 1 || form.CrossSpaceFields[0].ReadOnly || form.CrossSpaceFields[0].RelationID != relation.ID ||
		form.CrossSpaceFields[0].Max == nil || *form.CrossSpaceFields[0].Max != max {
		t.Fatalf("unexpected writable field projection: %+v", form)
	}
	page, err := crossSpace.CrossSpaceFieldCandidates(ctx, store.CrossSpaceActorForTest(editor), source.ID, "bug", "delivery", query)
	must(t, err)
	if len(page.Items) != 1 || page.NextCursor == "" || page.Items[0].ID == wrongFlow.ID {
		t.Fatalf("expected eligible paginated targets, got %+v", page)
	}
	query.Cursor = page.NextCursor
	next, err := crossSpace.CrossSpaceFieldCandidates(ctx, store.CrossSpaceActorForTest(editor), source.ID, "bug", "delivery", query)
	must(t, err)
	if len(next.Items) != 1 || next.Items[0].ID == page.Items[0].ID || next.Items[0].ID == wrongFlow.ID || next.NextCursor != "" {
		t.Fatalf("unexpected second candidate page: %+v", next)
	}
	_, err = crossSpace.CrossSpaceFieldCandidates(ctx, store.CrossSpaceActorForTest(editor), source.ID, "bug", "delivery", store.CrossSpaceFieldCandidateQueryInput{WorkflowID: "hotfix"})
	requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
	_, err = createRecordForTest(repo, ctx, editor, source.ID, store.CreateRecordInput{TypeID: "bug", Title: "已绑定但缺失字段"}, "")
	requireDomainError(t, err, http.StatusBadRequest, "cross_space_field_required")
	configZero := int64(0)
	stale := input
	stale.ExpectedCrossSpaceFieldBindingsRevision = &configZero
	_, err = createRecordForTest(repo, ctx, editor, source.ID, stale, "cross-space-creation")
	requireDomainError(t, err, http.StatusConflict, "stale_cross_space_field_bindings_revision")

	// The first edge and all creation events are rolled back if a later edge
	// exceeds the relation's cardinality, including the idempotency receipt.
	both := input
	both.Title = "超出上限的事务"
	both.CrossSpaceFieldValues = map[string][]store.CrossSpaceFieldValue{
		"delivery": {{ProjectID: target.ID, RecordID: peer.ID}, {ProjectID: target.ID, RecordID: other.ID}},
	}
	var before, after int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM event_outbox`).Scan(&before))
	_, err = createRecordForTest(repo, ctx, editor, source.ID, both, "cross-space-creation")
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
	badTask.TaskTemplate = &store.CreateRecordTaskTemplateInput{ID: "not-available"}
	_, err = createRecordForTest(repo, ctx, editor, source.ID, badTask, "cross-space-creation")
	requireStatus(t, err, http.StatusNotFound)
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM event_outbox`).Scan(&after))
	if after != before {
		t.Fatalf("late task-selection failure leaked record or link events: %d -> %d", before, after)
	}
	created, err := createRecordForTest(repo, ctx, editor, source.ID, input, "cross-space-creation")
	must(t, err)
	replay, err := createRecordForTest(repo, ctx, editor, source.ID, stale, "cross-space-creation")
	must(t, err)
	if replay.ID != created.ID {
		t.Fatalf("same-key retry did not return initial record: %+v", replay)
	}
	links, err := crossSpace.ListCrossSpaceRecordLinks(ctx, store.CrossSpaceActorForTest(editor), source.ID, created.ID, store.CrossSpaceLinkQueryInput{})
	must(t, err)
	if len(links.Items) != 1 || links.Items[0].Record.ID != peer.ID {
		t.Fatalf("created field did not produce exactly one canonical edge: %+v", links)
	}
	detail, err := readWorkItemRecordDetailForm(repo, ctx, editor, source.ID, created.ID)
	must(t, err)
	if len(detail.CrossSpaceFields) != 1 || detail.CrossSpaceFields[0].RelationID != relation.ID || detail.CrossSpaceFields[0].ReadOnly ||
		detail.CrossSpaceFieldBindingsRevision == nil || *detail.CrossSpaceFieldBindingsRevision != binding.Revision {
		t.Fatalf("creation field was not editable in detail: %+v", detail)
	}
	guard := store.CrossSpaceFieldLinkGuard{FieldID: "delivery", ExpectedConfigRevision: detail.ConfigRevision,
		ExpectedCrossSpaceFieldBindingsRevision: *detail.CrossSpaceFieldBindingsRevision}
	linkID := links.Items[0].ID
	reused, err := crossSpace.CreateCrossSpaceRecordLink(ctx, store.CrossSpaceActorForTest(editor), source.ID, created.ID, store.CreateCrossSpaceRecordLinkInput{
		RelationID: relation.ID, TargetProjectID: target.ID, TargetRecordID: peer.ID, Field: &guard,
	})
	must(t, err)
	if reused.ID != linkID {
		t.Fatalf("guarded link retry created another edge: %+v", reused)
	}
	alternateRelation, err := crossSpace.CreateCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(admin), source.SpaceID, store.CreateCrossSpaceRelationInput{
		Name: "替代交付", ReverseName: "替代来源", Source: relation.Source, Target: relation.Target,
	})
	must(t, err)
	alternateRelation, err = crossSpace.AcceptCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(admin), target.SpaceID, alternateRelation.ID, alternateRelation.Revision)
	must(t, err)
	remap := func(wanted string) {
		t.Helper()
		binding, err = crossSpace.ReplaceProjectCrossSpaceFieldBindings(ctx, store.CrossSpaceActorForTest(admin), source.ID, store.ReplaceProjectCrossSpaceFieldBindingsInput{
			ExpectedRevision: binding.Revision,
			Bindings:         []store.ProjectCrossSpaceFieldBinding{{TypeID: "bug", FieldID: "delivery", RelationID: wanted}},
		})
		must(t, err)
	}
	remap(alternateRelation.ID)
	_, err = crossSpace.CreateCrossSpaceRecordLink(ctx, store.CrossSpaceActorForTest(editor), source.ID, created.ID, store.CreateCrossSpaceRecordLinkInput{
		RelationID: relation.ID, TargetProjectID: target.ID, TargetRecordID: other.ID, Field: &guard,
	})
	requireDomainError(t, err, http.StatusConflict, "stale_cross_space_field_bindings_revision")
	err = crossSpace.DeleteCrossSpaceFieldRecordLink(ctx, store.CrossSpaceActorForTest(editor), source.ID, created.ID, linkID, guard)
	requireDomainError(t, err, http.StatusConflict, "stale_cross_space_field_bindings_revision")
	guard.ExpectedCrossSpaceFieldBindingsRevision = binding.Revision
	err = crossSpace.DeleteCrossSpaceFieldRecordLink(ctx, store.CrossSpaceActorForTest(editor), source.ID, created.ID, linkID, guard)
	requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
	links, err = crossSpace.ListCrossSpaceRecordLinks(ctx, store.CrossSpaceActorForTest(editor), source.ID, created.ID, store.CrossSpaceLinkQueryInput{})
	must(t, err)
	if len(links.Items) != 1 || links.Items[0].ID != linkID {
		t.Fatalf("remapping a field modified canonical historic edges: %+v", links)
	}
	remap(relation.ID)
	guard.ExpectedCrossSpaceFieldBindingsRevision = binding.Revision
	must(t, crossSpace.DeleteCrossSpaceFieldRecordLink(ctx, store.CrossSpaceActorForTest(editor), source.ID, created.ID, linkID, guard))

	credential := installLinkTestApplication(t, repo, admin, source, "跨空间字段应用", "editor",
		[]string{store.ApplicationScopeWorkItemsRead, store.ApplicationScopeWorkItemsWrite})
	app := issueEventTestPrincipal(t, repo, credential, nil)
	_, err = createRecordForTest(repo, ctx, app, source.ID, input, "cross-space-app")
	requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
	_, err = openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, credential.Installation.ID, target.ID, "editor")
	must(t, err)
	writeOnly := issueEventTestPrincipal(t, repo, credential, []string{store.ApplicationScopeWorkItemsWrite})
	_, err = crossSpace.CrossSpaceFieldCandidates(ctx, store.CrossSpaceActorForTest(writeOnly), source.ID, "bug", "delivery", store.CrossSpaceFieldCandidateQueryInput{})
	requireDomainError(t, err, http.StatusForbidden, "insufficient_scope")
	_, err = crossSpace.CrossSpaceFieldCandidates(ctx, store.CrossSpaceActorForTest(app), source.ID, "bug", "delivery", store.CrossSpaceFieldCandidateQueryInput{})
	must(t, err)
	appCreated, err := createRecordForTest(repo, ctx, app, source.ID, input, "cross-space-app")
	must(t, err)
	must(t, openPlatformTestService(repo).RemoveApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, credential.Installation.ID, target.ID))
	appReplay, err := createRecordForTest(repo, ctx, app, source.ID, input, "cross-space-app")
	must(t, err)
	if appReplay.ID != appCreated.ID {
		t.Fatalf("peer grant change broke anchor-only replay: %+v", appReplay)
	}
	links, err = crossSpace.ListCrossSpaceRecordLinks(ctx, store.CrossSpaceActorForTest(app), source.ID, appCreated.ID, store.CrossSpaceLinkQueryInput{})
	must(t, err)
	if len(links.Items) != 0 || len(links.Relations) != 0 {
		t.Fatalf("peer grant revocation did not hide linked data: %+v", links)
	}
	_, err = crossSpace.RevokeCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(admin), target.SpaceID, relation.ID, relation.Revision)
	must(t, err)
	_, err = createRecordForTest(repo, ctx, editor, source.ID, input, "cross-space-after-revocation")
	requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")

	createOnly, err := crossSpace.CreateCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(admin), source.SpaceID, store.CreateCrossSpaceRelationInput{
		Name: "提交流程的必填关联", ReverseName: "待处理来源",
		Source: store.CrossSpaceRelationEndpoint{SpaceID: source.SpaceID, ProjectID: source.ID, TypeID: "create-only"},
		Target: relation.Target,
	})
	must(t, err)
	createOnly, err = crossSpace.AcceptCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(admin), target.SpaceID, createOnly.ID, createOnly.Revision)
	must(t, err)
	binding, err = crossSpace.ReplaceProjectCrossSpaceFieldBindings(ctx, store.CrossSpaceActorForTest(admin), source.ID, store.ReplaceProjectCrossSpaceFieldBindingsInput{
		ExpectedRevision: binding.Revision,
		Bindings:         []store.ProjectCrossSpaceFieldBinding{{TypeID: "create-only", FieldID: "delivery", RelationID: createOnly.ID}},
	})
	must(t, err)
	fresh, err := createRecordForTest(repo, ctx, editor, source.ID, store.CreateRecordInput{
		TypeID: "create-only", Title: "创建权限允许初始必填关联",
		ExpectedCrossSpaceFieldBindingsRevision: &binding.Revision,
		CrossSpaceFieldValues: map[string][]store.CrossSpaceFieldValue{
			"delivery": {{ProjectID: target.ID, RecordID: peer.ID}},
		},
	}, "")
	must(t, err)
	detail, err = readWorkItemRecordDetailForm(repo, ctx, editor, source.ID, fresh.ID)
	must(t, err)
	if len(detail.CrossSpaceFields) != 1 || !detail.CrossSpaceFields[0].ReadOnly {
		t.Fatalf("creation permission unexpectedly grants later detail edits: %+v", detail)
	}
	_, err = crossSpace.CreateCrossSpaceRecordLink(ctx, store.CrossSpaceActorForTest(editor), source.ID, fresh.ID, store.CreateCrossSpaceRecordLinkInput{
		RelationID: createOnly.ID, TargetProjectID: target.ID, TargetRecordID: other.ID,
	})
	requireDomainError(t, err, http.StatusForbidden, "record_action_forbidden")
	_, err = crossSpace.CreateCrossSpaceRecordLink(ctx, store.CrossSpaceActorForTest(editor), target.ID, peer.ID, store.CreateCrossSpaceRecordLinkInput{
		RelationID: createOnly.ID, TargetProjectID: source.ID, TargetRecordID: fresh.ID,
	})
	requireDomainError(t, err, http.StatusForbidden, "record_action_forbidden")
}
