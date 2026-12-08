package store_test

import (
	"net/http"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/openplatformfixture"
)

func TestCrossSpaceRelatedViewAttachOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := store.CrossSpaceStoreForTest(openProjectModelTestDB(t, ctx))
	crossSpace := store.CrossSpaceServiceForTest(repo)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	viewer := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	const viewID, slotID = "delivery-view", "deliverables"
	publish := func(name string) (store.Space, definitionVersion) {
		t.Helper()
		space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), name)
		must(t, err)
		definition := sampleProjectDefinition()
		definition.Revision = 1
		definition.Types[0].DetailFormID = "bug-detail"
		definition.Types[0].CrossSpaceFields = []store.ProjectCrossSpaceFieldDefinition{{ID: slotID, Name: "交付", Contexts: []string{"detail"}}}
		definition.Forms = append(definition.Forms, crossSpaceViewDetailForm("bug-detail", store.ProjectDetailRelatedView{
			ID: viewID, Name: "交付关系", Columns: []store.ProjectRelatedViewColumn{{Kind: "title"}},
			Sources: []store.ProjectDetailRelatedViewSource{
				{ID: primaryCrossSpaceViewSource, Name: "交付", CrossSpaceFieldID: slotID},
				{ID: "same-slot", Name: "交付副本", CrossSpaceFieldID: slotID},
			},
		}))
		return space, publishDefinitionFixture(t, repo, admin, space.ID, definition)
	}
	sourceSpace, sourceRelease := publish("交付关系来源")
	peerSpace, peerRelease := publish("交付关系对端")
	project := func(space store.Space, revision int64, role string) store.Project {
		t.Helper()
		result, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: space.Name + role, SpaceID: space.ID}, revision)
		must(t, err)
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), result.ID, editor.MemberID, role)
		must(t, err)
		return result
	}
	source := project(sourceSpace, sourceRelease.Revision, "editor")
	peer := project(peerSpace, peerRelease.Revision, "editor")
	_, err := definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), source.ID, viewer.MemberID, "viewer")
	must(t, err)
	approval, err := crossSpace.CreateCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(admin), sourceSpace.ID, store.CreateCrossSpaceRelationInput{
		Name: "交付件", ReverseName: "计划",
		Source: store.CrossSpaceRelationEndpoint{SpaceID: sourceSpace.ID, ProjectID: source.ID, TypeID: "bug"},
		Target: store.CrossSpaceRelationEndpoint{SpaceID: peerSpace.ID, ProjectID: peer.ID, TypeID: "bug"},
	})
	must(t, err)
	relation, err := crossSpace.AcceptCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(admin), peerSpace.ID, approval.ID, approval.Revision)
	must(t, err)
	bind := func(project store.Project, titleContains string) {
		t.Helper()
		_, err := crossSpace.ReplaceProjectCrossSpaceFieldBindings(ctx, store.CrossSpaceActorForTest(admin), project.ID, store.ReplaceProjectCrossSpaceFieldBindingsInput{
			Bindings: []store.ProjectCrossSpaceFieldBinding{{TypeID: "bug", FieldID: slotID, RelationID: relation.ID,
				CandidateScope: &store.CrossSpaceCandidateScope{TitleContains: titleContains}}},
		})
		must(t, err)
	}
	bind(source, "交付")
	bind(peer, "需求")
	record := func(project store.Project, title string) store.Record {
		t.Helper()
		record, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "bug", Title: title}, "")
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
	_, err = crossSpace.CreateCrossSpaceRecordLink(ctx, store.CrossSpaceActorForTest(admin), source.ID, anchor.ID, store.CreateCrossSpaceRecordLinkInput{
		RelationID: relation.ID, TargetProjectID: peer.ID, TargetRecordID: alreadyLinked.ID,
	})
	must(t, err)

	list := func(actor store.Principal, project store.Project, anchor store.Record, input store.CrossSpaceCandidateQueryInput) store.CrossSpaceCandidatePage {
		t.Helper()
		page, err := crossSpace.ListCrossSpaceLinkCandidates(ctx, store.CrossSpaceActorForTest(actor), project.ID, anchor.ID, input)
		must(t, err)
		return page
	}
	query := store.CrossSpaceCandidateQueryInput{ViewID: viewID, SourceID: primaryCrossSpaceViewSource, Limit: 1}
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
	_, err = crossSpace.ListCrossSpaceLinkCandidates(ctx, store.CrossSpaceActorForTest(editor), source.ID, anchor.ID, nextQuery)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	_, err = crossSpace.ListCrossSpaceLinkCandidates(ctx, store.CrossSpaceActorForTest(viewer), source.ID, anchor.ID, query)
	requireDomainError(t, err, http.StatusForbidden, "project_read_only")
	attach := func(actor store.Principal, anchor store.Record, target store.Project, record store.Record, guard *store.CrossSpaceRelatedViewGuard) (store.CrossSpaceRecordLink, error) {
		return crossSpace.CreateCrossSpaceRecordLink(ctx, store.CrossSpaceActorForTest(actor), source.ID, anchor.ID, store.CreateCrossSpaceRecordLinkInput{
			TargetProjectID: target.ID, TargetRecordID: record.ID, View: guard,
		})
	}
	// A read-only member of the peer project cannot attach its work items.
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), peer.ID, editor.MemberID, "viewer")
	must(t, err)
	_, err = attach(editor, anchor, peer, first, start.ViewGuard)
	requireDomainError(t, err, http.StatusForbidden, "project_read_only")
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), peer.ID, editor.MemberID, "editor")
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
	anchor, err = updateRecordForTest(repo, ctx, editor, source.ID, anchor.ID, store.UpdateRecordInput{Revision: anchor.Revision, Title: &title})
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

	scopes := []string{store.ApplicationScopeWorkItemsRead, store.ApplicationScopeWorkItemsWrite}
	appDefinition, err := openPlatformTestService(repo).CreateApplication(ctx, openPlatformSubject(admin), admin.RequestID, openplatformfixture.CreateApplicationInput{Name: "关联操作应用", Scopes: scopes})
	must(t, err)
	installation, err := openPlatformTestService(repo).InstallApplication(ctx, openPlatformSubject(admin), admin.RequestID, openplatformfixture.InstallApplicationInput{ApplicationID: appDefinition.ID, Scopes: scopes})
	must(t, err)
	for _, project := range []store.Project{source, peer} {
		_, err = openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, installation.Installation.ID, project.ID, "editor")
		must(t, err)
	}
	asApp := func(tokenScopes []string) store.Principal {
		t.Helper()
		token, err := openPlatformTestService(repo).IssueApplicationToken(ctx, installation.ClientID, installation.ClientSecret, tokenScopes)
		must(t, err)
		actor, err := resolveOpenPlatformTestPrincipal(ctx, repo, token.AccessToken)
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
		_, err = crossSpace.ListCrossSpaceLinkCandidates(ctx, store.CrossSpaceActorForTest(narrow), source.ID, anchor.ID, query)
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
	must(t, openPlatformTestService(repo).RemoveApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, installation.Installation.ID, peer.ID))
	_, err = attach(app, anchor, peer, third, appPage.ViewGuard)
	requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
	afterRevocation := list(app, source, anchor, query)
	if len(afterRevocation.Items) != 0 || afterRevocation.NextCursor != "" {
		t.Fatalf("revoked opposite-project access still returned results: %+v", afterRevocation)
	}
	// The peer project's action policy still applies to an attached work item.
	restrictedDraft, err := definitionFixtureDraft(ctx, repo, admin, peerSpace.ID)
	must(t, err)
	restrictedDraft.Types[0].ActionPolicy = &store.WorkItemActionPolicy{Update: &store.WorkItemActionRule{Creator: true}}
	publishToProject(t, repo, admin, peer, restrictedDraft)
	restricted := record(peer, "交付仅创建者可修改")
	_, err = attach(editor, anchor, peer, restricted, list(editor, source, anchor, query).ViewGuard)
	requireDomainError(t, err, http.StatusForbidden, "record_action_forbidden")
	_, err = crossSpace.RevokeCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(admin), sourceSpace.ID, relation.ID, relation.Revision)
	must(t, err)
	_, err = attach(editor, anchor, peer, third, start.ViewGuard)
	requireDomainError(t, err, http.StatusConflict, "stale_cross_space_relation_revision")
}
