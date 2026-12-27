package workitem

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	platformschema "github.com/AsterLabsHQ/aster-server/internal/data/schema"
	definitiontx "github.com/AsterLabsHQ/aster-server/internal/data/tx/definition"
)

type noopSprintAutomationDates struct{}

func (noopSprintAutomationDates) InsertRecordDatesTx(context.Context, *sql.Tx, string, string, ...string) error {
	return nil
}

func (noopSprintAutomationDates) RefreshRecordDatesTx(context.Context, *sql.Tx, string, string, ...string) error {
	return nil
}

func (noopSprintAutomationDates) RefreshPlanNodeDatesTx(context.Context, *sql.Tx, string, string, string, int64) error {
	return nil
}

type noopSprintNodeStarts struct{}

func (noopSprintNodeStarts) EnqueueDependentNodeStartsTx(context.Context, *sql.Tx, string, string, string, string) error {
	return nil
}

func openSprintWhiteboxTestDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv("ONES_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set ONES_TEST_DATABASE_URL to enable Sprint PostgreSQL integration tests")
	}
	ctx := t.Context()
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	admin := stdlib.OpenDB(*cfg.Copy())
	t.Cleanup(func() { _ = admin.Close() })

	id, err := platformid.NewString()
	if err != nil {
		t.Fatal(err)
	}
	schema := pgx.Identifier{"ones_sprint_" + strings.ReplaceAll(id, "-", "")}.Sanitize()
	if _, err := admin.ExecContext(ctx, `CREATE SCHEMA `+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if _, err := admin.ExecContext(cleanCtx, `DROP SCHEMA `+schema+` CASCADE`); err != nil {
			t.Errorf("drop isolated sprint schema: %v", err)
		}
	})

	if cfg.RuntimeParams == nil {
		cfg.RuntimeParams = make(map[string]string)
	}
	cfg.RuntimeParams["search_path"] = schema + ",extensions,public"
	db := stdlib.OpenDB(*cfg)
	t.Cleanup(func() { _ = db.Close() })

	if err := platformschema.Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	return db
}

func TestMoveSprintItemsCandidateLimitAndTooLargeOnPostgres(t *testing.T) {
	db := openSprintWhiteboxTestDB(t)
	ctx := t.Context()

	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}

	const tenantID, spaceID, projectID = "tenant-sp", "space-sp", "proj-sp"
	exec(`INSERT INTO tenants (id, name, slug) VALUES ($1, 'Sprint Tenant', $1)`, tenantID)
	userID, err := platformid.NewString()
	if err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO users (id, name) VALUES ($1, 'admin-sp')`, userID)
	exec(`INSERT INTO tenant_members (tenant_id, id, user_id, name) VALUES ($1, 'admin-sp', $2, 'admin-sp')`, tenantID, userID)
	subject, err := authz.NewMemberSubject(tenantID, "admin-sp")
	if err != nil {
		t.Fatal(err)
	}
	admin := workitembiz.Actor{Subject: subject, RequestID: "sprint-whitebox"}

	one := 1
	iterFlow := configmodel.ProjectWorkflow{
		ID: "iter-flow", Key: "iter-flow", Name: "迭代流程", InitialStatusID: "planned",
		Statuses: []configmodel.WorkflowStatus{
			{ID: "planned", Name: "未开始", Category: "todo"},
			{ID: "active", Name: "进行中", Category: "in_progress"},
			{ID: "done", Name: "已完成", Category: "done"},
		},
		Transitions: []configmodel.ProjectWorkflowTransition{
			{From: "planned", To: "active"},
			{From: "active", To: "done"},
			{From: "done", To: "active"},
			{From: "active", To: "planned"},
		},
	}
	itemFlow := configmodel.ProjectWorkflow{
		ID: "item-flow", Key: "item-flow", Name: "需求流程", InitialStatusID: "todo",
		Statuses: []configmodel.WorkflowStatus{
			{ID: "todo", Name: "待处理", Category: "todo"},
			{ID: "done", Name: "已完成", Category: "done"},
		},
		Transitions: []configmodel.ProjectWorkflowTransition{{From: "todo", To: "done"}},
	}
	def := configmodel.ProjectDefinition{
		Revision: 1,
		Types: []configmodel.ProjectWorkItemType{
			{
				ID: "iteration", Key: "iteration", Name: "迭代",
				WorkflowIDs: []string{"iter-flow"}, DefaultWorkflowID: "iter-flow",
				Sprint: &configmodel.SprintSettings{ItemRelationIDs: []string{"iteration_requirement"}},
			},
			{
				ID: "requirement", Key: "requirement", Name: "需求",
				WorkflowIDs: []string{"item-flow"}, DefaultWorkflowID: "item-flow",
			},
		},
		Workflows: []configmodel.ProjectWorkflow{iterFlow, itemFlow},
		Relations: []configmodel.Relation{{
			ID: "iteration_requirement", Name: "迭代需求", ReverseName: "所属迭代",
			SourceTypeID: "iteration", TargetTypeID: "requirement", TargetMax: &one,
		}},
	}
	defJSON, err := json.Marshal(def)
	if err != nil {
		t.Fatal(err)
	}
	iterFlowJSON, err := json.Marshal(iterFlow)
	if err != nil {
		t.Fatal(err)
	}
	itemFlowJSON, err := json.Marshal(itemFlow)
	if err != nil {
		t.Fatal(err)
	}

	exec(`INSERT INTO spaces (tenant_id, id, name) VALUES ($1, $2, 'Sprint Space')`, tenantID, spaceID)
	exec(`INSERT INTO projects (tenant_id, id, name, space_id) VALUES ($1, $2, 'Sprint Project', $3)`, tenantID, projectID, spaceID)
	exec(`INSERT INTO project_config_revisions (tenant_id, project_id, revision, snapshot, definition) VALUES ($1, $2, 1, '{}'::jsonb, $3::jsonb)`, tenantID, projectID, string(defJSON))
	exec(`UPDATE projects SET current_config_revision = 1 WHERE tenant_id = $1 AND id = $2`, tenantID, projectID)
	exec(`INSERT INTO project_members (tenant_id, project_id, member_id, role) VALUES ($1, $2, 'admin-sp', 'admin')`, tenantID, projectID)
	exec(`INSERT INTO entity_types (tenant_id, project_id, id, key, name, workflow) VALUES ($1, $2, 'iteration', 'iteration', '迭代', $3::jsonb), ($1, $2, 'requirement', 'requirement', '需求', $4::jsonb)`,
		tenantID, projectID, string(iterFlowJSON), string(itemFlowJSON))
	exec(`INSERT INTO project_record_flows (tenant_id, project_id, config_revision, type_id, flow_key, snapshot) VALUES ($1, $2, 1, 'iteration', 'iter-flow', $3::jsonb), ($1, $2, 1, 'requirement', 'item-flow', $4::jsonb)`,
		tenantID, projectID, string(iterFlowJSON), string(itemFlowJSON))
	exec(`INSERT INTO relation_defs (tenant_id, project_id, id, name, reverse_name, source_type_id, target_type_id, target_max) VALUES ($1, $2, 'iteration_requirement', '迭代需求', '所属迭代', 'iteration', 'requirement', 1)`,
		tenantID, projectID)

	svc := NewService(platformdb.NewTxManager(db), RecordWriteCollaborators{
		AutomationDates: noopSprintAutomationDates{},
		NodeStarts:      noopSprintNodeStarts{},
	}, WithRecordCreation(workitembiz.NewCreationUsecase()),
		WithRecordFlowWriter(definitiontx.ProjectRecordFlowWriterFunc(func(context.Context, *sql.Tx, string, string, int64, string, string, []byte) error {
			return nil
		})))

	// 1. Test candidate batch limit + remaining using a lowered limit of 2 instead of creating 201 items.
	sprint1, err := svc.CreateWorkItem(ctx, admin, projectID, workitembiz.CreateWorkItemInput{
		TypeID: "iteration", Title: "Sprint 1", WorkflowID: "iter-flow",
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	sprint2, err := svc.CreateWorkItem(ctx, admin, projectID, workitembiz.CreateWorkItemInput{
		TypeID: "iteration", Title: "Sprint 2", WorkflowID: "iter-flow",
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	var itemIDs []string
	for i := range 5 {
		item, err := svc.CreateWorkItem(ctx, admin, projectID, workitembiz.CreateWorkItemInput{
			TypeID: "requirement", Title: fmt.Sprintf("Req %d", i), WorkflowID: "item-flow",
		}, "")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := svc.CreateLink(ctx, admin, projectID, workitembiz.CreateLinkInput{
			RelationID: "iteration_requirement", SourceID: sprint1.ID, TargetID: item.ID,
		}); err != nil {
			t.Fatal(err)
		}
		itemIDs = append(itemIDs, item.ID)
	}
	slices.Sort(itemIDs)

	loadedSprint1, err := svc.Record(ctx, admin, projectID, sprint1.ID)
	if err != nil {
		t.Fatal(err)
	}
	step1, err := svc.moveSprintItemsWithLimit(ctx, admin, projectID, sprint1.ID, workitembiz.MoveSprintItemsInput{
		Revision: loadedSprint1.WorkItemRevision, TargetSprintID: sprint2.ID,
	}, 2)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(step1.Moved, itemIDs[:2]) || step1.Remaining != 3 || step1.Revision == loadedSprint1.WorkItemRevision {
		t.Fatalf("unexpected first partial move: %+v want moved=%v remaining=3", step1, itemIDs[:2])
	}
	step2, err := svc.moveSprintItemsWithLimit(ctx, admin, projectID, sprint1.ID, workitembiz.MoveSprintItemsInput{
		Revision: step1.Revision, TargetSprintID: sprint2.ID,
	}, 2)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(step2.Moved, itemIDs[2:4]) || step2.Remaining != 1 {
		t.Fatalf("unexpected second partial move: %+v want moved=%v remaining=1", step2, itemIDs[2:4])
	}
	step3, err := svc.moveSprintItemsWithLimit(ctx, admin, projectID, sprint1.ID, workitembiz.MoveSprintItemsInput{
		Revision: step2.Revision, TargetSprintID: sprint2.ID,
	}, 2)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(step3.Moved, itemIDs[4:]) || step3.Remaining != 0 {
		t.Fatalf("unexpected final partial move: %+v want moved=%v remaining=0", step3, itemIDs[4:])
	}
	// Repeating after all items moved is harmless.
	step4, err := svc.moveSprintItemsWithLimit(ctx, admin, projectID, sprint1.ID, workitembiz.MoveSprintItemsInput{
		Revision: step3.Revision, TargetSprintID: sprint2.ID,
	}, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(step4.Moved) != 0 || step4.Remaining != 0 || len(step4.Skipped) != 0 {
		t.Fatalf("repeat move should be no-op, got %+v", step4)
	}

	// 2. Test 409 sprint_too_large when starting a sprint with 1001 linked items.
	hugeSprint, err := svc.CreateWorkItem(ctx, admin, projectID, workitembiz.CreateWorkItemInput{
		TypeID: "iteration", Title: "Huge Sprint", WorkflowID: "iter-flow",
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	bulkIDs := make([]string, workitemmodel.MaxSprintScopeItems+1)
	for i := range bulkIDs {
		id, err := platformid.NewString()
		if err != nil {
			t.Fatal(err)
		}
		bulkIDs[i] = id
	}
	exec(`INSERT INTO records (tenant_id, project_id, id, type_id, title, status, config_revision, flow_key, created_by_member_id)
		SELECT $1, $2, id, 'requirement', 'Bulk Item', 'todo', 1, 'item-flow', 'admin-sp'
		FROM unnest($3::uuid[]) AS id`, tenantID, projectID, bulkIDs)
	exec(`INSERT INTO record_links (tenant_id, project_id, relation_id, source_type_id, target_type_id, source_id, target_id, hierarchy)
		SELECT $1, $2, 'iteration_requirement', 'iteration', 'requirement', $3::uuid, id, false
		FROM unnest($4::uuid[]) AS id`, tenantID, projectID, hugeSprint.ID, bulkIDs)

	hugeLoaded, err := svc.Record(ctx, admin, projectID, hugeSprint.ID)
	if err != nil {
		t.Fatal(err)
	}
	activeStatus := "active"
	_, err = svc.UpdateWorkItem(ctx, admin, projectID, hugeSprint.ID, workitembiz.UpdateWorkItemInput{
		Revision: hugeLoaded.WorkItemRevision,
		Status:   &activeStatus,
	})
	var domainErr *errs.Error
	if !errors.As(err, &domainErr) || domainErr.Status != http.StatusConflict || domainErr.Code != "sprint_too_large" {
		t.Fatalf("expected 409 sprint_too_large starting 1001-item sprint, got %v", err)
	}
	var scopeRows int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM sprint_scope_entries WHERE tenant_id = $1 AND project_id = $2 AND sprint_id = $3::uuid`,
		tenantID, projectID, hugeSprint.ID).Scan(&scopeRows); err != nil {
		t.Fatal(err)
	}
	if scopeRows != 0 {
		t.Fatalf("expected 0 scope rows after refused start, got %d", scopeRows)
	}

	t.Run("rejected move restores the source link", func(t *testing.T) {
		// A second membership forces the capacity check to fail after unlinking.
		if _, err := db.ExecContext(ctx, `INSERT INTO record_links (tenant_id, project_id, relation_id, source_type_id, target_type_id, source_id, target_id)
			VALUES ($1, $2, 'iteration_requirement', 'iteration', 'requirement', $3, $4)`,
			tenantID, projectID, hugeSprint.ID, itemIDs[0]); err != nil {
			t.Fatal(err)
		}
		source, err := svc.Record(ctx, admin, projectID, sprint2.ID)
		if err != nil {
			t.Fatal(err)
		}
		ids := itemIDs[:2]
		result, err := svc.MoveSprintItems(ctx, admin, projectID, source.ID, workitembiz.MoveSprintItemsInput{
			Revision: source.WorkItemRevision, TargetSprintID: sprint1.ID, RecordIDs: &ids,
		})
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(result.Moved, ids[1:]) || len(result.Skipped) != 1 ||
			result.Skipped[0].ID != ids[0] || result.Skipped[0].Code != "relation_limit" {
			t.Fatalf("unexpected partial move: %+v", result)
		}
		var count int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM record_links
			WHERE tenant_id=$1 AND project_id=$2 AND source_id=$3 AND target_id=$4`,
			tenantID, projectID, source.ID, ids[0]).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != 1 {
			t.Fatalf("source links after rejected move = %d, want 1", count)
		}
	})
}
