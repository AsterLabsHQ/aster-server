package server_test

import (
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
)

func TestSearchTrigramSchemaIsolationOnPostgres(t *testing.T) {
	for range 2 {
		t.Run("independent app schema", func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			db := openViewIntegrationDB(t, ctx)

			var namespace string
			var isolatedPath bool
			var chineseTrigrams int
			must(t, db.QueryRowContext(ctx, `SELECT namespace.nspname,
				pg_catalog.current_schemas(false) = ARRAY[pg_catalog.current_schema()],
				cardinality(extensions.show_trgm('接口评审'))
				FROM pg_catalog.pg_extension extension
				JOIN pg_catalog.pg_namespace namespace ON namespace.oid = extension.extnamespace
				WHERE extension.extname = 'pg_trgm'`).Scan(&namespace, &isolatedPath, &chineseTrigrams))
			if namespace != "extensions" || !isolatedPath || chineseTrigrams < 3 {
				t.Fatalf("pg_trgm installed in %q, isolated search_path=%t, Chinese trigrams=%d",
					namespace, isolatedPath, chineseTrigrams)
			}

			tx, err := db.BeginTx(ctx, nil)
			must(t, err)
			t.Cleanup(func() { _ = tx.Rollback() })
			_, err = tx.ExecContext(ctx, `INSERT INTO search_documents
				(tenant_id, project_id, object_kind, object_id, fragment_kind, content)
				VALUES ($1, $2, 'view', 'trigram-index-probe', 'title', '工作项接口评审说明')`,
				schema.DemoTenantID, schema.DemoProjectID)
			must(t, err)
			_, err = tx.ExecContext(ctx, `SET LOCAL enable_seqscan = off`)
			must(t, err)
			rows, err := tx.QueryContext(ctx, `EXPLAIN (COSTS OFF)
				SELECT content FROM search_documents WHERE content LIKE '%接口评审%'`)
			must(t, err)
			var plan []string
			for rows.Next() {
				var line string
				must(t, rows.Scan(&line))
				plan = append(plan, line)
			}
			must(t, rows.Err())
			must(t, rows.Close())
			if !strings.Contains(strings.Join(plan, "\n"), "search_documents_content_trgm") {
				t.Fatalf("Chinese substring query does not use the trigram index: %v", plan)
			}

			var content string
			must(t, tx.QueryRowContext(ctx, `SELECT content FROM search_documents
				WHERE object_id = 'trigram-index-probe' AND content LIKE '%接口评审%'`).Scan(&content))
			if content != "工作项接口评审说明" {
				t.Fatalf("unexpected indexed content %q", content)
			}
		})
	}
}
