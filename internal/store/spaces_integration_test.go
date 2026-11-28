package store_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"

	"ones.local/backend/internal/store"
)

func openUnmigratedSpacesTestDB(t *testing.T, ctx context.Context) *sql.DB {
	t.Helper()
	dsn := os.Getenv("ONES_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set ONES_TEST_DATABASE_URL to enable the PostgreSQL integration test")
	}
	config, err := pgx.ParseConfig(dsn)
	must(t, err)
	admin := stdlib.OpenDB(*config)
	t.Cleanup(func() { must(t, admin.Close()) })
	schema := pgx.Identifier{fmt.Sprintf("ones_spaces_test_%d", time.Now().UnixNano())}.Sanitize()
	_, err = admin.ExecContext(ctx, "CREATE SCHEMA "+schema)
	must(t, err)
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		if _, err := admin.ExecContext(cleanup, "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Error(err)
		}
	})
	config.RuntimeParams["search_path"] = schema
	db := stdlib.OpenDB(*config)
	t.Cleanup(func() { must(t, db.Close()) })
	return db
}

func TestSpacesOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	db := openUnmigratedSpacesTestDB(t, ctx)
	for range 2 {
		must(t, store.Migrate(ctx, db))
	}
	seedCurrentSpaceFixtureMembers(t, ctx, db)
	repo := store.New(db)
	owner := store.Principal{TenantID: "legacy", MemberID: "owner"}
	editor := store.Principal{TenantID: "legacy", MemberID: "editor"}
	viewer := store.Principal{TenantID: "legacy", MemberID: "viewer"}
	ungranted := store.Principal{TenantID: "legacy", MemberID: "ungranted"}
	other := store.Principal{TenantID: "other", MemberID: "owner"}
	fixture, err := repo.CreateProject(ctx, owner, store.CreateProjectInput{Name: "配置项目"})
	must(t, err)
	fixtureID := fixture.ID
	for _, member := range []struct {
		id   string
		role string
	}{{editor.MemberID, "editor"}, {viewer.MemberID, "viewer"}} {
		_, err = repo.SetSpaceMember(ctx, owner, fixtureID, member.id, "member")
		must(t, err)
		_, err = repo.SetProjectMember(ctx, owner, fixtureID, member.id, member.role)
		must(t, err)
	}
	config, err := repo.Config(ctx, owner, fixtureID)
	must(t, err)
	config.Types = []store.Type{{ID: "type", Key: "type", Name: "事项"}}
	_, err = repo.PublishConfig(ctx, owner, fixtureID, config)
	must(t, err)
	entryInput := store.CreateRecordInput{TypeID: "type", Title: "既有事项", AssigneeIDs: []string{editor.MemberID}}
	entry, err := repo.CreateRecord(ctx, owner, fixtureID, entryInput, "fixture-create")
	must(t, err)

	for _, test := range []struct {
		actor store.Principal
		role  string
	}{{owner, "admin"}, {editor, "member"}, {viewer, "member"}} {
		spaces, err := repo.Spaces(ctx, test.actor)
		must(t, err)
		if !slices.Equal(spaces, []store.Space{{ID: fixtureID, Name: fixture.Name, Role: test.role}}) {
			t.Fatalf("wrong project space for %s: %+v", test.actor.MemberID, spaces)
		}
	}
	workspace, err := repo.Workspace(ctx, editor, fixtureID)
	must(t, err)
	if workspace.Project.SpaceID != fixtureID || workspace.Role != "editor" || len(workspace.Records) != 1 || workspace.Records[0].ID != entry.ID {
		t.Fatalf("workspace lost project role or record: %+v", workspace)
	}
	myWork, err := repo.MyWork(ctx, editor, store.MyWorkQuery{})
	must(t, err)
	if len(myWork.Items) != 1 || myWork.Items[0].Project.SpaceID != fixtureID || myWork.Items[0].Record.ID != entry.ID {
		t.Fatalf("missing project space in my work: %+v", myWork)
	}
	replay, err := repo.CreateRecord(ctx, owner, fixtureID, entryInput, "fixture-create")
	must(t, err)
	if replay.ID != entry.ID || replay.Revision != entry.Revision {
		t.Fatalf("create replay changed the member idempotency response: %+v", replay)
	}
	history, err := repo.RecordHistory(ctx, owner, fixtureID, replay.ID, store.RecordPageQuery{})
	must(t, err)
	if len(history.Items) != 1 || history.Items[0].Actor != (store.RecordHistoryActor{ID: "owner", Name: "负责人"}) {
		t.Fatalf("record history did not preserve its member actor: %+v", history)
	}
	_, err = repo.SpaceMemberCandidates(ctx, viewer, fixtureID)
	requireSpaceError(t, err, http.StatusForbidden, "space_admin_required")
	members, err := repo.SpaceMembers(ctx, viewer, fixtureID)
	must(t, err)
	if len(members) != 3 || !slices.ContainsFunc(members, func(member store.SpaceMember) bool { return member.ID == "owner" && member.Role == "admin" }) {
		t.Fatalf("wrong project space members: %+v", members)
	}
	_, err = repo.SpaceMembers(ctx, ungranted, fixtureID)
	requireSpaceError(t, err, http.StatusNotFound, "space_not_found")
	_, err = repo.SpaceMembers(ctx, other, fixtureID)
	requireSpaceError(t, err, http.StatusNotFound, "space_not_found")

	space, err := repo.CreateSpace(ctx, owner, "  产品研发  ")
	must(t, err)
	if space.Name != "产品研发" || space.Role != "admin" || space.ID == "" {
		t.Fatalf("wrong created space: %+v", space)
	}
	candidates, err := repo.SpaceMemberCandidates(ctx, owner, space.ID)
	must(t, err)
	if len(candidates) != 3 || slices.ContainsFunc(candidates, func(member store.Member) bool { return member.ID == owner.MemberID || member.ID == "outside" }) {
		t.Fatalf("wrong candidate scope: %+v", candidates)
	}
	_, err = repo.SetSpaceMember(ctx, owner, space.ID, "outside", "member")
	requireSpaceError(t, err, http.StatusNotFound, "tenant_member_not_found")
	_, err = repo.SetSpaceMember(ctx, owner, space.ID, editor.MemberID, "viewer")
	requireSpaceError(t, err, http.StatusBadRequest, "invalid_space_role")
	_, err = repo.SetSpaceMember(ctx, owner, space.ID, editor.MemberID, "member")
	must(t, err)
	_, err = repo.SetSpaceMember(ctx, editor, space.ID, viewer.MemberID, "admin")
	requireSpaceError(t, err, http.StatusForbidden, "space_admin_required")
	_, err = repo.CreateProject(ctx, editor, store.CreateProjectInput{Name: "成员无建项权限", SpaceID: space.ID})
	requireSpaceError(t, err, http.StatusForbidden, "space_admin_required")
	_, err = repo.CreateProject(ctx, other, store.CreateProjectInput{Name: "跨租户禁止", SpaceID: space.ID})
	requireSpaceError(t, err, http.StatusNotFound, "space_not_found")
	_, err = db.ExecContext(ctx, `INSERT INTO projects (tenant_id, id, name, space_id) VALUES ('other', 'cross-space', '非法跨租户归属', $1)`, space.ID)
	var fk *pgconn.PgError
	if !errors.As(err, &fk) || fk.Code != "23503" || fk.ConstraintName != "projects_space_fk" {
		t.Fatalf("database did not enforce space tenancy reference: %v", err)
	}

	project, err := repo.CreateProject(ctx, owner, store.CreateProjectInput{Name: "显式归属项目", SpaceID: space.ID})
	must(t, err)
	if project.SpaceID != space.ID || project.ID == space.ID {
		t.Fatalf("wrong explicit project ownership: %+v", project)
	}
	_, err = repo.Workspace(ctx, editor, project.ID)
	requireStatus(t, err, http.StatusNotFound)
	must(t, repo.RemoveSpaceMember(ctx, owner, fixtureID, editor.MemberID))
	_, err = repo.SpaceMembers(ctx, editor, fixtureID)
	requireSpaceError(t, err, http.StatusNotFound, "space_not_found")
	workspace, err = repo.Workspace(ctx, editor, fixtureID)
	must(t, err)
	if workspace.Role != "editor" || workspace.Project.SpaceID != fixtureID {
		t.Fatalf("space membership removal changed independent project access: %+v", workspace)
	}
	_, err = repo.SetSpaceMember(ctx, owner, space.ID, owner.MemberID, "member")
	requireSpaceError(t, err, http.StatusConflict, "last_space_admin")
	requireSpaceError(t, repo.RemoveSpaceMember(ctx, owner, space.ID, owner.MemberID), http.StatusConflict, "last_space_admin")

	compat, err := repo.CreateProject(ctx, owner, store.CreateProjectInput{Name: "旧客户端兼容项目"})
	must(t, err)
	if compat.SpaceID != compat.ID {
		t.Fatalf("compatibility project did not provision a same-ID space: %+v", compat)
	}
	compatMembers, err := repo.SpaceMembers(ctx, owner, compat.SpaceID)
	must(t, err)
	if len(compatMembers) != 1 || compatMembers[0].ID != owner.MemberID || compatMembers[0].Role != "admin" {
		t.Fatalf("wrong compatibility space grant: %+v", compatMembers)
	}
	var eventSpace string
	must(t, db.QueryRowContext(ctx, `SELECT payload->'data'->>'spaceId' FROM event_outbox
		WHERE tenant_id = $1 AND project_id = $2 AND event_type = 'project.created'`, owner.TenantID, project.ID).Scan(&eventSpace))
	if eventSpace != space.ID {
		t.Fatalf("wrong project creation event ownership: %q", eventSpace)
	}
	_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox ADD CONSTRAINT reject_space_test_event CHECK (event_type <> 'project.created') NOT VALID`)
	must(t, err)
	_, createErr := repo.CreateProject(ctx, owner, store.CreateProjectInput{Name: "失败时应回滚"})
	_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox DROP CONSTRAINT reject_space_test_event`)
	must(t, err)
	if createErr == nil {
		t.Fatal("forced project creation failure did not abort")
	}
	var orphanCount int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM spaces WHERE tenant_id = $1 AND name = '失败时应回滚'`, owner.TenantID).Scan(&orphanCount))
	if orphanCount != 0 {
		t.Fatalf("project rollback left %d compatibility spaces", orphanCount)
	}
	projects, err := repo.Projects(ctx, owner)
	must(t, err)
	if len(projects) != 3 || !slices.Contains(projects, project) || !slices.Contains(projects, compat) {
		t.Fatalf("project list lost creation scopes: %+v", projects)
	}

	_, err = repo.SetSpaceMember(ctx, owner, space.ID, editor.MemberID, "admin")
	must(t, err)
	promoted, err := repo.CreateProject(ctx, editor, store.CreateProjectInput{Name: "空间管理员建项", SpaceID: space.ID})
	must(t, err)
	if promoted.SpaceID != space.ID {
		t.Fatalf("new space admin could not create owned project: %+v", promoted)
	}
	demotions := make(chan error, 2)
	for _, actor := range []store.Principal{owner, editor} {
		go func() {
			_, err := repo.SetSpaceMember(ctx, actor, space.ID, actor.MemberID, "member")
			demotions <- err
		}()
	}
	firstErr, secondErr := <-demotions, <-demotions
	if firstErr == nil {
		requireSpaceError(t, secondErr, http.StatusConflict, "last_space_admin")
	} else {
		must(t, secondErr)
		requireSpaceError(t, firstErr, http.StatusConflict, "last_space_admin")
	}
	t.Run("adopt published space releases", func(t *testing.T) {
		exerciseProjectSpaceRelease(t, db, repo, owner, editor, fixtureID)
	})
	t.Run("copy a published space configuration", func(t *testing.T) {
		exerciseCopySpaceFromRelease(t, db, repo, owner, editor, viewer, ungranted, other)
	})
	t.Run("rebind fields written after record creation", func(t *testing.T) {
		exerciseReintroducedField(t, repo, owner)
	})
	t.Run("space project templates pin releases and scopes", func(t *testing.T) {
		exerciseSpaceProjectTemplates(t, db, repo, owner, editor, viewer, ungranted, other)
	})
	t.Run("project template drafts releases and instantiation preserve scope", func(t *testing.T) {
		exerciseProjectTemplateLifecycle(t, db, repo, owner, editor, viewer, ungranted, other)
	})
	t.Run("space authored template publishes before any project and pins two versions", func(t *testing.T) {
		exerciseSpaceAuthoredProjectTemplate(t, db, repo, owner, editor, other)
	})
	t.Run("independent project template definitions", func(t *testing.T) {
		exerciseIndependentTemplateDefinitions(t, db, repo, owner, editor, other)
	})
	t.Run("template simulation replays drafts without writes", func(t *testing.T) {
		exerciseProjectTemplateSimulation(t, db, repo, owner, editor, other)
	})
	t.Run("automation templates carry configuration through selected project upgrades", func(t *testing.T) {
		exerciseAutomationTemplateLifecycle(t, repo, owner)
	})
	t.Run("copy a published project template to a new space", func(t *testing.T) {
		exerciseTemplateSpaceCopy(t, db, repo, owner, editor, viewer, other)
	})
	t.Run("import selected template definitions into an existing space", func(t *testing.T) {
		exerciseSpaceTemplateImport(t, db, repo, owner, editor, viewer, other)
	})
	t.Run("three way upgrade of selected project template sections", func(t *testing.T) {
		exerciseProjectTemplateUpgrade(t, db, repo, owner, editor, other)
	})
	t.Run("follow published template configuration between spaces", func(t *testing.T) {
		exerciseSpaceTemplateSync(t, db, repo, owner, editor, viewer, other)
	})
	t.Run("migrate mixed workflow records as an atomic batch", func(t *testing.T) {
		exerciseRecordWorkflowMigrationBatch(t, db, repo, owner, editor)
	})
	t.Run("project creation idempotency", func(t *testing.T) {
		exerciseProjectCreationIdempotency(t, db, repo, owner, editor, other)
	})
	t.Run("project creation preview validates current dependencies", func(t *testing.T) {
		exerciseProjectCreationPreview(t, db, repo, owner, editor, other)
	})
	t.Run("project creation copies selected template parts", func(t *testing.T) {
		exerciseProjectTemplateParts(t, db, repo, owner, editor)
	})
	t.Run("project sample records are opt in and atomic", func(t *testing.T) {
		exerciseProjectSampleData(t, db, repo, owner)
	})
}

func TestHistoricalSpaceMigrationOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	db := openHistoricalModelTestDB(t, ctx, "010_")
	createPreSpaceSchema(t, ctx, db)
	seedPreLifecycleProjectTemplate(t, ctx, db)
	applyHistoricalModelMigrations(t, ctx, db, "010_", "170_")

	owner := store.Principal{TenantID: "legacy", MemberID: "owner"}
	editor := store.Principal{TenantID: "legacy", MemberID: "editor"}
	viewer := store.Principal{TenantID: "legacy", MemberID: "viewer"}
	foreign := store.Principal{TenantID: "other", MemberID: "owner"}
	for _, test := range []struct {
		actor store.Principal
		role  string
	}{{owner, "admin"}, {editor, "member"}, {viewer, "member"}} {
		var space store.Space
		must(t, db.QueryRowContext(ctx, `SELECT space.id, space.name, member.role FROM spaces space
			JOIN space_effective_members member ON (member.tenant_id, member.space_id) = (space.tenant_id, space.id)
			WHERE (member.tenant_id, member.member_id, member.space_id) = ($1, $2, 'legacy-project')`,
			test.actor.TenantID, test.actor.MemberID).Scan(&space.ID, &space.Name, &space.Role))
		if space != (store.Space{ID: "legacy-project", Name: "迁移项目", Role: test.role}) {
			t.Fatalf("wrong backfilled space for %s: %+v", test.actor.MemberID, space)
		}
	}

	var spaceID, projectRole, title, auditActor, auditName, replayID string
	var replayRevision int64
	must(t, db.QueryRowContext(ctx, `SELECT p.space_id, pm.role, r.title, a.actor_member_id, u.name,
			k.response->>'id', (k.response->>'revision')::bigint
		FROM projects p
		JOIN project_members pm ON (pm.tenant_id,pm.project_id,pm.member_id) = (p.tenant_id,p.id,'editor')
		JOIN records r ON (r.tenant_id,r.project_id,r.id) = (p.tenant_id,p.id,'legacy-record')
		JOIN record_assignees ra ON (ra.tenant_id,ra.project_id,ra.record_id,ra.member_id) = (r.tenant_id,r.project_id,r.id,pm.member_id)
		JOIN audit_events a ON (a.tenant_id,a.project_id,a.resource_id,a.id) = (r.tenant_id,r.project_id,r.id,'legacy-created-event')
		JOIN tenant_members m ON (m.tenant_id,m.id) = (a.tenant_id,a.actor_member_id)
		JOIN users u ON u.id = m.user_id
		JOIN idempotency_keys k ON (k.tenant_id,k.project_id,k.member_id,k.operation,k.key) = (r.tenant_id,r.project_id,m.id,'create_record','legacy-create')
		WHERE (p.tenant_id,p.id)=('legacy','legacy-project')`).Scan(&spaceID, &projectRole, &title, &auditActor, &auditName, &replayID, &replayRevision))
	if spaceID != "legacy-project" || projectRole != "editor" || title != "既有事项" || auditActor != "owner" ||
		auditName != "负责人" || replayID != "legacy-record" || replayRevision != 1 {
		t.Fatalf("migration changed historical scope, record, audit or receipt: %q %q %q %q %q %q %d",
			spaceID, projectRole, title, auditActor, auditName, replayID, replayRevision)
	}
	t.Run("legacy project templates backfill immutable version one", func(t *testing.T) {
		var name, description, sourceProject string
		var snapshot []byte
		var createdAt time.Time
		var preserved bool
		must(t, db.QueryRowContext(ctx, `SELECT template.name, template.description, draft.source_project_id,
			template.snapshot, template.created_at, template.current_revision = 1 AND draft.draft_revision = 1
			AND release.draft_revision = 1 AND release.published_at = template.created_at
			AND (release.name, release.description, release.snapshot) = (template.name, template.description, template.snapshot)
			AND (draft.name, draft.description, draft.snapshot) = (template.name, template.description, template.snapshot)
			FROM project_templates template
			JOIN project_template_drafts draft ON (draft.tenant_id, draft.template_id) = (template.tenant_id, template.id)
			JOIN project_template_revisions release ON (release.tenant_id, release.template_id, release.revision)
				= (template.tenant_id, template.id, template.current_revision)
			WHERE (template.tenant_id, template.id) = ('legacy', $1)`, migratedTemplateID).
			Scan(&name, &description, &sourceProject, &snapshot, &createdAt, &preserved))
		if !preserved || sourceProject != "legacy-project" {
			t.Fatal("the historical migration did not preserve the template and draft source")
		}

		// Exercise the current application with the migrated template values in a fully migrated schema.
		current := openUnmigratedSpacesTestDB(t, ctx)
		must(t, store.Migrate(ctx, current))
		seedCurrentSpaceFixtureMembers(t, ctx, current)
		_, err := current.ExecContext(ctx, `INSERT INTO spaces (tenant_id, id, name) VALUES ('legacy', 'legacy-project', '迁移项目');
			INSERT INTO projects (tenant_id, id, name, space_id) VALUES ('legacy', 'legacy-project', '迁移项目', 'legacy-project');
			INSERT INTO project_members (tenant_id, project_id, member_id, role)
			VALUES ('legacy', 'legacy-project', 'owner', 'admin'), ('legacy', 'legacy-project', 'editor', 'editor')`)
		must(t, err)
		_, err = current.ExecContext(ctx, `INSERT INTO project_templates (tenant_id, id, name, description, created_by, created_at, snapshot)
			VALUES ('legacy', $1, $2, $3, 'owner', $4, $5::jsonb)`, migratedTemplateID, name, description, createdAt, snapshot)
		must(t, err)
		_, err = current.ExecContext(ctx, `WITH release AS (
			INSERT INTO project_template_revisions (tenant_id, template_id, revision, draft_revision, name, description, snapshot, published_at)
			SELECT tenant_id, id, 1, 1, name, description, snapshot, created_at FROM project_templates WHERE (tenant_id, id) = ('legacy', $1)
			RETURNING revision
		), draft AS (
			INSERT INTO project_template_drafts (tenant_id, template_id, draft_revision, source_project_id, name, description, snapshot)
			SELECT tenant_id, id, 1, $2, name, description, snapshot FROM project_templates WHERE (tenant_id, id) = ('legacy', $1)
		)
		UPDATE project_templates SET current_revision = (SELECT revision FROM release) WHERE (tenant_id, id) = ('legacy', $1)`,
			migratedTemplateID, sourceProject)
		must(t, err)
		exerciseMigratedProjectTemplate(t, store.New(current), owner, editor, foreign)
	})
}

func openHistoricalModelTestDB(t *testing.T, ctx context.Context, before string) *sql.DB {
	t.Helper()
	db := openUnmigratedSpacesTestDB(t, ctx)
	_, err := db.ExecContext(ctx, `CREATE TABLE schema_migrations (name text PRIMARY KEY, checksum text NOT NULL,
		applied_at timestamptz NOT NULL DEFAULT now())`)
	must(t, err)
	applyHistoricalModelMigrations(t, ctx, db, "001_", before)
	return db
}

func applyHistoricalModelMigrations(t *testing.T, ctx context.Context, db *sql.DB, first, before string) {
	t.Helper()
	entries, err := os.ReadDir("migrations")
	must(t, err)
	tx, err := db.BeginTx(ctx, nil)
	must(t, err)
	defer tx.Rollback()
	for _, entry := range entries {
		if entry.Name() < first {
			continue
		}
		if entry.Name() >= before {
			break
		}
		script, err := os.ReadFile(filepath.Join("migrations", entry.Name()))
		must(t, err)
		_, err = tx.ExecContext(ctx, string(script))
		must(t, err)
		checksum := fmt.Sprintf("%x", sha256.Sum256(script))
		_, err = tx.ExecContext(ctx, `INSERT INTO schema_migrations (name, checksum) VALUES ($1, $2)`, entry.Name(), checksum)
		must(t, err)
	}
	must(t, tx.Commit())
}

func seedCurrentSpaceFixtureMembers(t *testing.T, ctx context.Context, db *sql.DB) {
	t.Helper()
	_, err := db.ExecContext(ctx, `INSERT INTO tenants (id, name) VALUES ('legacy', '旧组织'), ('other', '其他组织');
		WITH fixture (tenant_id, member_id, user_id, name) AS (VALUES
			('legacy', 'owner', '019b76da-a805-7a87-858d-5ed207400001'::uuid, '负责人'),
			('legacy', 'editor', '019b76da-a805-7a87-858d-5ed207400002'::uuid, '编辑员'),
			('legacy', 'viewer', '019b76da-a805-7a87-858d-5ed207400003'::uuid, '观察员'),
			('legacy', 'ungranted', '019b76da-a805-7a87-858d-5ed207400004'::uuid, '普通成员'),
			('other', 'owner', '019b76da-a805-7a87-858d-5ed207400005'::uuid, '另一负责人'),
			('other', 'outside', '019b76da-a805-7a87-858d-5ed207400006'::uuid, '外部成员')
		), accounts AS (
			INSERT INTO users (id, display_name) SELECT user_id, name FROM fixture RETURNING id
		)
		INSERT INTO tenant_members (tenant_id, id, user_id)
		SELECT fixture.tenant_id, fixture.member_id, accounts.id FROM fixture JOIN accounts ON accounts.id = fixture.user_id;`)
	must(t, err)
}

func seedSpaceFixtureMembers(t *testing.T, ctx context.Context, db *sql.DB) {
	t.Helper()
	_, err := db.ExecContext(ctx, `INSERT INTO tenants (id, name) VALUES ('legacy', '旧组织'), ('other', '其他组织');
		INSERT INTO users (id, name) VALUES ('old-owner', '负责人'), ('old-editor', '编辑员'), ('old-viewer', '观察员'),
			('old-ungranted', '普通成员'), ('other-owner', '另一负责人'), ('outside-user', '外部成员');
		INSERT INTO tenant_members (tenant_id, id, user_id) VALUES
			('legacy', 'owner', 'old-owner'), ('legacy', 'editor', 'old-editor'), ('legacy', 'viewer', 'old-viewer'),
			('legacy', 'ungranted', 'old-ungranted'), ('other', 'owner', 'other-owner'), ('other', 'outside', 'outside-user');`)
	must(t, err)
}

func createPreSpaceSchema(t *testing.T, ctx context.Context, db *sql.DB) {
	t.Helper()
	seedSpaceFixtureMembers(t, ctx, db)
	_, err := db.ExecContext(ctx, `INSERT INTO projects (tenant_id, id, name) VALUES ('legacy', 'legacy-project', '迁移项目');
		INSERT INTO project_members (tenant_id, project_id, member_id, role) VALUES
			('legacy', 'legacy-project', 'owner', 'admin'), ('legacy', 'legacy-project', 'editor', 'editor'), ('legacy', 'legacy-project', 'viewer', 'viewer');
		INSERT INTO project_config_revisions (tenant_id, project_id, revision, snapshot) VALUES
			('legacy', 'legacy-project', 1, '{"types":[{"id":"type"}],"relations":[]}');
		UPDATE projects SET current_config_revision = 1 WHERE tenant_id = 'legacy' AND id = 'legacy-project';
		INSERT INTO entity_types (tenant_id, project_id, id, key, name) VALUES ('legacy', 'legacy-project', 'type', 'type', '事项');
		INSERT INTO records (tenant_id, project_id, id, type_id, title, config_revision) VALUES
			('legacy', 'legacy-project', 'legacy-record', 'type', '既有事项', 1);
		INSERT INTO record_assignees (tenant_id, project_id, record_id, member_id) VALUES ('legacy', 'legacy-project', 'legacy-record', 'editor');`)
	must(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO audit_events
		(id, tenant_id, project_id, actor_member_id, request_id, event_type, resource_type, resource_id, resource_revision, details)
		VALUES ('legacy-created-event', 'legacy', 'legacy-project', 'owner', 'legacy-creation', 'work_item.created', 'work_item', 'legacy-record', 1, '{}')`)
	must(t, err)
	digest := sha256.Sum256([]byte(`{"typeId":"type","title":"既有事项"}`))
	_, err = db.ExecContext(ctx, `INSERT INTO idempotency_keys
		(tenant_id, project_id, member_id, operation, key, request_hash, response)
		VALUES ('legacy', 'legacy-project', 'owner', 'create_record', 'legacy-create', $1,
		'{"id":"legacy-record","typeId":"type","title":"既有事项","status":"todo","revision":1,"values":{},"assigneeIds":[]}')`, digest[:])
	must(t, err)
}

func requireSpaceError(t *testing.T, err error, status int, code string) {
	t.Helper()
	var domain *store.Error
	if !errors.As(err, &domain) || domain.Status != status || domain.Code != code {
		t.Fatalf("wanted %s (%d), got %v", code, status, err)
	}
}
