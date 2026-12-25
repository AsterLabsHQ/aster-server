package workitem

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
)

const (
	sprintStatePlanned   = "planned"
	sprintStateActive    = "active"
	sprintStateCompleted = "completed"

	maxMoveSprintItems = 200
)

func sprintStateRank(state string) int {
	switch state {
	case sprintStateActive:
		return 0
	case sprintStatePlanned:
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

func parseSprintListPagination(input workitembiz.ProjectSprintQuery, actor workitembiz.Actor, projectID string) (int, sprintListCursor, error) {
	if input.TypeID != "" && !workitembiz.ConfigIdentifier.MatchString(input.TypeID) {
		return 0, sprintListCursor{}, invalid("invalid_identifier", "工作项类型标识无效")
	}
	switch input.State {
	case "", sprintStatePlanned, sprintStateActive, sprintStateCompleted:
	default:
		return 0, sprintListCursor{}, invalid("invalid_sprint_query", "迭代状态须为 planned、active 或 completed")
	}
	limit, err := recordPageLimit(input.Limit)
	if err != nil {
		return 0, sprintListCursor{}, err
	}
	actorKey := actor.MemberID()
	if actor.IsApplication() {
		actorKey = "app:" + actor.InstallationID()
	}
	scopeBytes, err := json.Marshal([]string{actor.TenantID(), actorKey, projectID, input.TypeID, input.State})
	if err != nil {
		return 0, sprintListCursor{}, err
	}
	scope := recordQueryChecksum(scopeBytes)
	if input.Cursor == "" {
		return limit, sprintListCursor{Scope: scope}, nil
	}
	invalidCursor := invalid("invalid_cursor", "迭代分页标识无效")
	if len(input.Cursor) > 512 {
		return 0, sprintListCursor{}, invalidCursor
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(input.Cursor)
	var pos sprintListCursor
	if err != nil || json.Unmarshal(raw, &pos) != nil || pos.Scope != scope ||
		!workitembiz.ValidWorkItemID(pos.ID) || pos.StateRank < 0 || pos.StateRank > 2 {
		return 0, sprintListCursor{}, invalidCursor
	}
	if pos.StartDate != "" {
		if _, err := time.Parse(time.DateOnly, pos.StartDate); err != nil {
			return 0, sprintListCursor{}, invalidCursor
		}
	}
	if pos.StateRank == 2 && (pos.CompletedAt == nil || pos.CompletedAt.IsZero()) {
		return 0, sprintListCursor{}, invalidCursor
	}
	return limit, pos, nil
}

func encodeSprintListCursor(scope string, item workitembiz.SprintSummary) (string, error) {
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
			` + recordDisplayCodeSQL + ` AS display_code,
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

	sprintStartedAtSQL = `CASE p.state
		WHEN 'active' THEN COALESCE(
			(SELECT min(e.added_at) FROM sprint_scope_entries e
			 WHERE (e.tenant_id, e.project_id, e.sprint_id) = ($1, $2, p.id) AND e.initial),
			p.status_entered_at
		)
		WHEN 'completed' THEN COALESCE(
			(SELECT min(e.added_at) FROM sprint_scope_entries e
			 WHERE (e.tenant_id, e.project_id, e.sprint_id) = ($1, $2, p.id) AND e.initial),
			(SELECT min(e.added_at) FROM sprint_scope_entries e
			 WHERE (e.tenant_id, e.project_id, e.sprint_id) = ($1, $2, p.id)),
			(SELECT min(ev.occurred_at) FROM audit_events ev
			 WHERE (ev.tenant_id, ev.project_id, ev.resource_type, ev.resource_id) = ($1, $2, 'work_item', p.id::text)
			   AND ev.event_type IN ('work_item.status_changed', 'work_item.workflow_migrated', 'work_item.type_changed')
			   AND ev.details->>'statusCategory' = 'in_progress')
		)
		ELSE NULL
	END`
)

func scanSprintSummary(row scanner) (workitembiz.SprintSummary, error) {
	var item workitembiz.SprintSummary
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

// ListProjectSprints lists readable sprint work items of a project with progress totals.
func (s *Service) ListProjectSprints(ctx context.Context, actor workitembiz.Actor, projectID string, input workitembiz.ProjectSprintQuery) (workitembiz.ProjectSprintPage, error) {
	limit, cursor, err := parseSprintListPagination(input, actor, projectID)
	if err != nil {
		return workitembiz.ProjectSprintPage{}, err
	}
	page := workitembiz.ProjectSprintPage{Items: []workitembiz.SprintSummary{}}
	err = s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		access, revision, err := authorizeRecordResourceRead(ctx, tx, actor, projectID, "work_item.read")
		if err != nil {
			return err
		}
		if revision == 0 {
			return nil
		}
		definition, err := loadProjectDefinition(ctx, tx, actor.TenantID(), projectID, revision)
		if err != nil {
			return err
		}
		cfg := buildSprintProjectConfig(definition)
		if cfg.empty() {
			return nil
		}
		var typeIDs []string
		if input.TypeID != "" {
			if _, ok := cfg.bySprintType[input.TypeID]; !ok {
				return nil
			}
			typeIDs = []string{input.TypeID}
		} else {
			typeIDs = cfg.sprintTypeIDs()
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
			actor.TenantID(), projectID, access.memberID(), access.admin,
			typeIDs, input.State,
			sql.NullString{String: cursor.ID, Valid: cursor.ID != ""},
			cursor.StateRank, cursor.StartDate, cursor.CompletedAt, limit+1)
		items, err := scanRows(rows, err, scanSprintSummary)
		if err != nil {
			return err
		}
		hasMore := len(items) > limit
		if hasMore {
			items = items[:limit]
		}
		if err := populateSprintSummaryTotalsTx(ctx, access, cfg, items); err != nil {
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
		return workitembiz.ProjectSprintPage{}, err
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

func populateSprintSummaryTotalsTx(ctx context.Context, access recordAccess, cfg sprintProjectConfig, items []workitembiz.SprintSummary) error {
	if len(items) == 0 {
		return nil
	}
	indexByID := make(map[string]int, len(items))
	var liveSprintIDs, completedSprintIDs []string
	var sourceRelIDs, targetRelIDs []string
	seenSourceRel, seenTargetRel := make(map[string]bool), make(map[string]bool)

	for i, item := range items {
		indexByID[item.ID] = i
		if item.State == sprintStateCompleted {
			completedSprintIDs = append(completedSprintIDs, item.ID)
			continue
		}
		liveSprintIDs = append(liveSprintIDs, item.ID)
		srcRels, tgtRels := cfg.splitRelations(item.TypeID)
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

	tenantID, projectID := access.actor.TenantID(), access.projectID
	if len(liveSprintIDs) > 0 {
		rows, err := access.tx.QueryContext(ctx, `SELECT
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
			tenantID, projectID, access.memberID(), access.admin,
			liveSprintIDs, sliceOrEmpty(sourceRelIDs), sliceOrEmpty(targetRelIDs))
		totals, err := scanRows(rows, err, func(row scanner) (sprintTotalsRow, error) {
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
		rows, err := access.tx.QueryContext(ctx, `SELECT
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
			tenantID, projectID, access.memberID(), access.admin, completedSprintIDs)
		totals, err := scanRows(rows, err, func(row scanner) (sprintTotalsRow, error) {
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

// GetSprintReport returns scope breakdown and visible item details for one sprint work item.
func (s *Service) GetSprintReport(ctx context.Context, actor workitembiz.Actor, projectID, recordID string) (workitembiz.SprintReport, error) {
	if !workitembiz.ValidWorkItemID(recordID) {
		return workitembiz.SprintReport{}, invisibleRecord()
	}
	var report workitembiz.SprintReport
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		access, revision, err := authorizeRecordResourceRead(ctx, tx, actor, projectID, "work_item.read")
		if err != nil {
			return err
		}
		if err := access.requireVisible(ctx, recordID); err != nil {
			return err
		}
		if revision == 0 {
			return conflict("record_is_not_sprint", "该工作项类型未配置为迭代类型")
		}
		definition, err := loadProjectDefinition(ctx, tx, actor.TenantID(), projectID, revision)
		if err != nil {
			return err
		}
		cfg := buildSprintProjectConfig(definition)

		sprint, err := scanSprintSummary(tx.QueryRowContext(ctx, `SELECT
			p.id::text, p.display_code, p.title, p.type_id, p.status, p.state,
			p.start_date, p.due_date, `+sprintStartedAtSQL+`, p.completed_at
		FROM (`+sprintRowCoreSQL+`
			AND r.id = $5::uuid
			AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Param(4), authzsql.NotDeleted)+`
		) p`, actor.TenantID(), projectID, access.memberID(), access.admin, recordID))
		if errors.Is(err, sql.ErrNoRows) {
			return invisibleRecord()
		}
		if err != nil {
			return err
		}
		if _, ok := cfg.bySprintType[sprint.TypeID]; !ok {
			return conflict("record_is_not_sprint", "该工作项类型未配置为迭代类型")
		}

		report = workitembiz.SprintReport{
			Sprint: sprint,
			Items:  []workitembiz.SprintReportItem{},
		}
		if sprint.State == sprintStatePlanned {
			return loadPlannedSprintReportTx(ctx, access, cfg, &report)
		}
		return loadRecordedSprintReportTx(ctx, access, &report)
	})
	if err != nil {
		return workitembiz.SprintReport{}, err
	}
	return report, nil
}

func loadPlannedSprintReportTx(ctx context.Context, access recordAccess, cfg sprintProjectConfig, report *workitembiz.SprintReport) error {
	sourceRelIDs, targetRelIDs := cfg.splitRelations(report.Sprint.TypeID)
	rows, err := access.tx.QueryContext(ctx, `SELECT
			r.id::text, `+recordDisplayCodeSQL+`, r.title, r.type_id, r.status,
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
		access.actor.TenantID(), access.projectID, access.memberID(), access.admin,
		report.Sprint.ID, sliceOrEmpty(sourceRelIDs), sliceOrEmpty(targetRelIDs))
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var item workitembiz.SprintReportItem
		var est sql.NullInt32
		if err := rows.Scan(&item.ID, &item.DisplayCode, &item.Title, &item.TypeID, &item.Status, &item.StatusCategory, &est); err != nil {
			return err
		}
		var estMinutes int64
		if est.Valid {
			v := int(est.Int32)
			item.EstimateMinutes = &v
			estMinutes = int64(v)
		}
		item.Scope = "initial"
		item.Completed = item.StatusCategory == "done"
		if item.StatusCategory != "terminated" {
			report.Committed.ItemCount++
			report.Committed.EstimateMinutes += estMinutes
			report.Sprint.ItemCount++
			report.Sprint.EstimateMinutes += estMinutes
			if item.Completed {
				report.Completed.ItemCount++
				report.Completed.EstimateMinutes += estMinutes
				report.Sprint.CompletedItemCount++
				report.Sprint.CompletedEstimateMinutes += estMinutes
			} else {
				report.Incomplete.ItemCount++
				report.Incomplete.EstimateMinutes += estMinutes
			}
		}
		if len(report.Items) < maxSprintScopeItems {
			report.Items = append(report.Items, item)
		}
	}
	return rows.Err()
}

type sprintScopeEntryRow struct {
	recordID             string
	displayCode          string
	title                string
	typeID               string
	status               string
	liveCategory         string
	liveEstimate         sql.NullInt32
	seq                  int
	initial              bool
	removedAt            sql.NullTime
	entryEstimate        sql.NullInt32
	finalCategory        sql.NullString
	finalEstimateMinutes sql.NullInt32
}

func loadRecordedSprintReportTx(ctx context.Context, access recordAccess, report *workitembiz.SprintReport) error {
	rows, err := access.tx.QueryContext(ctx, `SELECT
			r.id::text, `+recordDisplayCodeSQL+`, r.title, r.type_id, r.status,
			CASE WHEN r.terminated_at IS NOT NULL THEN 'terminated'
				ELSE COALESCE(status_def.category, 'todo') END,
			r.estimate_minutes,
			entry.seq, entry.initial, entry.removed_at, entry.estimate_minutes,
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
		access.actor.TenantID(), access.projectID, access.memberID(), access.admin, report.Sprint.ID)
	entries, err := scanRows(rows, err, func(row scanner) (sprintScopeEntryRow, error) {
		var e sprintScopeEntryRow
		err := row.Scan(
			&e.recordID, &e.displayCode, &e.title, &e.typeID, &e.status,
			&e.liveCategory, &e.liveEstimate,
			&e.seq, &e.initial, &e.removedAt, &e.entryEstimate,
			&e.finalCategory, &e.finalEstimateMinutes,
		)
		return e, err
	})
	if err != nil {
		return err
	}
	isCompleted := report.Sprint.State == sprintStateCompleted
	for i := 0; i < len(entries); {
		j := i + 1
		for j < len(entries) && entries[j].recordID == entries[i].recordID {
			j++
		}
		first, last := entries[i], entries[j-1]
		i = j

		wasInitial := first.initial
		isOpen := !last.removedAt.Valid

		entryEst := int64(0)
		if wasInitial {
			if first.entryEstimate.Valid {
				entryEst = int64(first.entryEstimate.Int32)
			}
			report.Committed.ItemCount++
			report.Committed.EstimateMinutes += entryEst
		} else {
			if last.entryEstimate.Valid {
				entryEst = int64(last.entryEstimate.Int32)
			}
			report.Added.ItemCount++
			report.Added.EstimateMinutes += entryEst
		}

		item := workitembiz.SprintReportItem{
			ID:          last.recordID,
			DisplayCode: last.displayCode,
			Title:       last.title,
			TypeID:      last.typeID,
			Status:      last.status,
		}

		if !isOpen {
			removedAt := last.removedAt.Time.UTC()
			item.Scope = "removed"
			item.RemovedAt = &removedAt
			item.StatusCategory = last.liveCategory
			if last.entryEstimate.Valid {
				v := int(last.entryEstimate.Int32)
				item.EstimateMinutes = &v
			}
			report.Removed.ItemCount++
			report.Removed.EstimateMinutes += entryEst
		} else {
			if wasInitial {
				item.Scope = "initial"
			} else {
				item.Scope = "added"
			}
			var effectiveEst sql.NullInt32
			if isCompleted && last.finalCategory.Valid {
				item.StatusCategory = last.finalCategory.String
				effectiveEst = last.finalEstimateMinutes
			} else {
				item.StatusCategory = last.liveCategory
				effectiveEst = last.liveEstimate
			}
			var estMinutes int64
			if effectiveEst.Valid {
				v := int(effectiveEst.Int32)
				item.EstimateMinutes = &v
				estMinutes = int64(v)
			}
			item.Completed = item.StatusCategory == "done"
			if item.StatusCategory != "terminated" {
				report.Sprint.ItemCount++
				report.Sprint.EstimateMinutes += estMinutes
				if item.Completed {
					report.Completed.ItemCount++
					report.Completed.EstimateMinutes += estMinutes
					report.Sprint.CompletedItemCount++
					report.Sprint.CompletedEstimateMinutes += estMinutes
				} else {
					report.Incomplete.ItemCount++
					report.Incomplete.EstimateMinutes += estMinutes
				}
			}
		}

		if len(report.Items) < maxSprintScopeItems {
			report.Items = append(report.Items, item)
		}
	}
	return nil
}

// MoveSprintItems moves linked work items from one sprint to another sprint or out of sprints.
func (s *Service) MoveSprintItems(ctx context.Context, actor workitembiz.Actor, projectID, recordID string, input workitembiz.MoveSprintItemsInput) (workitembiz.MoveSprintItemsResult, error) {
	return s.moveSprintItemsWithLimit(ctx, actor, projectID, recordID, input, maxMoveSprintItems)
}

func (s *Service) moveSprintItemsWithLimit(ctx context.Context, actor workitembiz.Actor, projectID, recordID string, input workitembiz.MoveSprintItemsInput, maxMove int) (workitembiz.MoveSprintItemsResult, error) {
	if !workitembiz.ValidWorkItemID(recordID) {
		return workitembiz.MoveSprintItemsResult{}, invisibleRecord()
	}
	if !input.Revision.Valid() {
		return workitembiz.MoveSprintItemsResult{}, invalid("invalid_revision", "请提供有效的工作项修订号")
	}
	if input.TargetSprintID != "" && !workitembiz.ValidWorkItemID(input.TargetSprintID) {
		return workitembiz.MoveSprintItemsResult{}, conflict("sprint_target_unavailable", "目标迭代不可用，须为同项目中可访问的待开始或进行中迭代")
	}
	if input.RecordIDs != nil {
		ids := *input.RecordIDs
		if len(ids) == 0 || len(ids) > maxMoveSprintItems || !validRecordIDs(ids, maxMoveSprintItems) {
			return workitembiz.MoveSprintItemsResult{}, invalid("invalid_sprint_items", "请选择 1 至 200 条不重复的有效工作项")
		}
	}

	result := workitembiz.MoveSprintItemsResult{
		Moved:   []string{},
		Skipped: []workitembiz.MoveSprintItemsSkipped{},
	}
	err := s.writeProject(ctx, actor, projectID, applicationScopeWorkItemsWrite, func(tx *sql.Tx, configRevision int64) error {
		if actor.IsApplication() {
			if err := appInstallationAccess(ctx, tx, actor, applicationScopeWorkItemsRead, false); err != nil {
				return err
			}
		}
		access, err := loadRecordWriteAccess(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		if err := access.requireVisible(ctx, recordID); err != nil {
			return err
		}
		sourceSprint, err := findFullRecordIncludingArchived(ctx, tx, actor.TenantID(), projectID, recordID)
		if err != nil {
			return err
		}
		if sourceSprint.ArchivedAt != nil {
			return conflict("record_archived", "已归档的工作项不能执行此操作")
		}
		if err := access.requireWorkItemRevision(ctx, sourceSprint.ID, input.Revision); err != nil {
			return err
		}
		if err := requireRecordMutable(sourceSprint); err != nil {
			return err
		}
		if configRevision == 0 {
			return conflict("record_is_not_sprint", "该工作项类型未配置为迭代类型")
		}
		definition, err := loadProjectDefinition(ctx, tx, actor.TenantID(), projectID, configRevision)
		if err != nil {
			return err
		}
		cfg := buildSprintProjectConfig(definition)
		if _, ok := cfg.bySprintType[sourceSprint.TypeID]; !ok {
			return conflict("record_is_not_sprint", "该工作项类型未配置为迭代类型")
		}
		ctx = withSprintConfigContext(ctx, tx, actor.TenantID(), projectID, cfg)
		relationsByID := indexBy(definition.Relations, func(rel configmodel.Relation) string { return rel.ID })

		if input.TargetSprintID != "" {
			if input.TargetSprintID == sourceSprint.ID {
				return conflict("sprint_target_unavailable", "目标迭代不能与当前迭代相同")
			}
			if err := access.requireRecordVisibility(ctx, input.TargetSprintID, true); err != nil {
				return conflict("sprint_target_unavailable", "目标迭代不可用，须为同项目中可访问的待开始或进行中迭代")
			}
			targetSprint, err := findFullRecord(ctx, tx, actor.TenantID(), projectID, input.TargetSprintID)
			if err != nil {
				return conflict("sprint_target_unavailable", "目标迭代不可用，须为同项目中可访问的待开始或进行中迭代")
			}
			// Because each item type belongs to at most one sprint relation, the target
			// must share the source sprint's type to accept items across the same relations.
			targetCat := statusCategory(targetSprint.Workflow, targetSprint.Status)
			if targetSprint.TypeID != sourceSprint.TypeID || targetSprint.Termination != nil || targetSprint.Freeze != nil ||
				(targetCat != "todo" && targetCat != "in_progress") {
				return conflict("sprint_target_unavailable", "目标迭代不可用，须为同项目中可访问的待开始或进行中迭代")
			}
		}

		sourceRelIDs, targetRelIDs := cfg.splitRelations(sourceSprint.TypeID)
		sourceRelIDs, targetRelIDs = sliceOrEmpty(sourceRelIDs), sliceOrEmpty(targetRelIDs)
		type candidateLink struct {
			itemID      string
			relationID  string
			sprintIsSrc bool
		}
		var candidates []candidateLink

		if input.RecordIDs == nil {
			rows, err := tx.QueryContext(ctx, `SELECT linked.item_id::text, linked.relation_id, linked.sprint_is_src
				FROM (
					SELECT link.target_id AS item_id, link.relation_id, true AS sprint_is_src
					FROM record_links link
					WHERE (link.tenant_id, link.project_id, link.source_id) = ($1, $2, $5::uuid)
					  AND link.relation_id = ANY($6::text[])
					UNION ALL
					SELECT link.source_id AS item_id, link.relation_id, false AS sprint_is_src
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
				WHERE r.terminated_at IS NULL
				  AND COALESCE(status_def.category, 'todo') <> 'done'
				  AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Param(4), authzsql.Active)+`
				ORDER BY linked.item_id ASC`,
				actor.TenantID(), projectID, access.memberID(), access.admin,
				sourceSprint.ID, sourceRelIDs, targetRelIDs)
			candidates, err = scanRows(rows, err, func(row scanner) (candidateLink, error) {
				var c candidateLink
				err := row.Scan(&c.itemID, &c.relationID, &c.sprintIsSrc)
				return c, err
			})
			if err != nil {
				return err
			}
			if len(candidates) > maxMove {
				result.Remaining = len(candidates) - maxMove
				candidates = candidates[:maxMove]
			}
		} else {
			namedIDs := slices.Clone(*input.RecordIDs)
			slices.SortFunc(namedIDs, strings.Compare)
			linkedRows, err := tx.QueryContext(ctx, `SELECT linked.item_id::text, linked.relation_id, linked.sprint_is_src
				FROM (
					SELECT link.target_id AS item_id, link.relation_id, true AS sprint_is_src
					FROM record_links link
					WHERE (link.tenant_id, link.project_id, link.source_id) = ($1, $2, $3::uuid)
					  AND link.relation_id = ANY($4::text[])
					  AND link.target_id = ANY($6::uuid[])
					UNION ALL
					SELECT link.source_id AS item_id, link.relation_id, false AS sprint_is_src
					FROM record_links link
					WHERE (link.tenant_id, link.project_id, link.target_id) = ($1, $2, $3::uuid)
					  AND link.relation_id = ANY($5::text[])
					  AND link.source_id = ANY($6::uuid[])
				) linked`,
				actor.TenantID(), projectID, sourceSprint.ID, sourceRelIDs, targetRelIDs, namedIDs)
			linkedList, err := scanRows(linkedRows, err, func(row scanner) (candidateLink, error) {
				var c candidateLink
				err := row.Scan(&c.itemID, &c.relationID, &c.sprintIsSrc)
				return c, err
			})
			if err != nil {
				return err
			}
			linkedByItem := make(map[string]candidateLink, len(linkedList))
			for _, entry := range linkedList {
				linkedByItem[entry.itemID] = entry
			}
			for _, id := range namedIDs {
				if err := access.requireRecordVisibility(ctx, id, false); err != nil {
					code, msg, fatal := rejectionReason(err)
					if fatal != nil {
						return fatal
					}
					result.Skipped = append(result.Skipped, workitembiz.MoveSprintItemsSkipped{ID: id, Code: code, Message: msg})
					continue
				}
				entry, linked := linkedByItem[id]
				if !linked {
					// Already unlinked or moved in an earlier call; repeating is harmless.
					continue
				}
				candidates = append(candidates, entry)
			}
		}

		for _, candidate := range candidates {
			item, err := findFullRecordIncludingArchived(ctx, tx, actor.TenantID(), projectID, candidate.itemID)
			if err != nil {
				code, msg, fatal := rejectionReason(err)
				if fatal != nil {
					return fatal
				}
				result.Skipped = append(result.Skipped, workitembiz.MoveSprintItemsSkipped{ID: candidate.itemID, Code: code, Message: msg})
				continue
			}
			if item.ArchivedAt != nil {
				result.Skipped = append(result.Skipped, workitembiz.MoveSprintItemsSkipped{
					ID: item.ID, Code: "record_link_archived", Message: "关联包含已归档工作项，请先恢复再取消关联",
				})
				continue
			}
			if err := requireRecordMutable(item); err != nil {
				code, msg, fatal := rejectionReason(err)
				if fatal != nil {
					return fatal
				}
				result.Skipped = append(result.Skipped, workitembiz.MoveSprintItemsSkipped{ID: item.ID, Code: code, Message: msg})
				continue
			}
			action, err := access.loadRecordActionAccess(ctx, item.ID)
			if err != nil {
				return err
			}
			if err := action.require(ctx, access, item, action.policy.Update, true); err != nil {
				code, msg, fatal := rejectionReason(err)
				if fatal != nil {
					return fatal
				}
				result.Skipped = append(result.Skipped, workitembiz.MoveSprintItemsSkipped{ID: item.ID, Code: code, Message: msg})
				continue
			}

			oldLink := workitembiz.Link{RelationID: candidate.relationID, SourceID: item.ID, TargetID: sourceSprint.ID}
			if candidate.sprintIsSrc {
				oldLink = workitembiz.Link{RelationID: candidate.relationID, SourceID: sourceSprint.ID, TargetID: item.ID}
			}
			if _, err := validateLinkDefinition(ctx, access, oldLink, false); err != nil {
				code, msg, fatal := rejectionReason(err)
				if fatal != nil {
					return fatal
				}
				result.Skipped = append(result.Skipped, workitembiz.MoveSprintItemsSkipped{ID: item.ID, Code: code, Message: msg})
				continue
			}
			if err := s.requireDeliverableLinkPublication(ctx, access, configRevision, oldLink); err != nil {
				code, msg, fatal := rejectionReason(err)
				if fatal != nil {
					return fatal
				}
				result.Skipped = append(result.Skipped, workitembiz.MoveSprintItemsSkipped{ID: item.ID, Code: code, Message: msg})
				continue
			}

			var newLink workitembiz.Link
			var relDef configmodel.Relation
			var capacity workitemmodel.LinkCapacity
			if input.TargetSprintID != "" {
				newLink = workitembiz.Link{RelationID: candidate.relationID, SourceID: item.ID, TargetID: input.TargetSprintID}
				if candidate.sprintIsSrc {
					newLink = workitembiz.Link{RelationID: candidate.relationID, SourceID: input.TargetSprintID, TargetID: item.ID}
				}
				relDef = relationsByID[candidate.relationID]
				// Removing oldLink proves the item's singleton end is empty for the target link.
				capacity = workitemmodel.LinkCapacity{
					SourceKnown: !candidate.sprintIsSrc,
					TargetKnown: candidate.sprintIsSrc,
				}
				if !access.admin && !linkCapacityCovers(capacity, relDef) {
					code, msg, fatal := rejectionReason(recordLinkCapacityForbidden())
					if fatal != nil {
						return fatal
					}
					result.Skipped = append(result.Skipped, workitembiz.MoveSprintItemsSkipped{ID: item.ID, Code: code, Message: msg})
					continue
				}
				if _, err := validateLinkDefinition(ctx, access, newLink, true); err != nil {
					code, msg, fatal := rejectionReason(err)
					if fatal != nil {
						return fatal
					}
					result.Skipped = append(result.Skipped, workitembiz.MoveSprintItemsSkipped{ID: item.ID, Code: code, Message: msg})
					continue
				}
				if err := s.requireDeliverableLinkPublication(ctx, access, configRevision, newLink); err != nil {
					code, msg, fatal := rejectionReason(err)
					if fatal != nil {
						return fatal
					}
					result.Skipped = append(result.Skipped, workitembiz.MoveSprintItemsSkipped{ID: item.ID, Code: code, Message: msg})
					continue
				}
			}

			if _, err := tx.ExecContext(ctx, `SAVEPOINT move_sprint_item`); err != nil {
				return err
			}
			moveErr := s.deleteAuthorizedLinkInTransaction(ctx, access, oldLink, configRevision)
			if moveErr == nil && input.TargetSprintID != "" {
				var created bool
				created, moveErr = insertRecordLink(ctx, access, newLink, relDef, capacity, nil)
				if moveErr == nil && created {
					moveErr = s.appendLinkEvent(ctx, tx, actor, projectID, "work_item.linked", newLink)
				}
			}
			if moveErr != nil {
				if _, rbErr := tx.ExecContext(ctx, `ROLLBACK TO SAVEPOINT move_sprint_item`); rbErr != nil {
					return rbErr
				}
				if _, relErr := tx.ExecContext(ctx, `RELEASE SAVEPOINT move_sprint_item`); relErr != nil {
					return relErr
				}
				code, msg, fatal := rejectionReason(moveErr)
				if fatal != nil {
					return fatal
				}
				result.Skipped = append(result.Skipped, workitembiz.MoveSprintItemsSkipped{ID: item.ID, Code: code, Message: msg})
				continue
			}
			if _, err := tx.ExecContext(ctx, `RELEASE SAVEPOINT move_sprint_item`); err != nil {
				return err
			}
			result.Moved = append(result.Moved, item.ID)
		}

		if len(result.Moved) > 0 {
			if _, err := (recordCommandWriter{}).TouchRecordHeaderGenerationTx(ctx, tx, actor.TenantID(), projectID, sourceSprint.ID); err != nil {
				return err
			}
		}
		result.Revision, err = access.workItemRevision(ctx, sourceSprint.ID, authzsql.Active)
		return err
	})
	if err != nil {
		return workitembiz.MoveSprintItemsResult{}, err
	}
	return result, nil
}
