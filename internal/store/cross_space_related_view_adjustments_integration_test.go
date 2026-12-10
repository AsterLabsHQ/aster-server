package store_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/workitemfixture"
)

func TestCrossSpaceRelatedViewAttachAdjustmentsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.CrossSpaceStoreForTest(db)
	crossSpace := store.CrossSpaceServiceForTest(repo)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	main, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "需求空间")
	must(t, err)
	peer, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "交付空间")
	must(t, err)
	const viewID, sourceID, slotID = "linked-deliveries", "deliveries", "peer-deliveries"
	mainRelease := publishDefinitionFixture(t, repo, admin, main.ID, store.ProjectDefinition{Revision: 1,
		Types: []store.ProjectWorkItemType{{ID: "bug", Key: "bug", Name: "需求", DetailFormID: "delivery-detail",
			CrossSpaceFields: []store.ProjectCrossSpaceFieldDefinition{{ID: slotID, Name: "交付", Contexts: []string{"detail"}}}}},
		Forms: []store.ProjectForm{crossSpaceViewDetailForm("delivery-detail", store.ProjectDetailRelatedView{
			ID: viewID, Name: "待交付", Columns: []store.ProjectRelatedViewColumn{{Kind: "title"}},
			Sources: []store.ProjectDetailRelatedViewSource{{ID: sourceID, Name: "待交付", CrossSpaceFieldID: slotID,
				CrossSpaceFilter: &store.CrossSpaceRelatedViewFilter{FieldKey: "progress", FieldKind: "select", Operator: "eq", Value: json.RawMessage(`"可交付"`)}}},
		})},
	})
	makeProject := func(spaceID, name string, revision int64) store.Project {
		t.Helper()
		project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: name, SpaceID: spaceID}, revision)
		must(t, err)
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
		must(t, err)
		return project
	}
	mainProject := makeProject(main.ID, "客户需求", mainRelease.Revision)
	makePeer := func(field, suffix string, draftRevision int64) (store.Project, int64) {
		t.Helper()
		release := publishDefinitionFixture(t, repo, admin, peer.ID, store.ProjectDefinition{
			Revision: draftRevision,
			Types:    []store.ProjectWorkItemType{{ID: "delivery", Key: "delivery", Name: "交付", FieldBindings: []store.ProjectFieldBinding{{FieldID: field}}}},
			Fields: []store.ProjectField{{ID: field, Key: "progress", Name: "交付进度", Kind: "select",
				Options: []store.Option{{ID: "waiting-" + suffix, Label: "待确认"}, {ID: "ready-" + suffix, Label: "可交付"}}}},
		})
		return makeProject(peer.ID, "交付-"+suffix, release.Revision), release.Configuration.Revision
	}
	// A relation connects two projects, so every candidate lives in the one peer project.
	left, _ := makePeer("phase-a", "a", 1)
	max := 2
	invitation, err := crossSpace.CreateCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(admin), main.ID, store.CreateCrossSpaceRelationInput{
		Name: "关联交付", ReverseName: "需求来源", SourceMax: &max,
		Source: store.CrossSpaceRelationEndpoint{SpaceID: main.ID, ProjectID: mainProject.ID, TypeID: "bug"},
		Target: store.CrossSpaceRelationEndpoint{SpaceID: peer.ID, ProjectID: left.ID, TypeID: "delivery"},
	})
	must(t, err)
	relation, err := crossSpace.AcceptCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(admin), peer.ID, invitation.ID, invitation.Revision)
	must(t, err)
	var bindingRevision int64
	bind := func(scope *store.CrossSpaceCandidateScope) {
		t.Helper()
		result, err := crossSpace.ReplaceProjectCrossSpaceFieldBindings(ctx, store.CrossSpaceActorForTest(admin), mainProject.ID, store.ReplaceProjectCrossSpaceFieldBindingsInput{
			ExpectedRevision: bindingRevision,
			Bindings:         []store.ProjectCrossSpaceFieldBinding{{TypeID: "bug", FieldID: slotID, RelationID: relation.ID, CandidateScope: scope}},
		})
		must(t, err)
		bindingRevision = result.Revision
	}
	bind(nil)
	create := func(project store.Project, kind, name string, values map[string]json.RawMessage) store.Record {
		t.Helper()
		record, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: kind, Title: name, Values: values}, "")
		must(t, err)
		return record
	}
	anchor := create(mainProject, "bug", "需求", nil)
	a := create(left, "delivery", "第一组结果", map[string]json.RawMessage{"phase-a": json.RawMessage(`"waiting-a"`)})
	b := create(left, "delivery", "第二组结果", map[string]json.RawMessage{"phase-a": json.RawMessage(`"waiting-a"`)})
	c := create(left, "delivery", "容量外结果", map[string]json.RawMessage{"phase-a": json.RawMessage(`"waiting-a"`)})
	targets := []store.RelatedViewAttachTarget{{ProjectID: left.ID, RecordID: a.ID}, {ProjectID: left.ID, RecordID: b.ID}}
	guardFor := func() store.CrossSpaceRelatedViewGuard {
		t.Helper()
		page, err := crossSpace.ListCrossSpaceLinkCandidates(ctx, store.CrossSpaceActorForTest(editor), mainProject.ID, anchor.ID, store.CrossSpaceCandidateQueryInput{ViewID: viewID, SourceID: sourceID})
		must(t, err)
		if page.ViewGuard == nil {
			t.Fatal("expected a view guard even when no candidate currently matches the view condition")
		}
		return *page.ViewGuard
	}
	guard := guardFor()
	preview := func(guard store.CrossSpaceRelatedViewGuard, targets ...store.RelatedViewAttachTarget) (workitemfixture.RelatedViewAttachPreview, error) {
		return crossSpace.PreviewCrossSpaceRelatedViewAttach(ctx, store.CrossSpaceActorForTest(editor), mainProject.ID, anchor.ID, guard, targets)
	}
	confirm := func(hash string, targets ...store.RelatedViewAttachTarget) ([]store.CrossSpaceRecordLink, error) {
		return crossSpace.ConfirmCrossSpaceRelatedViewAttach(ctx, store.CrossSpaceActorForTest(editor), mainProject.ID, anchor.ID, guard, targets, hash)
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
		record, err := readWorkItemRecord(repo, ctx, editor, target.ProjectID, target.RecordID)
		must(t, err)
		field := plan.Items[i].Changes[0].FieldID
		if string(record.Values[field]) != string(plan.Items[i].Changes[0].Before) || string(record.WorkItemRevision) != plan.Items[i].Revision {
			t.Fatalf("preview persisted a proposed change: %+v", record)
		}
	}
	_, err = preview(guard, targets[0], targets[1], store.RelatedViewAttachTarget{ProjectID: left.ID, RecordID: c.ID})
	requireDomainError(t, err, http.StatusConflict, "relation_limit")
	_, err = confirm(plan.PreviewHash, targets[1], targets[0])
	requireDomainError(t, err, http.StatusConflict, "stale_related_view_attach_preview")
	assertEffects(0, 0)

	for _, value := range []string{"ready-a", "waiting-a"} {
		bind(&store.CrossSpaceCandidateScope{FieldConditions: []store.CrossSpaceCandidateFieldCondition{{FieldID: "phase-a", Kind: "select", Operator: "eq", Value: value}}})
		_, err = preview(guardFor(), targets[1])
		requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
		assertEffects(0, 0)
	}
	bind(&store.CrossSpaceCandidateScope{})
	guard = guardFor()
	plan, err = preview(guard, targets...)
	must(t, err)
	title := "第二组更新结果"
	_, err = updateRecordForTest(repo, ctx, editor, left.ID, b.ID, store.UpdateRecordInput{Revision: b.Revision, Title: &title})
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
