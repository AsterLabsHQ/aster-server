package store

import (
	"context"
	"database/sql"
	"encoding/json"

	"ones.local/backend/internal/notificationkit"
	"ones.local/backend/internal/viewskit"
)

const maxMetricChartSnapshots = 12

type (
	MetricChartSnapshotSummary = notificationkit.MetricChartSnapshotSummary
	MetricChartSnapshotResult  = viewskit.MetricChartSnapshotResult
	MetricChartSnapshot        = viewskit.MetricChartSnapshot
	metricSnapshotScope        = viewskit.SnapshotScope
)

type storedMetricSnapshot struct {
	MetricChartSnapshotSummary
	Scope                   metricSnapshotScope
	SourceScope, QueryScope string
	Result                  *MetricChartSnapshotResult
	Proof                   metricSnapshotProof
}

// ValidMetricChartSnapshotID reports whether id is a canonical UUIDv7 snapshot identifier.
func ValidMetricChartSnapshotID(id string) bool {
	return viewskit.ValidMetricChartSnapshotID(id)
}

const metricSnapshotSelectedColumns = `snapshot.id,snapshot.captured_at,snapshot.chart_revision,snapshot.source_scope,snapshot.query_scope,
	stream.owner_kind,COALESCE(stream.saved_chart_id,stream.detail_chart_id),
	COALESCE(chart.project_id,stream.anchor_project_id,''),COALESCE(chart.panorama_view_id,chart.project_view_id,''),
	COALESCE(chart.metric_board_id::text,''),COALESCE(stream.anchor_record_id::text,''),COALESCE(stream.anchor_type_id,''),
	COALESCE(chart.project_id,stream.anchor_project_id,board.project_id,''),COALESCE(panorama.space_id,board.space_id,project.space_id,''),
	snapshot.proof,`

const metricSnapshotFrom = ` FROM metric_chart_snapshots snapshot
	JOIN metric_chart_snapshot_streams stream ON (stream.tenant_id,stream.id)=(snapshot.tenant_id,snapshot.stream_id)
	LEFT JOIN metric_charts chart ON (chart.tenant_id,chart.id)=(stream.tenant_id,stream.saved_chart_id)
	LEFT JOIN metric_boards board ON (board.tenant_id,board.id)=(chart.tenant_id,chart.metric_board_id)
	LEFT JOIN panorama_views panorama ON (panorama.tenant_id,panorama.id)=(chart.tenant_id,chart.panorama_view_id)
	LEFT JOIN projects project ON (project.tenant_id,project.id)=(stream.tenant_id,COALESCE(chart.project_id,stream.anchor_project_id))`

func metricSnapshotStreamPredicate(tenantID string, scope metricSnapshotScope) (string, []any) {
	ref := scope.Ref
	switch ref.Kind {
	case metricChartDetailOwner:
		return `stream.tenant_id=$1 AND stream.saved_chart_id IS NULL AND stream.detail_chart_id=$2
			AND (stream.anchor_project_id,stream.anchor_type_id,stream.anchor_record_id)=($3,$4,$5)
			AND stream.owner_kind='work_item_type_detail'`, []any{tenantID, ref.ChartID, ref.ProjectID, scope.AnchorTypeID, ref.RecordID}
	case metricChartProjectViewOwner:
		return `stream.tenant_id=$1 AND stream.saved_chart_id=$2 AND stream.owner_kind='project_view'
			AND (chart.project_id,chart.project_view_id)=($3,$4)`, []any{tenantID, ref.ChartID, ref.ProjectID, ref.ViewID}
	case metricChartBoardOwner:
		return `stream.tenant_id=$1 AND stream.saved_chart_id=$2 AND stream.owner_kind='metric_board'
			AND chart.metric_board_id=$3`, []any{tenantID, ref.ChartID, ref.BoardID}
	case metricChartPanoramaViewOwner:
		return `stream.tenant_id=$1 AND stream.saved_chart_id=$2 AND stream.owner_kind='panorama_view'
			AND chart.panorama_view_id=$3`, []any{tenantID, ref.ChartID, ref.ViewID}
	default:
		return `false`, nil
	}
}

func listMetricSnapshots(ctx context.Context, tx *sql.Tx, tenantID string, scope metricSnapshotScope) ([]storedMetricSnapshot, error) {
	where, args := metricSnapshotStreamPredicate(tenantID, scope)
	return queryRows(ctx, tx, scanMetricSnapshot, `SELECT `+metricSnapshotSelectedColumns+`NULL::jsonb`+metricSnapshotFrom+
		` WHERE `+where+` ORDER BY snapshot.sequence DESC`, args...)
}

func latestMetricSnapshot(ctx context.Context, tx *sql.Tx, tenantID string, scope metricSnapshotScope) (storedMetricSnapshot, error) {
	where, args := metricSnapshotStreamPredicate(tenantID, scope)
	return scanMetricSnapshot(tx.QueryRowContext(ctx, `SELECT `+metricSnapshotSelectedColumns+`snapshot.result`+metricSnapshotFrom+
		` WHERE `+where+` ORDER BY snapshot.sequence DESC LIMIT 1`, args...))
}

func loadMetricSnapshot(ctx context.Context, tx *sql.Tx, tenantID, snapshotID string) (storedMetricSnapshot, error) {
	return scanMetricSnapshot(tx.QueryRowContext(ctx, `SELECT `+metricSnapshotSelectedColumns+`snapshot.result`+metricSnapshotFrom+
		` WHERE (snapshot.tenant_id,snapshot.id)=($1,$2)`, tenantID, snapshotID))
}

func scanMetricSnapshot(row scanner) (storedMetricSnapshot, error) {
	var stored storedMetricSnapshot
	var proof, result []byte
	scope := &stored.Scope
	ref := &scope.Ref
	if err := row.Scan(&stored.ID, &stored.CapturedAt, &stored.ChartRevision, &stored.SourceScope, &stored.QueryScope,
		&ref.Kind, &ref.ChartID, &ref.ProjectID, &ref.ViewID, &ref.BoardID, &ref.RecordID, &scope.AnchorTypeID,
		&scope.ProjectID, &scope.SpaceID, &proof, &result); err != nil {
		return storedMetricSnapshot{}, err
	}
	stored.CapturedAt = stored.CapturedAt.UTC()
	if err := json.Unmarshal(proof, &stored.Proof); err != nil {
		return storedMetricSnapshot{}, err
	}
	if len(result) > 0 {
		if err := json.Unmarshal(result, &stored.Result); err != nil {
			return storedMetricSnapshot{}, err
		}
	}
	return stored, nil
}
