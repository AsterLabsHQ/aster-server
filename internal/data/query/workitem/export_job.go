package workitem

import (
	"context"
	"database/sql"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

var backgroundExportLimits = recordExportLimits{
	rows: workitemquery.MaxBackgroundExportRows, bytes: workitemquery.MaxBackgroundExportBytes,
	page: workitemquery.BackgroundExportPageSize, background: true,
}

// AuthorizeRecordExportsTx requires current read access to the project.
func AuthorizeRecordExportsTx(ctx context.Context, tx *sql.Tx, subject authz.Subject, projectID string) error {
	_, _, err := authorizeProjectRead(ctx, tx, workitemquery.Caller{Subject: subject}, projectID)
	return err
}

// CheckRecordExportTx normalizes the request of a background export and tests
// it against the current configuration, so that a wrong request fails at once.
func CheckRecordExportTx(ctx context.Context, tx *sql.Tx, subject authz.Subject, projectID string, input *workitemquery.RecordExportInput) error {
	query, _, err := normalizeRecordExport(input)
	if err != nil {
		return err
	}
	access, _, err := authorizeProjectRead(ctx, tx, workitemquery.Caller{Subject: subject}, projectID)
	if err != nil {
		return err
	}
	_, err = prepareProjectRecordQuery(ctx, access, query, false, true)
	return err
}

// RenderRecordExport writes the file of a background export with the member's
// current access, inside a single REPEATABLE READ snapshot.
func (s *Service) RenderRecordExport(ctx context.Context, subject authz.Subject, projectID string, input workitemquery.RecordExportInput, progress workitemquery.ExportProgress) (workitemquery.RecordExportFile, error) {
	if s == nil || s.tx == nil {
		return workitemquery.RecordExportFile{}, platformdb.ErrNilDB
	}
	query, _, err := normalizeRecordExport(&input)
	if err != nil {
		return workitemquery.RecordExportFile{}, err
	}
	limits := backgroundExportLimits
	limits.progress = progress
	var file workitemquery.RecordExportFile
	err = s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		access, revision, err := authorizeProjectRead(ctx, tx, workitemquery.Caller{Subject: subject}, projectID)
		if err != nil {
			return err
		}
		content, export, err := access.writeRecordExport(ctx, revision, query, input, limits)
		if err != nil {
			return err
		}
		hidden, err := access.hiddenExportFields(ctx, export.recordIDs, input.Columns)
		if err != nil {
			return err
		}
		file = workitemquery.RecordExportFile{Content: content, RecordIDs: export.recordIDs, HiddenFields: hidden}
		return nil
	})
	if err != nil {
		return workitemquery.RecordExportFile{}, err
	}
	return file, nil
}

// hiddenExportFields lists for each record the columns that stayed empty
// because the member may not read the field.
func (access readAccess) hiddenExportFields(ctx context.Context, recordIDs, columns []string) ([]string, error) {
	if access.admin || len(recordIDs) == 0 {
		return make([]string, len(recordIDs)), nil
	}
	fieldRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("field"), authzsql.Param(3), authzsql.Param(4))
	rows, err := access.tx.QueryContext(ctx, `SELECT COALESCE((
			SELECT string_agg(field.id, ',' ORDER BY field.id) FROM field_defs field
			WHERE (field.tenant_id, field.project_id, field.type_id) = (r.tenant_id, r.project_id, r.type_id)
				AND field.id = ANY($6::text[]) AND NOT `+fieldRead+`), '')
		FROM unnest($5::uuid[]) WITH ORDINALITY AS item(id, position)
		JOIN records r ON (r.tenant_id, r.project_id, r.id) = ($1, $2, item.id)
		ORDER BY item.position`,
		access.tenantID(), access.projectID, access.memberID(), access.admin, recordIDs, columns)
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, scanString)
}

// RecordExportReadableTx reports whether the member can still read the work
// items and fields of a file. Work items that were archived, deleted or moved
// to another project since then do not count.
func RecordExportReadableTx(ctx context.Context, tx *sql.Tx, subject authz.Subject, projectID string, columns []string, file workitemquery.RecordExportFile) (bool, error) {
	access, _, err := authorizeProjectRead(ctx, tx, workitemquery.Caller{Subject: subject}, projectID)
	if err != nil {
		return false, err
	}
	if access.admin || len(file.RecordIDs) == 0 {
		return true, nil
	}
	visible := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Param(4), authzsql.Active)
	exportGrant := authzsql.ExportAllowed(authzsql.Table("r"), authzsql.Param(3), authzsql.Param(4), authzsql.Param(8), authzsql.Param(9))
	fieldRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("field"), authzsql.Param(3), authzsql.Param(4))
	var lost bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM unnest($5::uuid[], $6::text[]) AS item(id, hidden)
		JOIN records r ON (r.tenant_id, r.project_id, r.id) = ($1, $2, item.id)
		WHERE r.deleted_at IS NULL AND r.archived_at IS NULL AND NOT (`+visible+` AND `+exportGrant+` AND NOT EXISTS (
			SELECT 1 FROM field_defs field
			WHERE (field.tenant_id, field.project_id, field.type_id) = (r.tenant_id, r.project_id, r.type_id)
				AND field.id = ANY($7::text[]) AND NOT `+fieldRead+`
				AND field.id <> ALL (string_to_array(item.hidden, ',')))))`,
		access.tenantID(), access.projectID, access.memberID(), access.admin, file.RecordIDs, file.HiddenFields, columns,
		access.isApplication(), access.projectEditor).Scan(&lost)
	return !lost, err
}
