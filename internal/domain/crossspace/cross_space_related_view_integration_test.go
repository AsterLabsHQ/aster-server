package crossspace_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/contracts/crossspacecontract"
	"ones.local/backend/internal/contracts/definitioncontract"
	"ones.local/backend/internal/contracts/workitemcontract"
	"ones.local/backend/internal/domain/openplatform"
	"ones.local/backend/internal/kernel/configmodel"
	"ones.local/backend/internal/platform/schema"
	"ones.local/backend/internal/tools/testworld"
	"ones.local/backend/internal/tools/testworld/pgfixture"
	"ones.local/backend/internal/tools/testworld/projectfixture"
)

func TestCrossSpaceRelatedViewOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	crossSpace := world.CrossSpace
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	reviewer := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	viewer := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	must(t, world.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))

	const viewID, fieldID, restrictedID = "peer-view", "delivery-field", "reviewer-only-peer-view"
	space, err := world.Definition.CreateSpace(ctx, definitionActor(admin), "跨空间视图来源")
	must(t, err)
	definition := projectfixture.SampleDefinition()
	kind := &definition.Types[0]
	kind.DetailFormID = "bug-detail"
	kind.DetailFormVariants = []configmodel.ProjectDetailFormVariant{{FormID: "qa-detail", RoleIDs: []string{"qa"}}}
	kind.CrossSpaceFields = []crossspacecontract.ProjectCrossSpaceFieldDefinition{{ID: fieldID, Name: "可复用的交付关系", Contexts: []string{"detail"}, WorkflowIDs: []string{"regular"}}}
	view := configmodel.ProjectDetailRelatedView{ID: viewID, Name: "交付项目工作项",
		Sources: []configmodel.ProjectDetailRelatedViewSource{
			{ID: primaryCrossSpaceViewSource, Name: "交付", CrossSpaceFieldID: fieldID},
			{ID: "same-slot", Name: "交付副本", CrossSpaceFieldID: fieldID},
		},
		Columns: []configmodel.ProjectRelatedViewColumn{{Kind: "title"}, {Kind: "project"}, {Kind: "type"}, {Kind: "status"}}}
	restricted := view
	restricted.ID = restrictedID
	definition.Forms = append(definition.Forms,
		crossSpaceViewDetailForm("bug-detail", view), crossSpaceViewDetailForm("qa-detail", view, restricted))
	source, err := createConfiguredProject(ctx, world.Definition, admin, configmodel.CreateProjectInput{Name: "项目配置实例", SpaceID: space.ID}, definition)
	must(t, err)

	peerSpace, err := world.Definition.CreateSpace(ctx, definitionActor(admin), "跨空间视图对端")
	must(t, err)
	peerDefinition := projectfixture.SampleDefinition()
	peerDefinition.Types[0].Name = "对端交付件"
	peerDefinition.Workflows[0].Statuses[0].Name = "对端等待验收"
	// A relation connects two projects, so an invisible related row comes from a visibility rule in the peer project.
	peerDefinition.Types[0].VisibilityRules = []configmodel.WorkItemVisibilityRule{{ID: "confidential", Name: "保密交付", Match: "all",
		Participants: true, Conditions: []configmodel.WorkItemVisibilityCondition{{FieldID: "evidence", Operator: "equals", Value: json.RawMessage(`"保密"`)}}}}
	peerTemplate, err := projectfixture.PublishTemplate(ctx, world.Definition, definitionActor(admin), peerSpace.ID, peerDefinition)
	must(t, err)
	newPeer := func(name string) definitioncontract.Project {
		t.Helper()
		project, err := world.Definition.CreateProject(ctx, definitionActor(admin), configmodel.CreateProjectInput{Name: name, SpaceID: peerSpace.ID, TemplateID: peerTemplate.ID, TemplateRevision: peerTemplate.Revision})
		must(t, err)
		for _, actor := range []testworld.Actor{viewer, reviewer} {
			_, err = world.Definition.SetProjectMember(ctx, definitionActor(admin), project.ID, actor.MemberID, "viewer")
			must(t, err)
		}
		return project
	}
	firstPeer := newPeer("北区项目")
	for _, actor := range []testworld.Actor{viewer, reviewer} {
		_, err = world.Definition.SetProjectMember(ctx, definitionActor(admin), source.ID, actor.MemberID, "viewer")
		must(t, err)
	}
	create := func(project definitioncontract.Project, title, workflow string, roles map[string][]string) workitemcontract.Record {
		t.Helper()
		item, err := world.WorkItems.CreateRecord(ctx, workItemActor(admin), project.ID, workitemcontract.CreateWorkItemInput{TypeID: "bug", Title: title, WorkflowID: workflow, RoleAssignments: roles}, "")
		must(t, err)
		return item
	}
	anchor := create(source, "需求交付", "regular", map[string][]string{"qa": {reviewer.MemberID}})
	first := create(firstPeer, "北区交付", "regular", nil)
	second := create(firstPeer, "北区第二交付", "regular", nil)
	private, err := world.WorkItems.CreateRecord(ctx, workItemActor(admin), firstPeer.ID, workitemcontract.CreateWorkItemInput{TypeID: "bug", Title: "未授权交付", WorkflowID: "regular",
		Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"保密"`)}}, "")
	must(t, err)
	otherPeer := create(firstPeer, "非当前关系交付", "regular", nil)

	left := crossspacecontract.CrossSpaceRelationEndpoint{SpaceID: space.ID, ProjectID: source.ID, TypeID: "bug", WorkflowIDs: []string{"regular"}}
	right := crossspacecontract.CrossSpaceRelationEndpoint{SpaceID: peerSpace.ID, ProjectID: firstPeer.ID, TypeID: "bug"}
	makeRelation := func(name string, from, to crossspacecontract.CrossSpaceRelationEndpoint) crossspacecontract.CrossSpaceRelation {
		t.Helper()
		invitation, err := crossSpace.CreateCrossSpaceRelation(ctx, crossSpaceActor(admin), from.SpaceID, crossspacecontract.CreateCrossSpaceRelationInput{
			Name: name, ReverseName: "对端" + name, Source: from, Target: to,
		})
		must(t, err)
		relation, err := crossSpace.AcceptCrossSpaceRelation(ctx, crossSpaceActor(admin), to.SpaceID, invitation.ID, invitation.Revision)
		must(t, err)
		return relation
	}
	relation := makeRelation("交付事项", left, right)
	other := makeRelation("验收事项", right, left)
	link := func(project definitioncontract.Project, record workitemcontract.Record, peer definitioncontract.Project, target workitemcontract.Record, relationID string) crossspacecontract.CrossSpaceRecordLink {
		t.Helper()
		row, err := crossSpace.CreateCrossSpaceRecordLink(ctx, crossSpaceActor(admin), project.ID, record.ID, crossspacecontract.CreateCrossSpaceRecordLinkInput{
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
	for index, edge := range []crossspacecontract.CrossSpaceRecordLink{unrelated, privateLink} {
		id := []string{"00000000-0000-4000-8000-000000000000", "00000000-0000-4000-8000-000000000001"}[index]
		_, err := db.ExecContext(ctx, "UPDATE cross_space_record_links SET id = $1 WHERE tenant_id = $2 AND id = $3", id, admin.TenantID, edge.ID)
		must(t, err)
	}
	bind := func(project definitioncontract.Project, revision int64, relationID string) crossspacecontract.ProjectCrossSpaceFieldBindings {
		t.Helper()
		result, err := crossSpace.ReplaceProjectCrossSpaceFieldBindings(ctx, crossSpaceActor(admin), project.ID, crossspacecontract.ReplaceProjectCrossSpaceFieldBindingsInput{
			ExpectedRevision: revision, Bindings: []crossspacecontract.ProjectCrossSpaceFieldBinding{{TypeID: "bug", FieldID: fieldID, RelationID: relationID}},
		})
		must(t, err)
		return result
	}
	query := func(actor testworld.Actor, project definitioncontract.Project, record workitemcontract.Record, requestedView, cursor string) crossspacecontract.CrossSpaceLinkPage {
		t.Helper()
		page, err := crossSpace.ListCrossSpaceRecordLinks(ctx, crossSpaceActor(actor), project.ID, record.ID, crossspacecontract.CrossSpaceLinkQueryInput{
			ViewID: requestedView, SourceID: primaryCrossSpaceViewSource, Limit: 1, Cursor: cursor,
		})
		must(t, err)
		return page
	}
	form, err := world.WorkItems.RecordDetailForm(ctx, workItemActor(viewer), source.ID, anchor.ID)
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
	_, err = crossSpace.ListCrossSpaceRecordLinks(ctx, crossSpaceActor(reviewer), source.ID, anchor.ID, crossspacecontract.CrossSpaceLinkQueryInput{ViewID: viewID, SourceID: primaryCrossSpaceViewSource, Cursor: start.NextCursor})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	_, err = crossSpace.ListCrossSpaceRecordLinks(ctx, crossSpaceActor(viewer), source.ID, anchor.ID, crossspacecontract.CrossSpaceLinkQueryInput{ViewID: viewID, SourceID: "same-slot", Cursor: start.NextCursor})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	_, err = crossSpace.ListCrossSpaceRecordLinks(ctx, crossSpaceActor(viewer), source.ID, anchor.ID, crossspacecontract.CrossSpaceLinkQueryInput{ViewID: viewID})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_view_id")
	_, err = crossSpace.ListCrossSpaceRecordLinks(ctx, crossSpaceActor(viewer), source.ID, anchor.ID, crossspacecontract.CrossSpaceLinkQueryInput{ViewID: restrictedID, SourceID: primaryCrossSpaceViewSource})
	requireDomainError(t, err, http.StatusNotFound, "record_link_view_not_found")
	if restricted := query(reviewer, source, anchor, restrictedID, ""); len(restricted.Items) != 1 {
		t.Fatalf("selected detail form did not expose its configured view: %+v", restricted)
	}
	_, err = world.WorkItems.ListRecordLinks(ctx, workItemActor(viewer), source.ID, anchor.ID, workitemcontract.RecordLinkQueryInput{ViewID: viewID, SourceID: primaryCrossSpaceViewSource})
	requireDomainError(t, err, http.StatusNotFound, "record_link_view_not_found")
	must(t, world.Definition.RemoveProjectMember(ctx, definitionActor(admin), next.Items[0].Record.ProjectID, viewer.MemberID))
	if revoked := query(viewer, source, anchor, viewID, start.NextCursor); len(revoked.Items) != 0 || revoked.NextCursor != "" {
		t.Fatalf("continuation exposed an endpoint after revocation: %+v", revoked)
	}

	appDefinition, err := world.OpenPlatform.CreateApplication(ctx, actorSubject(admin), admin.RequestID, openplatform.CreateApplicationInput{Name: "视图读取应用", Scopes: []string{openplatform.ApplicationScopeWorkItemsRead}})
	must(t, err)
	installation, err := world.OpenPlatform.InstallApplication(ctx, actorSubject(admin), admin.RequestID, openplatform.InstallApplicationInput{ApplicationID: appDefinition.ID, Scopes: appDefinition.Scopes})
	must(t, err)
	_, err = world.OpenPlatform.SetApplicationProjectGrant(ctx, actorSubject(admin), admin.RequestID, installation.Installation.ID, source.ID, "viewer")
	must(t, err)
	token, err := world.OpenPlatform.IssueApplicationToken(ctx, installation.Installation.TenantID, installation.ClientID, installation.ClientSecret, appDefinition.Scopes)
	must(t, err)
	app, err := resolveOpenPlatformTestPrincipal(ctx, world, token.AccessToken)
	must(t, err)
	if page := query(app, source, anchor, viewID, ""); len(page.Items) != 0 || page.NextCursor != "" {
		t.Fatalf("application without a grant on the opposite project received its rows: %+v", page)
	}

	// Adopting only layout metadata must still invalidate a continuation.
	priorConfig := query(reviewer, source, anchor, viewID, "").NextCursor
	if priorConfig == "" {
		t.Fatal("layout revision fixture has no continuation")
	}
	draft := readProjectDefinition(t, world, admin, source.ID)
	formIndex := slices.IndexFunc(draft.Forms, func(form configmodel.ProjectForm) bool { return form.ID == "qa-detail" })
	draft.Forms[formIndex].DetailLayout.Tabs[0].RelatedViews[0].Name = "改名后的交付视图"
	_, err = publishProjectDefinition(ctx, world.Definition, admin, source.ID, draft)
	must(t, err)
	_, err = crossSpace.ListCrossSpaceRecordLinks(ctx, crossSpaceActor(reviewer), source.ID, anchor.ID, crossspacecontract.CrossSpaceLinkQueryInput{ViewID: viewID, SourceID: primaryCrossSpaceViewSource, Cursor: priorConfig})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")

	stale := query(reviewer, source, anchor, viewID, "").NextCursor
	if stale == "" {
		t.Fatal("binding revision fixture has no continuation")
	}
	bind(source, binding.Revision, other.ID)
	_, err = crossSpace.ListCrossSpaceRecordLinks(ctx, crossSpaceActor(reviewer), source.ID, anchor.ID, crossspacecontract.CrossSpaceLinkQueryInput{ViewID: viewID, SourceID: primaryCrossSpaceViewSource, Cursor: stale})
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
	_, err = crossSpace.RevokeCrossSpaceRelation(ctx, crossSpaceActor(admin), space.ID, other.ID, other.Revision)
	must(t, err)
	_, err = crossSpace.ListCrossSpaceRecordLinks(ctx, crossSpaceActor(reviewer), source.ID, anchor.ID, crossspacecontract.CrossSpaceLinkQueryInput{ViewID: viewID, SourceID: primaryCrossSpaceViewSource, Cursor: relationCursor})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	if page := query(reviewer, source, anchor, viewID, ""); len(page.Items) != 0 || len(page.Relations) != 0 {
		t.Fatalf("revoked relation remained visible: %+v", page)
	}

	template, err := world.Definition.CreateTemplate(ctx, definitionActor(admin), configmodel.CreateTemplateInput{Name: "可复用跨空间视图", SpaceID: space.ID, DraftOnly: true})
	must(t, err)
	templateDraft, err := world.Definition.SaveTemplateDraft(ctx, definitionActor(admin), template.ID, configmodel.SaveProjectTemplateDraftInput{
		Name: template.Name, DraftRevision: 1, Definition: &definition,
	})
	must(t, err)
	templateRelease, err := world.Definition.PublishTemplateDraft(ctx, definitionActor(admin), template.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: templateDraft.DraftRevision})
	must(t, err)
	_, err = world.Definition.CreateProject(ctx, definitionActor(admin), configmodel.CreateProjectInput{
		Name: "模板实例", SpaceID: space.ID, TemplateID: template.ID, TemplateRevision: templateRelease.Revision,
	})
	must(t, err)
}
