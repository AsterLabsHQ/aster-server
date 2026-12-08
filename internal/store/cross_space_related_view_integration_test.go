package store_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/openplatformfixture"
	"ones.local/backend/internal/testworld/workitemfixture"
)

const primaryCrossSpaceViewSource = "primary"

func TestCrossSpaceRelatedViewOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.CrossSpaceStoreForTest(db)
	crossSpace := store.CrossSpaceServiceForTest(repo)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	reviewer := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	viewer := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, admin.TenantID, admin.MemberID))

	const viewID, fieldID, restrictedID = "peer-view", "delivery-field", "reviewer-only-peer-view"
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "跨空间视图来源")
	must(t, err)
	definition := sampleProjectDefinition()
	definition.Revision = 1
	kind := &definition.Types[0]
	kind.DetailFormID = "bug-detail"
	kind.DetailFormVariants = []store.ProjectDetailFormVariant{{FormID: "qa-detail", RoleIDs: []string{"qa"}}}
	kind.CrossSpaceFields = []store.ProjectCrossSpaceFieldDefinition{{ID: fieldID, Name: "可复用的交付关系", Contexts: []string{"detail"}, WorkflowIDs: []string{"regular"}}}
	view := store.ProjectDetailRelatedView{ID: viewID, Name: "交付项目工作项",
		Sources: []store.ProjectDetailRelatedViewSource{
			{ID: primaryCrossSpaceViewSource, Name: "交付", CrossSpaceFieldID: fieldID},
			{ID: "same-slot", Name: "交付副本", CrossSpaceFieldID: fieldID},
		},
		Columns: []store.ProjectRelatedViewColumn{{Kind: "title"}, {Kind: "project"}, {Kind: "type"}, {Kind: "status"}}}
	restricted := view
	restricted.ID = restrictedID
	definition.Forms = append(definition.Forms,
		crossSpaceViewDetailForm("bug-detail", view), crossSpaceViewDetailForm("qa-detail", view, restricted))
	release := publishDefinitionFixture(t, repo, admin, space.ID, definition)
	source, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "项目配置实例", SpaceID: space.ID}, release.Revision)
	must(t, err)

	peerSpace, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "跨空间视图对端")
	must(t, err)
	peerDefinition := sampleProjectDefinition()
	peerDefinition.Revision = 1
	peerDefinition.Types[0].Name = "对端交付件"
	peerDefinition.Workflows[0].Statuses[0].Name = "对端等待验收"
	// A relation connects two projects, so an invisible related row comes from a visibility rule in the peer project.
	peerDefinition.Types[0].VisibilityRules = []store.WorkItemVisibilityRule{{ID: "confidential", Name: "保密交付", Match: "all",
		Participants: true, Conditions: []store.WorkItemVisibilityCondition{{FieldID: "evidence", Operator: "equals", Value: json.RawMessage(`"保密"`)}}}}
	peerRelease := publishDefinitionFixture(t, repo, admin, peerSpace.ID, peerDefinition)
	newPeer := func(name string, revision int64) store.Project {
		t.Helper()
		project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: name, SpaceID: peerSpace.ID}, revision)
		must(t, err)
		for _, actor := range []store.Principal{viewer, reviewer} {
			_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, actor.MemberID, "viewer")
			must(t, err)
		}
		return project
	}
	firstPeer := newPeer("北区项目", peerRelease.Revision)
	for _, actor := range []store.Principal{viewer, reviewer} {
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), source.ID, actor.MemberID, "viewer")
		must(t, err)
	}
	create := func(project store.Project, title, workflow string, roles map[string][]string) store.Record {
		t.Helper()
		item, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "bug", Title: title, WorkflowID: workflow, RoleAssignments: roles}, "")
		must(t, err)
		return item
	}
	anchor := create(source, "需求交付", "regular", map[string][]string{"qa": {reviewer.MemberID}})
	first := create(firstPeer, "北区交付", "regular", nil)
	second := create(firstPeer, "北区第二交付", "regular", nil)
	private, err := createRecordForTest(repo, ctx, admin, firstPeer.ID, store.CreateRecordInput{TypeID: "bug", Title: "未授权交付", WorkflowID: "regular",
		Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"保密"`)}}, "")
	must(t, err)
	otherPeer := create(firstPeer, "非当前关系交付", "regular", nil)

	left := store.CrossSpaceRelationEndpoint{SpaceID: space.ID, ProjectID: source.ID, TypeID: "bug", WorkflowIDs: []string{"regular"}}
	right := store.CrossSpaceRelationEndpoint{SpaceID: peerSpace.ID, ProjectID: firstPeer.ID, TypeID: "bug"}
	makeRelation := func(name string, from, to store.CrossSpaceRelationEndpoint) store.CrossSpaceRelation {
		t.Helper()
		invitation, err := crossSpace.CreateCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(admin), from.SpaceID, store.CreateCrossSpaceRelationInput{
			Name: name, ReverseName: "对端" + name, Source: from, Target: to,
		})
		must(t, err)
		relation, err := crossSpace.AcceptCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(admin), to.SpaceID, invitation.ID, invitation.Revision)
		must(t, err)
		return relation
	}
	relation := makeRelation("交付事项", left, right)
	other := makeRelation("验收事项", right, left)
	link := func(project store.Project, record store.Record, peer store.Project, target store.Record, relationID string) store.CrossSpaceRecordLink {
		t.Helper()
		row, err := crossSpace.CreateCrossSpaceRecordLink(ctx, store.CrossSpaceActorForTest(admin), project.ID, record.ID, store.CreateCrossSpaceRecordLinkInput{
			RelationID: relationID, TargetProjectID: peer.ID, TargetRecordID: target.ID,
		})
		must(t, err)
		return row
	}
	link(source, anchor, firstPeer, first, relation.ID)
	link(source, anchor, firstPeer, second, relation.ID)
	privateLink := link(source, anchor, firstPeer, private, relation.ID)
	unrelated := link(source, anchor, firstPeer, otherPeer, other.ID)
	// Force both a visible unrelated row and an invisible related row to sort before both valid rows.
	for index, edge := range []store.CrossSpaceRecordLink{unrelated, privateLink} {
		id := []string{"00000000-0000-4000-8000-000000000000", "00000000-0000-4000-8000-000000000001"}[index]
		_, err := db.ExecContext(ctx, "UPDATE cross_space_record_links SET id = $1 WHERE tenant_id = $2 AND id = $3", id, admin.TenantID, edge.ID)
		must(t, err)
	}
	bind := func(project store.Project, revision int64, relationID string) store.ProjectCrossSpaceFieldBindings {
		t.Helper()
		result, err := crossSpace.ReplaceProjectCrossSpaceFieldBindings(ctx, store.CrossSpaceActorForTest(admin), project.ID, store.ReplaceProjectCrossSpaceFieldBindingsInput{
			ExpectedRevision: revision, Bindings: []store.ProjectCrossSpaceFieldBinding{{TypeID: "bug", FieldID: fieldID, RelationID: relationID}},
		})
		must(t, err)
		return result
	}
	query := func(actor store.Principal, project store.Project, record store.Record, requestedView, cursor string) store.CrossSpaceLinkPage {
		t.Helper()
		page, err := crossSpace.ListCrossSpaceRecordLinks(ctx, store.CrossSpaceActorForTest(actor), project.ID, record.ID, store.CrossSpaceLinkQueryInput{
			ViewID: requestedView, SourceID: primaryCrossSpaceViewSource, Limit: 1, Cursor: cursor,
		})
		must(t, err)
		return page
	}
	form, err := readWorkItemRecordDetailForm(repo, ctx, viewer, source.ID, anchor.ID)
	must(t, err)
	projected := form.DetailLayout.Tabs[0].RelatedViews[0]
	if len(projected.Sources) != 2 || projected.Sources[0].CrossSpaceFieldID != fieldID ||
		projected.Sources[0].RelationID != "" || projected.Sources[0].Direction != "" {
		t.Fatalf("view lost portable field or exposed its binding: %+v", projected)
	}
	unbound := query(viewer, source, anchor, viewID, "")
	if len(unbound.Items) != 0 || len(unbound.Relations) != 0 || len(unbound.ViewColumns) != 4 {
		t.Fatalf("an unbound view disclosed unrelated edges: %+v", unbound)
	}
	binding := bind(source, 0, relation.ID)
	start := query(viewer, source, anchor, viewID, "")
	next := query(viewer, source, anchor, viewID, start.NextCursor)
	if len(start.Items) != 1 || len(next.Items) != 1 || start.NextCursor == "" || next.NextCursor != "" ||
		start.ConfigRevision != binding.ConfigRevision || len(start.Relations) != 0 || start.SourceID != primaryCrossSpaceViewSource {
		t.Fatalf("unexpected filtered pagination: first=%+v next=%+v", start, next)
	}
	gotIDs := []string{start.Items[0].Record.ID, next.Items[0].Record.ID}
	if !slices.Contains(gotIDs, first.ID) || !slices.Contains(gotIDs, second.ID) {
		t.Fatalf("view exposed an unrelated or private link: %+v", gotIDs)
	}
	for _, row := range append(start.Items, next.Items...) {
		if row.Direction != "outbound" || row.Record.ProjectName == "" || row.Record.TypeName != "对端交付件" ||
			row.Record.StatusLabel != "对端等待验收" {
			t.Fatalf("view used source metadata or wrong direction: %+v", row)
		}
	}
	_, err = crossSpace.ListCrossSpaceRecordLinks(ctx, store.CrossSpaceActorForTest(reviewer), source.ID, anchor.ID, store.CrossSpaceLinkQueryInput{ViewID: viewID, SourceID: primaryCrossSpaceViewSource, Cursor: start.NextCursor})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	_, err = crossSpace.ListCrossSpaceRecordLinks(ctx, store.CrossSpaceActorForTest(viewer), source.ID, anchor.ID, store.CrossSpaceLinkQueryInput{ViewID: viewID, SourceID: "same-slot", Cursor: start.NextCursor})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	_, err = crossSpace.ListCrossSpaceRecordLinks(ctx, store.CrossSpaceActorForTest(viewer), source.ID, anchor.ID, store.CrossSpaceLinkQueryInput{ViewID: viewID})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_view_id")
	_, err = crossSpace.ListCrossSpaceRecordLinks(ctx, store.CrossSpaceActorForTest(viewer), source.ID, anchor.ID, store.CrossSpaceLinkQueryInput{ViewID: restrictedID, SourceID: primaryCrossSpaceViewSource})
	requireDomainError(t, err, http.StatusNotFound, "record_link_view_not_found")
	if restricted := query(reviewer, source, anchor, restrictedID, ""); len(restricted.Items) != 1 {
		t.Fatalf("selected detail form did not expose its configured view: %+v", restricted)
	}
	_, err = workItemServiceForTest(repo).ListRecordLinks(ctx, workItemActorForTest(viewer), source.ID, anchor.ID, workitemfixture.RecordLinkQueryInput{ViewID: viewID, SourceID: primaryCrossSpaceViewSource})
	requireDomainError(t, err, http.StatusNotFound, "record_link_view_not_found")
	must(t, definitionServiceForTest(repo).RemoveProjectMember(ctx, definitionActorForTest(admin), next.Items[0].Record.ProjectID, viewer.MemberID))
	if revoked := query(viewer, source, anchor, viewID, start.NextCursor); len(revoked.Items) != 0 || revoked.NextCursor != "" {
		t.Fatalf("continuation exposed an endpoint after revocation: %+v", revoked)
	}

	appDefinition, err := openPlatformTestService(repo).CreateApplication(ctx, openPlatformSubject(admin), admin.RequestID, openplatformfixture.CreateApplicationInput{Name: "视图读取应用", Scopes: []string{store.ApplicationScopeWorkItemsRead}})
	must(t, err)
	installation, err := openPlatformTestService(repo).InstallApplication(ctx, openPlatformSubject(admin), admin.RequestID, openplatformfixture.InstallApplicationInput{ApplicationID: appDefinition.ID, Scopes: appDefinition.Scopes})
	must(t, err)
	_, err = openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, installation.Installation.ID, source.ID, "viewer")
	must(t, err)
	token, err := openPlatformTestService(repo).IssueApplicationToken(ctx, installation.ClientID, installation.ClientSecret, appDefinition.Scopes)
	must(t, err)
	app, err := resolveOpenPlatformTestPrincipal(ctx, repo, token.AccessToken)
	must(t, err)
	if page := query(app, source, anchor, viewID, ""); len(page.Items) != 0 || page.NextCursor != "" {
		t.Fatalf("application without a grant on the opposite project received its rows: %+v", page)
	}

	// Adopting only layout metadata must still invalidate a continuation.
	priorConfig := query(reviewer, source, anchor, viewID, "").NextCursor
	if priorConfig == "" {
		t.Fatal("layout revision fixture has no continuation")
	}
	draft, err := definitionFixtureDraft(ctx, repo, admin, space.ID)
	must(t, err)
	formIndex := slices.IndexFunc(draft.Forms, func(form store.ProjectForm) bool { return form.ID == "qa-detail" })
	draft.Forms[formIndex].DetailLayout.Tabs[0].RelatedViews[0].Name = "改名后的交付视图"
	updatedRelease := publishDefinitionFixture(t, repo, admin, space.ID, draft)
	_, err = publishDefinitionFixtureToProject(ctx, repo, admin, source.ID, binding.ConfigRevision, updatedRelease.Revision)
	must(t, err)
	_, err = crossSpace.ListCrossSpaceRecordLinks(ctx, store.CrossSpaceActorForTest(reviewer), source.ID, anchor.ID, store.CrossSpaceLinkQueryInput{ViewID: viewID, SourceID: primaryCrossSpaceViewSource, Cursor: priorConfig})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")

	stale := query(reviewer, source, anchor, viewID, "").NextCursor
	if stale == "" {
		t.Fatal("binding revision fixture has no continuation")
	}
	bind(source, binding.Revision, other.ID)
	_, err = crossSpace.ListCrossSpaceRecordLinks(ctx, store.CrossSpaceActorForTest(reviewer), source.ID, anchor.ID, store.CrossSpaceLinkQueryInput{ViewID: viewID, SourceID: primaryCrossSpaceViewSource, Cursor: stale})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	if page := query(reviewer, source, anchor, viewID, ""); len(page.Items) != 1 || page.Items[0].Direction != "inbound" ||
		page.Items[0].Record.ID != otherPeer.ID {
		t.Fatalf("rebinding did not derive the reverse direction: %+v", page)
	}
	link(source, anchor, firstPeer, first, other.ID)
	relationCursor := query(reviewer, source, anchor, viewID, "").NextCursor
	if relationCursor == "" {
		t.Fatal("relation revision fixture has no continuation")
	}
	_, err = crossSpace.RevokeCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(admin), space.ID, other.ID, other.Revision)
	must(t, err)
	_, err = crossSpace.ListCrossSpaceRecordLinks(ctx, store.CrossSpaceActorForTest(reviewer), source.ID, anchor.ID, store.CrossSpaceLinkQueryInput{ViewID: viewID, SourceID: primaryCrossSpaceViewSource, Cursor: relationCursor})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	if page := query(reviewer, source, anchor, viewID, ""); len(page.Items) != 0 || len(page.Relations) != 0 {
		t.Fatalf("revoked relation remained visible: %+v", page)
	}

	template, err := definitionServiceForTest(repo).CreateTemplate(ctx, definitionActorForTest(admin), store.CreateTemplateInput{Name: "可复用跨空间视图", SpaceID: space.ID, DraftOnly: true})
	must(t, err)
	templateDraft, err := definitionServiceForTest(repo).SaveTemplateDraft(ctx, definitionActorForTest(admin), template.ID, store.SaveProjectTemplateDraftInput{
		Name: template.Name, DraftRevision: 1, Definition: &definition,
	})
	must(t, err)
	templateRelease, err := definitionServiceForTest(repo).PublishTemplateDraft(ctx, definitionActorForTest(admin), template.ID, store.PublishProjectTemplateDraftInput{DraftRevision: templateDraft.DraftRevision})
	must(t, err)
	_, err = definitionServiceForTest(repo).CreateProject(ctx, definitionActorForTest(admin), store.CreateProjectInput{
		Name: "模板实例", SpaceID: space.ID, TemplateID: template.ID, TemplateRevision: templateRelease.Revision,
	})
	must(t, err)
}

func crossSpaceViewDetailForm(id string, views ...store.ProjectDetailRelatedView) store.ProjectForm {
	return store.ProjectForm{ID: id, Key: id, Name: id, Context: "detail", TypeID: "bug",
		DetailLayout: &store.ProjectDetailLayout{Tabs: []store.ProjectDetailLayoutTab{{ID: "related", Name: "关联", RelatedViews: views}}},
	}
}
