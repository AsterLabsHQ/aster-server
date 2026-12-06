package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"time"
	"unicode/utf8"
)

const maxMetricBoardChartLayoutBytes = 8 * 1024

type MetricBoardChartInput struct {
	MetricChartInput
	Source MetricBoardChartSource `json:"source"`
	Layout json.RawMessage        `json:"layout,omitempty"`
}

type MetricBoardChart struct {
	MetricChart
	Source *MetricBoardChartSource `json:"source,omitempty"`
	Layout json.RawMessage         `json:"layout,omitempty"`
}

type metricBoardChartSettings struct {
	Source MetricBoardChartSource `json:"source"`
	Layout json.RawMessage        `json:"layout,omitempty"`
}

type MetricBoardChartResult struct {
	Snapshot           *MetricChartSnapshotSummary `json:"snapshot,omitempty"`
	BoardRevision      int64                       `json:"boardRevision"`
	ChartRevision      int64                       `json:"chartRevision"`
	SourceRevision     string                      `json:"sourceRevision"`
	Buckets            []PanoramaMetricBucket      `json:"buckets"`
	Pivot              *MetricChartPivotResult     `json:"pivot,omitempty"`
	PermissionFiltered bool                        `json:"permissionFiltered,omitempty"`
}

type MetricBoardChartDrilldownInput struct {
	Keys           []*string `json:"keys"`
	MeasureID      string    `json:"measureId"`
	BoardRevision  int64     `json:"boardRevision"`
	ChartRevision  int64     `json:"chartRevision"`
	SourceRevision string    `json:"sourceRevision"`
	Limit          int       `json:"limit,omitempty"`
	Cursor         string    `json:"cursor,omitempty"`
}

type MetricBoardChartDrilldownPage struct {
	Items              []PanoramaMetricDrilldownItem `json:"items"`
	BoardRevision      int64                         `json:"boardRevision"`
	ChartRevision      int64                         `json:"chartRevision"`
	SourceRevision     string                        `json:"sourceRevision"`
	NextCursor         string                        `json:"nextCursor,omitempty"`
	PermissionFiltered bool                          `json:"permissionFiltered,omitempty"`
}

func (s *Store) MetricBoardCharts(ctx context.Context, actor Principal, boardID string) ([]MetricBoardChart, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	board, err := findMetricBoard(ctx, tx, actor, boardID, false)
	if err != nil {
		return nil, err
	}
	charts, err := listMetricCharts(ctx, tx, actor.TenantID, metricBoardChartOwner(board.ID))
	if err != nil {
		return nil, err
	}
	results := make([]MetricBoardChart, len(charts))
	for i, chart := range charts {
		results[i], err = projectMetricBoardChart(ctx, tx, actor, board, chart)
		if err != nil {
			return nil, err
		}
	}
	return results, tx.Commit()
}

func (s *Store) MetricBoardChart(ctx context.Context, actor Principal, boardID, chartID string) (MetricBoardChart, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return MetricBoardChart{}, err
	}
	defer tx.Rollback()
	board, chart, err := findMetricBoardChart(ctx, tx, actor, boardID, chartID)
	if err != nil {
		return MetricBoardChart{}, err
	}
	result, err := projectMetricBoardChart(ctx, tx, actor, board, chart)
	if err != nil {
		return MetricBoardChart{}, err
	}
	return result, tx.Commit()
}

func (s *Store) QueryMetricBoardChart(ctx context.Context, actor Principal, boardID, chartID string) (MetricBoardChartResult, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return MetricBoardChartResult{}, err
	}
	defer tx.Rollback()
	board, chart, err := findMetricBoardChart(ctx, tx, actor, boardID, chartID)
	if err != nil {
		return MetricBoardChartResult{}, err
	}
	result, err := evaluateMetricBoardChart(ctx, tx, s.regionalHolidays, actor, board, chart)
	if err != nil {
		return MetricBoardChartResult{}, err
	}
	return result, tx.Commit()
}

func evaluateMetricBoardChart(ctx context.Context, tx *sql.Tx, holidays RegionalHolidayReader, actor Principal, board MetricBoard, chart MetricChart) (MetricBoardChartResult, error) {
	if chart.UpdateMode == metricChartSnapshotMode {
		snapshot, err := queryLatestMetricSnapshot(ctx, tx, actor, MetricChartRef{Kind: metricChartBoardOwner, BoardID: board.ID, ChartID: chart.ID})
		if err != nil {
			return MetricBoardChartResult{}, err
		}
		return MetricBoardChartResult{BoardRevision: board.Revision, ChartRevision: chart.Revision,
			SourceRevision: recordQueryChecksum([]byte(snapshot.ID)), Buckets: snapshot.Result.Buckets,
			Pivot: snapshot.Result.Pivot, Snapshot: &snapshot.MetricChartSnapshotSummary, PermissionFiltered: true}, nil
	}
	plan, display, err := prepareSavedMetricBoardChart(ctx, tx, holidays, actor, board, chart, true)
	if err != nil {
		return MetricBoardChartResult{}, err
	}
	result, err := queryPreparedPanoramaMetrics(ctx, tx, actor, board.Revision, plan)
	if err != nil {
		return MetricBoardChartResult{}, metricBoardChartQueryError(err)
	}
	if err := applyMetricChartDisplay(display, &result); err != nil {
		return MetricBoardChartResult{}, metricBoardChartQueryError(err)
	}
	sourceRevision, err := metricBoardChartSourceRevision(ctx, tx, actor, board, chart, plan)
	if err != nil {
		return MetricBoardChartResult{}, err
	}
	return MetricBoardChartResult{BoardRevision: board.Revision, ChartRevision: chart.Revision, Buckets: result.Buckets,
		SourceRevision: sourceRevision, Pivot: result.Pivot, PermissionFiltered: result.PermissionFiltered}, nil
}

func (s *Store) DrilldownMetricBoardChart(ctx context.Context, actor Principal, boardID, chartID string,
	input MetricBoardChartDrilldownInput,
) (MetricBoardChartDrilldownPage, error) {
	if len(input.SourceRevision) != 43 {
		return MetricBoardChartDrilldownPage{}, invalidPanoramaMetricDrilldown("请提供图表查询返回的数据源版本")
	}
	if decoded, err := base64.RawURLEncoding.Strict().DecodeString(input.SourceRevision); err != nil || len(decoded) != 32 {
		return MetricBoardChartDrilldownPage{}, invalidPanoramaMetricDrilldown("请提供图表查询返回的数据源版本")
	}
	drilldown := metricDrilldownInput[int64]{Keys: input.Keys, MeasureID: input.MeasureID, ViewRevision: input.BoardRevision,
		ChartRevision: input.ChartRevision, Limit: input.Limit, Cursor: input.Cursor}
	if err := normalizeNumericMetricDrilldown(&drilldown, boardID, true); err != nil {
		return MetricBoardChartDrilldownPage{}, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return MetricBoardChartDrilldownPage{}, err
	}
	defer tx.Rollback()
	board, chart, err := findMetricBoardChart(ctx, tx, actor, boardID, chartID)
	if err != nil {
		return MetricBoardChartDrilldownPage{}, err
	}
	if board.Revision != input.BoardRevision {
		return MetricBoardChartDrilldownPage{}, staleMetricBoardRevision()
	}
	if chart.Revision != input.ChartRevision {
		return MetricBoardChartDrilldownPage{}, staleMetricChartRevision()
	}
	if chart.UpdateMode == metricChartSnapshotMode {
		return MetricBoardChartDrilldownPage{}, metricChartSnapshotDrilldownUnsupported()
	}
	plan, _, err := prepareSavedMetricBoardChart(ctx, tx, s.regionalHolidays, actor, board, chart, true)
	if err != nil {
		return MetricBoardChartDrilldownPage{}, err
	}
	sourceRevision, err := metricBoardChartSourceRevision(ctx, tx, actor, board, chart, plan)
	if err != nil {
		return MetricBoardChartDrilldownPage{}, err
	}
	if sourceRevision != input.SourceRevision {
		return MetricBoardChartDrilldownPage{}, conflict("stale_metric_board_source", "图表数据源已变更，请重新查询图表")
	}
	scope := metricBoardChartDrilldownView(board)
	page, err := queryNumericMetricDrilldown(ctx, tx, actor, scope, chart.ID, plan, drilldown)
	if err != nil {
		return MetricBoardChartDrilldownPage{}, metricBoardChartQueryError(err)
	}
	return MetricBoardChartDrilldownPage{Items: page.Items, BoardRevision: board.Revision, ChartRevision: chart.Revision,
		SourceRevision: sourceRevision, NextCursor: page.NextCursor, PermissionFiltered: page.PermissionFiltered}, tx.Commit()
}

func metricBoardChartDrilldownView(board MetricBoard) numericMetricDrilldownHost {
	return numericMetricDrilldownHost{ID: board.ID, Revision: board.Revision, Sort: recordQueryCreatedDesc}
}

func metricBoardChartSourceRevision(ctx context.Context, tx *sql.Tx, actor Principal, board MetricBoard, chart MetricChart,
	plan panoramaMetricPlan,
) (string, error) {
	view := metricBoardChartDrilldownView(board)
	state, _, err := metricDrilldownSourceState(ctx, tx, actor, view.Revision, view.Sort, plan)
	if err != nil {
		return "", err
	}
	parts, err := json.Marshal([]any{"metric_board_source", actor.TenantID, actor.MemberID, actor.AppID,
		actor.InstallationID, board.ID, board.Revision, chart.ID, chart.Revision, state})
	if err != nil {
		return "", err
	}
	return recordQueryChecksum(parts), nil
}

func findMetricBoardChart(ctx context.Context, tx *sql.Tx, actor Principal, boardID, chartID string) (MetricBoard, MetricChart, error) {
	board, err := findMetricBoard(ctx, tx, actor, boardID, false)
	if err != nil {
		return MetricBoard{}, MetricChart{}, err
	}
	chart, err := findMetricChart(ctx, tx, actor.TenantID, metricBoardChartOwner(board.ID), chartID)
	return board, chart, err
}

func prepareSavedMetricBoardChart(ctx context.Context, tx *sql.Tx, holidays RegionalHolidayReader, actor Principal, board MetricBoard, chart MetricChart, execute bool,
) (panoramaMetricPlan, MetricChartDisplay, error) {
	published := actor.IsApplication() || chart.UpdateMode == metricChartSnapshotMode
	plan, err := prepareMetricBoardChartPlan(ctx, tx, holidays, actor, board, chart.board.Source, chart.panoramaPublication, published, *chart.Query, execute)
	if err != nil {
		return panoramaMetricPlan{}, MetricChartDisplay{}, metricBoardChartQueryError(err)
	}
	display, err := normalizeMetricChartDisplay(*chart.Display, plan.input)
	return plan, display, metricBoardChartQueryError(err)
}

func projectMetricBoardChart(ctx context.Context, tx *sql.Tx, actor Principal, board MetricBoard, chart MetricChart) (MetricBoardChart, error) {
	result := MetricBoardChart{MetricChart: chart, Layout: chart.board.Layout}
	_, display, err := prepareSavedMetricBoardChart(ctx, tx, nil, actor, board, chart, false)
	if err != nil {
		var problem *Error
		if !errors.As(err, &problem) || (problem.Code != "metric_chart_unavailable" && problem.Code != "application_operation_forbidden") {
			return MetricBoardChart{}, err
		}
		result.Available, result.Query, result.Display = false, nil, nil
		return result, nil
	}
	result.Available, result.Display = true, &display
	if board.CanEdit {
		result.Source = &chart.board.Source
	} else {
		result.Query = nil
	}
	return result, nil
}

func (s *Store) CreateMetricBoardChart(ctx context.Context, actor Principal, boardID string, input MetricBoardChartInput) (MetricBoardChart, error) {
	if input.Revision != 0 {
		return MetricBoardChart{}, invalid("invalid_metric_chart", "新建图表时请省略修订号")
	}
	return s.saveMetricBoardChart(ctx, actor, boardID, "", input)
}

func (s *Store) UpdateMetricBoardChart(ctx context.Context, actor Principal, boardID, chartID string,
	input MetricBoardChartInput,
) (MetricBoardChart, error) {
	if err := validateMetricBoardChartVersion(chartID, input.Revision); err != nil {
		return MetricBoardChart{}, err
	}
	return s.saveMetricBoardChart(ctx, actor, boardID, chartID, input)
}

func (s *Store) saveMetricBoardChart(ctx context.Context, actor Principal, boardID, chartID string, input MetricBoardChartInput) (MetricBoardChart, error) {
	if actor.IsApplication() {
		return MetricBoardChart{}, applicationOperationForbidden()
	}
	chart, err := normalizeMetricChart(input.MetricChartInput)
	if err != nil {
		return MetricBoardChart{}, err
	}
	source, err := normalizeMetricBoardChartSource(input.Source)
	if err != nil {
		return MetricBoardChart{}, err
	}
	layout, err := normalizeMetricBoardChartLayout(input.Layout)
	if err != nil {
		return MetricBoardChart{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return MetricBoardChart{}, err
	}
	defer tx.Rollback()
	if err := lockTenantDirectory(ctx, tx, actor.TenantID, false); err != nil {
		return MetricBoardChart{}, err
	}
	board, err := findMetricBoard(ctx, tx, actor, boardID, false)
	if err != nil {
		return MetricBoardChart{}, err
	}
	if !board.CanEdit {
		return MetricBoardChart{}, metricBoardChartEditForbidden()
	}
	chart.panoramaPublication, err = lockMetricBoardChartSourceProjects(ctx, tx, actor, board, source)
	if err != nil {
		return MetricBoardChart{}, err
	}
	board, err = findMetricBoard(ctx, tx, actor, boardID, true)
	if err != nil {
		return MetricBoardChart{}, err
	}
	layout, err = canonicalMetricBoardChartLayout(ctx, tx, layout)
	if err != nil {
		return MetricBoardChart{}, err
	}
	chart.ID, chart.Owner = chartID, metricBoardChartOwner(board.ID)
	chart.board = &metricBoardChartSettings{Source: source, Layout: layout}
	action, err := persistMetricChart(ctx, tx, actor.TenantID, &chart, input.Revision, func() error {
		_, err := prepareMetricBoardChartPlan(ctx, tx, nil, actor, board, source, chart.panoramaPublication, true, *chart.Query, false)
		return err
	})
	if err != nil {
		return MetricBoardChart{}, err
	}
	if action != "" {
		if err := s.appendMetricBoardChartEvent(ctx, tx, actor, board, chart, action); err != nil {
			return MetricBoardChart{}, err
		}
	}
	return MetricBoardChart{MetricChart: chart, Source: &source, Layout: layout}, tx.Commit()
}

func (s *Store) DeleteMetricBoardChart(ctx context.Context, actor Principal, boardID, chartID string, revision int64) error {
	if err := validateMetricBoardChartVersion(chartID, revision); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	board, err := findMetricBoard(ctx, tx, actor, boardID, true)
	if err != nil {
		return err
	}
	chart, err := deleteMetricChart(ctx, tx, actor, metricBoardChartOwner(board.ID), chartID, revision)
	if err != nil {
		return err
	}
	if err := s.appendMetricBoardChartEvent(ctx, tx, actor, board, chart, "deleted"); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) MetricBoardChartRecycleBin(ctx context.Context, actor Principal, boardID string, input RecordPageQuery) (MetricChartRecycleBinPage, error) {
	if actor.IsApplication() {
		return MetricChartRecycleBinPage{}, applicationOperationForbidden()
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return MetricChartRecycleBinPage{}, err
	}
	defer tx.Rollback()
	board, err := findMetricBoard(ctx, tx, actor, boardID, false)
	if err != nil {
		return MetricChartRecycleBinPage{}, err
	}
	if !board.CanEdit {
		return MetricChartRecycleBinPage{}, metricBoardChartEditForbidden()
	}
	page, err := listDeletedMetricCharts(ctx, tx, actor, metricBoardChartOwner(board.ID), input)
	if err != nil {
		return MetricChartRecycleBinPage{}, err
	}
	return page, tx.Commit()
}

func (s *Store) RestoreMetricBoardChartFromRecycleBin(ctx context.Context, actor Principal, boardID, chartID string,
	revision int64,
) (MetricChartRecycleBinEntry, error) {
	if err := validateMetricBoardChartVersion(chartID, revision); err != nil {
		return MetricChartRecycleBinEntry{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return MetricChartRecycleBinEntry{}, err
	}
	defer tx.Rollback()
	board, err := findMetricBoard(ctx, tx, actor, boardID, true)
	if err != nil {
		return MetricChartRecycleBinEntry{}, err
	}
	entry, err := restoreMetricChart(ctx, tx, actor.TenantID, metricBoardChartOwner(board.ID), chartID, revision)
	if err != nil {
		return MetricChartRecycleBinEntry{}, err
	}
	chart := MetricChart{ID: entry.ID, Owner: entry.Owner, Revision: entry.Revision}
	if err := s.appendMetricBoardChartEvent(ctx, tx, actor, board, chart, "restored"); err != nil {
		return MetricChartRecycleBinEntry{}, err
	}
	return entry, tx.Commit()
}

func validateMetricBoardChartVersion(chartID string, revision int64) error {
	if !ValidMetricChartID(chartID) || revision < 1 {
		return invalid("invalid_metric_chart", "请选择有效的指标图表和当前修订号")
	}
	return nil
}

func metricBoardChartEditForbidden() error {
	return &Error{Code: "metric_board_edit_forbidden", Message: "需要度量看板协作者或管理员权限", Status: 403}
}

func normalizeMetricBoardChartLayout(layout json.RawMessage) (json.RawMessage, error) {
	if len(layout) == 0 {
		return nil, nil
	}
	trimmed := bytes.TrimSpace(layout)
	if len(layout) > maxProjectDefinitionBytes || len(trimmed) == 0 || trimmed[0] != '{' || !utf8.Valid(trimmed) || !json.Valid(trimmed) {
		return nil, invalidMetricBoardChartLayout()
	}
	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	decoder.UseNumber()
	var properties map[string]any
	if err := decoder.Decode(&properties); err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(properties)
	if err == nil && len(encoded) > maxMetricBoardChartLayoutBytes {
		return nil, invalidMetricBoardChartLayout()
	}
	return encoded, err
}

func invalidMetricBoardChartLayout() error {
	return invalid("invalid_metric_chart_layout", "度量看板图表的布局必须是最多 8 KiB 且可保存的 JSON 对象")
}

func canonicalMetricBoardChartLayout(ctx context.Context, tx *sql.Tx, layout json.RawMessage) (json.RawMessage, error) {
	if len(layout) == 0 {
		return nil, nil
	}
	var canonical string
	if err := tx.QueryRowContext(ctx, `SELECT ($1::text)::jsonb::text`, string(layout)).Scan(&canonical); err != nil {
		var postgresError interface{ SQLState() string }
		if errors.As(err, &postgresError) {
			switch postgresError.SQLState() {
			case "22P02", "22P05", "22003", "54001":
				return nil, invalidMetricBoardChartLayout()
			}
		}
		return nil, err
	}
	if len(canonical) > maxMetricBoardChartLayoutBytes {
		return nil, invalidMetricBoardChartLayout()
	}
	return json.RawMessage(canonical), nil
}

func encodeMetricBoardChartSettings(settings *metricBoardChartSettings) (*string, error) {
	if settings == nil {
		return nil, nil
	}
	data := *settings
	layout, err := normalizeMetricBoardChartLayout(data.Layout)
	if err != nil {
		return nil, err
	}
	data.Layout = layout
	serialized, err := json.Marshal(data)
	if err != nil {
		return nil, err
	}
	if len(serialized) > maxProjectDefinitionBytes {
		return nil, invalid("invalid_metric_chart", "单个看板图表的数据源和布局配置最多 1 MiB")
	}
	encoded := string(serialized)
	return &encoded, nil
}

func sameMetricBoardChartSettings(ctx context.Context, tx *sql.Tx, a, b *string) (bool, error) {
	if a == nil || b == nil {
		return a == b, nil
	}
	if *a == *b {
		return true, nil
	}
	var same bool
	err := tx.QueryRowContext(ctx, `SELECT $1::jsonb=$2::jsonb`, *a, *b).Scan(&same)
	return same, err
}

func (s *Store) appendMetricBoardChartEvent(ctx context.Context, tx *sql.Tx, actor Principal, board MetricBoard, chart MetricChart, action string) error {
	resource := eventResource{Type: "metric_chart", ID: chart.ID, Revision: chart.Revision}
	details := metricChartEventDetails(chart)
	if board.ProjectID != "" {
		return appendEvent(ctx, tx, actor, board.ProjectID, "project.metric_chart_"+action, resource, details)
	}
	return s.appendSpaceEvent(ctx, tx, actor, board.SpaceID, "space.metric_chart_"+action, resource,
		time.Now().UTC(), details, details)
}
