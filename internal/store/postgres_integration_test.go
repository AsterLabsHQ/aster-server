package store_test

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"

	"ones.local/backend/internal/store"
)

// testSchemaIdentifier returns a quoted schema name that stays unique across
// concurrent test processes sharing one database.
func testSchemaIdentifier(prefix string) string {
	return pgx.Identifier{prefix + strings.ReplaceAll(uuid.NewString(), "-", "")}.Sanitize()
}

func openProjectModelTestDB(t *testing.T, ctx context.Context) *sql.DB {
	t.Helper()
	return openProjectModelTestDBWithTracer(t, ctx, nil)
}

func openProjectModelTestDBWithTracer(t *testing.T, ctx context.Context, tracer pgx.QueryTracer) *sql.DB {
	t.Helper()
	dsn := os.Getenv("ONES_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set ONES_TEST_DATABASE_URL to enable the PostgreSQL integration test")
	}
	cfg, err := pgx.ParseConfig(dsn)
	must(t, err)
	admin := stdlib.OpenDB(*cfg)
	t.Cleanup(func() { must(t, admin.Close()) })
	schema := testSchemaIdentifier("ones_test_")
	_, err = admin.ExecContext(ctx, "CREATE SCHEMA "+schema)
	must(t, err)
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 30*time.Second)
		defer stop()
		if _, err := admin.ExecContext(cleanup, "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Error(err)
		}
	})
	cfg.RuntimeParams["search_path"] = schema
	cfg.Tracer = tracer
	db := stdlib.OpenDB(*cfg)
	t.Cleanup(func() { must(t, db.Close()) })

	for range 2 {
		must(t, store.Migrate(ctx, db))
		must(t, store.SeedDemo(ctx, db))
	}
	return db
}

func TestProjectModelOnPostgres(t *testing.T) {
	// The shared context covers schema setup and all serial model scenarios.
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	projectID := store.DemoProjectID
	actor := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID, RequestID: "integration"}
	workspace, err := repo.Workspace(ctx, actor, projectID)
	must(t, err)
	typeIDs := map[string]string{}
	for _, kind := range workspace.Types {
		typeIDs[kind.Key] = kind.ID
	}
	if len(typeIDs) < 3 || len(workspace.Links) < 3 {
		t.Fatalf("incomplete seeded model: types=%v links=%v", typeIDs, workspace.Links)
	}
	taskType, shotType := typeIDs["task"], typeIDs["shot"]
	recordIDs := map[string]string{}
	for _, record := range workspace.Records {
		recordIDs[record.Title] = record.ID
	}
	alanID, lampID := recordIDs["阿岚"], recordIDs["油灯"]
	firstShotID, secondShotID := recordIDs["山路相遇"], recordIDs["灯下告别"]
	if taskType == "" || shotType == "" || alanID == "" || lampID == "" || firstShotID == "" || secondShotID == "" {
		t.Fatalf("missing sample work item types or records: types=%v records=%v", typeIDs, recordIDs)
	}

	_, err = repo.Workspace(ctx, store.Principal{TenantID: "another-tenant", MemberID: actor.MemberID}, projectID)
	requireStatus(t, err, http.StatusNotFound)

	events := func() int {
		t.Helper()
		var count int
		must(t, db.QueryRowContext(ctx, "SELECT count(*) FROM event_outbox WHERE project_id = $1", projectID).Scan(&count))
		return count
	}
	before := events()
	taskInput := store.CreateRecordInput{TypeID: taskType, Title: "材质检查", OwnerID: alanID, AssigneeIDs: []string{"zhou", "chen"}}
	task, err := repo.CreateRecord(ctx, actor, projectID, taskInput, "task-create")
	must(t, err)
	again, err := repo.CreateRecord(ctx, actor, projectID, taskInput, "task-create")
	must(t, err)
	if task.ID != again.ID || len(task.AssigneeIDs) != 2 || task.OwnerID != alanID || events() != before+1 {
		t.Fatalf("unexpected idempotency or task result: %v %v", task, again)
	}
	failedTask := taskInput
	failedTask.Title = "错误指派"
	failedTask.AssigneeIDs = []string{"missing-member"}
	if _, err := repo.CreateRecord(ctx, actor, projectID, failedTask, ""); err == nil || events() != before+1 {
		t.Fatalf("invalid assignment did not roll back: %v", err)
	}
	var failedRows int
	must(t, db.QueryRowContext(ctx, "SELECT count(*) FROM records WHERE title = $1", failedTask.Title).Scan(&failedRows))
	if failedRows != 0 {
		t.Fatal("invalid assignment left a record after rollback")
	}
	status := "in_progress"
	update := store.UpdateRecordInput{Revision: task.Revision, Status: &status, AssigneeIDs: []string{"lin"}}
	updated, err := repo.UpdateRecord(ctx, actor, projectID, task.ID, update)
	must(t, err)
	_, err = repo.UpdateRecord(ctx, actor, projectID, task.ID, update)
	requireStatus(t, err, http.StatusConflict)
	if updated.Status != status || len(updated.AssigneeIDs) != 1 || updated.AssigneeIDs[0] != "lin" {
		t.Fatalf("wrong task after update: %v", updated)
	}

	_, err = repo.CreateLink(ctx, actor, projectID, store.Link{RelationID: "cast", SourceID: firstShotID, TargetID: lampID})
	var invalidCategory *store.Error
	if !errors.As(err, &invalidCategory) || invalidCategory.Code != "invalid_link_category" {
		t.Fatalf("expected prop to be rejected as a cast member: %v", err)
	}
	newShot, err := repo.CreateRecord(ctx, actor, projectID, store.CreateRecordInput{TypeID: shotType, Title: "SH030"}, "")
	must(t, err)
	results := make(chan error, 2)
	for _, target := range []string{firstShotID, secondShotID} {
		go func() {
			_, err := repo.CreateLink(ctx, actor, projectID, store.Link{
				RelationID: "shot_reference", SourceID: newShot.ID, TargetID: target,
			})
			results <- err
		}()
	}
	succeeded := 0
	for range 2 {
		if err := <-results; err == nil {
			succeeded++
		} else {
			requireStatus(t, err, http.StatusConflict)
		}
	}
	if succeeded != 1 {
		t.Fatalf("expected one successful link, got %d", succeeded)
	}

	var matched, audits int
	must(t, db.QueryRowContext(ctx, "SELECT count(*) FROM audit_events WHERE project_id = $1", projectID).Scan(&audits))
	must(t, db.QueryRowContext(ctx, `
		SELECT count(*) FROM event_outbox e JOIN audit_events a ON a.id = e.event_id
		WHERE e.project_id = $1 AND e.event_type = a.event_type AND e.schema_version = 1
	`, projectID).Scan(&matched))
	if matched != events() || matched != audits {
		t.Fatalf("audit/outbox mismatch: matched=%d audits=%d outbox=%d", matched, audits, events())
	}
	var validEnvelopes int
	must(t, db.QueryRowContext(ctx, `
		SELECT count(*) FROM event_outbox
		WHERE payload->>'event_id' = event_id
		  AND payload->>'type' = event_type
		  AND payload->>'tenant_id' = tenant_id
		  AND payload->>'project_id' = project_id
		  AND (payload->>'schema_version')::integer = schema_version
		  AND payload->'resource'->>'id' IS NOT NULL
	`).Scan(&validEnvelopes))
	if validEnvelopes != matched {
		t.Fatalf("expected %d matching event envelopes, got %d", matched, validEnvelopes)
	}

	// Fail outbox insertion after the business row and audit row have been written.
	_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox ADD CONSTRAINT test_reject_create
		CHECK (event_type <> 'work_item.created') NOT VALID`)
	must(t, err)
	const rollbackTitle = "验证事件写入失败回滚"
	_, err = repo.CreateRecord(ctx, actor, projectID, store.CreateRecordInput{TypeID: shotType, Title: rollbackTitle}, "rollback")
	if err == nil {
		t.Fatal("expected outbox insertion to fail")
	}
	must(t, db.QueryRowContext(ctx, "SELECT count(*) FROM records WHERE title = $1", rollbackTitle).Scan(&failedRows))
	var auditsAfterFailure int
	must(t, db.QueryRowContext(ctx, "SELECT count(*) FROM audit_events WHERE project_id = $1", projectID).Scan(&auditsAfterFailure))
	if failedRows != 0 || auditsAfterFailure != audits || events() != matched {
		t.Fatal("outbox failure left a business record, audit record, or event")
	}
	_, err = db.ExecContext(ctx, "ALTER TABLE event_outbox DROP CONSTRAINT test_reject_create")
	must(t, err)
	t.Run("no-code software template and pinned workflow", func(t *testing.T) {
		exerciseConfigurableProjects(t, repo, actor)
	})
	t.Run("content template and relation constraint", func(t *testing.T) {
		exerciseContentTemplate(t, repo, actor)
	})
	t.Run("task template inheritance and atomic application", func(t *testing.T) {
		exerciseTaskTemplates(t, db, repo, actor)
	})
	t.Run("custom task packs apply per-type forms, assignments and workflow pins atomically", func(t *testing.T) {
		exerciseCustomTaskForms(t, db, repo, actor)
	})
	t.Run("task template defaults and runtime inputs", func(t *testing.T) {
		exerciseTaskTemplateDefaults(t, db, repo, actor)
	})
	t.Run("conditional task template selection and authorization", func(t *testing.T) {
		exerciseTaskTemplateCreateConditions(t, db, repo, actor)
	})
	t.Run("task template availability redacts protected required inputs", func(t *testing.T) {
		exerciseTaskTemplateAvailability(t, repo, actor)
	})
	t.Run("task templates inherit parent roles and select workflows", func(t *testing.T) {
		exerciseTaskTemplateRoleWorkflows(t, repo, actor)
	})
	t.Run("schedule and cross-project my work", func(t *testing.T) {
		exerciseScheduleAndMyWork(t, db, repo, actor)
	})
	t.Run("work item archive and restore", func(t *testing.T) {
		exerciseRecordArchive(t, db, repo, actor)
	})
	t.Run("archive ownership and dependencies", func(t *testing.T) {
		exerciseArchivedDependencies(t, repo, actor)
	})
	t.Run("project membership and roles", func(t *testing.T) {
		exerciseProjectMembership(t, db, repo, actor)
	})
	t.Run("tenant directory deactivation preserves history and enforces active administrators", func(t *testing.T) {
		otherAdmin := otherTenantAdmin(t, db)
		exerciseTenantDirectory(t, repo, actor, otherAdmin)
	})
	t.Run("private and shared saved views", func(t *testing.T) {
		exerciseSavedViews(t, db, repo, actor)
	})
	t.Run("configurable modules and template compatibility", func(t *testing.T) {
		exerciseModuleTemplateCompatibility(t, repo, actor)
	})
	t.Run("module default view lifecycle", func(t *testing.T) {
		exerciseModuleDefaultViews(t, db, repo, actor)
	})
	t.Run("module group visibility is separate from record access", func(t *testing.T) {
		exerciseModuleVisibilityGroups(t, db, repo, actor)
	})
	t.Run("work item history privacy and pagination", func(t *testing.T) {
		exerciseRecordHistory(t, db, repo, actor)
	})
	t.Run("adopted work item flow, role guards and historical forms", func(t *testing.T) {
		exerciseRecordFlow(t, db, repo, actor)
	})
	t.Run("node workflow publication validates graph and bindings", func(t *testing.T) {
		exerciseNodeFlowPublication(t, repo, actor)
	})
	t.Run("node workflow routes, votes and returns stay on the pinned release", func(t *testing.T) {
		exerciseRecordNodeFlow(t, db, repo, actor)
	})
	t.Run("record actions and replays enforce record and field access", func(t *testing.T) {
		exerciseRecordActionAccess(t, repo, actor)
	})
	t.Run("work item action policy validates selectors", func(t *testing.T) {
		exerciseActionPolicyValidation(t, repo, actor)
	})
	t.Run("work item action policy follows current release and composes with authorization", func(t *testing.T) {
		exerciseWorkItemActionPolicy(t, db, repo, actor)
	})
	t.Run("tenant permission group management is scoped, revisioned and audited", func(t *testing.T) {
		exerciseTenantPermissionGroupManagement(t, db, repo, actor)
	})
	t.Run("tenant permission group actions preserve project, field and workflow restrictions", func(t *testing.T) {
		exerciseTenantPermissionGroupActions(t, db, repo, actor)
	})
	t.Run("tenant group data gates cover records fields filters and customer events", func(t *testing.T) {
		exerciseGroupDataAccess(t, repo, actor)
	})
	t.Run("project permission preview follows live grants without writes", func(t *testing.T) {
		exerciseProjectPermissionPreview(t, db, repo, actor)
	})
	t.Run("record links paginate only visible endpoints and bind cursor to scope", func(t *testing.T) {
		exerciseRecordLinkPages(t, db, repo, actor)
	})
	t.Run("application link actions audit and publish only authorized relation events", func(t *testing.T) {
		exerciseApplicationLinkEvents(t, db, repo, actor)
	})
	t.Run("link replacement compare and swap keeps single-valued cardinality", func(t *testing.T) {
		exerciseCasLinkReplacement(t, db, repo, actor)
	})
	t.Run("link replacement application replays retain current authorization", func(t *testing.T) {
		exerciseApplicationLinkReplacement(t, db, repo, actor)
	})
	t.Run("link replacement outbox failure rolls back both halves and receipt", func(t *testing.T) {
		exerciseLinkReplacementRollback(t, db, repo, actor)
	})
	t.Run("application identities and project grants remain tenant isolated", func(t *testing.T) {
		exerciseApplicationIdentity(t, db, repo, actor)
	})
	t.Run("event subscriptions enforce project scope, cursors and grant epochs", func(t *testing.T) {
		exerciseEventSubscriptions(t, db, repo, actor)
	})
	t.Run("record schema catalog and configuration events enforce publication scope", func(t *testing.T) {
		exerciseProjectRecordSchema(t, db, repo, actor)
	})
	t.Run("verified webhooks keep durable leases, retry and revocation boundaries", func(t *testing.T) {
		exerciseWebhookDelivery(t, db, repo, actor)
	})
	t.Run("customer event projections retain privacy across release and queue changes", func(t *testing.T) {
		exerciseCustomerEventPrivacy(t, db, repo, actor)
	})
	t.Run("automation execution stays atomic and authorized", func(t *testing.T) {
		exerciseAutomationWorker(t, db, repo, actor)
	})
	t.Run("automation template activation binds a project executor exactly once", func(t *testing.T) {
		exerciseProjectAutomationTemplateActivation(t, db, repo, actor)
	})
	t.Run("paged work item query applies grants and field filters", func(t *testing.T) {
		exerciseRecordQuery(t, repo, actor)
	})
	t.Run("typed field queries and current member references", func(t *testing.T) {
		exerciseTypedFieldRuntime(t, repo, actor)
	})
	t.Run("rich field legacy model preserves raw Markdown and ordered tags", func(t *testing.T) {
		exerciseLegacyRichFields(t, repo, actor)
	})
	t.Run("rich field space defaults and queries enforce history and replay access", func(t *testing.T) {
		exerciseAdoptedRichFields(t, db, repo, actor)
	})
	t.Run("attachment claims are scoped and transactional", func(t *testing.T) {
		exerciseAttachmentClaimAtomicity(t, db, repo, actor)
	})
	t.Run("attachment downloads obey work item and field access", func(t *testing.T) {
		exerciseAttachmentAccess(t, db, repo, actor)
	})
	t.Run("attachment adoption preserves required pinned form paths", func(t *testing.T) {
		exercisePinnedAttachmentCompatibility(t, repo, actor)
	})
	t.Run("member login challenges and sessions stay scoped", func(t *testing.T) {
		exerciseMemberSessions(t, db, repo, actor)
	})
	t.Run("work item visibility and field roles follow current access", func(t *testing.T) {
		exerciseRecordAccess(t, ctx, repo, actor)
	})
	t.Run("field access policies survive retirement and validate pinned routes", func(t *testing.T) {
		exerciseRecordAccessPolicyAdoption(t, repo, actor)
	})
	t.Run("publishing a fixture definition checks task creation forms", func(t *testing.T) {
		exerciseTaskCreateFormAdoption(t, ctx, repo, actor)
	})
	t.Run("automation rule configuration is scoped and revision gated", func(t *testing.T) {
		exerciseAutomationRuleConfiguration(t, db, repo, actor)
	})
	t.Run("record rollups traverse authorized paths and retain numeric and workflow semantics", func(t *testing.T) {
		exerciseRecordRollups(t, db, repo, actor)
	})
	t.Run("typed field defaults and history stay compatible", func(t *testing.T) {
		exerciseTypedFieldConfiguration(t, ctx, repo, actor)
	})
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func requireStatus(t *testing.T, err error, status int) {
	t.Helper()
	var domain *store.Error
	if !errors.As(err, &domain) || domain.Status != status {
		t.Fatalf("expected domain error with status %d, got %v", status, err)
	}
}
