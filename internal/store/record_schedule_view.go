package store

import (
	"context"
	"database/sql"
	"slices"
	"strings"
	"time"

	"ones.local/backend/internal/authzsql"
)

type RecordScheduleQuery struct {
	RecordTreeQuery
	StartDate string `json:"startDate"`
	EndDate   string `json:"endDate"`
}

type RecordSchedulePage struct {
	RecordTreePage
	Bars          []RecordScheduleBar          `json:"bars"`
	PeerBars      []RecordScheduleBar          `json:"peerBars"`
	Dependencies  []RecordScheduleDependency   `json:"dependencies"`
	CriticalPaths []RecordScheduleCriticalPath `json:"criticalPaths"`
}

type RecordScheduleBar struct {
	Kind             string                     `json:"kind"`
	ProjectID        string                     `json:"projectId"`
	RecordID         string                     `json:"recordId"`
	PlanRootID       string                     `json:"planRootId,omitempty"`
	ActivityID       string                     `json:"activityId,omitempty"`
	NodeID           string                     `json:"nodeId,omitempty"`
	ParentID         string                     `json:"parentId,omitempty"`
	Title            string                     `json:"title"`
	Status           string                     `json:"status,omitempty"`
	StartDate        string                     `json:"startDate,omitempty"`
	EndDate          string                     `json:"endDate,omitempty"`
	EstimateMinutes  *int                       `json:"estimateMinutes,omitempty"`
	IsMilestone      bool                       `json:"isMilestone,omitempty"`
	Scheduled        bool                       `json:"scheduled"`
	ScheduleRequired bool                       `json:"scheduleRequired"`
	AssigneeIDs      []string                   `json:"assigneeIds,omitempty"`
	DateRangeFieldID string                     `json:"dateRangeFieldId,omitempty"`
	WorkItemRevision WorkItemRevision           `json:"revision,omitempty"`
	CriticalPath     *RecordPlanRowCriticalPath `json:"criticalPath,omitempty"`
}

type RecordScheduleEndpoint struct {
	ProjectID  string `json:"projectId"`
	PlanRootID string `json:"planRootId"`
	ActivityID string `json:"activityId"`
}

type RecordScheduleDependency struct {
	Predecessor    RecordScheduleEndpoint `json:"predecessor"`
	Target         RecordScheduleEndpoint `json:"target"`
	Kind           string                 `json:"kind"`
	Source         string                 `json:"source"`
	OffsetWorkdays *int                   `json:"offsetWorkdays,omitempty"`
	ScheduleLinked *bool                  `json:"scheduleLinked,omitempty"`
}

type RecordScheduleCriticalPath struct {
	ProjectID  string `json:"projectId"`
	PlanRootID string `json:"planRootId"`
	Partial    bool   `json:"partial"`
}

func ValidateRecordScheduleWindow(start, end string) error {
	badWindow := invalid("invalid_schedule_window", "请选择有效的开始与结束日期，窗口须为 1 至 366 个自然日")
	if start == "" || end == "" || !validScheduleDate(start) || !validScheduleDate(end) || start > end {
		return badWindow
	}
	first, _ := time.Parse(time.DateOnly, start)
	last, _ := time.Parse(time.DateOnly, end)
	if last.After(first.AddDate(0, 0, 365)) {
		return badWindow
	}
	return nil
}

func (s *Store) QueryProjectViewSchedule(ctx context.Context, actor Principal, projectID, viewID string, input RecordScheduleQuery) (RecordSchedulePage, error) {
	if err := ValidateRecordScheduleWindow(input.StartDate, input.EndDate); err != nil {
		return RecordSchedulePage{}, err
	}
	if !configIdentifier.MatchString(viewID) {
		return RecordSchedulePage{}, invalid("invalid_view_id", "请选择有效的视图")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return RecordSchedulePage{}, err
	}
	defer tx.Rollback()
	access, revision, err := authorizeRecordResourceRead(ctx, tx, actor, projectID, "project_view.query_schedule")
	if err != nil {
		return RecordSchedulePage{}, err
	}
	view, err := findProjectTreeView(ctx, access, viewID)
	if err != nil {
		return RecordSchedulePage{}, err
	}
	if view.Schedule == nil || view.Mode != "tree" && view.Mode != "list" {
		return RecordSchedulePage{}, invalid("invalid_schedule_view", "请选择已启用排期模式的视图")
	}
	// The bounded schedule seed reads use indexed joins. JIT compilation
	// dominated their execution time in the request benchmark.
	if _, err := tx.ExecContext(ctx, `SET LOCAL jit = off`); err != nil {
		return RecordSchedulePage{}, err
	}
	base, err := readRecordScheduleViewRows(ctx, access, view, revision, input)
	if err != nil {
		return RecordSchedulePage{}, err
	}
	page := RecordSchedulePage{RecordTreePage: base, Bars: []RecordScheduleBar{}, PeerBars: []RecordScheduleBar{},
		Dependencies: []RecordScheduleDependency{}, CriticalPaths: []RecordScheduleCriticalPath{}}
	if err := populateRecordScheduleView(ctx, access, s.regionalHolidays, *view.Schedule, input, &page); err != nil {
		return RecordSchedulePage{}, err
	}
	return page, tx.Commit()
}

func readRecordScheduleViewRows(ctx context.Context, access recordAccess, view SavedView, revision int64,
	input RecordScheduleQuery,
) (RecordTreePage, error) {
	viewRevision, err := projectViewReadRevision(ctx, access, view)
	if err != nil {
		return RecordTreePage{}, err
	}
	scope := recordQueryChecksum([]byte(strings.Join([]string{"record-schedule:v1", view.ID, input.StartDate, input.EndDate}, "\x00")))
	if view.Mode == "tree" {
		definition, err := loadProjectDefinition(ctx, access.tx, access.actor.TenantID, access.projectID, revision)
		if err != nil {
			return RecordTreePage{}, err
		}
		tree, err := resolveProjectTreeView(&definition, view)
		if err != nil {
			return RecordTreePage{}, err
		}
		settings := *view.Tree
		settings.Levels = slices.Clone(settings.Levels)
		for i := range settings.Levels {
			settings.Levels[i].Columns = view.Schedule.columns(settings.Levels[i].Level)
		}
		for level := 2; level <= settings.Depth; level++ {
			columns := view.Schedule.columns(level)
			if columns != nil && !slices.ContainsFunc(settings.Levels, func(item ProjectTreeViewLevel) bool { return item.Level == level }) {
				settings.Levels = append(settings.Levels, ProjectTreeViewLevel{Level: level, Columns: columns})
			}
		}
		slices.SortFunc(settings.Levels, func(a, b ProjectTreeViewLevel) int { return a.Level - b.Level })
		view.Tree, view.Columns, view.ID = &settings, view.Schedule.columns(1), scope
		return queryRecordTree(ctx, access, tree, view, revision, viewRevision, "", input.RecordTreeQuery)
	}
	if input.ParentID != "" || input.ParentLevel != 0 || input.ExpandDepth != 0 && input.ExpandDepth != 1 {
		return RecordTreePage{}, invalid("invalid_record_query", "列表排期不支持父项展开")
	}
	queryInput := RecordQueryInput{ViewID: view.ID, Limit: input.Limit, Cursor: input.Cursor, Search: input.Search}
	if err := normalizeRecordQuery(&queryInput); err != nil {
		return RecordTreePage{}, err
	}
	query := newRecordQueryStatement(access)
	query.includeProjectMetadata, query.allowFormulaCriteria = true, true
	view.Columns = view.Schedule.columns(1)
	if err := query.addCriteria(ctx, access, queryInput, view); err != nil {
		return RecordTreePage{}, err
	}
	fingerprint, err := recordQueryFingerprint(access.actor, access.projectID, queryInput)
	if err != nil {
		return RecordTreePage{}, err
	}
	plan := projectRecordQuery{access: access, view: view, viewRevision: viewRevision,
		order: recordQueryOrderFor(queryInput.Sort, view), query: query}
	page, err := plan.page(ctx, queryInput, recordQueryChecksum([]byte(scope+":"+fingerprint)), revision, access.admin || access.projectEditor)
	if err != nil {
		return RecordTreePage{}, err
	}
	ids := make([]string, 0, len(page.Items))
	for _, item := range page.Items {
		ids = append(ids, item.ID)
	}
	revisions, err := access.loadWorkItemRevisions(ctx, ids, authzsql.Active)
	if err != nil {
		return RecordTreePage{}, err
	}
	result := RecordTreePage{Rows: make([]RecordTreeRow, 0, len(page.Items)), NextCursor: page.NextCursor,
		ConfigRevision: revision, ViewRevision: viewRevision}
	for _, item := range page.Items {
		item.WorkItemRevision = revisions[item.ID]
		if !item.WorkItemRevision.Valid() {
			return RecordTreePage{}, invisibleRecord()
		}
		result.Rows = append(result.Rows, RecordTreeRow{Record: item, ProjectID: access.projectID, Level: 1})
	}
	return result, nil
}

func (bar RecordScheduleBar) endpoint() RecordScheduleEndpoint {
	return RecordScheduleEndpoint{ProjectID: bar.ProjectID, PlanRootID: bar.PlanRootID, ActivityID: bar.ActivityID}
}

func (bar RecordScheduleBar) overlaps(input RecordScheduleQuery) bool {
	start, end := bar.StartDate, bar.EndDate
	if start == "" {
		start = end
	}
	if end == "" {
		end = start
	}
	return start != "" && start <= input.EndDate && end >= input.StartDate
}

func scheduleBarFromActivity(projectID, rootID string, row RecordPlanRow) RecordScheduleBar {
	bar := RecordScheduleBar{Kind: row.Kind, ProjectID: projectID, RecordID: row.RecordID, PlanRootID: rootID,
		ActivityID: row.ID, NodeID: row.NodeID, ParentID: strings.TrimPrefix(row.ParentID, "record:"), Title: row.Title, Status: row.Status,
		IsMilestone: row.IsMilestone, AssigneeIDs: row.AssigneeIDs, CriticalPath: row.CriticalPath}
	bar.StartDate, bar.EndDate, bar.EstimateMinutes = row.Schedule.columns()
	bar.Scheduled = bar.StartDate != "" || bar.EndDate != ""
	return bar
}
