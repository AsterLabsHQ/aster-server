package crossspace_test

import (
	"encoding/json"
	"net/http"
	"testing"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestCrossSpaceRelatedViewAttachAdjustmentsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	crossSpace := world.CrossSpace
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	must(t, world.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	main, err := world.Definition.CreateSpace(ctx, definitionActor(admin), "需求空间")
	must(t, err)
	peer, err := world.Definition.CreateSpace(ctx, definitionActor(admin), "交付空间")
	must(t, err)
	const viewID, sourceID, slotID = "linked-deliveries", "deliveries", "peer-deliveries"
	mainConfig := configmodel.ProjectDefinition{
		Types: []configmodel.ProjectWorkItemType{{ID: "bug", Key: "bug", Name: "需求", DetailFormID: "delivery-detail",
			CrossSpaceFields: []crossspacemodel.ProjectCrossSpaceFieldDefinition{{ID: slotID, Name: "交付", Contexts: []string{"detail"}}}}},
		Forms: []configmodel.ProjectForm{crossSpaceViewDetailForm("delivery-detail", configmodel.ProjectDetailRelatedView{
			ID: viewID, Name: "待交付", Columns: []configmodel.ProjectRelatedViewColumn{{Kind: "title"}},
			Sources: []configmodel.ProjectDetailRelatedViewSource{{ID: sourceID, Name: "待交付", CrossSpaceFieldID: slotID,
				CrossSpaceFilter: &crossspacemodel.CrossSpaceRelatedViewFilter{FieldKey: "progress", FieldKind: "select", Operator: "eq", Value: json.RawMessage(`"可交付"`)}}},
		})},
	}
	makeProject := func(spaceID, name string, config configmodel.ProjectDefinition) definitionmodel.Project {
		t.Helper()
		project, err := createConfiguredProject(ctx, world.Definition, admin, configmodel.CreateProjectInput{Name: name, SpaceID: spaceID}, config)
		must(t, err)
		_, err = world.Definition.SetProjectMember(ctx, definitionActor(admin), project.ID, editor.MemberID, "editor")
		must(t, err)
		return project
	}
	mainProject := makeProject(main.ID, "客户需求", mainConfig)
	makePeer := func(field, suffix string) definitionmodel.Project {
		t.Helper()
		config := configmodel.ProjectDefinition{
			Types: []configmodel.ProjectWorkItemType{{ID: "delivery", Key: "delivery", Name: "交付", FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: field}}}},
			Fields: []configmodel.ProjectField{{ID: field, Key: "progress", Name: "交付进度", Kind: "select",
				Options: []configmodel.Option{{ID: "waiting-" + suffix, Label: "待确认"}, {ID: "ready-" + suffix, Label: "可交付"}}}},
		}
		return makeProject(peer.ID, "交付-"+suffix, config)
	}
	// A relation connects two projects, so every candidate lives in the one peer project.
	left := makePeer("phase-a", "a")
	max := 2
	invitation, err := crossSpace.CreateCrossSpaceRelation(ctx, crossSpaceActor(admin), main.ID, crossspacemodel.CreateCrossSpaceRelationInput{
		Name: "关联交付", ReverseName: "需求来源", SourceMax: &max,
		Source: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: main.ID, ProjectID: mainProject.ID, TypeID: "bug"},
		Target: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: peer.ID, ProjectID: left.ID, TypeID: "delivery"},
	})
	must(t, err)
	relation, err := crossSpace.AcceptCrossSpaceRelation(ctx, crossSpaceActor(admin), peer.ID, invitation.ID, invitation.Revision)
	must(t, err)
	var bindingRevision int64
	bind := func(scope *crossspacemodel.CrossSpaceCandidateScope) {
		t.Helper()
		result, err := crossSpace.ReplaceProjectCrossSpaceFieldBindings(ctx, crossSpaceActor(admin), mainProject.ID, crossspacemodel.ReplaceProjectCrossSpaceFieldBindingsInput{
			ExpectedRevision: bindingRevision,
			Bindings:         []crossspacemodel.ProjectCrossSpaceFieldBinding{{TypeID: "bug", FieldID: slotID, RelationID: relation.ID, CandidateScope: scope}},
		})
		must(t, err)
		bindingRevision = result.Revision
	}
	bind(&crossspacemodel.CrossSpaceCandidateScope{})
	create := func(project definitionmodel.Project, kind, name string, values map[string]json.RawMessage) workitemmodel.Record {
		t.Helper()
		record, err := world.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: kind, Title: name, Values: values}, "")
		must(t, err)
		return record
	}
	anchor := create(mainProject, "bug", "需求", nil)
	a := create(left, "delivery", "第一组结果", map[string]json.RawMessage{"phase-a": json.RawMessage(`"waiting-a"`)})
	b := create(left, "delivery", "第二组结果", map[string]json.RawMessage{"phase-a": json.RawMessage(`"waiting-a"`)})
	c := create(left, "delivery", "容量外结果", map[string]json.RawMessage{"phase-a": json.RawMessage(`"waiting-a"`)})
	targets := []crossspacemodel.RelatedViewAttachTarget{{ProjectID: left.ID, RecordID: a.ID}, {ProjectID: left.ID, RecordID: b.ID}}
	guardFor := func() crossspacemodel.CrossSpaceRelatedViewGuard {
		t.Helper()
		page, err := crossSpace.ListCrossSpaceLinkCandidates(ctx, crossSpaceActor(editor), mainProject.ID, anchor.ID, crossspacemodel.CrossSpaceCandidateQueryInput{ViewID: viewID, SourceID: sourceID})
		must(t, err)
		if page.ViewGuard == nil {
			t.Fatal("expected a view guard even when no candidate currently matches the view condition")
		}
		return *page.ViewGuard
	}
	guard := guardFor()
	preview := func(guard crossspacemodel.CrossSpaceRelatedViewGuard, targets ...crossspacemodel.RelatedViewAttachTarget) (workitemmodel.RelatedViewAttachPreview, error) {
		return crossSpace.PreviewCrossSpaceRelatedViewAttach(ctx, crossSpaceActor(editor), mainProject.ID, anchor.ID, guard, targets)
	}
	confirm := func(hash string, targets ...crossspacemodel.RelatedViewAttachTarget) ([]crossspacemodel.CrossSpaceRecordLink, error) {
		return crossSpace.ConfirmCrossSpaceRelatedViewAttach(ctx, crossSpaceActor(editor), mainProject.ID, anchor.ID, guard, targets, hash)
	}
	assertEffects := func(updated, links int) {
		t.Helper()
		var editEvents, linkEvents, edges int
		must(t, db.QueryRowContext(ctx, `SELECT
			(SELECT count(*) FROM event_outbox WHERE tenant_id=$1 AND event_type='work_item.updated' AND payload #>> '{resource,id}' = ANY($4::text[])),
			(SELECT count(*) FROM event_outbox WHERE tenant_id=$1 AND event_type='work_item.cross_space_linked' AND payload #>> '{data,sourceRecordId}'=$3),
			(SELECT count(*) FROM cross_space_record_links WHERE tenant_id=$1 AND relation_id=$2 AND source_record_id=($3::text)::uuid)`,
			admin.TenantID, relation.ID, anchor.ID, []string{a.ID, b.ID, c.ID}).Scan(&editEvents, &linkEvents, &edges))
		if editEvents != updated || linkEvents != links*2 || edges != links {
			t.Fatalf("wanted edited/linked %d/%d, got %d updates %d edge events %d edges", updated, links, editEvents, linkEvents, edges)
		}
	}
	plan, err := preview(guard, targets...)
	must(t, err)
	if plan.PreviewHash == "" || len(plan.Items) != 2 {
		t.Fatalf("expected a complete confirmation preview: %+v", plan)
	}
	for i := range targets {
		item := plan.Items[i]
		if item.RelatedViewAttachTarget != targets[i] || len(item.Changes) != 1 {
			t.Fatalf("wrong planned target or change set: %+v", item)
		}
		change := item.Changes[0]
		if change.FieldID != "phase-a" || change.BeforeLabel != "待确认" || change.AfterLabel != "可交付" || string(change.After) != `"ready-a"` {
			t.Fatalf("portable filter did not map peer option labels to current IDs: %+v", change)
		}
	}
	assertEffects(0, 0)
	for i, target := range targets {
		record, err := world.WorkItems.Record(ctx, workItemActor(editor), target.ProjectID, target.RecordID)
		must(t, err)
		field := plan.Items[i].Changes[0].FieldID
		if string(record.Values[field]) != string(plan.Items[i].Changes[0].Before) || string(record.WorkItemRevision) != plan.Items[i].Revision {
			t.Fatalf("preview persisted a proposed change: %+v", record)
		}
	}
	_, err = preview(guard, targets[0], targets[1], crossspacemodel.RelatedViewAttachTarget{ProjectID: left.ID, RecordID: c.ID})
	requireDomainError(t, err, http.StatusConflict, "relation_limit")
	_, err = confirm(plan.PreviewHash, targets[1], targets[0])
	requireDomainError(t, err, http.StatusConflict, "stale_related_view_attach_preview")
	assertEffects(0, 0)

	for _, value := range []string{"ready-a", "waiting-a"} {
		bind(&crossspacemodel.CrossSpaceCandidateScope{FieldConditions: []crossspacemodel.CrossSpaceCandidateFieldCondition{{FieldID: "phase-a", Kind: "select", Operator: "eq", Value: value}}})
		_, err = preview(guardFor(), targets[1])
		requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
		assertEffects(0, 0)
	}
	bind(&crossspacemodel.CrossSpaceCandidateScope{})
	guard = guardFor()
	plan, err = preview(guard, targets...)
	must(t, err)
	title := "第二组更新结果"
	_, err = world.WorkItems.UpdateRecord(ctx, workItemActor(editor), left.ID, b.ID, workitemtx.UpdateRecordTxInput{Revision: b.Revision, Title: &title})
	must(t, err)
	_, err = confirm(plan.PreviewHash, targets...)
	requireDomainError(t, err, http.StatusConflict, "stale_related_view_attach_preview")
	assertEffects(1, 0)
	plan, err = preview(guard, targets...)
	must(t, err)
	linked, err := confirm(plan.PreviewHash, targets...)
	must(t, err)
	if len(linked) != 2 || linked[0].TargetRecordID != a.ID || linked[1].TargetRecordID != b.ID {
		t.Fatalf("confirmed result did not preserve selected peer order: %+v", linked)
	}
	assertEffects(3, 2)
	_, err = confirm(plan.PreviewHash, targets...)
	requireDomainError(t, err, http.StatusConflict, "stale_related_view_attach_preview")
	assertEffects(3, 2)
}
