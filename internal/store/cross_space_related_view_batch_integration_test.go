package store_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/openplatformfixture"
)

func TestCrossSpaceRelatedViewBatchOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.CrossSpaceStoreForTest(db)
	crossSpace := store.CrossSpaceServiceForTest(repo)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	member := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	const viewID, slot = "deliveries", "peer-deliveries"
	sourceSpace, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "批量关联来源")
	must(t, err)
	peerSpace, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "批量关联目标")
	must(t, err)
	definition := sampleProjectDefinition()
	definition.Revision = 1
	peerRelease := publishDefinitionFixture(t, repo, admin, peerSpace.ID, definition)
	definition.Types[0].DetailFormID = "bug-detail"
	definition.Types[0].CrossSpaceFields = []store.ProjectCrossSpaceFieldDefinition{{ID: slot, Name: "交付", Contexts: []string{"detail"}}}
	source := store.ProjectDetailRelatedViewSource{ID: "delivery", Name: "已就绪交付", CrossSpaceFieldID: slot,
		CrossSpaceFilter: &store.CrossSpaceRelatedViewFilter{FieldKey: "priority", FieldKind: "select", Operator: "eq", Value: json.RawMessage(`"紧急"`)}}
	otherSource := source
	otherSource.ID = "other-delivery"
	definition.Forms = append(definition.Forms, crossSpaceViewDetailForm("bug-detail", store.ProjectDetailRelatedView{
		ID: viewID, Name: "交付", Sources: []store.ProjectDetailRelatedViewSource{source, otherSource}, Columns: []store.ProjectRelatedViewColumn{{Kind: "title"}},
	}))
	mainRelease := publishDefinitionFixture(t, repo, admin, sourceSpace.ID, definition)
	makeProject := func(space store.Space, revision int64, name string) store.Project {
		t.Helper()
		project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: name, SpaceID: space.ID}, revision)
		must(t, err)
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, member.MemberID, "editor")
		must(t, err)
		return project
	}
	main := makeProject(sourceSpace, mainRelease.Revision, "需求")
	// A relation connects two projects, so every candidate lives in the one peer project.
	left := makeProject(peerSpace, peerRelease.Revision, "交付组")
	capacity := 2
	pending, err := crossSpace.CreateCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(admin), sourceSpace.ID, store.CreateCrossSpaceRelationInput{
		Name: "交付", ReverseName: "需求", SourceMax: &capacity,
		Source: store.CrossSpaceRelationEndpoint{SpaceID: sourceSpace.ID, ProjectID: main.ID, TypeID: "bug"},
		Target: store.CrossSpaceRelationEndpoint{SpaceID: peerSpace.ID, ProjectID: left.ID, TypeID: "bug"},
	})
	must(t, err)
	relation, err := crossSpace.AcceptCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(admin), peerSpace.ID, pending.ID, pending.Revision)
	must(t, err)
	_, err = crossSpace.ReplaceProjectCrossSpaceFieldBindings(ctx, store.CrossSpaceActorForTest(admin), main.ID, store.ReplaceProjectCrossSpaceFieldBindingsInput{
		Bindings: []store.ProjectCrossSpaceFieldBinding{{TypeID: "bug", FieldID: slot, RelationID: relation.ID,
			CandidateScope: &store.CrossSpaceCandidateScope{TitleContains: "交付"}}},
	})
	must(t, err)
	create := func(project store.Project, title, priority string) store.RelatedViewAttachTarget {
		t.Helper()
		record, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{Title: title, TypeID: "bug",
			Values: map[string]json.RawMessage{"priority": json.RawMessage(priority)}}, "")
		must(t, err)
		return store.RelatedViewAttachTarget{ProjectID: project.ID, RecordID: record.ID}
	}
	anchor := create(main, "需求", `"urgent"`)
	a := create(left, "交付甲", `"urgent"`)
	b := create(left, "交付乙", `"urgent"`)
	c := create(left, "交付丙", `"urgent"`)
	d := create(left, "交付丁", `"urgent"`)
	filterMismatch := create(left, "交付另行处理", `"normal"`)
	outsideScope := create(left, "审核材料", `"urgent"`)
	pickerGuard := func(actor store.Principal, anchor store.RelatedViewAttachTarget) store.CrossSpaceRelatedViewGuard {
		t.Helper()
		page, err := crossSpace.ListCrossSpaceLinkCandidates(ctx, store.CrossSpaceActorForTest(actor), anchor.ProjectID, anchor.RecordID, store.CrossSpaceCandidateQueryInput{ViewID: viewID, SourceID: source.ID})
		must(t, err)
		if page.ViewGuard == nil {
			t.Fatal("expected active view guard")
		}
		return *page.ViewGuard
	}
	guard := pickerGuard(member, anchor)
	attach := func(actor store.Principal, anchor store.RelatedViewAttachTarget, guard store.CrossSpaceRelatedViewGuard,
		targets ...store.RelatedViewAttachTarget) ([]store.CrossSpaceRecordLink, error) {
		return crossSpace.BatchCreateCrossSpaceLinksFromView(ctx, store.CrossSpaceActorForTest(actor), anchor.ProjectID, anchor.RecordID, guard, targets)
	}
	assertPersisted := func(anchor store.RelatedViewAttachTarget, expected int) {
		t.Helper()
		var links, events int
		must(t, db.QueryRowContext(ctx, `SELECT
			(SELECT count(*) FROM cross_space_record_links WHERE tenant_id=$1 AND relation_id=$2 AND source_record_id=($3::text)::uuid),
			(SELECT count(*) FROM event_outbox WHERE tenant_id=$1 AND event_type='work_item.cross_space_linked'
				AND payload #>> '{data,sourceRecordId}'=$3)`, admin.TenantID, relation.ID, anchor.RecordID).Scan(&links, &events))
		if links != expected || events != 2*expected {
			t.Fatalf("wanted %d persisted links and %d events, got %d links and %d events", expected, 2*expected, links, events)
		}
	}
	for _, bad := range [][]store.RelatedViewAttachTarget{nil, {a, a}, {anchor}, make([]store.RelatedViewAttachTarget, store.MaxRelatedViewAttachTargets+1)} {
		_, err := attach(member, anchor, guard, bad...)
		requireDomainError(t, err, http.StatusBadRequest, "invalid_related_view_attach_targets")
	}
	wrongSource := guard
	wrongSource.SourceID = otherSource.ID
	_, err = attach(member, anchor, wrongSource, a, b)
	requireDomainError(t, err, http.StatusConflict, "stale_cross_space_view")
	_, err = attach(member, anchor, guard, a, filterMismatch)
	requireDomainError(t, err, http.StatusConflict, "cross_space_related_view_filter_mismatch")
	assertPersisted(anchor, 0)
	_, err = attach(member, anchor, guard, a, outsideScope)
	requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
	assertPersisted(anchor, 0)
	_, err = attach(member, anchor, guard, a, b, c)
	requireDomainError(t, err, http.StatusConflict, "relation_limit")
	assertPersisted(anchor, 0)
	linked, err := attach(member, anchor, guard, b, a)
	must(t, err)
	if len(linked) != 2 || linked[0].Record.ID != b.RecordID || linked[0].Record.ProjectID != b.ProjectID ||
		linked[1].Record.ID != a.RecordID || linked[1].Record.ProjectID != a.ProjectID {
		t.Fatalf("batch did not return cross-project records in submission order: %+v", linked)
	}
	retry, err := attach(member, anchor, guard, a, b)
	must(t, err)
	if len(retry) != 2 || retry[0].ID != linked[1].ID || retry[1].ID != linked[0].ID {
		t.Fatalf("retry created new links or reordered targets: %+v", retry)
	}
	assertPersisted(anchor, 2)

	appAnchor := create(main, "应用需求", `"urgent"`)
	scopes := []string{store.ApplicationScopeWorkItemsRead, store.ApplicationScopeWorkItemsWrite}
	appDefinition, err := openPlatformTestService(repo).CreateApplication(ctx, openPlatformSubject(admin), admin.RequestID, openplatformfixture.CreateApplicationInput{Name: "批量关联应用", Scopes: scopes})
	must(t, err)
	installation, err := openPlatformTestService(repo).InstallApplication(ctx, openPlatformSubject(admin), admin.RequestID, openplatformfixture.InstallApplicationInput{ApplicationID: appDefinition.ID, Scopes: scopes})
	must(t, err)
	for _, project := range []store.Project{main, left} {
		_, err := openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, installation.Installation.ID, project.ID, "editor")
		must(t, err)
	}
	application := func(scopes []string) store.Principal {
		t.Helper()
		token, err := openPlatformTestService(repo).IssueApplicationToken(ctx, installation.ClientID, installation.ClientSecret, scopes)
		must(t, err)
		actor, err := resolveOpenPlatformTestPrincipal(ctx, repo, token.AccessToken)
		must(t, err)
		return actor
	}
	app := application(scopes)
	appGuard := pickerGuard(app, appAnchor)
	for _, scope := range scopes {
		_, err := attach(application([]string{scope}), appAnchor, appGuard, a, b)
		requireDomainError(t, err, http.StatusForbidden, "insufficient_scope")
	}
	must(t, openPlatformTestService(repo).RemoveApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, installation.Installation.ID, left.ID))
	_, err = attach(app, appAnchor, appGuard, a, b)
	requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
	assertPersisted(appAnchor, 0)
	_, err = openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, installation.Installation.ID, left.ID, "editor")
	must(t, err)
	_, err = attach(app, appAnchor, appGuard, a, c)
	must(t, err)
	assertPersisted(appAnchor, 2)

	concurrentAnchor := create(main, "并发需求", `"urgent"`)
	concurrentGuard := pickerGuard(member, concurrentAnchor)
	concurrentContext, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	start := make(chan struct{})
	results := make(chan error, 2)
	for _, targets := range [][]store.RelatedViewAttachTarget{{a, b}, {d, c}} {
		go func() {
			<-start
			_, err := crossSpace.BatchCreateCrossSpaceLinksFromView(concurrentContext, store.CrossSpaceActorForTest(member), concurrentAnchor.ProjectID, concurrentAnchor.RecordID, concurrentGuard, targets)
			results <- err
		}()
	}
	close(start)
	first, second := <-results, <-results
	if first != nil && second != nil || first == nil && second == nil {
		t.Fatalf("exactly one overlapping batch must fit the shared capacity: first=%v second=%v", first, second)
	}
	if first != nil {
		requireDomainError(t, first, http.StatusConflict, "relation_limit")
	} else {
		requireDomainError(t, second, http.StatusConflict, "relation_limit")
	}
	assertPersisted(concurrentAnchor, 2)
	_, err = crossSpace.RevokeCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(admin), sourceSpace.ID, relation.ID, relation.Revision)
	must(t, err)
	_, err = attach(member, anchor, guard, a, b)
	requireDomainError(t, err, http.StatusConflict, "stale_cross_space_relation_revision")
}
