package search

import (
	"context"
	"database/sql"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/authzsql"
)

// Every candidate source, including the remaining-tier probe and count-only
// queries, resolves the exact record/version pair and the live system field.
// Keep it inlineable so PostgreSQL can still use the trigram index.
const sqlVersionDocs = `, accessible_documents AS NOT MATERIALIZED (
    SELECT doc.* FROM search_documents doc
    WHERE doc.fragment_kind NOT IN ('version_filename','version_description')
        OR EXISTS (
            SELECT 1 FROM record_versions v
            JOIN records r ON (r.tenant_id,r.project_id,r.id)=(v.tenant_id,v.project_id,v.record_id)
            JOIN search_projects p ON (p.tenant_id,p.id)=(v.tenant_id,v.project_id)
            JOIN entity_types t ON (t.tenant_id,t.project_id,t.id)=(r.tenant_id,r.project_id,r.type_id)
            JOIN field_defs f ON (f.tenant_id,f.project_id,f.type_id)=(t.tenant_id,t.project_id,t.id)
            WHERE (v.tenant_id,v.project_id,v.id)=(doc.tenant_id,doc.project_id,
                CASE WHEN pg_input_is_valid(doc.fragment_id,'uuid') THEN doc.fragment_id::uuid END)
                AND v.record_id::text=doc.object_id AND doc.object_kind='work_item'
                AND t.versioned_media AND f.id='sys_media_versions' AND f.kind='media_versions'
                AND r.deleted_at IS NULL AND r.archived_at IS NULL AND `

const sqlVersionDocsApp = sqlVersionDocs + `
    project_public_record_allows(r.tenant_id,r.project_id,r.id,r.created_by_member_id,r.attributes,
        t.visibility,t.read_group_ids,t.visibility_rules)
    AND project_public_field_allows(f.read_role_ids,f.read_group_ids)))`

// Resolve title and body overlaps in one query for the authorized page. Keep
// the title's rank and snippet when it won. Break ties between version
// fragments by exact/prefix/substring relevance, then by version number.
const sqlVersionDetails = `
    SELECT DISTINCT ON (page.ordinal) page.ordinal, v.id,v.version_no,doc.content,
        bool_or(doc.fragment_kind='version_filename') OVER hit,
        bool_or(doc.fragment_kind='version_description') OVER hit
    FROM unnest($3::text[],$4::text[]) WITH ORDINALITY AS page(project_id,record_id,ordinal)
    JOIN accessible_documents doc ON (doc.tenant_id,doc.project_id,doc.object_kind,doc.object_id)
        =($1,page.project_id,'work_item',page.record_id)
    JOIN record_versions v ON (v.tenant_id,v.project_id,v.record_id,v.id)=
        (doc.tenant_id,doc.project_id,page.record_id::uuid,
            CASE WHEN pg_input_is_valid(doc.fragment_id,'uuid') THEN doc.fragment_id::uuid END)
    WHERE doc.fragment_kind=ANY($5::text[]) AND doc.content LIKE $6 ESCAPE '!'
    WINDOW hit AS (PARTITION BY page.ordinal)
    ORDER BY page.ordinal,(doc.content=$7) DESC,(doc.content LIKE $8 ESCAPE '!') DESC,
        v.version_no DESC,doc.fragment_kind COLLATE "C"`

func projectVersionMatches(ctx context.Context, tx *sql.Tx, subject authz.Subject, application bool,
	rows []searchPageRow, scopes []string, contains, exact, prefix string) error {
	if len(rows) == 0 || len(scopes) == 0 {
		return nil
	}
	projects := make([]string, len(rows))
	records := make([]string, len(rows))
	for i, row := range rows {
		projects[i], records[i] = row.ProjectID, row.ID
	}
	var hits *sql.Rows
	var err error
	if application {
		hits, err = tx.QueryContext(ctx, sqlScopesAppUnfiltered+sqlVersionDocsApp+sqlVersionDetails, subject.TenantID(),
			subject.InstallationID(), projects, records, scopes, contains, exact, prefix)
	} else {
		docs := sqlVersionDocs + authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(2), authzsql.Ref("p.admin"), authzsql.Active) +
			" AND " + authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("f"), authzsql.Param(2), authzsql.Ref("p.admin")) + "))"
		hits, err = tx.QueryContext(ctx, sqlScopesMemberUnfiltered+docs+sqlVersionDetails, subject.TenantID(),
			subject.MemberID(), projects, records, scopes, contains, exact, prefix)
	}
	if err != nil {
		return err
	}
	defer hits.Close()
	for hits.Next() {
		var ordinal int
		var id, content string
		var number int64
		var filename, description bool
		if err := hits.Scan(&ordinal, &id, &number, &content, &filename, &description); err != nil {
			return err
		}
		row := &rows[ordinal-1]
		row.VersionID, row.VersionNo = id, number
		row.FilenameMatched, row.VersionDescriptionMatched = filename, description
		if !row.TitleMatched {
			row.Content = content
		}
	}
	return hits.Err()
}
