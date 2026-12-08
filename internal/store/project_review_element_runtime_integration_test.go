package store_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
)

func TestProjectReviewElementLibraryPinsGeneratedElementsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	project, err := createProjectInOwnSpace(repo, ctx, admin, store.CreateProjectInput{Name: "共享评审要素"})
	must(t, err)

	definition := reviewElementConfiguration()
	requireCompletion := false
	always := []store.ProjectNodeCondition{}
	definition.ReviewElements = []store.ProjectReviewElementDefinition{
		{Key: "api-design", TargetTypeID: "element", WorkflowID: "element-flow", Title: "接口设计",
			RequireCompletion: true, ConclusionNodeID: "decide", RequireConclusion: store.PlanDeliverableConclusionPassed, Trimmable: true,
			Values: map[string]json.RawMessage{"checklist": json.RawMessage(`"原清单"`)}},
		{Key: "capacity", TargetTypeID: "element", Title: "容量评估", RequireCompletion: true,
			Conditions: []store.ProjectNodeCondition{{FieldID: "highload", Equals: json.RawMessage("true")}}},
	}
	definition.NodeResources = []store.ProjectNodeResource{{
		ID: "review-meeting", Key: "review-meeting", Name: "评审会议", RoleIDs: []string{"pm"},
		PlanDeliverables: &store.ProjectPlanDeliverables{Generate: []store.ProjectPlanDeliverableGeneration{{
			ID: "capacity-slot", ElementKey: "capacity",
			Overrides: &store.ProjectReviewElementOverrides{Conditions: &always, RequireCompletion: &requireCompletion},
		}}},
	}}
	node := &definition.Workflows[0].NodeFlow.Nodes[0]
	node.ResourceID = "review-meeting"
	node.PlanDeliverables = &store.ProjectPlanDeliverables{Generate: []store.ProjectPlanDeliverableGeneration{{
		ID: "api-slot", ElementKey: "api-design",
	}}}
	_, err = publishProjectDefinition(ctx, repo, admin, project.ID, definition)
	must(t, err)

	create := func(title string) store.Record {
		t.Helper()
		record, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{
			TypeID: "requirement", Title: title,
			Values:          map[string]json.RawMessage{"highload": json.RawMessage("false")},
			RoleAssignments: map[string][]string{"pm": {admin.MemberID}},
		}, "")
		must(t, err)
		return record
	}
	type element struct {
		id, key, title, checklist, conclusionNode string
		revision                                  int64
		required, trimmable                       bool
	}
	elements := func(recordID string) map[string]element {
		t.Helper()
		rows, err := db.QueryContext(ctx, `SELECT g.binding_id, g.deliverable_id, g.element_key, r.title,
			COALESCE(r.attributes->>'checklist',''), g.conclusion_node_id, g.source_config_revision,
			g.requires_completion, g.trimmable
			FROM record_plan_generated_deliverables g
			JOIN records r ON (r.tenant_id,r.project_id,r.id)=(g.tenant_id,g.project_id,g.deliverable_id)
			WHERE (g.tenant_id,g.project_id,g.source_id,g.source_node_id)=($1,$2,$3,'review')`,
			admin.TenantID, project.ID, recordID)
		must(t, err)
		defer rows.Close()
		result := map[string]element{}
		for rows.Next() {
			var slot string
			var item element
			must(t, rows.Scan(&slot, &item.id, &item.key, &item.title, &item.checklist, &item.conclusionNode,
				&item.revision, &item.required, &item.trimmable))
			result[slot] = item
		}
		must(t, rows.Err())
		return result
	}

	oldSource := create("第一条需求")
	old := elements(oldSource.ID)
	api, capacity := old["api-slot"], old["capacity-slot"]
	if len(old) != 2 || api.key != "api-design" || api.title != "接口设计" || api.checklist != "原清单" ||
		api.conclusionNode != "decide" || !api.required || !api.trimmable ||
		capacity.key != "capacity" || capacity.title != "容量评估" || capacity.required || capacity.trimmable {
		t.Fatalf("generated elements did not apply the library and node resource overrides: %+v", old)
	}

	_, err = editProjectDefinition(ctx, repo, admin, project.ID, func(definition *store.ProjectDefinition) {
		api := &definition.ReviewElements[0]
		api.Title = "新版接口设计"
		api.Values["checklist"] = json.RawMessage(`"新版清单"`)
		api.Trimmable = false
	})
	must(t, err)
	newSource := create("第二条需求")
	fresh := elements(newSource.ID)
	newAPI := fresh["api-slot"]
	if len(fresh) != 2 || newAPI.id == api.id || newAPI.key != api.key || newAPI.title != "新版接口设计" ||
		newAPI.checklist != "新版清单" || !newAPI.required || newAPI.trimmable || newAPI.revision <= api.revision {
		t.Fatalf("new creation did not use the updated library: %+v", fresh)
	}
	if after := elements(oldSource.ID); !reflect.DeepEqual(after, old) {
		t.Fatalf("publishing mutated generated elements: before=%+v after=%+v", old, after)
	}

	var authored, pinned bool
	must(t, db.QueryRowContext(ctx, `SELECT
		release.definition #> '{workflows,0,nodeFlow,nodes,0,planDeliverables,generate,0}'
			= '{"id":"api-slot","elementKey":"api-design"}'::jsonb,
		EXISTS (SELECT 1 FROM jsonb_array_elements(snapshot.snapshot #> '{nodeFlow,nodes,0,planDeliverables,generate}') AS slot(value)
			WHERE slot.value->>'id'='api-slot' AND slot.value->>'title'='接口设计' AND slot.value->>'requireConclusion'='passed')
		FROM project_config_revisions release
		JOIN project_record_flows snapshot ON (snapshot.tenant_id,snapshot.project_id,snapshot.config_revision)
			=(release.tenant_id,release.project_id,release.revision)
		WHERE (release.tenant_id,release.project_id,release.revision)=($1,$2,$3)
			AND (snapshot.type_id,snapshot.flow_key)=('requirement','requirement-review')`,
		admin.TenantID, project.ID, api.revision).Scan(&authored, &pinned))
	if !authored || !pinned {
		t.Fatalf("expected an authored release and a compiled workflow pin, got authored=%t pinned=%t", authored, pinned)
	}

	draft, err := definitionServiceForTest(repo).ProjectDefinitionDraft(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	draft.Configuration.ReviewElements = slices.DeleteFunc(draft.Configuration.ReviewElements,
		func(item store.ProjectReviewElementDefinition) bool { return item.Key == "api-design" })
	draft, err = definitionServiceForTest(repo).SaveProjectDefinitionDraft(ctx, definitionActorForTest(admin), project.ID, store.SaveProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision, Configuration: draft.Configuration,
	})
	must(t, err)
	preview, err := definitionServiceForTest(repo).PreviewProjectDefinitionDraft(ctx, definitionActorForTest(admin), project.ID, store.PreviewProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision,
	})
	must(t, err)
	if preview.CanPublish || !slices.ContainsFunc(preview.Issues, func(issue store.ProjectDefinitionPublishIssue) bool {
		return issue.Code == "review_element_referenced" && issue.Location != nil &&
			issue.Location.ID == "requirement-review" && issue.Location.ItemID == "review"
	}) {
		t.Fatalf("missing referencing node in publication preview: %+v", preview.Issues)
	}
	_, err = definitionServiceForTest(repo).PublishProjectDefinitionDraft(ctx, definitionActorForTest(admin), project.ID, store.PublishProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision,
	})
	requireDomainError(t, err, http.StatusBadRequest, "review_element_referenced")
}
