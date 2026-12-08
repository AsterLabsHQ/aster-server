package store_test

import (
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
)

func TestCrossSpaceCandidateSharedPathOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.CrossSpaceStoreForTest(db)
	crossSpace := store.CrossSpaceServiceForTest(repo)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	sourceSpace, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "需求空间")
	must(t, err)
	draft := sampleProjectDefinition()
	draft.Revision = 1
	draft.Types[0].CrossSpaceFields = []store.ProjectCrossSpaceFieldDefinition{
		{ID: "roadmap", Name: "所属 Roadmap", Contexts: []string{"create", "detail"}, WorkflowIDs: []string{"regular"}},
		{ID: "iteration", Name: "迭代", Contexts: []string{"create", "detail"}, WorkflowIDs: []string{"regular"}},
		{ID: "secondary-roadmap", Name: "次级 Roadmap", Contexts: []string{"create", "detail"}, WorkflowIDs: []string{"regular"}},
	}
	release := publishDefinitionFixture(t, repo, admin, sourceSpace.ID, draft)
	source, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{
		Name: "需求", SpaceID: sourceSpace.ID}, release.Revision)
	must(t, err)
	roadmap := createLinkTestProject(t, repo, admin, "Roadmap 项目")
	iterationSpace, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "迭代空间")
	must(t, err)
	iterationDraft := sampleProjectDefinition()
	iterationDraft.Revision = 1
	iterationDraft.Types[0].CrossSpaceFields = []store.ProjectCrossSpaceFieldDefinition{
		{ID: "demand", Name: "所属需求", Contexts: []string{"create", "detail"}, WorkflowIDs: []string{"regular"}},
	}
	iterationRelease := publishDefinitionFixture(t, repo, admin, iterationSpace.ID, iterationDraft)
	iteration, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{
		Name: "迭代项目", SpaceID: iterationSpace.ID}, iterationRelease.Revision)
	must(t, err)
	for _, project := range []store.Project{source, roadmap, iteration} {
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
		must(t, err)
	}
	createRelation := func(name string, from, to store.Project, toMax *int) store.CrossSpaceRelation {
		t.Helper()
		relation, err := crossSpace.CreateCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(admin), from.SpaceID, store.CreateCrossSpaceRelationInput{
			Name: name, ReverseName: name + "（反向）", TargetMax: toMax,
			Source: store.CrossSpaceRelationEndpoint{SpaceID: from.SpaceID, ProjectID: from.ID, TypeID: "bug", WorkflowIDs: []string{"regular"}},
			Target: store.CrossSpaceRelationEndpoint{SpaceID: to.SpaceID, ProjectID: to.ID, TypeID: "bug", WorkflowIDs: []string{"regular"}},
		})
		must(t, err)
		relation, err = crossSpace.AcceptCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(admin), to.SpaceID, relation.ID, relation.Revision)
		must(t, err)
		return relation
	}
	one := 1
	main := createRelation("需求关联迭代", source, iteration, &one)
	fromSource := createRelation("需求所属 Roadmap", source, roadmap, nil)
	// The second hop is deliberately stored in the opposite direction.
	fromIteration := createRelation("Roadmap 下的迭代", roadmap, iteration, nil)
	_, err = crossSpace.ReplaceProjectCrossSpaceFieldBindings(ctx, store.CrossSpaceActorForTest(admin), source.ID, store.ReplaceProjectCrossSpaceFieldBindingsInput{
		Bindings: []store.ProjectCrossSpaceFieldBinding{
			{TypeID: "bug", FieldID: "roadmap", RelationID: fromSource.ID},
			{TypeID: "bug", FieldID: "iteration", RelationID: main.ID, CandidateScope: &store.CrossSpaceCandidateScope{
				SharedPath: &store.CrossSpaceCandidateSharedPath{SourceRelationID: fromSource.ID, TargetRelationID: fromIteration.ID},
			}},
		},
	})
	must(t, err)
	newRecord := func(project store.Project, title, workflow string) store.Record {
		t.Helper()
		record, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "bug", Title: title, WorkflowID: workflow}, "")
		must(t, err)
		return record
	}
	link := func(actor store.Principal, relation store.CrossSpaceRelation, from store.Project, anchor store.Record, to store.Project, peer store.Record) (store.CrossSpaceRecordLink, error) {
		t.Helper()
		return crossSpace.CreateCrossSpaceRecordLink(ctx, store.CrossSpaceActorForTest(actor), from.ID, anchor.ID, store.CreateCrossSpaceRecordLinkInput{
			RelationID: relation.ID, TargetProjectID: to.ID, TargetRecordID: peer.ID,
		})
	}
	roadA := newRecord(roadmap, "Roadmap A", "regular")
	roadB := newRecord(roadmap, "Roadmap B", "regular")
	badFlowRoad := newRecord(roadmap, "Roadmap 非指定流程", "hotfix")
	first := newRecord(iteration, "迭代 A1", "regular")
	second := newRecord(iteration, "迭代 A2", "regular")
	other := newRecord(iteration, "迭代 B", "regular")
	for _, candidate := range []store.Record{first, second} {
		_, err = link(admin, fromIteration, roadmap, roadA, iteration, candidate)
		must(t, err)
	}
	_, err = link(admin, fromIteration, iteration, other, roadmap, roadB)
	must(t, err)
	form, err := readWorkItemCreateRecordForm(repo, ctx, editor, source.ID, "bug")
	must(t, err)
	index := slices.IndexFunc(form.CrossSpaceFields, func(field store.RecordFormCrossSpaceField) bool { return field.ID == "iteration" })
	if index < 0 || form.CrossSpaceFields[index].PathSourceFieldID != "roadmap" {
		t.Fatalf("create form did not identify its prerequisite field: %+v", form.CrossSpaceFields)
	}
	preview := func(actor store.Principal, field string, road store.Record, want ...string) {
		t.Helper()
		input := store.CrossSpaceFieldCandidateQueryInput{}
		if road.ID != "" {
			input.SourceLinks = map[string][]store.CrossSpaceFieldValue{field: {{ProjectID: roadmap.ID, RecordID: road.ID}}}
		}
		page, err := crossSpace.CrossSpaceFieldCandidates(ctx, store.CrossSpaceActorForTest(actor), source.ID, "bug", "iteration", input)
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
	preview(editor, "", store.Record{})
	preview(editor, "unbound", roadA)
	preview(editor, "iteration", roadA)
	preview(editor, "roadmap", badFlowRoad)
	preview(editor, "roadmap", roadA, first.ID, second.ID)
	preview(editor, "roadmap", roadB, other.ID)
	page, err := crossSpace.CrossSpaceFieldCandidates(ctx, store.CrossSpaceActorForTest(editor), source.ID, "bug", "iteration", store.CrossSpaceFieldCandidateQueryInput{
		Limit: 1, SourceLinks: map[string][]store.CrossSpaceFieldValue{"roadmap": {{ProjectID: roadmap.ID, RecordID: roadA.ID}}},
	})
	must(t, err)
	if len(page.Items) != 1 || page.NextCursor == "" {
		t.Fatalf("could not page within Roadmap A: %+v", page)
	}
	_, err = crossSpace.CrossSpaceFieldCandidates(ctx, store.CrossSpaceActorForTest(editor), source.ID, "bug", "iteration", store.CrossSpaceFieldCandidateQueryInput{
		Limit: 1, Cursor: page.NextCursor, SourceLinks: map[string][]store.CrossSpaceFieldValue{"roadmap": {{ProjectID: roadmap.ID, RecordID: roadB.ID}}},
	})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")

	create := store.CreateRecordInput{TypeID: "bug", Title: "包含路径的原子创建", CrossSpaceFieldValues: map[string][]store.CrossSpaceFieldValue{
		"roadmap":   {{ProjectID: roadmap.ID, RecordID: roadA.ID}},
		"iteration": {{ProjectID: iteration.ID, RecordID: other.ID}},
	}}
	_, err = createRecordForTest(repo, ctx, editor, source.ID, create, "")
	requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
	var count int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM records WHERE (tenant_id, project_id, title) = ($1, $2, $3)`,
		admin.TenantID, source.ID, create.Title).Scan(&count))
	if count != 0 {
		t.Fatal("failed path did not roll back its new record")
	}
	create.CrossSpaceFieldValues["iteration"][0].RecordID = first.ID
	anchor, err := createRecordForTest(repo, ctx, editor, source.ID, create, "")
	must(t, err)
	create.Title = "到达上限后的路径校验"
	_, err = createRecordForTest(repo, ctx, editor, source.ID, create, "")
	requireDomainError(t, err, http.StatusConflict, "relation_limit")
	create.CrossSpaceFieldValues["roadmap"][0].RecordID = roadB.ID
	_, err = createRecordForTest(repo, ctx, editor, source.ID, create, "")
	requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
	create.CrossSpaceFieldValues["roadmap"][0].RecordID = roadA.ID
	badAnchor := newRecord(source, "没有路径的需求", "regular")
	_, err = link(editor, main, iteration, other, source, anchor)
	requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
	_, err = link(editor, main, source, badAnchor, iteration, first)
	requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
	actual, err := crossSpace.ListCrossSpaceLinkCandidates(ctx, store.CrossSpaceActorForTest(editor), iteration.ID, second.ID, store.CrossSpaceCandidateQueryInput{RelationID: main.ID})
	must(t, err)
	if len(actual.Items) != 1 || actual.Items[0].ID != anchor.ID || len(actual.Items[0].PathSourceRelationIDs) != 0 {
		t.Fatalf("reverse candidate query did not apply source scope: %+v", actual)
	}
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), roadmap.ID, editor.MemberID, "viewer")
	must(t, err)
	preview(editor, "roadmap", roadA)
	actual, err = crossSpace.ListCrossSpaceLinkCandidates(ctx, store.CrossSpaceActorForTest(editor), iteration.ID, second.ID, store.CrossSpaceCandidateQueryInput{RelationID: main.ID})
	must(t, err)
	if len(actual.Items) != 1 || actual.Items[0].ID != anchor.ID {
		t.Fatalf("an existing path must be usable with mediator read access: %+v", actual)
	}
	must(t, definitionServiceForTest(repo).RemoveProjectMember(ctx, definitionActorForTest(admin), roadmap.ID, editor.MemberID))
	actual, err = crossSpace.ListCrossSpaceLinkCandidates(ctx, store.CrossSpaceActorForTest(editor), iteration.ID, second.ID, store.CrossSpaceCandidateQueryInput{RelationID: main.ID})
	must(t, err)
	if len(actual.Items) != 0 {
		t.Fatalf("a mediator without a project grant was used as proof: %+v", actual)
	}
	_, err = link(editor, main, source, anchor, iteration, second)
	requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), roadmap.ID, editor.MemberID, "editor")
	must(t, err)

	cycleBindings, err := crossSpace.ReplaceProjectCrossSpaceFieldBindings(ctx, store.CrossSpaceActorForTest(admin), source.ID, store.ReplaceProjectCrossSpaceFieldBindingsInput{
		ExpectedRevision: 1,
		Bindings: []store.ProjectCrossSpaceFieldBinding{
			{TypeID: "bug", FieldID: "roadmap", RelationID: fromSource.ID, CandidateScope: &store.CrossSpaceCandidateScope{
				SharedPath: &store.CrossSpaceCandidateSharedPath{SourceRelationID: main.ID, TargetRelationID: fromIteration.ID},
			}},
			{TypeID: "bug", FieldID: "iteration", RelationID: main.ID},
		},
	})
	must(t, err)
	preview(editor, "roadmap", roadA)
	create.Title = "不能通过同批次循环自证"
	_, err = createRecordForTest(repo, ctx, editor, source.ID, create, "")
	requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
	_, err = crossSpace.ReplaceProjectCrossSpaceFieldBindings(ctx, store.CrossSpaceActorForTest(admin), source.ID, store.ReplaceProjectCrossSpaceFieldBindingsInput{
		ExpectedRevision: cycleBindings.Revision,
		Bindings: []store.ProjectCrossSpaceFieldBinding{
			{TypeID: "bug", FieldID: "roadmap", RelationID: fromSource.ID, CandidateScope: &store.CrossSpaceCandidateScope{}},
			{TypeID: "bug", FieldID: "iteration", RelationID: main.ID},
		},
	})
	must(t, err)

	writeOnly := installLinkTestApplication(t, repo, admin, source, "只写路径应用", "editor", []string{store.ApplicationScopeWorkItemsWrite})
	for _, project := range []store.Project{iteration, roadmap} {
		_, err = openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, writeOnly.Installation.ID, project.ID, "editor")
		must(t, err)
	}
	writeApp := issueEventTestPrincipal(t, repo, writeOnly, nil)
	_, err = link(writeApp, main, source, anchor, iteration, second)
	requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
	_, err = link(writeApp, fromSource, source, badAnchor, roadmap, roadA)
	must(t, err)

	readWrite := installLinkTestApplication(t, repo, admin, source, "读写路径应用", "editor",
		[]string{store.ApplicationScopeWorkItemsRead, store.ApplicationScopeWorkItemsWrite})
	_, err = openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, readWrite.Installation.ID, iteration.ID, "editor")
	must(t, err)
	app := issueEventTestPrincipal(t, repo, readWrite, nil)
	_, err = link(app, main, source, anchor, iteration, second)
	requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
	_, err = openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, readWrite.Installation.ID, roadmap.ID, "viewer")
	must(t, err)
	secondLink, err := link(app, main, iteration, second, source, anchor)
	must(t, err)

	// The opposite project's policy can use a different local draft field as proof.
	secondSourceHop := createRelation("需求次级 Roadmap", source, roadmap, nil)
	currentSource, err := crossSpace.ProjectCrossSpaceFieldBindings(ctx, store.CrossSpaceActorForTest(admin), source.ID)
	must(t, err)
	_, err = crossSpace.ReplaceProjectCrossSpaceFieldBindings(ctx, store.CrossSpaceActorForTest(admin), source.ID, store.ReplaceProjectCrossSpaceFieldBindingsInput{
		ExpectedRevision: currentSource.Revision,
		Bindings: append(currentSource.Bindings, store.ProjectCrossSpaceFieldBinding{
			TypeID: "bug", FieldID: "secondary-roadmap", RelationID: secondSourceHop.ID,
		}),
	})
	must(t, err)
	reciprocal, err := crossSpace.ReplaceProjectCrossSpaceFieldBindings(ctx, store.CrossSpaceActorForTest(admin), iteration.ID, store.ReplaceProjectCrossSpaceFieldBindingsInput{
		Bindings: []store.ProjectCrossSpaceFieldBinding{{TypeID: "bug", FieldID: "demand", RelationID: main.ID,
			CandidateScope: &store.CrossSpaceCandidateScope{SharedPath: &store.CrossSpaceCandidateSharedPath{
				SourceRelationID: fromIteration.ID, TargetRelationID: secondSourceHop.ID,
			}},
		}},
	})
	must(t, err)
	preview(editor, "roadmap", roadA)
	dependencies, err := crossSpace.CrossSpaceFieldCandidates(ctx, store.CrossSpaceActorForTest(editor), source.ID, "bug", "iteration", store.CrossSpaceFieldCandidateQueryInput{
		SourceLinks: map[string][]store.CrossSpaceFieldValue{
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
	_, err = crossSpace.ReplaceProjectCrossSpaceFieldBindings(ctx, store.CrossSpaceActorForTest(admin), iteration.ID, store.ReplaceProjectCrossSpaceFieldBindingsInput{
		ExpectedRevision: reciprocal.Revision,
		Bindings: []store.ProjectCrossSpaceFieldBinding{{TypeID: "bug", FieldID: "demand", RelationID: main.ID,
			CandidateScope: &store.CrossSpaceCandidateScope{}},
		},
	})
	must(t, err)

	privateDraft, err := definitionFixtureDraft(ctx, repo, admin, roadmap.SpaceID)
	must(t, err)
	privateDraft.Types[0].Visibility = "participants"
	privateRelease := publishDefinitionFixture(t, repo, admin, roadmap.SpaceID, privateDraft)
	_, err = publishDefinitionFixtureToProject(ctx, repo, admin, roadmap.ID, 1, privateRelease.Revision)
	must(t, err)
	preview(editor, "roadmap", roadA)
	_, err = link(app, main, source, badAnchor, iteration, second)
	requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
	_, err = crossSpace.RevokeCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(admin), roadmap.SpaceID, fromSource.ID, fromSource.Revision)
	must(t, err)
	preview(editor, "roadmap", roadA)
	_, err = link(editor, main, source, badAnchor, iteration, second)
	requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
	replay, err := link(app, main, iteration, second, source, anchor)
	must(t, err)
	if replay.ID != secondLink.ID {
		t.Fatalf("existing main edge replay changed after revoking the prerequisite: %+v", replay)
	}
	must(t, crossSpace.DeleteCrossSpaceRecordLink(ctx, store.CrossSpaceActorForTest(editor), source.ID, anchor.ID, secondLink.ID))
}
