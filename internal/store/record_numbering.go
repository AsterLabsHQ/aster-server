package store

import (
	"context"
	"database/sql"
	"errors"
	"math"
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
	var result allocatedRecordNumber
	var assigned, available bool
	var prefix string
	// The maximum bigint is reserved as the exhausted counter value.
	err := tx.QueryRowContext(ctx, `WITH assignment AS (
		SELECT (SELECT series.item
			FROM jsonb_array_elements(COALESCE(NULLIF(snapshot->'recordNumberSeries', 'null'::jsonb), '[]'::jsonb)) series(item)
			WHERE (series.item->'typeIds') ? $4::text) AS definition
		FROM project_config_revisions
		WHERE (tenant_id, project_id, revision) = ($1, $2, $3)
	), issued AS (
		UPDATE project_record_number_series series SET next_number = series.next_number + 1
		FROM assignment
		WHERE (series.tenant_id, series.project_id, series.id, series.prefix) =
			($1, $2, assignment.definition->>'id', assignment.definition->>'prefix')
		  AND series.next_number < $5
		RETURNING series.next_number - 1 AS number
	)
	SELECT assignment.definition IS NOT NULL, COALESCE(assignment.definition->>'id', ''),
		COALESCE(assignment.definition->>'prefix', ''), (SELECT number FROM issued),
		EXISTS (SELECT 1 FROM project_record_number_series series
			WHERE (series.tenant_id, series.project_id, series.id, series.prefix) =
				($1, $2, assignment.definition->>'id', assignment.definition->>'prefix'))
	FROM assignment`, tenantID, projectID, configRevision, typeID, int64(math.MaxInt64)).
		Scan(&assigned, &result.seriesID, &prefix, &result.number, &available)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && assigned && !available) {
		return allocatedRecordNumber{}, conflict("record_number_series_unavailable", "工作项编号配置不可用，请联系项目管理员")
	}
	if err != nil {
		return allocatedRecordNumber{}, err
	}
	if !assigned {
		return allocatedRecordNumber{}, nil
	}
	if !result.number.Valid {
		return allocatedRecordNumber{}, conflict("record_number_series_exhausted", "工作项编号已用尽，请联系项目管理员")
	}
	result.displayCode = prefix + "-" + strconv.FormatInt(result.number.Int64, 10)
	return result, nil
}
