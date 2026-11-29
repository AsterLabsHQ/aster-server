package store_test

import (
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
)

const primaryCrossSpaceViewSource = "primary"

func TestCrossSpaceRelatedViewOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	reviewer := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	viewer := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	must(t, repo.GrantTenantAdmin(ctx, admin.TenantID, admin.MemberID))

	const viewID, fieldID, restrictedID = "peer-view", "delivery-field", "reviewer-only-peer-view"
	space, err := repo.CreateSpace(ctx, admin, "跨空间视图来源")
	must(t, err)
	definition := sampleSpaceConfiguration()
	definition.Revision = 1
	kind := &definition.Types[0]
	kind.DetailFormID = "bug-detail"
	kind.DetailFormVariants = []store.SpaceDetailFormVariant{{FormID: "qa-detail", RoleIDs: []string{"qa"}}}
	kind.CrossSpaceFields = []store.SpaceCrossSpaceField{{ID: fieldID, Name: "可复用的交付关系", Contexts: []string{"detail"}, WorkflowIDs: []string{"regular"}}}
	view := store.SpaceDetailRelatedView{ID: viewID, Name: "交付项目工作项",
		Sources: []store.SpaceDetailRelatedViewSource{
			{ID: primaryCrossSpaceViewSource, Name: "交付", CrossSpaceFieldID: fieldID},
			{ID: "same-slot", Name: "交付副本", CrossSpaceFieldID: fieldID},
		},
		Columns: []store.SpaceRelatedViewColumn{{Kind: "title"}, {Kind: "project"}, {Kind: "type"}, {Kind: "status"}}}
	restricted := view
	restricted.ID = restrictedID
	definition.Forms = append(definition.Forms,
		crossSpaceViewDetailForm("bug-detail", view), crossSpaceViewDetailForm("qa-detail", view, restricted))
	release := publishAccessPolicyRelease(t, repo, admin, space.ID, definition)
	source, err := repo.CreateProject(ctx, admin, store.CreateProjectInput{Name: "空间配置实例", SpaceID: space.ID, SpaceReleaseRevision: release.Revision})
	must(t, err)

	peerSpace, err := repo.CreateSpace(ctx, admin, "跨空间视图对端")
	must(t, err)
	peerDefinition := sampleSpaceConfiguration()
	peerDefinition.Revision = 1
	peerDefinition.Types[0].Name = "对端交付件"
	peerDefinition.Workflows[0].Statuses[0].Name = "对端等待验收"
	peerRelease := publishAccessPolicyRelease(t, repo, admin, peerSpace.ID, peerDefinition)
	newPeer := func(name string, revision int64) store.Project {
		t.Helper()
		project, err := repo.CreateProject(ctx, admin, store.CreateProjectInput{Name: name, SpaceID: peerSpace.ID, SpaceReleaseRevision: revision})
		must(t, err)
		for _, actor := range []store.Principal{viewer, reviewer} {
			_, err = repo.SetProjectMember(ctx, admin, project.ID, actor.MemberID, "viewer")
			must(t, err)
		}
		return project
	}
	firstPeer, secondPeer := newPeer("北区项目", peerRelease.Revision), newPeer("南区项目", peerRelease.Revision)
	peerDefinition, err = repo.SpaceDraft(ctx, admin, peerSpace.ID)
	must(t, err)
	peerDefinition.Types[0].Visibility = "participants"
	privateRelease := publishAccessPolicyRelease(t, repo, admin, peerSpace.ID, peerDefinition)
	privatePeer := newPeer("参与者项目", privateRelease.Revision)
	for _, actor := range []store.Principal{viewer, reviewer} {
		_, err = repo.SetProjectMember(ctx, admin, source.ID, actor.MemberID, "viewer")
		must(t, err)
	}
	create := func(project store.Project, title, workflow string, roles map[string][]string) store.Record {
		t.Helper()
		item, err := repo.CreateRecord(ctx, admin, project.ID, store.CreateRecordInput{TypeID: "bug", Title: title, WorkflowID: workflow, RoleAssignments: roles}, "")
		must(t, err)
		return item
	}
	anchor := create(source, "需求交付", "regular", map[string][]string{"qa": {reviewer.MemberID}})
	first := create(firstPeer, "北区交付", "regular", nil)
	second := create(secondPeer, "南区交付", "regular", nil)
	private := create(privatePeer, "未授权交付", "regular", nil)
	otherPeer := create(firstPeer, "非当前关系交付", "regular", nil)

	left := store.CrossSpaceRelationEndpoint{SpaceID: space.ID, TypeID: "bug", WorkflowIDs: []string{"regular"}}
	right := store.CrossSpaceRelationEndpoint{SpaceID: peerSpace.ID, TypeID: "bug"}
	makeRelation := func(name string, from, to store.CrossSpaceRelationEndpoint) store.CrossSpaceRelation {
		t.Helper()
		invitation, err := repo.CreateCrossSpaceRelation(ctx, admin, from.SpaceID, store.CreateCrossSpaceRelationInput{
			Name: name, ReverseName: "对端" + name, Source: from, Target: to,
		})
		must(t, err)
		relation, err := repo.AcceptCrossSpaceRelation(ctx, admin, to.SpaceID, invitation.ID, invitation.Revision)
		must(t, err)
		return relation
	}
	relation := makeRelation("交付事项", left, right)
	other := makeRelation("验收事项", right, left)
	link := func(project store.Project, record store.Record, peer store.Project, target store.Record, relationID string) store.CrossSpaceRecordLink {
		t.Helper()
		row, err := repo.CreateCrossSpaceRecordLink(ctx, admin, project.ID, record.ID, store.CreateCrossSpaceRecordLinkInput{
			RelationID: relationID, TargetProjectID: peer.ID, TargetRecordID: target.ID,
		})
		must(t, err)
		return row
	}
	link(source, anchor, firstPeer, first, relation.ID)
	link(source, anchor, secondPeer, second, relation.ID)
	privateLink := link(source, anchor, privatePeer, private, relation.ID)
	unrelated := link(source, anchor, firstPeer, otherPeer, other.ID)
	// Force both a visible unrelated row and an invisible related row to sort before both valid rows.
	for index, edge := range []store.CrossSpaceRecordLink{unrelated, privateLink} {
		id := []string{"00000000-0000-4000-8000-000000000000", "00000000-0000-4000-8000-000000000001"}[index]
		_, err := db.ExecContext(ctx, "UPDATE cross_space_record_links SET id = $1 WHERE tenant_id = $2 AND id = $3", id, admin.TenantID, edge.ID)
		must(t, err)
	}
	bind := func(project store.Project, revision int64, relationID string) store.ProjectCrossSpaceFieldBindings {
		t.Helper()
		result, err := repo.ReplaceProjectCrossSpaceFieldBindings(ctx, admin, project.ID, store.ReplaceProjectCrossSpaceFieldBindingsInput{
			ExpectedRevision: revision, Bindings: []store.ProjectCrossSpaceFieldBinding{{TypeID: "bug", FieldID: fieldID, RelationID: relationID}},
		})
		must(t, err)
		return result
	}
	query := func(actor store.Principal, project store.Project, record store.Record, requestedView, cursor string) store.CrossSpaceLinkPage {
		t.Helper()
		page, err := repo.ListCrossSpaceRecordLinks(ctx, actor, project.ID, record.ID, store.CrossSpaceLinkQueryInput{
			ViewID: requestedView, SourceID: primaryCrossSpaceViewSource, Limit: 1, Cursor: cursor,
		})
		must(t, err)
		return page
	}
	form, err := repo.RecordDetailForm(ctx, viewer, source.ID, anchor.ID)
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
	_, err = repo.ListCrossSpaceRecordLinks(ctx, reviewer, source.ID, anchor.ID, store.CrossSpaceLinkQueryInput{ViewID: viewID, SourceID: primaryCrossSpaceViewSource, Cursor: start.NextCursor})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	_, err = repo.ListCrossSpaceRecordLinks(ctx, viewer, source.ID, anchor.ID, store.CrossSpaceLinkQueryInput{ViewID: viewID, SourceID: "same-slot", Cursor: start.NextCursor})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	_, err = repo.ListCrossSpaceRecordLinks(ctx, viewer, source.ID, anchor.ID, store.CrossSpaceLinkQueryInput{ViewID: viewID})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_view_id")
	_, err = repo.ListCrossSpaceRecordLinks(ctx, viewer, source.ID, anchor.ID, store.CrossSpaceLinkQueryInput{ViewID: restrictedID, SourceID: primaryCrossSpaceViewSource})
	requireDomainError(t, err, http.StatusNotFound, "record_link_view_not_found")
	if restricted := query(reviewer, source, anchor, restrictedID, ""); len(restricted.Items) != 1 {
		t.Fatalf("selected detail form did not expose its configured view: %+v", restricted)
	}
	_, err = repo.ListRecordLinks(ctx, viewer, source.ID, anchor.ID, store.RecordLinkQueryInput{ViewID: viewID, SourceID: primaryCrossSpaceViewSource})
	requireDomainError(t, err, http.StatusNotFound, "record_link_view_not_found")
	must(t, repo.RemoveProjectMember(ctx, admin, next.Items[0].Record.ProjectID, viewer.MemberID))
	if revoked := query(viewer, source, anchor, viewID, start.NextCursor); len(revoked.Items) != 0 || revoked.NextCursor != "" {
		t.Fatalf("continuation exposed an endpoint after revocation: %+v", revoked)
	}

	appDefinition, err := repo.CreateApplication(ctx, admin, store.CreateApplicationInput{Name: "视图读取应用", Scopes: []string{store.ApplicationScopeWorkItemsRead}})
	must(t, err)
	installation, err := repo.InstallApplication(ctx, admin, store.InstallApplicationInput{ApplicationID: appDefinition.ID, Scopes: appDefinition.Scopes})
	must(t, err)
	for _, project := range []store.Project{source, secondPeer} {
		_, err = repo.SetApplicationProjectGrant(ctx, admin, installation.Installation.ID, project.ID, "viewer")
		must(t, err)
	}
	token, err := repo.IssueApplicationToken(ctx, installation.ClientID, installation.ClientSecret, appDefinition.Scopes)
	must(t, err)
	app, err := repo.ResolveApplicationToken(ctx, token.AccessToken)
	must(t, err)
	if page := query(app, source, anchor, viewID, ""); len(page.Items) != 1 || page.Items[0].Record.ID != second.ID || page.NextCursor != "" {
		t.Fatalf("application ignored the opposite project grant: %+v", page)
	}

	// Adopting only layout metadata must still invalidate a continuation.
	priorConfig := query(reviewer, source, anchor, viewID, "").NextCursor
	if priorConfig == "" {
		t.Fatal("layout revision fixture has no continuation")
	}
	draft, err := repo.SpaceDraft(ctx, admin, space.ID)
	must(t, err)
	formIndex := slices.IndexFunc(draft.Forms, func(form store.SpaceForm) bool { return form.ID == "qa-detail" })
	draft.Forms[formIndex].DetailLayout.Tabs[0].RelatedViews[0].Name = "改名后的交付视图"
	updatedRelease := publishAccessPolicyRelease(t, repo, admin, space.ID, draft)
	_, err = repo.AdoptProjectSpaceRelease(ctx, admin, source.ID, binding.ConfigRevision, updatedRelease.Revision)
	must(t, err)
	_, err = repo.ListCrossSpaceRecordLinks(ctx, reviewer, source.ID, anchor.ID, store.CrossSpaceLinkQueryInput{ViewID: viewID, SourceID: primaryCrossSpaceViewSource, Cursor: priorConfig})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")

	stale := query(reviewer, source, anchor, viewID, "").NextCursor
	if stale == "" {
		t.Fatal("binding revision fixture has no continuation")
	}
	bind(source, binding.Revision, other.ID)
	_, err = repo.ListCrossSpaceRecordLinks(ctx, reviewer, source.ID, anchor.ID, store.CrossSpaceLinkQueryInput{ViewID: viewID, SourceID: primaryCrossSpaceViewSource, Cursor: stale})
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
	_, err = repo.RevokeCrossSpaceRelation(ctx, admin, space.ID, other.ID, other.Revision)
	must(t, err)
	_, err = repo.ListCrossSpaceRecordLinks(ctx, reviewer, source.ID, anchor.ID, store.CrossSpaceLinkQueryInput{ViewID: viewID, SourceID: primaryCrossSpaceViewSource, Cursor: relationCursor})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	if page := query(reviewer, source, anchor, viewID, ""); len(page.Items) != 0 || len(page.Relations) != 0 {
		t.Fatalf("revoked relation remained visible: %+v", page)
	}

	template, err := repo.CreateTemplate(ctx, admin, store.CreateTemplateInput{Name: "可复用跨空间视图", SpaceID: space.ID, DraftOnly: true, IndependentDefinitions: true})
	must(t, err)
	templateDraft, err := repo.SaveTemplateDraft(ctx, admin, template.ID, store.SaveProjectTemplateDraftInput{
		Name: template.Name, DraftRevision: 1, SpaceConfiguration: &definition,
	})
	must(t, err)
	templateRelease, err := repo.PublishTemplateDraft(ctx, admin, template.ID, templateDraft.DraftRevision)
	must(t, err)
	templateProject, err := repo.CreateProject(ctx, admin, store.CreateProjectInput{
		Name: "模板实例", SpaceID: space.ID, TemplateID: template.ID, TemplateRevision: templateRelease.Revision,
	})
	must(t, err)
	templateAnchor := create(templateProject, "模板交付需求", "regular", nil)
	left.TemplateID = template.ID
	templateRelation := makeRelation("模板交付事项", left, right)
	bind(templateProject, 0, templateRelation.ID)
	link(templateProject, templateAnchor, firstPeer, first, templateRelation.ID)
	if page := query(admin, templateProject, templateAnchor, viewID, ""); len(page.Items) != 1 || page.Items[0].Record.ID != first.ID {
		t.Fatalf("independent template did not preserve portable view: %+v", page)
	}
}

func crossSpaceViewDetailForm(id string, views ...store.SpaceDetailRelatedView) store.SpaceForm {
	return store.SpaceForm{ID: id, Key: id, Name: id, Context: "detail", TypeID: "bug",
		DetailLayout: &store.SpaceDetailLayout{Tabs: []store.SpaceDetailTab{{ID: "related", Name: "关联", RelatedViews: views}}},
	}
}
