package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"ones.local/backend/internal/authzsql"
)

const (
	maxPlanBaselinesPerRecord   = 10
	maxPlanBaselineBatchRecords = 50
	maxPlanBaselineNameRunes    = 60
	maxPlanBaselineDescRunes    = 500
)

type RecordPlanBaselineSummary struct {
	ID                string    `json:"id"`
	RecordID          string    `json:"recordId"`
	Name              string    `json:"name"`
	Description       string    `json:"description,omitempty"`
	RecordRevision    int64     `json:"-"`
	CreatedAt         time.Time `json:"createdAt"`
	CreatedByMemberID string    `json:"createdByMemberId,omitempty"`
	UpdatedAt         time.Time `json:"updatedAt"`
}

type RecordPlanBaselineList struct {
	Enabled bool                        `json:"enabled"`
	CanEdit bool                        `json:"canEdit"`
	Items   []RecordPlanBaselineSummary `json:"items"`
}

type RecordPlanBaselineRow struct {
	ID                      string                   `json:"id"`
	Kind                    string                   `json:"kind"`
	ParentID                string                   `json:"parentId,omitempty"`
	RecordID                string                   `json:"recordId"`
	NodeID                  string                   `json:"nodeId,omitempty"`
	MilestoneID             string                   `json:"milestoneId,omitempty"`
	IsMilestone             bool                     `json:"isMilestone,omitempty"`
	Title                   string                   `json:"title"`
	Schedule                *Schedule                `json:"schedule,omitempty"`
	PlannedDurationWorkdays *int                     `json:"plannedDurationWorkdays,omitempty"`
	AssigneeIDs             []string                 `json:"assigneeIds,omitempty"`
	PredecessorIDs          []string                 `json:"predecessorIds,omitempty"`
	TaskDependencies        []TaskDependency         `json:"taskDependencies,omitempty"`
	ActivityDependencies    []PlanActivityDependency `json:"activityDependencies,omitempty"`
}

type RecordPlanBaseline struct {
	RecordPlanBaselineSummary
	Rows    []RecordPlanBaselineRow `json:"rows"`
	Partial bool                    `json:"partial,omitempty"`
}

type CreateRecordPlanBaselineInput struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

type UpdateRecordPlanBaselineInput struct {
	Name        *string `json:"name,omitempty"`
	Description *string `json:"description,omitempty"`
}

type BatchCreateRecordPlanBaselinesInput struct {
	RecordIDs   []string `json:"recordIds"`
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
}

type BatchCreateRecordPlanBaselineItem struct {
	RecordID     string                     `json:"recordId"`
	Baseline     *RecordPlanBaselineSummary `json:"baseline,omitempty"`
	ErrorCode    string                     `json:"errorCode,omitempty"`
	ErrorMessage string                     `json:"errorMessage,omitempty"`
}

type BatchCreateRecordPlanBaselinesResult struct {
	Items []BatchCreateRecordPlanBaselineItem `json:"items"`
}

// storedPlanBaselineRow omits titles and display strings so reads always resolve
// current titles and visibility under the reader's live permissions.
type storedPlanBaselineRow struct {
	ID                      string                   `json:"id"`
	Kind                    string                   `json:"kind"`
	ParentID                string                   `json:"parentId,omitempty"`
	RecordID                string                   `json:"recordId"`
	NodeID                  string                   `json:"nodeId,omitempty"`
	MilestoneID             string                   `json:"milestoneId,omitempty"`
	IsMilestone             bool                     `json:"isMilestone,omitempty"`
	StartDate               string                   `json:"startDate,omitempty"`
	DueDate                 string                   `json:"dueDate,omitempty"`
	PlannedDurationWorkdays *int                     `json:"plannedDurationWorkdays,omitempty"`
	EstimateMinutes         *int                     `json:"estimateMinutes,omitempty"`
	AssigneeIDs             []string                 `json:"assigneeIds,omitempty"`
	PredecessorIDs          []string                 `json:"predecessorIds,omitempty"`
	TaskDependencies        []TaskDependency         `json:"taskDependencies,omitempty"`
	ActivityDependencies    []PlanActivityDependency `json:"activityDependencies,omitempty"`
}

func planBaselineForbidden() error {
	return &Error{Code: "plan_baseline_forbidden", Message: "没有权限创建或管理该工作项的计划基线", Status: http.StatusForbidden}
}

func normalizePlanBaselineNameAndDesc(name, description string) (string, string, error) {
	name = strings.TrimSpace(name)
	description = strings.TrimSpace(description)
	if name == "" || utf8.RuneCountInString(name) > maxPlanBaselineNameRunes {
		return "", "", invalid("invalid_plan_baseline", "基线名称不能为空且不超过 60 个字符")
	}
	if utf8.RuneCountInString(description) > maxPlanBaselineDescRunes {
		return "", "", invalid("invalid_plan_baseline", "基线描述不能超过 500 个字符")
	}
	return name, description, nil
}

func loadRecordPlanBaselinePolicy(ctx context.Context, tx *sql.Tx, tenantID, projectID string, configRevision int64, typeID string) (*ProjectWorkItemBaselinePolicy, error) {
	definition, err := loadProjectDefinition(ctx, tx, tenantID, projectID, configRevision)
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

func canEditRecordPlanBaseline(ctx context.Context, access recordAccess, root Record, policy *ProjectWorkItemBaselinePolicy) (bool, error) {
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
		access.actor.TenantID, access.projectID, root.ID, access.actor.MemberID, policy.EditorRoleIDs).Scan(&allowed)
	return allowed, err
}

func captureRecordPlanBaselineRows(ctx context.Context, tx *sql.Tx, holidays RegionalHolidayReader, tenantID, projectID string, root Record) ([]storedPlanBaselineRow, error) {
	// Capture the complete active plan tree regardless of the creator's partial visibility.
	// Titles are NOT stored; reads filter and resolve titles under the reader's live permissions.
	fullAccess := recordAccess{
		tx:        tx,
		actor:     Principal{TenantID: tenantID},
		projectID: projectID,
		admin:     true,
	}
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
	if err := projectRecordPlanPlannedDurations(ctx, fullAccess, rows); err != nil {
		return nil, err
	}
	if err := projectPlanActivityDependencies(ctx, fullAccess, root.ID, rows); err != nil {
		return nil, err
	}
	calendar, err := loadTenantWorkCalendarWithHolidays(ctx, tx, holidays, tenantID)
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
			validScheduleDate(item.StartDate) && validScheduleDate(item.DueDate) && item.StartDate <= item.DueDate {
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

func createRecordPlanBaselineInTx(ctx context.Context, access recordAccess, holidays RegionalHolidayReader, configRevision int64, root Record, input CreateRecordPlanBaselineInput) (RecordPlanBaselineSummary, error) {
	if access.actor.IsApplication() {
		return RecordPlanBaselineSummary{}, applicationOperationForbidden()
	}
	name, description, err := normalizePlanBaselineNameAndDesc(input.Name, input.Description)
	if err != nil {
		return RecordPlanBaselineSummary{}, err
	}
	policy, err := loadRecordPlanBaselinePolicy(ctx, access.tx, access.actor.TenantID, access.projectID, configRevision, root.TypeID)
	if err != nil {
		return RecordPlanBaselineSummary{}, err
	}
	if policy == nil || !policy.Enabled {
		return RecordPlanBaselineSummary{}, conflict("plan_baseline_disabled", "该工作项类型未启用计划基线管理")
	}
	allowed, err := canEditRecordPlanBaseline(ctx, access, root, policy)
	if err != nil {
		return RecordPlanBaselineSummary{}, err
	}
	if !allowed {
		return RecordPlanBaselineSummary{}, planBaselineForbidden()
	}
	// Lock the root record to serialize baseline creation against the 10-baseline cap.
	var lockedRev int64
	err = access.tx.QueryRowContext(ctx, `SELECT revision FROM records
		WHERE (tenant_id,project_id,id)=($1,$2,$3) AND deleted_at IS NULL FOR UPDATE`,
		access.actor.TenantID, access.projectID, root.ID).Scan(&lockedRev)
	if errors.Is(err, sql.ErrNoRows) {
		return RecordPlanBaselineSummary{}, invisibleRecord()
	}
	if err != nil {
		return RecordPlanBaselineSummary{}, err
	}
	root.Revision = lockedRev

	var existing int
	if err := access.tx.QueryRowContext(ctx, `SELECT count(*) FROM record_plan_baselines
		WHERE (tenant_id,project_id,record_id)=($1,$2,$3)`,
		access.actor.TenantID, access.projectID, root.ID).Scan(&existing); err != nil {
		return RecordPlanBaselineSummary{}, err
	}
	if existing >= maxPlanBaselinesPerRecord {
		return RecordPlanBaselineSummary{}, conflict("plan_baseline_limit", "每个工作项最多保存 10 个计划基线")
	}

	rows, err := captureRecordPlanBaselineRows(ctx, access.tx, holidays, access.actor.TenantID, access.projectID, root)
	if err != nil {
		return RecordPlanBaselineSummary{}, err
	}
	encodedRows, err := json.Marshal(rows)
	if err != nil {
		return RecordPlanBaselineSummary{}, err
	}
	baselineUUID, err := newSystemUUID()
	if err != nil {
		return RecordPlanBaselineSummary{}, err
	}
	baselineID := baselineUUID.String()
	var summary RecordPlanBaselineSummary
	summary.ID = baselineID
	summary.RecordID = root.ID
	summary.Name = name
	summary.Description = description
	summary.RecordRevision = root.Revision
	summary.CreatedByMemberID = access.actor.MemberID
	err = access.tx.QueryRowContext(ctx, `INSERT INTO record_plan_baselines
		(tenant_id, project_id, record_id, id, name, description, record_revision, rows, created_by_member_id)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8::jsonb,$9)
		RETURNING created_at, updated_at`,
		access.actor.TenantID, access.projectID, root.ID, baselineID, name, description, root.Revision, string(encodedRows), access.actor.MemberID).
		Scan(&summary.CreatedAt, &summary.UpdatedAt)
	if err != nil {
		return RecordPlanBaselineSummary{}, err
	}
	if err := appendEvent(ctx, access.tx, access.actor, access.projectID, recordPlanBaselineCreatedEvent, recordResource(root),
		map[string]string{"baselineId": baselineID}); err != nil {
		return RecordPlanBaselineSummary{}, err
	}
	return summary, nil
}

func (s *Store) ListRecordPlanBaselines(ctx context.Context, actor Principal, projectID, recordID string) (RecordPlanBaselineList, error) {
	ctx = s.withWorkItemWriter(ctx)
	if !ValidWorkItemID(recordID) {
		return RecordPlanBaselineList{}, invisibleRecord()
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return RecordPlanBaselineList{}, err
	}
	defer tx.Rollback()
	access, configRevision, err := authorizeRecordResourceRead(ctx, tx, actor, projectID, "record_plan.read")
	if err != nil {
		return RecordPlanBaselineList{}, err
	}
	if err := access.requireRecordVisibility(ctx, recordID, true); err != nil {
		return RecordPlanBaselineList{}, err
	}
	root, err := findRecord(ctx, tx, actor.TenantID, projectID, recordID)
	if err != nil {
		return RecordPlanBaselineList{}, err
	}
	policy, err := loadRecordPlanBaselinePolicy(ctx, tx, actor.TenantID, projectID, configRevision, root.TypeID)
	if err != nil {
		return RecordPlanBaselineList{}, err
	}
	canEdit, err := canEditRecordPlanBaseline(ctx, access, root, policy)
	if err != nil {
		return RecordPlanBaselineList{}, err
	}
	items, err := queryRows(ctx, tx, scanRecordPlanBaselineSummary, `SELECT id::text, record_id::text, name, description,
		record_revision, created_at, COALESCE(created_by_member_id, ''), updated_at
		FROM record_plan_baselines
		WHERE (tenant_id,project_id,record_id)=($1,$2,$3)
		ORDER BY created_at DESC, id DESC`, actor.TenantID, projectID, recordID)
	if err != nil {
		return RecordPlanBaselineList{}, err
	}
	if items == nil {
		items = []RecordPlanBaselineSummary{}
	}
	return RecordPlanBaselineList{
		Enabled: policy != nil && policy.Enabled,
		CanEdit: canEdit,
		Items:   items,
	}, tx.Commit()
}

func scanRecordPlanBaselineSummary(row scanner) (RecordPlanBaselineSummary, error) {
	var item RecordPlanBaselineSummary
	err := row.Scan(&item.ID, &item.RecordID, &item.Name, &item.Description,
		&item.RecordRevision, &item.CreatedAt, &item.CreatedByMemberID, &item.UpdatedAt)
	return item, err
}

func loadAndProjectRecordPlanBaseline(ctx context.Context, access recordAccess, root Record, baselineID string) (RecordPlanBaseline, error) {
	if !ValidWorkItemID(baselineID) {
		return RecordPlanBaseline{}, missing("plan_baseline_not_found", "未找到指定的计划基线")
	}
	var summary RecordPlanBaselineSummary
	var rawRows []byte
	err := access.tx.QueryRowContext(ctx, `SELECT id::text, record_id::text, name, description,
		record_revision, created_at, COALESCE(created_by_member_id, ''), updated_at, rows
		FROM record_plan_baselines
		WHERE (tenant_id,project_id,record_id,id)=($1,$2,$3,$4)`,
		access.actor.TenantID, access.projectID, root.ID, baselineID).
		Scan(&summary.ID, &summary.RecordID, &summary.Name, &summary.Description,
			&summary.RecordRevision, &summary.CreatedAt, &summary.CreatedByMemberID, &summary.UpdatedAt, &rawRows)
	if errors.Is(err, sql.ErrNoRows) {
		return RecordPlanBaseline{}, missing("plan_baseline_not_found", "未找到指定的计划基线")
	}
	if err != nil {
		return RecordPlanBaseline{}, err
	}
	var stored []storedPlanBaselineRow
	if err := json.Unmarshal(rawRows, &stored); err != nil {
		return RecordPlanBaseline{}, err
	}
	rows, partial, err := projectStoredPlanBaselineRows(ctx, access, root, stored)
	if err != nil {
		return RecordPlanBaseline{}, err
	}
	return RecordPlanBaseline{
		RecordPlanBaselineSummary: summary,
		Rows:                      rows,
		Partial:                   partial,
	}, nil
}

func projectStoredPlanBaselineRows(ctx context.Context, access recordAccess, root Record, stored []storedPlanBaselineRow) ([]RecordPlanBaselineRow, bool, error) {
	nodeNames := map[string]string{}
	flow, err := recordNodeFlow(ctx, access.tx, access.actor.TenantID, access.projectID, root.ID)
	if err != nil {
		return nil, false, err
	}
	if flow != nil && flow.NodeFlow != nil {
		for _, node := range flow.NodeFlow.Nodes {
			nodeNames[node.ID] = node.Name
		}
	}
	milestoneTitles := map[string]string{}
	settings, err := loadRecordPlanSettings(ctx, access.tx, access.actor.TenantID, access.projectID, root.ID)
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
		// Include soft-deleted (recycle-bin) records under live access rules so
		// tasks deleted after a baseline remain visible to authorized readers
		// and compare as "removed". Permanently purged rows no longer exist in
		// records and are marked partial.
		found, err := queryRows(ctx, access.tx, func(r scanner) (titleRow, error) {
			var tr titleRow
			err := r.Scan(&tr.id, &tr.title, &tr.visible)
			return tr, err
		}, `SELECT r.id::text, r.title, `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(4), authzsql.Param(5), authzsql.Historical)+`
			FROM records r
			WHERE (r.tenant_id,r.project_id)=($1,$2) AND r.id=ANY($3::uuid[])`,
			access.actor.TenantID, access.projectID, recordIDs, access.memberID(), access.admin)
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

	// Mark partial whenever the caller's read scope is permission-filtered (like
	// metrics permissionFiltered), without revealing whether hidden rows exist.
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
		var sched *Schedule
		if item.StartDate != "" || item.DueDate != "" || item.EstimateMinutes != nil {
			s := Schedule{StartDate: item.StartDate, DueDate: item.DueDate}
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
	// Redact references to invisible rows inside parentId and dependency lists.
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
			filtered := make([]TaskDependency, 0, len(row.TaskDependencies))
			for _, dep := range row.TaskDependencies {
				if visibleRecordIDs[dep.PredecessorID] {
					filtered = append(filtered, dep)
				}
			}
			row.TaskDependencies = filtered
		}
		if len(row.ActivityDependencies) > 0 {
			filtered := make([]PlanActivityDependency, 0, len(row.ActivityDependencies))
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

func (s *Store) RecordPlanBaseline(ctx context.Context, actor Principal, projectID, recordID, baselineID string) (RecordPlanBaseline, error) {
	ctx = s.withWorkItemWriter(ctx)
	if !ValidWorkItemID(recordID) {
		return RecordPlanBaseline{}, invisibleRecord()
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return RecordPlanBaseline{}, err
	}
	defer tx.Rollback()
	access, _, err := authorizeRecordResourceRead(ctx, tx, actor, projectID, "record_plan.read")
	if err != nil {
		return RecordPlanBaseline{}, err
	}
	if err := access.requireRecordVisibility(ctx, recordID, true); err != nil {
		return RecordPlanBaseline{}, err
	}
	root, err := findRecord(ctx, tx, actor.TenantID, projectID, recordID)
	if err != nil {
		return RecordPlanBaseline{}, err
	}
	baseline, err := loadAndProjectRecordPlanBaseline(ctx, access, root, baselineID)
	if err != nil {
		return RecordPlanBaseline{}, err
	}
	return baseline, tx.Commit()
}

func (s *Store) CreateRecordPlanBaseline(ctx context.Context, actor Principal, projectID, recordID string, input CreateRecordPlanBaselineInput) (RecordPlanBaselineSummary, error) {
	ctx = s.withWorkItemWriter(ctx)
	if actor.IsApplication() {
		return RecordPlanBaselineSummary{}, applicationOperationForbidden()
	}
	if !ValidWorkItemID(recordID) {
		return RecordPlanBaselineSummary{}, invisibleRecord()
	}
	if _, _, err := normalizePlanBaselineNameAndDesc(input.Name, input.Description); err != nil {
		return RecordPlanBaselineSummary{}, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return RecordPlanBaselineSummary{}, err
	}
	defer tx.Rollback()
	configRevision, _, err := authorizeRecordForm(ctx, tx, actor, projectID, false)
	if err != nil {
		return RecordPlanBaselineSummary{}, err
	}
	access, err := loadRecordAccess(ctx, tx, actor, projectID)
	if err != nil {
		return RecordPlanBaselineSummary{}, err
	}
	if err := access.requireRecordVisibility(ctx, recordID, true); err != nil {
		return RecordPlanBaselineSummary{}, err
	}
	root, err := findRecord(ctx, tx, actor.TenantID, projectID, recordID)
	if err != nil {
		return RecordPlanBaselineSummary{}, err
	}
	summary, err := createRecordPlanBaselineInTx(ctx, access, s.regionalHolidays, configRevision, root, input)
	if err != nil {
		return RecordPlanBaselineSummary{}, err
	}
	return summary, tx.Commit()
}

func (s *Store) UpdateRecordPlanBaseline(ctx context.Context, actor Principal, projectID, recordID, baselineID string, input UpdateRecordPlanBaselineInput) (RecordPlanBaselineSummary, error) {
	ctx = s.withWorkItemWriter(ctx)
	if actor.IsApplication() {
		return RecordPlanBaselineSummary{}, applicationOperationForbidden()
	}
	if !ValidWorkItemID(recordID) {
		return RecordPlanBaselineSummary{}, invisibleRecord()
	}
	if !ValidWorkItemID(baselineID) {
		return RecordPlanBaselineSummary{}, missing("plan_baseline_not_found", "未找到指定的计划基线")
	}
	if input.Name == nil && input.Description == nil {
		return RecordPlanBaselineSummary{}, invalid("invalid_plan_baseline", "请提供要修改的基线名称或描述")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return RecordPlanBaselineSummary{}, err
	}
	defer tx.Rollback()
	configRevision, _, err := authorizeRecordForm(ctx, tx, actor, projectID, false)
	if err != nil {
		return RecordPlanBaselineSummary{}, err
	}
	access, err := loadRecordAccess(ctx, tx, actor, projectID)
	if err != nil {
		return RecordPlanBaselineSummary{}, err
	}
	if err := access.requireRecordVisibility(ctx, recordID, true); err != nil {
		return RecordPlanBaselineSummary{}, err
	}
	root, err := findRecord(ctx, tx, actor.TenantID, projectID, recordID)
	if err != nil {
		return RecordPlanBaselineSummary{}, err
	}
	policy, err := loadRecordPlanBaselinePolicy(ctx, tx, actor.TenantID, projectID, configRevision, root.TypeID)
	if err != nil {
		return RecordPlanBaselineSummary{}, err
	}
	allowed, err := canEditRecordPlanBaseline(ctx, access, root, policy)
	if err != nil {
		return RecordPlanBaselineSummary{}, err
	}
	if !allowed {
		return RecordPlanBaselineSummary{}, planBaselineForbidden()
	}
	var current RecordPlanBaselineSummary
	err = tx.QueryRowContext(ctx, `SELECT id::text, record_id::text, name, description,
		record_revision, created_at, COALESCE(created_by_member_id, ''), updated_at
		FROM record_plan_baselines
		WHERE (tenant_id,project_id,record_id,id)=($1,$2,$3,$4) FOR UPDATE`,
		actor.TenantID, projectID, recordID, baselineID).
		Scan(&current.ID, &current.RecordID, &current.Name, &current.Description,
			&current.RecordRevision, &current.CreatedAt, &current.CreatedByMemberID, &current.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return RecordPlanBaselineSummary{}, missing("plan_baseline_not_found", "未找到指定的计划基线")
	}
	if err != nil {
		return RecordPlanBaselineSummary{}, err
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
		return RecordPlanBaselineSummary{}, err
	}
	current.Name = nextName
	current.Description = nextDesc
	err = tx.QueryRowContext(ctx, `UPDATE record_plan_baselines
		SET name=$5, description=$6, updated_at=statement_timestamp()
		WHERE (tenant_id,project_id,record_id,id)=($1,$2,$3,$4)
		RETURNING updated_at`,
		actor.TenantID, projectID, recordID, baselineID, nextName, nextDesc).Scan(&current.UpdatedAt)
	if err != nil {
		return RecordPlanBaselineSummary{}, err
	}
	return current, tx.Commit()
}

func (s *Store) DeleteRecordPlanBaseline(ctx context.Context, actor Principal, projectID, recordID, baselineID string) error {
	ctx = s.withWorkItemWriter(ctx)
	if actor.IsApplication() {
		return applicationOperationForbidden()
	}
	if !ValidWorkItemID(recordID) {
		return invisibleRecord()
	}
	if !ValidWorkItemID(baselineID) {
		return missing("plan_baseline_not_found", "未找到指定的计划基线")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	configRevision, _, err := authorizeRecordForm(ctx, tx, actor, projectID, false)
	if err != nil {
		return err
	}
	access, err := loadRecordAccess(ctx, tx, actor, projectID)
	if err != nil {
		return err
	}
	if err := access.requireRecordVisibility(ctx, recordID, true); err != nil {
		return err
	}
	root, err := findRecord(ctx, tx, actor.TenantID, projectID, recordID)
	if err != nil {
		return err
	}
	policy, err := loadRecordPlanBaselinePolicy(ctx, tx, actor.TenantID, projectID, configRevision, root.TypeID)
	if err != nil {
		return err
	}
	allowed, err := canEditRecordPlanBaseline(ctx, access, root, policy)
	if err != nil {
		return err
	}
	if !allowed {
		return planBaselineForbidden()
	}
	result, err := tx.ExecContext(ctx, `DELETE FROM record_plan_baselines
		WHERE (tenant_id,project_id,record_id,id)=($1,$2,$3,$4)`,
		actor.TenantID, projectID, recordID, baselineID)
	if err != nil {
		return err
	}
	deleted, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if deleted == 0 {
		return missing("plan_baseline_not_found", "未找到指定的计划基线")
	}
	if err := appendEvent(ctx, tx, actor, projectID, recordPlanBaselineDeletedEvent, recordResource(root),
		map[string]string{"baselineId": baselineID}); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) BatchCreateRecordPlanBaselines(ctx context.Context, actor Principal, projectID string, input BatchCreateRecordPlanBaselinesInput) (BatchCreateRecordPlanBaselinesResult, error) {
	ctx = s.withWorkItemWriter(ctx)
	if actor.IsApplication() {
		return BatchCreateRecordPlanBaselinesResult{}, applicationOperationForbidden()
	}
	if len(input.RecordIDs) == 0 || len(input.RecordIDs) > maxPlanBaselineBatchRecords {
		return BatchCreateRecordPlanBaselinesResult{}, invalid("invalid_plan_baseline_batch", "批量创建基线需指定 1 至 50 个工作项")
	}
	seen := make(map[string]struct{}, len(input.RecordIDs))
	for _, id := range input.RecordIDs {
		if !ValidWorkItemID(id) {
			return BatchCreateRecordPlanBaselinesResult{}, invalid("invalid_plan_baseline_batch", "工作项标识无效")
		}
		if _, dup := seen[id]; dup {
			return BatchCreateRecordPlanBaselinesResult{}, invalid("invalid_plan_baseline_batch", "批量创建基线不能包含重复的工作项")
		}
		seen[id] = struct{}{}
	}
	if _, _, err := normalizePlanBaselineNameAndDesc(input.Name, input.Description); err != nil {
		return BatchCreateRecordPlanBaselinesResult{}, err
	}
	// Verify project access up front.
	checkTx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return BatchCreateRecordPlanBaselinesResult{}, err
	}
	_, _, authErr := authorizeRecordForm(ctx, checkTx, actor, projectID, false)
	_ = checkTx.Rollback()
	if authErr != nil {
		return BatchCreateRecordPlanBaselinesResult{}, authErr
	}

	items := make([]BatchCreateRecordPlanBaselineItem, 0, len(input.RecordIDs))
	single := CreateRecordPlanBaselineInput{Name: input.Name, Description: input.Description}
	for _, recordID := range input.RecordIDs {
		summary, err := s.CreateRecordPlanBaseline(ctx, actor, projectID, recordID, single)
		if err != nil {
			var domain *Error
			if errors.As(err, &domain) {
				items = append(items, BatchCreateRecordPlanBaselineItem{
					RecordID:     recordID,
					ErrorCode:    domain.Code,
					ErrorMessage: domain.Message,
				})
				continue
			}
			return BatchCreateRecordPlanBaselinesResult{}, err
		}
		copySummary := summary
		items = append(items, BatchCreateRecordPlanBaselineItem{
			RecordID: recordID,
			Baseline: &copySummary,
		})
	}
	return BatchCreateRecordPlanBaselinesResult{Items: items}, nil
}
