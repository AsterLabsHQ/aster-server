package workitem

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

func (plan crossProjectRecordSortSource) queryAnchorRowLight(ctx context.Context, recordID string) (crossProjectRecordSortCandidate, bool, error) {
	access := plan.source.plan.access
	tenantID, projectID := access.tenantID(), access.projectID
	memberID, admin := access.memberID(), access.admin
	typeIDs := sliceOrEmpty(plan.source.plan.typeIDs)
	statusIDs := sliceOrEmpty(plan.source.plan.statusIDs)

	visible := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Param(4), authzsql.Active)
	filterRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("filter_field"), authzsql.Param(3), authzsql.Param(4))
	portableRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("portable_field"), authzsql.Param(3), authzsql.Param(4))
	sortRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("sort_field"), authzsql.Param(3), authzsql.Param(4))

	commonPred := visible +
		` AND (cardinality($6::text[]) = 0 OR r.type_id = ANY($6::text[]))` +
		` AND (cardinality($7::text[]) = 0 OR r.status = ANY($7::text[]))` +
		` AND (` + sqlCriteriaLight + `)` +
		` AND r.id = $12::uuid`
	flatLocalPred := ` AND NOT EXISTS (SELECT 1 FROM filter_nodes n WHERE NOT ((` + sqlFilterValueMatchR + `) AND ($4::boolean OR n.part = 'property' OR EXISTS (
		SELECT 1 FROM field_defs filter_field
		WHERE (filter_field.tenant_id, filter_field.project_id, filter_field.type_id, filter_field.id) = (r.tenant_id, r.project_id, r.type_id, n.field_id)
		  AND (` + filterRead + `)))))`
	flatPortableScalarPred := ` AND ` + sqlPortableFlatFieldHead + portableRead + `) AND (` + sqlPortableScalarMatch + `)))`
	flatPortableChoicePred := ` AND ` + sqlPortableFlatFieldHead + portableRead + sqlPortableFilterBodyOnly + `))`

	if plan.source.plan.hasPortableFlatChoice {
		if _, err := access.tx.ExecContext(ctx, `SET LOCAL jit = off`); err != nil {
			return crossProjectRecordSortCandidate{}, false, err
		}
	}
	var row *sql.Row
	switch plan.cast {
	case "numeric":
		body := sqlCrossProjectSortSelect + sqlCrossProjectSortValueNumeric + sqlCrossProjectSortFieldJoinLight + sortRead + sqlCrossProjectSortFieldClose + commonPred
		switch {
		case !plan.source.plan.hasPortableFilter && !plan.source.plan.hasFlatAnd:
			row = access.tx.QueryRowContext(ctx, body+` LIMIT $8`,
				tenantID, projectID, memberID, admin, plan.specJSON, typeIDs, statusIDs, 1, plan.sort.FieldKind, plan.defaultFieldKey, plan.typeFieldKeys, recordID)
		case !plan.source.plan.hasPortableFilter && plan.source.plan.hasFlatAnd:
			row = access.tx.QueryRowContext(ctx, `WITH `+sqlFilterNodesCTE+`$13::jsonb) AS el) `+body+flatLocalPred+` LIMIT $8`,
				tenantID, projectID, memberID, admin, plan.specJSON, typeIDs, statusIDs, 1, plan.sort.FieldKind, plan.defaultFieldKey, plan.typeFieldKeys, recordID, plan.filterJSON)
		case plan.source.plan.hasPortableFlatScalar && !plan.source.plan.hasFlatAnd:
			row = access.tx.QueryRowContext(ctx, `WITH `+sqlPortableNodesCTE+`$13::jsonb) AS el) `+body+flatPortableScalarPred+` LIMIT $8`,
				tenantID, projectID, memberID, admin, plan.specJSON, typeIDs, statusIDs, 1, plan.sort.FieldKind, plan.defaultFieldKey, plan.typeFieldKeys, recordID, plan.portableFlatJSON)
		case plan.source.plan.hasPortableFlatScalar && plan.source.plan.hasFlatAnd:
			row = access.tx.QueryRowContext(ctx, `WITH `+sqlPortableNodesCTE+`$13::jsonb) AS el), `+sqlFilterNodesCTE+`$14::jsonb) AS el) `+body+flatLocalPred+flatPortableScalarPred+` LIMIT $8`,
				tenantID, projectID, memberID, admin, plan.specJSON, typeIDs, statusIDs, 1, plan.sort.FieldKind, plan.defaultFieldKey, plan.typeFieldKeys, recordID, plan.portableFlatJSON, plan.filterJSON)
		case plan.source.plan.hasPortableFlatChoice && !plan.source.plan.hasFlatAnd:
			row = access.tx.QueryRowContext(ctx, `WITH `+sqlPortableNodesCTE+`$13::jsonb) AS el) `+body+flatPortableChoicePred+` LIMIT $8`,
				tenantID, projectID, memberID, admin, plan.specJSON, typeIDs, statusIDs, 1, plan.sort.FieldKind, plan.defaultFieldKey, plan.typeFieldKeys, recordID, plan.portableFlatJSON)
		default:
			row = access.tx.QueryRowContext(ctx, `WITH `+sqlPortableNodesCTE+`$13::jsonb) AS el), `+sqlFilterNodesCTE+`$14::jsonb) AS el) `+body+flatLocalPred+flatPortableChoicePred+` LIMIT $8`,
				tenantID, projectID, memberID, admin, plan.specJSON, typeIDs, statusIDs, 1, plan.sort.FieldKind, plan.defaultFieldKey, plan.typeFieldKeys, recordID, plan.portableFlatJSON, plan.filterJSON)
		}
	case "boolean":
		body := sqlCrossProjectSortSelect + sqlCrossProjectSortValueBool + sqlCrossProjectSortFieldJoinLight + sortRead + sqlCrossProjectSortFieldClose + commonPred
		switch {
		case !plan.source.plan.hasPortableFilter && !plan.source.plan.hasFlatAnd:
			row = access.tx.QueryRowContext(ctx, body+` LIMIT $8`,
				tenantID, projectID, memberID, admin, plan.specJSON, typeIDs, statusIDs, 1, plan.sort.FieldKind, plan.defaultFieldKey, plan.typeFieldKeys, recordID)
		case !plan.source.plan.hasPortableFilter && plan.source.plan.hasFlatAnd:
			row = access.tx.QueryRowContext(ctx, `WITH `+sqlFilterNodesCTE+`$13::jsonb) AS el) `+body+flatLocalPred+` LIMIT $8`,
				tenantID, projectID, memberID, admin, plan.specJSON, typeIDs, statusIDs, 1, plan.sort.FieldKind, plan.defaultFieldKey, plan.typeFieldKeys, recordID, plan.filterJSON)
		case plan.source.plan.hasPortableFlatScalar && !plan.source.plan.hasFlatAnd:
			row = access.tx.QueryRowContext(ctx, `WITH `+sqlPortableNodesCTE+`$13::jsonb) AS el) `+body+flatPortableScalarPred+` LIMIT $8`,
				tenantID, projectID, memberID, admin, plan.specJSON, typeIDs, statusIDs, 1, plan.sort.FieldKind, plan.defaultFieldKey, plan.typeFieldKeys, recordID, plan.portableFlatJSON)
		case plan.source.plan.hasPortableFlatScalar && plan.source.plan.hasFlatAnd:
			row = access.tx.QueryRowContext(ctx, `WITH `+sqlPortableNodesCTE+`$13::jsonb) AS el), `+sqlFilterNodesCTE+`$14::jsonb) AS el) `+body+flatLocalPred+flatPortableScalarPred+` LIMIT $8`,
				tenantID, projectID, memberID, admin, plan.specJSON, typeIDs, statusIDs, 1, plan.sort.FieldKind, plan.defaultFieldKey, plan.typeFieldKeys, recordID, plan.portableFlatJSON, plan.filterJSON)
		case plan.source.plan.hasPortableFlatChoice && !plan.source.plan.hasFlatAnd:
			row = access.tx.QueryRowContext(ctx, `WITH `+sqlPortableNodesCTE+`$13::jsonb) AS el) `+body+flatPortableChoicePred+` LIMIT $8`,
				tenantID, projectID, memberID, admin, plan.specJSON, typeIDs, statusIDs, 1, plan.sort.FieldKind, plan.defaultFieldKey, plan.typeFieldKeys, recordID, plan.portableFlatJSON)
		default:
			row = access.tx.QueryRowContext(ctx, `WITH `+sqlPortableNodesCTE+`$13::jsonb) AS el), `+sqlFilterNodesCTE+`$14::jsonb) AS el) `+body+flatLocalPred+flatPortableChoicePred+` LIMIT $8`,
				tenantID, projectID, memberID, admin, plan.specJSON, typeIDs, statusIDs, 1, plan.sort.FieldKind, plan.defaultFieldKey, plan.typeFieldKeys, recordID, plan.portableFlatJSON, plan.filterJSON)
		}
	default:
		body := sqlCrossProjectSortSelect + sqlCrossProjectSortValueText + sqlCrossProjectSortFieldJoinLight + sortRead + sqlCrossProjectSortFieldClose + commonPred
		switch {
		case !plan.source.plan.hasPortableFilter && !plan.source.plan.hasFlatAnd:
			row = access.tx.QueryRowContext(ctx, body+` LIMIT $8`,
				tenantID, projectID, memberID, admin, plan.specJSON, typeIDs, statusIDs, 1, plan.sort.FieldKind, plan.defaultFieldKey, plan.typeFieldKeys, recordID)
		case !plan.source.plan.hasPortableFilter && plan.source.plan.hasFlatAnd:
			row = access.tx.QueryRowContext(ctx, `WITH `+sqlFilterNodesCTE+`$13::jsonb) AS el) `+body+flatLocalPred+` LIMIT $8`,
				tenantID, projectID, memberID, admin, plan.specJSON, typeIDs, statusIDs, 1, plan.sort.FieldKind, plan.defaultFieldKey, plan.typeFieldKeys, recordID, plan.filterJSON)
		case plan.source.plan.hasPortableFlatScalar && !plan.source.plan.hasFlatAnd:
			row = access.tx.QueryRowContext(ctx, `WITH `+sqlPortableNodesCTE+`$13::jsonb) AS el) `+body+flatPortableScalarPred+` LIMIT $8`,
				tenantID, projectID, memberID, admin, plan.specJSON, typeIDs, statusIDs, 1, plan.sort.FieldKind, plan.defaultFieldKey, plan.typeFieldKeys, recordID, plan.portableFlatJSON)
		case plan.source.plan.hasPortableFlatScalar && plan.source.plan.hasFlatAnd:
			row = access.tx.QueryRowContext(ctx, `WITH `+sqlPortableNodesCTE+`$13::jsonb) AS el), `+sqlFilterNodesCTE+`$14::jsonb) AS el) `+body+flatLocalPred+flatPortableScalarPred+` LIMIT $8`,
				tenantID, projectID, memberID, admin, plan.specJSON, typeIDs, statusIDs, 1, plan.sort.FieldKind, plan.defaultFieldKey, plan.typeFieldKeys, recordID, plan.portableFlatJSON, plan.filterJSON)
		case plan.source.plan.hasPortableFlatChoice && !plan.source.plan.hasFlatAnd:
			row = access.tx.QueryRowContext(ctx, `WITH `+sqlPortableNodesCTE+`$13::jsonb) AS el) `+body+flatPortableChoicePred+` LIMIT $8`,
				tenantID, projectID, memberID, admin, plan.specJSON, typeIDs, statusIDs, 1, plan.sort.FieldKind, plan.defaultFieldKey, plan.typeFieldKeys, recordID, plan.portableFlatJSON)
		default:
			row = access.tx.QueryRowContext(ctx, `WITH `+sqlPortableNodesCTE+`$13::jsonb) AS el), `+sqlFilterNodesCTE+`$14::jsonb) AS el) `+body+flatLocalPred+flatPortableChoicePred+` LIMIT $8`,
				tenantID, projectID, memberID, admin, plan.specJSON, typeIDs, statusIDs, 1, plan.sort.FieldKind, plan.defaultFieldKey, plan.typeFieldKeys, recordID, plan.portableFlatJSON, plan.filterJSON)
		}
	}
	anchor, err := scanCrossProjectRecordSortCandidate(row, plan.cast, 0)
	if errors.Is(err, sql.ErrNoRows) {
		return crossProjectRecordSortCandidate{}, false, nil
	}
	if err != nil {
		return crossProjectRecordSortCandidate{}, false, err
	}
	return anchor, true, nil
}

const (
	sqlLightSortTieExpr = `CASE WHEN $15::boolean THEN (r.created_at, r.id) <= ($16::timestamptz, $17::uuid) ELSE (r.created_at, r.id) < ($16::timestamptz, $17::uuid) END`

	sqlLightSortOrderNumericDesc = ` AND (NOT $12::boolean OR CASE WHEN $13::boolean THEN (sort_cell.value IS NULL AND ` + sqlLightSortTieExpr + `)
		ELSE (sort_cell.value IS NULL OR sort_cell.value < NULLIF($14::text, '')::numeric OR (sort_cell.value = NULLIF($14::text, '')::numeric AND ` + sqlLightSortTieExpr + `)) END)
		ORDER BY sort_cell.value DESC NULLS LAST, r.created_at DESC, r.id DESC LIMIT $8`
	sqlLightSortOrderNumericAsc = ` AND (NOT $12::boolean OR CASE WHEN $13::boolean THEN (sort_cell.value IS NULL AND ` + sqlLightSortTieExpr + `)
		ELSE (sort_cell.value IS NULL OR sort_cell.value > NULLIF($14::text, '')::numeric OR (sort_cell.value = NULLIF($14::text, '')::numeric AND ` + sqlLightSortTieExpr + `)) END)
		ORDER BY sort_cell.value ASC NULLS LAST, r.created_at DESC, r.id DESC LIMIT $8`
	sqlLightSortOrderBoolDesc = ` AND (NOT $12::boolean OR CASE WHEN $13::boolean THEN (sort_cell.value IS NULL AND ` + sqlLightSortTieExpr + `)
		ELSE (sort_cell.value IS NULL OR sort_cell.value < NULLIF($14::text, '')::boolean OR (sort_cell.value = NULLIF($14::text, '')::boolean AND ` + sqlLightSortTieExpr + `)) END)
		ORDER BY sort_cell.value DESC NULLS LAST, r.created_at DESC, r.id DESC LIMIT $8`
	sqlLightSortOrderBoolAsc = ` AND (NOT $12::boolean OR CASE WHEN $13::boolean THEN (sort_cell.value IS NULL AND ` + sqlLightSortTieExpr + `)
		ELSE (sort_cell.value IS NULL OR sort_cell.value > NULLIF($14::text, '')::boolean OR (sort_cell.value = NULLIF($14::text, '')::boolean AND ` + sqlLightSortTieExpr + `)) END)
		ORDER BY sort_cell.value ASC NULLS LAST, r.created_at DESC, r.id DESC LIMIT $8`
	sqlLightSortOrderTextDesc = ` AND (NOT $12::boolean OR CASE WHEN $13::boolean THEN (sort_cell.value IS NULL AND ` + sqlLightSortTieExpr + `)
		ELSE (sort_cell.value IS NULL OR sort_cell.value < ($14::text COLLATE "C") OR (sort_cell.value = ($14::text COLLATE "C") AND ` + sqlLightSortTieExpr + `)) END)
		ORDER BY sort_cell.value DESC NULLS LAST, r.created_at DESC, r.id DESC LIMIT $8`
	sqlLightSortOrderTextAsc = ` AND (NOT $12::boolean OR CASE WHEN $13::boolean THEN (sort_cell.value IS NULL AND ` + sqlLightSortTieExpr + `)
		ELSE (sort_cell.value IS NULL OR sort_cell.value > ($14::text COLLATE "C") OR (sort_cell.value = ($14::text COLLATE "C") AND ` + sqlLightSortTieExpr + `)) END)
		ORDER BY sort_cell.value ASC NULLS LAST, r.created_at DESC, r.id DESC LIMIT $8`
)

func lightSortCursorParams(projectID string, position crossProjectRecordCursor, anchor crossProjectRecordSortCandidate) (
	hasCursor bool, anchorIsNull bool, anchorVal string, tieLE bool, cursorCreatedAt time.Time, cursorRecordID string,
) {
	hasCursor = position.RecordID != ""
	anchorIsNull = anchor.value == nil
	if anchor.value != nil {
		anchorVal = *anchor.value
	}
	tieLE = projectID < position.ProjectID
	cursorCreatedAt = position.CreatedAt
	cursorRecordID = position.RecordID
	if !hasCursor {
		cursorCreatedAt = time.Unix(0, 0).UTC()
		cursorRecordID = "00000000-0000-0000-0000-000000000000"
	}
	return hasCursor, anchorIsNull, anchorVal, tieLE, cursorCreatedAt, cursorRecordID
}

func (plan crossProjectRecordSortSource) candidatesLight(ctx context.Context, index int, position crossProjectRecordCursor,
	anchor crossProjectRecordSortCandidate, descending bool, limit int,
) ([]crossProjectRecordSortCandidate, error) {
	switch {
	case !plan.source.plan.hasPortableFilter:
		return plan.candidatesLightNoPortable(ctx, index, position, anchor, descending, limit)
	case plan.source.plan.hasPortableFlatScalar:
		return plan.candidatesLightFlatScalar(ctx, index, position, anchor, descending, limit)
	default:
		return plan.candidatesLightFlatChoice(ctx, index, position, anchor, descending, limit)
	}
}

func (plan crossProjectRecordSortSource) candidatesLightNoPortable(ctx context.Context, index int, position crossProjectRecordCursor,
	anchor crossProjectRecordSortCandidate, descending bool, limit int,
) ([]crossProjectRecordSortCandidate, error) {
	access := plan.source.plan.access
	tenantID, projectID := access.tenantID(), access.projectID
	memberID, admin := access.memberID(), access.admin
	typeIDs := sliceOrEmpty(plan.source.plan.typeIDs)
	statusIDs := sliceOrEmpty(plan.source.plan.statusIDs)
	hasCursor, anchorIsNull, anchorVal, tieLE, cursorCreatedAt, cursorRecordID := lightSortCursorParams(projectID, position, anchor)

	visible := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Param(4), authzsql.Active)
	filterRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("filter_field"), authzsql.Param(3), authzsql.Param(4))
	sortRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("sort_field"), authzsql.Param(3), authzsql.Param(4))

	commonPred := visible +
		` AND (cardinality($6::text[]) = 0 OR r.type_id = ANY($6::text[]))` +
		` AND (cardinality($7::text[]) = 0 OR r.status = ANY($7::text[]))` +
		` AND (` + sqlCriteriaLight + `)`
	flatLocalPred := ` AND NOT EXISTS (SELECT 1 FROM filter_nodes n WHERE NOT ((` + sqlFilterValueMatchR + `) AND ($4::boolean OR n.part = 'property' OR EXISTS (
		SELECT 1 FROM field_defs filter_field
		WHERE (filter_field.tenant_id, filter_field.project_id, filter_field.type_id, filter_field.id) = (r.tenant_id, r.project_id, r.type_id, n.field_id)
		  AND (` + filterRead + `)))))`

	var (
		rows *sql.Rows
		err  error
	)
	if !plan.source.plan.hasFlatAnd {
		switch plan.cast {
		case "numeric":
			head := sqlCrossProjectSortSelect + sqlCrossProjectSortValueNumeric + sqlCrossProjectSortFieldJoinLight + sortRead + sqlCrossProjectSortFieldClose + commonPred
			if descending {
				rows, err = access.tx.QueryContext(ctx, head+sqlLightSortOrderNumericDesc,
					tenantID, projectID, memberID, admin, plan.specJSON, typeIDs, statusIDs, limit, plan.sort.FieldKind, plan.defaultFieldKey, plan.typeFieldKeys,
					hasCursor, anchorIsNull, anchorVal, tieLE, cursorCreatedAt, cursorRecordID)
			} else {
				rows, err = access.tx.QueryContext(ctx, head+sqlLightSortOrderNumericAsc,
					tenantID, projectID, memberID, admin, plan.specJSON, typeIDs, statusIDs, limit, plan.sort.FieldKind, plan.defaultFieldKey, plan.typeFieldKeys,
					hasCursor, anchorIsNull, anchorVal, tieLE, cursorCreatedAt, cursorRecordID)
			}
		case "boolean":
			head := sqlCrossProjectSortSelect + sqlCrossProjectSortValueBool + sqlCrossProjectSortFieldJoinLight + sortRead + sqlCrossProjectSortFieldClose + commonPred
			if descending {
				rows, err = access.tx.QueryContext(ctx, head+sqlLightSortOrderBoolDesc,
					tenantID, projectID, memberID, admin, plan.specJSON, typeIDs, statusIDs, limit, plan.sort.FieldKind, plan.defaultFieldKey, plan.typeFieldKeys,
					hasCursor, anchorIsNull, anchorVal, tieLE, cursorCreatedAt, cursorRecordID)
			} else {
				rows, err = access.tx.QueryContext(ctx, head+sqlLightSortOrderBoolAsc,
					tenantID, projectID, memberID, admin, plan.specJSON, typeIDs, statusIDs, limit, plan.sort.FieldKind, plan.defaultFieldKey, plan.typeFieldKeys,
					hasCursor, anchorIsNull, anchorVal, tieLE, cursorCreatedAt, cursorRecordID)
			}
		default:
			head := sqlCrossProjectSortSelect + sqlCrossProjectSortValueText + sqlCrossProjectSortFieldJoinLight + sortRead + sqlCrossProjectSortFieldClose + commonPred
			if descending {
				rows, err = access.tx.QueryContext(ctx, head+sqlLightSortOrderTextDesc,
					tenantID, projectID, memberID, admin, plan.specJSON, typeIDs, statusIDs, limit, plan.sort.FieldKind, plan.defaultFieldKey, plan.typeFieldKeys,
					hasCursor, anchorIsNull, anchorVal, tieLE, cursorCreatedAt, cursorRecordID)
			} else {
				rows, err = access.tx.QueryContext(ctx, head+sqlLightSortOrderTextAsc,
					tenantID, projectID, memberID, admin, plan.specJSON, typeIDs, statusIDs, limit, plan.sort.FieldKind, plan.defaultFieldKey, plan.typeFieldKeys,
					hasCursor, anchorIsNull, anchorVal, tieLE, cursorCreatedAt, cursorRecordID)
			}
		}
	} else {
		switch plan.cast {
		case "numeric":
			head := `WITH ` + sqlFilterNodesCTE + `$18::jsonb) AS el) ` + sqlCrossProjectSortSelect + sqlCrossProjectSortValueNumeric + sqlCrossProjectSortFieldJoinLight + sortRead + sqlCrossProjectSortFieldClose + commonPred + flatLocalPred
			if descending {
				rows, err = access.tx.QueryContext(ctx, head+sqlLightSortOrderNumericDesc,
					tenantID, projectID, memberID, admin, plan.specJSON, typeIDs, statusIDs, limit, plan.sort.FieldKind, plan.defaultFieldKey, plan.typeFieldKeys,
					hasCursor, anchorIsNull, anchorVal, tieLE, cursorCreatedAt, cursorRecordID, plan.filterJSON)
			} else {
				rows, err = access.tx.QueryContext(ctx, head+sqlLightSortOrderNumericAsc,
					tenantID, projectID, memberID, admin, plan.specJSON, typeIDs, statusIDs, limit, plan.sort.FieldKind, plan.defaultFieldKey, plan.typeFieldKeys,
					hasCursor, anchorIsNull, anchorVal, tieLE, cursorCreatedAt, cursorRecordID, plan.filterJSON)
			}
		case "boolean":
			head := `WITH ` + sqlFilterNodesCTE + `$18::jsonb) AS el) ` + sqlCrossProjectSortSelect + sqlCrossProjectSortValueBool + sqlCrossProjectSortFieldJoinLight + sortRead + sqlCrossProjectSortFieldClose + commonPred + flatLocalPred
			if descending {
				rows, err = access.tx.QueryContext(ctx, head+sqlLightSortOrderBoolDesc,
					tenantID, projectID, memberID, admin, plan.specJSON, typeIDs, statusIDs, limit, plan.sort.FieldKind, plan.defaultFieldKey, plan.typeFieldKeys,
					hasCursor, anchorIsNull, anchorVal, tieLE, cursorCreatedAt, cursorRecordID, plan.filterJSON)
			} else {
				rows, err = access.tx.QueryContext(ctx, head+sqlLightSortOrderBoolAsc,
					tenantID, projectID, memberID, admin, plan.specJSON, typeIDs, statusIDs, limit, plan.sort.FieldKind, plan.defaultFieldKey, plan.typeFieldKeys,
					hasCursor, anchorIsNull, anchorVal, tieLE, cursorCreatedAt, cursorRecordID, plan.filterJSON)
			}
		default:
			head := `WITH ` + sqlFilterNodesCTE + `$18::jsonb) AS el) ` + sqlCrossProjectSortSelect + sqlCrossProjectSortValueText + sqlCrossProjectSortFieldJoinLight + sortRead + sqlCrossProjectSortFieldClose + commonPred + flatLocalPred
			if descending {
				rows, err = access.tx.QueryContext(ctx, head+sqlLightSortOrderTextDesc,
					tenantID, projectID, memberID, admin, plan.specJSON, typeIDs, statusIDs, limit, plan.sort.FieldKind, plan.defaultFieldKey, plan.typeFieldKeys,
					hasCursor, anchorIsNull, anchorVal, tieLE, cursorCreatedAt, cursorRecordID, plan.filterJSON)
			} else {
				rows, err = access.tx.QueryContext(ctx, head+sqlLightSortOrderTextAsc,
					tenantID, projectID, memberID, admin, plan.specJSON, typeIDs, statusIDs, limit, plan.sort.FieldKind, plan.defaultFieldKey, plan.typeFieldKeys,
					hasCursor, anchorIsNull, anchorVal, tieLE, cursorCreatedAt, cursorRecordID, plan.filterJSON)
			}
		}
	}
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, func(row platformdb.RowScanner) (crossProjectRecordSortCandidate, error) {
		return scanCrossProjectRecordSortCandidate(row, plan.cast, index)
	})
}

func (plan crossProjectRecordSortSource) candidatesLightFlatScalar(ctx context.Context, index int, position crossProjectRecordCursor,
	anchor crossProjectRecordSortCandidate, descending bool, limit int,
) ([]crossProjectRecordSortCandidate, error) {
	access := plan.source.plan.access
	tenantID, projectID := access.tenantID(), access.projectID
	memberID, admin := access.memberID(), access.admin
	typeIDs := sliceOrEmpty(plan.source.plan.typeIDs)
	statusIDs := sliceOrEmpty(plan.source.plan.statusIDs)
	hasCursor, anchorIsNull, anchorVal, tieLE, cursorCreatedAt, cursorRecordID := lightSortCursorParams(projectID, position, anchor)

	visible := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Param(4), authzsql.Active)
	filterRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("filter_field"), authzsql.Param(3), authzsql.Param(4))
	portableRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("portable_field"), authzsql.Param(3), authzsql.Param(4))
	sortRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("sort_field"), authzsql.Param(3), authzsql.Param(4))

	commonPred := visible +
		` AND (cardinality($6::text[]) = 0 OR r.type_id = ANY($6::text[]))` +
		` AND (cardinality($7::text[]) = 0 OR r.status = ANY($7::text[]))` +
		` AND (` + sqlCriteriaLight + `)` +
		` AND ` + sqlPortableFlatFieldHead + portableRead + `) AND (` + sqlPortableScalarMatch + `)))`
	flatLocalPred := ` AND NOT EXISTS (SELECT 1 FROM filter_nodes n WHERE NOT ((` + sqlFilterValueMatchR + `) AND ($4::boolean OR n.part = 'property' OR EXISTS (
		SELECT 1 FROM field_defs filter_field
		WHERE (filter_field.tenant_id, filter_field.project_id, filter_field.type_id, filter_field.id) = (r.tenant_id, r.project_id, r.type_id, n.field_id)
		  AND (` + filterRead + `)))))`

	var (
		rows *sql.Rows
		err  error
	)
	if !plan.source.plan.hasFlatAnd {
		switch plan.cast {
		case "numeric":
			head := `WITH ` + sqlPortableNodesCTE + `$18::jsonb) AS el) ` + sqlCrossProjectSortSelect + sqlCrossProjectSortValueNumeric + sqlCrossProjectSortFieldJoinLight + sortRead + sqlCrossProjectSortFieldClose + commonPred
			if descending {
				rows, err = access.tx.QueryContext(ctx, head+sqlLightSortOrderNumericDesc,
					tenantID, projectID, memberID, admin, plan.specJSON, typeIDs, statusIDs, limit, plan.sort.FieldKind, plan.defaultFieldKey, plan.typeFieldKeys,
					hasCursor, anchorIsNull, anchorVal, tieLE, cursorCreatedAt, cursorRecordID, plan.portableFlatJSON)
			} else {
				rows, err = access.tx.QueryContext(ctx, head+sqlLightSortOrderNumericAsc,
					tenantID, projectID, memberID, admin, plan.specJSON, typeIDs, statusIDs, limit, plan.sort.FieldKind, plan.defaultFieldKey, plan.typeFieldKeys,
					hasCursor, anchorIsNull, anchorVal, tieLE, cursorCreatedAt, cursorRecordID, plan.portableFlatJSON)
			}
		case "boolean":
			head := `WITH ` + sqlPortableNodesCTE + `$18::jsonb) AS el) ` + sqlCrossProjectSortSelect + sqlCrossProjectSortValueBool + sqlCrossProjectSortFieldJoinLight + sortRead + sqlCrossProjectSortFieldClose + commonPred
			if descending {
				rows, err = access.tx.QueryContext(ctx, head+sqlLightSortOrderBoolDesc,
					tenantID, projectID, memberID, admin, plan.specJSON, typeIDs, statusIDs, limit, plan.sort.FieldKind, plan.defaultFieldKey, plan.typeFieldKeys,
					hasCursor, anchorIsNull, anchorVal, tieLE, cursorCreatedAt, cursorRecordID, plan.portableFlatJSON)
			} else {
				rows, err = access.tx.QueryContext(ctx, head+sqlLightSortOrderBoolAsc,
					tenantID, projectID, memberID, admin, plan.specJSON, typeIDs, statusIDs, limit, plan.sort.FieldKind, plan.defaultFieldKey, plan.typeFieldKeys,
					hasCursor, anchorIsNull, anchorVal, tieLE, cursorCreatedAt, cursorRecordID, plan.portableFlatJSON)
			}
		default:
			head := `WITH ` + sqlPortableNodesCTE + `$18::jsonb) AS el) ` + sqlCrossProjectSortSelect + sqlCrossProjectSortValueText + sqlCrossProjectSortFieldJoinLight + sortRead + sqlCrossProjectSortFieldClose + commonPred
			if descending {
				rows, err = access.tx.QueryContext(ctx, head+sqlLightSortOrderTextDesc,
					tenantID, projectID, memberID, admin, plan.specJSON, typeIDs, statusIDs, limit, plan.sort.FieldKind, plan.defaultFieldKey, plan.typeFieldKeys,
					hasCursor, anchorIsNull, anchorVal, tieLE, cursorCreatedAt, cursorRecordID, plan.portableFlatJSON)
			} else {
				rows, err = access.tx.QueryContext(ctx, head+sqlLightSortOrderTextAsc,
					tenantID, projectID, memberID, admin, plan.specJSON, typeIDs, statusIDs, limit, plan.sort.FieldKind, plan.defaultFieldKey, plan.typeFieldKeys,
					hasCursor, anchorIsNull, anchorVal, tieLE, cursorCreatedAt, cursorRecordID, plan.portableFlatJSON)
			}
		}
	} else {
		switch plan.cast {
		case "numeric":
			head := `WITH ` + sqlPortableNodesCTE + `$18::jsonb) AS el), ` + sqlFilterNodesCTE + `$19::jsonb) AS el) ` + sqlCrossProjectSortSelect + sqlCrossProjectSortValueNumeric + sqlCrossProjectSortFieldJoinLight + sortRead + sqlCrossProjectSortFieldClose + commonPred + flatLocalPred
			if descending {
				rows, err = access.tx.QueryContext(ctx, head+sqlLightSortOrderNumericDesc,
					tenantID, projectID, memberID, admin, plan.specJSON, typeIDs, statusIDs, limit, plan.sort.FieldKind, plan.defaultFieldKey, plan.typeFieldKeys,
					hasCursor, anchorIsNull, anchorVal, tieLE, cursorCreatedAt, cursorRecordID, plan.portableFlatJSON, plan.filterJSON)
			} else {
				rows, err = access.tx.QueryContext(ctx, head+sqlLightSortOrderNumericAsc,
					tenantID, projectID, memberID, admin, plan.specJSON, typeIDs, statusIDs, limit, plan.sort.FieldKind, plan.defaultFieldKey, plan.typeFieldKeys,
					hasCursor, anchorIsNull, anchorVal, tieLE, cursorCreatedAt, cursorRecordID, plan.portableFlatJSON, plan.filterJSON)
			}
		case "boolean":
			head := `WITH ` + sqlPortableNodesCTE + `$18::jsonb) AS el), ` + sqlFilterNodesCTE + `$19::jsonb) AS el) ` + sqlCrossProjectSortSelect + sqlCrossProjectSortValueBool + sqlCrossProjectSortFieldJoinLight + sortRead + sqlCrossProjectSortFieldClose + commonPred + flatLocalPred
			if descending {
				rows, err = access.tx.QueryContext(ctx, head+sqlLightSortOrderBoolDesc,
					tenantID, projectID, memberID, admin, plan.specJSON, typeIDs, statusIDs, limit, plan.sort.FieldKind, plan.defaultFieldKey, plan.typeFieldKeys,
					hasCursor, anchorIsNull, anchorVal, tieLE, cursorCreatedAt, cursorRecordID, plan.portableFlatJSON, plan.filterJSON)
			} else {
				rows, err = access.tx.QueryContext(ctx, head+sqlLightSortOrderBoolAsc,
					tenantID, projectID, memberID, admin, plan.specJSON, typeIDs, statusIDs, limit, plan.sort.FieldKind, plan.defaultFieldKey, plan.typeFieldKeys,
					hasCursor, anchorIsNull, anchorVal, tieLE, cursorCreatedAt, cursorRecordID, plan.portableFlatJSON, plan.filterJSON)
			}
		default:
			head := `WITH ` + sqlPortableNodesCTE + `$18::jsonb) AS el), ` + sqlFilterNodesCTE + `$19::jsonb) AS el) ` + sqlCrossProjectSortSelect + sqlCrossProjectSortValueText + sqlCrossProjectSortFieldJoinLight + sortRead + sqlCrossProjectSortFieldClose + commonPred + flatLocalPred
			if descending {
				rows, err = access.tx.QueryContext(ctx, head+sqlLightSortOrderTextDesc,
					tenantID, projectID, memberID, admin, plan.specJSON, typeIDs, statusIDs, limit, plan.sort.FieldKind, plan.defaultFieldKey, plan.typeFieldKeys,
					hasCursor, anchorIsNull, anchorVal, tieLE, cursorCreatedAt, cursorRecordID, plan.portableFlatJSON, plan.filterJSON)
			} else {
				rows, err = access.tx.QueryContext(ctx, head+sqlLightSortOrderTextAsc,
					tenantID, projectID, memberID, admin, plan.specJSON, typeIDs, statusIDs, limit, plan.sort.FieldKind, plan.defaultFieldKey, plan.typeFieldKeys,
					hasCursor, anchorIsNull, anchorVal, tieLE, cursorCreatedAt, cursorRecordID, plan.portableFlatJSON, plan.filterJSON)
			}
		}
	}
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, func(row platformdb.RowScanner) (crossProjectRecordSortCandidate, error) {
		return scanCrossProjectRecordSortCandidate(row, plan.cast, index)
	})
}

func (plan crossProjectRecordSortSource) candidatesLightFlatChoice(ctx context.Context, index int, position crossProjectRecordCursor,
	anchor crossProjectRecordSortCandidate, descending bool, limit int,
) ([]crossProjectRecordSortCandidate, error) {
	access := plan.source.plan.access
	if _, err := access.tx.ExecContext(ctx, `SET LOCAL jit = off`); err != nil {
		return nil, err
	}
	tenantID, projectID := access.tenantID(), access.projectID
	memberID, admin := access.memberID(), access.admin
	typeIDs := sliceOrEmpty(plan.source.plan.typeIDs)
	statusIDs := sliceOrEmpty(plan.source.plan.statusIDs)
	hasCursor, anchorIsNull, anchorVal, tieLE, cursorCreatedAt, cursorRecordID := lightSortCursorParams(projectID, position, anchor)

	visible := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Param(4), authzsql.Active)
	filterRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("filter_field"), authzsql.Param(3), authzsql.Param(4))
	portableRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("portable_field"), authzsql.Param(3), authzsql.Param(4))
	sortRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("sort_field"), authzsql.Param(3), authzsql.Param(4))

	commonPred := visible +
		` AND (cardinality($6::text[]) = 0 OR r.type_id = ANY($6::text[]))` +
		` AND (cardinality($7::text[]) = 0 OR r.status = ANY($7::text[]))` +
		` AND (` + sqlCriteriaLight + `)` +
		` AND ` + sqlPortableFlatFieldHead + portableRead + sqlPortableFilterBodyOnly + `))`
	flatLocalPred := ` AND NOT EXISTS (SELECT 1 FROM filter_nodes n WHERE NOT ((` + sqlFilterValueMatchR + `) AND ($4::boolean OR n.part = 'property' OR EXISTS (
		SELECT 1 FROM field_defs filter_field
		WHERE (filter_field.tenant_id, filter_field.project_id, filter_field.type_id, filter_field.id) = (r.tenant_id, r.project_id, r.type_id, n.field_id)
		  AND (` + filterRead + `)))))`

	var (
		rows *sql.Rows
		err  error
	)
	if !plan.source.plan.hasFlatAnd {
		switch plan.cast {
		case "numeric":
			head := `WITH ` + sqlPortableNodesCTE + `$18::jsonb) AS el) ` + sqlCrossProjectSortSelect + sqlCrossProjectSortValueNumeric + sqlCrossProjectSortFieldJoinLight + sortRead + sqlCrossProjectSortFieldClose + commonPred
			if descending {
				rows, err = access.tx.QueryContext(ctx, head+sqlLightSortOrderNumericDesc,
					tenantID, projectID, memberID, admin, plan.specJSON, typeIDs, statusIDs, limit, plan.sort.FieldKind, plan.defaultFieldKey, plan.typeFieldKeys,
					hasCursor, anchorIsNull, anchorVal, tieLE, cursorCreatedAt, cursorRecordID, plan.portableFlatJSON)
			} else {
				rows, err = access.tx.QueryContext(ctx, head+sqlLightSortOrderNumericAsc,
					tenantID, projectID, memberID, admin, plan.specJSON, typeIDs, statusIDs, limit, plan.sort.FieldKind, plan.defaultFieldKey, plan.typeFieldKeys,
					hasCursor, anchorIsNull, anchorVal, tieLE, cursorCreatedAt, cursorRecordID, plan.portableFlatJSON)
			}
		case "boolean":
			head := `WITH ` + sqlPortableNodesCTE + `$18::jsonb) AS el) ` + sqlCrossProjectSortSelect + sqlCrossProjectSortValueBool + sqlCrossProjectSortFieldJoinLight + sortRead + sqlCrossProjectSortFieldClose + commonPred
			if descending {
				rows, err = access.tx.QueryContext(ctx, head+sqlLightSortOrderBoolDesc,
					tenantID, projectID, memberID, admin, plan.specJSON, typeIDs, statusIDs, limit, plan.sort.FieldKind, plan.defaultFieldKey, plan.typeFieldKeys,
					hasCursor, anchorIsNull, anchorVal, tieLE, cursorCreatedAt, cursorRecordID, plan.portableFlatJSON)
			} else {
				rows, err = access.tx.QueryContext(ctx, head+sqlLightSortOrderBoolAsc,
					tenantID, projectID, memberID, admin, plan.specJSON, typeIDs, statusIDs, limit, plan.sort.FieldKind, plan.defaultFieldKey, plan.typeFieldKeys,
					hasCursor, anchorIsNull, anchorVal, tieLE, cursorCreatedAt, cursorRecordID, plan.portableFlatJSON)
			}
		default:
			head := `WITH ` + sqlPortableNodesCTE + `$18::jsonb) AS el) ` + sqlCrossProjectSortSelect + sqlCrossProjectSortValueText + sqlCrossProjectSortFieldJoinLight + sortRead + sqlCrossProjectSortFieldClose + commonPred
			if descending {
				rows, err = access.tx.QueryContext(ctx, head+sqlLightSortOrderTextDesc,
					tenantID, projectID, memberID, admin, plan.specJSON, typeIDs, statusIDs, limit, plan.sort.FieldKind, plan.defaultFieldKey, plan.typeFieldKeys,
					hasCursor, anchorIsNull, anchorVal, tieLE, cursorCreatedAt, cursorRecordID, plan.portableFlatJSON)
			} else {
				rows, err = access.tx.QueryContext(ctx, head+sqlLightSortOrderTextAsc,
					tenantID, projectID, memberID, admin, plan.specJSON, typeIDs, statusIDs, limit, plan.sort.FieldKind, plan.defaultFieldKey, plan.typeFieldKeys,
					hasCursor, anchorIsNull, anchorVal, tieLE, cursorCreatedAt, cursorRecordID, plan.portableFlatJSON)
			}
		}
	} else {
		switch plan.cast {
		case "numeric":
			head := `WITH ` + sqlPortableNodesCTE + `$18::jsonb) AS el), ` + sqlFilterNodesCTE + `$19::jsonb) AS el) ` + sqlCrossProjectSortSelect + sqlCrossProjectSortValueNumeric + sqlCrossProjectSortFieldJoinLight + sortRead + sqlCrossProjectSortFieldClose + commonPred + flatLocalPred
			if descending {
				rows, err = access.tx.QueryContext(ctx, head+sqlLightSortOrderNumericDesc,
					tenantID, projectID, memberID, admin, plan.specJSON, typeIDs, statusIDs, limit, plan.sort.FieldKind, plan.defaultFieldKey, plan.typeFieldKeys,
					hasCursor, anchorIsNull, anchorVal, tieLE, cursorCreatedAt, cursorRecordID, plan.portableFlatJSON, plan.filterJSON)
			} else {
				rows, err = access.tx.QueryContext(ctx, head+sqlLightSortOrderNumericAsc,
					tenantID, projectID, memberID, admin, plan.specJSON, typeIDs, statusIDs, limit, plan.sort.FieldKind, plan.defaultFieldKey, plan.typeFieldKeys,
					hasCursor, anchorIsNull, anchorVal, tieLE, cursorCreatedAt, cursorRecordID, plan.portableFlatJSON, plan.filterJSON)
			}
		case "boolean":
			head := `WITH ` + sqlPortableNodesCTE + `$18::jsonb) AS el), ` + sqlFilterNodesCTE + `$19::jsonb) AS el) ` + sqlCrossProjectSortSelect + sqlCrossProjectSortValueBool + sqlCrossProjectSortFieldJoinLight + sortRead + sqlCrossProjectSortFieldClose + commonPred + flatLocalPred
			if descending {
				rows, err = access.tx.QueryContext(ctx, head+sqlLightSortOrderBoolDesc,
					tenantID, projectID, memberID, admin, plan.specJSON, typeIDs, statusIDs, limit, plan.sort.FieldKind, plan.defaultFieldKey, plan.typeFieldKeys,
					hasCursor, anchorIsNull, anchorVal, tieLE, cursorCreatedAt, cursorRecordID, plan.portableFlatJSON, plan.filterJSON)
			} else {
				rows, err = access.tx.QueryContext(ctx, head+sqlLightSortOrderBoolAsc,
					tenantID, projectID, memberID, admin, plan.specJSON, typeIDs, statusIDs, limit, plan.sort.FieldKind, plan.defaultFieldKey, plan.typeFieldKeys,
					hasCursor, anchorIsNull, anchorVal, tieLE, cursorCreatedAt, cursorRecordID, plan.portableFlatJSON, plan.filterJSON)
			}
		default:
			head := `WITH ` + sqlPortableNodesCTE + `$18::jsonb) AS el), ` + sqlFilterNodesCTE + `$19::jsonb) AS el) ` + sqlCrossProjectSortSelect + sqlCrossProjectSortValueText + sqlCrossProjectSortFieldJoinLight + sortRead + sqlCrossProjectSortFieldClose + commonPred + flatLocalPred
			if descending {
				rows, err = access.tx.QueryContext(ctx, head+sqlLightSortOrderTextDesc,
					tenantID, projectID, memberID, admin, plan.specJSON, typeIDs, statusIDs, limit, plan.sort.FieldKind, plan.defaultFieldKey, plan.typeFieldKeys,
					hasCursor, anchorIsNull, anchorVal, tieLE, cursorCreatedAt, cursorRecordID, plan.portableFlatJSON, plan.filterJSON)
			} else {
				rows, err = access.tx.QueryContext(ctx, head+sqlLightSortOrderTextAsc,
					tenantID, projectID, memberID, admin, plan.specJSON, typeIDs, statusIDs, limit, plan.sort.FieldKind, plan.defaultFieldKey, plan.typeFieldKeys,
					hasCursor, anchorIsNull, anchorVal, tieLE, cursorCreatedAt, cursorRecordID, plan.portableFlatJSON, plan.filterJSON)
			}
		}
	}
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, func(row platformdb.RowScanner) (crossProjectRecordSortCandidate, error) {
		return scanCrossProjectRecordSortCandidate(row, plan.cast, index)
	})
}
