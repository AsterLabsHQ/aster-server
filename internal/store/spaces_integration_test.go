package store_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"os"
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
		if !slices.Equal(spaces, []store.Space{{ID: fixtureID, Name: fixture.Name, Role: test.role, LifecycleRevision: 1}}) {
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

func requireSpaceError(t *testing.T, err error, status int, code string) {
	t.Helper()
	var domain *store.Error
	if !errors.As(err, &domain) || domain.Status != status || domain.Code != code {
		t.Fatalf("wanted %s (%d), got %v", code, status, err)
	}
}
