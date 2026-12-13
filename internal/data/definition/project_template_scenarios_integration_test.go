package definition_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestDefinitionProjectTemplateScenariosOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	db := pgfixture.Open(t, ctx)
	seedDefinitionTemplateScenarioMembers(t, ctx, db)
	world := projectfixture.New(db)
	owner := testworld.Actor{TenantID: "legacy", MemberID: "owner"}
	editor := testworld.Actor{TenantID: "legacy", MemberID: "editor"}
	viewer := testworld.Actor{TenantID: "legacy", MemberID: "viewer"}
	ungranted := testworld.Actor{TenantID: "legacy", MemberID: "ungranted"}
	foreign := testworld.Actor{TenantID: "other", MemberID: "owner"}

	t.Run("project template drafts releases and instantiation preserve scope", func(t *testing.T) {
		exerciseProjectTemplateLifecycle(t, db, world, owner, editor, viewer, ungranted, foreign)
	})
	t.Run("template simulation replays drafts without writes", func(t *testing.T) {
		exerciseProjectTemplateSimulation(t, db, world, owner, editor, foreign)
	})
	t.Run("project creation copies selected template parts", func(t *testing.T) {
		exerciseProjectTemplateParts(t, db, world, owner, editor)
	})
	t.Run("project sample records are opt in and atomic", func(t *testing.T) {
		exerciseProjectSampleData(t, db, world, owner)
	})
}

func TestDefinitionSpaceProjectTemplateOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	db := pgfixture.Open(t, ctx)
	seedDefinitionTemplateScenarioMembers(t, ctx, db)
	world := projectfixture.New(db)
	owner := testworld.Actor{TenantID: "legacy", MemberID: "owner"}
	editor := testworld.Actor{TenantID: "legacy", MemberID: "editor"}
	viewer := testworld.Actor{TenantID: "legacy", MemberID: "viewer"}
	ungranted := testworld.Actor{TenantID: "legacy", MemberID: "ungranted"}
	foreign := testworld.Actor{TenantID: "other", MemberID: "owner"}
	t.Run("space project templates pin releases and scopes", func(t *testing.T) {
		exerciseSpaceProjectTemplates(t, db, world, owner, editor, viewer, ungranted, foreign)
	})
}

func seedDefinitionTemplateScenarioMembers(t *testing.T, ctx context.Context, db *sql.DB) {
	t.Helper()
	_, err := db.ExecContext(ctx, `INSERT INTO tenants (id, name, slug) VALUES ('legacy', '旧组织', 'legacy'), ('other', '其他组织', 'other');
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
