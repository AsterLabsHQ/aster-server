package server_test

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"

	agentbiz "github.com/AsterLabsHQ/aster-server/internal/biz/agent"
	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	eventbusbiz "github.com/AsterLabsHQ/aster-server/internal/biz/eventbus"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	"github.com/AsterLabsHQ/aster-server/internal/data/agent"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/identity"
	"github.com/AsterLabsHQ/aster-server/internal/data/outbox"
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
		var laterView bool
		must(t, connection.QueryRowContext(ctx, `SELECT current_schema(),
			pg_catalog.to_regclass('runtime_schema_status') = pg_catalog.to_regclass($1)`,
			pgx.Identifier{schema, "runtime_schema_status"}.Sanitize()).Scan(&first, &laterView))
		if first != empty || !laterView {
			t.Fatalf("expected empty first schema and a resolvable view in a later schema, got schema=%q resolved=%v", first, laterView)
		}
		if err := platformschema.CheckRuntimeSchema(ctx, connection); !errors.Is(err, platformschema.RuntimeSchemaMissing) {
			t.Fatalf("expected missing runtime schema when the view only exists in a later schema, got %v", err)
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
		if err := platformschema.CheckRuntimeSchema(ctx, db); !errors.Is(err, platformschema.RuntimeSchemaMismatch) {
			t.Fatalf("expected a baseline mismatch from the runtime check, got %v", err)
		}
		if err := platformschema.Migrate(ctx, db); !errors.Is(err, platformschema.RuntimeSchemaMismatch) {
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
		lockRuntimeRoles(t)
		role := "aster_runtime"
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
		grantRuntimeFixtureAccess(t, db, role)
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
			{"public granted column", "GRANT SELECT(id) ON users TO PUBLIC", "REVOKE SELECT(id) ON users FROM PUBLIC"},
			{"sequence grant option", "GRANT USAGE ON SEQUENCE records_collection_position_seq TO " + roleSQL + " WITH GRANT OPTION", "REVOKE GRANT OPTION FOR USAGE ON SEQUENCE records_collection_position_seq FROM " + roleSQL},
			{"routine grant option", "GRANT EXECUTE ON FUNCTION set_core_entity_updated_at() TO " + roleSQL + " WITH GRANT OPTION", "REVOKE GRANT OPTION FOR EXECUTE ON FUNCTION set_core_entity_updated_at() FROM " + roleSQL},
			{"table grant option", "GRANT SELECT ON users TO " + roleSQL + " WITH GRANT OPTION", "REVOKE GRANT OPTION FOR SELECT ON users FROM " + roleSQL},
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

func grantRuntimeFixtureAccess(t *testing.T, db *sql.DB, role string) {
	t.Helper()
	ctx := t.Context()
	tx, err := db.BeginTx(ctx, nil)
	must(t, err)
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `SELECT set_config('ones.provision_app_schema', current_schema(), true),
 set_config('ones.provision_runtime_role', $1, true)`, role)
	must(t, err)
	_, err = tx.ExecContext(ctx, "SET LOCAL search_path = pg_catalog;"+runtimeProvisionBlock(t))
	must(t, err)
	must(t, tx.Commit())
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
	capture, err := definitions.PreviewProjectTemplateCapture(ctx, actor, project.ID)
	must(t, err)
	template, err := definitions.CreateTemplate(ctx, actor, configmodel.CreateTemplateInput{ProjectID: project.ID, CapturePreviewHash: capture.PreviewHash, Name: "运行账号发布模板", DraftOnly: true})
	must(t, err)
	templateDraft, err := definitions.TemplateDraft(ctx, actor, template.ID)
	must(t, err)
	_, err = definitions.PublishTemplateDraft(ctx, actor, template.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: templateDraft.DraftRevision})
	must(t, err)
	_, err = datafixture.NewPlanningService(platformdb.NewTxManager(db), nil).UpdateTenantWorkCalendar(ctx, subject, "", planningbiz.TenantWorkCalendar{StandardDailyMinutes: 480, WorkingWeekdays: []int{1, 2, 3, 4}})
	must(t, err)
}

func lockRuntimeRoles(t *testing.T) {
	t.Helper()
	admin, err := sql.Open("pgx", os.Getenv("ONES_TEST_DATABASE_URL"))
	must(t, err)
	t.Cleanup(func() { must(t, admin.Close()) })
	guard, err := admin.BeginTx(context.Background(), nil)
	must(t, err)
	t.Cleanup(func() { must(t, guard.Rollback()) })
	_, err = guard.ExecContext(t.Context(), "SELECT pg_advisory_xact_lock(49464612283)")
	must(t, err)
}

func TestServiceRuntimeGrants(t *testing.T) {
	db := pgfixture.Open(t, t.Context())
	lockRuntimeRoles(t)
	block := runtimeProvisionBlock(t)
	seedRuntimeLockRows(t, db)

	t.Run("reject unregistered login", func(t *testing.T) {
		ctx := t.Context()
		tx, err := db.BeginTx(ctx, nil)
		must(t, err)
		defer tx.Rollback()
		role := "unknown_" + pgfixture.RuntimeRoleName(t)
		_, err = tx.ExecContext(ctx, "CREATE ROLE "+pgx.Identifier{role}.Sanitize()+" LOGIN NOINHERIT")
		must(t, err)
		_, err = tx.ExecContext(ctx, `SELECT set_config('ones.provision_app_schema', current_schema(), true),
			set_config('ones.provision_runtime_role', $1, true)`, role)
		must(t, err)
		_, err = tx.ExecContext(ctx, "SET LOCAL search_path = pg_catalog")
		must(t, err)
		_, err = tx.ExecContext(ctx, block)
		var postgres *pgconn.PgError
		if !errors.As(err, &postgres) || postgres.Code != "P0001" || !strings.Contains(postgres.Message, "unknown service runtime role") {
			t.Fatalf("expected unregistered role rejection, got %v", err)
		}
	})

	t.Run("reject unsafe lock columns before provisioning", func(t *testing.T) {
		ctx := t.Context()
		tx, err := db.BeginTx(ctx, nil)
		must(t, err)
		defer tx.Rollback()
		exec := func(query string, args ...any) {
			t.Helper()
			_, err := tx.ExecContext(ctx, query, args...)
			must(t, err)
		}
		exec("CREATE ROLE aster_planning_runtime LOGIN NOINHERIT")
		exec(`SELECT set_config('ones.provision_app_schema', current_schema(), true),
			set_config('ones.provision_runtime_role', 'aster_planning_runtime', true)`)
		exec("CREATE TABLE lock_parent (id boolean PRIMARY KEY)")
		for _, change := range []string{
			"CREATE UNIQUE INDEX unsafe_lock ON platform_admins (runtime_lock)",
			"ALTER TABLE platform_admins RENAME COLUMN runtime_lock TO missing",
			"ALTER TABLE platform_admins ALTER COLUMN runtime_lock TYPE text USING runtime_lock::text",
			"ALTER TABLE platform_admins ALTER COLUMN runtime_lock SET DEFAULT false",
			"ALTER TABLE platform_admins DROP CONSTRAINT platform_admins_runtime_lock_check",
			"ALTER TABLE platform_admins DROP CONSTRAINT platform_admins_runtime_lock_check, ADD CHECK (runtime_lock IS NOT TRUE)",
			"ALTER TABLE platform_admins DROP CONSTRAINT platform_admins_runtime_lock_check, ADD CHECK (runtime_lock IS NULL) NOT VALID",
			"ALTER TABLE platform_admins ADD FOREIGN KEY (runtime_lock) REFERENCES lock_parent(id) NOT VALID",
		} {
			exec("SAVEPOINT unsafe")
			exec(change)
			exec("SET LOCAL search_path = pg_catalog")
			_, err := tx.ExecContext(ctx, block)
			var postgres *pgconn.PgError
			if !errors.As(err, &postgres) || postgres.Code != "P0001" || !strings.Contains(postgres.Message, "unsafe or missing runtime lock column") {
				t.Fatalf("%s: expected unsafe lock column, got %v", change, err)
			}
			exec("ROLLBACK TO SAVEPOINT unsafe")
			exec("RELEASE SAVEPOINT unsafe")
		}
	})

	for _, tc := range []struct {
		service, own, column, cross, denied string
	}{
		{"identity", "users", "id", "record_comments", "metric_boards"},
		{"project", "projects", "id", "applications", "application_management_audit"},
		{"workitem", "records", "id", "applications", "application_management_audit"},
		{"planning", "record_plan_drafts", "record_id", "applications", "application_management_audit"},
		{"insights", "project_views", "id", "applications", "application_management_audit"},
	} {
		t.Run(tc.service, func(t *testing.T) {
			ctx := t.Context()
			tx, err := db.BeginTx(ctx, nil)
			must(t, err)
			defer tx.Rollback()
			exec := func(query string, args ...any) {
				t.Helper()
				_, err := tx.ExecContext(ctx, query, args...)
				must(t, err)
			}
			role := "aster_" + tc.service + "_runtime"
			roleSQL := pgx.Identifier{role}.Sanitize()
			exec("CREATE ROLE " + roleSQL + " LOGIN NOINHERIT")
			exec(`SELECT set_config('ones.provision_app_schema', current_schema(), true),
				set_config('ones.provision_runtime_role', $1, true)`, role)
			provision := func() {
				t.Helper()
				exec("SET LOCAL search_path = pg_catalog")
				exec(block)
				exec(`SELECT set_config('search_path', quote_ident(current_setting('ones.provision_app_schema')), true)`)
			}
			check := func(want bool) {
				t.Helper()
				exec("SET LOCAL ROLE " + roleSQL)
				var effective string
				var ready bool
				must(t, tx.QueryRowContext(ctx, "SELECT current_user, privileges_ready FROM runtime_schema_status").Scan(&effective, &ready))
				if effective != role || ready != want {
					t.Fatalf("role=%s privileges_ready=%t, want %s %t", effective, ready, role, want)
				}
				exec("SET LOCAL ROLE NONE")
			}

			provision()
			check(true)
			exec("REVOKE SELECT ON " + tc.own + " FROM " + roleSQL)
			check(false)
			provision()
			check(true)
			exec("GRANT SELECT (tenant_id) ON " + tc.denied + " TO " + roleSQL)
			check(false)
			exec("GRANT INSERT ON " + tc.denied + " TO " + roleSQL)
			exec("GRANT EXECUTE ON FUNCTION set_core_entity_updated_at() TO " + roleSQL)
			provision()
			check(true)

			// Check all lock-only grants, including tables with INSERT/DELETE.
			var mismatches int
			must(t, tx.QueryRowContext(ctx, `SELECT count(*) FROM runtime_service_grants g
				JOIN pg_class c ON c.relname::text = g.object_name AND c.relnamespace = current_schema()::regnamespace
				JOIN pg_attribute a ON a.attrelid = c.oid
				WHERE g.role_name = $1 AND g.permissions ~ 'l' AND g.permissions !~ 'u'
				AND a.attnum > 0 AND NOT a.attisdropped
				AND has_column_privilege(g.role_name::name, a.attrelid, a.attnum, 'UPDATE')
					IS DISTINCT FROM (a.attname::text = g.lock_column)`, role).Scan(&mismatches))
			if mismatches != 0 {
				t.Fatalf("%s has %d unexpected lock column grants", role, mismatches)
			}
			lockTables := runtimeLockTables(t, tx, role)
			auditCount := func() int {
				t.Helper()
				var count int
				must(t, tx.QueryRowContext(ctx, "SELECT count(*) FROM user_account_audit_events").Scan(&count))
				return count
			}
			before := auditCount()
			exec("SET LOCAL ROLE " + roleSQL)
			for _, table := range slices.Sorted(maps.Keys(lockTables)) {
				t.Run(table, func(t *testing.T) {
					checkRuntimeLockRows(t, tx, table, lockTables[table])
				})
			}
			exec("SET LOCAL ROLE NONE")
			if auditCount() != before {
				t.Fatal("lock-only update changed the user lifecycle audit")
			}
			exec("SET LOCAL ROLE " + roleSQL)
			exec("SELECT * FROM " + tc.own + " WHERE false")
			exec("INSERT INTO " + tc.own + " (" + tc.column + ") SELECT " + tc.column + " FROM " + tc.own + " WHERE false")
			exec("UPDATE " + tc.own + " SET " + tc.column + " = " + tc.column + " WHERE false")
			exec("DELETE FROM " + tc.own + " WHERE false")
			exec("SELECT * FROM " + tc.cross + " WHERE false")
			if tc.service == "identity" {
				// Exercise a real invoker trigger after removing PUBLIC EXECUTE.
				const userID = "019b76da-a800-7afb-8cc7-19e3a0ae77ee"
				exec("INSERT INTO users(id, name) VALUES ($1, 'Runtime grant fixture')", userID)
				var action string
				must(t, tx.QueryRowContext(ctx, "SELECT action FROM user_account_audit_events WHERE user_id=$1", userID).Scan(&action))
				if action != "created" {
					t.Fatalf("expected account creation audit, got %q", action)
				}
			}
			var directExecute bool
			must(t, tx.QueryRowContext(ctx, `SELECT has_function_privilege('set_core_entity_updated_at()', 'EXECUTE')`).Scan(&directExecute))
			if directExecute {
				t.Fatal("unexpected EXECUTE on a trigger function after provisioning")
			}
			denied := []string{
				"UPDATE " + tc.cross + " SET id = id WHERE false",
				"DELETE FROM " + tc.cross + " WHERE false",
				"SELECT tenant_id FROM " + tc.denied,
				"INSERT INTO " + tc.denied + " (tenant_id) SELECT 'probe' WHERE false",
				"SELECT name FROM schema_migrations",
			}
			if tc.service == "identity" {
				exec("INSERT INTO application_management_audit (tenant_id) SELECT 'probe' WHERE false")
				denied = append(denied, "SELECT tenant_id FROM application_management_audit")
			} else {
				denied = append(denied, "INSERT INTO applications (tenant_id) SELECT 'probe' WHERE false")
			}
			if tc.service == "workitem" {
				denied = append(denied, "SELECT * FROM account_sessions WHERE false", "SELECT * FROM platform_admins WHERE false")
			}
			for _, query := range denied {
				expectRuntimeSQLError(t, tx, query, "42501")
			}
		})
	}

	t.Run("Go startup", func(t *testing.T) {
		checkServiceStartup(t, db, block)
	})
}

// Go startup begins its own transaction. Commit the fixture grants and use
// an independent pgx pool with the selected effective role for each login.
func checkServiceStartup(t *testing.T, db *sql.DB, provision string) {
	ctx := t.Context()
	var namespace string
	must(t, db.QueryRowContext(ctx, "SELECT current_schema()").Scan(&namespace))
	openRole := func(t *testing.T, role string) *sql.DB {
		t.Helper()
		roleSQL := pgx.Identifier{role}.Sanitize()
		_, err := db.ExecContext(ctx, "CREATE ROLE "+roleSQL+" LOGIN NOINHERIT")
		must(t, err)
		t.Cleanup(func() {
			cleanup, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			_, err := db.ExecContext(cleanup, "DROP OWNED BY "+roleSQL)
			must(t, err)
			_, err = db.ExecContext(cleanup, "DROP ROLE "+roleSQL)
			must(t, err)
		})
		tx, err := db.BeginTx(ctx, nil)
		must(t, err)
		defer tx.Rollback()
		_, err = tx.ExecContext(ctx, `SELECT set_config('ones.provision_app_schema', current_schema(), true),
			set_config('ones.provision_runtime_role', $1, true)`, role)
		must(t, err)
		_, err = tx.ExecContext(ctx, "SET LOCAL search_path = pg_catalog")
		must(t, err)
		_, err = tx.ExecContext(ctx, provision)
		must(t, err)
		must(t, tx.Commit())
		config := pgfixture.ConnectionConfig(t, db)
		config.RuntimeParams["role"] = role
		config.RuntimeParams["search_path"] = pgx.Identifier{namespace}.Sanitize()
		runtime := stdlib.OpenDB(*config)
		t.Cleanup(func() { must(t, runtime.Close()) })
		var actual string
		must(t, runtime.QueryRowContext(ctx, "SELECT current_user").Scan(&actual))
		if actual != role {
			t.Fatalf("current user %s, want %s", actual, role)
		}
		return runtime
	}
	services := []string{"identity", "project", "workitem", "planning", "insights"}
	shared := openRole(t, "aster_runtime")
	must(t, platformschema.CheckRuntimeSchema(ctx, shared))
	must(t, platformschema.CheckRuntimeSchema(ctx, db))
	pools := make(map[string]*sql.DB)
	for _, service := range services {
		pools[service] = openRole(t, "aster_"+service+"_runtime")
	}
	relay := openRole(t, "aster_relay_runtime")
	t.Run("insert-only project audit", func(t *testing.T) {
		for _, service := range []string{"identity", "insights"} {
			var ok bool
			must(t, pools[service].QueryRowContext(t.Context(), `SELECT has_table_privilege('audit_events','INSERT')
                AND NOT has_any_column_privilege('audit_events','SELECT, UPDATE')
                AND NOT has_table_privilege('audit_events','DELETE, TRUNCATE')`).Scan(&ok))
			if !ok {
				t.Errorf("%s must have insert-only audit access", service)
			}
		}
	})
	t.Run("message inbox privileges", func(t *testing.T) {
		check := func(pool *sql.DB, collector bool) {
			t.Helper()
			var role string
			var ok bool
			must(t, pool.QueryRowContext(t.Context(), `SELECT current_user, bool_and(
				has_table_privilege(rel, 'SELECT') = ($1 AND rel = 'message_quarantine')
				AND has_any_column_privilege(rel, 'SELECT') = ($1 AND rel = 'message_quarantine')
				AND NOT has_any_column_privilege(rel, 'INSERT, UPDATE')
				AND NOT has_table_privilege(rel, 'DELETE, TRUNCATE'))
				FROM unnest(ARRAY['message_inbox_streams', 'message_inbox', 'message_offsets',
					'message_quarantine']) AS rel`, collector).Scan(&role, &ok))
			if !ok {
				t.Fatalf("unexpected message inbox permissions for %s", role)
			}
		}
		check(relay, true)
		check(shared, false)
		for _, service := range services {
			check(pools[service], false)
		}
	})
	for i, service := range services {
		t.Run(service, func(t *testing.T) {
			role := "aster_" + service + "_runtime"
			runtime := pools[service]
			other := services[(i+1)%len(services)]
			check := func(pool *sql.DB, name string, want error) {
				t.Helper()
				if err := platformschema.CheckServiceRuntimeSchema(ctx, pool, name); !errors.Is(err, want) {
					t.Fatalf("startup for %s: got %v, want %v", name, err, want)
				}
			}
			check(runtime, service, nil)
			if err := platformschema.CheckRuntimeSchema(ctx, runtime); !errors.Is(err, platformschema.RuntimeSchemaInsufficientPrivileges) {
				t.Fatalf("full startup with %s: %v", role, err)
			}
			check(runtime, other, platformschema.RuntimeSchemaInsufficientPrivileges)
			check(shared, service, platformschema.RuntimeSchemaInsufficientPrivileges)

			// Corrupt one login's checksum without disturbing any ACLs.
			var digest string
			must(t, db.QueryRowContext(ctx, "SELECT checksum FROM runtime_grant_checksums WHERE role_name=$1 LIMIT 1", role).Scan(&digest))
			const change = "UPDATE runtime_grant_checksums SET checksum=$1 WHERE role_name=$2"
			_, err := db.ExecContext(ctx, change, strings.Repeat("0", 64), role)
			must(t, err)
			check(runtime, service, platformschema.RuntimeGrantMismatch)
			check(pools[other], other, nil)
			check(shared, service, platformschema.RuntimeSchemaInsufficientPrivileges)
			_, err = db.ExecContext(ctx, change, digest, role)
			must(t, err)
			check(runtime, service, nil)
			_, err = db.ExecContext(ctx, "ALTER VIEW runtime_schema_status RENAME COLUMN role_grants_checksum TO old_checksum")
			must(t, err)
			check(runtime, service, platformschema.RuntimeGrantMismatch)
			check(shared, "", platformschema.RuntimeGrantMismatch)
			_, err = db.ExecContext(ctx, "ALTER VIEW runtime_schema_status RENAME COLUMN old_checksum TO role_grants_checksum")
			must(t, err)
		})
	}

	t.Run("different baseline requires database rebuild", func(t *testing.T) {
		ctx := t.Context()
		var original string
		must(t, db.QueryRowContext(ctx, "SELECT checksum FROM schema_migrations").Scan(&original))
		t.Cleanup(func() {
			_, err := db.ExecContext(context.Background(), "UPDATE schema_migrations SET checksum = $1", original)
			must(t, err)
		})
		// Keep the real role checksums and grants so only the baseline differs.
		_, err := db.ExecContext(ctx, `UPDATE schema_migrations SET checksum = repeat('0', 64)
			WHERE name = '0001_baseline.sql'`)
		must(t, err)
		if err := platformschema.Migrate(ctx, db); !errors.Is(err, platformschema.RuntimeSchemaMismatch) {
			t.Fatalf("migration with different baseline: %v", err)
		}
		check := func(name string, err error) {
			t.Helper()
			if !errors.Is(err, platformschema.RuntimeSchemaMismatch) || !strings.Contains(err.Error(), "database must be rebuilt") {
				t.Errorf("%s startup with different baseline: expected RuntimeSchemaMismatch with rebuild instructions, got %v", name, err)
			}
		}
		check("shared", platformschema.CheckRuntimeSchema(ctx, shared))
		for _, service := range services {
			check(service, platformschema.CheckServiceRuntimeSchema(ctx, pools[service], service))
		}
	})
	t.Run("runtime status", func(t *testing.T) {
		checkRuntimeAccess(t, db, shared, pools["identity"], pools["insights"], relay)
	})
}

func runtimeProvisionBlock(t *testing.T) string {
	t.Helper()
	script, err := os.ReadFile("../../deploy/postgres/provision-runtime.sql")
	must(t, err)
	// Run the deployment block without psql's transaction wrapper. Role creation
	// and ACL changes in the SQL-only subtests stay uncommitted.
	const start, end = "DO $provision$", "$provision$;"
	_, rest, found := strings.Cut(string(script), start)
	body, _, complete := strings.Cut(rest, end)
	if !found || !complete {
		t.Fatal("missing deployment provisioning block")
	}
	return start + body + end
}

func checkRuntimeAccess(t *testing.T, db, shared, identity, insights, relay *sql.DB) {
	ctx := t.Context()
	exec := func(query string, args ...any) {
		t.Helper()
		_, err := db.ExecContext(ctx, query, args...)
		must(t, err)
	}
	check := func(want error) {
		t.Helper()
		if err := platformschema.CheckServiceRuntimeSchema(ctx, identity, "identity"); !errors.Is(err, want) {
			t.Fatalf("identity startup: %v, want %v", err, want)
		}
	}
	check(nil)
	must(t, platformschema.CheckRuntimeSchema(ctx, shared))
	if err := platformschema.CheckServiceRuntimeSchema(ctx, shared, "relay"); !errors.Is(err, platformschema.RuntimeSchemaInsufficientPrivileges) {
		t.Fatalf("relay accepted shared credentials: %v", err)
	}
	assertRuntimeMutationDenied(t, shared, "SELECT * FROM runtime_grant_checksums")
	// The insights login has only UPDATE(runtime_lock) on records.
	must(t, platformschema.CheckServiceRuntimeSchema(ctx, insights, "insights"))
	exec("GRANT UPDATE ON records TO aster_insights_runtime")
	if err := platformschema.CheckServiceRuntimeSchema(ctx, insights, "insights"); !errors.Is(err, platformschema.RuntimeSchemaInsufficientPrivileges) {
		t.Fatalf("unexpected whole-table UPDATE on records: %v", err)
	}
	exec(`REVOKE UPDATE ON records FROM aster_insights_runtime;
		GRANT UPDATE(runtime_lock) ON records TO aster_insights_runtime`)
	must(t, platformschema.CheckServiceRuntimeSchema(ctx, insights, "insights"))
	for _, table := range []string{"schema_migrations", "runtime_grant_checksums"} {
		assertRuntimeMutationDenied(t, identity, "SELECT * FROM "+table)
	}
	var original string
	must(t, db.QueryRowContext(ctx, "SELECT checksum FROM schema_migrations").Scan(&original))
	exec("INSERT INTO schema_migrations(name,checksum) VALUES('extra.sql','other')")
	check(platformschema.RuntimeSchemaMismatch)
	exec("DELETE FROM schema_migrations WHERE name='extra.sql'")
	exec("UPDATE schema_migrations SET name='wrong.sql'")
	check(platformschema.RuntimeSchemaMismatch)
	exec("UPDATE schema_migrations SET name='0001_baseline.sql',checksum='changed'")
	check(platformschema.RuntimeSchemaMismatch)
	exec("DELETE FROM schema_migrations")
	check(platformschema.RuntimeSchemaMismatch)
	exec("INSERT INTO schema_migrations(name,checksum) VALUES ('0001_baseline.sql',$1)", original)
	check(nil)
	exec("ALTER TABLE projects RENAME COLUMN runtime_lock TO missing_lock")
	check(platformschema.RuntimeSchemaInsufficientPrivileges)
	exec("ALTER TABLE projects RENAME COLUMN missing_lock TO runtime_lock")
	check(nil)
	t.Run("message relay account", func(t *testing.T) {
		must(t, platformschema.CheckServiceRuntimeSchema(t.Context(), relay, "relay"))
		tx, err := platformdb.BeginManaged(t.Context(), shared, nil)
		must(t, err)
		defer tx.Rollback()
		must(t, outbox.AppendMessageTx(tx.Tx, eventbusbiz.Message{
			Destination: "aster.workitem.v1", ID: "0190b6a0-0000-7000-8000-000000000001", Source: "urn:aster:workitem",
			Type: "io.aster.workitem.updated.v1", DataSchema: "urn:aster:schema:workitem:WorkItemUpdatedV1:1.0.0",
			Subject: "work_item/item", TenantID: "tenant", OccurredAt: time.Unix(1, 0),
		}))
		must(t, tx.Commit())
		queue := outbox.NewService(platformdb.NewTxManager(relay))
		lease, err := queue.LeaseMessageRelay(t.Context())
		must(t, err)
		if lease == nil {
			t.Fatal("the relay account sees no message")
		}
		settled, err := queue.CompleteMessageRelay(t.Context(), *lease)
		must(t, err)
		if !settled {
			t.Fatal("the relay account did not settle its lease")
		}
		assertRuntimeMutationDenied(t, relay, "UPDATE message_outbox SET payload = ''")
		assertRuntimeMutationDenied(t, relay, "DELETE FROM message_relay_queue")
		assertRuntimeMutationDenied(t, relay, "SELECT * FROM message_relay_streams")
		assertRuntimeMutationDenied(t, relay, "SELECT * FROM records")
		assertRuntimeMutationDenied(t, relay, "SELECT * FROM event_log_positions")
		assertRuntimeMutationDenied(t, relay, "UPDATE message_quarantine SET paused = false")
		if _, err := queue.EventBacklogSnapshot(ctx); err != nil {
			t.Fatalf("relay backlog collection: %v", err)
		}
		assertRuntimeMutationDenied(t, shared, "UPDATE message_relay_queue SET published_at = NULL")
		assertRuntimeMutationDenied(t, shared, "UPDATE message_outbox SET payload = ''")
	})

	// Commit a real provisioning transaction after a reader acquires
	// its snapshot. It sees the missing checksum until the next snapshot.
	exec("CREATE TABLE grant_probe(id int)")
	must(t, platformschema.CheckRuntimeSchema(ctx, shared))
	assertRuntimeMutationDenied(t, shared, "SELECT * FROM grant_probe")
	exec("DELETE FROM runtime_grant_checksums WHERE role_name='aster_identity_runtime'")
	exec("GRANT SELECT ON grant_probe TO aster_identity_runtime")
	var namespace string
	must(t, db.QueryRowContext(ctx, "SELECT current_schema()").Scan(&namespace))
	tracer := &grantCommitTracer{commit: func() {
		grantRuntimeFixtureAccess(t, db, "aster_identity_runtime")
	}}
	config := pgfixture.ConnectionConfig(t, db)
	config.RuntimeParams["role"] = "aster_identity_runtime"
	config.RuntimeParams["search_path"] = pgx.Identifier{namespace}.Sanitize()
	config.Tracer = tracer
	pool := stdlib.OpenDB(*config)
	defer pool.Close()
	if err := platformschema.CheckServiceRuntimeSchema(ctx, pool, "identity"); !errors.Is(err, platformschema.RuntimeGrantMismatch) {
		t.Fatalf("reader accepted an unprovisioned snapshot: %v", err)
	}
	tracer.assertAttempts(t, 1)
	check(nil)
	assertRuntimeMutationDenied(t, identity, "SELECT * FROM grant_probe")
	// Commit after the first status row is read, while the reader still
	// holds its snapshot. The same startup call must open a new transaction.
	provision := func() { grantRuntimeFixtureAccess(t, db, "aster_identity_runtime") }
	for _, tc := range []struct {
		change    string
		afterRead func()
		attempts  int
		want      error
	}{
		{"REVOKE SELECT ON record_comments FROM aster_identity_runtime", provision, 2, nil},
		{"REVOKE SELECT ON record_comments FROM aster_identity_runtime", nil, 4, platformschema.RuntimeSchemaInsufficientPrivileges},
		{"GRANT SELECT ON grant_probe TO aster_identity_runtime", nil, 4, platformschema.RuntimeSchemaInsufficientPrivileges},
	} {
		exec(tc.change)
		tracer.times, tracer.afterRead = nil, tc.afterRead
		if err := platformschema.CheckServiceRuntimeSchema(ctx, pool, "identity"); !errors.Is(err, tc.want) {
			t.Fatalf("%s: startup = %v, want %v", tc.change, err, tc.want)
		}
		tracer.assertAttempts(t, tc.attempts)
		if tc.want != nil {
			provision()
		}
		check(nil)
	}
}

type grantCommitTracer struct {
	commit    func()
	afterRead func()
	times     []time.Time
}

func (tr *grantCommitTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "runtime_schema_status") {
		tr.times = append(tr.times, time.Now())
		if tr.commit != nil {
			tr.commit()
			tr.commit = nil
		}
	}
	return ctx
}

func (tr *grantCommitTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {
	if len(tr.times) == 1 && tr.afterRead != nil {
		tr.afterRead()
		tr.afterRead = nil
	}
}

func (tr *grantCommitTracer) assertAttempts(t *testing.T, want int) {
	t.Helper()
	if len(tr.times) != want {
		t.Fatalf("got %d status reads, want %d", len(tr.times), want)
	}
	for i := 1; i < want; i++ {
		if elapsed := tr.times[i].Sub(tr.times[i-1]); elapsed < time.Second {
			t.Fatalf("retry %d after %v, want at least 1s", i, elapsed)
		}
	}
}

// pgfixture already seeds demo tenant, users, memberships, project and space.
// Populate the remaining lock targets as the owner, with all triggers enabled.
func seedRuntimeLockRows(t *testing.T, db *sql.DB) {
	t.Helper()
	ctx := t.Context()
	_, err := db.ExecContext(ctx, `
		INSERT INTO users (id, name) VALUES ('019b76da-a801-7a87-858d-5ed20740ff01', 'Personal');
		INSERT INTO platform_admins (user_id) VALUES ('019b76da-a801-7a87-858d-5ed20740ff01');
		INSERT INTO account_sessions (digest, user_id, method, authenticated_at, expires_at)
			SELECT decode(repeat('01', 32), 'hex'), user_id, 'password', now(), now() + interval '1 hour'
			FROM platform_admins;
		INSERT INTO tenant_permission_groups (tenant_id, id, name) VALUES ('demo', 'group', 'Group');
		INSERT INTO tenant_planning_teams (tenant_id, id, name, visibility)
			VALUES ('demo', gen_random_uuid(), 'Team', 'members');

		INSERT INTO tenant_members (tenant_id, id, kind, name) VALUES ('demo', 'bot', 'agent', 'Bot');
		INSERT INTO agent_limits (tenant_id) VALUES ('demo');
		INSERT INTO agent_runtimes (tenant_id, id, name, key_digest, expires_at, last_seen_at)
			VALUES ('demo', gen_random_uuid(), 'Runtime', decode(repeat('02', 32), 'hex'), now() + interval '1 hour', now());
		INSERT INTO agent_configs (tenant_id, agent_id, runtime_id, profile, model, instructions, skills, mcp, digest, author_id)
			SELECT tenant_id, 'bot', id, 'local', 'editor', 'Review text', '[]', '{}', decode(repeat('03', 32), 'hex'), 'producer'
			FROM agent_runtimes;
		INSERT INTO agents (tenant_id, agent_id) VALUES ('demo', 'bot');

		INSERT INTO applications (tenant_id, id, name, visibility, scopes)
			VALUES ('demo', 'app', 'App', 'private', ARRAY['projects:read']);
		INSERT INTO application_installations (tenant_id, id, application_id, authorized_scopes, secret_digest)
			SELECT tenant_id, 'install', id, scopes, decode(repeat('04', 32), 'hex') FROM applications;
		INSERT INTO application_project_grants (tenant_id, installation_id, project_id, role)
			SELECT tenant_id, 'install', id, 'viewer' FROM projects;
		INSERT INTO file_quotas (tenant_id, project_id, used_bytes) SELECT tenant_id, id, 1 FROM projects;
		INSERT INTO file_uploads (tenant_id, project_id, id, member_id, idempotency_key, original_name,
			object_key, size_bytes, sha256, state, charge, verified_at, expires_at)
			SELECT tenant_id, project_id, gen_random_uuid(), 'producer', 'upload', 'file.txt',
				'file', 1, decode(repeat('05', 32), 'hex'), 'committed', 'used', now(), now() + interval '1 hour'
			FROM file_quotas;
		INSERT INTO file_objects (tenant_id, project_id, id, use_kind)
			SELECT tenant_id, project_id, id, 'attachment' FROM file_uploads;

		INSERT INTO space_business_line_directories (tenant_id, space_id, revision) SELECT tenant_id, id, 1 FROM spaces;
		INSERT INTO spaces (tenant_id, id, name) VALUES ('demo', 'target', 'Target');
		INSERT INTO projects (tenant_id, id, space_id, name) VALUES ('demo', 'target', 'target', 'Target');
		INSERT INTO cross_space_relations (tenant_id, id, name, reverse_name, state, revision,
			source_space_id, source_project_id, source_type_id, target_space_id, target_project_id, target_type_id)
			SELECT tenant_id, 'relation', 'Forward', 'Reverse', 'pending', 1,
				space_id, id, 'shot', 'target', 'target', 'shot' FROM projects WHERE id <> 'target';
	`)
	must(t, err)
	var tables, grants, dedicated int
	must(t, db.QueryRowContext(ctx, `SELECT count(DISTINCT object_name), count(*),
		count(*) FILTER (WHERE lock_column = 'runtime_lock') FROM runtime_service_grants
		WHERE permissions ~ 'l' AND permissions !~ 'u'`).Scan(&tables, &grants, &dedicated))
	if tables != 20 || grants != 58 || dedicated != grants {
		t.Fatalf("expected 20 tables with 58 runtime_lock grants, got %d tables and %d/%d runtime_lock grants", tables, dedicated, grants)
	}
}

func runtimeLockTables(t *testing.T, tx *sql.Tx, role string) map[string][]string {
	t.Helper()
	rows, err := tx.QueryContext(t.Context(), `SELECT g.object_name, a.attname
		FROM runtime_service_grants g
		JOIN pg_class c ON c.relname::text = g.object_name AND c.relnamespace = current_schema()::regnamespace
		JOIN pg_attribute a ON a.attrelid = c.oid
		WHERE g.role_name = $1 AND g.permissions ~ 'l' AND g.permissions !~ 'u'
		AND a.attnum > 0 AND NOT a.attisdropped AND a.attname <> 'runtime_lock'
		ORDER BY g.object_name, a.attnum`, role)
	must(t, err)
	defer rows.Close()
	tables := make(map[string][]string)
	for rows.Next() {
		var table, column string
		must(t, rows.Scan(&table, &column))
		tables[table] = append(tables[table], column)
	}
	must(t, rows.Err())
	if len(tables) == 0 {
		t.Fatalf("no lock-only grants for %s", role)
	}
	return tables
}

func checkRuntimeLockRows(t *testing.T, tx *sql.Tx, table string, columns []string) {
	t.Helper()
	ctx := t.Context()
	relation := pgx.Identifier{table}.Sanitize()
	for _, clause := range []string{" FOR UPDATE", " FOR SHARE"} {
		var null bool
		must(t, tx.QueryRowContext(ctx, "SELECT runtime_lock IS NULL FROM "+relation+" LIMIT 1"+clause).Scan(&null))
		if !null {
			t.Fatalf("non-null lock column on %s", table)
		}
	}

	// Compare entire rows, including revision, timestamps and grant stamps.
	// Order by value because a successful UPDATE can change physical row order.
	snapshot := func() (int64, string) {
		t.Helper()
		var count int64
		var data string
		must(t, tx.QueryRowContext(ctx, "SELECT count(*), jsonb_agg(to_jsonb(r) ORDER BY to_jsonb(r))::text FROM "+relation+" r").Scan(&count, &data))
		return count, data
	}
	count, before := snapshot()
	update := "UPDATE " + relation + " SET "
	result, err := tx.ExecContext(ctx, update+"runtime_lock = NULL")
	must(t, err)
	affected, err := result.RowsAffected()
	must(t, err)
	if _, after := snapshot(); affected != count || before != after {
		t.Fatalf("lock-only UPDATE was suppressed or changed %s data", table)
	}
	for _, value := range []string{"true", "false"} {
		failure := expectRuntimeSQLError(t, tx, update+"runtime_lock = "+value, "23514")
		if failure.ConstraintName != table+"_runtime_lock_check" {
			t.Fatalf("unexpected CHECK violation on %s: %v", table, failure)
		}
	}
	for _, column := range columns {
		// DEFAULT is valid even for identity and stored generated columns.
		expectRuntimeSQLError(t, tx, update+pgx.Identifier{column}.Sanitize()+" = DEFAULT", "42501")
	}
}

func expectRuntimeSQLError(t *testing.T, tx *sql.Tx, query, code string) *pgconn.PgError {
	t.Helper()
	ctx := t.Context()
	_, err := tx.ExecContext(ctx, "SAVEPOINT denied")
	must(t, err)
	_, err = tx.ExecContext(ctx, query)
	var postgres *pgconn.PgError
	if !errors.As(err, &postgres) || postgres.Code != code {
		t.Fatalf("expected PostgreSQL %s for %s, got %v", code, query, err)
	}
	_, err = tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT denied")
	must(t, err)
	_, err = tx.ExecContext(ctx, "RELEASE SAVEPOINT denied")
	must(t, err)
	return postgres
}
