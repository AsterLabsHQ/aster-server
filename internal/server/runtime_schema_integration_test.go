package server_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	pgx "github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"

	agentbiz "github.com/AsterLabsHQ/aster-server/internal/biz/agent"
	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	"github.com/AsterLabsHQ/aster-server/internal/data/agent"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/identity"
	platformschema "github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld/datafixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
)

func TestMain(m *testing.M) {
	os.Exit(pgfixture.Run(m))
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestRuntimeSchemaReadinessOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	must(t, platformschema.CheckRuntimeSchema(ctx, db))

	t.Run("project member removal cannot cascade node assignees", func(t *testing.T) {
		var deleteAction string
		must(t, db.QueryRowContext(t.Context(), `SELECT confdeltype::text FROM pg_constraint
			WHERE contype = 'f'
				AND conrelid = 'record_node_assignees'::regclass
				AND confrelid = 'project_members'::regclass
				AND conname = 'record_node_assignees_tenant_id_project_id_member_id_fkey'`).Scan(&deleteAction))
		if deleteAction != "a" {
			t.Fatalf("node assignee member foreign key has delete action %q, want NO ACTION", deleteAction)
		}
	})

	t.Run("does not use a later schema", func(t *testing.T) {
		ctx := t.Context()
		var schema string
		must(t, db.QueryRowContext(ctx, `SELECT current_schema()`).Scan(&schema))
		empty := schema + "_empty"
		emptyIdentifier := pgx.Identifier{empty}.Sanitize()
		_, err := db.ExecContext(ctx, "CREATE SCHEMA "+emptyIdentifier)
		must(t, err)
		t.Cleanup(func() {
			cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_, err := db.ExecContext(cleanup, "DROP SCHEMA "+emptyIdentifier)
			must(t, err)
		})

		config := pgfixture.ConnectionConfig(t, db)
		config.RuntimeParams["search_path"] = emptyIdentifier + ", " + pgx.Identifier{schema}.Sanitize()
		connection := stdlib.OpenDB(*config)
		t.Cleanup(func() { must(t, connection.Close()) })
		var first string
		var fallback bool
		must(t, connection.QueryRowContext(ctx, `SELECT current_schema(),
			pg_catalog.to_regclass('runtime_schema_status') = pg_catalog.to_regclass($1)`,
			pgx.Identifier{schema, "runtime_schema_status"}.Sanitize()).Scan(&first, &fallback))
		if first != empty || !fallback {
			t.Fatalf("expected empty first schema and a resolvable fallback view, got schema=%q fallback=%v", first, fallback)
		}
		if err := platformschema.CheckRuntimeSchema(ctx, connection); !errors.Is(err, platformschema.RuntimeSchemaMissing) {
			t.Fatalf("expected missing runtime schema instead of accepting fallback view, got %v", err)
		}
	})

	t.Run("requires the current baseline even when privileges are ready", func(t *testing.T) {
		ctx := t.Context()
		var checksum string
		must(t, db.QueryRowContext(ctx, `SELECT checksum FROM schema_migrations WHERE name = '0001_baseline.sql'`).Scan(&checksum))
		_, err := db.ExecContext(ctx, `UPDATE schema_migrations SET checksum = 'different-baseline' WHERE name = '0001_baseline.sql'`)
		must(t, err)
		var privilegesReady bool
		must(t, db.QueryRowContext(ctx, `SELECT privileges_ready FROM runtime_schema_status`).Scan(&privilegesReady))
		if !privilegesReady {
			t.Fatal("expected the existing database objects and owner privileges to remain ready")
		}
		if err := platformschema.CheckRuntimeSchema(ctx, db); !errors.Is(err, platformschema.RuntimeSchemaBehind) {
			t.Fatalf("expected a baseline mismatch from the runtime check, got %v", err)
		}
		if err := platformschema.Migrate(ctx, db); !errors.Is(err, platformschema.RuntimeSchemaBehind) {
			t.Fatalf("expected initialization to reject a different baseline, got %v", err)
		}

		_, err = db.ExecContext(ctx, `UPDATE schema_migrations SET checksum = $1 WHERE name = '0001_baseline.sql'`, checksum)
		must(t, err)
		must(t, platformschema.CheckRuntimeSchema(ctx, db))
	})

	t.Run("protected releases are append only for the runtime role", func(t *testing.T) {
		ctx := t.Context()
		var schema, owner string
		var superuser bool
		must(t, db.QueryRowContext(ctx, `SELECT current_schema(), current_user, rolsuper FROM pg_roles WHERE rolname = CURRENT_USER`).Scan(&schema, &owner, &superuser))
		if !superuser {
			t.Skip("the effective-role integration subtest requires a superuser on the isolated PostgreSQL test server")
		}
		role := pgfixture.RuntimeRoleName(t)
		roleSQL := pgx.Identifier{role}.Sanitize()
		_, err := db.ExecContext(ctx, "CREATE ROLE "+roleSQL+" LOGIN NOINHERIT")
		must(t, err)
		t.Cleanup(func() {
			cleanup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_, err := db.ExecContext(cleanup, "DROP OWNED BY "+roleSQL)
			must(t, err)
			_, err = db.ExecContext(cleanup, "DROP ROLE "+roleSQL)
			must(t, err)
		})
		grantRuntimeFixtureAccess(t, db, schema, roleSQL)
		config := pgfixture.ConnectionConfig(t, db)
		config.RuntimeParams["search_path"] = pgx.Identifier{schema}.Sanitize()
		config.RuntimeParams["role"] = role
		runtime := stdlib.OpenDB(*config)
		t.Cleanup(func() { must(t, runtime.Close()) })
		var effectiveRole string
		must(t, runtime.QueryRowContext(ctx, `SELECT current_user`).Scan(&effectiveRole))
		if effectiveRole != role {
			t.Fatalf("fixture acts as %q instead of the effective runtime role", effectiveRole)
		}
		must(t, platformschema.CheckRuntimeSchema(ctx, runtime))

		protected := []string{"automation_rule_revisions", "project_config_revisions",
			"project_record_flows", "project_template_revisions", "tenant_work_calendar_revisions"}
		var referenced, destructive int
		must(t, db.QueryRowContext(ctx, `SELECT count(DISTINCT source.oid),
			count(*) FILTER (WHERE fk.confdeltype NOT IN ('a','r') OR fk.confupdtype NOT IN ('a','r'))
			FROM pg_constraint fk JOIN pg_class source ON source.oid = fk.conrelid
			JOIN pg_namespace namespace ON namespace.oid = source.relnamespace
			WHERE namespace.nspname = current_schema() AND source.relname::text = ANY($1::text[]) AND fk.contype = 'f'`,
			protected).Scan(&referenced, &destructive))
		if referenced != len(protected) || destructive != 0 {
			t.Fatalf("published revision foreign keys must restrict parent changes: tables=%d destructive actions=%d", referenced, destructive)
		}
		for _, table := range protected {
			var column string
			must(t, db.QueryRowContext(ctx, `SELECT COALESCE(update_column::text,'') FROM runtime_table_write_policy WHERE relation_name = $1`, table).Scan(&column))
			if column != "" {
				t.Fatalf("published relation %s has an allowed update column", table)
			}
			tableSQL := pgx.Identifier{table}.Sanitize()
			revision := "revision"
			if table == "project_record_flows" {
				revision = "config_revision"
			}
			assertRuntimeMutationDenied(t, runtime, "UPDATE "+tableSQL+" SET "+revision+" = "+revision+" WHERE false")
			assertRuntimeMutationDenied(t, runtime, "DELETE FROM "+tableSQL+" WHERE false")
		}
		for _, relation := range []struct{ table, column string }{
			{"agent_audits", "operation"},
			{"agent_configs", "version"},
			{"agent_receipts", "outcome"},
			{"agent_run_activities", "seq"},
			{"agent_usage", "sample_no"},
			{"record_workflow_migrations", "record_revision"},
			{"record_plan_revisions", "revision"},
			{"record_node_personal_plan_revisions", "revision"},
			{"cross_space_event_authorizations", "event_id"},
		} {
			t.Run(relation.table+" runtime permissions", func(t *testing.T) {
				ctx := t.Context()
				var appendOnly bool
				must(t, runtime.QueryRowContext(ctx, `SELECT update_column IS NULL
					FROM runtime_table_write_policy WHERE relation_name = $1`, relation.table).Scan(&appendOnly))
				if !appendOnly {
					t.Fatalf("%s is missing its append-only runtime policy", relation.table)
				}
				table := pgx.Identifier{relation.table}.Sanitize()
				column := pgx.Identifier{relation.column}.Sanitize()
				_, err := runtime.ExecContext(ctx, "SELECT * FROM "+table+" WHERE false")
				must(t, err)
				_, err = runtime.ExecContext(ctx, "INSERT INTO "+table+" SELECT * FROM "+table+" WHERE false")
				must(t, err)
				assertRuntimeMutationDenied(t, runtime, "UPDATE "+table+" SET "+column+" = "+column+" WHERE false")
				assertRuntimeMutationDenied(t, runtime, "DELETE FROM "+table+" WHERE false")
			})
		}
		_, err = runtime.ExecContext(ctx, `UPDATE event_outbox SET cross_space_authorizations_captured=cross_space_authorizations_captured WHERE false`)
		must(t, err)
		assertRuntimeMutationDenied(t, runtime, `UPDATE event_outbox SET payload=payload WHERE false`)
		assertRuntimeMutationDenied(t, runtime, `DELETE FROM audit_events WHERE false`)
		assertRuntimeMutationDenied(t, runtime, `UPDATE project_template_lifecycle_audit SET action=action WHERE false`)
		assertRuntimeMutationDenied(t, runtime, `DELETE FROM project_template_lifecycle_audit WHERE false`)
		assertRuntimeMutationDenied(t, runtime, `UPDATE tenant_member_audit_events SET action=action WHERE false`)
		assertRuntimeMutationDenied(t, runtime, `DELETE FROM tenant_member_audit_events WHERE false`)
		assertRuntimeMutationDenied(t, runtime, `UPDATE user_account_audit_events SET action=action WHERE false`)
		assertRuntimeMutationDenied(t, runtime, `DELETE FROM user_account_audit_events WHERE false`)
		identities := identity.NewService(platformdb.NewTxManager(runtime))
		administrator, err := identities.CreatePlatformAdmin(ctx, "runtime-admin@example.test", "Runtime administrator")
		must(t, err)
		_, err = identities.CompleteAccountPasswordSetup(ctx, administrator.Setup.Token, "fixture password phrase")
		must(t, err)
		assertRuntimeMutationDenied(t, runtime, `UPDATE account_credential_audit_events SET action=action WHERE false`)
		assertRuntimeMutationDenied(t, runtime, `DELETE FROM account_credential_audit_events WHERE false`)
		assertRuntimeMutationDenied(t, runtime, `SELECT name FROM schema_migrations`)
		assertRuntimeRolePublishes(t, runtime)
		assertRuntimeRoleConfiguresAgent(t, runtime)

		for _, drift := range []struct {
			name, grant, revoke string
		}{
			{"direct table grant", "GRANT UPDATE, DELETE ON project_config_revisions TO " + roleSQL, "REVOKE UPDATE, DELETE ON project_config_revisions FROM " + roleSQL},
			{"direct column grant", "GRANT UPDATE(snapshot) ON project_template_revisions TO " + roleSQL, "REVOKE UPDATE(snapshot) ON project_template_revisions FROM " + roleSQL},
			{"public column grant", "GRANT UPDATE(definition) ON project_config_revisions TO PUBLIC", "REVOKE UPDATE(definition) ON project_config_revisions FROM PUBLIC"},
			{"set-only membership", "GRANT pg_monitor TO " + roleSQL + " WITH INHERIT FALSE", "REVOKE pg_monitor FROM " + roleSQL},
		} {
			t.Run(drift.name, func(t *testing.T) {
				_, err := db.ExecContext(t.Context(), drift.grant)
				must(t, err)
				t.Cleanup(func() {
					_, err := db.ExecContext(ctx, drift.revoke)
					must(t, err)
					must(t, platformschema.CheckRuntimeSchema(ctx, runtime))
				})
				if err := platformschema.CheckRuntimeSchema(t.Context(), runtime); !errors.Is(err, platformschema.RuntimeSchemaInsufficientPrivileges) {
					t.Fatalf("expected startup readiness to refuse privilege drift, got %v", err)
				}
			})
		}
		t.Run("protected relation ownership drift", func(t *testing.T) {
			driftOwner := pgx.Identifier{role + "_owner"}.Sanitize()
			_, err := db.ExecContext(ctx, "CREATE ROLE "+driftOwner+" NOLOGIN")
			must(t, err)
			t.Cleanup(func() {
				_, err := db.ExecContext(ctx, "DROP ROLE "+driftOwner)
				must(t, err)
			})
			calendar := pgx.Identifier{schema, "tenant_work_calendar_revisions"}.Sanitize()
			_, err = db.ExecContext(ctx, "ALTER TABLE "+calendar+" OWNER TO "+driftOwner)
			must(t, err)
			t.Cleanup(func() {
				_, err := db.ExecContext(ctx, "ALTER TABLE "+calendar+" OWNER TO "+pgx.Identifier{owner}.Sanitize())
				must(t, err)
				must(t, platformschema.CheckRuntimeSchema(ctx, runtime))
			})
			if err := platformschema.CheckRuntimeSchema(t.Context(), runtime); !errors.Is(err, platformschema.RuntimeSchemaInsufficientPrivileges) {
				t.Fatalf("expected readiness to refuse a protected relation with a different owner, got %v", err)
			}
		})
	})
}

// Grants the effective role for the readiness test. Deployment exercises the
// psql provision script separately, while this fixture isolates readiness.
func grantRuntimeFixtureAccess(t *testing.T, db *sql.DB, schema, roleSQL string) {
	t.Helper()
	ctx := t.Context()
	schemaSQL := pgx.Identifier{schema}.Sanitize()
	for _, grantee := range []string{"USAGE ON SCHEMA " + schemaSQL,
		"USAGE ON ALL SEQUENCES IN SCHEMA " + schemaSQL, "EXECUTE ON ALL ROUTINES IN SCHEMA " + schemaSQL} {
		_, err := db.ExecContext(ctx, "GRANT "+grantee+" TO "+roleSQL)
		must(t, err)
	}
	rows, err := db.QueryContext(ctx, `SELECT c.relname::text, c.relkind::text, p.relation_name IS NOT NULL, COALESCE(p.update_column::text,'')
		FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		LEFT JOIN runtime_table_write_policy p ON p.relation_name = c.relname
		WHERE n.nspname = current_schema() AND c.relkind IN ('r','p','v','m') AND c.relname <> 'schema_migrations'`)
	must(t, err)
	defer rows.Close()
	grants := make(map[string][]string)
	for rows.Next() {
		var relation, kind, updateColumn string
		var appendOnly bool
		must(t, rows.Scan(&relation, &kind, &appendOnly, &updateColumn))
		permissions := "SELECT"
		if kind == "r" || kind == "p" {
			permissions += ", INSERT"
			if !appendOnly {
				permissions += ", UPDATE, DELETE"
			}
		}
		relationSQL := pgx.Identifier{schema, relation}.Sanitize()
		grants[permissions] = append(grants[permissions], relationSQL)
		if updateColumn != "" {
			columnGrant := "UPDATE(" + pgx.Identifier{updateColumn}.Sanitize() + ")"
			grants[columnGrant] = append(grants[columnGrant], relationSQL)
		}
	}
	must(t, rows.Err())
	for privileges, relations := range grants {
		_, err := db.ExecContext(ctx, "GRANT "+privileges+" ON "+strings.Join(relations, ", ")+" TO "+roleSQL)
		must(t, err)
	}
}

func assertRuntimeMutationDenied(t *testing.T, db *sql.DB, statement string) {
	t.Helper()
	_, err := db.ExecContext(t.Context(), statement)
	var postgres *pgconn.PgError
	if !errors.As(err, &postgres) || postgres.Code != "42501" {
		t.Fatalf("expected PostgreSQL permission denial for %s, got %v", statement, err)
	}
}

func assertRuntimeRoleConfiguresAgent(t *testing.T, db *sql.DB) {
	t.Helper()
	ctx := t.Context()
	subject, err := authz.NewMemberSubject(platformschema.DemoTenantID, platformschema.DemoMemberID)
	must(t, err)
	tx := platformdb.NewTxManager(db)
	member, err := identity.NewService(tx).CreateTenantMember(ctx, subject, "add-agent",
		identitybiz.CreateTenantMemberInput{Kind: identity.MemberKindAgent, Name: "Runtime role fixture"})
	must(t, err)
	svc := agent.NewService(tx)
	cmd := agentbiz.Command{Subject: subject, RequestID: "runtime-role", IdempotencyKey: "issue"}
	issued, err := svc.IssueRuntime(ctx, cmd, agentbiz.IssueInput{Name: "Fixture runtime"})
	must(t, err)
	cmd.IdempotencyKey = "publish"
	input := agentbiz.ConfigInput{Enabled: true, Profile: "local", Model: "editor", RuntimeID: issued.ID,
		Instructions: "Review text.", Skills: []agentbiz.Skill{}, MCP: agentbiz.MCPConfig{Tools: []string{"record_read"}}}
	saved, err := svc.Publish(ctx, cmd, member.ID, input)
	must(t, err)
	replayed, err := svc.Publish(ctx, cmd, member.ID, input)
	must(t, err)
	if saved != replayed {
		t.Fatal("runtime role did not replay the original publication")
	}
	must(t, tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		_, err := svc.LoadPinnedConfigTx(ctx, tx, subject.TenantID(), member.ID, saved.Version, saved.Digest)
		return err
	}))
}

func assertRuntimeRolePublishes(t *testing.T, db *sql.DB) {
	t.Helper()
	ctx := t.Context()
	subject, err := authz.NewMemberSubject(platformschema.DemoTenantID, platformschema.DemoMemberID)
	must(t, err)
	actor := definitionbiz.Actor{Subject: subject}
	definitions := newDefinitionTestService(db, nil)
	space, err := definitions.CreateSpace(ctx, actor, "运行账号发布空间")
	must(t, err)
	initial, err := definitions.CreateTemplate(ctx, actor, configmodel.CreateTemplateInput{
		Name: "运行账号来源模板", SpaceID: space.ID, DraftOnly: true,
	})
	must(t, err)
	initialDraft, err := definitions.TemplateDraft(ctx, actor, initial.ID)
	must(t, err)
	initialDefinition := workItemDeliveryDefinition("runtime", "运行账号节点", "运行账号发布验证")
	initialDraft, err = definitions.SaveTemplateDraft(ctx, actor, initial.ID, configmodel.SaveProjectTemplateDraftInput{
		DraftRevision: initialDraft.DraftRevision, Name: initial.Name, Definition: &initialDefinition,
	})
	must(t, err)
	initialRelease, err := definitions.PublishTemplateDraft(ctx, actor, initial.ID, configmodel.PublishProjectTemplateDraftInput{
		DraftRevision: initialDraft.DraftRevision,
	})
	must(t, err)
	project, err := definitions.CreateProject(ctx, actor, configmodel.CreateProjectInput{
		Name: "运行账号发布项目", SpaceID: space.ID, TemplateID: initial.ID, TemplateRevision: initialRelease.Revision,
	})
	must(t, err)
	var visible bool
	must(t, db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM active_projects WHERE (tenant_id, id) = ($1, $2))`,
		subject.TenantID(), project.ID).Scan(&visible))
	if !visible {
		t.Fatal("runtime role could not read a newly created active project")
	}
	draft, err := definitions.ProjectDefinitionDraft(ctx, actor, project.ID)
	must(t, err)
	draft.Configuration.Types[0].Name = "项目独立定义"
	draft, err = definitions.SaveProjectDefinitionDraft(ctx, actor, project.ID, configmodel.SaveProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision, Configuration: draft.Configuration,
	})
	must(t, err)
	published, err := definitions.PublishProjectDefinitionDraft(ctx, actor, project.ID, configmodel.PublishProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision,
	})
	must(t, err)
	if published.Revision <= draft.BaseProjectRevision {
		t.Fatal("runtime role did not advance the project's published revision")
	}
	template, err := definitions.CreateTemplate(ctx, actor, configmodel.CreateTemplateInput{ProjectID: project.ID, Name: "运行账号发布模板", DraftOnly: true})
	must(t, err)
	templateDraft, err := definitions.TemplateDraft(ctx, actor, template.ID)
	must(t, err)
	_, err = definitions.PublishTemplateDraft(ctx, actor, template.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: templateDraft.DraftRevision})
	must(t, err)
	_, err = datafixture.NewPlanningService(platformdb.NewTxManager(db), nil).UpdateTenantWorkCalendar(ctx, subject, "", planningbiz.TenantWorkCalendar{WorkingWeekdays: []int{1, 2, 3, 4}})
	must(t, err)
}
