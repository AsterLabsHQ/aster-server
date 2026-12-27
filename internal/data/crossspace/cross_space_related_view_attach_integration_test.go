package crossspace_test

import (
	"net/http"
	"testing"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestCrossSpaceRelatedViewAttachOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	crossSpace := world.CrossSpace
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	viewer := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	must(t, world.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	const viewID, slotID = "delivery-view", "deliverables"
	publish := func(name string) (definitionmodel.Space, configmodel.ProjectDefinition) {
		t.Helper()
		space, err := world.Definition.CreateSpace(ctx, definitionActor(admin), name)
		must(t, err)
		definition := projectfixture.SampleDefinition()
		definition.Types[0].DetailFormID = "bug-detail"
		definition.Types[0].CrossSpaceFields = []crossspacemodel.ProjectCrossSpaceFieldDefinition{{ID: slotID, Name: "交付", Contexts: []string{"detail"}}}
		definition.Forms = append(definition.Forms, crossSpaceViewDetailForm("bug-detail", configmodel.ProjectDetailRelatedView{
			ID: viewID, Name: "交付关系", Columns: []configmodel.ProjectRelatedViewColumn{{Kind: "title"}},
			Sources: []configmodel.ProjectDetailRelatedViewSource{
				{ID: primaryCrossSpaceViewSource, Name: "交付", CrossSpaceFieldID: slotID},
				{ID: "same-slot", Name: "交付副本", CrossSpaceFieldID: slotID},
			},
		}))
		return space, definition
	}
	sourceSpace, sourceConfig := publish("交付关系来源")
	peerSpace, peerConfig := publish("交付关系对端")
	project := func(space definitionmodel.Space, config configmodel.ProjectDefinition, role string) definitionmodel.Project {
		t.Helper()
		result, err := createConfiguredProject(ctx, world.Definition, admin, configmodel.CreateProjectInput{Name: space.Name + role, SpaceID: space.ID}, config)
		must(t, err)
		_, err = world.Definition.SetProjectMember(ctx, definitionActor(admin), result.ID, editor.MemberID, role)
		must(t, err)
		return result
	}
	source := project(sourceSpace, sourceConfig, "editor")
	peer := project(peerSpace, peerConfig, "editor")
	_, err := world.Definition.SetProjectMember(ctx, definitionActor(admin), source.ID, viewer.MemberID, "viewer")
	must(t, err)
	approval, err := crossSpace.CreateCrossSpaceRelation(ctx, crossSpaceActor(admin), sourceSpace.ID, crossspacemodel.CreateCrossSpaceRelationInput{
		Name: "交付件", ReverseName: "计划",
		Source: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: sourceSpace.ID, ProjectID: source.ID, TypeID: "bug"},
		Target: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: peerSpace.ID, ProjectID: peer.ID, TypeID: "bug"},
	})
	must(t, err)
	relation, err := crossSpace.AcceptCrossSpaceRelation(ctx, crossSpaceActor(admin), peerSpace.ID, approval.ID, approval.Revision)
	must(t, err)
	bind := func(project definitionmodel.Project, titleContains string) {
		t.Helper()
		_, err := crossSpace.ReplaceProjectCrossSpaceFieldBindings(ctx, crossSpaceActor(admin), project.ID, crossspacemodel.ReplaceProjectCrossSpaceFieldBindingsInput{
			Bindings: []crossspacemodel.ProjectCrossSpaceFieldBinding{{TypeID: "bug", FieldID: slotID, RelationID: relation.ID,
				CandidateScope: &crossspacemodel.CrossSpaceCandidateScope{TitleContains: titleContains}}},
		})
		must(t, err)
	}
	bind(source, "交付")
	bind(peer, "需求")
	record := func(project definitionmodel.Project, title string) workitemmodel.Record {
		t.Helper()
		record, err := world.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: title}, "")
		must(t, err)
		return record
	}
	anchor := record(source, "需求甲")
	reverseCandidate := record(source, "需求乙")
	record(source, "分类排除")
	alreadyLinked := record(peer, "交付一")
	first := record(peer, "交付二")
	second := record(peer, "交付三")
	scopeBlocked := record(peer, "范围之外")
	_, err = crossSpace.CreateCrossSpaceRecordLink(ctx, crossSpaceActor(admin), source.ID, anchor.ID, crossspacemodel.CreateCrossSpaceRecordLinkInput{
		RelationID: relation.ID, TargetProjectID: peer.ID, TargetRecordID: alreadyLinked.ID,
	})
	must(t, err)

	list := func(actor testworld.Actor, project definitionmodel.Project, anchor workitemmodel.Record, input crossspacemodel.CrossSpaceCandidateQueryInput) crossspacemodel.CrossSpaceCandidatePage {
		t.Helper()
		page, err := crossSpace.ListCrossSpaceLinkCandidates(ctx, crossSpaceActor(actor), project.ID, anchor.ID, input)
		must(t, err)
		return page
	}
	query := crossspacemodel.CrossSpaceCandidateQueryInput{ViewID: viewID, SourceID: primaryCrossSpaceViewSource, Limit: 1}
	start := list(editor, source, anchor, query)
	nextQuery := query
	nextQuery.Cursor = start.NextCursor
	next := list(editor, source, anchor, nextQuery)
	if start.ViewGuard == nil || len(start.Items) != 1 || len(next.Items) != 1 || start.Items[0].ID != first.ID ||
		next.Items[0].ID != second.ID || start.NextCursor == "" || next.NextCursor != "" || next.ViewGuard == nil || *start.ViewGuard != *next.ViewGuard {
		t.Fatalf("view scopes and existing-link exclusion must apply before pagination: first=%+v next=%+v", start, next)
	}
	must(t, start.ViewGuard.Validate())
	nextQuery.SourceID = "same-slot"
	_, err = crossSpace.ListCrossSpaceLinkCandidates(ctx, crossSpaceActor(editor), source.ID, anchor.ID, nextQuery)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	_, err = crossSpace.ListCrossSpaceLinkCandidates(ctx, crossSpaceActor(viewer), source.ID, anchor.ID, query)
	requireDomainError(t, err, http.StatusForbidden, "project_read_only")
	attach := func(actor testworld.Actor, anchor workitemmodel.Record, target definitionmodel.Project, record workitemmodel.Record, guard *crossspacemodel.CrossSpaceRelatedViewGuard) (crossspacemodel.CrossSpaceRecordLink, error) {
		return crossSpace.CreateCrossSpaceRecordLink(ctx, crossSpaceActor(actor), source.ID, anchor.ID, crossspacemodel.CreateCrossSpaceRecordLinkInput{
			TargetProjectID: target.ID, TargetRecordID: record.ID, View: guard,
		})
	}
	// A read-only member of the peer project cannot attach its work items.
	_, err = world.Definition.SetProjectMember(ctx, definitionActor(admin), peer.ID, editor.MemberID, "viewer")
	must(t, err)
	_, err = attach(editor, anchor, peer, first, start.ViewGuard)
	requireDomainError(t, err, http.StatusForbidden, "project_read_only")
	_, err = world.Definition.SetProjectMember(ctx, definitionActor(admin), peer.ID, editor.MemberID, "editor")
	must(t, err)
	_, err = attach(editor, anchor, peer, scopeBlocked, start.ViewGuard)
	requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
	_, err = attach(admin, anchor, peer, first, start.ViewGuard)
	requireDomainError(t, err, http.StatusConflict, "stale_cross_space_view")
	wrongSource := *start.ViewGuard
	wrongSource.SourceID = "same-slot"
	_, err = attach(editor, anchor, peer, first, &wrongSource)
	requireDomainError(t, err, http.StatusConflict, "stale_cross_space_view")
	title := "需求甲改名"
	anchor, err = world.WorkItems.UpdateRecord(ctx, workItemActor(editor), source.ID, anchor.ID, workitemtx.UpdateRecordTxInput{Revision: anchor.Revision, Title: &title})
	must(t, err)
	_, err = attach(editor, anchor, peer, first, start.ViewGuard)
	requireDomainError(t, err, http.StatusConflict, "stale_cross_space_view")
	start = list(editor, source, anchor, query)
	linked, err := attach(editor, anchor, peer, first, start.ViewGuard)
	must(t, err)
	if linked.Record.ID != first.ID || linked.RelationID != relation.ID || linked.Direction != "outbound" {
		t.Fatalf("wrong server-derived relation or destination: %+v", linked)
	}
	repeat, err := attach(editor, anchor, peer, first, start.ViewGuard)
	must(t, err)
	if repeat.ID != linked.ID {
		t.Fatalf("attach retry created a different edge: %+v", repeat)
	}
	reverse := list(editor, peer, alreadyLinked, query)
	if len(reverse.Items) != 1 || reverse.Items[0].ID != reverseCandidate.ID || reverse.NextCursor != "" {
		t.Fatalf("inbound view did not filter the already linked source: %+v", reverse)
	}

	scopes := []string{openplatformbiz.ApplicationScopeWorkItemsRead, openplatformbiz.ApplicationScopeWorkItemsWrite}
	appDefinition, err := world.OpenPlatform.CreateApplication(ctx, actorSubject(admin), admin.RequestID, openplatformbiz.CreateApplicationInput{Name: "关联操作应用", Scopes: scopes})
	must(t, err)
	installation, err := world.OpenPlatform.InstallApplication(ctx, actorSubject(admin), admin.RequestID, openplatformbiz.InstallApplicationInput{ApplicationID: appDefinition.ID, Scopes: scopes})
	must(t, err)
	for _, project := range []definitionmodel.Project{source, peer} {
		_, err = world.OpenPlatform.PutApplicationProjectGrant(ctx, actorSubject(admin), admin.RequestID, installation.Installation.ID, project.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "editor", AutomationAssign: false})
		must(t, err)
	}
	asApp := func(tokenScopes []string) testworld.Actor {
		t.Helper()
		token, err := world.OpenPlatform.IssueApplicationToken(ctx, installation.Installation.TenantID, installation.ClientID, installation.ClientSecret, tokenScopes)
		must(t, err)
		actor, err := resolveOpenPlatformTestPrincipal(ctx, world, token.AccessToken)
		must(t, err)
		return actor
	}
	app := asApp(scopes)
	appPage := list(app, source, anchor, query)
	if len(appPage.Items) != 1 || appPage.Items[0].ID != second.ID || appPage.ViewGuard == nil {
		t.Fatalf("application candidates ignored grants or the linked item: %+v", appPage)
	}
	for _, scope := range scopes {
		narrow := asApp([]string{scope})
		_, err = crossSpace.ListCrossSpaceLinkCandidates(ctx, crossSpaceActor(narrow), source.ID, anchor.ID, query)
		requireDomainError(t, err, http.StatusForbidden, "insufficient_scope")
		_, err = attach(narrow, anchor, peer, second, appPage.ViewGuard)
		requireDomainError(t, err, http.StatusForbidden, "insufficient_scope")
	}
	third := record(peer, "交付可撤权")
	appLinked, err := attach(app, anchor, peer, second, appPage.ViewGuard)
	must(t, err)
	if appLinked.Record.ID != second.ID || appLinked.RelationID != relation.ID {
		t.Fatalf("application with both scopes did not link the authorized candidate: %+v", appLinked)
	}
	must(t, world.OpenPlatform.RemoveApplicationProjectGrant(ctx, actorSubject(admin), admin.RequestID, installation.Installation.ID, peer.ID))
	_, err = attach(app, anchor, peer, third, appPage.ViewGuard)
	requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
	afterRevocation := list(app, source, anchor, query)
	if len(afterRevocation.Items) != 0 || afterRevocation.NextCursor != "" {
		t.Fatalf("revoked opposite-project access still returned results: %+v", afterRevocation)
	}
	// The peer project's action policy still applies to an attached work item.
	restrictedDraft := readProjectDefinition(t, world, admin, peer.ID)
	restrictedDraft.Types[0].ActionPolicy = &configmodel.WorkItemActionPolicy{Update: &configmodel.WorkItemActionRule{Creator: true}}
	_, err = publishProjectDefinition(ctx, world.Definition, admin, peer.ID, restrictedDraft)
	must(t, err)
	restricted := record(peer, "交付仅创建者可修改")
	_, err = attach(editor, anchor, peer, restricted, list(editor, source, anchor, query).ViewGuard)
	requireDomainError(t, err, http.StatusForbidden, "record_action_forbidden")
	_, err = crossSpace.RevokeCrossSpaceRelation(ctx, crossSpaceActor(admin), sourceSpace.ID, relation.ID, relation.Revision)
	must(t, err)
	_, err = attach(editor, anchor, peer, third, start.ViewGuard)
	requireDomainError(t, err, http.StatusConflict, "stale_cross_space_relation_revision")
}
