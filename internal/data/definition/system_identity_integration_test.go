package definition_test

import (
	"errors"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/planningfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestSystemIdentityUUIDv7OnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	actor := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}

	assertUUIDv7 := func(t *testing.T, id string) {
		t.Helper()
		parsed, err := uuid.Parse(id)
		if err != nil || parsed.Version() != 7 || parsed.Variant() != uuid.RFC4122 || parsed.String() != id {
			t.Fatalf("expected a canonical UUIDv7, got %q", id)
		}
	}
	t.Run("fresh demo identities and business code", func(t *testing.T) {
		demo, err := repo.WorkItems.Workspace(ctx, workItemActor(actor), schema.DemoProjectID)
		must(t, err)
		demoRecords, err := repo.ProjectRecords(ctx, workItemActor(actor), schema.DemoProjectID)
		must(t, err)
		assertUUIDv7(t, demo.Project.ID)
		var shotCode string
		for _, item := range demoRecords {
			assertUUIDv7(t, item.ID)
			if item.Title == "山路相遇" {
				shotCode = string(item.Values["shot_code"])
			}
		}
		if shotCode != `"SH010"` {
			t.Fatalf("expected the demo shot to retain its business code, got %q", shotCode)
		}
	})
	t.Run("persisted project and ordinary work item", func(t *testing.T) {
		projectInput := configmodel.CreateProjectInput{
			Name:           "系统标识验收",
			TemplateID:     "software",
			IdempotencyKey: "system-identity-project",
		}
		project, err := createDefinitionProject(ctx, repo, actor, projectInput)
		must(t, err)
		assertUUIDv7(t, project.ID)
		replayedProject, err := createDefinitionProject(ctx, repo, actor, projectInput)
		must(t, err)
		if replayedProject.ID != project.ID {
			t.Fatalf("project replay changed the ID to %q", replayedProject.ID)
		}
		workspace, err := repo.WorkItems.Workspace(ctx, workItemActor(actor), project.ID)
		must(t, err)
		if workspace.Project.ID != project.ID {
			t.Fatalf("workspace returned a different project identity: %q", workspace.Project.ID)
		}

		itemInput := workitemmodel.CreateWorkItemInput{TypeID: "requirement", Title: "工作项标识验收"}
		item, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(actor), project.ID, itemInput, "system-identity-item")
		must(t, err)
		assertUUIDv7(t, item.ID)
		replayedItem, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(actor), project.ID, itemInput, "system-identity-item")
		must(t, err)
		if replayedItem.ID != item.ID {
			t.Fatalf("work item replay changed the ID to %q", replayedItem.ID)
		}
		stored, err := repo.WorkItems.Record(ctx, workItemActor(actor), project.ID, item.ID)
		must(t, err)
		if stored.ID != item.ID || stored.Title != itemInput.Title {
			t.Fatalf("work item could not be read by its assigned ID: %+v", stored)
		}

		applied, err := repo.Planning.ApplyTaskTemplate(ctx, planningActor(actor), project.ID, item.ID, "requirement_delivery", planningfixture.ApplyTaskTemplateInput{})
		must(t, err)
		if len(applied.Items) != 2 {
			t.Fatalf("expected two generated subtasks, got %d", len(applied.Items))
		}
		for _, task := range applied.Items {
			assertUUIDv7(t, task.ID)
			stored, err = repo.WorkItems.Record(ctx, workItemActor(actor), project.ID, task.ID)
			must(t, err)
			if stored.ID != task.ID || stored.OwnerID != item.ID {
				t.Fatalf("generated subtask lost its persisted identity or owner: %+v", stored)
			}
		}
	})
	t.Run("template sample records and references", func(t *testing.T) {
		project, err := createDefinitionProject(ctx, repo, actor, configmodel.CreateProjectInput{
			Name:              "样例标识验收",
			TemplateID:        "content",
			IncludeSampleData: true,
		})
		must(t, err)
		assertUUIDv7(t, project.ID)
		items, err := repo.ProjectRecords(ctx, workItemActor(actor), project.ID)
		must(t, err)
		records := make(map[string]struct{}, len(items))
		for _, item := range items {
			assertUUIDv7(t, item.ID)
			records[item.ID] = struct{}{}
		}
		owned := 0
		for _, item := range items {
			detail, err := repo.WorkItems.Record(ctx, workItemActor(actor), project.ID, item.ID)
			must(t, err)
			if detail.OwnerID == "" {
				continue
			}
			owned++
			if _, exists := records[detail.OwnerID]; !exists {
				t.Fatalf("sample work item %q has missing owner %q", item.ID, detail.OwnerID)
			}
		}
		links, err := repo.ProjectLinks(ctx, workItemActor(actor), project.ID, items)
		must(t, err)
		if owned == 0 || len(links) == 0 {
			t.Fatal("expected sample subtask ownership and links")
		}
		for _, link := range links {
			_, sourceExists := records[link.SourceID]
			_, targetExists := records[link.TargetID]
			if !sourceExists || !targetExists {
				t.Fatalf("sample link does not use persisted work item IDs: %+v", link)
			}
		}
	})
	t.Run("native work item ID rejects non UUIDv7", func(t *testing.T) {
		for _, fixture := range []struct {
			id         string
			code       string
			constraint string
		}{
			{id: "asset-alan", code: "22P02"},
			{id: uuid.NewString(), code: "23514", constraint: "records_id_uuid_version"},
		} {
			_, err := db.ExecContext(ctx, `INSERT INTO records (tenant_id, project_id, id, type_id, title, config_revision, flow_key)
				SELECT tenant_id, project_id, $3::text::uuid, type_id, '无效标识', config_revision, flow_key FROM records
				WHERE (tenant_id,project_id)=($1,$2) LIMIT 1`, actor.TenantID, schema.DemoProjectID, fixture.id)
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != fixture.code || pgErr.ConstraintName != fixture.constraint {
				t.Fatalf("expected native work item ID %q to be rejected with %s %s, got %v", fixture.id, fixture.code, fixture.constraint, err)
			}
			_, err = repo.WorkItems.Record(ctx, workItemActor(actor), schema.DemoProjectID, fixture.id)
			requireDomainError(t, err, http.StatusNotFound, "record_not_found")
		}
	})
}
