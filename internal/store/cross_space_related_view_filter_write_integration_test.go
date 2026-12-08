package store_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/workitemfixture"
)

func TestCrossSpaceRelatedViewFilterWritesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.CrossSpaceStoreForTest(db)
	crossSpace := store.CrossSpaceServiceForTest(repo)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	const viewID, slotID = "release-view", "peer-slot"
	const proofColumnID, proofFieldID = "approval-proof", "proof-id"
	publicFilter := store.CrossSpaceRelatedViewFilter{FieldKey: "peer-ready", FieldKind: "boolean", Operator: "eq", Value: json.RawMessage(`true`)}
	privateFilter := store.CrossSpaceRelatedViewFilter{FieldKey: "peer-review", FieldKind: "boolean", Operator: "eq", Value: json.RawMessage(`true`)}
	leftConfig, rightConfig := sampleProjectDefinition(), sampleProjectDefinition()
	leftConfig.Revision, rightConfig.Revision = 1, 1
	leftConfig.Types[0].DetailFormID = "bug-detail"
	leftConfig.Types[0].CrossSpaceFields = []store.ProjectCrossSpaceFieldDefinition{{ID: slotID, Name: "发版事项", Contexts: []string{"detail"}}}
	leftConfig.Forms = append(leftConfig.Forms, crossSpaceViewDetailForm("bug-detail", store.ProjectDetailRelatedView{
		ID: viewID, Name: "发版视图",
		Columns: []store.ProjectRelatedViewColumn{{Kind: "title"}, {
			Kind: "field", ID: proofColumnID, Name: "发版凭证", FieldKind: "boolean",
			Mappings: []store.ProjectRelatedViewColumnMapping{
				{SourceID: "public", FieldKey: "peer-proof"}, {SourceID: "private", FieldKey: "peer-proof"},
				{SourceID: "plans", FieldKey: "peer-proof"},
			},
		}},
		Collaborators: &store.ProjectRelatedViewCollaborators{},
		DefaultOperations: &workitemfixture.RecordRelatedViewOperations{Filter: &store.RecordQueryFilter{
			FieldID: proofColumnID, Operator: "eq", Value: json.RawMessage(`true`),
		}},
		Sources: []store.ProjectDetailRelatedViewSource{
			{ID: "public", Name: "可发布", CrossSpaceFieldID: slotID, CrossSpaceFilter: &store.CrossSpaceRelatedViewFilter{All: []store.CrossSpaceRelatedViewFilter{
				publicFilter, {Any: []store.CrossSpaceRelatedViewFilter{publicFilter, privateFilter}},
			}}},
			{ID: "private", Name: "已评审", CrossSpaceFieldID: slotID, CrossSpaceFilter: &privateFilter},
			{ID: "plans", Name: "发版准备", CrossSpaceFieldID: slotID, CrossSpaceFilter: &publicFilter},
		},
	}))
	rightConfig.Fields = append(rightConfig.Fields,
		store.ProjectField{ID: "ready-id", Key: "peer-ready", Name: "可发布", Kind: "boolean"},
		store.ProjectField{ID: "review-id", Key: "peer-review", Name: "内部评审", Kind: "boolean"},
		store.ProjectField{ID: proofFieldID, Key: "peer-proof", Name: "发版凭证", Kind: "boolean"},
	)
	rightConfig.Types[0].FieldBindings = append(rightConfig.Types[0].FieldBindings,
		store.ProjectFieldBinding{FieldID: "ready-id", DefaultValue: json.RawMessage(`true`)},
		store.ProjectFieldBinding{FieldID: "review-id", DefaultValue: json.RawMessage(`true`), ReadRoleIDs: []string{"qa"}},
		store.ProjectFieldBinding{FieldID: proofFieldID, DefaultValue: json.RawMessage(`true`)},
	)
	project := func(name string, config store.ProjectDefinition) store.Project {
		t.Helper()
		space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), name+"空间")
		must(t, err)
		release := publishDefinitionFixture(t, repo, admin, space.ID, config)
		item, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: name, SpaceID: space.ID}, release.Revision)
		must(t, err)
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), item.ID, editor.MemberID, "editor")
		must(t, err)
		return item
	}
	left, right := project("需求", leftConfig), project("交付", rightConfig)
	relation, err := crossSpace.CreateCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(admin), left.SpaceID, store.CreateCrossSpaceRelationInput{
		Name: "发版关系", ReverseName: "归属需求",
		Source: store.CrossSpaceRelationEndpoint{SpaceID: left.SpaceID, ProjectID: left.ID, TypeID: "bug"},
		Target: store.CrossSpaceRelationEndpoint{SpaceID: right.SpaceID, ProjectID: right.ID, TypeID: "bug"},
	})
	must(t, err)
	relation, err = crossSpace.AcceptCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(admin), right.SpaceID, relation.ID, relation.Revision)
	must(t, err)
	_, err = crossSpace.ReplaceProjectCrossSpaceFieldBindings(ctx, store.CrossSpaceActorForTest(admin), left.ID, store.ReplaceProjectCrossSpaceFieldBindingsInput{
		Bindings: []store.ProjectCrossSpaceFieldBinding{{TypeID: "bug", FieldID: slotID, RelationID: relation.ID}},
	})
	must(t, err)
	anchor, err := createRecordForTest(repo, ctx, admin, left.ID, store.CreateRecordInput{TypeID: "bug", Title: "需求待发版"}, "")
	must(t, err)
	peer, err := createRecordForTest(repo, ctx, admin, right.ID, store.CreateRecordInput{TypeID: "bug", Title: "待选择发布"}, "")
	must(t, err)
	counts := func() [3]int {
		t.Helper()
		var result [3]int
		must(t, db.QueryRowContext(ctx, `SELECT
			(SELECT count(*) FROM records WHERE tenant_id=$1 AND project_id=$2),
			(SELECT count(*) FROM cross_space_record_links WHERE tenant_id=$1 AND relation_id=$4),
			(SELECT count(*) FROM event_outbox WHERE tenant_id=$1 AND project_id IN ($2,$3))`,
			admin.TenantID, right.ID, left.ID, relation.ID).Scan(&result[0], &result[1], &result[2]))
		return result
	}
	candidates, err := crossSpace.ListCrossSpaceLinkCandidates(ctx, store.CrossSpaceActorForTest(editor), left.ID, anchor.ID,
		store.CrossSpaceCandidateQueryInput{ViewID: viewID, SourceID: "public"})
	must(t, err)
	if len(candidates.Items) != 1 || candidates.Items[0].ID != peer.ID || candidates.ViewGuard == nil {
		t.Fatalf("stored default did not qualify for the view: %+v", candidates)
	}
	_, err = updateRecordForTest(repo, ctx, admin, right.ID, peer.ID, store.UpdateRecordInput{Revision: peer.Revision,
		Values: map[string]json.RawMessage{"ready-id": json.RawMessage(`false`)}})
	must(t, err)
	before := counts()
	attach := func(guard *store.CrossSpaceRelatedViewGuard, targetRecordID string) error {
		_, err := crossSpace.CreateCrossSpaceRecordLink(ctx, store.CrossSpaceActorForTest(editor), left.ID, anchor.ID, store.CreateCrossSpaceRecordLinkInput{
			TargetProjectID: right.ID, TargetRecordID: targetRecordID, View: guard,
		})
		return err
	}
	const mismatch = "cross_space_related_view_filter_mismatch"
	requireDomainError(t, attach(candidates.ViewGuard, peer.ID), http.StatusConflict, mismatch)
	restricted, err := crossSpace.ListCrossSpaceLinkCandidates(ctx, store.CrossSpaceActorForTest(editor), left.ID, anchor.ID,
		store.CrossSpaceCandidateQueryInput{ViewID: viewID, SourceID: "private"})
	must(t, err)
	if len(restricted.Items) != 0 || restricted.ViewGuard == nil {
		t.Fatalf("a candidate became visible through a protected filter: %+v", restricted)
	}
	requireDomainError(t, attach(restricted.ViewGuard, peer.ID), http.StatusConflict, mismatch)
	if actual := counts(); actual != before {
		t.Fatalf("rejected edge changed records, edges or events: got %v want %v", actual, before)
	}
	_, err = crossSpace.CreateCrossSpaceRecordLink(ctx, store.CrossSpaceActorForTest(editor), left.ID, anchor.ID, store.CreateCrossSpaceRecordLinkInput{
		RelationID: relation.ID, TargetProjectID: right.ID, TargetRecordID: peer.ID,
	})
	must(t, err)
	create := func(sourceID, title string, values map[string]json.RawMessage) (store.Record, error) {
		t.Helper()
		options, err := crossSpace.ListCrossSpaceRelatedViewCreateOptions(ctx, store.CrossSpaceActorForTest(editor), left.ID, anchor.ID,
			store.CrossSpaceLinkQueryInput{ViewID: viewID, SourceID: sourceID})
		must(t, err)
		if options.Guard == nil || len(options.Items) != 1 || options.Items[0].ProjectID != right.ID {
			t.Fatalf("missing valid target option: %+v", options)
		}
		option := options.Items[0]
		return createRecordForTest(repo, ctx, editor, right.ID, store.CreateRecordInput{TypeID: "bug", Title: title, Values: values,
			ExpectedConfigRevision:                  &option.ConfigRevision,
			ExpectedCrossSpaceFieldBindingsRevision: &option.CrossSpaceFieldBindingsRevision,
			CrossSpaceRelatedView:                   &store.CreateRecordCrossSpaceRelatedView{AnchorProjectID: left.ID, AnchorRecordID: anchor.ID, CrossSpaceRelatedViewGuard: *options.Guard},
		}, sourceID+"-"+title)
	}
	before = counts()
	_, err = create("public", "explicit-false", map[string]json.RawMessage{"ready-id": json.RawMessage(`false`)})
	requireDomainError(t, err, http.StatusConflict, mismatch)
	_, err = create("private", "unreadable", nil)
	requireDomainError(t, err, http.StatusConflict, mismatch)
	if actual := counts(); actual != before {
		t.Fatalf("rejected creation changed records, edges or events: got %v want %v", actual, before)
	}
	created, err := create("public", "adopted-default", nil)
	must(t, err)
	if string(created.Values["ready-id"]) != "true" || len(created.Values["review-id"]) != 0 {
		t.Fatalf("predicate did not use persisted field defaults and ACL: %+v", created)
	}
	if actual := counts(); actual != ([3]int{before[0] + 1, before[1] + 1, before[2] + 3}) {
		t.Fatalf("approved creation did not commit record, edge and events: got %v from %v", actual, before)
	}

	seed := func(title, ready, proof string) store.Record {
		t.Helper()
		record, err := createRecordForTest(repo, ctx, admin, right.ID, store.CreateRecordInput{
			TypeID: "bug", Title: title, Values: map[string]json.RawMessage{
				"ready-id": json.RawMessage(ready), proofFieldID: json.RawMessage(proof),
			},
		}, "")
		must(t, err)
		return record
	}
	ineligible := seed("待补齐凭证", "true", "false")
	eligible := seed("凭证已齐", "true", "true")
	adjustable := seed("调整发版状态", "false", "true")
	asTarget := func(record store.Record) store.RelatedViewAttachTarget {
		return store.RelatedViewAttachTarget{ProjectID: right.ID, RecordID: record.ID}
	}
	plans, err := crossSpace.ListCrossSpaceLinkCandidates(ctx, store.CrossSpaceActorForTest(editor), left.ID, anchor.ID,
		store.CrossSpaceCandidateQueryInput{ViewID: viewID, SourceID: "plans"})
	must(t, err)
	if plans.ViewGuard == nil {
		t.Fatal("missing cross-space view guard")
	}
	guard := *plans.ViewGuard
	const savedMismatch = "related_view_saved_filter_mismatch"
	before = counts()
	requireDomainError(t, attach(&guard, ineligible.ID), http.StatusConflict, savedMismatch)
	_, err = crossSpace.BatchCreateCrossSpaceLinksFromView(ctx, store.CrossSpaceActorForTest(editor), left.ID, anchor.ID, guard,
		[]store.RelatedViewAttachTarget{asTarget(eligible), asTarget(ineligible)})
	requireDomainError(t, err, http.StatusConflict, savedMismatch)
	_, err = crossSpace.PreviewCrossSpaceRelatedViewAttach(ctx, store.CrossSpaceActorForTest(editor), left.ID, anchor.ID, guard,
		[]store.RelatedViewAttachTarget{asTarget(ineligible)})
	requireDomainError(t, err, http.StatusConflict, savedMismatch)
	_, err = create("plans", "新建缺少凭证", map[string]json.RawMessage{proofFieldID: json.RawMessage(`false`)})
	requireDomainError(t, err, http.StatusConflict, savedMismatch)
	if actual := counts(); actual != before {
		t.Fatalf("saved display filter rejection changed records, edges or events: got %v want %v", actual, before)
	}
	must(t, attach(&guard, eligible.ID))
	_, err = crossSpace.CreateCrossSpaceRecordLink(ctx, store.CrossSpaceActorForTest(editor), left.ID, anchor.ID, store.CreateCrossSpaceRecordLinkInput{
		RelationID: relation.ID, TargetProjectID: right.ID, TargetRecordID: ineligible.ID,
	})
	must(t, err)

	targets := []store.RelatedViewAttachTarget{asTarget(adjustable)}
	preview, err := crossSpace.PreviewCrossSpaceRelatedViewAttach(ctx, store.CrossSpaceActorForTest(editor), left.ID, anchor.ID, guard, targets)
	must(t, err)
	if len(preview.Items) != 1 || len(preview.Items[0].Changes) != 1 || preview.Items[0].Changes[0].FieldID != "ready-id" {
		t.Fatalf("expected a source-filter adjustment only: %+v", preview)
	}
	settings, err := viewsServiceForTest(repo).GetRecordRelatedViewSettings(ctx, viewsActorForTest(admin), left.ID, anchor.ID, viewID)
	must(t, err)
	settingsInput := store.RecordRelatedViewSettingsInput{
		ExpectedConfigRevision: settings.ConfigRevision, ExpectedFormID: settings.FormID, ExpectedRevision: settings.Revision,
		Operations: &workitemfixture.RecordRelatedViewOperations{Filter: &store.RecordQueryFilter{
			FieldID: "title", Operator: "contains", Value: json.RawMessage(`"授权通过"`),
		}},
	}
	saved, err := viewsServiceForTest(repo).PutRecordRelatedViewSettings(ctx, viewsActorForTest(admin), left.ID, anchor.ID, viewID, settingsInput)
	must(t, err)
	before = counts()
	_, err = crossSpace.ConfirmCrossSpaceRelatedViewAttach(ctx, store.CrossSpaceActorForTest(editor), left.ID, anchor.ID, guard, targets, preview.PreviewHash)
	requireDomainError(t, err, http.StatusConflict, savedMismatch)
	unchanged, err := readWorkItemRecord(repo, ctx, admin, right.ID, adjustable.ID)
	must(t, err)
	if actual := counts(); actual != before || unchanged.Revision != adjustable.Revision || string(unchanged.Values["ready-id"]) != "false" {
		t.Fatalf("saved filter rejection persisted the preview's source adjustment, edge or events: counts=%v want=%v record=%+v", actual, before, unchanged)
	}
	settingsInput.ExpectedRevision, settingsInput.Operations, settingsInput.ResetToDefaults = saved.Revision, nil, true
	_, err = viewsServiceForTest(repo).PutRecordRelatedViewSettings(ctx, viewsActorForTest(admin), left.ID, anchor.ID, viewID, settingsInput)
	must(t, err)
	preview, err = crossSpace.PreviewCrossSpaceRelatedViewAttach(ctx, store.CrossSpaceActorForTest(editor), left.ID, anchor.ID, guard, targets)
	must(t, err)
	links, err := crossSpace.ConfirmCrossSpaceRelatedViewAttach(ctx, store.CrossSpaceActorForTest(editor), left.ID, anchor.ID, guard, targets, preview.PreviewHash)
	must(t, err)
	if len(links) != 1 || links[0].Record.ID != adjustable.ID {
		t.Fatalf("eligible adjusted attachment did not commit: %+v", links)
	}
}
