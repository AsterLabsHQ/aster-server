package crossspace_test

import (
	"encoding/json"
	"net/http"
	"testing"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestCrossSpaceRelatedViewAdjustableCandidatesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	crossSpace := world.CrossSpace
	views := world.Views
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	must(t, world.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	const viewID, sourceID, slotID = "delivery-view", "deliveries", "peer-delivery"
	const priorityColumn, rejectedTitle = "delivery-priority", "merge-window denied"
	const siblingViewID, siblingSourceID = "same-edge-view", "selected"
	filter := crossspacemodel.CrossSpaceRelatedViewFilter{FieldKey: "priority", FieldKind: "select", Operator: "eq", Value: json.RawMessage(`"紧急"`)}
	view := configmodel.ProjectDetailRelatedView{ID: viewID, Name: "交付",
		Columns: []configmodel.ProjectRelatedViewColumn{{Kind: "title"}, {
			Kind: "field", ID: priorityColumn, Name: "交付优先级", FieldKind: "select",
			Mappings: []configmodel.ProjectRelatedViewColumnMapping{
				{SourceID: sourceID, FieldKey: "priority"}, {SourceID: "alternatives", FieldKey: "priority"},
			},
		}},
		Collaborators: &configmodel.ProjectRelatedViewCollaborators{},
		DefaultOperations: &workitemmodel.RecordRelatedViewOperations{Filter: &viewsmodel.RecordQueryFilter{All: []viewsmodel.RecordQueryFilter{
			{FieldID: priorityColumn, Operator: "eq", Value: json.RawMessage(`"紧急"`)},
			{FieldID: "title", Operator: "ne", Value: json.RawMessage(`"` + rejectedTitle + `"`)},
		}}},
		Sources: []configmodel.ProjectDetailRelatedViewSource{
			{ID: sourceID, Name: "紧急交付", CrossSpaceFieldID: slotID, CrossSpaceFilter: &filter},
			{ID: "alternatives", Name: "分支条件", CrossSpaceFieldID: slotID,
				CrossSpaceFilter: &crossspacemodel.CrossSpaceRelatedViewFilter{Any: []crossspacemodel.CrossSpaceRelatedViewFilter{filter}}},
		},
	}
	siblingView := configmodel.ProjectDetailRelatedView{ID: siblingViewID, Name: "同关系合并",
		Columns: []configmodel.ProjectRelatedViewColumn{{Kind: "title"}, {
			Kind: "field", ID: priorityColumn, Name: "交付优先级", FieldKind: "select",
			Mappings: []configmodel.ProjectRelatedViewColumnMapping{
				{SourceID: "earlier", FieldKey: "review-priority"}, {SourceID: siblingSourceID, FieldKey: "priority"},
			},
		}},
		DefaultOperations: &workitemmodel.RecordRelatedViewOperations{Filter: &viewsmodel.RecordQueryFilter{
			FieldID: priorityColumn, Operator: "eq", Value: json.RawMessage(`"紧急"`),
		}},
		Sources: []configmodel.ProjectDetailRelatedViewSource{
			{ID: "earlier", Name: "评审优先级", CrossSpaceFieldID: slotID,
				CrossSpaceFilter: &crossspacemodel.CrossSpaceRelatedViewFilter{
					FieldKey: "review-enabled", FieldKind: "boolean", Operator: "eq", Value: json.RawMessage(`true`),
				}},
			{ID: siblingSourceID, Name: "交付优先级", CrossSpaceFieldID: slotID},
		},
	}
	makeProject := func(name string, restrictWrite bool) definitionmodel.Project {
		t.Helper()
		space, err := world.Definition.CreateSpace(ctx, definitionActor(admin), name+"空间")
		must(t, err)
		config := projectfixture.SampleDefinition()
		config.Types[0].DetailFormID = "delivery-form"
		config.Types[0].CrossSpaceFields = []crossspacemodel.ProjectCrossSpaceFieldDefinition{{ID: slotID, Name: "交付关系", Contexts: []string{"detail"}}}
		config.Forms = append(config.Forms, crossSpaceViewDetailForm("delivery-form", view, siblingView))
		config.Fields = append(config.Fields,
			configmodel.ProjectField{ID: "review-priority", Key: "review-priority", Name: "评审优先级", Kind: "select",
				Options: []configmodel.Option{{ID: "waiting", Label: "待处理"}}},
			configmodel.ProjectField{ID: "review-enabled", Key: "review-enabled", Name: "已进入评审", Kind: "boolean"},
		)
		config.Types[0].FieldBindings = append(config.Types[0].FieldBindings,
			configmodel.ProjectFieldBinding{FieldID: "review-priority"}, configmodel.ProjectFieldBinding{FieldID: "review-enabled"},
		)
		if restrictWrite {
			config.Types[0].FieldBindings[0].WriteRoleIDs = []string{"qa"}
		}
		project, err := createConfiguredProject(ctx, world.Definition, admin, configmodel.CreateProjectInput{Name: name, SpaceID: space.ID}, config)
		must(t, err)
		_, err = world.Definition.SetProjectMember(ctx, definitionActor(admin), project.ID, editor.MemberID, "editor")
		must(t, err)
		return project
	}
	source, target := makeProject("需求", false), makeProject("交付", true)
	pending, err := crossSpace.CreateCrossSpaceRelation(ctx, crossSpaceActor(admin), source.SpaceID, crossspacemodel.CreateCrossSpaceRelationInput{
		Name: "交付", ReverseName: "需求",
		Source: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: source.SpaceID, ProjectID: source.ID, TypeID: "bug"},
		Target: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: target.SpaceID, ProjectID: target.ID, TypeID: "bug"},
	})
	must(t, err)
	relation, err := crossSpace.AcceptCrossSpaceRelation(ctx, crossSpaceActor(admin), target.SpaceID, pending.ID, pending.Revision)
	must(t, err)
	bindingRevisions := map[string]int64{}
	bind := func(project definitionmodel.Project, scope *crossspacemodel.CrossSpaceCandidateScope) {
		t.Helper()
		result, err := crossSpace.ReplaceProjectCrossSpaceFieldBindings(ctx, crossSpaceActor(admin), project.ID, crossspacemodel.ReplaceProjectCrossSpaceFieldBindingsInput{
			ExpectedRevision: bindingRevisions[project.ID],
			Bindings:         []crossspacemodel.ProjectCrossSpaceFieldBinding{{TypeID: "bug", FieldID: slotID, RelationID: relation.ID, CandidateScope: scope}},
		})
		must(t, err)
		bindingRevisions[project.ID] = result.Revision
	}
	bind(source, &crossspacemodel.CrossSpaceCandidateScope{})
	bind(target, &crossspacemodel.CrossSpaceCandidateScope{})
	create := func(project definitionmodel.Project, title, priority string, editorMayAdjust bool) workitemmodel.Record {
		t.Helper()
		input := workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: title, Values: map[string]json.RawMessage{"priority": json.RawMessage(priority)}}
		if editorMayAdjust {
			input.RoleAssignments = map[string][]string{"qa": {editor.MemberID}}
		}
		item, err := world.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, input, "")
		must(t, err)
		return item
	}
	anchor := create(source, "client request", `"normal"`, false)
	for range 50 {
		create(target, "scan review forbidden", `"normal"`, false)
	}
	adjustable := create(target, "scan may change", `"normal"`, true)
	ready := create(target, "scan already ready", `"urgent"`, false)
	query := crossspacemodel.CrossSpaceCandidateQueryInput{ViewID: viewID, SourceID: sourceID, Search: "scan", Limit: 1}
	list := func(actor testworld.Actor, input crossspacemodel.CrossSpaceCandidateQueryInput) crossspacemodel.CrossSpaceCandidatePage {
		t.Helper()
		page, err := crossSpace.ListCrossSpaceLinkCandidates(ctx, crossSpaceActor(actor), source.ID, anchor.ID, input)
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
	_, err = crossSpace.ListCrossSpaceLinkCandidates(ctx, crossSpaceActor(editor), source.ID, anchor.ID, query)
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
	_, err = crossSpace.ListCrossSpaceLinkCandidates(ctx, crossSpaceActor(editor), source.ID, anchor.ID, adjusted)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_search")
	_, err = crossSpace.ListCrossSpaceLinkCandidates(ctx, crossSpaceActor(editor), source.ID, anchor.ID, crossspacemodel.CrossSpaceCandidateQueryInput{RelationID: relation.ID, Search: "scan", Adjustable: true})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cross_space_link_query")
	adjusted.Search = "may change"
	adjusted.SourceID = "alternatives"
	_, err = crossSpace.ListCrossSpaceLinkCandidates(ctx, crossSpaceActor(editor), source.ID, anchor.ID, adjusted)
	requireDomainError(t, err, http.StatusConflict, "related_view_adjustment_unsupported")
	adjusted.SourceID = sourceID
	candidate := list(editor, adjusted)
	item := crossspacemodel.RelatedViewAttachTarget{ProjectID: target.ID, RecordID: adjustable.ID}
	preview, err := crossSpace.PreviewCrossSpaceRelatedViewAttach(ctx, crossSpaceActor(editor), source.ID, anchor.ID, *candidate.ViewGuard, []crossspacemodel.RelatedViewAttachTarget{item})
	must(t, err)
	if len(preview.Items) != 1 || len(preview.Items[0].Changes) != 1 || string(preview.Items[0].Changes[0].After) != `"urgent"` {
		t.Fatalf("adjustable result did not produce the planned field update: %+v", preview)
	}
	stored, err := world.WorkItems.Record(ctx, workItemActor(editor), target.ID, adjustable.ID)
	must(t, err)
	if stored.Revision != adjustable.Revision || string(stored.Values["priority"]) != `"normal"` {
		t.Fatalf("candidate search or preview persisted a field update: %+v", stored)
	}

	scopes := []string{openplatformbiz.ApplicationScopeWorkItemsRead, openplatformbiz.ApplicationScopeWorkItemsWrite}
	installation := installLinkTestApplication(t, world, admin, source, "查询待调整候选", "editor", scopes)
	_, err = world.OpenPlatform.PutApplicationProjectGrant(ctx, actorSubject(admin), admin.RequestID, installation.Installation.ID, target.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "editor", AutomationAssign: false})
	must(t, err)
	app := issueEventTestPrincipal(t, world, installation, nil)
	if page := list(app, adjusted); len(page.Items) != 0 {
		t.Fatalf("application without field write authority discovered an adjustable row: %+v", page)
	}
	readOnlyApp := issueEventTestPrincipal(t, world, installation, []string{openplatformbiz.ApplicationScopeWorkItemsRead})
	_, err = crossSpace.ListCrossSpaceLinkCandidates(ctx, crossSpaceActor(readOnlyApp), source.ID, anchor.ID, adjusted)
	requireDomainError(t, err, http.StatusForbidden, "insufficient_scope")

	var firstRejected workitemmodel.Record
	for i := range 50 {
		record := create(target, rejectedTitle, `"urgent"`, false)
		if i == 0 {
			firstRejected = record
		}
	}
	permitted := create(target, "merge-window approved", `"urgent"`, false)
	windowQuery := crossspacemodel.CrossSpaceCandidateQueryInput{ViewID: viewID, SourceID: sourceID, Search: "merge-window", Limit: 1}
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
	settings, err := views.GetRecordRelatedViewSettings(ctx, viewsmodel.Actor{Subject: actorSubject(admin), RequestID: admin.RequestID}, source.ID, anchor.ID, viewID)
	must(t, err)
	input := viewsmodel.RecordRelatedViewSettingsInput{
		ExpectedConfigRevision: settings.ConfigRevision, ExpectedFormID: settings.FormID, ExpectedRevision: settings.Revision,
		Operations: &workitemmodel.RecordRelatedViewOperations{Filter: &viewsmodel.RecordQueryFilter{
			FieldID: "title", Operator: "eq", Value: json.RawMessage(`"` + rejectedTitle + `"`),
		}},
	}
	settings, err = views.PutRecordRelatedViewSettings(ctx, viewsmodel.Actor{Subject: actorSubject(admin), RequestID: admin.RequestID}, source.ID, anchor.ID, viewID, input)
	must(t, err)
	windowQuery.Cursor = savedCursor
	_, err = crossSpace.ListCrossSpaceLinkCandidates(ctx, crossSpaceActor(editor), source.ID, anchor.ID, windowQuery)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	windowQuery.Cursor = ""
	changed := list(editor, windowQuery)
	if len(changed.Items) != 1 || changed.Items[0].ID != firstRejected.ID || changed.Items[0].RequiresAdjustment || changed.NextCursor == "" {
		t.Fatalf("candidate search did not adopt the instance override: %+v", changed)
	}
	input.ExpectedRevision, input.Operations, input.ResetToDefaults = settings.Revision, nil, true
	_, err = views.PutRecordRelatedViewSettings(ctx, viewsmodel.Actor{Subject: actorSubject(admin), RequestID: admin.RequestID}, source.ID, anchor.ID, viewID, input)
	must(t, err)

	seedSibling := func(name, reviewEnabled string) workitemmodel.Record {
		t.Helper()
		item, err := world.WorkItems.CreateWorkItem(ctx, workItemActor(admin), target.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: name,
			Values: map[string]json.RawMessage{
				"priority": json.RawMessage(`"urgent"`), "review-priority": json.RawMessage(`"waiting"`), "review-enabled": json.RawMessage(reviewEnabled),
			},
		}, "")
		must(t, err)
		return item
	}
	reviewed := seedSibling("same edge gates active", "true")
	direct := seedSibling("same edge gates inactive", "false")
	siblingPage := list(editor, crossspacemodel.CrossSpaceCandidateQueryInput{ViewID: siblingViewID, SourceID: siblingSourceID, Search: "same edge gates"})
	if len(siblingPage.Items) != 1 || siblingPage.Items[0].ID != direct.ID || siblingPage.ViewGuard == nil {
		t.Fatalf("prospective edge did not activate its matching sibling sources in merge order: %+v", siblingPage)
	}
	attach := func(recordID string) error {
		t.Helper()
		_, err := crossSpace.CreateCrossSpaceRecordLink(ctx, crossSpaceActor(editor), source.ID, anchor.ID, crossspacemodel.CreateCrossSpaceRecordLinkInput{
			TargetProjectID: target.ID, TargetRecordID: recordID, View: siblingPage.ViewGuard,
		})
		return err
	}
	requireDomainError(t, attach(reviewed.ID), http.StatusConflict, "related_view_saved_filter_mismatch")
	must(t, attach(direct.ID))

	priority := func(value string) []crossspacemodel.CrossSpaceCandidateFieldCondition {
		return []crossspacemodel.CrossSpaceCandidateFieldCondition{{FieldID: "priority", Kind: "select", Operator: "eq", Value: value}}
	}
	for _, value := range []string{"urgent", "normal"} {
		bind(source, &crossspacemodel.CrossSpaceCandidateScope{FieldConditions: priority(value)})
		if page := list(editor, adjusted); len(page.Items) != 0 || page.NextCursor != "" {
			t.Fatalf("adjustment cannot establish or invalidate the anchor-side scope %s: %+v", value, page)
		}
	}
	bind(source, &crossspacemodel.CrossSpaceCandidateScope{})
	bind(target, &crossspacemodel.CrossSpaceCandidateScope{BySourceField: []crossspacemodel.CrossSpaceCandidateSourceFieldRule{{
		ID: "urgent-only", When: priority("urgent"), TitleContains: "other anchor",
	}}})
	if page := list(editor, adjusted); len(page.Items) != 0 || page.NextCursor != "" {
		t.Fatalf("planned change escaped the counterpart's source-field-dependent scope: %+v", page)
	}
}
