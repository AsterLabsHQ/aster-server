package store_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/workitemfixture"
)

func TestCrossSpaceRelatedViewAdjustableCandidatesOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := store.CrossSpaceStoreForTest(openProjectModelTestDB(t, ctx))
	crossSpace := store.CrossSpaceServiceForTest(repo)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	const viewID, sourceID, slotID = "delivery-view", "deliveries", "peer-delivery"
	const priorityColumn, rejectedTitle = "delivery-priority", "merge-window denied"
	const siblingViewID, siblingSourceID = "same-edge-view", "selected"
	filter := store.CrossSpaceRelatedViewFilter{FieldKey: "priority", FieldKind: "select", Operator: "eq", Value: json.RawMessage(`"紧急"`)}
	view := store.ProjectDetailRelatedView{ID: viewID, Name: "交付",
		Columns: []store.ProjectRelatedViewColumn{{Kind: "title"}, {
			Kind: "field", ID: priorityColumn, Name: "交付优先级", FieldKind: "select",
			Mappings: []store.ProjectRelatedViewColumnMapping{
				{SourceID: sourceID, FieldKey: "priority"}, {SourceID: "alternatives", FieldKey: "priority"},
			},
		}},
		Collaborators: &store.ProjectRelatedViewCollaborators{},
		DefaultOperations: &workitemfixture.RecordRelatedViewOperations{Filter: &store.RecordQueryFilter{All: []store.RecordQueryFilter{
			{FieldID: priorityColumn, Operator: "eq", Value: json.RawMessage(`"紧急"`)},
			{FieldID: "title", Operator: "ne", Value: json.RawMessage(`"` + rejectedTitle + `"`)},
		}}},
		Sources: []store.ProjectDetailRelatedViewSource{
			{ID: sourceID, Name: "紧急交付", CrossSpaceFieldID: slotID, CrossSpaceFilter: &filter},
			{ID: "alternatives", Name: "分支条件", CrossSpaceFieldID: slotID,
				CrossSpaceFilter: &store.CrossSpaceRelatedViewFilter{Any: []store.CrossSpaceRelatedViewFilter{filter}}},
		},
	}
	siblingView := store.ProjectDetailRelatedView{ID: siblingViewID, Name: "同关系合并",
		Columns: []store.ProjectRelatedViewColumn{{Kind: "title"}, {
			Kind: "field", ID: priorityColumn, Name: "交付优先级", FieldKind: "select",
			Mappings: []store.ProjectRelatedViewColumnMapping{
				{SourceID: "earlier", FieldKey: "review-priority"}, {SourceID: siblingSourceID, FieldKey: "priority"},
			},
		}},
		DefaultOperations: &workitemfixture.RecordRelatedViewOperations{Filter: &store.RecordQueryFilter{
			FieldID: priorityColumn, Operator: "eq", Value: json.RawMessage(`"紧急"`),
		}},
		Sources: []store.ProjectDetailRelatedViewSource{
			{ID: "earlier", Name: "评审优先级", CrossSpaceFieldID: slotID,
				CrossSpaceFilter: &store.CrossSpaceRelatedViewFilter{
					FieldKey: "review-enabled", FieldKind: "boolean", Operator: "eq", Value: json.RawMessage(`true`),
				}},
			{ID: siblingSourceID, Name: "交付优先级", CrossSpaceFieldID: slotID},
		},
	}
	makeProject := func(name string, restrictWrite bool) store.Project {
		t.Helper()
		space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), name+"空间")
		must(t, err)
		config := sampleProjectDefinition()
		config.Revision = 1
		config.Types[0].DetailFormID = "delivery-form"
		config.Types[0].CrossSpaceFields = []store.ProjectCrossSpaceFieldDefinition{{ID: slotID, Name: "交付关系", Contexts: []string{"detail"}}}
		config.Forms = append(config.Forms, crossSpaceViewDetailForm("delivery-form", view, siblingView))
		config.Fields = append(config.Fields,
			store.ProjectField{ID: "review-priority", Key: "review-priority", Name: "评审优先级", Kind: "select",
				Options: []store.Option{{ID: "waiting", Label: "待处理"}}},
			store.ProjectField{ID: "review-enabled", Key: "review-enabled", Name: "已进入评审", Kind: "boolean"},
		)
		config.Types[0].FieldBindings = append(config.Types[0].FieldBindings,
			store.ProjectFieldBinding{FieldID: "review-priority"}, store.ProjectFieldBinding{FieldID: "review-enabled"},
		)
		if restrictWrite {
			config.Types[0].FieldBindings[0].WriteRoleIDs = []string{"qa"}
		}
		release := publishDefinitionFixture(t, repo, admin, space.ID, config)
		project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: name, SpaceID: space.ID}, release.Revision)
		must(t, err)
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
		must(t, err)
		return project
	}
	source, target := makeProject("需求", false), makeProject("交付", true)
	pending, err := crossSpace.CreateCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(admin), source.SpaceID, store.CreateCrossSpaceRelationInput{
		Name: "交付", ReverseName: "需求",
		Source: store.CrossSpaceRelationEndpoint{SpaceID: source.SpaceID, ProjectID: source.ID, TypeID: "bug"},
		Target: store.CrossSpaceRelationEndpoint{SpaceID: target.SpaceID, ProjectID: target.ID, TypeID: "bug"},
	})
	must(t, err)
	relation, err := crossSpace.AcceptCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(admin), target.SpaceID, pending.ID, pending.Revision)
	must(t, err)
	bindingRevisions := map[string]int64{}
	bind := func(project store.Project, scope *store.CrossSpaceCandidateScope) {
		t.Helper()
		result, err := crossSpace.ReplaceProjectCrossSpaceFieldBindings(ctx, store.CrossSpaceActorForTest(admin), project.ID, store.ReplaceProjectCrossSpaceFieldBindingsInput{
			ExpectedRevision: bindingRevisions[project.ID],
			Bindings:         []store.ProjectCrossSpaceFieldBinding{{TypeID: "bug", FieldID: slotID, RelationID: relation.ID, CandidateScope: scope}},
		})
		must(t, err)
		bindingRevisions[project.ID] = result.Revision
	}
	bind(source, nil)
	bind(target, nil)
	create := func(project store.Project, title, priority string, editorMayAdjust bool) store.Record {
		t.Helper()
		input := store.CreateRecordInput{TypeID: "bug", Title: title, Values: map[string]json.RawMessage{"priority": json.RawMessage(priority)}}
		if editorMayAdjust {
			input.RoleAssignments = map[string][]string{"qa": {editor.MemberID}}
		}
		item, err := createRecordForTest(repo, ctx, admin, project.ID, input, "")
		must(t, err)
		return item
	}
	anchor := create(source, "client request", `"normal"`, false)
	for range 50 {
		create(target, "scan review forbidden", `"normal"`, false)
	}
	adjustable := create(target, "scan may change", `"normal"`, true)
	ready := create(target, "scan already ready", `"urgent"`, false)
	query := store.CrossSpaceCandidateQueryInput{ViewID: viewID, SourceID: sourceID, Search: "scan", Limit: 1}
	list := func(actor store.Principal, input store.CrossSpaceCandidateQueryInput) store.CrossSpaceCandidatePage {
		t.Helper()
		page, err := crossSpace.ListCrossSpaceLinkCandidates(ctx, store.CrossSpaceActorForTest(actor), source.ID, anchor.ID, input)
		must(t, err)
		return page
	}
	ordinary := list(editor, query)
	if len(ordinary.Items) != 1 || ordinary.Items[0].ID != ready.ID || ordinary.NextCursor != "" || !ordinary.AdjustmentSearchAvailable || ordinary.Items[0].RequiresAdjustment {
		t.Fatalf("ordinary mode must return only the unmodified matches and adjustment capability: %+v", ordinary)
	}
	adjusted := query
	adjusted.Adjustable = true
	empty := list(editor, adjusted)
	if len(empty.Items) != 0 || empty.NextCursor == "" || !empty.AdjustmentSearchAvailable || empty.ViewGuard == nil {
		t.Fatalf("expected an empty checked window with a continuation past uneditable rows: %+v", empty)
	}
	query.Cursor = empty.NextCursor
	_, err = crossSpace.ListCrossSpaceLinkCandidates(ctx, store.CrossSpaceActorForTest(editor), source.ID, anchor.ID, query)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	adjusted.Cursor = empty.NextCursor
	first := list(editor, adjusted)
	if len(first.Items) != 1 || first.Items[0].ID != adjustable.ID || !first.Items[0].RequiresAdjustment || first.NextCursor == "" {
		t.Fatalf("expected the first adjustable result after the skipped window: %+v", first)
	}
	adjusted.Cursor = first.NextCursor
	last := list(editor, adjusted)
	if len(last.Items) != 1 || last.Items[0].ID != ready.ID || last.Items[0].RequiresAdjustment || last.NextCursor != "" {
		t.Fatalf("expected the immediate unprocessed match, with no extra continuation: %+v", last)
	}
	adjusted.Cursor = ""
	adjusted.Search = "  "
	_, err = crossSpace.ListCrossSpaceLinkCandidates(ctx, store.CrossSpaceActorForTest(editor), source.ID, anchor.ID, adjusted)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_search")
	_, err = crossSpace.ListCrossSpaceLinkCandidates(ctx, store.CrossSpaceActorForTest(editor), source.ID, anchor.ID, store.CrossSpaceCandidateQueryInput{RelationID: relation.ID, Search: "scan", Adjustable: true})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cross_space_link_query")
	adjusted.Search = "may change"
	adjusted.SourceID = "alternatives"
	_, err = crossSpace.ListCrossSpaceLinkCandidates(ctx, store.CrossSpaceActorForTest(editor), source.ID, anchor.ID, adjusted)
	requireDomainError(t, err, http.StatusConflict, "related_view_adjustment_unsupported")
	adjusted.SourceID = sourceID
	candidate := list(editor, adjusted)
	item := store.RelatedViewAttachTarget{ProjectID: target.ID, RecordID: adjustable.ID}
	preview, err := crossSpace.PreviewCrossSpaceRelatedViewAttach(ctx, store.CrossSpaceActorForTest(editor), source.ID, anchor.ID, *candidate.ViewGuard, []store.RelatedViewAttachTarget{item})
	must(t, err)
	if len(preview.Items) != 1 || len(preview.Items[0].Changes) != 1 || string(preview.Items[0].Changes[0].After) != `"urgent"` {
		t.Fatalf("adjustable result did not produce the planned field update: %+v", preview)
	}
	stored, err := readWorkItemRecord(repo, ctx, editor, target.ID, adjustable.ID)
	must(t, err)
	if stored.Revision != adjustable.Revision || string(stored.Values["priority"]) != `"normal"` {
		t.Fatalf("candidate search or preview persisted a field update: %+v", stored)
	}

	scopes := []string{store.ApplicationScopeWorkItemsRead, store.ApplicationScopeWorkItemsWrite}
	installation := installLinkTestApplication(t, repo, admin, source, "查询待调整候选", "editor", scopes)
	_, err = openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, installation.Installation.ID, target.ID, "editor")
	must(t, err)
	app := issueEventTestPrincipal(t, repo, installation, nil)
	if page := list(app, adjusted); len(page.Items) != 0 {
		t.Fatalf("application without field write authority discovered an adjustable row: %+v", page)
	}
	readOnlyApp := issueEventTestPrincipal(t, repo, installation, []string{store.ApplicationScopeWorkItemsRead})
	_, err = crossSpace.ListCrossSpaceLinkCandidates(ctx, store.CrossSpaceActorForTest(readOnlyApp), source.ID, anchor.ID, adjusted)
	requireDomainError(t, err, http.StatusForbidden, "insufficient_scope")

	var firstRejected store.Record
	for i := range 50 {
		record := create(target, rejectedTitle, `"urgent"`, false)
		if i == 0 {
			firstRejected = record
		}
	}
	permitted := create(target, "merge-window approved", `"urgent"`, false)
	windowQuery := store.CrossSpaceCandidateQueryInput{ViewID: viewID, SourceID: sourceID, Search: "merge-window", Limit: 1}
	for _, adjustable := range []bool{false, true} {
		windowQuery.Adjustable = adjustable
		start := list(editor, windowQuery)
		if len(start.Items) != 0 || start.NextCursor == "" {
			t.Fatalf("saved filter did not preserve an empty raw window, mode %v: %+v", adjustable, start)
		}
		windowQuery.Cursor = start.NextCursor
		finish := list(editor, windowQuery)
		if len(finish.Items) != 1 || finish.Items[0].ID != permitted.ID || finish.Items[0].RequiresAdjustment || finish.NextCursor != "" {
			t.Fatalf("saved filter did not resume after the last inspected row, mode %v: %+v", adjustable, finish)
		}
		windowQuery.Cursor = ""
	}
	windowQuery.Adjustable = false
	appWindow := list(app, windowQuery)
	if len(appWindow.Items) != 0 || appWindow.NextCursor == "" {
		t.Fatalf("application candidate search did not honor the saved view filter: %+v", appWindow)
	}
	savedCursor := list(editor, windowQuery).NextCursor
	settings, err := viewsServiceForTest(repo).GetRecordRelatedViewSettings(ctx, viewsActorForTest(admin), source.ID, anchor.ID, viewID)
	must(t, err)
	input := store.RecordRelatedViewSettingsInput{
		ExpectedConfigRevision: settings.ConfigRevision, ExpectedFormID: settings.FormID, ExpectedRevision: settings.Revision,
		Operations: &workitemfixture.RecordRelatedViewOperations{Filter: &store.RecordQueryFilter{
			FieldID: "title", Operator: "eq", Value: json.RawMessage(`"` + rejectedTitle + `"`),
		}},
	}
	settings, err = viewsServiceForTest(repo).PutRecordRelatedViewSettings(ctx, viewsActorForTest(admin), source.ID, anchor.ID, viewID, input)
	must(t, err)
	windowQuery.Cursor = savedCursor
	_, err = crossSpace.ListCrossSpaceLinkCandidates(ctx, store.CrossSpaceActorForTest(editor), source.ID, anchor.ID, windowQuery)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	windowQuery.Cursor = ""
	changed := list(editor, windowQuery)
	if len(changed.Items) != 1 || changed.Items[0].ID != firstRejected.ID || changed.Items[0].RequiresAdjustment || changed.NextCursor == "" {
		t.Fatalf("candidate search did not adopt the instance override: %+v", changed)
	}
	input.ExpectedRevision, input.Operations, input.ResetToDefaults = settings.Revision, nil, true
	_, err = viewsServiceForTest(repo).PutRecordRelatedViewSettings(ctx, viewsActorForTest(admin), source.ID, anchor.ID, viewID, input)
	must(t, err)

	seedSibling := func(name, reviewEnabled string) store.Record {
		t.Helper()
		item, err := createRecordForTest(repo, ctx, admin, target.ID, store.CreateRecordInput{TypeID: "bug", Title: name,
			Values: map[string]json.RawMessage{
				"priority": json.RawMessage(`"urgent"`), "review-priority": json.RawMessage(`"waiting"`), "review-enabled": json.RawMessage(reviewEnabled),
			},
		}, "")
		must(t, err)
		return item
	}
	reviewed := seedSibling("same edge gates active", "true")
	direct := seedSibling("same edge gates inactive", "false")
	siblingPage := list(editor, store.CrossSpaceCandidateQueryInput{ViewID: siblingViewID, SourceID: siblingSourceID, Search: "same edge gates"})
	if len(siblingPage.Items) != 1 || siblingPage.Items[0].ID != direct.ID || siblingPage.ViewGuard == nil {
		t.Fatalf("prospective edge did not activate its matching sibling sources in merge order: %+v", siblingPage)
	}
	attach := func(recordID string) error {
		t.Helper()
		_, err := crossSpace.CreateCrossSpaceRecordLink(ctx, store.CrossSpaceActorForTest(editor), source.ID, anchor.ID, store.CreateCrossSpaceRecordLinkInput{
			TargetProjectID: target.ID, TargetRecordID: recordID, View: siblingPage.ViewGuard,
		})
		return err
	}
	requireDomainError(t, attach(reviewed.ID), http.StatusConflict, "related_view_saved_filter_mismatch")
	must(t, attach(direct.ID))

	priority := func(value string) []store.CrossSpaceCandidateFieldCondition {
		return []store.CrossSpaceCandidateFieldCondition{{FieldID: "priority", Kind: "select", Operator: "eq", Value: value}}
	}
	for _, value := range []string{"urgent", "normal"} {
		bind(source, &store.CrossSpaceCandidateScope{FieldConditions: priority(value)})
		if page := list(editor, adjusted); len(page.Items) != 0 || page.NextCursor != "" {
			t.Fatalf("adjustment cannot establish or invalidate the anchor-side scope %s: %+v", value, page)
		}
	}
	bind(source, &store.CrossSpaceCandidateScope{})
	bind(target, &store.CrossSpaceCandidateScope{BySourceField: []store.CrossSpaceCandidateSourceFieldRule{{
		ID: "urgent-only", When: priority("urgent"), TitleContains: "other anchor",
	}}})
	if page := list(editor, adjusted); len(page.Items) != 0 || page.NextCursor != "" {
		t.Fatalf("planned change escaped the counterpart's source-field-dependent scope: %+v", page)
	}
}
