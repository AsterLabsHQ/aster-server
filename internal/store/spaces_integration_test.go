package store_test

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/definitionfixture"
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
	schema := testSchemaIdentifier("ones_spaces_test_")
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
	repo, notifications := store.NewTestNotificationStore(t, db)
	owner := store.Principal{TenantID: "legacy", MemberID: "owner"}
	editor := store.Principal{TenantID: "legacy", MemberID: "editor"}
	viewer := store.Principal{TenantID: "legacy", MemberID: "viewer"}
	ungranted := store.Principal{TenantID: "legacy", MemberID: "ungranted"}
	other := store.Principal{TenantID: "other", MemberID: "owner"}
	fixture, err := createProjectInOwnSpace(repo, ctx, owner, store.CreateProjectInput{Name: "配置项目"})
	must(t, err)
	fixtureID, fixtureSpaceID := fixture.ID, fixture.SpaceID
	for _, member := range []struct {
		id   string
		role string
	}{{editor.MemberID, "editor"}, {viewer.MemberID, "viewer"}} {
		_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(owner), fixtureSpaceID, member.id, "member")
		must(t, err)
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), fixtureID, member.id, member.role)
		must(t, err)
	}
	config, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(owner), fixtureID)
	must(t, err)
	config.Types = []store.Type{{ID: "type", Key: "type", Name: "事项"}}
	_, err = publishRuntimeTypeFixture(ctx, repo, owner, fixtureID, config)
	must(t, err)
	entryInput := store.CreateRecordInput{TypeID: "type", Title: "既有事项", AssigneeIDs: []string{editor.MemberID}}
	entry, err := createRecordForTest(repo, ctx, owner, fixtureID, entryInput, "fixture-create")
	must(t, err)

	for _, test := range []struct {
		actor store.Principal
		role  string
	}{{owner, "admin"}, {editor, "member"}, {viewer, "member"}} {
		spaces, err := definitionServiceForTest(repo).Spaces(ctx, definitionActorForTest(test.actor))
		must(t, err)
		if !slices.Equal(spaces, []store.Space{{ID: fixtureSpaceID, Name: fixture.Name, Role: test.role, LifecycleRevision: 1}}) {
			t.Fatalf("wrong project space for %s: %+v", test.actor.MemberID, spaces)
		}
	}
	workspace, err := readWorkItemWorkspace(repo, ctx, editor, fixtureID)
	must(t, err)
	if workspace.Project.SpaceID != fixtureSpaceID || workspace.Role != "editor" || len(workspace.Records) != 1 || workspace.Records[0].ID != entry.ID {
		t.Fatalf("workspace lost project role or record: %+v", workspace)
	}
	myWork, err := readWorkItemMyWork(repo, ctx, editor, store.MyWorkQuery{})
	must(t, err)
	if len(myWork.Items) != 1 || myWork.Items[0].Project.SpaceID != fixtureSpaceID || myWork.Items[0].Record.ID != entry.ID {
		t.Fatalf("missing project space in my work: %+v", myWork)
	}
	replay, err := createRecordForTest(repo, ctx, owner, fixtureID, entryInput, "fixture-create")
	must(t, err)
	if replay.ID != entry.ID || replay.Revision != entry.Revision {
		t.Fatalf("create replay changed the member idempotency response: %+v", replay)
	}
	history, err := readWorkItemRecordHistory(repo, ctx, owner, fixtureID, replay.ID, store.RecordPageQuery{})
	must(t, err)
	if len(history.Items) != 1 || history.Items[0].Actor != (store.RecordHistoryActor{ID: "owner", Name: "负责人"}) {
		t.Fatalf("record history did not preserve its member actor: %+v", history)
	}
	_, err = definitionServiceForTest(repo).SpaceMemberCandidates(ctx, definitionActorForTest(viewer), fixtureSpaceID)
	requireSpaceError(t, err, http.StatusForbidden, "space_admin_required")
	members, err := definitionServiceForTest(repo).SpaceMembers(ctx, definitionActorForTest(viewer), fixtureSpaceID)
	must(t, err)
	if len(members) != 3 || !slices.ContainsFunc(members, func(member definitionfixture.SpaceMember) bool { return member.ID == "owner" && member.Role == "admin" }) {
		t.Fatalf("wrong project space members: %+v", members)
	}
	_, err = definitionServiceForTest(repo).SpaceMembers(ctx, definitionActorForTest(ungranted), fixtureSpaceID)
	requireSpaceError(t, err, http.StatusNotFound, "space_not_found")
	_, err = definitionServiceForTest(repo).SpaceMembers(ctx, definitionActorForTest(other), fixtureSpaceID)
	requireSpaceError(t, err, http.StatusNotFound, "space_not_found")

	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(owner), "  产品研发  ")
	must(t, err)
	if space.Name != "产品研发" || space.Role != "admin" || space.ID == "" {
		t.Fatalf("wrong created space: %+v", space)
	}
	candidates, err := definitionServiceForTest(repo).SpaceMemberCandidates(ctx, definitionActorForTest(owner), space.ID)
	must(t, err)
	if len(candidates) != 3 || slices.ContainsFunc(candidates, func(member definitionfixture.Member) bool {
		return member.ID == owner.MemberID || member.ID == "outside"
	}) {
		t.Fatalf("wrong candidate scope: %+v", candidates)
	}
	_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(owner), space.ID, "outside", "member")
	requireSpaceError(t, err, http.StatusNotFound, "tenant_member_not_found")
	_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(owner), space.ID, editor.MemberID, "viewer")
	requireSpaceError(t, err, http.StatusBadRequest, "invalid_project_role_definition")
	_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(owner), space.ID, editor.MemberID, "member")
	must(t, err)
	_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(editor), space.ID, viewer.MemberID, "admin")
	requireSpaceError(t, err, http.StatusForbidden, "space_admin_required")
	memberProject, err := definitionServiceForTest(repo).CreateProject(ctx, definitionActorForTest(editor), store.CreateProjectInput{Name: "空间成员建项", SpaceID: space.ID})
	must(t, err)
	if memberProject.SpaceID != space.ID {
		t.Fatalf("space member could not create a project in the space: %+v", memberProject)
	}
	_, err = definitionServiceForTest(repo).CreateProject(ctx, definitionActorForTest(owner), store.CreateProjectInput{Name: "未选空间"})
	requireSpaceError(t, err, http.StatusBadRequest, "project_space_required")
	_, err = definitionServiceForTest(repo).CreateProject(ctx, definitionActorForTest(other), store.CreateProjectInput{Name: "跨租户禁止", SpaceID: space.ID})
	requireSpaceError(t, err, http.StatusNotFound, "space_not_found")
	_, err = db.ExecContext(ctx, `INSERT INTO projects (tenant_id, id, name, space_id) VALUES ('other', 'cross-space', '非法跨租户归属', $1)`, space.ID)
	var fk *pgconn.PgError
	if !errors.As(err, &fk) || fk.Code != "23503" || fk.ConstraintName != "projects_space_fk" {
		t.Fatalf("database did not enforce space tenancy reference: %v", err)
	}

	project, err := definitionServiceForTest(repo).CreateProject(ctx, definitionActorForTest(owner), store.CreateProjectInput{Name: "显式归属项目", SpaceID: space.ID})
	must(t, err)
	if project.SpaceID != space.ID || project.ID == space.ID {
		t.Fatalf("wrong explicit project ownership: %+v", project)
	}
	_, err = readWorkItemWorkspace(repo, ctx, editor, project.ID)
	requireStatus(t, err, http.StatusNotFound)
	must(t, definitionServiceForTest(repo).RemoveSpaceMember(ctx, definitionActorForTest(owner), fixtureSpaceID, editor.MemberID))
	_, err = definitionServiceForTest(repo).SpaceMembers(ctx, definitionActorForTest(editor), fixtureSpaceID)
	requireSpaceError(t, err, http.StatusNotFound, "space_not_found")
	workspace, err = readWorkItemWorkspace(repo, ctx, editor, fixtureID)
	must(t, err)
	if workspace.Role != "editor" || workspace.Project.SpaceID != fixtureSpaceID {
		t.Fatalf("space membership removal changed independent project access: %+v", workspace)
	}
	_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(owner), space.ID, owner.MemberID, "member")
	requireSpaceError(t, err, http.StatusConflict, "last_space_admin")
	requireSpaceError(t, definitionServiceForTest(repo).RemoveSpaceMember(ctx, definitionActorForTest(owner), space.ID, owner.MemberID), http.StatusConflict, "last_space_admin")

	var eventSpace string
	must(t, db.QueryRowContext(ctx, `SELECT payload->'data'->>'spaceId' FROM event_outbox
		WHERE tenant_id = $1 AND project_id = $2 AND event_type = 'project.created'`, owner.TenantID, project.ID).Scan(&eventSpace))
	if eventSpace != space.ID {
		t.Fatalf("wrong project creation event ownership: %q", eventSpace)
	}
	_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox ADD CONSTRAINT reject_space_test_event CHECK (event_type <> 'project.created') NOT VALID`)
	must(t, err)
	_, createErr := definitionServiceForTest(repo).CreateProject(ctx, definitionActorForTest(owner), store.CreateProjectInput{Name: "失败时应回滚", SpaceID: space.ID})
	_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox DROP CONSTRAINT reject_space_test_event`)
	must(t, err)
	if createErr == nil {
		t.Fatal("forced project creation failure did not abort")
	}
	var orphanCount int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM projects WHERE tenant_id = $1 AND name = '失败时应回滚'`, owner.TenantID).Scan(&orphanCount))
	if orphanCount != 0 {
		t.Fatalf("project rollback left %d projects", orphanCount)
	}
	projects, err := definitionServiceForTest(repo).Projects(ctx, definitionActorForTest(owner))
	must(t, err)
	if !slices.Contains(projects, project) {
		t.Fatalf("project list lost creation scopes: %+v", projects)
	}

	_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(owner), space.ID, editor.MemberID, "admin")
	must(t, err)
	promoted, err := definitionServiceForTest(repo).CreateProject(ctx, definitionActorForTest(editor), store.CreateProjectInput{Name: "空间管理员建项", SpaceID: space.ID})
	must(t, err)
	if promoted.SpaceID != space.ID {
		t.Fatalf("new space admin could not create owned project: %+v", promoted)
	}
	demotions := make(chan error, 2)
	for _, actor := range []store.Principal{owner, editor} {
		go func() {
			_, err := definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(actor), space.ID, actor.MemberID, "member")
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
	t.Run("space project templates pin releases and scopes", func(t *testing.T) {
		exerciseSpaceProjectTemplates(t, db, repo, owner, editor, viewer, ungranted, other)
	})
	t.Run("project template drafts releases and instantiation preserve scope", func(t *testing.T) {
		exerciseProjectTemplateLifecycle(t, db, repo, owner, editor, viewer, ungranted, other)
	})
	t.Run("template simulation replays drafts without writes", func(t *testing.T) {
		exerciseProjectTemplateSimulation(t, db, repo, owner, editor, other)
	})
	t.Run("automation templates carry configuration through selected project upgrades", func(t *testing.T) {
		exerciseAutomationTemplateLifecycle(t, repo, owner)
	})
	t.Run("migrate mixed workflow records as an atomic batch", func(t *testing.T) {
		exerciseRecordWorkflowMigrationBatch(t, db, repo, notifications, owner, editor)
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
			INSERT INTO users (id, name) SELECT user_id, name FROM fixture RETURNING id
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
