package definition_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestProjectReviewElementLibraryPinsGeneratedElementsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	project, err := createDefinitionProject(ctx, repo, admin, configmodel.CreateProjectInput{Name: "共享评审要素"})
	must(t, err)

	definition := projectfixture.ReviewElementDefinition()
	requireCompletion := false
	always := []configmodel.ProjectNodeCondition{}
	definition.ReviewElements = []configmodel.ProjectReviewElementDefinition{
		{Key: "api-design", TargetTypeID: "element", WorkflowID: "element-flow", Title: "接口设计",
			RequireCompletion: true, ConclusionNodeID: "decide", RequireConclusion: configengine.PlanDeliverableConclusionPassed, Trimmable: true,
			Values: map[string]json.RawMessage{"checklist": json.RawMessage(`"原清单"`)}},
		{Key: "capacity", TargetTypeID: "element", Title: "容量评估", RequireCompletion: true,
			Conditions: []configmodel.ProjectNodeCondition{{FieldID: "highload", Equals: json.RawMessage("true")}}},
	}
	definition.NodeResources = []configmodel.ProjectNodeResource{{
		ID: "review-meeting", Key: "review-meeting", Name: "评审会议", RoleIDs: []string{"pm"},
		PlanDeliverables: &configmodel.ProjectPlanDeliverables{Generate: []configmodel.ProjectPlanDeliverableGeneration{{
			ID: "capacity-slot", ElementKey: "capacity",
			Overrides: &configmodel.ProjectReviewElementOverrides{Conditions: &always, RequireCompletion: &requireCompletion},
		}}},
	}}
	node := &definition.Workflows[0].NodeFlow.Nodes[0]
	node.ResourceID = "review-meeting"
	node.PlanDeliverables = &configmodel.ProjectPlanDeliverables{Generate: []configmodel.ProjectPlanDeliverableGeneration{{
		ID: "api-slot", ElementKey: "api-design",
	}}}
	_, err = publishProjectDefinition(ctx, repo, admin, project.ID, definition)
	must(t, err)

	create := func(title string) workitemmodel.Record {
		t.Helper()
		record, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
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

	_, err = editProjectDefinition(ctx, repo, admin, project.ID, func(definition *configmodel.ProjectDefinition) {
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

	draft, err := repo.Definition.ProjectDefinitionDraft(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	draft.Configuration.ReviewElements = slices.DeleteFunc(draft.Configuration.ReviewElements,
		func(item configmodel.ProjectReviewElementDefinition) bool { return item.Key == "api-design" })
	draft, err = repo.Definition.SaveProjectDefinitionDraft(ctx, definitionActorForTest(admin), project.ID, configmodel.SaveProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision, Configuration: draft.Configuration,
	})
	must(t, err)
	preview, err := repo.Definition.PreviewProjectDefinitionDraft(ctx, definitionActorForTest(admin), project.ID, configmodel.PreviewProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision,
	})
	must(t, err)
	if preview.CanPublish || !slices.ContainsFunc(preview.Issues, func(issue configmodel.ProjectDefinitionPublishIssue) bool {
		return issue.Code == "review_element_referenced" && issue.Location != nil &&
			issue.Location.ID == "requirement-review" && issue.Location.ItemID == "review"
	}) {
		t.Fatalf("missing referencing node in publication preview: %+v", preview.Issues)
	}
	_, err = repo.Definition.PublishProjectDefinitionDraft(ctx, definitionActorForTest(admin), project.ID, configmodel.PublishProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision,
	})
	requireDomainError(t, err, http.StatusBadRequest, "review_element_referenced")
}
