package store_test

import (
	"encoding/json"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
)

func TestRecordReviewPlanGateStatesAndPrivateCountsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	viewer := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	project, err := createProjectInOwnSpace(repo, ctx, admin, store.CreateProjectInput{Name: "计划表评审门禁"})
	must(t, err)
	_, err = repo.SetProjectMember(ctx, admin, project.ID, viewer.MemberID, "viewer")
	must(t, err)

	definition := reviewElementConfiguration()
	private := definition.Types[1]
	private.ID, private.Key, private.Name, private.Visibility = "private-element", "private-element", "受限要素", "participants"
	definition.Types = append(definition.Types, private)
	definition.ReviewElements = []store.ProjectReviewElementDefinition{
		{Key: "accepted", TargetTypeID: "element", WorkflowID: "element-flow", Title: "已通过", RequireCompletion: true,
			ConclusionNodeID: "decide", RequireConclusion: store.PlanDeliverableConclusionPassed},
		{Key: "failed", TargetTypeID: "element", WorkflowID: "element-flow", Title: "未通过", RequireCompletion: true,
			ConclusionNodeID: "decide", RequireConclusion: store.PlanDeliverableConclusionPassed},
		{Key: "pending", TargetTypeID: "element", Title: "未提交", RequireCompletion: true},
		{Key: "trimmed", TargetTypeID: "element", Title: "可裁剪", RequireCompletion: true, Trimmable: true},
		{Key: "private", TargetTypeID: "private-element", Title: "受限要素"},
	}
	node := &definition.Workflows[0].NodeFlow.Nodes[0]
	node.PlanDeliverables.Generate = nil
	for _, item := range definition.ReviewElements {
		node.PlanDeliverables.Generate = append(node.PlanDeliverables.Generate,
			store.ProjectPlanDeliverableGeneration{ID: item.Key + "-slot", ElementKey: item.Key})
	}
	_, err = publishProjectDefinition(ctx, repo, admin, project.ID, definition)
	must(t, err)

	createReview := func(title string) store.Record {
		t.Helper()
		record, err := repo.CreateRecord(ctx, admin, project.ID, store.CreateRecordInput{
			TypeID: "requirement", Title: title, RoleAssignments: map[string][]string{"pm": {admin.MemberID}},
		}, "")
		must(t, err)
		return record
	}
	bindingID := func(sourceID, key string) string {
		t.Helper()
		var id string
		must(t, db.QueryRowContext(ctx, `SELECT deliverable_id FROM record_plan_generated_deliverables
			WHERE (tenant_id,project_id,source_id,source_node_id,element_key)=($1,$2,$3,'review',$4)`,
			admin.TenantID, project.ID, sourceID, key).Scan(&id))
		return id
	}
	decide := func(sourceID, key, outcome string) {
		t.Helper()
		id := bindingID(sourceID, key)
		record, err := repo.Record(ctx, admin, project.ID, id)
		must(t, err)
		_, err = repo.UpdateRecord(ctx, admin, project.ID, id, store.UpdateRecordInput{
			Revision: record.Revision, RoleAssignments: map[string][]string{"owner": {admin.MemberID}},
		})
		must(t, err)
		flow, err := repo.RecordNodeFlow(ctx, admin, project.ID, id)
		must(t, err)
		_, err = repo.ActOnRecordNode(ctx, admin, project.ID, id, "decide", store.RecordNodeActionInput{
			Revision: flow.Revision, Attempt: 1, Action: "confirm", ConclusionID: outcome,
		})
		must(t, err)
	}
	readNode := func(actor store.Principal, id string) store.RecordPlanRow {
		t.Helper()
		plan, err := repo.RecordPlan(ctx, actor, project.ID, id)
		must(t, err)
		index := slices.IndexFunc(plan.Rows, func(row store.RecordPlanRow) bool { return row.NodeID == "review" })
		if index < 0 {
			t.Fatalf("review node missing for %s", id)
		}
		return plan.Rows[index]
	}
	details := func(row store.RecordPlanRow, key string) store.RecordPlanGeneratedDeliverable {
		t.Helper()
		index := slices.IndexFunc(row.GeneratedDeliverables, func(item store.RecordPlanGeneratedDeliverable) bool {
			return item.ElementKey == key
		})
		if index < 0 {
			t.Fatalf("missing element %s: %+v", key, row.GeneratedDeliverables)
		}
		return row.GeneratedDeliverables[index]
	}
	assertHiddenCounts := func(row store.RecordPlanRow) {
		t.Helper()
		if !row.ElementsHidden || row.ElementsTotal != nil || row.ElementsSatisfied != nil || row.ElementsBlocking != nil {
			t.Fatalf("hidden elements exposed numeric counts: %+v", row)
		}
		raw, err := json.Marshal(row)
		must(t, err)
		var document map[string]json.RawMessage
		must(t, json.Unmarshal(raw, &document))
		for _, key := range []string{"elementsTotal", "elementsSatisfied", "elementsBlocking"} {
			if _, exposed := document[key]; exposed {
				t.Fatalf("hidden elements serialized %s: %s", key, raw)
			}
		}
	}

	source := createReview("接口评审")
	decide(source.ID, "accepted", "go")
	decide(source.ID, "failed", "nogo")
	_, err = repo.TrimRecordReviewElement(ctx, admin, project.ID, source.ID, "review", store.TrimRecordReviewElementInput{
		Revision: source.Revision, Attempt: 1, DeliverableID: bindingID(source.ID, "trimmed"),
	})
	must(t, err)
	full := readNode(admin, source.ID)
	if full.ElementsHidden || full.ElementsTotal == nil || *full.ElementsTotal != 5 ||
		full.ElementsSatisfied == nil || *full.ElementsSatisfied != 1 ||
		full.ElementsBlocking == nil || *full.ElementsBlocking != 2 {
		t.Fatalf("unexpected complete review node totals: %+v", full)
	}
	for key, want := range map[string]string{"accepted": "satisfied", "failed": "unmet", "pending": "pending", "trimmed": "trimmed"} {
		if item := details(full, key); item.GateState != want {
			t.Fatalf("element %s gate = %q, want %q", key, item.GateState, want)
		}
	}
	passed := details(full, "accepted")
	if passed.RequireConclusion != store.PlanDeliverableConclusionPassed || passed.ConclusionNodeID != "decide" {
		t.Fatalf("missing fixed conclusion requirements: %+v", passed)
	}
	limited := readNode(viewer, source.ID)
	assertHiddenCounts(limited)

	// An archived element that still gates the node stays visible to a reader who can
	// read it, as an unmet requirement, instead of turning into a hidden count.
	lifecycle := createReview("归档要素")
	archived, err := repo.Record(ctx, admin, project.ID, bindingID(lifecycle.ID, "pending"))
	must(t, err)
	_, err = repo.SetRecordArchived(ctx, admin, project.ID, archived.ID, archived.Revision, true)
	must(t, err)
	lifecycleRow := readNode(admin, lifecycle.ID)
	if lifecycleRow.ElementsHidden || lifecycleRow.ElementsTotal == nil || *lifecycleRow.ElementsTotal != 5 {
		t.Fatalf("archived element was reported as hidden to an administrator: %+v", lifecycleRow)
	}
	if item := details(lifecycleRow, "pending"); item.GateState != "unmet" || !item.Archived {
		t.Fatalf("archived element gate = %+v, want an archived unmet requirement", item)
	}
	if slices.ContainsFunc(limited.GeneratedDeliverables, func(item store.RecordPlanGeneratedDeliverable) bool {
		return item.ElementKey == "private" || item.ElementKey == "trimmed"
	}) {
		t.Fatalf("record without read or recycle permission is visible: %+v", limited.GeneratedDeliverables)
	}

	_, err = editProjectDefinition(ctx, repo, admin, project.ID, func(definition *store.ProjectDefinition) {
		definition.Workflows[1].NodeFlow.Nodes[0].Restricted = true
	})
	must(t, err)
	restricted := createReview("受限结论")
	for _, hasOutcome := range []bool{false, true} {
		if hasOutcome {
			decide(restricted.ID, "accepted", "go")
		}
		limited = readNode(viewer, restricted.ID)
		assertHiddenCounts(limited)
		item := details(limited, "accepted")
		if item.GateState != "" || item.Conclusion != nil || item.ConclusionNodeID != "" {
			t.Fatalf("restricted child conclusion leaked with decided=%t: %+v", hasOutcome, item)
		}
	}
}
