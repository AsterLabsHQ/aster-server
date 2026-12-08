package store_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/definitionfixture"
)

func TestCrossSpaceFieldCandidateConditionsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.CrossSpaceStoreForTest(db)
	crossSpace := store.CrossSpaceServiceForTest(repo)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	newProject := func(name string) store.Project {
		t.Helper()
		space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), name+"空间")
		must(t, err)
		draft := sampleProjectDefinition()
		draft.Revision = 1
		draft.Types[0].CrossSpaceFields = []store.ProjectCrossSpaceFieldDefinition{{ID: "delivery", Name: "交付", Contexts: []string{"create", "detail"}}}
		draft.Types[0].FieldBindings[1].DefaultValue = json.RawMessage(`"Ready by default"`)
		draft.Types[0].FieldBindings = append(draft.Types[0].FieldBindings, store.ProjectFieldBinding{FieldID: "platform"})
		draft.Types[0].FieldBindings = append(draft.Types[0].FieldBindings, store.ProjectFieldBinding{
			FieldID: "approval", DefaultValue: json.RawMessage(`"approved"`), WriteRoleIDs: []string{"qa"},
		})
		draft.Fields = append(draft.Fields, store.ProjectField{ID: "platform", Key: "platform", Name: "平台", Kind: "multi_select",
			Options: []store.Option{{ID: "ios", Label: "iOS"}, {ID: "android", Label: "Android"}},
		}, store.ProjectField{ID: "approval", Key: "approval", Name: "审批结果", Kind: "text"})
		release := publishDefinitionFixture(t, repo, admin, space.ID, draft)
		project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{
			Name: name, SpaceID: space.ID}, release.Revision)
		must(t, err)
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
		must(t, err)
		return project
	}
	source, target := newProject("客户端研发"), newProject("交付管理")
	_, err := definitionServiceForTest(repo).ReplaceSpaceBusinessLines(ctx, definitionActorForTest(admin), source.SpaceID, definitionfixture.ReplaceBusinessLineDirectoryInput{
		Items: []store.BusinessLineDefinition{{ID: "mobile", Name: "移动端", Active: true}},
	})
	must(t, err)
	relation, err := crossSpace.CreateCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(admin), source.SpaceID, store.CreateCrossSpaceRelationInput{
		Name: "交付版本", ReverseName: "交付需求",
		Source: store.CrossSpaceRelationEndpoint{SpaceID: source.SpaceID, ProjectID: source.ID, TypeID: "bug"},
		Target: store.CrossSpaceRelationEndpoint{SpaceID: target.SpaceID, ProjectID: target.ID, TypeID: "bug"},
	})
	must(t, err)
	relation, err = crossSpace.AcceptCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(admin), target.SpaceID, relation.ID, relation.Revision)
	must(t, err)
	bind := func(project store.Project, scope *store.CrossSpaceCandidateScope) {
		t.Helper()
		_, err := crossSpace.ReplaceProjectCrossSpaceFieldBindings(ctx, store.CrossSpaceActorForTest(admin), project.ID, store.ReplaceProjectCrossSpaceFieldBindingsInput{
			Bindings: []store.ProjectCrossSpaceFieldBinding{{TypeID: "bug", FieldID: "delivery", RelationID: relation.ID, CandidateScope: scope}},
		})
		must(t, err)
	}
	bind(source, &store.CrossSpaceCandidateScope{
		FieldConditions: []store.CrossSpaceCandidateFieldCondition{{FieldID: "priority", Kind: "select", Operator: "eq", Value: "urgent"}},
		ByBusinessLine: []store.CrossSpaceCandidateBusinessLineRule{{BusinessLineID: "mobile",
			FieldConditions: []store.CrossSpaceCandidateFieldCondition{{FieldID: "platform", Kind: "multi_select", Operator: "contains", Value: "ios"}},
		}},
	})
	bind(target, &store.CrossSpaceCandidateScope{
		FieldConditions: []store.CrossSpaceCandidateFieldCondition{
			{FieldID: "evidence", Kind: "text", Operator: "contains", Value: "ready"},
			{FieldID: "approval", Kind: "text", Operator: "eq", Value: "approved"},
		},
	})
	install := installLinkTestApplication(t, repo, admin, source, "字段范围应用", "editor",
		[]string{store.ApplicationScopeWorkItemsRead, store.ApplicationScopeWorkItemsWrite})
	_, err = openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, install.Installation.ID, target.ID, "editor")
	must(t, err)
	app := issueEventTestPrincipal(t, repo, install, nil)

	newRecord := func(project store.Project, title, line string, values map[string]json.RawMessage) store.Record {
		t.Helper()
		record, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "bug", Title: title, BusinessLineID: line, Values: values}, "")
		must(t, err)
		return record
	}
	android := newRecord(target, "Android version", "", map[string]json.RawMessage{"platform": json.RawMessage(`["android"]`)})
	_ = newRecord(target, "Non-urgent iOS version", "", map[string]json.RawMessage{"platform": json.RawMessage(`["ios"]`), "priority": json.RawMessage(`"normal"`)})
	ios := newRecord(target, "iOS version", "", map[string]json.RawMessage{"platform": json.RawMessage(`["ios", "android"]`)})
	anchor := newRecord(source, "第一张需求", "mobile", nil)
	other := newRecord(source, "未建立关联", "mobile", nil)

	preview := func(actor store.Principal, line string, values map[string]json.RawMessage, want ...string) {
		t.Helper()
		page, err := crossSpace.CrossSpaceFieldCandidates(ctx, store.CrossSpaceActorForTest(actor), source.ID, "bug", "delivery", store.CrossSpaceFieldCandidateQueryInput{
			BusinessLineID: line, SourceValues: values, Limit: 2,
		})
		must(t, err)
		ids := make([]string, 0, len(page.Items))
		for _, candidate := range page.Items {
			ids = append(ids, candidate.ID)
		}
		slices.Sort(ids)
		slices.Sort(want)
		if !slices.Equal(ids, want) || page.NextCursor != "" {
			t.Fatalf("candidate IDs = %v, want %v, continuation %q", ids, want, page.NextCursor)
		}
	}
	link := func(actor store.Principal, from store.Project, rec store.Record, to store.Project, peer store.Record) (store.CrossSpaceRecordLink, error) {
		t.Helper()
		return crossSpace.CreateCrossSpaceRecordLink(ctx, store.CrossSpaceActorForTest(actor), from.ID, rec.ID,
			store.CreateCrossSpaceRecordLinkInput{RelationID: relation.ID, TargetProjectID: to.ID, TargetRecordID: peer.ID})
	}
	for _, actor := range []store.Principal{editor, app} {
		preview(actor, "", nil, android.ID, ios.ID)
		preview(actor, "mobile", nil, ios.ID)
		preview(actor, "mobile", map[string]json.RawMessage{"evidence": json.RawMessage(`"waiting"`)})
		preview(actor, "mobile", map[string]json.RawMessage{"evidence": json.RawMessage(`null`)})
		preview(actor, "mobile", map[string]json.RawMessage{"approval": json.RawMessage(`"rejected"`)}, ios.ID)
		_, err = link(actor, target, android, source, anchor)
		requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
	}
	preview(admin, "mobile", map[string]json.RawMessage{"approval": json.RawMessage(`"rejected"`)})
	page, err := crossSpace.CrossSpaceFieldCandidates(ctx, store.CrossSpaceActorForTest(editor), source.ID, "bug", "delivery", store.CrossSpaceFieldCandidateQueryInput{Limit: 1})
	must(t, err)
	if len(page.Items) != 1 || page.NextCursor == "" {
		t.Fatalf("expected candidate continuation after access and scope checks: %+v", page)
	}
	_, err = crossSpace.CrossSpaceFieldCandidates(ctx, store.CrossSpaceActorForTest(editor), source.ID, "bug", "delivery", store.CrossSpaceFieldCandidateQueryInput{
		Cursor: page.NextCursor, SourceValues: map[string]json.RawMessage{"evidence": json.RawMessage(`"Ready with a different draft value"`)},
	})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")

	input := store.CreateRecordInput{TypeID: "bug", Title: "创建时关联", BusinessLineID: "mobile",
		CrossSpaceFieldValues: map[string][]store.CrossSpaceFieldValue{"delivery": {{ProjectID: target.ID, RecordID: ios.ID}}},
		Values:                map[string]json.RawMessage{"evidence": json.RawMessage(`"waiting"`)},
	}
	_, err = createRecordForTest(repo, ctx, editor, source.ID, input, "")
	requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
	input.Values = nil
	_, err = createRecordForTest(repo, ctx, editor, source.ID, input, "")
	must(t, err)
	original, err := link(editor, source, anchor, target, ios)
	must(t, err)

	draft, err := definitionFixtureDraft(ctx, repo, admin, target.SpaceID)
	must(t, err)
	draft.Types[0].FieldBindings[0].ReadRoleIDs = []string{"qa"}
	nextRelease := publishDefinitionFixture(t, repo, admin, target.SpaceID, draft)
	_, err = publishDefinitionFixtureToProject(ctx, repo, admin, target.ID, 1, nextRelease.Revision)
	must(t, err)
	for _, actor := range []store.Principal{admin, editor, app} {
		preview(actor, "", nil)
		_, err = link(actor, source, other, target, ios)
		requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
	}
	replay, err := link(app, target, ios, source, anchor)
	must(t, err)
	if replay.ID != original.ID {
		t.Fatalf("historical edge changed after removing public field access: %+v", replay)
	}
	must(t, crossSpace.DeleteCrossSpaceRecordLink(ctx, store.CrossSpaceActorForTest(editor), source.ID, anchor.ID, original.ID))
}
