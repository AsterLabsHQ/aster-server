package workitem

import (
	"context"
	"database/sql"
	"maps"
	"slices"
	"strings"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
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

// Linked items have no saved access proof for the download check.
func linkedExportColumn(id string) bool {
	return id == workitemquery.ColParent || strings.HasPrefix(id, workitemquery.RelationColPrefix) ||
		strings.HasPrefix(id, workitemquery.RelationReversePrefix) || strings.HasPrefix(id, workitemquery.CrossSpaceColPrefix)
}

func normalizeBackgroundExport(input *workitemquery.RecordExportInput) (workitemquery.RecordQueryInput, error) {
	query, _, err := normalizeRecordExport(input)
	if err == nil && slices.ContainsFunc(input.Columns, linkedExportColumn) {
		return workitemquery.RecordQueryInput{}, errs.Invalid("invalid_record_export", "后台导出不支持父工作项和关联工作项列，请移除这些列或直接导出")
	}
	return query, err
}

// CheckRecordExportTx rejects invalid requests before they enter the queue.
func CheckRecordExportTx(ctx context.Context, tx *sql.Tx, subject authz.Subject, projectID string, input *workitemquery.RecordExportInput) error {
	query, err := normalizeBackgroundExport(input)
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
	query, err := normalizeBackgroundExport(&input)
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
		fields, err := access.exportedFields(ctx, input.Columns)
		if err != nil {
			return err
		}
		hidden, err := access.hiddenExportFields(ctx, export.recordIDs, fields)
		if err != nil {
			return err
		}
		file = workitemquery.RecordExportFile{Content: content, RecordIDs: export.recordIDs, Fields: fields, HiddenFields: hidden}
		return nil
	})
	if err != nil {
		return workitemquery.RecordExportFile{}, err
	}
	return file, nil
}

// exportedFields adds the fields that the formulas among the columns read,
// because a computed value tells about them.
func (access readAccess) exportedFields(ctx context.Context, columns []string) ([]string, error) {
	kinds, _, err := access.prepareFormulaProjection(ctx, &columns)
	if err != nil {
		return nil, err
	}
	fields := slices.Clone(columns)
	for _, kind := range kinds {
		byID := indexBy(kind, func(field fieldDef) string { return field.ID })
		visited := make(map[string]bool)
		var visit func(string) bool
		visit = func(id string) bool {
			if !visited[id] {
				visited[id] = true
				if formula := byID[id].Formula; formula != nil {
					walkFormulaFields(formula.Expression, visit)
				}
			}
			return true
		}
		for _, column := range columns {
			visit(column)
		}
		fields = slices.AppendSeq(fields, maps.Keys(visited))
	}
	slices.Sort(fields)
	return slices.Compact(fields), nil
}

// hiddenExportFields lists for each record the fields that the member may not
// read, whose columns therefore stayed empty.
func (access readAccess) hiddenExportFields(ctx context.Context, recordIDs, fields []string) ([]string, error) {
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
		access.tenantID(), access.projectID, access.memberID(), access.admin, recordIDs, fields)
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, scanString)
}

// RecordExportReadableTx requires a current match for every saved row, even for admins.
func RecordExportReadableTx(ctx context.Context, tx *sql.Tx, subject authz.Subject, projectID string, file workitemquery.RecordExportFile) (bool, error) {
	access, _, err := authorizeProjectRead(ctx, tx, workitemquery.Caller{Subject: subject}, projectID)
	if err != nil {
		return false, err
	}
	if len(file.Fields) == 0 || len(file.RecordIDs) != len(file.HiddenFields) || slices.ContainsFunc(file.Fields, linkedExportColumn) {
		return false, nil
	}
	if len(file.RecordIDs) == 0 {
		return true, nil
	}
	visible := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Param(4), authzsql.Active)
	exportGrant := authzsql.ExportAllowed(authzsql.Table("r"), authzsql.Param(3), authzsql.Param(4), authzsql.Param(8), authzsql.Param(9))
	fieldRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("field"), authzsql.Param(3), authzsql.Param(4))
	var readable bool
	err = tx.QueryRowContext(ctx, `SELECT count(*) = cardinality($5::uuid[])
		FROM unnest($5::uuid[], $6::text[]) AS item(id, hidden)
		JOIN records r ON (r.tenant_id, r.project_id, r.id) = ($1, $2, item.id)
		WHERE `+visible+` AND `+exportGrant+` AND NOT EXISTS (
			SELECT 1 FROM field_defs field
			WHERE (field.tenant_id, field.project_id, field.type_id) = (r.tenant_id, r.project_id, r.type_id)
				AND field.id = ANY($7::text[]) AND NOT `+fieldRead+`
				AND field.id <> ALL (string_to_array(item.hidden, ',')))`,
		access.tenantID(), access.projectID, access.memberID(), access.admin, file.RecordIDs, file.HiddenFields, file.Fields,
		access.isApplication(), access.projectEditor).Scan(&readable)
	return readable, err
}
