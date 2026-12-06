package importexport

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/importexportkit"
	platformdb "ones.local/backend/internal/platform/db"
	platformid "ones.local/backend/internal/platform/id"
)

func TestRecordImportSessionDomainOnPostgres(t *testing.T) {
	db := openImportExportTestDB(t)
	ctx := t.Context()
	const tenantID, projectID, spaceID, typeID, memberID = "import-domain-tenant", "project", "space", "case", "author"
	execImportFixture(t, db, `INSERT INTO tenants (id,slug,name) VALUES ($1,$1,$1)`, tenantID)
	execImportFixture(t, db, `INSERT INTO spaces (tenant_id,id,name) VALUES ($1,$2,$2)`, tenantID, spaceID)
	execImportFixture(t, db, `INSERT INTO projects (tenant_id,id,name,space_id) VALUES ($1,$2,$2,$3)`, tenantID, projectID, spaceID)
	userID, err := platformid.NewString()
	mustImportFixture(t, err)
	execImportFixture(t, db, `INSERT INTO users (id,name) VALUES ($1,$2)`, userID, memberID)
	execImportFixture(t, db, `INSERT INTO tenant_members (tenant_id,id,user_id,name) VALUES ($1,$2,$3,$2)`, tenantID, memberID, userID)
	subject, err := authz.NewMemberSubject(tenantID, memberID)
	mustImportFixture(t, err)
	other, err := authz.NewMemberSubject(tenantID, "observer")
	mustImportFixture(t, err)
	actor := Actor{Subject: subject, RequestID: "import-domain-request"}

	const revision = 7
	definition := ProjectDefinition{Types: []ProjectWorkItemType{{
		ID: typeID, Fields: map[string]Field{"cost": {ID: "cost", Name: "费用", Kind: "number", ValidateValue: func(json.RawMessage) error { return nil }}},
		FieldBindings: []importexportkit.FieldBinding{{FieldID: "cost"}},
	}}}
	requireScope := func(tx *sql.Tx, actor Actor, project string) {
		t.Helper()
		if tx == nil || actor.TenantID() != tenantID || project != projectID {
			t.Fatalf("unexpected transaction scope for %s/%s", actor.TenantID(), project)
		}
	}
	var authorizedTx *sql.Tx
	service := NewService(platformdb.NewTxManager(db), Collaborators{
		CellRules:                 CellRules{NormalizeTitle: func(value string) (string, error) { return strings.TrimSpace(value), nil }},
		RejectAutomationExecution: func(context.Context, Actor) error { return nil },
		AuthorizeRecordForm: func(_ context.Context, tx *sql.Tx, actor Actor, project string) (int64, error) {
			requireScope(tx, actor, project)
			authorizedTx = tx
			return revision, nil
		},
		LoadAccess: func(_ context.Context, tx *sql.Tx, actor Actor, project string) (recordAccess, error) {
			requireScope(tx, actor, project)
			if tx != authorizedTx {
				t.Fatal("project checks left the import transaction")
			}
			return recordAccess{
				CheckCreatable: func(_ context.Context, id string) error {
					if id != typeID {
						t.Fatalf("unexpected creatable type %q", id)
					}
					return nil
				},
				Definition: func(_ context.Context, rev int64, targetType string) (ProjectDefinition, error) {
					if rev != revision || targetType != typeID {
						t.Fatalf("unexpected project revision %d and type %s", rev, targetType)
					}
					return definition, nil
				},
				AllowsField:     func(context.Context, string, Field, bool) (bool, error) { return true, nil },
				CanReadPeerType: func(context.Context, ProjectWorkItemType) (bool, error) { return true, nil },
				MissingRequiredFormFields: func(context.Context, int64, string, map[string]json.RawMessage) ([]string, error) {
					return nil, nil
				},
				PrepareCreation: func(_ context.Context, rev int64, input CreateRecordInput) (Record, error) {
					if rev != revision || input.TypeID != typeID || input.Title != "Valid" || string(input.Values["cost"]) != "15" {
						t.Fatalf("unexpected creation input at %d: %+v", rev, input)
					}
					return Record{TypeID: input.TypeID, Values: input.Values}, nil
				},
			}, nil
		},
		LoadMemberDirectory: func(_ context.Context, tx *sql.Tx, tenant, project string) ([]importexportkit.Member, error) {
			if tx != authorizedTx || tenant != tenantID || project != projectID {
				t.Fatal("member directory left the import transaction scope")
			}
			return nil, nil
		},
	})

	template, err := service.RecordImportTemplate(ctx, actor, projectID, typeID, RecordImportFormatCSV)
	mustImportFixture(t, err)
	if template.ContentType != RecordImportContentTypeCSV || !strings.Contains(string(template.Content), "cost") {
		t.Fatalf("expected CSV template with current schema, got %s", template.Content)
	}

	session, err := service.CreateRecordImport(ctx, actor, projectID, CreateRecordImportInput{
		TypeID: typeID, FileName: "import.csv", Content: strings.NewReader("__title,cost\n名称,费用\nValid,15\nInvalid,nope\n"),
	})
	mustImportFixture(t, err)
	if !ValidRecordImportID(session.ID) || session.TotalRows != 2 || session.Status != RecordImportStatusPending {
		t.Fatalf("unexpected persisted session: %+v", session)
	}
	_, err = service.RecordImport(ctx, Actor{Subject: other}, projectID, session.ID)
	assertImportError(t, err, 404, "record_import_not_found")

	mapped, err := service.UpdateRecordImportMapping(ctx, actor, projectID, session.ID, UpdateRecordImportMappingInput{
		ExpectedMappingRevision: &session.MappingRevision,
		Columns:                 []RecordImportColumnMappingInput{{Index: 1, Target: "cost"}},
	})
	mustImportFixture(t, err)
	if mapped.MappingRevision != 2 || mapped.Columns[1].Target != "cost" {
		t.Fatalf("unexpected saved mapping: %+v", mapped)
	}

	preview, err := service.PreviewRecordImport(ctx, actor, projectID, session.ID)
	mustImportFixture(t, err)
	if preview.CreatableRows != 1 || preview.ErrorRows != 1 || len(preview.RowErrors) != 1 ||
		preview.RowErrors[0].RowNumber != 4 || preview.RowErrors[0].Column != "cost" || len(preview.PreviewHash) != 64 {
		t.Fatalf("unexpected preview: %+v", preview)
	}
	read, err := service.RecordImport(ctx, actor, projectID, session.ID)
	mustImportFixture(t, err)
	if read.PreviewHash != preview.PreviewHash || read.MappingRevision != mapped.MappingRevision || read.ErrorRows != preview.ErrorRows {
		t.Fatalf("unexpected reloaded preview: %+v", read)
	}

	report, err := service.RecordImportErrors(ctx, actor, projectID, session.ID, RecordImportFormatCSV)
	mustImportFixture(t, err)
	rows, err := csv.NewReader(strings.NewReader(string(report.Content))).ReadAll()
	mustImportFixture(t, err)
	if len(rows) != 3 || len(rows[0]) != 3 || rows[0][2] != importColError ||
		rows[2][0] != "Invalid" || rows[2][1] != "nope" || rows[2][2] == "" {
		t.Fatalf("expected only the invalid row and its error in %v", rows)
	}
}

func openImportExportTestDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv("ONES_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set ONES_TEST_DATABASE_URL to enable ImportExport PostgreSQL integration tests")
	}
	cfg, err := pgx.ParseConfig(dsn)
	mustImportFixture(t, err)
	admin := stdlib.OpenDB(*cfg.Copy())
	t.Cleanup(func() { _ = admin.Close() })

	id, err := platformid.NewString()
	mustImportFixture(t, err)
	schema := pgx.Identifier{"ones_importexport_" + strings.ReplaceAll(id, "-", "")}.Sanitize()
	execImportFixture(t, admin, `CREATE SCHEMA `+schema)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if _, err := admin.ExecContext(ctx, `DROP SCHEMA `+schema+` CASCADE`); err != nil {
			t.Errorf("drop isolated ImportExport schema: %v", err)
		}
	})
	if cfg.RuntimeParams == nil {
		cfg.RuntimeParams = make(map[string]string)
	}
	cfg.RuntimeParams["search_path"] = schema + ",extensions,public"
	db := stdlib.OpenDB(*cfg)
	t.Cleanup(func() { _ = db.Close() })

	baseline, err := os.ReadFile(filepath.Join("..", "..", "store", "migrations", "0001_baseline.sql"))
	mustImportFixture(t, err)
	tx, err := db.BeginTx(t.Context(), nil)
	mustImportFixture(t, err)
	defer tx.Rollback()
	// Match the migration lock used by other tests that may initialize shared extensions.
	_, err = tx.ExecContext(t.Context(), `SELECT pg_advisory_xact_lock(49464612282)`)
	mustImportFixture(t, err)
	_, err = tx.ExecContext(t.Context(), `CREATE TABLE schema_migrations (
		name text PRIMARY KEY, checksum text NOT NULL, applied_at timestamptz NOT NULL DEFAULT now()
	)`)
	mustImportFixture(t, err)
	_, err = tx.ExecContext(t.Context(), string(baseline))
	mustImportFixture(t, err)
	_, err = tx.ExecContext(t.Context(), `INSERT INTO schema_migrations (name,checksum) VALUES ($1,$2)`,
		"0001_baseline.sql", fmt.Sprintf("%x", sha256.Sum256(baseline)))
	mustImportFixture(t, err)
	mustImportFixture(t, tx.Commit())
	return db
}

func mustImportFixture(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func execImportFixture(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	_, err := db.ExecContext(t.Context(), query, args...)
	mustImportFixture(t, err)
}
