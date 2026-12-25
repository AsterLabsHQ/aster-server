package planning

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	planningtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/planning"
)

const (
	maxPlanBaselinesPerRecord   = 10
	maxPlanBaselineBatchRecords = 50
	maxPlanBaselineNameRunes    = 60
	maxPlanBaselineDescRunes    = 500

	recordPlanBaselineCreatedEvent = planningmodel.RecordPlanBaselineCreatedEvent
	recordPlanBaselineDeletedEvent = planningmodel.RecordPlanBaselineDeletedEvent
)

// storedPlanBaselineRow omits titles and display strings so reads always resolve
// current titles and visibility under the reader's live permissions.
type storedPlanBaselineRow struct {
	ID                      string                               `json:"id"`
	Kind                    string                               `json:"kind"`
	ParentID                string                               `json:"parentId,omitempty"`
	RecordID                string                               `json:"recordId"`
	NodeID                  string                               `json:"nodeId,omitempty"`
	MilestoneID             string                               `json:"milestoneId,omitempty"`
	IsMilestone             bool                                 `json:"isMilestone,omitempty"`
	StartDate               string                               `json:"startDate,omitempty"`
	DueDate                 string                               `json:"dueDate,omitempty"`
	PlannedDurationWorkdays *int                                 `json:"plannedDurationWorkdays,omitempty"`
	EstimateMinutes         *int                                 `json:"estimateMinutes,omitempty"`
	AssigneeIDs             []string                             `json:"assigneeIds,omitempty"`
	PredecessorIDs          []string                             `json:"predecessorIds,omitempty"`
	TaskDependencies        []planningbiz.TaskDependency         `json:"taskDependencies,omitempty"`
	ActivityDependencies    []planningbiz.PlanActivityDependency `json:"activityDependencies,omitempty"`
}

func planBaselineForbidden() error {
	return forbidden("plan_baseline_forbidden", "没有权限创建或管理该工作项的计划基线")
}

func normalizePlanBaselineNameAndDesc(name, description string) (string, string, error) {
	name = strings.TrimSpace(name)
	description = strings.TrimSpace(description)
	if name == "" || utf8.RuneCountInString(name) > maxPlanBaselineNameRunes {
		return "", "", planningbiz.Invalid("invalid_plan_baseline", "基线名称不能为空且不超过 60 个字符")
	}
	if utf8.RuneCountInString(description) > maxPlanBaselineDescRunes {
		return "", "", planningbiz.Invalid("invalid_plan_baseline", "基线描述不能超过 500 个字符")
	}
	return name, description, nil
}

// lockRecordMutableForBaseline acquires a share lock on the record row so
// baseline updates or deletes serialize against concurrent termination or freeze.
func lockRecordMutableForBaseline(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) error {
	var archivedAt, terminatedAt, frozenAt sql.NullTime
	err := tx.QueryRowContext(ctx, `SELECT archived_at, terminated_at, frozen_at FROM records
		WHERE (tenant_id,project_id,id)=($1,$2,$3) AND deleted_at IS NULL FOR SHARE`,
		tenantID, projectID, recordID).Scan(&archivedAt, &terminatedAt, &frozenAt)
	if errors.Is(err, sql.ErrNoRows) || archivedAt.Valid {
		return invisibleRecord()
	}
	if err != nil {
		return err
	}
	if terminatedAt.Valid {
		return conflict("record_terminated", "该工作项已终止，请先恢复后再操作")
	}
	if frozenAt.Valid {
		return conflict("record_frozen", "该工作项已冻结，请先解冻后再操作")
	}
	return nil
}

func loadRecordPlanBaselinePolicy(ctx context.Context, tx *sql.Tx, tenantID, projectID string, configRevision int64, typeID string) (*configmodel.ProjectWorkItemBaselinePolicy, error) {
	definition, err := loadProjectDefinitionSnapshot(ctx, tx, tenantID, projectID, configRevision)
	if err != nil {
		return nil, err
	}
	for _, kind := range definition.Types {
		if kind.ID == typeID {
			return kind.Baseline, nil
		}
	}
	return nil, nil
}

func canEditRecordPlanBaseline(ctx context.Context, access planAccess, rootID string, policy *configmodel.ProjectWorkItemBaselinePolicy) (bool, error) {
	if access.actor.IsApplication() {
		return false, nil
	}
	if access.admin {
		return true, nil
	}
	if policy == nil || len(policy.EditorRoleIDs) == 0 {
		return false, nil
	}
	var allowed bool
	err := access.tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM record_role_assignments
		WHERE (tenant_id,project_id,record_id)=($1,$2,$3) AND member_id=$4 AND role_id=ANY($5::text[]))`,
		access.actor.TenantID(), access.projectID, rootID, access.actor.MemberID(), policy.EditorRoleIDs).Scan(&allowed)
	return allowed, err
}

func captureRecordPlanBaselineRows(ctx context.Context, access planAccess, root workitemmodel.Record) ([]storedPlanBaselineRow, error) {
	tx, tenantID, projectID := access.tx, access.tenantID(), access.projectID
	fullAccess := newSystemPlanAccess(tx, tenantID, projectID, access.workItem, access.events, access.automationDates)

	settings, err := loadRecordPlanSettings(ctx, tx, tenantID, projectID, root.ID)
	if err != nil {
		return nil, err
	}
	records, _, err := selectRecordPlanRows(ctx, fullAccess, root.ID)
	if err != nil {
		return nil, err
	}
	extras, _, err := projectRecordPlanActivities(ctx, fullAccess, root, settings)
	if err != nil {
		return nil, err
	}
	rows := orderRecordPlanRows(root.ID, records, extras)
	if err := projectRecordPlanPlannedDurations(ctx, tx, tenantID, projectID, rows); err != nil {
		return nil, err
	}
	if err := projectPlanActivityDependencies(ctx, fullAccess, root.ID, rows); err != nil {
		return nil, err
	}
	calendar, err := loadTenantWorkCalendarTx(ctx, tx, tenantID)
	if err != nil {
		return nil, err
	}
	eval := newWorkCalendarEvaluator(calendar)

	stored := make([]storedPlanBaselineRow, 0, len(rows))
	for _, row := range rows {
		item := storedPlanBaselineRow{
			ID:                   row.ID,
			Kind:                 row.Kind,
			ParentID:             row.ParentID,
			RecordID:             row.RecordID,
			NodeID:               row.NodeID,
			MilestoneID:          row.MilestoneID,
			IsMilestone:          row.IsMilestone,
			AssigneeIDs:          slices.Clone(row.AssigneeIDs),
			PredecessorIDs:       slices.Clone(row.PredecessorIDs),
			TaskDependencies:     slices.Clone(row.TaskDependencies),
			ActivityDependencies: slices.Clone(row.ActivityDependencies),
		}
		if row.Schedule != nil {
			item.StartDate = row.Schedule.StartDate
			item.DueDate = row.Schedule.DueDate
			if row.Schedule.EstimateMinutes != nil {
				m := *row.Schedule.EstimateMinutes
				item.EstimateMinutes = &m
			}
		}
		if row.PlannedDurationWorkdays != nil {
			d := *row.PlannedDurationWorkdays
			item.PlannedDurationWorkdays = &d
		} else if item.StartDate != "" && item.DueDate != "" && !item.IsMilestone && item.Kind != "milestone" &&
			planningbiz.ValidScheduleDate(item.StartDate) && planningbiz.ValidScheduleDate(item.DueDate) && item.StartDate <= item.DueDate {
			from, _ := time.Parse(time.DateOnly, item.StartDate)
			until, _ := time.Parse(time.DateOnly, item.DueDate)
			if workdays, err := countRecordPlanWorkdays(ctx, eval, from, until); err == nil && workdays > 0 {
				item.PlannedDurationWorkdays = &workdays
			}
		}
		stored = append(stored, item)
	}
	return stored, nil
}

func createRecordPlanBaselineInTx(ctx context.Context, access planAccess, configRevision int64, root workitemmodel.Record, input planningbiz.CreateRecordPlanBaselineInput) (planningbiz.RecordPlanBaselineSummary, error) {
	if access.actor.IsApplication() {
		return planningbiz.RecordPlanBaselineSummary{}, applicationOperationForbidden()
	}
	name, description, err := normalizePlanBaselineNameAndDesc(input.Name, input.Description)
	if err != nil {
		return planningbiz.RecordPlanBaselineSummary{}, err
	}
	policy, err := loadRecordPlanBaselinePolicy(ctx, access.tx, access.actor.TenantID(), access.projectID, configRevision, root.TypeID)
	if err != nil {
		return planningbiz.RecordPlanBaselineSummary{}, err
	}
	if policy == nil || !policy.Enabled {
		return planningbiz.RecordPlanBaselineSummary{}, conflict("plan_baseline_disabled", "该工作项类型未启用计划基线管理")
	}
	allowed, err := canEditRecordPlanBaseline(ctx, access, root.ID, policy)
	if err != nil {
		return planningbiz.RecordPlanBaselineSummary{}, err
	}
	if !allowed {
		return planningbiz.RecordPlanBaselineSummary{}, planBaselineForbidden()
	}
	var lockedRev int64
	var archivedAt, terminatedAt, frozenAt sql.NullTime
	err = access.tx.QueryRowContext(ctx, `SELECT revision, archived_at, terminated_at, frozen_at FROM records
		WHERE (tenant_id,project_id,id)=($1,$2,$3) AND deleted_at IS NULL FOR UPDATE`,
		access.actor.TenantID(), access.projectID, root.ID).Scan(&lockedRev, &archivedAt, &terminatedAt, &frozenAt)
	if errors.Is(err, sql.ErrNoRows) || archivedAt.Valid {
		return planningbiz.RecordPlanBaselineSummary{}, invisibleRecord()
	}
	if err != nil {
		return planningbiz.RecordPlanBaselineSummary{}, err
	}
	// Check lifecycle state after the row lock so concurrent termination or freeze cannot slip past.
	if terminatedAt.Valid {
		return planningbiz.RecordPlanBaselineSummary{}, conflict("record_terminated", "该工作项已终止，请先恢复后再操作")
	}
	if frozenAt.Valid {
		return planningbiz.RecordPlanBaselineSummary{}, conflict("record_frozen", "该工作项已冻结，请先解冻后再操作")
	}
	root.Revision = lockedRev

	var existing int
	if err := access.tx.QueryRowContext(ctx, `SELECT count(*) FROM record_plan_baselines
		WHERE (tenant_id,project_id,record_id)=($1,$2,$3)`,
		access.actor.TenantID(), access.projectID, root.ID).Scan(&existing); err != nil {
		return planningbiz.RecordPlanBaselineSummary{}, err
	}
	if existing >= maxPlanBaselinesPerRecord {
		return planningbiz.RecordPlanBaselineSummary{}, conflict("plan_baseline_limit", "每个工作项最多保存 10 个计划基线")
	}

	rows, err := captureRecordPlanBaselineRows(ctx, access, root)
	if err != nil {
		return planningbiz.RecordPlanBaselineSummary{}, err
	}
	encodedRows, err := json.Marshal(rows)
	if err != nil {
		return planningbiz.RecordPlanBaselineSummary{}, err
	}
	baselineUUID, err := platformid.NewUUIDv7()
	if err != nil {
		return planningbiz.RecordPlanBaselineSummary{}, err
	}
	baselineID := baselineUUID.String()
	var summary planningbiz.RecordPlanBaselineSummary
	summary.ID = baselineID
	summary.RecordID = root.ID
	summary.Name = name
	summary.Description = description
	summary.RecordRevision = root.Revision
	summary.CreatedByMemberID = access.actor.MemberID()
	err = access.tx.QueryRowContext(ctx, `INSERT INTO record_plan_baselines
		(tenant_id, project_id, record_id, id, name, description, record_revision, rows, created_by_member_id)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8::jsonb,$9)
		RETURNING created_at, updated_at`,
		access.actor.TenantID(), access.projectID, root.ID, baselineID, name, description, root.Revision, string(encodedRows), access.actor.MemberID()).
		Scan(&summary.CreatedAt, &summary.UpdatedAt)
	if err != nil {
		return planningbiz.RecordPlanBaselineSummary{}, err
	}
	if err := access.appendRecordEvent(ctx, root, recordPlanBaselineCreatedEvent, map[string]string{"baselineId": baselineID}); err != nil {
		return planningbiz.RecordPlanBaselineSummary{}, err
	}
	return summary, nil
}

func deleteRecordPlanBaselinesForRecordTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM record_plan_baselines WHERE (tenant_id,project_id,record_id)=($1,$2,$3)`,
		tenantID, projectID, recordID)
	return err
}

// ListRecordPlanBaselines returns baseline summaries and edit capability for one work item.
func (s *Service) ListRecordPlanBaselines(ctx context.Context, actor planningbiz.Actor, projectID, recordID string) (planningbiz.RecordPlanBaselineList, error) {
	if !validWorkItemID(recordID) {
		return planningbiz.RecordPlanBaselineList{}, invisibleRecord()
	}
	var result planningbiz.RecordPlanBaselineList
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		access, configRevision, err := s.authorizeRecordResourceRead(ctx, tx, actor, projectID, "record_plan.read")
		if err != nil {
			return err
		}
		if err := access.requireRecordVisibility(ctx, recordID, true); err != nil {
			return err
		}
		root, err := findRecord(ctx, tx, actor.TenantID(), projectID, recordID)
		if err != nil {
			return err
		}
		policy, err := loadRecordPlanBaselinePolicy(ctx, tx, actor.TenantID(), projectID, configRevision, root.TypeID)
		if err != nil {
			return err
		}
		canEdit, err := canEditRecordPlanBaseline(ctx, access, root.ID, policy)
		if err != nil {
			return err
		}
		_qRows, _qErr := tx.QueryContext(ctx, `SELECT id::text, record_id::text, name, description,
			record_revision, created_at, COALESCE(created_by_member_id, ''), updated_at
			FROM record_plan_baselines
			WHERE (tenant_id,project_id,record_id)=($1,$2,$3)
			ORDER BY created_at DESC, id DESC`, actor.TenantID(), projectID, recordID)
		items, err := scanRows(_qRows, _qErr, scanRecordPlanBaselineSummary)
		if err != nil {
			return err
		}
		if items == nil {
			items = []planningbiz.RecordPlanBaselineSummary{}
		}
		result = planningbiz.RecordPlanBaselineList{
			Enabled: policy != nil && policy.Enabled,
			CanEdit: canEdit,
			Items:   items,
		}
		return nil
	})
	return result, err
}

func scanRecordPlanBaselineSummary(row scanner) (planningbiz.RecordPlanBaselineSummary, error) {
	var item planningbiz.RecordPlanBaselineSummary
	err := row.Scan(&item.ID, &item.RecordID, &item.Name, &item.Description,
		&item.RecordRevision, &item.CreatedAt, &item.CreatedByMemberID, &item.UpdatedAt)
	return item, err
}

func loadAndProjectRecordPlanBaseline(ctx context.Context, access planAccess, root workitemmodel.Record, baselineID string) (planningbiz.RecordPlanBaseline, error) {
	if !validWorkItemID(baselineID) {
		return planningbiz.RecordPlanBaseline{}, planningbiz.Missing("plan_baseline_not_found", "未找到指定的计划基线")
	}
	var summary planningbiz.RecordPlanBaselineSummary
	var rawRows []byte
	err := access.tx.QueryRowContext(ctx, `SELECT id::text, record_id::text, name, description,
		record_revision, created_at, COALESCE(created_by_member_id, ''), updated_at, rows
		FROM record_plan_baselines
		WHERE (tenant_id,project_id,record_id,id)=($1,$2,$3,$4)`,
		access.actor.TenantID(), access.projectID, root.ID, baselineID).
		Scan(&summary.ID, &summary.RecordID, &summary.Name, &summary.Description,
			&summary.RecordRevision, &summary.CreatedAt, &summary.CreatedByMemberID, &summary.UpdatedAt, &rawRows)
	if errors.Is(err, sql.ErrNoRows) {
		return planningbiz.RecordPlanBaseline{}, planningbiz.Missing("plan_baseline_not_found", "未找到指定的计划基线")
	}
	if err != nil {
		return planningbiz.RecordPlanBaseline{}, err
	}
	var stored []storedPlanBaselineRow
	if err := json.Unmarshal(rawRows, &stored); err != nil {
		return planningbiz.RecordPlanBaseline{}, err
	}
	rows, partial, err := projectStoredPlanBaselineRows(ctx, access, root, stored)
	if err != nil {
		return planningbiz.RecordPlanBaseline{}, err
	}
	return planningbiz.RecordPlanBaseline{
		RecordPlanBaselineSummary: summary,
		Rows:                      rows,
		Partial:                   partial,
	}, nil
}

func projectStoredPlanBaselineRows(ctx context.Context, access planAccess, root workitemmodel.Record, stored []storedPlanBaselineRow) ([]RecordPlanBaselineRow, bool, error) {
	nodeNames := map[string]string{}
	reader, err := access.requireWorkItemNodeReads()
	if err != nil {
		return nil, false, err
	}
	flow, err := reader.RecordNodeFlowTx(ctx, access.tx, access.actor.TenantID(), access.projectID, root.ID)
	if err != nil {
		return nil, false, err
	}
	if flow != nil && flow.NodeFlow != nil {
		for _, node := range flow.NodeFlow.Nodes {
			nodeNames[node.ID] = node.Name
		}
	}
	milestoneTitles := map[string]string{}
	settings, err := loadRecordPlanSettings(ctx, access.tx, access.actor.TenantID(), access.projectID, root.ID)
	if err != nil {
		return nil, false, err
	}
	for _, m := range settings.Milestones {
		milestoneTitles[m.ID] = m.Title
	}

	recordIDSet := map[string]struct{}{}
	recordIDs := make([]string, 0, len(stored))
	for _, item := range stored {
		if (item.Kind == "task" || item.Kind == "work_item") && item.RecordID != "" {
			if _, seen := recordIDSet[item.RecordID]; !seen {
				recordIDSet[item.RecordID] = struct{}{}
				recordIDs = append(recordIDs, item.RecordID)
			}
		}
	}
	visibleTitles := map[string]string{}
	existingRecords := map[string]bool{}
	if len(recordIDs) > 0 {
		type titleRow struct {
			id      string
			title   string
			visible bool
		}
		_qRows, _qErr := access.tx.QueryContext(ctx, `SELECT r.id::text, r.title, (TRUE AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(4), authzsql.Param(5), authzsql.Historical)+`)
			FROM records r
			WHERE (r.tenant_id,r.project_id)=($1,$2) AND r.id=ANY($3::uuid[])`, access.actor.TenantID(), access.projectID, recordIDs, access.memberID(), access.admin)
		found, err := scanRows(_qRows, _qErr, func(r scanner) (titleRow, error) {
			var tr titleRow
			err := r.Scan(&tr.id, &tr.title, &tr.visible)
			return tr, err
		})
		if err != nil {
			return nil, false, err
		}
		for _, item := range found {
			existingRecords[item.id] = true
			if item.visible {
				visibleTitles[item.id] = item.title
			}
		}
	}

	partial := !access.admin || access.actor.IsApplication()
	visibleRowIDs := make(map[string]bool, len(stored))
	visibleRecordIDs := make(map[string]bool, len(visibleTitles))
	for id := range visibleTitles {
		visibleRecordIDs[id] = true
	}
	projected := make([]RecordPlanBaselineRow, 0, len(stored))
	for _, item := range stored {
		var title string
		switch item.Kind {
		case "work_item", "task":
			if !existingRecords[item.RecordID] {
				partial = true
				continue
			}
			t, ok := visibleTitles[item.RecordID]
			if !ok {
				continue
			}
			title = t
		case "node":
			if name, ok := nodeNames[item.NodeID]; ok && name != "" {
				title = name
			} else {
				title = item.NodeID
			}
		case "milestone":
			if name, ok := milestoneTitles[item.MilestoneID]; ok && name != "" {
				title = name
			} else {
				title = item.MilestoneID
			}
		default:
			continue
		}
		visibleRowIDs[item.ID] = true
		var sched *planningbiz.Schedule
		if item.StartDate != "" || item.DueDate != "" || item.EstimateMinutes != nil {
			s := planningbiz.Schedule{StartDate: item.StartDate, DueDate: item.DueDate}
			if item.EstimateMinutes != nil {
				m := *item.EstimateMinutes
				s.EstimateMinutes = &m
			}
			sched = &s
		}
		var duration *int
		if item.PlannedDurationWorkdays != nil {
			d := *item.PlannedDurationWorkdays
			duration = &d
		}
		projected = append(projected, RecordPlanBaselineRow{
			ID:                      item.ID,
			Kind:                    item.Kind,
			ParentID:                item.ParentID,
			RecordID:                item.RecordID,
			NodeID:                  item.NodeID,
			MilestoneID:             item.MilestoneID,
			IsMilestone:             item.IsMilestone,
			Title:                   title,
			Schedule:                sched,
			PlannedDurationWorkdays: duration,
			AssigneeIDs:             slices.Clone(item.AssigneeIDs),
			PredecessorIDs:          slices.Clone(item.PredecessorIDs),
			TaskDependencies:        slices.Clone(item.TaskDependencies),
			ActivityDependencies:    slices.Clone(item.ActivityDependencies),
		})
	}
	for i := range projected {
		row := &projected[i]
		if row.ParentID != "" && !visibleRowIDs[row.ParentID] {
			row.ParentID = ""
		}
		if len(row.PredecessorIDs) > 0 {
			filtered := make([]string, 0, len(row.PredecessorIDs))
			for _, id := range row.PredecessorIDs {
				if visibleRowIDs[id] {
					filtered = append(filtered, id)
				}
			}
			row.PredecessorIDs = filtered
		}
		if len(row.TaskDependencies) > 0 {
			filtered := make([]planningbiz.TaskDependency, 0, len(row.TaskDependencies))
			for _, dep := range row.TaskDependencies {
				if visibleRecordIDs[dep.PredecessorID] {
					filtered = append(filtered, dep)
				}
			}
			row.TaskDependencies = filtered
		}
		if len(row.ActivityDependencies) > 0 {
			filtered := make([]planningbiz.PlanActivityDependency, 0, len(row.ActivityDependencies))
			for _, dep := range row.ActivityDependencies {
				if visibleRowIDs[dep.PredecessorID] {
					filtered = append(filtered, dep)
				}
			}
			row.ActivityDependencies = filtered
		}
	}
	return projected, partial, nil
}

// RecordPlanBaseline reads and projects one saved plan baseline under the caller's live permissions.
func (s *Service) RecordPlanBaseline(ctx context.Context, actor planningbiz.Actor, projectID, recordID, baselineID string) (planningbiz.RecordPlanBaseline, error) {
	if !validWorkItemID(recordID) {
		return planningbiz.RecordPlanBaseline{}, invisibleRecord()
	}
	var result planningbiz.RecordPlanBaseline
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		access, _, err := s.authorizeRecordResourceRead(ctx, tx, actor, projectID, "record_plan.read")
		if err != nil {
			return err
		}
		if err := access.requireRecordVisibility(ctx, recordID, true); err != nil {
			return err
		}
		root, err := findRecord(ctx, tx, actor.TenantID(), projectID, recordID)
		if err != nil {
			return err
		}
		result, err = loadAndProjectRecordPlanBaseline(ctx, access, root, baselineID)
		return err
	})
	return result, err
}

// CreateRecordPlanBaseline captures and persists a new plan baseline snapshot.
func (s *Service) CreateRecordPlanBaseline(ctx context.Context, actor planningbiz.Actor, projectID, recordID string, input planningbiz.CreateRecordPlanBaselineInput) (planningbiz.RecordPlanBaselineSummary, error) {
	ctx = planningtx.WithWriter(ctx, s.Writer())
	if actor.IsApplication() {
		return planningbiz.RecordPlanBaselineSummary{}, applicationOperationForbidden()
	}
	if !validWorkItemID(recordID) {
		return planningbiz.RecordPlanBaselineSummary{}, invisibleRecord()
	}
	if _, _, err := normalizePlanBaselineNameAndDesc(input.Name, input.Description); err != nil {
		return planningbiz.RecordPlanBaselineSummary{}, err
	}
	var summary planningbiz.RecordPlanBaselineSummary
	err := s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		form, err := authorizeRecordFormAccess(ctx, tx, actor, projectID, applicationScopeWorkItemsRead, false)
		if err != nil {
			return err
		}
		access, err := s.loadPlanAccess(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		if err := access.requireRecordVisibility(ctx, recordID, true); err != nil {
			return err
		}
		root, err := findRecord(ctx, tx, actor.TenantID(), projectID, recordID)
		if err != nil {
			return err
		}
		summary, err = createRecordPlanBaselineInTx(ctx, access, form.revision, root, input)
		return err
	})
	return summary, err
}

// UpdateRecordPlanBaseline edits the name and/or description of an existing baseline.
func (s *Service) UpdateRecordPlanBaseline(ctx context.Context, actor planningbiz.Actor, projectID, recordID, baselineID string, input planningbiz.UpdateRecordPlanBaselineInput) (planningbiz.RecordPlanBaselineSummary, error) {
	if actor.IsApplication() {
		return planningbiz.RecordPlanBaselineSummary{}, applicationOperationForbidden()
	}
	if !validWorkItemID(recordID) {
		return planningbiz.RecordPlanBaselineSummary{}, invisibleRecord()
	}
	if !validWorkItemID(baselineID) {
		return planningbiz.RecordPlanBaselineSummary{}, planningbiz.Missing("plan_baseline_not_found", "未找到指定的计划基线")
	}
	if input.Name == nil && input.Description == nil {
		return planningbiz.RecordPlanBaselineSummary{}, planningbiz.Invalid("invalid_plan_baseline", "请提供要修改的基线名称或描述")
	}
	var current planningbiz.RecordPlanBaselineSummary
	err := s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		form, err := authorizeRecordFormAccess(ctx, tx, actor, projectID, applicationScopeWorkItemsRead, false)
		if err != nil {
			return err
		}
		access, err := s.loadPlanAccess(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		if err := access.requireRecordVisibility(ctx, recordID, true); err != nil {
			return err
		}
		root, err := findRecord(ctx, tx, actor.TenantID(), projectID, recordID)
		if err != nil {
			return err
		}
		policy, err := loadRecordPlanBaselinePolicy(ctx, tx, actor.TenantID(), projectID, form.revision, root.TypeID)
		if err != nil {
			return err
		}
		allowed, err := canEditRecordPlanBaseline(ctx, access, root.ID, policy)
		if err != nil {
			return err
		}
		if !allowed {
			return planBaselineForbidden()
		}
		if err := lockRecordMutableForBaseline(ctx, tx, actor.TenantID(), projectID, root.ID); err != nil {
			return err
		}
		err = tx.QueryRowContext(ctx, `SELECT id::text, record_id::text, name, description,
			record_revision, created_at, COALESCE(created_by_member_id, ''), updated_at
			FROM record_plan_baselines
			WHERE (tenant_id,project_id,record_id,id)=($1,$2,$3,$4) FOR UPDATE`,
			actor.TenantID(), projectID, recordID, baselineID).
			Scan(&current.ID, &current.RecordID, &current.Name, &current.Description,
				&current.RecordRevision, &current.CreatedAt, &current.CreatedByMemberID, &current.UpdatedAt)
		if errors.Is(err, sql.ErrNoRows) {
			return planningbiz.Missing("plan_baseline_not_found", "未找到指定的计划基线")
		}
		if err != nil {
			return err
		}
		nextName := current.Name
		if input.Name != nil {
			nextName = *input.Name
		}
		nextDesc := current.Description
		if input.Description != nil {
			nextDesc = *input.Description
		}
		nextName, nextDesc, err = normalizePlanBaselineNameAndDesc(nextName, nextDesc)
		if err != nil {
			return err
		}
		current.Name = nextName
		current.Description = nextDesc
		return tx.QueryRowContext(ctx, `UPDATE record_plan_baselines
			SET name=$5, description=$6, updated_at=statement_timestamp()
			WHERE (tenant_id,project_id,record_id,id)=($1,$2,$3,$4)
			RETURNING updated_at`,
			actor.TenantID(), projectID, recordID, baselineID, nextName, nextDesc).Scan(&current.UpdatedAt)
	})
	return current, err
}

// DeleteRecordPlanBaseline deletes one saved baseline and emits an audit event.
func (s *Service) DeleteRecordPlanBaseline(ctx context.Context, actor planningbiz.Actor, projectID, recordID, baselineID string) error {
	ctx = planningtx.WithWriter(ctx, s.Writer())
	if actor.IsApplication() {
		return applicationOperationForbidden()
	}
	if !validWorkItemID(recordID) {
		return invisibleRecord()
	}
	if !validWorkItemID(baselineID) {
		return planningbiz.Missing("plan_baseline_not_found", "未找到指定的计划基线")
	}
	return s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		form, err := authorizeRecordFormAccess(ctx, tx, actor, projectID, applicationScopeWorkItemsRead, false)
		if err != nil {
			return err
		}
		access, err := s.loadPlanAccess(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		if err := access.requireRecordVisibility(ctx, recordID, true); err != nil {
			return err
		}
		root, err := findRecord(ctx, tx, actor.TenantID(), projectID, recordID)
		if err != nil {
			return err
		}
		policy, err := loadRecordPlanBaselinePolicy(ctx, tx, actor.TenantID(), projectID, form.revision, root.TypeID)
		if err != nil {
			return err
		}
		allowed, err := canEditRecordPlanBaseline(ctx, access, root.ID, policy)
		if err != nil {
			return err
		}
		if !allowed {
			return planBaselineForbidden()
		}
		if err := lockRecordMutableForBaseline(ctx, tx, actor.TenantID(), projectID, root.ID); err != nil {
			return err
		}
		result, err := tx.ExecContext(ctx, `DELETE FROM record_plan_baselines
			WHERE (tenant_id,project_id,record_id,id)=($1,$2,$3,$4)`,
			actor.TenantID(), projectID, recordID, baselineID)
		if err != nil {
			return err
		}
		deleted, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if deleted == 0 {
			return planningbiz.Missing("plan_baseline_not_found", "未找到指定的计划基线")
		}
		return access.appendRecordEvent(ctx, root, recordPlanBaselineDeletedEvent, map[string]string{"baselineId": baselineID})
	})
}

// BatchCreateRecordPlanBaselines creates a baseline snapshot for each requested work item.
func (s *Service) BatchCreateRecordPlanBaselines(ctx context.Context, actor planningbiz.Actor, projectID string, input planningbiz.BatchCreateRecordPlanBaselinesInput) (planningbiz.BatchCreateRecordPlanBaselinesResult, error) {
	ctx = planningtx.WithWriter(ctx, s.Writer())
	if actor.IsApplication() {
		return planningbiz.BatchCreateRecordPlanBaselinesResult{}, applicationOperationForbidden()
	}
	if len(input.RecordIDs) == 0 || len(input.RecordIDs) > maxPlanBaselineBatchRecords {
		return planningbiz.BatchCreateRecordPlanBaselinesResult{}, planningbiz.Invalid("invalid_plan_baseline_batch", "批量创建基线需指定 1 至 50 个工作项")
	}
	seen := make(map[string]struct{}, len(input.RecordIDs))
	for _, id := range input.RecordIDs {
		if !validWorkItemID(id) {
			return planningbiz.BatchCreateRecordPlanBaselinesResult{}, planningbiz.Invalid("invalid_plan_baseline_batch", "工作项标识无效")
		}
		if _, dup := seen[id]; dup {
			return planningbiz.BatchCreateRecordPlanBaselinesResult{}, planningbiz.Invalid("invalid_plan_baseline_batch", "批量创建基线不能包含重复的工作项")
		}
		seen[id] = struct{}{}
	}
	if _, _, err := normalizePlanBaselineNameAndDesc(input.Name, input.Description); err != nil {
		return planningbiz.BatchCreateRecordPlanBaselinesResult{}, err
	}
	if err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		_, err := authorizeRecordFormAccess(ctx, tx, actor, projectID, applicationScopeWorkItemsRead, false)
		return err
	}); err != nil {
		return planningbiz.BatchCreateRecordPlanBaselinesResult{}, err
	}

	items := make([]BatchCreateRecordPlanBaselineItem, 0, len(input.RecordIDs))
	single := planningbiz.CreateRecordPlanBaselineInput{Name: input.Name, Description: input.Description}
	for _, recordID := range input.RecordIDs {
		summary, err := s.CreateRecordPlanBaseline(ctx, actor, projectID, recordID, single)
		if err != nil {
			var domain *errs.Error
			if errors.As(err, &domain) {
				items = append(items, BatchCreateRecordPlanBaselineItem{
					RecordID:     recordID,
					ErrorCode:    domain.Code,
					ErrorMessage: domain.Message,
				})
				continue
			}
			return planningbiz.BatchCreateRecordPlanBaselinesResult{}, err
		}
		copySummary := summary
		items = append(items, BatchCreateRecordPlanBaselineItem{
			RecordID: recordID,
			Baseline: &copySummary,
		})
	}
	return planningbiz.BatchCreateRecordPlanBaselinesResult{Items: items}, nil
}
