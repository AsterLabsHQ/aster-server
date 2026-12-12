package crossspace_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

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

func TestCrossSpaceRelatedViewBatchOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	crossSpace := world.CrossSpace
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	member := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	must(t, world.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	const viewID, slot = "deliveries", "peer-deliveries"
	sourceSpace, err := world.Definition.CreateSpace(ctx, definitionActor(admin), "批量关联来源")
	must(t, err)
	peerSpace, err := world.Definition.CreateSpace(ctx, definitionActor(admin), "批量关联目标")
	must(t, err)
	definition := projectfixture.SampleDefinition()
	peerTemplate, err := projectfixture.PublishTemplate(ctx, world.Definition, definitionActor(admin), peerSpace.ID, definition)
	must(t, err)
	definition.Types[0].DetailFormID = "bug-detail"
	definition.Types[0].CrossSpaceFields = []crossspacecontract.ProjectCrossSpaceFieldDefinition{{ID: slot, Name: "交付", Contexts: []string{"detail"}}}
	source := configmodel.ProjectDetailRelatedViewSource{ID: "delivery", Name: "已就绪交付", CrossSpaceFieldID: slot,
		CrossSpaceFilter: &crossspacecontract.CrossSpaceRelatedViewFilter{FieldKey: "priority", FieldKind: "select", Operator: "eq", Value: json.RawMessage(`"紧急"`)}}
	otherSource := source
	otherSource.ID = "other-delivery"
	definition.Forms = append(definition.Forms, crossSpaceViewDetailForm("bug-detail", configmodel.ProjectDetailRelatedView{
		ID: viewID, Name: "交付", Sources: []configmodel.ProjectDetailRelatedViewSource{source, otherSource}, Columns: []configmodel.ProjectRelatedViewColumn{{Kind: "title"}},
	}))
	mainTemplate, err := projectfixture.PublishTemplate(ctx, world.Definition, definitionActor(admin), sourceSpace.ID, definition)
	must(t, err)
	makeProject := func(space definitioncontract.Space, template configmodel.Template, name string) definitioncontract.Project {
		t.Helper()
		project, err := world.Definition.CreateProject(ctx, definitionActor(admin), configmodel.CreateProjectInput{Name: name, SpaceID: space.ID, TemplateID: template.ID, TemplateRevision: template.Revision})
		must(t, err)
		_, err = world.Definition.SetProjectMember(ctx, definitionActor(admin), project.ID, member.MemberID, "editor")
		must(t, err)
		return project
	}
	main := makeProject(sourceSpace, mainTemplate, "需求")
	// A relation connects two projects, so every candidate lives in the one peer project.
	left := makeProject(peerSpace, peerTemplate, "交付组")
	capacity := 2
	pending, err := crossSpace.CreateCrossSpaceRelation(ctx, crossSpaceActor(admin), sourceSpace.ID, crossspacecontract.CreateCrossSpaceRelationInput{
		Name: "交付", ReverseName: "需求", SourceMax: &capacity,
		Source: crossspacecontract.CrossSpaceRelationEndpoint{SpaceID: sourceSpace.ID, ProjectID: main.ID, TypeID: "bug"},
		Target: crossspacecontract.CrossSpaceRelationEndpoint{SpaceID: peerSpace.ID, ProjectID: left.ID, TypeID: "bug"},
	})
	must(t, err)
	relation, err := crossSpace.AcceptCrossSpaceRelation(ctx, crossSpaceActor(admin), peerSpace.ID, pending.ID, pending.Revision)
	must(t, err)
	_, err = crossSpace.ReplaceProjectCrossSpaceFieldBindings(ctx, crossSpaceActor(admin), main.ID, crossspacecontract.ReplaceProjectCrossSpaceFieldBindingsInput{
		Bindings: []crossspacecontract.ProjectCrossSpaceFieldBinding{{TypeID: "bug", FieldID: slot, RelationID: relation.ID,
			CandidateScope: &crossspacecontract.CrossSpaceCandidateScope{TitleContains: "交付"}}},
	})
	must(t, err)
	create := func(project definitioncontract.Project, title, priority string) crossspacecontract.RelatedViewAttachTarget {
		t.Helper()
		record, err := world.WorkItems.CreateRecord(ctx, workItemActor(admin), project.ID, workitemcontract.CreateWorkItemInput{Title: title, TypeID: "bug",
			Values: map[string]json.RawMessage{"priority": json.RawMessage(priority)}}, "")
		must(t, err)
		return crossspacecontract.RelatedViewAttachTarget{ProjectID: project.ID, RecordID: record.ID}
	}
	anchor := create(main, "需求", `"urgent"`)
	a := create(left, "交付甲", `"urgent"`)
	b := create(left, "交付乙", `"urgent"`)
	c := create(left, "交付丙", `"urgent"`)
	d := create(left, "交付丁", `"urgent"`)
	filterMismatch := create(left, "交付另行处理", `"normal"`)
	outsideScope := create(left, "审核材料", `"urgent"`)
	pickerGuard := func(actor testworld.Actor, anchor crossspacecontract.RelatedViewAttachTarget) crossspacecontract.CrossSpaceRelatedViewGuard {
		t.Helper()
		page, err := crossSpace.ListCrossSpaceLinkCandidates(ctx, crossSpaceActor(actor), anchor.ProjectID, anchor.RecordID, crossspacecontract.CrossSpaceCandidateQueryInput{ViewID: viewID, SourceID: source.ID})
		must(t, err)
		if page.ViewGuard == nil {
			t.Fatal("expected active view guard")
		}
		return *page.ViewGuard
	}
	guard := pickerGuard(member, anchor)
	attach := func(actor testworld.Actor, anchor crossspacecontract.RelatedViewAttachTarget, guard crossspacecontract.CrossSpaceRelatedViewGuard,
		targets ...crossspacecontract.RelatedViewAttachTarget) ([]crossspacecontract.CrossSpaceRecordLink, error) {
		return crossSpace.BatchCreateCrossSpaceLinksFromView(ctx, crossSpaceActor(actor), anchor.ProjectID, anchor.RecordID, guard, targets)
	}
	assertPersisted := func(anchor crossspacecontract.RelatedViewAttachTarget, expected int) {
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
	for _, bad := range [][]crossspacecontract.RelatedViewAttachTarget{nil, {a, a}, {anchor}, make([]crossspacecontract.RelatedViewAttachTarget, crossspacecontract.MaxRelatedViewAttachTargets+1)} {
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
	scopes := []string{openplatform.ApplicationScopeWorkItemsRead, openplatform.ApplicationScopeWorkItemsWrite}
	appDefinition, err := world.OpenPlatform.CreateApplication(ctx, actorSubject(admin), admin.RequestID, openplatform.CreateApplicationInput{Name: "批量关联应用", Scopes: scopes})
	must(t, err)
	installation, err := world.OpenPlatform.InstallApplication(ctx, actorSubject(admin), admin.RequestID, openplatform.InstallApplicationInput{ApplicationID: appDefinition.ID, Scopes: scopes})
	must(t, err)
	for _, project := range []definitioncontract.Project{main, left} {
		_, err := world.OpenPlatform.SetApplicationProjectGrant(ctx, actorSubject(admin), admin.RequestID, installation.Installation.ID, project.ID, "editor")
		must(t, err)
	}
	application := func(scopes []string) testworld.Actor {
		t.Helper()
		token, err := world.OpenPlatform.IssueApplicationToken(ctx, installation.Installation.TenantID, installation.ClientID, installation.ClientSecret, scopes)
		must(t, err)
		actor, err := resolveOpenPlatformTestPrincipal(ctx, world, token.AccessToken)
		must(t, err)
		return actor
	}
	app := application(scopes)
	appGuard := pickerGuard(app, appAnchor)
	for _, scope := range scopes {
		_, err := attach(application([]string{scope}), appAnchor, appGuard, a, b)
		requireDomainError(t, err, http.StatusForbidden, "insufficient_scope")
	}
	must(t, world.OpenPlatform.RemoveApplicationProjectGrant(ctx, actorSubject(admin), admin.RequestID, installation.Installation.ID, left.ID))
	_, err = attach(app, appAnchor, appGuard, a, b)
	requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
	assertPersisted(appAnchor, 0)
	_, err = world.OpenPlatform.SetApplicationProjectGrant(ctx, actorSubject(admin), admin.RequestID, installation.Installation.ID, left.ID, "editor")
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
	for _, targets := range [][]crossspacecontract.RelatedViewAttachTarget{{a, b}, {d, c}} {
		go func() {
			<-start
			_, err := crossSpace.BatchCreateCrossSpaceLinksFromView(concurrentContext, crossSpaceActor(member), concurrentAnchor.ProjectID, concurrentAnchor.RecordID, concurrentGuard, targets)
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
	_, err = crossSpace.RevokeCrossSpaceRelation(ctx, crossSpaceActor(admin), sourceSpace.ID, relation.ID, relation.Revision)
	must(t, err)
	_, err = attach(member, anchor, guard, a, b)
	requireDomainError(t, err, http.StatusConflict, "stale_cross_space_relation_revision")
}
