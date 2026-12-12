package search

import (
	"context"
	"database/sql"
	"encoding/json"

	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/searchkit"
)

const recordSearchTextFieldKinds = "('text','rich_text')"

func recordSearchKey(tenantID, projectID, recordID, fragmentKind, fragmentID string) searchDocumentKey {
	return searchDocumentKey{
		tenantID: tenantID, projectID: projectID, objectKind: "work_item", objectID: recordID,
		fragmentKind: fragmentKind, fragmentID: fragmentID,
	}
}

// Index only source text. Search queries apply the current record, field and
// project permissions and read lifecycle state from the source row.
func syncRecordSearchText(ctx context.Context, tx *sql.Tx, tenantID, projectID string,
	record searchkit.RecordTextInput, titleChanged bool, fieldIDs []string,
) error {
	if !titleChanged && len(fieldIDs) == 0 {
		return nil
	}
	documents := make([]searchDocumentWrite, 0, len(fieldIDs)+1)
	if titleChanged {
		documents = append(documents, searchDocumentWrite{
			key: recordSearchKey(tenantID, projectID, record.ID, "title", ""), raw: record.Title,
		})
	}
	if len(fieldIDs) > 0 {
		rows, err := tx.QueryContext(ctx, `SELECT id,kind='rich_text' FROM field_defs
			WHERE (tenant_id,project_id,type_id)=($1,$2,$3) AND id=ANY($4::text[])
			AND kind IN `+recordSearchTextFieldKinds+` ORDER BY id COLLATE "C"`,
			tenantID, projectID, record.TypeID, fieldIDs)
		if err != nil {
			return err
		}
		fields, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (searchDocumentWrite, error) {
			document := searchDocumentWrite{key: recordSearchKey(tenantID, projectID, record.ID, "description", "")}
			err := row.Scan(&document.key.fragmentID, &document.rich)
			return document, err
		})
		if err != nil {
			return err
		}
		for _, field := range fields {
			// Empty or cleared values are represented by an absent fragment.
			if raw, present := record.Values[field.key.fragmentID]; present {
				if err := json.Unmarshal(raw, &field.raw); err != nil {
					return err
				}
			}
			documents = append(documents, field)
		}
	}
	return upsertSearchDocuments(ctx, tx, documents)
}

func syncRecordCommentSearchDocument(ctx context.Context, tx *sql.Tx, tenantID, projectID string,
	comment searchkit.RecordCommentInput,
) error {
	key := recordSearchKey(tenantID, projectID, comment.RecordID, "comment", comment.CommentID)
	return upsertSearchDocument(ctx, tx, key, comment.Body, comment.Body != "")
}

func (documentWriter) SyncRecordVersion(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, versionID string) error {
	var name, description string
	err := tx.QueryRowContext(ctx, `SELECT u.original_name,v.description FROM record_versions v
		JOIN file_uploads u ON (u.tenant_id,u.project_id,u.id)=(v.tenant_id,v.project_id,v.file_id)
		WHERE (v.tenant_id,v.project_id,v.record_id,v.id)=($1,$2,$3,$4) AND u.state='committed'`,
		tenantID, projectID, recordID, versionID).Scan(&name, &description)
	if err != nil {
		return err
	}
	return upsertSearchDocuments(ctx, tx, []searchDocumentWrite{
		{key: recordSearchKey(tenantID, projectID, recordID, "version_filename", versionID), raw: name},
		{key: recordSearchKey(tenantID, projectID, recordID, "version_description", versionID), raw: description},
	})
}

func removeRecordSearchDocuments(ctx context.Context, tx *sql.Tx, tenantID, projectID string, recordIDs []string) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM search_documents
		WHERE (tenant_id,project_id,object_kind)=($1,$2,'work_item') AND object_id=ANY($3::text[])`,
		tenantID, projectID, recordIDs)
	return err
}

// The caller holds the project write lock when concurrent changes are
// possible. Bound both the number of source records and returned fragments.
// Unbound values retain their latest published type so compatible rebinds
// need no write. Reads still require a current field binding.
func syncRecordSearchDocumentsBatch(ctx context.Context, tx *sql.Tx, tenantID, projectID string, recordIDs []string) error {
	if len(recordIDs) == 0 {
		return nil
	}
	if err := removeRecordSearchDocuments(ctx, tx, tenantID, projectID, recordIDs); err != nil {
		return err
	}
	const fragmentBatchSize = 256
	var after searchDocumentKey
	for {
		rows, err := tx.QueryContext(ctx, `WITH selected AS MATERIALIZED (
			SELECT r.id,r.type_id,r.title,r.attributes FROM records r
			WHERE (r.tenant_id,r.project_id)=($1,$2) AND r.id=ANY($3::uuid[]) AND r.deleted_at IS NULL
		), string_values AS MATERIALIZED (
			SELECT r.id AS record_id,r.type_id,attribute.field_id
			FROM selected r CROSS JOIN LATERAL jsonb_each(r.attributes) AS attribute(field_id,value)
			WHERE jsonb_typeof(attribute.value)='string'
		), fields AS MATERIALIZED (
			SELECT candidate.type_id,candidate.field_id,COALESCE(current_field.kind,retained.kind) AS kind
			FROM (SELECT DISTINCT value.type_id,value.field_id FROM string_values value) candidate
			LEFT JOIN field_defs current_field
				ON (current_field.tenant_id,current_field.project_id,current_field.type_id,current_field.id)
				=($1,$2,candidate.type_id,candidate.field_id)
			LEFT JOIN LATERAL (
				SELECT historical_field.item->>'kind' AS kind
				FROM project_config_revisions config
				CROSS JOIN LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(config.snapshot->'types')='array'
					THEN config.snapshot->'types' ELSE '[]'::jsonb END) AS historical_type(item)
				CROSS JOIN LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(historical_type.item->'fields')='array'
					THEN historical_type.item->'fields' ELSE '[]'::jsonb END) AS historical_field(item)
				WHERE current_field.id IS NULL AND (config.tenant_id,config.project_id)=($1,$2)
					AND historical_type.item->>'id'=candidate.type_id AND historical_field.item->>'id'=candidate.field_id
				ORDER BY config.revision DESC LIMIT 1
			) retained ON true
		), fragments(record_id,kind,id,raw,rich) AS (
			SELECT r.id,'title'::text,''::text,r.title,false FROM selected r
			UNION ALL
			SELECT r.id,'description',value.field_id,r.attributes->>value.field_id,field.kind='rich_text'
			FROM string_values value JOIN fields field USING (type_id,field_id)
			JOIN selected r ON r.id=value.record_id
			WHERE field.kind IN `+recordSearchTextFieldKinds+`
			UNION ALL
			SELECT r.id,'comment',comment.id::text,comment.body,true FROM selected r
			JOIN record_comments comment ON (comment.tenant_id,comment.project_id,comment.record_id)=($1,$2,r.id)
			WHERE comment.deleted_at IS NULL
			UNION ALL
			SELECT r.id,part.kind,v.id::text,part.content,false FROM selected r
			JOIN record_versions v ON (v.tenant_id,v.project_id,v.record_id)=($1,$2,r.id)
			JOIN file_uploads u ON (u.tenant_id,u.project_id,u.id)=(v.tenant_id,v.project_id,v.file_id)
			CROSS JOIN LATERAL (VALUES ('version_filename',u.original_name),('version_description',v.description)) part(kind,content)
			WHERE u.state='committed'
		)
		SELECT fragment.record_id,fragment.kind,fragment.id,fragment.raw,fragment.rich FROM fragments fragment
		WHERE ($4='' OR (fragment.record_id,fragment.kind COLLATE "C",fragment.id COLLATE "C")>
			(NULLIF($4,'')::uuid,$5::text COLLATE "C",$6::text COLLATE "C"))
		ORDER BY fragment.record_id,fragment.kind COLLATE "C",fragment.id COLLATE "C" LIMIT $7`,
			tenantID, projectID, recordIDs, after.objectID, after.fragmentKind, after.fragmentID, fragmentBatchSize)
		if err != nil {
			return err
		}
		documents, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (searchDocumentWrite, error) {
			document := searchDocumentWrite{key: recordSearchKey(tenantID, projectID, "", "", "")}
			err := row.Scan(&document.key.objectID, &document.key.fragmentKind, &document.key.fragmentID, &document.raw, &document.rich)
			return document, err
		})
		if err != nil {
			return err
		}
		if err := upsertSearchDocuments(ctx, tx, documents); err != nil {
			return err
		}
		if len(documents) < fragmentBatchSize {
			return nil
		}
		after = documents[len(documents)-1].key
	}
}

func seedDemoRecordSearchDocuments(ctx context.Context, tx *sql.Tx, tenantID, projectID string) error {
	rows, err := tx.QueryContext(ctx, `SELECT id FROM records
		WHERE (tenant_id,project_id)=($1,$2) ORDER BY id`, tenantID, projectID)
	if err != nil {
		return err
	}
	recordIDs, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	})
	if err != nil {
		return err
	}
	return syncRecordSearchDocumentsBatch(ctx, tx, tenantID, projectID, recordIDs)
}
