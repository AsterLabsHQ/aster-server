package store_test

import (
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
)

func TestCrossSpaceRecordTypeLifecycleOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.CrossSpaceStoreForTest(db)
	crossSpace := store.CrossSpaceServiceForTest(repo)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "带关联字段的空间")
	must(t, err)
	draft := sampleProjectDefinition()
	draft.Revision = 1
	draft.Types[0].CrossSpaceFields = []store.ProjectCrossSpaceFieldDefinition{{
		ID: "delivery", Name: "交付", Contexts: []string{"create", "detail"},
	}}
	release := publishDefinitionFixture(t, repo, admin, space.ID, draft)
	source, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{
		Name: "关联来源项目", SpaceID: space.ID}, release.Revision)
	must(t, err)
	target := createLinkTestProject(t, repo, admin, "会采用停用配置的项目")
	relation, err := crossSpace.CreateCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(admin), source.SpaceID, store.CreateCrossSpaceRelationInput{
		Name: "交付", ReverseName: "交付来源",
		Source: store.CrossSpaceRelationEndpoint{SpaceID: source.SpaceID, ProjectID: source.ID, TypeID: "bug"},
		Target: store.CrossSpaceRelationEndpoint{SpaceID: target.SpaceID, ProjectID: target.ID, TypeID: "bug"},
	})
	must(t, err)
	relation, err = crossSpace.AcceptCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(admin), target.SpaceID, relation.ID, relation.Revision)
	must(t, err)
	binding, err := crossSpace.ReplaceProjectCrossSpaceFieldBindings(ctx, store.CrossSpaceActorForTest(admin), source.ID, store.ReplaceProjectCrossSpaceFieldBindingsInput{
		Bindings: []store.ProjectCrossSpaceFieldBinding{{TypeID: "bug", FieldID: "delivery", RelationID: relation.ID}},
	})
	must(t, err)
	install := installLinkTestApplication(t, repo, admin, source, "跨空间关联应用", "editor",
		[]string{store.ApplicationScopeWorkItemsRead, store.ApplicationScopeWorkItemsWrite})
	for _, project := range []store.Project{source, target} {
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
		must(t, err)
		if project.ID != source.ID {
			_, err = openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, install.Installation.ID, project.ID, "editor")
			must(t, err)
		}
	}
	app := issueEventTestPrincipal(t, repo, install, nil)
	makePeer := func(project store.Project, title string) store.Record {
		t.Helper()
		record, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "bug", Title: title}, "")
		must(t, err)
		return record
	}
	peer := makePeer(target, "已关联工作项")
	alternate := makePeer(target, "待关联工作项")
	input := store.CreateRecordInput{
		TypeID: "bug", Title: "已有跨空间关联的工作项",
		ExpectedCrossSpaceFieldBindingsRevision: &binding.Revision,
		CrossSpaceFieldValues:                   map[string][]store.CrossSpaceFieldValue{"delivery": {{ProjectID: target.ID, RecordID: peer.ID}}},
	}
	anchor, err := createRecordForTest(repo, ctx, editor, source.ID, input, "initial-cross-space-edge")
	must(t, err)
	initial, err := crossSpace.ListCrossSpaceRecordLinks(ctx, store.CrossSpaceActorForTest(editor), source.ID, anchor.ID, store.CrossSpaceLinkQueryInput{})
	must(t, err)
	if len(initial.Items) != 1 {
		t.Fatalf("expected one initial edge: %+v", initial)
	}
	link := initial.Items[0]
	query := store.CrossSpaceCandidateQueryInput{RelationID: relation.ID}
	lookup := func(actor store.Principal, project store.Project, record store.Record, count int) store.CrossSpaceCandidatePage {
		t.Helper()
		page, err := crossSpace.ListCrossSpaceLinkCandidates(ctx, store.CrossSpaceActorForTest(actor), project.ID, record.ID, query)
		must(t, err)
		if len(page.Items) != count || page.Items == nil || page.NextCursor != "" {
			t.Fatalf("wanted %d candidates from %s: %+v", count, project.Name, page)
		}
		return page
	}
	publish := func(project store.Project, disabled bool) definitionVersion {
		t.Helper()
		draft, err := definitionFixtureDraft(ctx, repo, admin, project.SpaceID)
		must(t, err)
		for i := range draft.Types {
			if draft.Types[i].ID == "bug" {
				draft.Types[i].Disabled = disabled
			}
		}
		return publishDefinitionFixture(t, repo, admin, project.SpaceID, draft)
	}
	adopt := func(project store.Project, expected int64, release definitionVersion) int64 {
		t.Helper()
		cfg, err := publishDefinitionFixtureToProject(ctx, repo, admin, project.ID, expected, release.Revision)
		must(t, err)
		return cfg.Revision
	}
	peerDisabled := publish(target, true)
	lookup(editor, source, anchor, 2)
	targetRevision := adopt(target, 1, peerDisabled)
	doLink := func(actor store.Principal, targetRecord store.Record, field *store.CrossSpaceFieldLinkGuard) (store.CrossSpaceRecordLink, error) {
		return crossSpace.CreateCrossSpaceRecordLink(ctx, store.CrossSpaceActorForTest(actor), source.ID, anchor.ID, store.CreateCrossSpaceRecordLinkInput{
			RelationID: relation.ID, TargetProjectID: target.ID, TargetRecordID: targetRecord.ID, Field: field,
		})
	}
	detailGuard := func() store.CrossSpaceFieldLinkGuard {
		t.Helper()
		form, err := readWorkItemRecordDetailForm(repo, ctx, editor, source.ID, anchor.ID)
		must(t, err)
		if len(form.CrossSpaceFields) != 1 || form.CrossSpaceFields[0].ReadOnly ||
			form.CrossSpaceFields[0].RelationID != relation.ID || form.CrossSpaceFieldBindingsRevision == nil {
			t.Fatalf("historical field lost its relation or unlink access: %+v", form.CrossSpaceFields)
		}
		return store.CrossSpaceFieldLinkGuard{
			FieldID: "delivery", ExpectedConfigRevision: form.ConfigRevision,
			ExpectedCrossSpaceFieldBindingsRevision: *form.CrossSpaceFieldBindingsRevision,
		}
	}
	outboxCount := func() int {
		t.Helper()
		var count int
		must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM event_outbox WHERE tenant_id = $1 AND project_id IN ($2, $3)`,
			admin.TenantID, source.ID, target.ID).Scan(&count))
		return count
	}
	before := outboxCount()
	for _, actor := range []store.Principal{editor, app} {
		page, err := crossSpace.ListCrossSpaceLinkCandidates(ctx, store.CrossSpaceActorForTest(actor), source.ID, anchor.ID, store.CrossSpaceCandidateQueryInput{
			RelationID: relation.ID, Limit: 1,
		})
		must(t, err)
		if len(page.Items) != 0 || page.NextCursor != "" {
			t.Fatalf("disabled candidates must be filtered before pagination: %+v", page)
		}
		lookup(actor, target, peer, 0)
		candidates, err := crossSpace.CrossSpaceFieldCandidates(ctx, store.CrossSpaceActorForTest(actor), source.ID, "bug", "delivery", store.CrossSpaceFieldCandidateQueryInput{Limit: 1})
		must(t, err)
		if len(candidates.Items) != 0 || candidates.NextCursor != "" {
			t.Fatalf("disabled create-form candidates must be filtered before pagination: %+v", candidates)
		}
		links, err := crossSpace.ListCrossSpaceRecordLinks(ctx, store.CrossSpaceActorForTest(actor), target.ID, peer.ID, store.CrossSpaceLinkQueryInput{})
		must(t, err)
		if len(links.Items) != 1 || links.Items[0].ID != link.ID ||
			!slices.ContainsFunc(links.Relations, func(option store.CrossSpaceRelation) bool { return option.ID == relation.ID }) {
			t.Fatalf("historical edge disappeared after type adoption: %+v", links)
		}
		replayedLink, err := doLink(actor, peer, nil)
		must(t, err)
		if replayedLink.ID != link.ID {
			t.Fatalf("replay did not preserve the old edge: %+v", replayedLink)
		}
		_, err = doLink(actor, alternate, nil)
		requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
		guard := detailGuard()
		_, err = doLink(actor, alternate, &guard)
		requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
		failed := input
		failed.Title = "回滚的新建工作项"
		_, err = createRecordForTest(repo, ctx, actor, source.ID, failed, "cross-space-rejected")
		requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
	}
	replayedRecord, err := createRecordForTest(repo, ctx, editor, source.ID, input, "initial-cross-space-edge")
	must(t, err)
	if replayedRecord.ID != anchor.ID || outboxCount() != before {
		t.Fatal("disabled peer changed the creation replay or emitted a failed mutation event")
	}
	var failedRecords int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM records WHERE tenant_id = $1 AND project_id = $2 AND title = $3`,
		admin.TenantID, source.ID, "回滚的新建工作项").Scan(&failedRecords))
	if failedRecords != 0 {
		t.Fatal("failed cross-space form creation committed a new record")
	}

	sourceRevision := adopt(source, 1, publish(source, true))
	lookup(editor, source, anchor, 0)
	_, err = crossSpace.CrossSpaceFieldCandidates(ctx, store.CrossSpaceActorForTest(editor), source.ID, "bug", "delivery", store.CrossSpaceFieldCandidateQueryInput{})
	requireDomainError(t, err, http.StatusConflict, "work_item_type_disabled")
	_, err = crossSpace.CreateCrossSpaceRecordLink(ctx, store.CrossSpaceActorForTest(editor), target.ID, alternate.ID, store.CreateCrossSpaceRecordLinkInput{
		RelationID: relation.ID, TargetProjectID: source.ID, TargetRecordID: anchor.ID,
	})
	requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
	must(t, crossSpace.DeleteCrossSpaceFieldRecordLink(ctx, store.CrossSpaceActorForTest(editor), source.ID, anchor.ID, link.ID, detailGuard()))

	adopt(target, targetRevision, publish(target, false))
	lookup(editor, source, anchor, 0)
	adopt(source, sourceRevision, publish(source, false))
	lookup(editor, source, anchor, 2)
	resumed, err := doLink(app, alternate, nil)
	must(t, err)
	if resumed.ID == link.ID || resumed.TargetRecordID != alternate.ID {
		t.Fatalf("re-enabled endpoints did not accept a new edge: %+v", resumed)
	}
	_, err = createRecordForTest(repo, ctx, editor, source.ID, store.CreateRecordInput{
		TypeID: "bug", Title: "回滚的新建工作项", CrossSpaceFieldValues: input.CrossSpaceFieldValues,
	}, "cross-space-rejected")
	must(t, err)
}
