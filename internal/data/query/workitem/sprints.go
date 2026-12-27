package workitem

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
)

func sprintStateRank(state string) int {
	switch state {
	case workitemquery.SprintStateActive:
		return 0
	case workitemquery.SprintStatePlanned:
		return 1
	default:
		return 2
	}
}

type sprintListCursor struct {
	Scope       string     `json:"scope"`
	StateRank   int        `json:"r"`
	StartDate   string     `json:"sd,omitempty"`
	CompletedAt *time.Time `json:"ca,omitempty"`
	ID          string     `json:"id"`
}

func parseSprintListPagination(input workitemquery.ProjectSprintQuery, actor workitemmodel.Actor, projectID string) (int, sprintListCursor, error) {
	if input.TypeID != "" && !workitemquery.ConfigIdentifier.MatchString(input.TypeID) {
		return 0, sprintListCursor{}, errs.Invalid("invalid_identifier", "工作项类型标识无效")
	}
	switch input.State {
	case "", workitemquery.SprintStatePlanned, workitemquery.SprintStateActive, workitemquery.SprintStateCompleted:
	default:
		return 0, sprintListCursor{}, errs.Invalid("invalid_sprint_query", "迭代状态须为 planned、active 或 completed")
	}
	limit, err := workitemmodel.RecordPageLimit(input.Limit)
	if err != nil {
		return 0, sprintListCursor{}, err
	}
	scopeBytes, err := json.Marshal([]string{actor.TenantID(), actor.MemberID(), projectID, input.TypeID, input.State})
	if err != nil {
		return 0, sprintListCursor{}, err
	}
	scope := recordQueryChecksum(scopeBytes)
	if input.Cursor == "" {
		return limit, sprintListCursor{Scope: scope}, nil
	}
	invalidCursor := errs.Invalid("invalid_cursor", "迭代分页标识无效")
	var pos sprintListCursor
	if !validate.DecodeCursor(input.Cursor, 512, &pos) || pos.Scope != scope ||
		!workitemmodel.ValidWorkItemID(pos.ID) || pos.StateRank < 0 || pos.StateRank > 2 ||
		(input.State != "" && pos.StateRank != sprintStateRank(input.State)) {
		return 0, sprintListCursor{}, invalidCursor
	}
	if pos.StartDate != "" {
		if _, err := time.Parse(time.DateOnly, pos.StartDate); err != nil {
			return 0, sprintListCursor{}, invalidCursor
		}
	}
	if (pos.StateRank == 2 && (pos.StartDate != "" || pos.CompletedAt == nil || pos.CompletedAt.IsZero())) ||
		(pos.StateRank != 2 && pos.CompletedAt != nil) {
		return 0, sprintListCursor{}, invalidCursor
	}
	return limit, pos, nil
}

func encodeSprintListCursor(scope string, item workitemquery.SprintSummary) (string, error) {
	pos := sprintListCursor{
		Scope:     scope,
		StateRank: sprintStateRank(item.State),
		ID:        item.ID,
	}
	if pos.StateRank == 2 {
		pos.CompletedAt = item.CompletedAt
	} else {
		pos.StartDate = item.StartDate
	}
	encoded, err := json.Marshal(pos)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(encoded), nil
}

const (
	sprintRowCoreSQL = `SELECT
			r.id,
			` + sqlRecordDisplayCode + ` AS display_code,
			r.title,
			r.type_id,
			r.status,
			CASE
				WHEN COALESCE(status_def.category, 'todo') = 'done' THEN 'completed'
				WHEN COALESCE(status_def.category, 'todo') = 'in_progress' AND r.terminated_at IS NOT NULL THEN 'completed'
				WHEN COALESCE(status_def.category, 'todo') = 'in_progress' THEN 'active'
				ELSE 'planned'
			END AS state,
			CASE
				WHEN COALESCE(status_def.category, 'todo') = 'done' THEN 2
				WHEN COALESCE(status_def.category, 'todo') = 'in_progress' AND r.terminated_at IS NOT NULL THEN 2
				WHEN COALESCE(status_def.category, 'todo') = 'in_progress' THEN 0
				ELSE 1
			END AS state_rank,
			r.planned_start_date,
			COALESCE(to_char(r.planned_start_date, 'YYYY-MM-DD'), '') AS start_date,
			COALESCE(to_char(r.planned_due_date, 'YYYY-MM-DD'), '') AS due_date,
			r.status_entered_at,
			CASE
				WHEN COALESCE(status_def.category, 'todo') = 'done'
					THEN COALESCE(r.status_entered_at, r.updated_at, r.created_at)
				WHEN COALESCE(status_def.category, 'todo') = 'in_progress' AND r.terminated_at IS NOT NULL
					THEN r.terminated_at
				ELSE NULL
			END AS completed_at
		FROM records r
		JOIN project_record_flows flow
		  ON (flow.tenant_id, flow.project_id, flow.config_revision, flow.type_id, flow.flow_key)
		   = (r.tenant_id, r.project_id, r.flow_config_revision, r.type_id, r.flow_key)
		LEFT JOIN LATERAL (
			SELECT def->>'category' AS category
			FROM jsonb_array_elements(flow.snapshot->'statuses') AS def
			WHERE def->>'id' = r.status
			LIMIT 1
		) status_def ON true
		WHERE (r.tenant_id, r.project_id) = ($1, $2)`

	// An empty sprint can run for days before its first (possibly hidden) addition.
	sprintStartedAtSQL = `CASE WHEN p.state IN ('active', 'completed') THEN COALESCE(
			(SELECT min(LEAST(e.added_at, p.completed_at)) FROM sprint_scope_entries e
			 WHERE (e.tenant_id, e.project_id, e.sprint_id) = ($1, $2, p.id) AND e.initial),
			(SELECT min(ev.occurred_at) FROM audit_events ev
			 WHERE (ev.tenant_id, ev.project_id, ev.resource_type, ev.resource_id) = ($1, $2, 'work_item', p.id::text)
			   AND ev.event_type IN ('work_item.created', 'work_item.status_changed', 'work_item.workflow_migrated', 'work_item.type_changed')
			   AND ev.details->>'statusCategory' = 'in_progress'
			   AND ev.occurred_at >= COALESCE((
				   SELECT max(prior.occurred_at) FROM audit_events prior
				   WHERE (prior.tenant_id, prior.project_id, prior.resource_type, prior.resource_id) = ($1, $2, 'work_item', p.id::text)
				     AND prior.event_type IN ('work_item.status_changed', 'work_item.workflow_migrated', 'work_item.type_changed')
				     AND prior.details->>'statusCategory' = 'todo'
			   ), '-infinity'::timestamptz)),
			CASE WHEN p.state = 'active' THEN p.status_entered_at ELSE p.completed_at END
		) END`
)

func scanSprintSummary(row platformdb.RowScanner) (workitemquery.SprintSummary, error) {
	var item workitemquery.SprintSummary
	var startedAt, completedAt sql.NullTime
	err := row.Scan(
		&item.ID, &item.DisplayCode, &item.Title, &item.TypeID, &item.Status, &item.State,
		&item.StartDate, &item.DueDate, &startedAt, &completedAt,
	)
	if startedAt.Valid {
		t := startedAt.Time.UTC()
		item.StartedAt = &t
	}
	if completedAt.Valid {
		t := completedAt.Time.UTC()
		item.CompletedAt = &t
	}
	return item, err
}

func (s *projectReader) ListProjectSprints(ctx context.Context, actor workitemmodel.Actor, projectID string, input workitemquery.ProjectSprintQuery) (workitemquery.ProjectSprintPage, error) {
	limit, cursor, err := parseSprintListPagination(input, actor, projectID)
	if err != nil {
		return workitemquery.ProjectSprintPage{}, err
	}
	page := workitemquery.ProjectSprintPage{Items: []workitemquery.SprintSummary{}}
	err = s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		access, err := s.sprints(ctx, tx, actor, projectID, "")
		if err != nil || access.Definition.Revision == 0 {
			return err
		}
		cfg := configengine.BuildSprintConfig(access.Definition)
		if cfg.Empty() {
			return nil
		}
		var typeIDs []string
		if input.TypeID != "" {
			if !cfg.HasType(input.TypeID) {
				return nil
			}
			typeIDs = []string{input.TypeID}
		} else {
			typeIDs = cfg.TypeIDs()
		}
		rows, err := tx.QueryContext(ctx, `SELECT
			p.id::text, p.display_code, p.title, p.type_id, p.status, p.state,
			p.start_date, p.due_date, `+sprintStartedAtSQL+`, p.completed_at
		FROM (
			SELECT s.id, s.display_code, s.title, s.type_id, s.status, s.state, s.state_rank,
				s.planned_start_date, s.start_date, s.due_date, s.status_entered_at, s.completed_at
			FROM (`+sprintRowCoreSQL+`
				AND r.type_id = ANY($5::text[])
				AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Param(4), authzsql.Active)+`
			) s
			WHERE ($6::text = '' OR s.state = $6)
			  AND (
				$7::uuid IS NULL
				OR s.state_rank > $8
				OR (s.state_rank = $8 AND s.state_rank IN (0, 1)
					AND (COALESCE(s.planned_start_date, '9999-12-31'::date), s.id)
					  > (COALESCE(NULLIF($9, '')::date, '9999-12-31'::date), $7::uuid))
				OR (s.state_rank = $8 AND s.state_rank = 2
					AND (s.completed_at, s.id) < ($10::timestamptz, $7::uuid))
			  )
			ORDER BY
				s.state_rank ASC,
				CASE WHEN s.state_rank IN (0, 1) THEN COALESCE(s.planned_start_date, '9999-12-31'::date) END ASC,
				CASE WHEN s.state_rank IN (0, 1) THEN s.id END ASC,
				CASE WHEN s.state_rank = 2 THEN s.completed_at END DESC,
				CASE WHEN s.state_rank = 2 THEN s.id END DESC
			LIMIT $11
		) p
		ORDER BY
			p.state_rank ASC,
			CASE WHEN p.state_rank IN (0, 1) THEN COALESCE(p.planned_start_date, '9999-12-31'::date) END ASC,
			CASE WHEN p.state_rank IN (0, 1) THEN p.id END ASC,
			CASE WHEN p.state_rank = 2 THEN p.completed_at END DESC,
			CASE WHEN p.state_rank = 2 THEN p.id END DESC`,
			actor.TenantID(), projectID, access.MemberID, access.Admin,
			typeIDs, input.State,
			sql.NullString{String: cursor.ID, Valid: cursor.ID != ""},
			cursor.StateRank, cursor.StartDate, cursor.CompletedAt, limit+1)
		if err != nil {
			return err
		}
		items, err := platformdb.ScanRows(rows, scanSprintSummary)
		if err != nil {
			return err
		}
		hasMore := len(items) > limit
		if hasMore {
			items = items[:limit]
		}
		if err := populateSprintSummaryTotalsTx(ctx, tx, access, cfg, items); err != nil {
			return err
		}
		page.Items = sliceOrEmpty(items)
		if hasMore {
			page.NextCursor, err = encodeSprintListCursor(cursor.Scope, page.Items[limit-1])
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return workitemquery.ProjectSprintPage{}, err
	}
	return page, nil
}

type sprintTotalsRow struct {
	sprintID                 string
	itemCount                int
	completedItemCount       int
	estimateMinutes          int64
	completedEstimateMinutes int64
}

func populateSprintSummaryTotalsTx(ctx context.Context, tx *sql.Tx, access workitemtx.SprintAccess, cfg configengine.SprintConfig, items []workitemquery.SprintSummary) error {
	if len(items) == 0 {
		return nil
	}
	indexByID := make(map[string]int, len(items))
	var liveSprintIDs, completedSprintIDs []string
	var sourceRelIDs, targetRelIDs []string
	seenSourceRel, seenTargetRel := make(map[string]bool), make(map[string]bool)

	for i, item := range items {
		indexByID[item.ID] = i
		if item.State == workitemquery.SprintStateCompleted {
			completedSprintIDs = append(completedSprintIDs, item.ID)
			continue
		}
		liveSprintIDs = append(liveSprintIDs, item.ID)
		srcRels, tgtRels := cfg.SplitRelations(item.TypeID)
		for _, id := range srcRels {
			if !seenSourceRel[id] {
				seenSourceRel[id] = true
				sourceRelIDs = append(sourceRelIDs, id)
			}
		}
		for _, id := range tgtRels {
			if !seenTargetRel[id] {
				seenTargetRel[id] = true
				targetRelIDs = append(targetRelIDs, id)
			}
		}
	}

	tenantID, projectID := access.TenantID, access.ProjectID
	if len(liveSprintIDs) > 0 {
		rows, err := tx.QueryContext(ctx, `SELECT
				linked.sprint_id::text,
				count(*)::integer,
				count(*) FILTER (WHERE status_def.category = 'done')::integer,
				COALESCE(sum(COALESCE(r.estimate_minutes, 0)), 0)::bigint,
				COALESCE(sum(COALESCE(r.estimate_minutes, 0)) FILTER (WHERE status_def.category = 'done'), 0)::bigint
			FROM (
				SELECT link.source_id AS sprint_id, link.target_id AS item_id
				FROM record_links link
				WHERE (link.tenant_id, link.project_id) = ($1, $2)
				  AND link.source_id = ANY($5::uuid[])
				  AND link.relation_id = ANY($6::text[])
				UNION
				SELECT link.target_id AS sprint_id, link.source_id AS item_id
				FROM record_links link
				WHERE (link.tenant_id, link.project_id) = ($1, $2)
				  AND link.target_id = ANY($5::uuid[])
				  AND link.relation_id = ANY($7::text[])
			) linked
			JOIN records r
			  ON (r.tenant_id, r.project_id, r.id) = ($1, $2, linked.item_id)
			JOIN project_record_flows flow
			  ON (flow.tenant_id, flow.project_id, flow.config_revision, flow.type_id, flow.flow_key)
			   = (r.tenant_id, r.project_id, r.flow_config_revision, r.type_id, r.flow_key)
			LEFT JOIN LATERAL (
				SELECT def->>'category' AS category
				FROM jsonb_array_elements(flow.snapshot->'statuses') AS def
				WHERE def->>'id' = r.status
				LIMIT 1
			) status_def ON true
			WHERE r.terminated_at IS NULL
			  AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Param(4), authzsql.Active)+`
			GROUP BY linked.sprint_id`,
			tenantID, projectID, access.MemberID, access.Admin,
			liveSprintIDs, sliceOrEmpty(sourceRelIDs), sliceOrEmpty(targetRelIDs))
		if err != nil {
			return err
		}
		totals, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (sprintTotalsRow, error) {
			var t sprintTotalsRow
			err := row.Scan(&t.sprintID, &t.itemCount, &t.completedItemCount, &t.estimateMinutes, &t.completedEstimateMinutes)
			return t, err
		})
		if err != nil {
			return err
		}
		for _, t := range totals {
			if idx, ok := indexByID[t.sprintID]; ok {
				items[idx].ItemCount = t.itemCount
				items[idx].CompletedItemCount = t.completedItemCount
				items[idx].EstimateMinutes = t.estimateMinutes
				items[idx].CompletedEstimateMinutes = t.completedEstimateMinutes
			}
		}
	}

	if len(completedSprintIDs) > 0 {
		rows, err := tx.QueryContext(ctx, `SELECT
				entry.sprint_id::text,
				count(*)::integer,
				count(*) FILTER (WHERE entry.final_category = 'done')::integer,
				COALESCE(sum(COALESCE(entry.final_estimate_minutes, 0)), 0)::bigint,
				COALESCE(sum(COALESCE(entry.final_estimate_minutes, 0)) FILTER (WHERE entry.final_category = 'done'), 0)::bigint
			FROM sprint_scope_entries entry
			JOIN records r
			  ON (r.tenant_id, r.project_id, r.id) = (entry.tenant_id, entry.project_id, entry.record_id)
			WHERE (entry.tenant_id, entry.project_id) = ($1, $2)
			  AND entry.sprint_id = ANY($5::uuid[])
			  AND entry.removed_at IS NULL
			  AND COALESCE(entry.final_category, '') <> 'terminated'
			  AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Param(4), authzsql.Historical)+`
			GROUP BY entry.sprint_id`,
			tenantID, projectID, access.MemberID, access.Admin, completedSprintIDs)
		if err != nil {
			return err
		}
		totals, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (sprintTotalsRow, error) {
			var t sprintTotalsRow
			err := row.Scan(&t.sprintID, &t.itemCount, &t.completedItemCount, &t.estimateMinutes, &t.completedEstimateMinutes)
			return t, err
		})
		if err != nil {
			return err
		}
		for _, t := range totals {
			if idx, ok := indexByID[t.sprintID]; ok {
				items[idx].ItemCount = t.itemCount
				items[idx].CompletedItemCount = t.completedItemCount
				items[idx].EstimateMinutes = t.estimateMinutes
				items[idx].CompletedEstimateMinutes = t.completedEstimateMinutes
			}
		}
	}
	return nil
}

func (s *projectReader) GetSprintReport(ctx context.Context, actor workitemmodel.Actor, projectID, recordID string, input workitemquery.SprintReportQuery) (workitemquery.SprintReport, error) {
	if actor.Kind() != authz.Member {
		return workitemquery.SprintReport{}, errs.Forbidden("application_operation_forbidden", "应用身份不能执行此操作")
	}
	if !workitemmodel.ValidWorkItemID(recordID) {
		return workitemquery.SprintReport{}, errs.NotFound("record_not_found", "工作项不存在或无法访问")
	}
	var report workitemquery.SprintReport
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		access, err := s.sprints(ctx, tx, actor, projectID, recordID)
		if err != nil {
			return err
		}
		if access.Definition.Revision == 0 {
			return errs.Conflict("record_is_not_sprint", "该工作项类型未配置为迭代类型")
		}
		cfg := configengine.BuildSprintConfig(access.Definition)

		sprint, err := scanSprintSummary(tx.QueryRowContext(ctx, `SELECT
			p.id::text, p.display_code, p.title, p.type_id, p.status, p.state,
			p.start_date, p.due_date, `+sprintStartedAtSQL+`, p.completed_at
		FROM (`+sprintRowCoreSQL+`
			AND r.id = $5::uuid
			AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Param(4), authzsql.NotDeleted)+`
		) p`, actor.TenantID(), projectID, access.MemberID, access.Admin, recordID))
		if errors.Is(err, sql.ErrNoRows) {
			return errs.NotFound("record_not_found", "工作项不存在或无法访问")
		}
		if err != nil {
			return err
		}
		if !cfg.HasType(sprint.TypeID) {
			return errs.Conflict("record_is_not_sprint", "该工作项类型未配置为迭代类型")
		}

		report = workitemquery.SprintReport{
			Sprint: sprint,
			Items:  []workitemquery.SprintReportItem{},
		}
		var entries []workitemquery.SprintScopeEntry
		if sprint.State == workitemquery.SprintStatePlanned {
			err = loadPlannedSprintReportTx(ctx, tx, access, cfg, &report)
		} else {
			entries, err = recordedSprintEntriesTx(ctx, tx, access, sprint.ID)
			if err == nil {
				report.AddRecordedItems(entries)
			}
		}
		if err != nil || !input.IncludeDailyTrend {
			return err
		}
		return loadSprintTrendTx(ctx, tx, access, &report, entries)
	})
	if err != nil {
		return workitemquery.SprintReport{}, err
	}
	return report, nil
}

func loadPlannedSprintReportTx(ctx context.Context, tx *sql.Tx, access workitemtx.SprintAccess, cfg configengine.SprintConfig, report *workitemquery.SprintReport) error {
	sourceRelIDs, targetRelIDs := cfg.SplitRelations(report.Sprint.TypeID)
	rows, err := tx.QueryContext(ctx, `SELECT
			r.id::text, `+sqlRecordDisplayCode+`, r.title, r.type_id, r.status,
			CASE WHEN r.terminated_at IS NOT NULL THEN 'terminated'
				ELSE COALESCE(status_def.category, 'todo') END,
			r.estimate_minutes
		FROM (
			SELECT link.target_id AS item_id
			FROM record_links link
			WHERE (link.tenant_id, link.project_id, link.source_id) = ($1, $2, $5::uuid)
			  AND link.relation_id = ANY($6::text[])
			UNION
			SELECT link.source_id AS item_id
			FROM record_links link
			WHERE (link.tenant_id, link.project_id, link.target_id) = ($1, $2, $5::uuid)
			  AND link.relation_id = ANY($7::text[])
		) linked
		JOIN records r
		  ON (r.tenant_id, r.project_id, r.id) = ($1, $2, linked.item_id)
		JOIN project_record_flows flow
		  ON (flow.tenant_id, flow.project_id, flow.config_revision, flow.type_id, flow.flow_key)
		   = (r.tenant_id, r.project_id, r.flow_config_revision, r.type_id, r.flow_key)
		LEFT JOIN LATERAL (
			SELECT def->>'category' AS category
			FROM jsonb_array_elements(flow.snapshot->'statuses') AS def
			WHERE def->>'id' = r.status
			LIMIT 1
		) status_def ON true
		WHERE `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Param(4), authzsql.Active)+`
		ORDER BY r.id`,
		access.TenantID, access.ProjectID, access.MemberID, access.Admin,
		report.Sprint.ID, sliceOrEmpty(sourceRelIDs), sliceOrEmpty(targetRelIDs))
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var item workitemquery.SprintReportItem
		var est sql.NullInt32
		if err := rows.Scan(&item.ID, &item.DisplayCode, &item.Title, &item.TypeID, &item.Status, &item.StatusCategory, &est); err != nil {
			return err
		}
		item.EstimateMinutes = sprintEstimate(est)
		report.AddPlannedItem(item)
	}
	return rows.Err()
}

func sprintEstimate(value sql.NullInt32) *int {
	if !value.Valid {
		return nil
	}
	minutes := int(value.Int32)
	return &minutes
}

func recordedSprintEntriesTx(ctx context.Context, tx *sql.Tx, access workitemtx.SprintAccess, sprintID string) ([]workitemquery.SprintScopeEntry, error) {
	rows, err := tx.QueryContext(ctx, `SELECT
			r.id::text, `+sqlRecordDisplayCode+`, r.title, r.type_id, r.status,
			CASE WHEN r.terminated_at IS NOT NULL THEN 'terminated'
				ELSE COALESCE(status_def.category, 'todo') END,
			r.estimate_minutes,
			entry.added_at, entry.initial, entry.removed_at, entry.estimate_minutes,
			entry.final_category, entry.final_estimate_minutes
		FROM sprint_scope_entries entry
		JOIN records r
		  ON (r.tenant_id, r.project_id, r.id) = (entry.tenant_id, entry.project_id, entry.record_id)
		JOIN project_record_flows flow
		  ON (flow.tenant_id, flow.project_id, flow.config_revision, flow.type_id, flow.flow_key)
		   = (r.tenant_id, r.project_id, r.flow_config_revision, r.type_id, r.flow_key)
		LEFT JOIN LATERAL (
			SELECT def->>'category' AS category
			FROM jsonb_array_elements(flow.snapshot->'statuses') AS def
			WHERE def->>'id' = r.status
			LIMIT 1
		) status_def ON true
		WHERE (entry.tenant_id, entry.project_id, entry.sprint_id) = ($1, $2, $5::uuid)
		  AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Param(4), authzsql.Historical)+`
		ORDER BY r.id ASC, entry.seq ASC`,
		access.TenantID, access.ProjectID, access.MemberID, access.Admin, sprintID)
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, func(row platformdb.RowScanner) (workitemquery.SprintScopeEntry, error) {
		var entry workitemquery.SprintScopeEntry
		var liveEstimate, entryEstimate, finalEstimate sql.NullInt32
		var removedAt sql.NullTime
		var finalCategory sql.NullString
		item := &entry.Item
		err := row.Scan(
			&item.ID, &item.DisplayCode, &item.Title, &item.TypeID, &item.Status,
			&item.StatusCategory, &liveEstimate,
			&entry.AddedAt, &entry.Initial, &removedAt, &entryEstimate,
			&finalCategory, &finalEstimate,
		)
		if err != nil {
			return workitemquery.SprintScopeEntry{}, err
		}
		item.EstimateMinutes = sprintEstimate(liveEstimate)
		if removedAt.Valid {
			at := removedAt.Time.UTC()
			item.RemovedAt = &at
		}
		entry.EntryEstimateMinutes = sprintEstimate(entryEstimate)
		if finalCategory.Valid {
			entry.FinalCategory = &finalCategory.String
		}
		entry.FinalEstimateMinutes = sprintEstimate(finalEstimate)
		return entry, nil
	})
}
