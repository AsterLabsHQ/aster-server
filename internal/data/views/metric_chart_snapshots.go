package views

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

func validateMetricChartRef(ref MetricChartRef) error {
	if ValidMetricChartID(ref.ChartID) {
		switch ref.Kind {
		case metricChartPanoramaOwner:
			if configIdentifier.MatchString(ref.ViewID) && ref.ProjectID == "" && ref.BoardID == "" && ref.RecordID == "" {
				return nil
			}
		case metricChartProjectOwner:
			if configIdentifier.MatchString(ref.ViewID) && configIdentifier.MatchString(ref.ProjectID) && ref.BoardID == "" && ref.RecordID == "" {
				return nil
			}
		case metricChartBoardOwner:
			if ValidMetricBoardID(ref.BoardID) && ref.ProjectID == "" && ref.ViewID == "" && ref.RecordID == "" {
				return nil
			}
		case metricChartDetailOwner:
			if ValidWorkItemID(ref.RecordID) && configIdentifier.MatchString(ref.ProjectID) && ref.ViewID == "" && ref.BoardID == "" {
				return nil
			}
		}
	}
	return invalid("invalid_metric_chart_ref", "请选择有效的图表及其归属")
}

func snapshotStreamArgs(scope SnapshotScope) (string, string, string, string, string) {
	if scope.Ref.Kind == metricChartDetailOwner {
		return "", scope.Ref.ChartID, scope.Ref.ProjectID, scope.AnchorTypeID, scope.Ref.RecordID
	}
	return scope.Ref.ChartID, "", "", "", ""
}

func (s *Service) RefreshMetricChartSnapshot(ctx context.Context, actor Actor, input MetricChartSnapshotRefreshInput) (MetricChartSnapshot, error) {
	if actor.IsApplication() {
		return MetricChartSnapshot{}, applicationOperationForbidden()
	}
	if err := validateMetricChartRef(input.Chart); err != nil {
		return MetricChartSnapshot{}, err
	}
	if input.ChartRevision < 1 {
		return MetricChartSnapshot{}, invalid("invalid_revision", "请提供当前图表修订号")
	}
	for range 3 {
		snapshot, err := s.refreshMetricChartSnapshot(ctx, actor, input)
		var postgresError interface{ SQLState() string }
		if !errors.As(err, &postgresError) || postgresError.SQLState() != "40001" {
			return snapshot, err
		}
	}
	return MetricChartSnapshot{}, conflict("metric_chart_snapshot_refresh_conflict", "图表正在刷新，请重新尝试")
}

func (s *Service) refreshMetricChartSnapshot(ctx context.Context, actor Actor, input MetricChartSnapshotRefreshInput) (MetricChartSnapshot, error) {
	if s.collaborators.SnapshotCalculator == nil {
		return MetricChartSnapshot{}, errors.New("views: SnapshotCalculator collaborator is nil")
	}
	var snapshot MetricChartSnapshot
	err := s.tx.WithTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead}, func(tx *sql.Tx) error {
		if err := s.authorizeSnapshotHost(ctx, tx, actor, input.Chart); err != nil {
			return err
		}
		calculation, err := s.collaborators.SnapshotCalculator.CalculateSnapshot(ctx, tx, actor, input)
		if err != nil {
			return err
		}
		snapshot, err = PersistMetricSnapshotTx(ctx, tx, actor.TenantID(), calculation.Scope, actor.MemberID(), calculation)
		return err
	})
	return snapshot, err
}

func (s *Service) authorizeSnapshotHost(ctx context.Context, tx *sql.Tx, actor Actor, ref MetricChartRef) error {
	switch ref.Kind {
	case metricChartPanoramaOwner:
		_, err := s.lockPanoramaMetricChartView(ctx, tx, actor, ref.ViewID, false)
		return err
	case metricChartProjectOwner:
		_, err := s.findProjectViewMetricOwner(ctx, tx, actor, ref.ProjectID, ref.ViewID, true)
		return err
	case metricChartBoardOwner:
		_, err := s.findMetricBoard(ctx, tx, actor, ref.BoardID, true)
		return err
	default:
		return nil
	}
}

// PersistMetricSnapshotTx writes a captured metric chart snapshot inside the
// caller's RepeatableRead transaction and enforces the 12-snapshot retention
// window for its stream.
func PersistMetricSnapshotTx(ctx context.Context, tx *sql.Tx, tenantID string, scope SnapshotScope,
	actorMemberID string, capture SnapshotCalculation,
) (MetricChartSnapshot, error) {
	capture.Result.Buckets = sliceOrEmpty(capture.Result.Buckets)
	resultJSON, err := json.Marshal(capture.Result)
	if err != nil {
		return MetricChartSnapshot{}, err
	}
	proofJSON := capture.ProofJSON
	if len(proofJSON) == 0 {
		proofJSON = json.RawMessage(`{"projectIds":[],"fields":[],"records":[],"nodes":[]}`)
	}
	streamID, err := newSystemID()
	if err != nil {
		return MetricChartSnapshot{}, err
	}
	snapshotID, err := newSystemID()
	if err != nil {
		return MetricChartSnapshot{}, err
	}
	savedChart, detailChart, anchorProject, anchorType, anchorRecord := snapshotStreamArgs(scope)
	var sequence int64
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
		return MetricChartSnapshot{}, err
	}
	out := MetricChartSnapshot{
		MetricChartSnapshotSummary: MetricChartSnapshotSummary{
			ID:            snapshotID,
			ChartRevision: capture.ChartRevision,
		},
		Chart:     scope.Ref,
		Available: true,
		Result:    &capture.Result,
	}
	if err := tx.QueryRowContext(ctx, `INSERT INTO metric_chart_snapshots
		(tenant_id,id,stream_id,sequence,captured_by_member_id,chart_revision,source_scope,query_scope,result,proof)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) RETURNING captured_at`,
		tenantID, snapshotID, streamID, sequence, actorMemberID, capture.ChartRevision, capture.SourceScope, capture.QueryScope,
		resultJSON, []byte(proofJSON)).Scan(&out.CapturedAt); err != nil {
		return MetricChartSnapshot{}, err
	}
	out.CapturedAt = out.CapturedAt.UTC()
	if sequence > maxMetricChartSnapshots {
		if _, err := tx.ExecContext(ctx, `DELETE FROM metric_chart_snapshots
			WHERE (tenant_id,stream_id)=($1,$2) AND sequence <= $3`,
			tenantID, streamID, sequence-maxMetricChartSnapshots); err != nil {
			return MetricChartSnapshot{}, err
		}
	}
	return out, nil
}
