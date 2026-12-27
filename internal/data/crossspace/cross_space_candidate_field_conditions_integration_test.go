package crossspace_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestCrossSpaceFieldCandidateConditionsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	crossSpace := world.CrossSpace
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	newProject := func(name string) definitionmodel.Project {
		t.Helper()
		space, err := world.Definition.CreateSpace(ctx, definitionActor(admin), name+"空间")
		must(t, err)
		draft := projectfixture.SampleDefinition()
		draft.Types[0].CrossSpaceFields = []crossspacemodel.ProjectCrossSpaceFieldDefinition{{ID: "delivery", Name: "交付", Contexts: []string{"create", "detail"}}}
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
	_, err := world.Definition.ReplaceSpaceBusinessLines(ctx, definitionActor(admin), source.SpaceID, definitionbiz.ReplaceBusinessLineDirectoryInput{
		Items: []definitionmodel.BusinessLineDefinition{{ID: "mobile", Name: "移动端", Active: true}},
	})
	must(t, err)
	relation, err := crossSpace.CreateCrossSpaceRelation(ctx, crossSpaceActor(admin), source.SpaceID, crossspacemodel.CreateCrossSpaceRelationInput{
		Name: "交付版本", ReverseName: "交付需求",
		Source: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: source.SpaceID, ProjectID: source.ID, TypeID: "bug"},
		Target: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: target.SpaceID, ProjectID: target.ID, TypeID: "bug"},
	})
	must(t, err)
	relation, err = crossSpace.AcceptCrossSpaceRelation(ctx, crossSpaceActor(admin), target.SpaceID, relation.ID, relation.Revision)
	must(t, err)
	bind := func(project definitionmodel.Project, scope *crossspacemodel.CrossSpaceCandidateScope) {
		t.Helper()
		_, err := crossSpace.ReplaceProjectCrossSpaceFieldBindings(ctx, crossSpaceActor(admin), project.ID, crossspacemodel.ReplaceProjectCrossSpaceFieldBindingsInput{
			Bindings: []crossspacemodel.ProjectCrossSpaceFieldBinding{{TypeID: "bug", FieldID: "delivery", RelationID: relation.ID, CandidateScope: scope}},
		})
		must(t, err)
	}
	bind(source, &crossspacemodel.CrossSpaceCandidateScope{
		FieldConditions: []crossspacemodel.CrossSpaceCandidateFieldCondition{{FieldID: "priority", Kind: "select", Operator: "eq", Value: "urgent"}},
		ByBusinessLine: []crossspacemodel.CrossSpaceCandidateBusinessLineRule{{BusinessLineID: "mobile",
			FieldConditions: []crossspacemodel.CrossSpaceCandidateFieldCondition{{FieldID: "platform", Kind: "multi_select", Operator: "contains", Value: "ios"}},
		}},
	})
	bind(target, &crossspacemodel.CrossSpaceCandidateScope{
		FieldConditions: []crossspacemodel.CrossSpaceCandidateFieldCondition{
			{FieldID: "evidence", Kind: "text", Operator: "contains", Value: "ready"},
			{FieldID: "approval", Kind: "text", Operator: "eq", Value: "approved"},
		},
	})
	install := installLinkTestApplication(t, world, admin, source, "字段范围应用", "editor",
		[]string{openplatformbiz.ApplicationScopeWorkItemsRead, openplatformbiz.ApplicationScopeWorkItemsWrite})
	_, err = world.OpenPlatform.PutApplicationProjectGrant(ctx, actorSubject(admin), admin.RequestID, install.Installation.ID, target.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "editor", AutomationAssign: false})
	must(t, err)
	app := issueEventTestPrincipal(t, world, install, nil)

	newRecord := func(project definitionmodel.Project, title, line string, values map[string]json.RawMessage) workitemmodel.Record {
		t.Helper()
		record, err := world.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: title, BusinessLineID: line, Values: values}, "")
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
		page, err := crossSpace.CrossSpaceFieldCandidates(ctx, crossSpaceActor(actor), source.ID, "bug", "delivery", crossspacemodel.CrossSpaceFieldCandidateQueryInput{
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
	link := func(actor testworld.Actor, from definitionmodel.Project, rec workitemmodel.Record, to definitionmodel.Project, peer workitemmodel.Record) (crossspacemodel.CrossSpaceRecordLink, error) {
		t.Helper()
		return crossSpace.CreateCrossSpaceRecordLink(ctx, crossSpaceActor(actor), from.ID, rec.ID,
			crossspacemodel.CreateCrossSpaceRecordLinkInput{RelationID: relation.ID, TargetProjectID: to.ID, TargetRecordID: peer.ID})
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
	page, err := crossSpace.CrossSpaceFieldCandidates(ctx, crossSpaceActor(editor), source.ID, "bug", "delivery", crossspacemodel.CrossSpaceFieldCandidateQueryInput{Limit: 1})
	must(t, err)
	if len(page.Items) != 1 || page.NextCursor == "" {
		t.Fatalf("expected candidate continuation after access and scope checks: %+v", page)
	}
	_, err = crossSpace.CrossSpaceFieldCandidates(ctx, crossSpaceActor(editor), source.ID, "bug", "delivery", crossspacemodel.CrossSpaceFieldCandidateQueryInput{
		Cursor: page.NextCursor, SourceValues: map[string]json.RawMessage{"evidence": json.RawMessage(`"Ready with a different draft value"`)},
	})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")

	input := workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "创建时关联", BusinessLineID: "mobile",
		CrossSpaceFieldValues: map[string][]crossspacemodel.CrossSpaceFieldValue{"delivery": {{ProjectID: target.ID, RecordID: ios.ID}}},
		Values:                map[string]json.RawMessage{"evidence": json.RawMessage(`"waiting"`)},
	}
	_, err = world.WorkItems.CreateWorkItem(ctx, workItemActor(editor), source.ID, input, "")
	requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
	input.Values = nil
	_, err = world.WorkItems.CreateWorkItem(ctx, workItemActor(editor), source.ID, input, "")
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
