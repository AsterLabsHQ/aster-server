package store_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/definitionfixture"
)

func TestCrossSpaceSourceFieldCandidateBranchesOnPostgres(t *testing.T) {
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
		draft.Types[0].CrossSpaceFields = []store.ProjectCrossSpaceFieldDefinition{{ID: "delivery", Name: "发布版本", Contexts: []string{"create", "detail"}}}
		draft.Types[0].FieldBindings[1].DefaultValue = json.RawMessage(`"ready"`)
		draft.Types[0].FieldBindings = append(draft.Types[0].FieldBindings, store.ProjectFieldBinding{FieldID: "platform"})
		draft.Fields = append(draft.Fields, store.ProjectField{ID: "platform", Key: "platform", Name: "涉及平台", Kind: "multi_select",
			Options: []store.Option{{ID: "ios", Label: "iOS"}, {ID: "android", Label: "Android"}, {ID: "web", Label: "Web"}},
		})
		release := publishDefinitionFixture(t, repo, admin, space.ID, draft)
		project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{
			Name: name, SpaceID: space.ID}, release.Revision)
		must(t, err)
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
		must(t, err)
		return project
	}
	source, target := newProject("来源字段条件"), newProject("发布候选")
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
	hasIOS := store.CrossSpaceCandidateFieldCondition{FieldID: "platform", Kind: "multi_select", Operator: "contains", Value: "ios"}
	hasAndroid := store.CrossSpaceCandidateFieldCondition{FieldID: "platform", Kind: "multi_select", Operator: "contains", Value: "android"}
	ready := store.CrossSpaceCandidateFieldCondition{FieldID: "evidence", Kind: "text", Operator: "eq", Value: "ready"}
	bind(source, &store.CrossSpaceCandidateScope{
		FieldConditions: []store.CrossSpaceCandidateFieldCondition{{FieldID: "priority", Kind: "select", Operator: "eq", Value: "urgent"}},
		ByBusinessLine:  []store.CrossSpaceCandidateBusinessLineRule{{BusinessLineID: "mobile", TitleContains: "android"}},
		BySourceField: []store.CrossSpaceCandidateSourceFieldRule{
			{ID: "ios", When: []store.CrossSpaceCandidateFieldCondition{hasIOS, ready}, TitleContains: "ios"},
			{ID: "android", When: []store.CrossSpaceCandidateFieldCondition{hasAndroid}, FieldConditions: []store.CrossSpaceCandidateFieldCondition{hasAndroid}},
		},
	})
	bind(target, &store.CrossSpaceCandidateScope{
		BySourceField: []store.CrossSpaceCandidateSourceFieldRule{{ID: "gated",
			When:          []store.CrossSpaceCandidateFieldCondition{{FieldID: "evidence", Kind: "text", Operator: "eq", Value: "gated"}},
			TitleContains: "ready edit",
		}},
	})
	install := installLinkTestApplication(t, repo, admin, source, "来源字段范围应用", "editor",
		[]string{store.ApplicationScopeWorkItemsRead, store.ApplicationScopeWorkItemsWrite})
	_, err = openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, install.Installation.ID, target.ID, "editor")
	must(t, err)
	app := issueEventTestPrincipal(t, repo, install, nil)
	newRecord := func(project store.Project, title, platform, evidence, priority string) store.Record {
		t.Helper()
		values := make(map[string]json.RawMessage)
		for key, raw := range map[string]string{"platform": platform, "evidence": evidence, "priority": priority} {
			if raw != "" {
				values[key] = json.RawMessage(raw)
			}
		}
		record, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "bug", Title: title, Values: values}, "")
		must(t, err)
		return record
	}
	ios := newRecord(target, "iOS version", `["ios"]`, "", "")
	android := newRecord(target, "Android version", `["android"]`, "", "")
	mixed := newRecord(target, "iOS and Android version", `["ios","android"]`, "", "")
	web := newRecord(target, "Web version", `["web"]`, "", "")
	_ = newRecord(target, "iOS and Android non-urgent", `["ios","android"]`, "", `"normal"`)
	gated := newRecord(target, "Gated iOS and Android", `["ios","android"]`, `"gated"`, "")
	anchor := newRecord(source, "Need ship", `["ios","android"]`, "", "")
	unmatched := newRecord(source, "No source match", "", `"waiting"`, "")
	readyAnchor := newRecord(source, "Ready edit", `["ios","android"]`, "", "")
	preview := func(actor store.Principal, input store.CrossSpaceFieldCandidateQueryInput, want ...string) {
		t.Helper()
		page, err := crossSpace.CrossSpaceFieldCandidates(ctx, store.CrossSpaceActorForTest(actor), source.ID, "bug", "delivery", input)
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
	link := func(actor store.Principal, from store.Project, record store.Record, to store.Project, peer store.Record) (store.CrossSpaceRecordLink, error) {
		t.Helper()
		return crossSpace.CreateCrossSpaceRecordLink(ctx, store.CrossSpaceActorForTest(actor), from.ID, record.ID, store.CreateCrossSpaceRecordLinkInput{
			RelationID: relation.ID, TargetProjectID: to.ID, TargetRecordID: peer.ID,
		})
	}
	for _, actor := range []store.Principal{editor, app} {
		preview(actor, store.CrossSpaceFieldCandidateQueryInput{}, ios.ID, android.ID, mixed.ID, web.ID)
		preview(actor, store.CrossSpaceFieldCandidateQueryInput{SourceValues: map[string]json.RawMessage{"platform": json.RawMessage(`["web"]`)}}, ios.ID, android.ID, mixed.ID, web.ID)
		preview(actor, store.CrossSpaceFieldCandidateQueryInput{SourceValues: map[string]json.RawMessage{"platform": json.RawMessage(`["ios"]`)}}, ios.ID, mixed.ID)
		preview(actor, store.CrossSpaceFieldCandidateQueryInput{SourceValues: map[string]json.RawMessage{"platform": json.RawMessage(`["android"]`)}}, android.ID, mixed.ID)
		preview(actor, store.CrossSpaceFieldCandidateQueryInput{SourceValues: map[string]json.RawMessage{"platform": json.RawMessage(`["ios","android"]`)}, Limit: 1}, mixed.ID)
		preview(actor, store.CrossSpaceFieldCandidateQueryInput{SourceValues: map[string]json.RawMessage{"platform": json.RawMessage(`["ios"]`)}, BusinessLineID: "mobile"}, mixed.ID)
		preview(actor, store.CrossSpaceFieldCandidateQueryInput{SourceValues: map[string]json.RawMessage{"platform": json.RawMessage(`["ios","android"]`), "evidence": json.RawMessage(`"waiting"`)}}, android.ID, mixed.ID)
		preview(actor, store.CrossSpaceFieldCandidateQueryInput{SourceValues: map[string]json.RawMessage{"platform": json.RawMessage(`["ios","android"]`)}, SourceTitle: "Ready edit"}, mixed.ID, gated.ID)
		_, err = link(actor, target, ios, source, anchor)
		requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
		_, err = link(actor, source, anchor, target, gated)
		requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
	}
	_, err = link(app, target, gated, source, readyAnchor)
	must(t, err)
	initial, err := link(editor, source, anchor, target, mixed)
	must(t, err)

	create := store.CreateRecordInput{TypeID: "bug", Title: "创建时选取版本",
		Values:                map[string]json.RawMessage{"platform": json.RawMessage(`["ios","android"]`)},
		CrossSpaceFieldValues: map[string][]store.CrossSpaceFieldValue{"delivery": {{ProjectID: target.ID, RecordID: ios.ID}}},
	}
	_, err = createRecordForTest(repo, ctx, editor, source.ID, create, "")
	requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
	create.CrossSpaceFieldValues["delivery"][0].RecordID = mixed.ID
	_, err = createRecordForTest(repo, ctx, editor, source.ID, create, "")
	must(t, err)

	draft, err := definitionFixtureDraft(ctx, repo, admin, source.SpaceID)
	must(t, err)
	// Restrict a field referenced only by the AND branch. Its other predicate
	// is false for unmatched, which must still not bypass the invalid check.
	draft.Types[0].FieldBindings[1].ReadRoleIDs = []string{"qa"}
	next := publishDefinitionFixture(t, repo, admin, source.SpaceID, draft)
	_, err = publishDefinitionFixtureToProject(ctx, repo, admin, source.ID, 1, next.Revision)
	must(t, err)
	for _, actor := range []store.Principal{admin, editor, app} {
		preview(actor, store.CrossSpaceFieldCandidateQueryInput{})
		_, err = link(actor, target, web, source, unmatched)
		requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
	}
	replay, err := link(app, target, mixed, source, anchor)
	must(t, err)
	if replay.ID != initial.ID {
		t.Fatalf("historical edge changed after source field was restricted: %+v", replay)
	}
	must(t, crossSpace.DeleteCrossSpaceRecordLink(ctx, store.CrossSpaceActorForTest(editor), source.ID, anchor.ID, initial.ID))
}
