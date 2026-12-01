package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"
)

const maxMetricChartSnapshots = 12

type MetricChartSnapshotSummary struct {
	ID            string    `json:"id"`
	CapturedAt    time.Time `json:"capturedAt"`
	ChartRevision int64     `json:"chartRevision"`
}

type MetricChartSnapshotResult struct {
	Buckets []PanoramaMetricBucket  `json:"buckets"`
	Pivot   *MetricChartPivotResult `json:"pivot,omitempty"`
	Display MetricChartDisplay      `json:"display"`
}

type MetricChartSnapshot struct {
	MetricChartSnapshotSummary
	Chart     MetricChartRef             `json:"chart"`
	Available bool                       `json:"available"`
	Result    *MetricChartSnapshotResult `json:"result,omitempty"`
}

type metricSnapshotScope struct {
	Ref                              MetricChartRef
	ProjectID, SpaceID, AnchorTypeID string
}

type metricSnapshotCapture struct {
	ChartRevision           int64
	SourceScope, QueryScope string
	Result                  MetricChartSnapshotResult
	Proof                   metricSnapshotProof
}

type storedMetricSnapshot struct {
	MetricChartSnapshotSummary
	Scope                   metricSnapshotScope
	SourceScope, QueryScope string
	Result                  *MetricChartSnapshotResult
	Proof                   metricSnapshotProof
}

// ValidMetricChartSnapshotID reports whether id is a canonical UUIDv7 snapshot identifier.
func ValidMetricChartSnapshotID(id string) bool {
	return validSystemID(id)
}

func (scope metricSnapshotScope) chartStreamArgs() (string, string, string, string, string) {
	if scope.Ref.Kind == metricChartDetailOwner {
		return "", scope.Ref.ChartID, scope.Ref.ProjectID, scope.AnchorTypeID, scope.Ref.RecordID
	}
	return scope.Ref.ChartID, "", "", "", ""
}

func persistMetricSnapshot(ctx context.Context, tx *sql.Tx, tenantID string, scope metricSnapshotScope,
	actorMemberID string, capture metricSnapshotCapture,
) (storedMetricSnapshot, error) {
	capture.Result.Buckets = sliceOrEmpty(capture.Result.Buckets)
	result, err := json.Marshal(capture.Result)
	if err != nil {
		return storedMetricSnapshot{}, err
	}
	capture.Proof.ProjectIDs = sliceOrEmpty(capture.Proof.ProjectIDs)
	capture.Proof.Fields = sliceOrEmpty(capture.Proof.Fields)
	capture.Proof.Records = sliceOrEmpty(capture.Proof.Records)
	capture.Proof.Nodes = sliceOrEmpty(capture.Proof.Nodes)
	proof, err := json.Marshal(capture.Proof)
	if err != nil {
		return storedMetricSnapshot{}, err
	}
	streamID, err := newSystemID()
	if err != nil {
		return storedMetricSnapshot{}, err
	}
	snapshotID, err := newSystemID()
	if err != nil {
		return storedMetricSnapshot{}, err
	}
	savedChart, detailChart, anchorProject, anchorType, anchorRecord := scope.chartStreamArgs()
	var sequence int64
	// Updating the stream makes concurrent repeatable-read captures conflict.
	// The caller retries the whole capture so its result and retention use one snapshot.
	if err := tx.QueryRowContext(ctx, `INSERT INTO metric_chart_snapshot_streams AS stream
		(tenant_id,id,owner_kind,saved_chart_id,detail_chart_id,anchor_project_id,anchor_type_id,anchor_record_id,write_revision)
		SELECT $1,$2::uuid,$3,NULLIF($4,'')::uuid,NULLIF($5,'')::uuid,NULLIF($6,''),NULLIF($7,''),NULLIF($8,'')::uuid,1
		WHERE $3='work_item_type_detail' OR EXISTS (
			SELECT 1 FROM metric_charts chart WHERE (chart.tenant_id,chart.id,chart.owner_kind)=($1,NULLIF($4,'')::uuid,$3)
			AND chart.deleted_at IS NULL AND CASE $3
				WHEN 'panorama_view' THEN chart.panorama_view_id=$9
				WHEN 'project_view' THEN (chart.project_view_id,chart.project_id)=($9,$10)
				WHEN 'metric_board' THEN chart.metric_board_id=NULLIF($11,'')::uuid
				ELSE false END
		)
		ON CONFLICT ON CONSTRAINT metric_chart_snapshot_streams_scope_key DO UPDATE
		SET write_revision=stream.write_revision+1
		RETURNING id,write_revision`, tenantID, streamID, scope.Ref.Kind,
		savedChart, detailChart, anchorProject, anchorType, anchorRecord, scope.Ref.ViewID,
		scope.Ref.ProjectID, scope.Ref.BoardID).Scan(&streamID, &sequence); err != nil {
		return storedMetricSnapshot{}, err
	}
	stored := storedMetricSnapshot{
		MetricChartSnapshotSummary: MetricChartSnapshotSummary{ID: snapshotID, ChartRevision: capture.ChartRevision},
		Scope:                      scope, SourceScope: capture.SourceScope, QueryScope: capture.QueryScope,
		Result: &capture.Result, Proof: capture.Proof,
	}
	if err := tx.QueryRowContext(ctx, `INSERT INTO metric_chart_snapshots
		(tenant_id,id,stream_id,sequence,captured_by_member_id,chart_revision,source_scope,query_scope,result,proof)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) RETURNING captured_at`,
		tenantID, snapshotID, streamID, sequence, actorMemberID, capture.ChartRevision, capture.SourceScope, capture.QueryScope,
		result, proof).Scan(&stored.CapturedAt); err != nil {
		return storedMetricSnapshot{}, err
	}
	stored.CapturedAt = stored.CapturedAt.UTC()
	if sequence > maxMetricChartSnapshots {
		if _, err := tx.ExecContext(ctx, `DELETE FROM metric_chart_snapshots
			WHERE (tenant_id,stream_id)=($1,$2) AND sequence <= $3`,
			tenantID, streamID, sequence-maxMetricChartSnapshots); err != nil {
			return storedMetricSnapshot{}, err
		}
	}
	return stored, nil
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
