package definition_test

import (
	"encoding/json"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestWorkflowUpgradePreviewUsesCandidateDefinitionOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	actor := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(actor), "发布预估")
	must(t, err)
	definition := projectfixture.NodeFlowDefinition()
	graph := definition.Workflows[0].NodeFlow
	graph.Nodes = graph.Nodes[:2]
	graph.Nodes[0].FormID = ""
	graph.Edges = []configmodel.ProjectNodeEdge{{From: "intake", To: "build"}}
	release := publishDefinitionTemplate(t, repo, actor, space.ID, definition)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(actor), configmodel.CreateProjectInput{Name: "交付物升级", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
	must(t, err)
	item, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(actor), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "现有交付",
		RoleAssignments: map[string][]string{"lead": {actor.MemberID}, "developer": {actor.MemberID}}}, "")
	must(t, err)

	definition.Fields = append(definition.Fields, configmodel.ProjectField{ID: "artifact-note", Key: "artifact-note", Name: "交付说明", Kind: "text"})
	definition.Types = append(definition.Types, configmodel.ProjectWorkItemType{
		ID: "artifact", Key: "artifact", Name: "新增交付物", CreateFormID: "artifact-create",
		FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "artifact-note", DefaultValue: json.RawMessage(`"新定义默认值"`)}},
	})
	definition.Forms = append(definition.Forms, configmodel.ProjectForm{
		ID: "artifact-create", Key: "artifact-create", Name: "交付物创建", TypeID: "artifact", Context: "create",
		Fields: []configmodel.ProjectFormField{{FieldID: "artifact-note", Required: true}},
	})
	graph.Nodes[0].PlanDeliverables = &configmodel.ProjectPlanDeliverables{Generate: []configmodel.ProjectPlanDeliverableGeneration{{
		ID: "new-artifact", TargetTypeID: "artifact", Title: "新版必需交付物", RequireCompletion: true,
	}}}
	draft, err := repo.Definition.ProjectDefinitionDraft(ctx, definitionActorForTest(actor), project.ID)
	must(t, err)
	definition.Revision = 0
	draft, err = repo.Definition.SaveProjectDefinitionDraft(ctx, definitionActorForTest(actor), project.ID, configmodel.SaveProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision, Configuration: definition,
	})
	must(t, err)
	count := func(table string) int {
		t.Helper()
		var n int
		must(t, db.QueryRowContext(ctx, "SELECT count(*) FROM "+table+" WHERE tenant_id=$1 AND project_id=$2", actor.TenantID, project.ID).Scan(&n))
		return n
	}
	tables := []string{"project_config_revisions", "entity_types", "field_defs", "project_record_flows", "audit_events", "event_outbox"}
	before := make(map[string]int)
	for _, table := range tables {
		before[table] = count(table)
	}
	preview, err := repo.Definition.PreviewProjectDefinitionDraft(ctx, definitionActorForTest(actor), project.ID, configmodel.PreviewProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision, AutoUpgradeUnfinished: true,
	})
	must(t, err)
	if !preview.CanPublish || preview.WorkflowUpgrade == nil || preview.WorkflowUpgrade.Eligible != 1 ||
		preview.WorkflowUpgrade.NeedsConfirmation != 0 {
		t.Fatalf("candidate definition did not drive migration preflight: %+v", preview)
	}
	for _, table := range tables {
		if got := count(table); got != before[table] {
			t.Fatalf("preview persisted %s rows: %d -> %d", table, before[table], got)
		}
	}
	current, err := repo.Definition.Config(ctx, definitionActorForTest(actor), project.ID)
	must(t, err)
	if current.Revision != draft.BaseProjectRevision {
		t.Fatalf("preview advanced project configuration: %+v", current)
	}
	published, err := repo.Definition.PublishProjectDefinitionDraft(ctx, definitionActorForTest(actor), project.ID, configmodel.PublishProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision,
		AutoUpgradeUnfinished: true, PreviewHash: preview.PreviewHash,
	})
	must(t, err)
	processed, err := repo.Definition.RunNextProjectWorkflowUpgrade(ctx)
	must(t, err)
	if !processed {
		t.Fatal("workflow upgrade was not executed")
	}
	result, err := repo.Definition.ProjectWorkflowUpgrade(ctx, definitionActorForTest(actor), project.ID, published.Revision, "", 10)
	must(t, err)
	if result.Upgraded != preview.WorkflowUpgrade.Eligible || result.NeedsConfirmation != preview.WorkflowUpgrade.NeedsConfirmation {
		t.Fatalf("worker disagreed with publication preview: %+v, %+v", preview.WorkflowUpgrade, result)
	}
	var note string
	must(t, db.QueryRowContext(ctx, `SELECT r.attributes->>'artifact-note' FROM records r
		JOIN record_plan_generated_deliverables generated ON generated.tenant_id=r.tenant_id
			AND generated.project_id=r.project_id AND generated.deliverable_id=r.id
		WHERE generated.tenant_id=$1 AND generated.project_id=$2 AND generated.source_id=$3::uuid`,
		actor.TenantID, project.ID, item.ID).Scan(&note))
	if note != "新定义默认值" {
		t.Fatalf("new deliverable lost its prospective defaults: %q", note)
	}
}
