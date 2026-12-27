package crossspace_test

import (
	"net/http"
	"slices"
	"testing"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestCrossSpaceCandidateSharedPathOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	crossSpace := world.CrossSpace
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	sourceSpace, err := world.Definition.CreateSpace(ctx, definitionActor(admin), "需求空间")
	must(t, err)
	draft := projectfixture.SampleDefinition()
	draft.Types[0].CrossSpaceFields = []crossspacemodel.ProjectCrossSpaceFieldDefinition{
		{ID: "roadmap", Name: "所属 Roadmap", Contexts: []string{"create", "detail"}, WorkflowIDs: []string{"regular"}},
		{ID: "iteration", Name: "迭代", Contexts: []string{"create", "detail"}, WorkflowIDs: []string{"regular"}},
		{ID: "secondary-roadmap", Name: "次级 Roadmap", Contexts: []string{"create", "detail"}, WorkflowIDs: []string{"regular"}},
	}
	source, err := createConfiguredProject(ctx, world.Definition, admin, configmodel.CreateProjectInput{
		Name: "需求", SpaceID: sourceSpace.ID}, draft)
	must(t, err)
	roadmap := createLinkTestProject(t, world, admin, "Roadmap 项目")
	iterationSpace, err := world.Definition.CreateSpace(ctx, definitionActor(admin), "迭代空间")
	must(t, err)
	iterationDraft := projectfixture.SampleDefinition()
	iterationDraft.Types[0].CrossSpaceFields = []crossspacemodel.ProjectCrossSpaceFieldDefinition{
		{ID: "demand", Name: "所属需求", Contexts: []string{"create", "detail"}, WorkflowIDs: []string{"regular"}},
	}
	iteration, err := createConfiguredProject(ctx, world.Definition, admin, configmodel.CreateProjectInput{
		Name: "迭代项目", SpaceID: iterationSpace.ID}, iterationDraft)
	must(t, err)
	for _, project := range []definitionmodel.Project{source, roadmap, iteration} {
		_, err = world.Definition.SetProjectMember(ctx, definitionActor(admin), project.ID, editor.MemberID, "editor")
		must(t, err)
	}
	createRelation := func(name string, from, to definitionmodel.Project, toMax *int) crossspacemodel.CrossSpaceRelation {
		t.Helper()
		relation, err := crossSpace.CreateCrossSpaceRelation(ctx, crossSpaceActor(admin), from.SpaceID, crossspacemodel.CreateCrossSpaceRelationInput{
			Name: name, ReverseName: name + "（反向）", TargetMax: toMax,
			Source: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: from.SpaceID, ProjectID: from.ID, TypeID: "bug", WorkflowIDs: []string{"regular"}},
			Target: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: to.SpaceID, ProjectID: to.ID, TypeID: "bug", WorkflowIDs: []string{"regular"}},
		})
		must(t, err)
		relation, err = crossSpace.AcceptCrossSpaceRelation(ctx, crossSpaceActor(admin), to.SpaceID, relation.ID, relation.Revision)
		must(t, err)
		return relation
	}
	one := 1
	main := createRelation("需求关联迭代", source, iteration, &one)
	fromSource := createRelation("需求所属 Roadmap", source, roadmap, nil)
	// The second hop is deliberately stored in the opposite direction.
	fromIteration := createRelation("Roadmap 下的迭代", roadmap, iteration, nil)
	_, err = crossSpace.ReplaceProjectCrossSpaceFieldBindings(ctx, crossSpaceActor(admin), source.ID, crossspacemodel.ReplaceProjectCrossSpaceFieldBindingsInput{
		Bindings: []crossspacemodel.ProjectCrossSpaceFieldBinding{
			{TypeID: "bug", FieldID: "roadmap", RelationID: fromSource.ID, CandidateScope: &crossspacemodel.CrossSpaceCandidateScope{}},
			{TypeID: "bug", FieldID: "iteration", RelationID: main.ID, CandidateScope: &crossspacemodel.CrossSpaceCandidateScope{
				SharedPath: &crossspacemodel.CrossSpaceCandidateSharedPath{SourceRelationID: fromSource.ID, TargetRelationID: fromIteration.ID},
			}},
		},
	})
	must(t, err)
	newRecord := func(project definitionmodel.Project, title, workflow string) workitemmodel.Record {
		t.Helper()
		record, err := world.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: title, WorkflowID: workflow}, "")
		must(t, err)
		return record
	}
	link := func(actor testworld.Actor, relation crossspacemodel.CrossSpaceRelation, from definitionmodel.Project, anchor workitemmodel.Record, to definitionmodel.Project, peer workitemmodel.Record) (crossspacemodel.CrossSpaceRecordLink, error) {
		t.Helper()
		return crossSpace.CreateCrossSpaceRecordLink(ctx, crossSpaceActor(actor), from.ID, anchor.ID, crossspacemodel.CreateCrossSpaceRecordLinkInput{
			RelationID: relation.ID, TargetProjectID: to.ID, TargetRecordID: peer.ID,
		})
	}
	roadA := newRecord(roadmap, "Roadmap A", "regular")
	roadB := newRecord(roadmap, "Roadmap B", "regular")
	badFlowRoad := newRecord(roadmap, "Roadmap 非指定流程", "hotfix")
	first := newRecord(iteration, "迭代 A1", "regular")
	second := newRecord(iteration, "迭代 A2", "regular")
	other := newRecord(iteration, "迭代 B", "regular")
	for _, candidate := range []workitemmodel.Record{first, second} {
		_, err = link(admin, fromIteration, roadmap, roadA, iteration, candidate)
		must(t, err)
	}
	_, err = link(admin, fromIteration, iteration, other, roadmap, roadB)
	must(t, err)
	form, err := world.WorkItems.CreateRecordForm(ctx, workItemActor(editor), source.ID, "bug")
	must(t, err)
	index := slices.IndexFunc(form.CrossSpaceFields, func(field workitemmodel.RecordFormCrossSpaceField) bool { return field.ID == "iteration" })
	if index < 0 || form.CrossSpaceFields[index].PathSourceFieldID != "roadmap" {
		t.Fatalf("create form did not identify its prerequisite field: %+v", form.CrossSpaceFields)
	}
	preview := func(actor testworld.Actor, field string, road workitemmodel.Record, want ...string) {
		t.Helper()
		input := crossspacemodel.CrossSpaceFieldCandidateQueryInput{}
		if road.ID != "" {
			input.SourceLinks = map[string][]crossspacemodel.CrossSpaceFieldValue{field: {{ProjectID: roadmap.ID, RecordID: road.ID}}}
		}
		page, err := crossSpace.CrossSpaceFieldCandidates(ctx, crossSpaceActor(actor), source.ID, "bug", "iteration", input)
		must(t, err)
		ids := make([]string, 0, len(page.Items))
		for _, item := range page.Items {
			ids = append(ids, item.ID)
			if !slices.Equal(item.PathSourceRelationIDs, []string{fromSource.ID}) {
				t.Fatalf("candidate did not project its local draft prerequisite: %+v", item)
			}
		}
		slices.Sort(ids)
		slices.Sort(want)
		if !slices.Equal(ids, want) || page.NextCursor != "" {
			t.Fatalf("preview IDs = %v, want %v, next %q", ids, want, page.NextCursor)
		}
	}
	preview(editor, "", workitemmodel.Record{})
	preview(editor, "unbound", roadA)
	preview(editor, "iteration", roadA)
	preview(editor, "roadmap", badFlowRoad)
	preview(editor, "roadmap", roadA, first.ID, second.ID)
	preview(editor, "roadmap", roadB, other.ID)
	page, err := crossSpace.CrossSpaceFieldCandidates(ctx, crossSpaceActor(editor), source.ID, "bug", "iteration", crossspacemodel.CrossSpaceFieldCandidateQueryInput{
		Limit: 1, SourceLinks: map[string][]crossspacemodel.CrossSpaceFieldValue{"roadmap": {{ProjectID: roadmap.ID, RecordID: roadA.ID}}},
	})
	must(t, err)
	if len(page.Items) != 1 || page.NextCursor == "" {
		t.Fatalf("could not page within Roadmap A: %+v", page)
	}
	_, err = crossSpace.CrossSpaceFieldCandidates(ctx, crossSpaceActor(editor), source.ID, "bug", "iteration", crossspacemodel.CrossSpaceFieldCandidateQueryInput{
		Limit: 1, Cursor: page.NextCursor, SourceLinks: map[string][]crossspacemodel.CrossSpaceFieldValue{"roadmap": {{ProjectID: roadmap.ID, RecordID: roadB.ID}}},
	})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")

	create := workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "包含路径的原子创建", CrossSpaceFieldValues: map[string][]crossspacemodel.CrossSpaceFieldValue{
		"roadmap":   {{ProjectID: roadmap.ID, RecordID: roadA.ID}},
		"iteration": {{ProjectID: iteration.ID, RecordID: other.ID}},
	}}
	_, err = world.WorkItems.CreateWorkItem(ctx, workItemActor(editor), source.ID, create, "")
	requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
	var count int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM records WHERE (tenant_id, project_id, title) = ($1, $2, $3)`,
		admin.TenantID, source.ID, create.Title).Scan(&count))
	if count != 0 {
		t.Fatal("failed path did not roll back its new record")
	}
	create.CrossSpaceFieldValues["iteration"][0].RecordID = first.ID
	anchor, err := world.WorkItems.CreateWorkItem(ctx, workItemActor(editor), source.ID, create, "")
	must(t, err)
	create.Title = "到达上限后的路径校验"
	_, err = world.WorkItems.CreateWorkItem(ctx, workItemActor(editor), source.ID, create, "")
	requireDomainError(t, err, http.StatusConflict, "relation_limit")
	create.CrossSpaceFieldValues["roadmap"][0].RecordID = roadB.ID
	_, err = world.WorkItems.CreateWorkItem(ctx, workItemActor(editor), source.ID, create, "")
	requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
	create.CrossSpaceFieldValues["roadmap"][0].RecordID = roadA.ID
	badAnchor := newRecord(source, "没有路径的需求", "regular")
	_, err = link(editor, main, iteration, other, source, anchor)
	requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
	_, err = link(editor, main, source, badAnchor, iteration, first)
	requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
	actual, err := crossSpace.ListCrossSpaceLinkCandidates(ctx, crossSpaceActor(editor), iteration.ID, second.ID, crossspacemodel.CrossSpaceCandidateQueryInput{RelationID: main.ID})
	must(t, err)
	if len(actual.Items) != 1 || actual.Items[0].ID != anchor.ID || len(actual.Items[0].PathSourceRelationIDs) != 0 {
		t.Fatalf("reverse candidate query did not apply source scope: %+v", actual)
	}
	_, err = world.Definition.SetProjectMember(ctx, definitionActor(admin), roadmap.ID, editor.MemberID, "viewer")
	must(t, err)
	preview(editor, "roadmap", roadA)
	actual, err = crossSpace.ListCrossSpaceLinkCandidates(ctx, crossSpaceActor(editor), iteration.ID, second.ID, crossspacemodel.CrossSpaceCandidateQueryInput{RelationID: main.ID})
	must(t, err)
	if len(actual.Items) != 1 || actual.Items[0].ID != anchor.ID {
		t.Fatalf("an existing path must be usable with mediator read access: %+v", actual)
	}
	must(t, world.Definition.RemoveProjectMember(ctx, definitionActor(admin), roadmap.ID, editor.MemberID))
	actual, err = crossSpace.ListCrossSpaceLinkCandidates(ctx, crossSpaceActor(editor), iteration.ID, second.ID, crossspacemodel.CrossSpaceCandidateQueryInput{RelationID: main.ID})
	must(t, err)
	if len(actual.Items) != 0 {
		t.Fatalf("a mediator without a project grant was used as proof: %+v", actual)
	}
	_, err = link(editor, main, source, anchor, iteration, second)
	requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
	_, err = world.Definition.SetProjectMember(ctx, definitionActor(admin), roadmap.ID, editor.MemberID, "editor")
	must(t, err)

	cycleBindings, err := crossSpace.ReplaceProjectCrossSpaceFieldBindings(ctx, crossSpaceActor(admin), source.ID, crossspacemodel.ReplaceProjectCrossSpaceFieldBindingsInput{
		ExpectedRevision: 1,
		Bindings: []crossspacemodel.ProjectCrossSpaceFieldBinding{
			{TypeID: "bug", FieldID: "roadmap", RelationID: fromSource.ID, CandidateScope: &crossspacemodel.CrossSpaceCandidateScope{
				SharedPath: &crossspacemodel.CrossSpaceCandidateSharedPath{SourceRelationID: main.ID, TargetRelationID: fromIteration.ID},
			}},
			{TypeID: "bug", FieldID: "iteration", RelationID: main.ID, CandidateScope: &crossspacemodel.CrossSpaceCandidateScope{}},
		},
	})
	must(t, err)
	preview(editor, "roadmap", roadA)
	create.Title = "不能通过同批次循环自证"
	_, err = world.WorkItems.CreateWorkItem(ctx, workItemActor(editor), source.ID, create, "")
	requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
	_, err = crossSpace.ReplaceProjectCrossSpaceFieldBindings(ctx, crossSpaceActor(admin), source.ID, crossspacemodel.ReplaceProjectCrossSpaceFieldBindingsInput{
		ExpectedRevision: cycleBindings.Revision,
		Bindings: []crossspacemodel.ProjectCrossSpaceFieldBinding{
			{TypeID: "bug", FieldID: "roadmap", RelationID: fromSource.ID, CandidateScope: &crossspacemodel.CrossSpaceCandidateScope{}},
			{TypeID: "bug", FieldID: "iteration", RelationID: main.ID, CandidateScope: &crossspacemodel.CrossSpaceCandidateScope{}},
		},
	})
	must(t, err)

	writeOnly := installLinkTestApplication(t, world, admin, source, "只写路径应用", "editor", []string{openplatformbiz.ApplicationScopeWorkItemsWrite})
	for _, project := range []definitionmodel.Project{iteration, roadmap} {
		_, err = world.OpenPlatform.PutApplicationProjectGrant(ctx, actorSubject(admin), admin.RequestID, writeOnly.Installation.ID, project.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "editor", AutomationAssign: false})
		must(t, err)
	}
	writeApp := issueEventTestPrincipal(t, world, writeOnly, nil)
	_, err = link(writeApp, main, source, anchor, iteration, second)
	requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
	_, err = link(writeApp, fromSource, source, badAnchor, roadmap, roadA)
	must(t, err)

	readWrite := installLinkTestApplication(t, world, admin, source, "读写路径应用", "editor",
		[]string{openplatformbiz.ApplicationScopeWorkItemsRead, openplatformbiz.ApplicationScopeWorkItemsWrite})
	_, err = world.OpenPlatform.PutApplicationProjectGrant(ctx, actorSubject(admin), admin.RequestID, readWrite.Installation.ID, iteration.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "editor", AutomationAssign: false})
	must(t, err)
	app := issueEventTestPrincipal(t, world, readWrite, nil)
	_, err = link(app, main, source, anchor, iteration, second)
	requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
	_, err = world.OpenPlatform.PutApplicationProjectGrant(ctx, actorSubject(admin), admin.RequestID, readWrite.Installation.ID, roadmap.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "viewer", AutomationAssign: false})
	must(t, err)
	secondLink, err := link(app, main, iteration, second, source, anchor)
	must(t, err)

	// The opposite project's policy can use a different local draft field as proof.
	secondSourceHop := createRelation("需求次级 Roadmap", source, roadmap, nil)
	currentSource, err := crossSpace.ProjectCrossSpaceFieldBindings(ctx, crossSpaceActor(admin), source.ID)
	must(t, err)
	_, err = crossSpace.ReplaceProjectCrossSpaceFieldBindings(ctx, crossSpaceActor(admin), source.ID, crossspacemodel.ReplaceProjectCrossSpaceFieldBindingsInput{
		ExpectedRevision: currentSource.Revision,
		Bindings: append(currentSource.Bindings, crossspacemodel.ProjectCrossSpaceFieldBinding{
			TypeID: "bug", FieldID: "secondary-roadmap", RelationID: secondSourceHop.ID, CandidateScope: &crossspacemodel.CrossSpaceCandidateScope{},
		}),
	})
	must(t, err)
	reciprocal, err := crossSpace.ReplaceProjectCrossSpaceFieldBindings(ctx, crossSpaceActor(admin), iteration.ID, crossspacemodel.ReplaceProjectCrossSpaceFieldBindingsInput{
		Bindings: []crossspacemodel.ProjectCrossSpaceFieldBinding{{TypeID: "bug", FieldID: "demand", RelationID: main.ID,
			CandidateScope: &crossspacemodel.CrossSpaceCandidateScope{SharedPath: &crossspacemodel.CrossSpaceCandidateSharedPath{
				SourceRelationID: fromIteration.ID, TargetRelationID: secondSourceHop.ID,
			}},
		}},
	})
	must(t, err)
	preview(editor, "roadmap", roadA)
	dependencies, err := crossSpace.CrossSpaceFieldCandidates(ctx, crossSpaceActor(editor), source.ID, "bug", "iteration", crossspacemodel.CrossSpaceFieldCandidateQueryInput{
		SourceLinks: map[string][]crossspacemodel.CrossSpaceFieldValue{
			"roadmap":           {{ProjectID: roadmap.ID, RecordID: roadA.ID}},
			"secondary-roadmap": {{ProjectID: roadmap.ID, RecordID: roadA.ID}},
		},
	})
	must(t, err)
	if len(dependencies.Items) != 2 {
		t.Fatalf("both path scopes should match with both draft prerequisites: %+v", dependencies)
	}
	wantDependencies := []string{fromSource.ID, secondSourceHop.ID}
	slices.Sort(wantDependencies)
	for _, item := range dependencies.Items {
		if !slices.Equal(item.PathSourceRelationIDs, wantDependencies) {
			t.Fatalf("candidate did not project both authorized local draft dependencies: %+v, want %v", item, wantDependencies)
		}
	}
	_, err = crossSpace.ReplaceProjectCrossSpaceFieldBindings(ctx, crossSpaceActor(admin), iteration.ID, crossspacemodel.ReplaceProjectCrossSpaceFieldBindingsInput{
		ExpectedRevision: reciprocal.Revision,
		Bindings: []crossspacemodel.ProjectCrossSpaceFieldBinding{{TypeID: "bug", FieldID: "demand", RelationID: main.ID,
			CandidateScope: &crossspacemodel.CrossSpaceCandidateScope{}},
		},
	})
	must(t, err)

	privateDraft := readProjectDefinition(t, world, admin, roadmap.ID)
	privateDraft.Types[0].Visibility = "participants"
	_, err = publishProjectDefinition(ctx, world.Definition, admin, roadmap.ID, privateDraft)
	must(t, err)
	preview(editor, "roadmap", roadA)
	_, err = link(app, main, source, badAnchor, iteration, second)
	requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
	_, err = crossSpace.RevokeCrossSpaceRelation(ctx, crossSpaceActor(admin), roadmap.SpaceID, fromSource.ID, fromSource.Revision)
	must(t, err)
	preview(editor, "roadmap", roadA)
	_, err = link(editor, main, source, badAnchor, iteration, second)
	requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
	replay, err := link(app, main, iteration, second, source, anchor)
	must(t, err)
	if replay.ID != secondLink.ID {
		t.Fatalf("existing main edge replay changed after revoking the prerequisite: %+v", replay)
	}
	must(t, crossSpace.DeleteCrossSpaceRecordLink(ctx, crossSpaceActor(editor), source.ID, anchor.ID, secondLink.ID))
}
