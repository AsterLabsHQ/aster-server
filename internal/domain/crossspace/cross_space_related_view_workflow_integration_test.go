package crossspace_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/contracts/crossspacecontract"
	"ones.local/backend/internal/contracts/definitioncontract"
	"ones.local/backend/internal/contracts/workitemcontract"
	"ones.local/backend/internal/kernel/configmodel"
	"ones.local/backend/internal/platform/schema"
	"ones.local/backend/internal/tools/testworld"
	"ones.local/backend/internal/tools/testworld/pgfixture"
	"ones.local/backend/internal/tools/testworld/projectfixture"
)

func TestCrossSpaceRelatedViewWorkflowScopeOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	crossSpace := world.CrossSpace
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	must(t, world.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	const scoped, unscoped, disjoint = "scoped-workflows", "approved-workflows", "disjoint-workflows"
	const sourceID, slotID, unapproved = "deliveries", "workflow-slot", "unapproved-workflow"
	filter := &crossspacecontract.CrossSpaceRelatedViewFilter{FieldKey: "priority", FieldKind: "select", Operator: "eq", Value: json.RawMessage(`"紧急"`)}
	view := func(id string, workflows []string, filter *crossspacecontract.CrossSpaceRelatedViewFilter) configmodel.ProjectDetailRelatedView {
		return configmodel.ProjectDetailRelatedView{ID: id, Name: id, Columns: []configmodel.ProjectRelatedViewColumn{{Kind: "title"}},
			Sources: []configmodel.ProjectDetailRelatedViewSource{{ID: sourceID, Name: "交付事项", CrossSpaceFieldID: slotID,
				WorkflowIDs: workflows, CrossSpaceFilter: filter}}}
	}
	project := func(name string) definitioncontract.Project {
		t.Helper()
		space, err := world.Definition.CreateSpace(ctx, definitionActor(admin), name)
		must(t, err)
		config := projectfixture.SampleDefinition()
		config.Types[0].WorkflowIDs = append(config.Types[0].WorkflowIDs, unapproved)
		config.Types[0].WorkflowSelectionRules = []configmodel.WorkflowSelectionRule{{ID: "normal-hotfix", WorkflowID: "hotfix",
			Conditions: []configmodel.ProjectFormCondition{{FieldID: "priority", Equals: json.RawMessage(`"normal"`)}}}}
		extra := config.Workflows[0]
		extra.ID, extra.Key, extra.Name = unapproved, unapproved, "未批准的工作流"
		config.Workflows = append(config.Workflows, extra)
		config.Types[0].DetailFormID = "workflow-detail"
		config.Types[0].CrossSpaceFields = []crossspacecontract.ProjectCrossSpaceFieldDefinition{{ID: slotID, Name: "关联交付", Contexts: []string{"detail"},
			WorkflowIDs: []string{"regular", "hotfix"}}}
		config.Forms = append(config.Forms, crossSpaceViewDetailForm("workflow-detail",
			view(scoped, []string{"regular", unapproved}, filter), view(unscoped, nil, nil), view(disjoint, []string{unapproved}, nil)))
		result, err := createConfiguredProject(ctx, world.Definition, admin, configmodel.CreateProjectInput{Name: name, SpaceID: space.ID}, config)
		must(t, err)
		return result
	}
	left, right := project("工作流范围甲"), project("工作流范围乙")
	relation, err := crossSpace.CreateCrossSpaceRelation(ctx, crossSpaceActor(admin), left.SpaceID, crossspacecontract.CreateCrossSpaceRelationInput{
		Name: "发版关联", ReverseName: "归属事项",
		Source: crossspacecontract.CrossSpaceRelationEndpoint{SpaceID: left.SpaceID, ProjectID: left.ID, TypeID: "bug", WorkflowIDs: []string{"regular", "hotfix"}},
		Target: crossspacecontract.CrossSpaceRelationEndpoint{SpaceID: right.SpaceID, ProjectID: right.ID, TypeID: "bug", WorkflowIDs: []string{"regular", "hotfix"}},
	})
	must(t, err)
	relation, err = crossSpace.AcceptCrossSpaceRelation(ctx, crossSpaceActor(admin), right.SpaceID, relation.ID, relation.Revision)
	must(t, err)
	for _, item := range []definitioncontract.Project{left, right} {
		_, err := crossSpace.ReplaceProjectCrossSpaceFieldBindings(ctx, crossSpaceActor(admin), item.ID, crossspacecontract.ReplaceProjectCrossSpaceFieldBindingsInput{
			Bindings: []crossspacecontract.ProjectCrossSpaceFieldBinding{{TypeID: "bug", FieldID: slotID, RelationID: relation.ID}},
		})
		must(t, err)
	}
	create := func(project definitioncontract.Project, title, workflowID, priority string) workitemcontract.Record {
		t.Helper()
		item, err := world.WorkItems.CreateRecord(ctx, workItemActor(admin), project.ID, workitemcontract.CreateWorkItemInput{TypeID: "bug", Title: title, WorkflowID: workflowID,
			Values: map[string]json.RawMessage{"priority": json.RawMessage(priority)}}, "")
		must(t, err)
		return item
	}
	anchor := create(left, "甲侧锚点", "hotfix", `"urgent"`)
	reverseAnchor := create(right, "乙侧锚点", "hotfix", `"urgent"`)
	allowed := create(right, "workflow scope 允许", "regular", `"urgent"`)
	blocked := create(right, "workflow scope 视图拒绝", "hotfix", `"urgent"`)
	create(right, "workflow scope 审批拒绝", unapproved, `"urgent"`)
	adjustable := create(right, "workflow scope 可以调整", "regular", `"normal"`)
	blockedAdjustable := create(right, "workflow scope 不可调整", "hotfix", `"normal"`)
	reverseAllowed := create(left, "反向允许", "regular", `"urgent"`)

	candidates := func(project definitioncontract.Project, item workitemcontract.Record, viewID string, adjustable bool) crossspacecontract.CrossSpaceCandidatePage {
		t.Helper()
		page, err := crossSpace.ListCrossSpaceLinkCandidates(ctx, crossSpaceActor(admin), project.ID, item.ID,
			crossspacecontract.CrossSpaceCandidateQueryInput{ViewID: viewID, SourceID: sourceID, Search: "workflow scope", Adjustable: adjustable})
		must(t, err)
		return page
	}
	page := candidates(left, anchor, scoped, false)
	if page.ViewGuard == nil || len(page.Items) != 1 || page.Items[0].ID != allowed.ID {
		t.Fatalf("ordinary candidates escaped the peer workflow intersection: %+v", page)
	}
	guard := *page.ViewGuard
	page = candidates(left, anchor, scoped, true)
	if len(page.Items) != 2 || !slices.ContainsFunc(page.Items, func(item crossspacecontract.CrossSpaceRecordEndpoint) bool {
		return item.ID == adjustable.ID && item.RequiresAdjustment
	}) || slices.ContainsFunc(page.Items, func(item crossspacecontract.CrossSpaceRecordEndpoint) bool {
		return item.ID != adjustable.ID && item.ID != allowed.ID
	}) {
		t.Fatalf("adjustable candidates escaped the peer workflow intersection: %+v", page)
	}
	if page := candidates(left, anchor, disjoint, false); len(page.Items) != 0 || page.ViewGuard != nil {
		t.Fatalf("empty approval intersection expanded the candidate scope: %+v", page)
	}
	reverse, err := crossSpace.ListCrossSpaceLinkCandidates(ctx, crossSpaceActor(admin), right.ID, reverseAnchor.ID, crossspacecontract.CrossSpaceCandidateQueryInput{
		ViewID: scoped, SourceID: sourceID,
	})
	must(t, err)
	if reverse.ViewGuard == nil || len(reverse.Items) != 1 || reverse.Items[0].ID != reverseAllowed.ID {
		t.Fatalf("inbound candidate lookup applied the scope to the wrong endpoint: %+v", reverse)
	}

	link := func(project definitioncontract.Project, item workitemcontract.Record, peer definitioncontract.Project, target workitemcontract.Record) {
		t.Helper()
		_, err := crossSpace.CreateCrossSpaceRecordLink(ctx, crossSpaceActor(admin), project.ID, item.ID, crossspacecontract.CreateCrossSpaceRecordLinkInput{
			RelationID: relation.ID, TargetProjectID: peer.ID, TargetRecordID: target.ID,
		})
		must(t, err)
	}
	link(left, anchor, right, allowed)
	link(left, anchor, right, blocked)
	link(left, reverseAllowed, right, reverseAnchor)
	for _, viewID := range []string{scoped, unscoped, disjoint} {
		want := map[string]int{scoped: 1, unscoped: 2, disjoint: 0}[viewID]
		merged, err := world.WorkItems.ReadRecordRelatedView(ctx, workItemActor(admin), left.ID, anchor.ID, viewID, workitemcontract.RecordPageQuery{})
		must(t, err)
		queried, err := world.WorkItems.QueryRecordRelatedView(ctx, workItemActor(admin), left.ID, anchor.ID, viewID, workitemcontract.RecordRelatedViewQuery{SortColumnID: "title"})
		must(t, err)
		edges, err := crossSpace.ListCrossSpaceRecordLinks(ctx, crossSpaceActor(admin), left.ID, anchor.ID, crossspacecontract.CrossSpaceLinkQueryInput{ViewID: viewID, SourceID: sourceID})
		must(t, err)
		if len(merged.Items) != want || len(queried.Items) != want || len(edges.Items) != want ||
			(viewID == scoped && (merged.Items[0].RecordID != allowed.ID || queried.Items[0].RecordID != allowed.ID || edges.Items[0].Record.ID != allowed.ID)) {
			t.Fatalf("unexpected %s workflow scope across read paths: %+v %+v %+v", viewID, merged.Items, queried.Items, edges.Items)
		}
	}
	inbound, err := world.WorkItems.ReadRecordRelatedView(ctx, workItemActor(admin), right.ID, reverseAnchor.ID, scoped, workitemcontract.RecordPageQuery{})
	must(t, err)
	if len(inbound.Items) != 1 || inbound.Items[0].RecordID != reverseAllowed.ID {
		t.Fatalf("inbound read filtered the anchor's workflow: %+v", inbound.Items)
	}

	const unavailable = "cross_space_link_not_found"
	_, err = crossSpace.CreateCrossSpaceRecordLink(ctx, crossSpaceActor(admin), left.ID, anchor.ID, crossspacecontract.CreateCrossSpaceRecordLinkInput{
		View: &guard, TargetProjectID: right.ID, TargetRecordID: blocked.ID,
	})
	requireDomainError(t, err, http.StatusNotFound, unavailable)
	target := func(item workitemcontract.Record) crossspacecontract.RelatedViewAttachTarget {
		return crossspacecontract.RelatedViewAttachTarget{ProjectID: right.ID, RecordID: item.ID}
	}
	batchAllowed := create(right, "批量允许", "regular", `"urgent"`)
	_, err = crossSpace.BatchCreateCrossSpaceLinksFromView(ctx, crossSpaceActor(admin), left.ID, anchor.ID, guard,
		[]crossspacecontract.RelatedViewAttachTarget{target(batchAllowed), target(blocked)})
	requireDomainError(t, err, http.StatusNotFound, unavailable)
	_, err = crossSpace.PreviewCrossSpaceRelatedViewAttach(ctx, crossSpaceActor(admin), left.ID, anchor.ID, guard,
		[]crossspacecontract.RelatedViewAttachTarget{target(adjustable), target(blockedAdjustable)})
	requireDomainError(t, err, http.StatusNotFound, unavailable)
	review, err := crossSpace.PreviewCrossSpaceRelatedViewAttach(ctx, crossSpaceActor(admin), left.ID, anchor.ID, guard, []crossspacecontract.RelatedViewAttachTarget{target(adjustable)})
	must(t, err)
	_, err = crossSpace.ConfirmCrossSpaceRelatedViewAttach(ctx, crossSpaceActor(admin), left.ID, anchor.ID, guard,
		[]crossspacecontract.RelatedViewAttachTarget{target(blockedAdjustable)}, review.PreviewHash)
	requireDomainError(t, err, http.StatusNotFound, unavailable)
	var count int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM cross_space_record_links WHERE tenant_id=$1 AND relation_id=$2`,
		admin.TenantID, relation.ID).Scan(&count))
	if count != 3 {
		t.Fatalf("rejected batch or preview persisted an edge: %d", count)
	}
	stored, err := world.WorkItems.Record(ctx, workItemActor(admin), right.ID, adjustable.ID)
	must(t, err)
	if stored.Revision != adjustable.Revision || string(stored.Values["priority"]) != `"normal"` {
		t.Fatalf("rejected preview or confirmation wrote the approved target: %+v", stored)
	}
	_, err = crossSpace.ConfirmCrossSpaceRelatedViewAttach(ctx, crossSpaceActor(admin), left.ID, anchor.ID, guard,
		[]crossspacecontract.RelatedViewAttachTarget{target(adjustable)}, review.PreviewHash)
	must(t, err)

	options, err := crossSpace.ListCrossSpaceRelatedViewCreateOptions(ctx, crossSpaceActor(admin), left.ID, anchor.ID, crossspacecontract.CrossSpaceLinkQueryInput{
		ViewID: scoped, SourceID: sourceID,
	})
	must(t, err)
	if options.Guard == nil || len(options.Items) != 1 || options.Items[0].ProjectID != right.ID ||
		!slices.Equal(options.Items[0].WorkflowIDs, []string{"regular"}) {
		t.Fatalf("create options exposed out-of-scope workflows: %+v", options)
	}
	disjointOptions, err := crossSpace.ListCrossSpaceRelatedViewCreateOptions(ctx, crossSpaceActor(admin), left.ID, anchor.ID, crossspacecontract.CrossSpaceLinkQueryInput{
		ViewID: disjoint, SourceID: sourceID,
	})
	must(t, err)
	if disjointOptions.Guard != nil || len(disjointOptions.Items) != 0 {
		t.Fatalf("disjoint scope exposed create options: %+v", disjointOptions)
	}
	option := options.Items[0]
	createInput := workitemcontract.CreateWorkItemInput{TypeID: "bug", Title: "按规则路由",
		ExpectedConfigRevision: &option.ConfigRevision, ExpectedCrossSpaceFieldBindingsRevision: &option.CrossSpaceFieldBindingsRevision,
		CrossSpaceRelatedView: &crossspacecontract.CreateRecordCrossSpaceRelatedView{AnchorProjectID: left.ID, AnchorRecordID: anchor.ID, CrossSpaceRelatedViewGuard: *options.Guard},
		Values:                map[string]json.RawMessage{"priority": json.RawMessage(`"normal"`)},
	}
	_, err = world.WorkItems.CreateRecord(ctx, workItemActor(admin), right.ID, createInput, "guarded-routing")
	requireDomainError(t, err, http.StatusNotFound, unavailable)
	createInput.Values = nil
	created, err := world.WorkItems.CreateRecord(ctx, workItemActor(admin), right.ID, createInput, "guarded-routing")
	must(t, err)
	if created.WorkflowID != "regular" {
		t.Fatalf("guarded creation did not use an allowed workflow: %+v", created)
	}
}
