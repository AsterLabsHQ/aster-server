package search

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"strings"

	searchmodel "github.com/AsterLabsHQ/aster-server/internal/biz/search/model"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/searchtext"
)

const (
	recordSearchTextFieldKinds = "('text','rich_text')"
	recordSearchFieldKinds     = "('text','rich_text','attachment')"
	attachmentFieldKind        = "attachment"
	searchDocumentBatchSize    = 256
)

func recordSearchKey(tenantID, projectID, recordID, fragmentKind, fragmentID string) searchDocumentKey {
	return searchDocumentKey{
		tenantID: tenantID, projectID: projectID, objectKind: "work_item", objectID: recordID,
		fragmentKind: fragmentKind, fragmentID: fragmentID,
	}
}

type recordTextField struct{ typeID, id string }

// The same field ID can have different bindings across work-item types.
func loadRecordTextFields(ctx context.Context, tx *sql.Tx, tenantID, projectID string, changes []searchmodel.RecordTextInput) (map[recordTextField]string, error) {
	var typeIDs, ids []string
	seen := make(map[recordTextField]bool)
	for _, change := range changes {
		for _, id := range change.FieldIDs {
			field := recordTextField{change.TypeID, id}
			if !seen[field] {
				seen[field] = true
				typeIDs, ids = append(typeIDs, change.TypeID), append(ids, id)
			}
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT type_id,id,kind FROM field_defs
		WHERE (tenant_id,project_id)=($1,$2) AND (type_id,id) IN (SELECT * FROM unnest($3::text[],$4::text[]))
		AND kind IN `+recordSearchFieldKinds, tenantID, projectID, typeIDs, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	kinds := make(map[recordTextField]string, len(ids))
	for rows.Next() {
		var field recordTextField
		var kind string
		if err := rows.Scan(&field.typeID, &field.id, &kind); err != nil {
			return nil, err
		}
		kinds[field] = kind
	}
	return kinds, rows.Err()
}

func loadRecordFileNames(ctx context.Context, tx *sql.Tx, tenantID, projectID string,
	changes []searchmodel.RecordTextInput, kinds map[recordTextField]string,
) (map[string]string, error) {
	var ids []string
	for _, change := range changes {
		for _, id := range change.FieldIDs {
			raw, present := change.Values[id]
			if !present || kinds[recordTextField{change.TypeID, id}] != attachmentFieldKind {
				continue
			}
			var files []string
			if err := json.Unmarshal(raw, &files); err != nil {
				return nil, err
			}
			ids = append(ids, files...)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT id::text,original_name FROM file_uploads
		WHERE (tenant_id,project_id)=($1,$2) AND id=ANY($3::uuid[])`, tenantID, projectID, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	names := make(map[string]string, len(ids))
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, err
		}
		names[id] = name
	}
	return names, rows.Err()
}

// Preserve the single-write order without sorting the caller's history fields.
func appendRecordTextDocuments(documents []searchDocumentWrite, tenantID, projectID string,
	change searchmodel.RecordTextInput, kinds map[recordTextField]string, fileNames map[string]string,
) ([]searchDocumentWrite, error) {
	if change.TitleChanged {
		documents = append(documents, searchDocumentWrite{
			key: recordSearchKey(tenantID, projectID, change.ID, "title", ""), raw: change.Title,
		})
	}
	ids := slices.Clone(change.FieldIDs)
	slices.Sort(ids)
	for _, id := range slices.Compact(ids) {
		kind, indexed := kinds[recordTextField{change.TypeID, id}]
		if !indexed {
			continue
		}
		document := searchDocumentWrite{key: recordSearchKey(tenantID, projectID, change.ID, "description", id), rich: kind == "rich_text"}
		// Empty or cleared values are represented by an absent fragment.
		if raw, present := change.Values[id]; present {
			var files []string
			target := any(&document.raw)
			if kind == attachmentFieldKind {
				target = &files
			}
			if err := json.Unmarshal(raw, target); err != nil {
				return nil, err
			}
			for i, file := range files {
				files[i] = fileNames[file]
			}
			document.fileNames = strings.Join(files, "\n")
		}
		documents = append(documents, document)
	}
	return documents, nil
}

// Search queries apply permissions and lifecycle filters to the source row.
func syncRecordSearchTexts(ctx context.Context, tx *sql.Tx, tenantID, projectID string, changes []searchmodel.RecordTextInput) error {
	kinds, err := loadRecordTextFields(ctx, tx, tenantID, projectID, changes)
	if err != nil {
		return err
	}
	fileNames, err := loadRecordFileNames(ctx, tx, tenantID, projectID, changes, kinds)
	if err != nil {
		return err
	}
	var documents []searchDocumentWrite
	for _, change := range changes {
		documents, err = appendRecordTextDocuments(documents, tenantID, projectID, change, kinds, fileNames)
		if err != nil {
			return err
		}
		for len(documents) >= searchDocumentBatchSize {
			if err := upsertSearchDocuments(ctx, tx, documents[:searchDocumentBatchSize]); err != nil {
				return err
			}
			documents = documents[searchDocumentBatchSize:]
		}
	}
	return upsertSearchDocuments(ctx, tx, documents)
}

func syncRecordCommentSearchDocument(ctx context.Context, tx *sql.Tx, tenantID, projectID string,
	comment searchmodel.RecordCommentInput,
) error {
	key := recordSearchKey(tenantID, projectID, comment.RecordID, "comment", comment.CommentID)
	return upsertSearchDocuments(ctx, tx, []searchDocumentWrite{{
		key: key, raw: comment.Body, rich: comment.Body != "", fileNames: strings.Join(comment.FileNames, "\n"),
	}})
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
	var after searchDocumentKey
	for {
		rows, err := tx.QueryContext(ctx, `WITH selected AS MATERIALIZED (
			SELECT r.tenant_id,r.project_id,r.id,r.type_id,r.title,r.attributes FROM records r
			WHERE (r.tenant_id,r.project_id)=($1,$2) AND r.id=ANY($3::uuid[]) AND r.deleted_at IS NULL
		), indexed_values AS MATERIALIZED (
			SELECT r.id AS record_id,r.type_id,attribute.field_id
			FROM selected r CROSS JOIN LATERAL jsonb_each(r.attributes) AS attribute(field_id,value)
			WHERE jsonb_typeof(attribute.value) IN ('string','array')
		), fields AS MATERIALIZED (
			SELECT candidate.type_id,candidate.field_id,COALESCE(current_field.kind,retained.kind) AS kind
			FROM (SELECT DISTINCT value.type_id,value.field_id FROM indexed_values value) candidate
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
		), fragments(record_id,kind,id,raw,rich,file_names) AS (
			SELECT r.id,'title'::text,''::text,r.title,false,'' FROM selected r
			UNION ALL
			SELECT r.id,'description',value.field_id,r.attributes->>value.field_id,field.kind='rich_text',''
			FROM indexed_values value JOIN fields field USING (type_id,field_id)
			JOIN selected r ON r.id=value.record_id
			WHERE field.kind IN `+recordSearchTextFieldKinds+` AND jsonb_typeof(r.attributes->value.field_id)='string'
			UNION ALL
			SELECT r.id,'description',value.field_id,'',false,`+searchtext.FieldFileNames+`
			FROM indexed_values value JOIN fields field USING (type_id,field_id)
			JOIN selected r ON r.id=value.record_id
			CROSS JOIN LATERAL (SELECT r.attributes->value.field_id AS value) attachment
			WHERE field.kind='attachment' AND jsonb_typeof(attachment.value)='array'
			UNION ALL
			SELECT r.id,'comment',comment.id::text,comment.body,true,`+searchtext.CommentFileNames+` FROM selected r
			JOIN record_comments comment ON (comment.tenant_id,comment.project_id,comment.record_id)=($1,$2,r.id)
			WHERE comment.deleted_at IS NULL
		)
		SELECT fragment.record_id,fragment.kind,fragment.id,fragment.raw,fragment.rich,COALESCE(fragment.file_names,'') FROM fragments fragment
		WHERE ($4='' OR (fragment.record_id,fragment.kind COLLATE "C",fragment.id COLLATE "C")>
			(NULLIF($4,'')::uuid,$5::text COLLATE "C",$6::text COLLATE "C"))
		ORDER BY fragment.record_id,fragment.kind COLLATE "C",fragment.id COLLATE "C" LIMIT $7`,
			tenantID, projectID, recordIDs, after.objectID, after.fragmentKind, after.fragmentID, searchDocumentBatchSize)
		if err != nil {
			return err
		}
		documents, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (searchDocumentWrite, error) {
			document := searchDocumentWrite{key: recordSearchKey(tenantID, projectID, "", "", "")}
			err := row.Scan(&document.key.objectID, &document.key.fragmentKind, &document.key.fragmentID, &document.raw, &document.rich, &document.fileNames)
			return document, err
		})
		if err != nil {
			return err
		}
		if err := upsertSearchDocuments(ctx, tx, documents); err != nil {
			return err
		}
		if len(documents) < searchDocumentBatchSize {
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
