package store

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
)

const recordDisplayCodeSQL = `COALESCE((
	SELECT series.prefix || '-' || r.record_number::text
	FROM project_record_number_series series
	WHERE (series.tenant_id, series.project_id, series.id) = (r.tenant_id, r.project_id, r.number_series_id)
), '')`

type allocatedRecordNumber struct {
	seriesID    string
	number      sql.NullInt64
	displayCode string
}

func allocateRecordNumber(ctx context.Context, tx *sql.Tx, tenantID, projectID string, configRevision int64, typeID string) (allocatedRecordNumber, error) {
	writer, err := recordNumberingWriterFrom(ctx)
	if err != nil {
		return allocatedRecordNumber{}, err
	}
	issue, err := writer.IssueRecordNumberTx(ctx, tx, tenantID, projectID, configRevision, typeID)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && issue.Assigned && !issue.Available) {
		return allocatedRecordNumber{}, conflict("record_number_series_unavailable", "工作项编号配置不可用，请联系项目管理员")
	}
	if err != nil {
		return allocatedRecordNumber{}, err
	}
	if !issue.Assigned {
		return allocatedRecordNumber{}, nil
	}
	if !issue.Number.Valid {
		return allocatedRecordNumber{}, conflict("record_number_series_exhausted", "工作项编号已用尽，请联系项目管理员")
	}
	return allocatedRecordNumber{
		seriesID:    issue.SeriesID,
		number:      issue.Number,
		displayCode: issue.Prefix + "-" + strconv.FormatInt(issue.Number.Int64, 10),
	}, nil
}
