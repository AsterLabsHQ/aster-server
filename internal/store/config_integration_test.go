package store_test

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"

	"ones.local/backend/internal/store"
)

func TestConfigurationOnPostgres(t *testing.T) {
	dsn := os.Getenv("ONES_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set ONES_TEST_DATABASE_URL to enable the PostgreSQL integration test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	cfg, err := pgx.ParseConfig(dsn)
	must(t, err)
	admin := stdlib.OpenDB(*cfg)
	defer admin.Close()
	schema := testSchemaIdentifier("ones_cfg_test_")
	_, err = admin.ExecContext(ctx, "CREATE SCHEMA "+schema)
	must(t, err)
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		if _, err := admin.ExecContext(cleanup, "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Error(err)
		}
	}()
	cfg.RuntimeParams["search_path"] = schema
	db := stdlib.OpenDB(*cfg)
	defer db.Close()
	must(t, store.Migrate(ctx, db))
	must(t, seedDemoForTest(ctx, db))
	repo := newDefinitionTestStore(db)
	actor := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID, RequestID: "configuration-integration"}
	editor := store.Principal{TenantID: store.DemoTenantID, MemberID: "zhou"}

	templates, err := definitionServiceForTest(repo).Templates(ctx, definitionActorForTest(actor))
	must(t, err)
	if len(templates) != 3 {
		t.Fatalf("expected three built-in templates, got %+v", templates)
	}
	_, err = definitionServiceForTest(repo).Config(ctx, definitionActorForTest(editor), store.DemoProjectID)
	requireStatus(t, err, http.StatusForbidden)

	content, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(actor), store.DemoProjectID)
	must(t, err)
	for i := range content.Relations {
		if content.Relations[i].ID == "cast" {
			one := 1
			content.Relations[i].SourceMax = &one
		}
	}
	_, err = publishRuntimeTypeFixture(ctx, repo, actor, store.DemoProjectID, content)
	requireStatus(t, err, http.StatusConflict)

	source, err := createProjectInOwnSpace(repo, ctx, actor, store.CreateProjectInput{Name: "研发源项目", TemplateID: "software"})
	must(t, err)
	version1, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(actor), source.ID)
	must(t, err)
	if version1.Revision != 1 || len(version1.Types) != 4 {
		t.Fatalf("unexpected software configuration: %+v", version1)
	}
	var requirement *store.Type
	for i := range version1.Types {
		if version1.Types[i].ID == "requirement" {
			requirement = &version1.Types[i]
		}
	}
	if requirement == nil || requirement.Workflow.InitialStatusID != "backlog" {
		t.Fatalf("expected requirements workflow: %+v", requirement)
	}
	original, err := createRecordForTest(repo, ctx, actor, source.ID, store.CreateRecordInput{TypeID: requirement.ID, Title: "业务原记录"}, "")
	must(t, err)
	draft, err := definitionServiceForTest(repo).ProjectDefinitionDraft(ctx, definitionActorForTest(actor), source.ID)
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
			workflow.Transitions = []store.ProjectWorkflowTransition{
				{From: "review", To: "development"}, {From: "development", To: "released"}, {From: "released", To: "backlog"},
			}
		}
	}
	published, err := publishProjectDefinition(ctx, repo, actor, source.ID, draft.Configuration)
	must(t, err)
	if published.Revision != 2 || len(published.AutomationTemplates) != 3 {
		t.Fatalf("expected revision 2 with all three presets, got revision=%d presets=%+v", published.Revision, published.AutomationTemplates)
	}
	_, err = definitionServiceForTest(repo).SaveProjectDefinitionDraft(ctx, definitionActorForTest(actor), source.ID, store.SaveProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision, Configuration: draft.Configuration,
	})
	requireStatus(t, err, http.StatusConflict)
	after, err := createRecordForTest(repo, ctx, actor, source.ID, store.CreateRecordInput{TypeID: requirement.ID, Title: "新流程记录"}, "")
	must(t, err)
	if original.Status != "backlog" || after.Status != "review" {
		t.Fatalf("workflow initial states were not isolated: %s and %s", original.Status, after.Status)
	}
	review, backlog := "review", "backlog"
	oldMove, err := updateRecordForTest(repo, ctx, actor, source.ID, original.ID, store.UpdateRecordInput{Revision: original.Revision, Status: &review})
	must(t, err)
	_, err = updateRecordForTest(repo, ctx, actor, source.ID, oldMove.ID, store.UpdateRecordInput{Revision: oldMove.Revision, Status: &backlog})
	must(t, err)
	_, err = updateRecordForTest(repo, ctx, actor, source.ID, after.ID, store.UpdateRecordInput{Revision: after.Revision, Status: &backlog})
	requireStatus(t, err, http.StatusConflict)

	custom, err := definitionServiceForTest(repo).CreateTemplate(ctx, definitionActorForTest(actor), store.CreateTemplateInput{ProjectID: source.ID, Name: "研发定制模板"})
	must(t, err)
	clone, err := definitionServiceForTest(repo).CreateProject(ctx, definitionActorForTest(actor), store.CreateProjectInput{Name: "研发复用项目", SpaceID: source.SpaceID, TemplateID: custom.ID})
	must(t, err)
	workspace, err := readWorkItemWorkspace(repo, ctx, actor, clone.ID)
	must(t, err)
	if len(workspace.Records) != 0 || len(workspace.Members) != 1 {
		t.Fatalf("template unexpectedly copied business records or membership: %+v", workspace)
	}
	cloneConfig, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(actor), clone.ID)
	must(t, err)
	renamedType := cloneConfig.Types[0].ID
	_, err = editProjectDefinition(ctx, repo, actor, clone.ID, func(definition *store.ProjectDefinition) {
		for i := range definition.Types {
			if definition.Types[i].ID == renamedType {
				definition.Types[i].Name = "冲刺"
			}
		}
	})
	must(t, err)
	unchanged, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(actor), source.ID)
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
		project, err := createProjectInOwnSpace(repo, ctx, actor, store.CreateProjectInput{Name: "采购交付"})
		must(t, err)
		config, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(actor), project.ID)
		must(t, err)
		if len(config.Types) != 0 || len(config.Relations) != 0 || len(config.TaskTemplates) != 0 {
			t.Fatalf("unexpected initial business configuration: %+v", config)
		}
		config.Types = []store.Type{
			{ID: "order", Key: "order", Name: "采购单", Workflow: &store.Workflow{
				InitialStatusID: "draft",
				Statuses: []store.WorkflowStatus{
					{ID: "draft", Name: "待提交", Category: "todo"},
					{ID: "received", Name: "已收货", Category: "done"},
				},
				Transitions: []store.WorkflowTransition{{From: "draft", To: "received"}},
			}},
			{ID: "supplier", Key: "supplier", Name: "供应商", Fields: []store.Field{
				{ID: "region", Key: "region", Name: "归属区域", Kind: "text", Required: true},
			}},
		}
		config.Relations = []store.Relation{{ID: "purchase_source", Name: "供货方", ReverseName: "供货单",
			SourceTypeID: "order", TargetTypeID: "supplier"}}
		_, err = publishRuntimeTypeFixture(ctx, repo, actor, project.ID, config)
		must(t, err)
		order, err := createRecordForTest(repo, ctx, actor, project.ID, store.CreateRecordInput{TypeID: "order", Title: "办公用品"}, "")
		must(t, err)
		if order.Status != "draft" {
			t.Fatalf("purchase order used unexpected initial status %q", order.Status)
		}
		supplier, err := createRecordForTest(repo, ctx, actor, project.ID, store.CreateRecordInput{
			TypeID: "supplier", Title: "本地供应商", Values: map[string]json.RawMessage{"region": json.RawMessage(`"华东"`)},
		}, "")
		must(t, err)
		edge := store.Link{RelationID: "purchase_source", SourceID: order.ID, TargetID: supplier.ID}
		_, err = workItemServiceForTest(repo).CreateLink(ctx, workItemActorForTest(actor), project.ID, edge)
		must(t, err)
		received := "received"
		updated, err := updateRecordForTest(repo, ctx, actor, project.ID, order.ID, store.UpdateRecordInput{Revision: order.Revision, Status: &received})
		must(t, err)
		workspace, err := readWorkItemWorkspace(repo, ctx, actor, project.ID)
		must(t, err)
		if updated.Status != received || len(workspace.Links) != 1 || workspace.Links[0] != edge || len(workspace.Types) != 2 {
			t.Fatalf("configured status or relationship was not projected: record=%+v links=%+v", updated, workspace.Links)
		}
		template, err := definitionServiceForTest(repo).CreateTemplate(ctx, definitionActorForTest(actor), store.CreateTemplateInput{ProjectID: project.ID, Name: "采购交付模板"})
		must(t, err)
		copiedProject, err := definitionServiceForTest(repo).CreateProject(ctx, definitionActorForTest(actor), store.CreateProjectInput{Name: "采购交付二期", SpaceID: project.SpaceID, TemplateID: template.ID})
		must(t, err)
		copied, err := readWorkItemWorkspace(repo, ctx, actor, copiedProject.ID)
		must(t, err)
		if len(copied.Types) != 2 || len(copied.Relations) != 1 || len(copied.Records) != 0 || len(copied.Links) != 0 {
			t.Fatalf("template copied unexpected content: %+v", copied)
		}
	})
}
