package metrics

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	metricsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/metrics"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

const (
	maxFlowMetricProjects = 20
	maxFlowMetricTypes    = 20
	maxFlowMetricDays     = 366

	flowMetricsSpaceAccessSQL = `SELECT s.base_time_zone, statement_timestamp()
		FROM active_spaces s
		JOIN space_effective_members m ON (m.tenant_id, m.space_id) = (s.tenant_id, s.id)
		WHERE (s.tenant_id, s.id, m.member_id) = ($1, $3, $2)
		  AND ` + authzsql.TenantMemberActiveSQL

	flowMetricsProjectAccessSQL = `SELECT p.id, grant_row.role = 'admin'
		FROM unnest($4::text[]) WITH ORDINALITY requested(id, position)
		JOIN active_projects p ON (p.tenant_id, p.id) = ($1, requested.id)
		JOIN project_members grant_row
		  ON (grant_row.tenant_id, grant_row.project_id, grant_row.member_id) = (p.tenant_id, p.id, $2)
		WHERE p.space_id = $3 AND ` + authzsql.TenantMemberActiveSQL + `
		ORDER BY requested.position`

	// A project that no pass has reached yet has no known time.
	flowMetricsCurrentThroughSQL = `SELECT CASE WHEN bool_and(progress.backfilled_at IS NOT NULL)
			THEN min(COALESCE(pending.occurred_at, statement_timestamp())) END
		FROM unnest($2::text[]) AS p(project_id)
		LEFT JOIN metric_status_span_progress progress ON (progress.tenant_id, progress.project_id) = ($1, p.project_id)
		LEFT JOIN LATERAL (SELECT min(next.occurred_at) AS occurred_at
			FROM unnest(ARRAY['work_item.created', 'work_item.status_changed', 'work_item.workflow_migrated', 'work_item.type_changed', 'work_item.terminated', 'work_item.resumed']) AS kind(name)
			CROSS JOIN LATERAL (SELECT relay.occurred_at FROM event_relay_queue relay
				WHERE (relay.tenant_id, relay.scope_kind, relay.scope_id, relay.event_type) = ($1, 'project', p.project_id, kind.name)
					AND relay.stream_sequence > progress.last_sequence
				ORDER BY relay.stream_sequence LIMIT 1) next) pending ON true`

	flowMetricsQueryPrefix = `WITH authorized_projects AS (
		SELECT project_id, is_admin
		FROM unnest($3::text[], $4::boolean[]) AS p(project_id, is_admin)
	),
	visible_records AS MATERIALIZED (
		SELECT r.tenant_id, r.project_id, r.id, r.created_at
		FROM authorized_projects p
		JOIN records r ON r.tenant_id = $1 AND r.project_id = p.project_id
		WHERE ($5::text[] IS NULL OR r.type_id = ANY($5::text[]))
		  AND `

	flowMetricsQuerySuffix = `
	),
	buckets AS (
		SELECT idx, start_at, end_at, snapshot_at, is_running
		FROM jsonb_to_recordset($6::jsonb) AS b(
			idx integer, start_at timestamptz, end_at timestamptz, snapshot_at timestamptz, is_running boolean
		)
	),
	window_bounds AS (
		SELECT min(start_at) AS min_start, max(snapshot_at) AS max_snap, bool_or(is_running) AS has_running
		FROM buckets
	),
	ordered_spans AS MATERIALIZED (
		SELECT s.project_id, s.record_id, s.status_category, s.entered_at, s.exited_at, s.synthetic,
			LAG(s.status_category) OVER (PARTITION BY s.project_id, s.record_id ORDER BY s.seq) AS prev_category
		FROM visible_records vr
		JOIN metric_work_item_status_spans s
		  ON (s.tenant_id, s.project_id, s.record_id) = (vr.tenant_id, vr.project_id, vr.id)
	),
	completed_items AS MATERIALIZED (
		SELECT o.project_id, o.record_id,
			MAX(o.entered_at) FILTER (WHERE o.status_category = 'done' AND COALESCE(o.prev_category, '') <> 'done') AS completed_at,
			MIN(o.entered_at) FILTER (WHERE o.status_category = 'in_progress') AS first_in_progress_at
		FROM ordered_spans o
		GROUP BY o.project_id, o.record_id
		HAVING bool_or(o.exited_at IS NULL AND o.status_category = 'done')
	),
	cfd_counts AS (
		SELECT b.idx,
			COUNT(*) FILTER (WHERE s.status_category = 'todo') AS todo_count,
			COUNT(*) FILTER (WHERE s.status_category = 'in_progress') AS in_progress_count,
			COUNT(*) FILTER (WHERE s.status_category = 'done') AS done_count
		FROM buckets b
		JOIN ordered_spans s ON (
			(NOT b.is_running AND s.entered_at < b.snapshot_at AND (s.exited_at IS NULL OR s.exited_at >= b.snapshot_at))
			OR
			(b.is_running AND s.entered_at <= b.snapshot_at AND (s.exited_at IS NULL OR s.exited_at > b.snapshot_at))
		)
		GROUP BY b.idx
	),
	completed_counts AS (
		SELECT b.idx, COUNT(*) AS completed_count
		FROM buckets b
		JOIN completed_items c ON (
			(NOT b.is_running AND c.completed_at >= b.start_at AND c.completed_at < b.end_at)
			OR
			(b.is_running AND c.completed_at >= b.start_at AND c.completed_at <= b.snapshot_at)
		)
		GROUP BY b.idx
	),
	cycle_samples AS (
		SELECT
			GREATEST(EXTRACT(EPOCH FROM (c.completed_at - vr.created_at)) / 3600.0, 0)::double precision AS lead_hours,
			CASE WHEN c.first_in_progress_at IS NOT NULL
				THEN GREATEST(EXTRACT(EPOCH FROM (c.completed_at - c.first_in_progress_at)) / 3600.0, 0)::double precision
			END AS cycle_hours
		FROM completed_items c
		JOIN visible_records vr ON (vr.project_id, vr.id) = (c.project_id, c.record_id)
		CROSS JOIN window_bounds wb
		WHERE c.completed_at >= wb.min_start
		  AND ((NOT wb.has_running AND c.completed_at < wb.max_snap) OR (wb.has_running AND c.completed_at <= wb.max_snap))
	),
	cycle_summary AS (
		SELECT
			COUNT(*)::bigint AS cycle_count,
			AVG(lead_hours)::double precision AS lead_avg,
			percentile_cont(0.5) WITHIN GROUP (ORDER BY lead_hours)::double precision AS lead_p50,
			percentile_cont(0.85) WITHIN GROUP (ORDER BY lead_hours)::double precision AS lead_p85,
			AVG(cycle_hours)::double precision AS cycle_avg,
			percentile_cont(0.5) WITHIN GROUP (ORDER BY cycle_hours)::double precision AS cycle_p50,
			percentile_cont(0.85) WITHIN GROUP (ORDER BY cycle_hours)::double precision AS cycle_p85
		FROM cycle_samples
	),
	synthetic_summary AS (
		SELECT COUNT(*)::bigint AS synthetic_items
		FROM (
			SELECT DISTINCT o.project_id, o.record_id
			FROM ordered_spans o
			CROSS JOIN window_bounds wb
			WHERE o.synthetic
			  AND ((NOT wb.has_running AND o.entered_at < wb.max_snap) OR (wb.has_running AND o.entered_at <= wb.max_snap))
		) syn
	)
	SELECT b.idx,
		COALESCE(cfd.todo_count, 0)::bigint,
		COALESCE(cfd.in_progress_count, 0)::bigint,
		COALESCE(cfd.done_count, 0)::bigint,
		COALESCE(comp.completed_count, 0)::bigint,
		cs.cycle_count,
		cs.lead_avg, cs.lead_p50, cs.lead_p85,
		cs.cycle_avg, cs.cycle_p50, cs.cycle_p85,
		ss.synthetic_items
	FROM buckets b
	LEFT JOIN cfd_counts cfd ON cfd.idx = b.idx
	LEFT JOIN completed_counts comp ON comp.idx = b.idx
	CROSS JOIN cycle_summary cs
	CROSS JOIN synthetic_summary ss
	ORDER BY b.idx ASC`
)

type flowBucketSpec struct {
	Index      int       `json:"idx"`
	Start      string    `json:"start"`
	End        string    `json:"end"`
	StartAt    time.Time `json:"start_at"`
	EndAt      time.Time `json:"end_at"`
	SnapshotAt time.Time `json:"snapshot_at"`
	IsRunning  bool      `json:"is_running"`
}

// QueryFlowMetrics computes cumulative flow counts, completed throughput, and
// lead/cycle time statistics for authorized work items in spaceID.
func (s *Service) QueryFlowMetrics(ctx context.Context, principal metricsquery.Caller, spaceID string, input metricsquery.FlowMetricsQueryInput) (metricsquery.FlowMetricsResult, error) {
	if s == nil || s.tx == nil {
		return metricsquery.FlowMetricsResult{}, platformdb.ErrNilDB
	}
	caller := queryCaller{Caller: principal}
	if caller.isApplication() {
		return metricsquery.FlowMetricsResult{}, applicationOperationForbidden()
	}
	if caller.Subject.Kind() != authz.Member || caller.tenantID() == "" || caller.memberID() == "" {
		return metricsquery.FlowMetricsResult{}, errs.Concealed("space_not_found", "空间不存在或无法访问")
	}
	if !configIdentifier.MatchString(spaceID) {
		return metricsquery.FlowMetricsResult{}, errs.Invalid("invalid_space", "请提供有效的空间标识")
	}
	fromDate, toDate, err := validateFlowMetricsInput(input)
	if err != nil {
		return metricsquery.FlowMetricsResult{}, err
	}

	var result metricsquery.FlowMetricsResult
	err = s.readOnly(ctx, func(tx *sql.Tx) error {
		var timeZone string
		var dbNow time.Time
		if err := tx.QueryRowContext(ctx, flowMetricsSpaceAccessSQL, caller.tenantID(), caller.memberID(), spaceID).Scan(&timeZone, &dbNow); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return errs.Concealed("space_not_found", "空间不存在或无法访问")
			}
			return err
		}
		if timeZone == "" {
			timeZone = "UTC"
		}
		loc, err := time.LoadLocation(timeZone)
		if err != nil {
			return err
		}
		now := dbNow.UTC()
		if s.now != nil {
			now = s.now().UTC()
		}

		projectRows, err := tx.QueryContext(ctx, flowMetricsProjectAccessSQL, caller.tenantID(), caller.memberID(), spaceID, input.ProjectIDs)
		if err != nil {
			return err
		}
		type projectGrant struct {
			id    string
			admin bool
		}
		grants, err := platformdb.ScanRows(projectRows, func(row platformdb.RowScanner) (projectGrant, error) {
			var g projectGrant
			err := row.Scan(&g.id, &g.admin)
			return g, err
		})
		if err != nil {
			return err
		}
		if len(grants) != len(input.ProjectIDs) {
			return errs.Concealed("project_not_found", "项目不存在或无法访问")
		}

		var currentThrough sql.NullTime
		if err := tx.QueryRowContext(ctx, flowMetricsCurrentThroughSQL, caller.tenantID(), input.ProjectIDs).Scan(&currentThrough); err != nil {
			return err
		}
		specs := buildFlowMetricBuckets(fromDate, toDate, input.Granularity, loc, now)
		result = metricsquery.FlowMetricsResult{
			TimeZone: timeZone,
			Buckets:  make([]metricsquery.FlowMetricsBucket, len(specs)),
		}
		if currentThrough.Valid {
			at := currentThrough.Time.UTC()
			result.CurrentThrough = &at
		}
		if len(specs) == 0 {
			return nil
		}

		if len(grants) >= 8 {
			if _, err := tx.ExecContext(ctx, sqlDisableJIT); err != nil {
				return err
			}
		}

		projectIDs := make([]string, len(grants))
		projectAdmins := make([]bool, len(grants))
		for i, g := range grants {
			projectIDs[i] = g.id
			projectAdmins[i] = g.admin
		}
		var typeIDs any
		if len(input.TypeIDs) > 0 {
			typeIDs = input.TypeIDs
		}
		rawBuckets, err := json.Marshal(specs)
		if err != nil {
			return err
		}

		rowVisible := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(2), authzsql.Ref("p.is_admin"), authzsql.Active)
		query := flowMetricsQueryPrefix + rowVisible + flowMetricsQuerySuffix
		rows, err := tx.QueryContext(ctx, query, caller.tenantID(), caller.memberID(), projectIDs, projectAdmins, typeIDs, string(rawBuckets))
		if err != nil {
			return err
		}
		defer rows.Close()

		for rows.Next() {
			var idx int
			var todo, inProgress, done, completed int64
			var cycleCount, syntheticItems int64
			var leadAvg, leadP50, leadP85 sql.NullFloat64
			var cycleAvg, cycleP50, cycleP85 sql.NullFloat64
			if err := rows.Scan(
				&idx, &todo, &inProgress, &done, &completed,
				&cycleCount,
				&leadAvg, &leadP50, &leadP85,
				&cycleAvg, &cycleP50, &cycleP85,
				&syntheticItems,
			); err != nil {
				return err
			}
			result.Buckets[idx] = metricsquery.FlowMetricsBucket{
				Start:      specs[idx].Start,
				End:        specs[idx].End,
				Todo:       todo,
				InProgress: inProgress,
				Done:       done,
				Completed:  completed,
			}
			result.Cycle = metricsquery.FlowMetricsCycle{
				Count: cycleCount,
				LeadHours: metricsquery.FlowMetricsDurationStats{
					Average: nullFloatPtr(leadAvg),
					P50:     nullFloatPtr(leadP50),
					P85:     nullFloatPtr(leadP85),
				},
				CycleHours: metricsquery.FlowMetricsDurationStats{
					Average: nullFloatPtr(cycleAvg),
					P50:     nullFloatPtr(cycleP50),
					P85:     nullFloatPtr(cycleP85),
				},
			}
			result.SyntheticItems = syntheticItems
		}
		return rows.Err()
	})
	if err != nil {
		return metricsquery.FlowMetricsResult{}, err
	}
	return result, nil
}

func validateFlowMetricsInput(input metricsquery.FlowMetricsQueryInput) (time.Time, time.Time, error) {
	if len(input.ProjectIDs) < 1 || !validDefinitionIDs(input.ProjectIDs, maxFlowMetricProjects) {
		return time.Time{}, time.Time{}, errs.Invalid("invalid_flow_metrics_query", "请选择 1 至 20 个不同且有效的项目")
	}
	if input.TypeIDs != nil && (len(input.TypeIDs) < 1 || !validDefinitionIDs(input.TypeIDs, maxFlowMetricTypes)) {
		return time.Time{}, time.Time{}, errs.Invalid("invalid_flow_metrics_query", "工作项类型筛选须为 1 至 20 个不同且有效的类型标识")
	}
	fromDate, ok := parseFlowDate(input.From)
	if !ok {
		return time.Time{}, time.Time{}, errs.Invalid("invalid_flow_metrics_query", "查询日期范围须有效且不超过 366 天")
	}
	toDate, ok := parseFlowDate(input.To)
	if !ok || fromDate.After(toDate) || toDate.After(fromDate.AddDate(0, 0, maxFlowMetricDays-1)) {
		return time.Time{}, time.Time{}, errs.Invalid("invalid_flow_metrics_query", "查询日期范围须有效且不超过 366 天")
	}
	switch input.Granularity {
	case "day", "week", "month":
	default:
		return time.Time{}, time.Time{}, errs.Invalid("invalid_flow_metrics_query", "统计粒度须为 day、week 或 month")
	}
	return fromDate, toDate, nil
}

func parseFlowDate(value string) (time.Time, bool) {
	parsed, err := time.Parse(time.DateOnly, value)
	if err != nil || parsed.Year() < 1 || parsed.Year() > 9999 || parsed.Format(time.DateOnly) != value {
		return time.Time{}, false
	}
	return parsed, true
}

// buildFlowMetricBuckets divides [fromDate, toDate] into calendar day, ISO week
// (Monday..Sunday), or calendar month buckets in loc, clamping boundary buckets
// to [fromDate, toDate], evaluating the running bucket at now, and omitting
// future buckets.
func buildFlowMetricBuckets(fromDate, toDate time.Time, granularity string, loc *time.Location, now time.Time) []flowBucketSpec {
	var specs []flowBucketSpec
	for cur := fromDate; !cur.After(toDate); {
		var bucketEnd time.Time
		switch granularity {
		case "day":
			bucketEnd = cur
		case "week":
			offset := (int(cur.Weekday()) + 6) % 7
			bucketEnd = cur.AddDate(0, 0, 6-offset)
		case "month":
			bucketEnd = time.Date(cur.Year(), cur.Month()+1, 0, 0, 0, 0, 0, time.UTC)
		}
		if bucketEnd.After(toDate) {
			bucketEnd = toDate
		}
		startAt := time.Date(cur.Year(), cur.Month(), cur.Day(), 0, 0, 0, 0, loc)
		if startAt.After(now) {
			break
		}
		nextDay := bucketEnd.AddDate(0, 0, 1)
		endAt := time.Date(nextDay.Year(), nextDay.Month(), nextDay.Day(), 0, 0, 0, 0, loc)
		isRunning := now.Before(endAt)
		snapshotAt := endAt
		if isRunning {
			snapshotAt = now
		}
		specs = append(specs, flowBucketSpec{
			Index:      len(specs),
			Start:      cur.Format(time.DateOnly),
			End:        bucketEnd.Format(time.DateOnly),
			StartAt:    startAt.UTC(),
			EndAt:      endAt.UTC(),
			SnapshotAt: snapshotAt.UTC(),
			IsRunning:  isRunning,
		})
		cur = nextDay
	}
	return specs
}

func nullFloatPtr(v sql.NullFloat64) *float64 {
	if !v.Valid {
		return nil
	}
	out := v.Float64
	return &out
}
