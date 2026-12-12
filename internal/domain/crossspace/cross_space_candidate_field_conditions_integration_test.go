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

func TestCrossSpaceFieldCandidateConditionsOnPostgres(t *testing.T) {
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
		draft.Types[0].CrossSpaceFields = []crossspacecontract.ProjectCrossSpaceFieldDefinition{{ID: "delivery", Name: "交付", Contexts: []string{"create", "detail"}}}
		draft.Types[0].FieldBindings[1].DefaultValue = json.RawMessage(`"Ready by default"`)
		draft.Types[0].FieldBindings = append(draft.Types[0].FieldBindings, configmodel.ProjectFieldBinding{FieldID: "platform"})
		draft.Types[0].FieldBindings = append(draft.Types[0].FieldBindings, configmodel.ProjectFieldBinding{
			FieldID: "approval", DefaultValue: json.RawMessage(`"approved"`), WriteRoleIDs: []string{"qa"},
		})
		draft.Fields = append(draft.Fields, configmodel.ProjectField{ID: "platform", Key: "platform", Name: "平台", Kind: "multi_select",
			Options: []configmodel.Option{{ID: "ios", Label: "iOS"}, {ID: "android", Label: "Android"}},
		}, configmodel.ProjectField{ID: "approval", Key: "approval", Name: "审批结果", Kind: "text"})
		project, err := createConfiguredProject(ctx, world.Definition, admin, configmodel.CreateProjectInput{
			Name: name, SpaceID: space.ID}, draft)
		must(t, err)
		_, err = world.Definition.SetProjectMember(ctx, definitionActor(admin), project.ID, editor.MemberID, "editor")
		must(t, err)
		return project
	}
	source, target := newProject("客户端研发"), newProject("交付管理")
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
	bind(source, &crossspacecontract.CrossSpaceCandidateScope{
		FieldConditions: []crossspacecontract.CrossSpaceCandidateFieldCondition{{FieldID: "priority", Kind: "select", Operator: "eq", Value: "urgent"}},
		ByBusinessLine: []crossspacecontract.CrossSpaceCandidateBusinessLineRule{{BusinessLineID: "mobile",
			FieldConditions: []crossspacecontract.CrossSpaceCandidateFieldCondition{{FieldID: "platform", Kind: "multi_select", Operator: "contains", Value: "ios"}},
		}},
	})
	bind(target, &crossspacecontract.CrossSpaceCandidateScope{
		FieldConditions: []crossspacecontract.CrossSpaceCandidateFieldCondition{
			{FieldID: "evidence", Kind: "text", Operator: "contains", Value: "ready"},
			{FieldID: "approval", Kind: "text", Operator: "eq", Value: "approved"},
		},
	})
	install := installLinkTestApplication(t, world, admin, source, "字段范围应用", "editor",
		[]string{openplatform.ApplicationScopeWorkItemsRead, openplatform.ApplicationScopeWorkItemsWrite})
	_, err = world.OpenPlatform.SetApplicationProjectGrant(ctx, actorSubject(admin), admin.RequestID, install.Installation.ID, target.ID, "editor")
	must(t, err)
	app := issueEventTestPrincipal(t, world, install, nil)

	newRecord := func(project definitioncontract.Project, title, line string, values map[string]json.RawMessage) workitemcontract.Record {
		t.Helper()
		record, err := world.WorkItems.CreateRecord(ctx, workItemActor(admin), project.ID, workitemcontract.CreateWorkItemInput{TypeID: "bug", Title: title, BusinessLineID: line, Values: values}, "")
		must(t, err)
		return record
	}
	android := newRecord(target, "Android version", "", map[string]json.RawMessage{"platform": json.RawMessage(`["android"]`)})
	_ = newRecord(target, "Non-urgent iOS version", "", map[string]json.RawMessage{"platform": json.RawMessage(`["ios"]`), "priority": json.RawMessage(`"normal"`)})
	ios := newRecord(target, "iOS version", "", map[string]json.RawMessage{"platform": json.RawMessage(`["ios", "android"]`)})
	anchor := newRecord(source, "第一张需求", "mobile", nil)
	other := newRecord(source, "未建立关联", "mobile", nil)

	preview := func(actor testworld.Actor, line string, values map[string]json.RawMessage, want ...string) {
		t.Helper()
		page, err := crossSpace.CrossSpaceFieldCandidates(ctx, crossSpaceActor(actor), source.ID, "bug", "delivery", crossspacecontract.CrossSpaceFieldCandidateQueryInput{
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
	link := func(actor testworld.Actor, from definitioncontract.Project, rec workitemcontract.Record, to definitioncontract.Project, peer workitemcontract.Record) (crossspacecontract.CrossSpaceRecordLink, error) {
		t.Helper()
		return crossSpace.CreateCrossSpaceRecordLink(ctx, crossSpaceActor(actor), from.ID, rec.ID,
			crossspacecontract.CreateCrossSpaceRecordLinkInput{RelationID: relation.ID, TargetProjectID: to.ID, TargetRecordID: peer.ID})
	}
	for _, actor := range []testworld.Actor{editor, app} {
		preview(actor, "", nil, android.ID, ios.ID)
		preview(actor, "mobile", nil, ios.ID)
		preview(actor, "mobile", map[string]json.RawMessage{"evidence": json.RawMessage(`"waiting"`)})
		preview(actor, "mobile", map[string]json.RawMessage{"evidence": json.RawMessage(`null`)})
		preview(actor, "mobile", map[string]json.RawMessage{"approval": json.RawMessage(`"rejected"`)}, ios.ID)
		_, err = link(actor, target, android, source, anchor)
		requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
	}
	preview(admin, "mobile", map[string]json.RawMessage{"approval": json.RawMessage(`"rejected"`)})
	page, err := crossSpace.CrossSpaceFieldCandidates(ctx, crossSpaceActor(editor), source.ID, "bug", "delivery", crossspacecontract.CrossSpaceFieldCandidateQueryInput{Limit: 1})
	must(t, err)
	if len(page.Items) != 1 || page.NextCursor == "" {
		t.Fatalf("expected candidate continuation after access and scope checks: %+v", page)
	}
	_, err = crossSpace.CrossSpaceFieldCandidates(ctx, crossSpaceActor(editor), source.ID, "bug", "delivery", crossspacecontract.CrossSpaceFieldCandidateQueryInput{
		Cursor: page.NextCursor, SourceValues: map[string]json.RawMessage{"evidence": json.RawMessage(`"Ready with a different draft value"`)},
	})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")

	input := workitemcontract.CreateWorkItemInput{TypeID: "bug", Title: "创建时关联", BusinessLineID: "mobile",
		CrossSpaceFieldValues: map[string][]crossspacecontract.CrossSpaceFieldValue{"delivery": {{ProjectID: target.ID, RecordID: ios.ID}}},
		Values:                map[string]json.RawMessage{"evidence": json.RawMessage(`"waiting"`)},
	}
	_, err = world.WorkItems.CreateRecord(ctx, workItemActor(editor), source.ID, input, "")
	requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
	input.Values = nil
	_, err = world.WorkItems.CreateRecord(ctx, workItemActor(editor), source.ID, input, "")
	must(t, err)
	original, err := link(editor, source, anchor, target, ios)
	must(t, err)

	draft := readProjectDefinition(t, world, admin, target.ID)
	draft.Types[0].FieldBindings[0].ReadRoleIDs = []string{"qa"}
	_, err = publishProjectDefinition(ctx, world.Definition, admin, target.ID, draft)
	must(t, err)
	for _, actor := range []testworld.Actor{admin, editor, app} {
		preview(actor, "", nil)
		_, err = link(actor, source, other, target, ios)
		requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
	}
	replay, err := link(app, target, ios, source, anchor)
	must(t, err)
	if replay.ID != original.ID {
		t.Fatalf("historical edge changed after removing public field access: %+v", replay)
	}
	must(t, crossSpace.DeleteCrossSpaceRecordLink(ctx, crossSpaceActor(editor), source.ID, anchor.ID, original.ID))
}
