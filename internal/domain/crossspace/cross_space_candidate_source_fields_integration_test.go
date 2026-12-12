package crossspace_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/contracts/crossspacecontract"
	"ones.local/backend/internal/contracts/definitioncontract"
	"ones.local/backend/internal/contracts/workitemcontract"
	"ones.local/backend/internal/domain/definition"
	"ones.local/backend/internal/domain/openplatform"
	"ones.local/backend/internal/kernel/configmodel"
	"ones.local/backend/internal/platform/schema"
	"ones.local/backend/internal/tools/testworld"
	"ones.local/backend/internal/tools/testworld/pgfixture"
	"ones.local/backend/internal/tools/testworld/projectfixture"
)

func TestCrossSpaceSourceFieldCandidateBranchesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	crossSpace := world.CrossSpace
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	newProject := func(name string) definitioncontract.Project {
		t.Helper()
		space, err := world.Definition.CreateSpace(ctx, definitionActor(admin), name+"空间")
		must(t, err)
		draft := projectfixture.SampleDefinition()
		draft.Types[0].CrossSpaceFields = []crossspacecontract.ProjectCrossSpaceFieldDefinition{{ID: "delivery", Name: "发布版本", Contexts: []string{"create", "detail"}}}
		draft.Types[0].FieldBindings[1].DefaultValue = json.RawMessage(`"ready"`)
		draft.Types[0].FieldBindings = append(draft.Types[0].FieldBindings, configmodel.ProjectFieldBinding{FieldID: "platform"})
		draft.Fields = append(draft.Fields, configmodel.ProjectField{ID: "platform", Key: "platform", Name: "涉及平台", Kind: "multi_select",
			Options: []configmodel.Option{{ID: "ios", Label: "iOS"}, {ID: "android", Label: "Android"}, {ID: "web", Label: "Web"}},
		})
		project, err := createConfiguredProject(ctx, world.Definition, admin, configmodel.CreateProjectInput{
			Name: name, SpaceID: space.ID}, draft)
		must(t, err)
		_, err = world.Definition.SetProjectMember(ctx, definitionActor(admin), project.ID, editor.MemberID, "editor")
		must(t, err)
		return project
	}
	source, target := newProject("来源字段条件"), newProject("发布候选")
	_, err := world.Definition.ReplaceSpaceBusinessLines(ctx, definitionActor(admin), source.SpaceID, definition.ReplaceBusinessLineDirectoryInput{
		Items: []definitioncontract.BusinessLineDefinition{{ID: "mobile", Name: "移动端", Active: true}},
	})
	must(t, err)
	relation, err := crossSpace.CreateCrossSpaceRelation(ctx, crossSpaceActor(admin), source.SpaceID, crossspacecontract.CreateCrossSpaceRelationInput{
		Name: "交付版本", ReverseName: "交付需求",
		Source: crossspacecontract.CrossSpaceRelationEndpoint{SpaceID: source.SpaceID, ProjectID: source.ID, TypeID: "bug"},
		Target: crossspacecontract.CrossSpaceRelationEndpoint{SpaceID: target.SpaceID, ProjectID: target.ID, TypeID: "bug"},
	})
	must(t, err)
	relation, err = crossSpace.AcceptCrossSpaceRelation(ctx, crossSpaceActor(admin), target.SpaceID, relation.ID, relation.Revision)
	must(t, err)
	bind := func(project definitioncontract.Project, scope *crossspacecontract.CrossSpaceCandidateScope) {
		t.Helper()
		_, err := crossSpace.ReplaceProjectCrossSpaceFieldBindings(ctx, crossSpaceActor(admin), project.ID, crossspacecontract.ReplaceProjectCrossSpaceFieldBindingsInput{
			Bindings: []crossspacecontract.ProjectCrossSpaceFieldBinding{{TypeID: "bug", FieldID: "delivery", RelationID: relation.ID, CandidateScope: scope}},
		})
		must(t, err)
	}
	hasIOS := crossspacecontract.CrossSpaceCandidateFieldCondition{FieldID: "platform", Kind: "multi_select", Operator: "contains", Value: "ios"}
	hasAndroid := crossspacecontract.CrossSpaceCandidateFieldCondition{FieldID: "platform", Kind: "multi_select", Operator: "contains", Value: "android"}
	ready := crossspacecontract.CrossSpaceCandidateFieldCondition{FieldID: "evidence", Kind: "text", Operator: "eq", Value: "ready"}
	bind(source, &crossspacecontract.CrossSpaceCandidateScope{
		FieldConditions: []crossspacecontract.CrossSpaceCandidateFieldCondition{{FieldID: "priority", Kind: "select", Operator: "eq", Value: "urgent"}},
		ByBusinessLine:  []crossspacecontract.CrossSpaceCandidateBusinessLineRule{{BusinessLineID: "mobile", TitleContains: "android"}},
		BySourceField: []crossspacecontract.CrossSpaceCandidateSourceFieldRule{
			{ID: "ios", When: []crossspacecontract.CrossSpaceCandidateFieldCondition{hasIOS, ready}, TitleContains: "ios"},
			{ID: "android", When: []crossspacecontract.CrossSpaceCandidateFieldCondition{hasAndroid}, FieldConditions: []crossspacecontract.CrossSpaceCandidateFieldCondition{hasAndroid}},
		},
	})
	bind(target, &crossspacecontract.CrossSpaceCandidateScope{
		BySourceField: []crossspacecontract.CrossSpaceCandidateSourceFieldRule{{ID: "gated",
			When:          []crossspacecontract.CrossSpaceCandidateFieldCondition{{FieldID: "evidence", Kind: "text", Operator: "eq", Value: "gated"}},
			TitleContains: "ready edit",
		}},
	})
	install := installLinkTestApplication(t, world, admin, source, "来源字段范围应用", "editor",
		[]string{openplatform.ApplicationScopeWorkItemsRead, openplatform.ApplicationScopeWorkItemsWrite})
	_, err = world.OpenPlatform.SetApplicationProjectGrant(ctx, actorSubject(admin), admin.RequestID, install.Installation.ID, target.ID, "editor")
	must(t, err)
	app := issueEventTestPrincipal(t, world, install, nil)
	newRecord := func(project definitioncontract.Project, title, platform, evidence, priority string) workitemcontract.Record {
		t.Helper()
		values := make(map[string]json.RawMessage)
		for key, raw := range map[string]string{"platform": platform, "evidence": evidence, "priority": priority} {
			if raw != "" {
				values[key] = json.RawMessage(raw)
			}
		}
		record, err := world.WorkItems.CreateRecord(ctx, workItemActor(admin), project.ID, workitemcontract.CreateWorkItemInput{TypeID: "bug", Title: title, Values: values}, "")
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
	preview := func(actor testworld.Actor, input crossspacecontract.CrossSpaceFieldCandidateQueryInput, want ...string) {
		t.Helper()
		page, err := crossSpace.CrossSpaceFieldCandidates(ctx, crossSpaceActor(actor), source.ID, "bug", "delivery", input)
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
	link := func(actor testworld.Actor, from definitioncontract.Project, record workitemcontract.Record, to definitioncontract.Project, peer workitemcontract.Record) (crossspacecontract.CrossSpaceRecordLink, error) {
		t.Helper()
		return crossSpace.CreateCrossSpaceRecordLink(ctx, crossSpaceActor(actor), from.ID, record.ID, crossspacecontract.CreateCrossSpaceRecordLinkInput{
			RelationID: relation.ID, TargetProjectID: to.ID, TargetRecordID: peer.ID,
		})
	}
	for _, actor := range []testworld.Actor{editor, app} {
		preview(actor, crossspacecontract.CrossSpaceFieldCandidateQueryInput{}, ios.ID, android.ID, mixed.ID, web.ID)
		preview(actor, crossspacecontract.CrossSpaceFieldCandidateQueryInput{SourceValues: map[string]json.RawMessage{"platform": json.RawMessage(`["web"]`)}}, ios.ID, android.ID, mixed.ID, web.ID)
		preview(actor, crossspacecontract.CrossSpaceFieldCandidateQueryInput{SourceValues: map[string]json.RawMessage{"platform": json.RawMessage(`["ios"]`)}}, ios.ID, mixed.ID)
		preview(actor, crossspacecontract.CrossSpaceFieldCandidateQueryInput{SourceValues: map[string]json.RawMessage{"platform": json.RawMessage(`["android"]`)}}, android.ID, mixed.ID)
		preview(actor, crossspacecontract.CrossSpaceFieldCandidateQueryInput{SourceValues: map[string]json.RawMessage{"platform": json.RawMessage(`["ios","android"]`)}, Limit: 1}, mixed.ID)
		preview(actor, crossspacecontract.CrossSpaceFieldCandidateQueryInput{SourceValues: map[string]json.RawMessage{"platform": json.RawMessage(`["ios"]`)}, BusinessLineID: "mobile"}, mixed.ID)
		preview(actor, crossspacecontract.CrossSpaceFieldCandidateQueryInput{SourceValues: map[string]json.RawMessage{"platform": json.RawMessage(`["ios","android"]`), "evidence": json.RawMessage(`"waiting"`)}}, android.ID, mixed.ID)
		preview(actor, crossspacecontract.CrossSpaceFieldCandidateQueryInput{SourceValues: map[string]json.RawMessage{"platform": json.RawMessage(`["ios","android"]`)}, SourceTitle: "Ready edit"}, mixed.ID, gated.ID)
		_, err = link(actor, target, ios, source, anchor)
		requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
		_, err = link(actor, source, anchor, target, gated)
		requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
	}
	_, err = link(app, target, gated, source, readyAnchor)
	must(t, err)
	initial, err := link(editor, source, anchor, target, mixed)
	must(t, err)

	create := workitemcontract.CreateWorkItemInput{TypeID: "bug", Title: "创建时选取版本",
		Values:                map[string]json.RawMessage{"platform": json.RawMessage(`["ios","android"]`)},
		CrossSpaceFieldValues: map[string][]crossspacecontract.CrossSpaceFieldValue{"delivery": {{ProjectID: target.ID, RecordID: ios.ID}}},
	}
	_, err = world.WorkItems.CreateRecord(ctx, workItemActor(editor), source.ID, create, "")
	requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
	create.CrossSpaceFieldValues["delivery"][0].RecordID = mixed.ID
	_, err = world.WorkItems.CreateRecord(ctx, workItemActor(editor), source.ID, create, "")
	must(t, err)

	draft := readProjectDefinition(t, world, admin, source.ID)
	// Restrict a field referenced only by the AND branch. Its other predicate
	// is false for unmatched, which must still not bypass the invalid check.
	draft.Types[0].FieldBindings[1].ReadRoleIDs = []string{"qa"}
	_, err = publishProjectDefinition(ctx, world.Definition, admin, source.ID, draft)
	must(t, err)
	for _, actor := range []testworld.Actor{admin, editor, app} {
		preview(actor, crossspacecontract.CrossSpaceFieldCandidateQueryInput{})
		_, err = link(actor, target, web, source, unmatched)
		requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
	}
	replay, err := link(app, target, mixed, source, anchor)
	must(t, err)
	if replay.ID != initial.ID {
		t.Fatalf("historical edge changed after source field was restricted: %+v", replay)
	}
	must(t, crossSpace.DeleteCrossSpaceRecordLink(ctx, crossSpaceActor(editor), source.ID, anchor.ID, initial.ID))
}
