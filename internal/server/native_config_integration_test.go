package server_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	identitydata "github.com/AsterLabsHQ/aster-server/internal/data/identity"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/panoramafixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestConfigurationOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	actor := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "configuration-integration"}
	editor := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: "zhou"}

	templates, err := repo.Definition.Templates(ctx, definitionActorForAPITest(t, actor))
	must(t, err)
	if len(templates) != 3 {
		t.Fatalf("expected three built-in templates, got %+v", templates)
	}
	_, err = repo.Definition.Config(ctx, definitionActorForAPITest(t, editor), schema.DemoProjectID)
	requireViewStatus(t, err, http.StatusForbidden)

	content, err := viewFixtureCurrentDefinition(ctx, repo, definitionActorForAPITest(t, actor), schema.DemoProjectID)
	must(t, err)
	for i := range content.Relations {
		if content.Relations[i].ID == "cast" {
			one := 1
			content.Relations[i].SourceMax = &one
		}
	}
	_, err = publishAPITestDefinition(ctx, repo.Definition, definitionActorForAPITest(t, actor), schema.DemoProjectID, content)
	requireViewStatus(t, err, http.StatusConflict)

	source, err := viewFixtureProject(t, repo, ctx, actor, configmodel.CreateProjectInput{Name: "研发源项目", TemplateID: "software"})
	must(t, err)
	version1, err := repo.Definition.Config(ctx, definitionActorForAPITest(t, actor), source.ID)
	must(t, err)
	if version1.Revision != 1 || len(version1.Types) != 4 {
		t.Fatalf("unexpected software configuration: %+v", version1)
	}
	var requirement *configmodel.Type
	for i := range version1.Types {
		if version1.Types[i].ID == "requirement" {
			requirement = &version1.Types[i]
		}
	}
	if requirement == nil || requirement.Workflow.InitialStatusID != "backlog" {
		t.Fatalf("expected requirements workflow: %+v", requirement)
	}
	original, err := createAPITestRecord(t, repo.WorkItems, ctx, actor, source.ID, workitemmodel.CreateWorkItemInput{TypeID: requirement.ID, Title: "业务原记录"}, "")
	must(t, err)
	draft, err := repo.Definition.ProjectDefinitionDraft(ctx, definitionActorForAPITest(t, actor), source.ID)
	must(t, err)
	for i := range draft.Configuration.Types {
		if draft.Configuration.Types[i].ID == requirement.ID {
			draft.Configuration.Types[i].Name = "功能需求"
		}
	}
	for i := range draft.Configuration.Workflows {
		workflow := &draft.Configuration.Workflows[i]
		if workflow.ID == "requirement-flow" {
			workflow.InitialStatusID = "review"
			// All statuses stay reachable; review can no longer move directly back to backlog.
			workflow.Transitions = []configmodel.ProjectWorkflowTransition{
				{From: "review", To: "development"}, {From: "development", To: "released"}, {From: "released", To: "backlog"},
			}
		}
	}
	published, err := publishAPITestDefinition(ctx, repo.Definition, definitionActorForAPITest(t, actor), source.ID, draft.Configuration)
	must(t, err)
	if published.Revision != 2 || len(published.AutomationTemplates) != 3 {
		t.Fatalf("expected revision 2 with all three presets, got revision=%d presets=%+v", published.Revision, published.AutomationTemplates)
	}
	_, err = repo.Definition.SaveProjectDefinitionDraft(ctx, definitionActorForAPITest(t, actor), source.ID, configmodel.SaveProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision, Configuration: draft.Configuration,
	})
	requireViewStatus(t, err, http.StatusConflict)
	after, err := createAPITestRecord(t, repo.WorkItems, ctx, actor, source.ID, workitemmodel.CreateWorkItemInput{TypeID: requirement.ID, Title: "新流程记录"}, "")
	must(t, err)
	if original.Status != "backlog" || after.Status != "review" {
		t.Fatalf("workflow initial states were not isolated: %s and %s", original.Status, after.Status)
	}
	review, backlog := "review", "backlog"
	oldMove, err := updateAPITestRecord(t, repo.WorkItems, ctx, actor, source.ID, original.ID, workitemtx.UpdateRecordTxInput{Revision: original.Revision, Status: &review})
	must(t, err)
	_, err = updateAPITestRecord(t, repo.WorkItems, ctx, actor, source.ID, oldMove.ID, workitemtx.UpdateRecordTxInput{Revision: oldMove.Revision, Status: &backlog})
	must(t, err)
	_, err = updateAPITestRecord(t, repo.WorkItems, ctx, actor, source.ID, after.ID, workitemtx.UpdateRecordTxInput{Revision: after.Revision, Status: &backlog})
	requireViewStatus(t, err, http.StatusConflict)

	custom, err := projectfixture.CaptureTemplate(ctx, repo.Definition, definitionActorForAPITest(t, actor), configmodel.CreateTemplateInput{ProjectID: source.ID, Name: "研发定制模板"})
	must(t, err)
	clone, err := repo.Definition.CreateProject(ctx, definitionActorForAPITest(t, actor), configmodel.CreateProjectInput{Name: "研发复用项目", SpaceID: source.SpaceID, TemplateID: custom.ID})
	must(t, err)
	projectRecords, err := repo.ProjectRecords(ctx, workItemActorForAPITest(t, actor), clone.ID)
	must(t, err)
	projectMembers, err := repo.Definition.ProjectMembers(ctx, definitionActorForAPITest(t, actor), clone.ID)
	must(t, err)
	if len(projectRecords) != 0 || len(projectMembers) != 1 {
		t.Fatalf("template unexpectedly copied business records or membership: records=%+v members=%+v", projectRecords, projectMembers)
	}
	cloneConfig, err := repo.Definition.Config(ctx, definitionActorForAPITest(t, actor), clone.ID)
	must(t, err)
	renamedType := cloneConfig.Types[0].ID
	_, err = editViewFixtureDefinition(t, ctx, repo, actor, clone.ID, func(definition *configmodel.ProjectDefinition) {
		for i := range definition.Types {
			if definition.Types[i].ID == renamedType {
				definition.Types[i].Name = "冲刺"
			}
		}
	})
	must(t, err)
	unchanged, err := repo.Definition.Config(ctx, definitionActorForAPITest(t, actor), source.ID)
	must(t, err)
	for _, kind := range unchanged.Types {
		if kind.ID == renamedType && kind.Name == "冲刺" {
			t.Fatal("changes to cloned project modified the template source")
		}
	}
	var writeEvents int
	must(t, db.QueryRowContext(ctx, `
		SELECT count(*) FROM event_outbox WHERE tenant_id = $1 AND project_id = $2
		AND event_type IN ('project.created', 'project.config_published', 'project.template_created')
	`, actor.TenantID, source.ID).Scan(&writeEvents))
	if writeEvents != 3 {
		t.Fatalf("expected project creation, one config publish, and template creation events, got %d", writeEvents)
	}

	t.Run("blank project defines a new industry workflow", func(t *testing.T) {
		project, err := viewFixtureProject(t, repo, ctx, actor, configmodel.CreateProjectInput{Name: "采购交付"})
		must(t, err)
		config, err := repo.Definition.Config(ctx, definitionActorForAPITest(t, actor), project.ID)
		must(t, err)
		if len(config.Types) != 0 || len(config.Relations) != 0 || len(config.TaskTemplates) != 0 {
			t.Fatalf("unexpected initial business configuration: %+v", config)
		}
		definition := configmodel.ProjectDefinition{
			Types: []configmodel.ProjectWorkItemType{
				{ID: "order", Key: "order", Name: "采购单", WorkflowIDs: []string{"order-flow"}, DefaultWorkflowID: "order-flow"},
				{ID: "supplier", Key: "supplier", Name: "供应商", FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "region", Required: true}}},
			},
			Fields: []configmodel.ProjectField{{ID: "region", Key: "region", Name: "归属区域", Kind: "text"}},
			Workflows: []configmodel.ProjectWorkflow{{
				ID: "order-flow", Key: "order-flow", Name: "采购流程", InitialStatusID: "draft",
				Statuses: []configmodel.WorkflowStatus{
					{ID: "draft", Name: "待提交", Category: "todo"},
					{ID: "received", Name: "已收货", Category: "done"},
				},
				Transitions: []configmodel.ProjectWorkflowTransition{{From: "draft", To: "received"}},
			}},
			Relations: []configmodel.Relation{{ID: "purchase_source", Name: "供货方", ReverseName: "供货单",
				SourceTypeID: "order", TargetTypeID: "supplier"}},
		}
		_, err = publishAPITestDefinition(ctx, repo.Definition, definitionActorForAPITest(t, actor), project.ID, definition)
		must(t, err)
		order, err := createAPITestRecord(t, repo.WorkItems, ctx, actor, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "order", Title: "办公用品"}, "")
		must(t, err)
		if order.Status != "draft" {
			t.Fatalf("purchase order used unexpected initial status %q", order.Status)
		}
		supplier, err := createAPITestRecord(t, repo.WorkItems, ctx, actor, project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: "supplier", Title: "本地供应商", Values: map[string]json.RawMessage{"region": json.RawMessage(`"华东"`)},
		}, "")
		must(t, err)
		edge := workitemmodel.Link{RelationID: "purchase_source", SourceID: order.ID, TargetID: supplier.ID}
		_, err = repo.WorkItems.CreateLink(ctx, workItemActorForAPITest(t, actor), project.ID, edge)
		must(t, err)
		received := "received"
		updated, err := updateAPITestRecord(t, repo.WorkItems, ctx, actor, project.ID, order.ID, workitemtx.UpdateRecordTxInput{Revision: order.Revision, Status: &received})
		must(t, err)
		workspace, err := repo.WorkItems.Workspace(ctx, workItemActorForAPITest(t, actor), project.ID)
		must(t, err)
		items, err := repo.ProjectRecords(ctx, workItemActorForAPITest(t, actor), project.ID)
		must(t, err)
		links, err := repo.ProjectLinks(ctx, workItemActorForAPITest(t, actor), project.ID, items)
		must(t, err)
		if updated.Status != received || len(links) != 1 || links[0] != edge || len(workspace.Types) != 2 {
			t.Fatalf("configured status or relationship was not projected: record=%+v links=%+v", updated, links)
		}
		template, err := projectfixture.CaptureTemplate(ctx, repo.Definition, definitionActorForAPITest(t, actor), configmodel.CreateTemplateInput{ProjectID: project.ID, Name: "采购交付模板"})
		must(t, err)
		copiedProject, err := repo.Definition.CreateProject(ctx, definitionActorForAPITest(t, actor), configmodel.CreateProjectInput{Name: "采购交付二期", SpaceID: project.SpaceID, TemplateID: template.ID})
		must(t, err)
		copied, err := repo.WorkItems.Workspace(ctx, workItemActorForAPITest(t, actor), copiedProject.ID)
		must(t, err)
		copiedRecords, err := repo.ProjectRecords(ctx, workItemActorForAPITest(t, actor), copiedProject.ID)
		must(t, err)
		if len(copied.Types) != 2 || len(copied.Relations) != 1 || len(copiedRecords) != 0 {
			t.Fatalf("template copied unexpected content: %+v", copied)
		}
	})
}

func TestOptionColorsAndMemberKindsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	world := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "option-colors"}
	actor := definitionActorForAPITest(t, owner)
	project, err := createAPITestProjectInOwnSpace(t, world, owner, configmodel.CreateProjectInput{Name: "选项颜色"})
	must(t, err)
	publish := func(colors ...string) (configmodel.ProjectConfig, error) {
		return editViewFixtureDefinition(t, ctx, world, owner, project.ID, func(definition *configmodel.ProjectDefinition) {
			sample := projectfixture.SampleDefinition()
			sample.Revision = definition.Revision
			for i, color := range colors {
				sample.Fields[0].Options[i].Color = color
			}
			*definition = sample
		})
	}
	stored := func(config configmodel.ProjectConfig) string {
		t.Helper()
		catalog, err := world.WorkItems.ProjectRecordSchema(ctx, workItemActorForAPITest(t, owner), project.ID)
		must(t, err)
		var colors [2]string
		for i, fields := range [][]configmodel.Field{config.Types[0].Fields, catalog.Types[0].Fields} {
			for _, field := range fields {
				if field.ID == "priority" {
					colors[i] = field.Options[0].Color + "," + field.Options[1].Color
				}
			}
		}
		if colors[0] != colors[1] {
			t.Fatalf("the configuration has %q, the record schema %q", colors[0], colors[1])
		}
		return colors[0]
	}
	first, err := publish("red")
	must(t, err)
	if got := stored(first); got != "red," {
		t.Fatalf("published colors are %q", got)
	}
	second, err := publish("", "teal")
	must(t, err)
	if got := stored(second); got != ",teal" || second.Revision == first.Revision {
		t.Fatalf("changed colors are %q in revision %d", got, second.Revision)
	}
	_, err = publish("#ff0000")
	requireDomainError(t, err, http.StatusBadRequest, "invalid_field_option")

	agent, err := world.Identity.CreateTenantMember(ctx, identityTestSubject(t, owner), "option-colors-agent", identitybiz.CreateTenantMemberInput{
		Name: "评审智能体", Kind: identitydata.MemberKindAgent})
	must(t, err)
	added, err := world.Definition.SetProjectMember(ctx, actor, project.ID, agent.ID, "editor")
	must(t, err)
	members, err := world.Definition.ProjectMembers(ctx, actor, project.ID)
	must(t, err)
	kinds := make(map[string]string)
	for _, member := range members {
		kinds[member.ID] = member.Kind
	}
	if added.Kind != "agent" || len(kinds) != 2 || kinds[agent.ID] != "agent" || kinds[owner.MemberID] != "human" {
		t.Fatalf("member kinds are %+v after adding %+v", kinds, added)
	}
}

func TestStatusColorsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	world := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "status-colors"}
	project, err := createAPITestProjectInOwnSpace(t, world, owner, configmodel.CreateProjectInput{Name: "状态颜色"})
	must(t, err)
	publish := func(open, closed string) (configmodel.ProjectConfig, error) {
		return editViewFixtureDefinition(t, ctx, world, owner, project.ID, func(definition *configmodel.ProjectDefinition) {
			sample := projectfixture.SampleDefinition()
			sample.Revision = definition.Revision
			sample.Workflows[0].Statuses[0].Color, sample.Workflows[0].Statuses[1].Color = open, closed
			if closed == "" { // The status of the second item is no longer published.
				sample.Workflows[0].Statuses[1].ID = "finished"
				sample.Workflows[0].Transitions[0].To = "finished"
			}
			*definition = sample
		})
	}
	first, err := publish("blue", "green")
	must(t, err)
	// The items start with a configuration that did not change the definition.
	_, err = world.Definition.PublishConfig(ctx, definitionActorForAPITest(t, owner), project.ID, projectContent(first))
	must(t, err)
	actor, caller := workItemActorForAPITest(t, owner), viewFixtureWorkItemCaller(t, owner)
	ids := make([]string, 2)
	for i := range ids {
		item, err := createAPITestRecord(t, world.WorkItems, ctx, owner, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "着色"}, "")
		must(t, err)
		ids[i] = item.ID
	}
	closed := "closed"
	_, err = world.WorkItems.UpdateWorkItem(ctx, actor, project.ID, ids[1], workitemmodel.UpdateWorkItemInput{
		Revision: lifecycleFixtureRevision(t, world, owner, project.ID, ids[1]), Status: &closed})
	must(t, err)
	view, err := world.Views.CreatePanoramaView(ctx, viewFixtureActor(t, owner), viewsmodel.PanoramaViewInput{Name: "颜色", SpaceID: project.SpaceID, Visibility: "shared", Sort: "title_asc",
		Sources: []viewsmodel.PanoramaViewSource{{ProjectID: project.ID, TypeID: "bug"}},
		Columns: []viewsmodel.PanoramaViewColumn{{ID: "level", Name: "级别", Mappings: []viewsmodel.PanoramaViewColumnMapping{{ProjectID: project.ID, TypeID: "bug", FieldID: "priority"}}}}})
	must(t, err)

	check := func(name, open, closed string, outdated bool) {
		t.Helper()
		want := map[string]string{ids[0]: open, ids[1]: closed}
		page, err := world.WorkItemQuery.QueryRecords(ctx, caller, project.ID, workitemquery.RecordQueryInput{})
		must(t, err)
		for _, item := range page.Items {
			if item.StatusColor != want[item.ID] || item.StatusName == "" || item.HasNewWorkflowVersion == nil || *item.HasNewWorkflowVersion != outdated {
				t.Errorf("%s: the row has the status %q %q, want %q, new version %t", name, item.StatusName, item.StatusColor, want[item.ID], *item.HasNewWorkflowVersion)
			}
			detail, err := world.WorkItems.Record(ctx, workItemActorForAPITest(t, owner), project.ID, item.ID)
			must(t, err)
			if detail.StatusColor != want[item.ID] {
				t.Errorf("%s: the detail has the color %q, want %q", name, detail.StatusColor, want[item.ID])
			}
			plan, err := world.Planning.RecordPlan(ctx, planningActorForAPITest(t, owner), project.ID, item.ID)
			must(t, err)
			if plan.Rows[0].StatusColor != want[item.ID] {
				t.Errorf("%s: the plan has the color %q, want %q", name, plan.Rows[0].StatusColor, want[item.ID])
			}
		}
		groups, err := world.WorkItemQuery.GroupRecords(ctx, caller, project.ID, workitemquery.RecordGroupInput{GroupBy: workitemquery.RecordGroupBy{Property: "status"}})
		must(t, err)
		panorama, err := world.Panorama.QueryPanoramaView(ctx, viewFixtureSubject(t, owner), view.ID, panoramafixture.ViewQueryInput{})
		must(t, err)
		var grouped, mapped []string
		for _, group := range groups.Groups {
			grouped = append(grouped, group.StatusColor)
		}
		for _, item := range panorama.Items {
			mapped = append(mapped, item.StatusColor)
		}
		colors := []string{open, closed}
		slices.Sort(colors)
		slices.Sort(grouped)
		slices.Sort(mapped)
		if !slices.Equal(grouped, colors) || !slices.Equal(mapped, colors) || len(page.Items) != 2 {
			t.Errorf("%s: %d rows, groups %q, panorama %q, want %q", name, len(page.Items), grouped, mapped, colors)
		}
	}
	check("first colors", "blue", "green", false)
	config, err := publish("red", "teal")
	must(t, err)
	check("new colors", "red", "teal", false)
	for _, kind := range config.Types {
		if kind.ID == "bug" && (kind.Workflow.Statuses[0].Color != "red" || kind.Workflow.Statuses[1].Color != "teal") {
			t.Errorf("the configuration has the statuses %+v", kind.Workflow.Statuses)
		}
	}
	_, err = publish("crimson", "teal")
	requireDomainError(t, err, http.StatusBadRequest, "invalid_workflow_status")
	_, err = publish("pink", "")
	must(t, err)
	check("retired status", "pink", "green", true)
}
