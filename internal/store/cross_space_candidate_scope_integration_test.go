package store_test

import (
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/definitionfixture"
)

func TestCrossSpaceFieldCandidateScopesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.CrossSpaceStoreForTest(db)
	crossSpace := store.CrossSpaceServiceForTest(repo)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	newProject := func(name string) store.Project {
		t.Helper()
		space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), name+"空间")
		must(t, err)
		draft := sampleProjectDefinition()
		draft.Revision = 1
		draft.Types[0].CrossSpaceFields = []store.ProjectCrossSpaceFieldDefinition{{
			ID: "delivery", Name: "交付", Contexts: []string{"create", "detail"},
		}}
		release := publishDefinitionFixture(t, repo, admin, space.ID, draft)
		project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{
			Name: name, SpaceID: space.ID}, release.Revision)
		must(t, err)
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
		must(t, err)
		return project
	}
	source, target := newProject("产品研发"), newProject("版本交付")
	_, err := definitionServiceForTest(repo).ReplaceSpaceBusinessLines(ctx, definitionActorForTest(admin), source.SpaceID, definitionfixture.ReplaceBusinessLineDirectoryInput{
		Items: []store.BusinessLineDefinition{{ID: "ios", Name: "iOS", Active: true}},
	})
	must(t, err)
	_, err = definitionServiceForTest(repo).ReplaceSpaceBusinessLines(ctx, definitionActorForTest(admin), target.SpaceID, definitionfixture.ReplaceBusinessLineDirectoryInput{
		Items: []store.BusinessLineDefinition{{ID: "other", Name: "对端业务线", Active: true}},
	})
	must(t, err)
	relation, err := crossSpace.CreateCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(admin), source.SpaceID, store.CreateCrossSpaceRelationInput{
		Name: "交付版本", ReverseName: "交付需求",
		Source: store.CrossSpaceRelationEndpoint{SpaceID: source.SpaceID, ProjectID: source.ID, TypeID: "bug"},
		Target: store.CrossSpaceRelationEndpoint{SpaceID: target.SpaceID, ProjectID: target.ID, TypeID: "bug"},
	})
	must(t, err)
	relation, err = crossSpace.AcceptCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(admin), target.SpaceID, relation.ID, relation.Revision)
	must(t, err)
	bind := func(project store.Project, policy *store.CrossSpaceCandidateScope) store.ProjectCrossSpaceFieldBindings {
		t.Helper()
		bindings, err := crossSpace.ReplaceProjectCrossSpaceFieldBindings(ctx, store.CrossSpaceActorForTest(admin), project.ID, store.ReplaceProjectCrossSpaceFieldBindingsInput{
			Bindings: []store.ProjectCrossSpaceFieldBinding{{TypeID: "bug", FieldID: "delivery", RelationID: relation.ID, CandidateScope: policy}},
		})
		must(t, err)
		return bindings
	}
	bindings := bind(source, &store.CrossSpaceCandidateScope{
		ExcludeStatuses: []string{"closed"}, TitleContains: "Release",
		ByBusinessLine: []store.CrossSpaceCandidateBusinessLineRule{{BusinessLineID: "ios", TitleContains: "ios"}},
	})
	bind(target, &store.CrossSpaceCandidateScope{TitleContains: "ready", ExcludeStatuses: []string{"closed"}})
	install := installLinkTestApplication(t, repo, admin, source, "交付范围应用", "editor",
		[]string{store.ApplicationScopeWorkItemsRead, store.ApplicationScopeWorkItemsWrite})
	_, err = openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, install.Installation.ID, target.ID, "editor")
	must(t, err)
	app := issueEventTestPrincipal(t, repo, install, nil)

	newRecord := func(project store.Project, title, line string) store.Record {
		t.Helper()
		record, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "bug", Title: title, BusinessLineID: line}, "")
		must(t, err)
		return record
	}
	closeRecord := func(project store.Project, record store.Record) store.Record {
		t.Helper()
		status := "closed"
		updated, err := updateRecordForTest(repo, ctx, admin, project.ID, record.ID, store.UpdateRecordInput{Revision: record.Revision, Status: &status})
		must(t, err)
		return updated
	}
	closed := closeRecord(target, newRecord(target, "iOS Release closed", ""))
	wrongTitle := newRecord(target, "iOS build", "")
	android := newRecord(target, "Android Release", "")
	ios := newRecord(target, "iOS RELEASE", "")
	anchor := newRecord(source, "Ready to ship", "ios")
	notReady := newRecord(source, "Draft", "ios")

	assertCandidates := func(page store.CrossSpaceCandidatePage, want ...string) {
		t.Helper()
		ids := make([]string, 0, len(page.Items))
		for _, item := range page.Items {
			ids = append(ids, item.ID)
		}
		slices.Sort(ids)
		slices.Sort(want)
		if !slices.Equal(ids, want) || page.Items == nil || page.NextCursor != "" {
			t.Fatalf("candidate page %+v, want ids %+v", page, want)
		}
	}
	formCandidates := func(actor store.Principal, line, title string, limit int) store.CrossSpaceCandidatePage {
		t.Helper()
		page, err := crossSpace.CrossSpaceFieldCandidates(ctx, store.CrossSpaceActorForTest(actor), source.ID, "bug", "delivery", store.CrossSpaceFieldCandidateQueryInput{
			BusinessLineID: line, SourceTitle: title, Limit: limit,
		})
		must(t, err)
		return page
	}
	link := func(actor store.Principal, from store.Project, anchor store.Record, to store.Project, peer store.Record,
		field *store.CrossSpaceFieldLinkGuard) (store.CrossSpaceRecordLink, error) {
		t.Helper()
		return crossSpace.CreateCrossSpaceRecordLink(ctx, store.CrossSpaceActorForTest(actor), from.ID, anchor.ID, store.CreateCrossSpaceRecordLinkInput{
			RelationID: relation.ID, TargetProjectID: to.ID, TargetRecordID: peer.ID, Field: field,
		})
	}
	detail, err := readWorkItemRecordDetailForm(repo, ctx, editor, source.ID, anchor.ID)
	must(t, err)
	guard := store.CrossSpaceFieldLinkGuard{
		FieldID: "delivery", ExpectedConfigRevision: detail.ConfigRevision, ExpectedCrossSpaceFieldBindingsRevision: bindings.Revision,
	}
	for _, actor := range []store.Principal{editor, app} {
		assertCandidates(formCandidates(actor, "ios", "Ready to ship", 1), ios.ID)
		assertCandidates(formCandidates(actor, "", "Ready to ship", 0), ios.ID, android.ID)
		assertCandidates(formCandidates(actor, "ios", "Draft", 0))
		_, err = crossSpace.CrossSpaceFieldCandidates(ctx, store.CrossSpaceActorForTest(actor), source.ID, "bug", "delivery", store.CrossSpaceFieldCandidateQueryInput{
			BusinessLineID: "other", SourceTitle: "Ready to ship",
		})
		requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
		fromSource, err := crossSpace.ListCrossSpaceLinkCandidates(ctx, store.CrossSpaceActorForTest(actor), source.ID, anchor.ID, store.CrossSpaceCandidateQueryInput{
			RelationID: relation.ID, Limit: 1,
		})
		must(t, err)
		assertCandidates(fromSource, ios.ID)
		fromTarget, err := crossSpace.ListCrossSpaceLinkCandidates(ctx, store.CrossSpaceActorForTest(actor), target.ID, android.ID, store.CrossSpaceCandidateQueryInput{RelationID: relation.ID})
		must(t, err)
		assertCandidates(fromTarget)
		for _, rejected := range []store.Record{closed, wrongTitle, android} {
			_, err = link(actor, source, anchor, target, rejected, nil)
			requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
			_, err = link(actor, target, rejected, source, anchor, nil)
			requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
		}
		_, err = link(actor, source, anchor, target, android, &guard)
		requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
		_, err = link(actor, source, notReady, target, ios, nil)
		requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
		_, err = createRecordForTest(repo, ctx, actor, source.ID, store.CreateRecordInput{
			TypeID: "bug", Title: "Ready rollback", BusinessLineID: "ios",
			CrossSpaceFieldValues: map[string][]store.CrossSpaceFieldValue{"delivery": {{ProjectID: target.ID, RecordID: android.ID}}},
		}, "")
		requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
		_, err = createRecordForTest(repo, ctx, actor, source.ID, store.CreateRecordInput{
			TypeID: "bug", Title: "Draft rollback", BusinessLineID: "ios",
			CrossSpaceFieldValues: map[string][]store.CrossSpaceFieldValue{"delivery": {{ProjectID: target.ID, RecordID: ios.ID}}},
		}, "")
		requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
	}
	var rolledBack int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM records WHERE (tenant_id, project_id) = ($1, $2)
		AND title IN ('Ready rollback', 'Draft rollback')`, admin.TenantID, source.ID).Scan(&rolledBack))
	if rolledBack != 0 {
		t.Fatal("out-of-scope field input committed work item creation")
	}
	submitted, err := createRecordForTest(repo, ctx, editor, source.ID, store.CreateRecordInput{
		TypeID: "bug", Title: "Ready for delivery", BusinessLineID: "ios",
		CrossSpaceFieldValues: map[string][]store.CrossSpaceFieldValue{"delivery": {{ProjectID: target.ID, RecordID: ios.ID}}},
	}, "")
	must(t, err)
	createdLinks, err := crossSpace.ListCrossSpaceRecordLinks(ctx, store.CrossSpaceActorForTest(editor), source.ID, submitted.ID, store.CrossSpaceLinkQueryInput{})
	must(t, err)
	if len(createdLinks.Items) != 1 || createdLinks.Items[0].Record.ID != ios.ID {
		t.Fatalf("valid creation did not commit the edge: %+v", createdLinks)
	}

	draftPage := formCandidates(editor, "", "Ready to ship", 1)
	if len(draftPage.Items) != 1 || draftPage.NextCursor == "" {
		t.Fatalf("expected a draft candidate cursor: %+v", draftPage)
	}
	_, err = crossSpace.CrossSpaceFieldCandidates(ctx, store.CrossSpaceActorForTest(editor), source.ID, "bug", "delivery", store.CrossSpaceFieldCandidateQueryInput{
		BusinessLineID: "ios", SourceTitle: "Ready to ship", Cursor: draftPage.NextCursor,
	})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	_, err = crossSpace.CrossSpaceFieldCandidates(ctx, store.CrossSpaceActorForTest(editor), source.ID, "bug", "delivery", store.CrossSpaceFieldCandidateQueryInput{
		SourceTitle: "Ready changed", Cursor: draftPage.NextCursor,
	})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")

	initial, err := link(editor, source, anchor, target, ios, &guard)
	must(t, err)
	ios = closeRecord(target, ios)
	assertCandidates(formCandidates(editor, "ios", "Ready to ship", 0))
	history, err := crossSpace.ListCrossSpaceRecordLinks(ctx, store.CrossSpaceActorForTest(editor), source.ID, anchor.ID, store.CrossSpaceLinkQueryInput{})
	must(t, err)
	if len(history.Items) != 1 || history.Items[0].ID != initial.ID {
		t.Fatalf("existing edge not visible after counterpart left scope: %+v", history)
	}
	replay, err := link(app, target, ios, source, anchor, nil)
	must(t, err)
	if replay.ID != initial.ID {
		t.Fatalf("expected original edge on replay, got %+v", replay)
	}
	must(t, crossSpace.DeleteCrossSpaceFieldRecordLink(ctx, store.CrossSpaceActorForTest(editor), source.ID, anchor.ID, initial.ID, guard))
	_, err = link(editor, source, anchor, target, ios, nil)
	requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
}
