package store

import (
	"context"
	"database/sql"
	"slices"
	"time"
)

type CompareRecordPlanBaselinesInput struct {
	BaselineID          string   `json:"baselineId"`
	TargetBaselineID    string   `json:"targetBaselineId,omitempty"`
	ChangedOnly         bool     `json:"changedOnly,omitempty"`
	MinVarianceWorkdays *int     `json:"minVarianceWorkdays,omitempty"`
	RowKinds            []string `json:"rowKinds,omitempty"`
}

type RecordPlanBaselineCompareRow struct {
	ID                       string    `json:"id"`
	Kind                     string    `json:"kind"`
	ParentID                 string    `json:"parentId,omitempty"`
	RecordID                 string    `json:"recordId"`
	NodeID                   string    `json:"nodeId,omitempty"`
	MilestoneID              string    `json:"milestoneId,omitempty"`
	IsMilestone              bool      `json:"isMilestone,omitempty"`
	Title                    string    `json:"title"`
	Status                   string    `json:"status"`
	BaseSchedule             *Schedule `json:"baseSchedule,omitempty"`
	TargetSchedule           *Schedule `json:"targetSchedule,omitempty"`
	BaseDurationWorkdays     *int      `json:"baseDurationWorkdays,omitempty"`
	TargetDurationWorkdays   *int      `json:"targetDurationWorkdays,omitempty"`
	StartVarianceWorkdays    *int      `json:"startVarianceWorkdays,omitempty"`
	DueVarianceWorkdays      *int      `json:"dueVarianceWorkdays,omitempty"`
	DurationVarianceWorkdays *int      `json:"durationVarianceWorkdays,omitempty"`
	EstimateMinutesDelta     *int      `json:"estimateMinutesDelta,omitempty"`
	AssigneesChanged         bool      `json:"assigneesChanged"`
	BaseAssigneeIDs          []string  `json:"baseAssigneeIds,omitempty"`
	TargetAssigneeIDs        []string  `json:"targetAssigneeIds,omitempty"`
}

type RecordPlanBaselineCompareSummary struct {
	DelayedRowCount            int    `json:"delayedRowCount"`
	AheadRowCount              int    `json:"aheadRowCount"`
	AddedRowCount              int    `json:"addedRowCount"`
	RemovedRowCount            int    `json:"removedRowCount"`
	ChangedRowCount            int    `json:"changedRowCount"`
	UnchangedRowCount          int    `json:"unchangedRowCount"`
	BaseProjectEndDate         string `json:"baseProjectEndDate,omitempty"`
	TargetProjectEndDate       string `json:"targetProjectEndDate,omitempty"`
	ProjectEndVarianceWorkdays *int   `json:"projectEndVarianceWorkdays,omitempty"`
}

type RecordPlanBaselineCompareResult struct {
	BaseBaseline   RecordPlanBaselineSummary        `json:"baseBaseline"`
	TargetBaseline *RecordPlanBaselineSummary       `json:"targetBaseline,omitempty"`
	Summary        RecordPlanBaselineCompareSummary `json:"summary"`
	Rows           []RecordPlanBaselineCompareRow   `json:"rows"`
	Partial        bool                             `json:"partial,omitempty"`
}

func normalizeCompareRecordPlanBaselinesInput(input CompareRecordPlanBaselinesInput) (CompareRecordPlanBaselinesInput, error) {
	if !ValidWorkItemID(input.BaselineID) {
		return CompareRecordPlanBaselinesInput{}, invalid("invalid_plan_baseline_compare", "请提供有效的基线标识")
	}
	if input.TargetBaselineID != "" && !ValidWorkItemID(input.TargetBaselineID) {
		return CompareRecordPlanBaselinesInput{}, invalid("invalid_plan_baseline_compare", "请提供有效的对比目标基线标识")
	}
	if input.MinVarianceWorkdays != nil && *input.MinVarianceWorkdays < 0 {
		return CompareRecordPlanBaselinesInput{}, invalid("invalid_plan_baseline_compare", "偏差阈值不能为负数")
	}
	if len(input.RowKinds) > 0 {
		seen := make(map[string]bool, len(input.RowKinds))
		kinds := make([]string, 0, len(input.RowKinds))
		for _, kind := range input.RowKinds {
			switch kind {
			case "work_item", "node", "task", "milestone":
				if !seen[kind] {
					seen[kind] = true
					kinds = append(kinds, kind)
				}
			default:
				return CompareRecordPlanBaselinesInput{}, invalid("invalid_plan_baseline_compare", "行类型筛选仅支持 work_item、node、task、milestone")
			}
		}
		input.RowKinds = kinds
	}
	return input, nil
}

func (s *Store) CompareRecordPlanBaselines(ctx context.Context, actor Principal, projectID, recordID string, input CompareRecordPlanBaselinesInput) (RecordPlanBaselineCompareResult, error) {
	if !ValidWorkItemID(recordID) {
		return RecordPlanBaselineCompareResult{}, invisibleRecord()
	}
	input, err := normalizeCompareRecordPlanBaselinesInput(input)
	if err != nil {
		return RecordPlanBaselineCompareResult{}, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return RecordPlanBaselineCompareResult{}, err
	}
	defer tx.Rollback()
	if _, _, err := authorizeRecordForm(ctx, tx, actor, projectID, false); err != nil {
		return RecordPlanBaselineCompareResult{}, err
	}
	access, err := loadRecordAccess(ctx, tx, actor, projectID)
	if err != nil {
		return RecordPlanBaselineCompareResult{}, err
	}
	if err := access.requireRecordVisibility(ctx, recordID, true); err != nil {
		return RecordPlanBaselineCompareResult{}, err
	}
	root, err := findRecord(ctx, tx, actor.TenantID, projectID, recordID)
	if err != nil {
		return RecordPlanBaselineCompareResult{}, err
	}
	baseBaseline, err := loadAndProjectRecordPlanBaseline(ctx, access, root, input.BaselineID)
	if err != nil {
		return RecordPlanBaselineCompareResult{}, err
	}
	calendar, err := loadTenantWorkCalendar(ctx, tx, actor.TenantID)
	if err != nil {
		return RecordPlanBaselineCompareResult{}, err
	}
	eval := newWorkCalendarEvaluator(calendar)

	partial := baseBaseline.Partial
	var targetSummary *RecordPlanBaselineSummary
	var targetRows []RecordPlanBaselineRow

	if input.TargetBaselineID != "" {
		targetBaseline, err := loadAndProjectRecordPlanBaseline(ctx, access, root, input.TargetBaselineID)
		if err != nil {
			return RecordPlanBaselineCompareResult{}, err
		}
		if targetBaseline.Partial {
			partial = true
		}
		copySummary := targetBaseline.RecordPlanBaselineSummary
		targetSummary = &copySummary
		targetRows = targetBaseline.Rows
	} else {
		settings, err := loadRecordPlanSettings(ctx, tx, actor.TenantID, projectID, recordID)
		if err != nil {
			return RecordPlanBaselineCompareResult{}, err
		}
		records, truncated, err := selectRecordPlanRows(ctx, access, recordID)
		if err != nil {
			return RecordPlanBaselineCompareResult{}, err
		}
		if truncated {
			partial = true
		} else {
			hidden, err := hasHiddenRecordPlanDescendants(ctx, access, recordID, len(records))
			if err != nil {
				return RecordPlanBaselineCompareResult{}, err
			}
			if hidden {
				partial = true
			}
		}
		extras, _, err := projectRecordPlanActivities(ctx, access, root, settings)
		if err != nil {
			return RecordPlanBaselineCompareResult{}, err
		}
		liveRows := orderRecordPlanRows(recordID, records, extras)
		if err := projectRecordPlanPlannedDurations(ctx, access, liveRows); err != nil {
			return RecordPlanBaselineCompareResult{}, err
		}
		targetRows = livePlanRowsToBaselineRows(ctx, eval, liveRows)
	}

	summary, comparedRows := computeRecordPlanBaselineComparison(eval, baseBaseline.Rows, targetRows, input)
	return RecordPlanBaselineCompareResult{
		BaseBaseline:   baseBaseline.RecordPlanBaselineSummary,
		TargetBaseline: targetSummary,
		Summary:        summary,
		Rows:           comparedRows,
		Partial:        partial,
	}, tx.Commit()
}

func livePlanRowsToBaselineRows(ctx context.Context, eval workCalendarEvaluator, rows []RecordPlanRow) []RecordPlanBaselineRow {
	result := make([]RecordPlanBaselineRow, 0, len(rows))
	for _, row := range rows {
		var sched *Schedule
		if row.Schedule != nil {
			copySched := *row.Schedule
			if row.Schedule.EstimateMinutes != nil {
				m := *row.Schedule.EstimateMinutes
				copySched.EstimateMinutes = &m
			}
			sched = &copySched
		}
		var duration *int
		if row.PlannedDurationWorkdays != nil {
			d := *row.PlannedDurationWorkdays
			duration = &d
		} else if sched != nil && sched.StartDate != "" && sched.DueDate != "" && !row.IsMilestone && row.Kind != "milestone" &&
			validScheduleDate(sched.StartDate) && validScheduleDate(sched.DueDate) && sched.StartDate <= sched.DueDate {
			from, _ := time.Parse(time.DateOnly, sched.StartDate)
			until, _ := time.Parse(time.DateOnly, sched.DueDate)
			if workdays, err := countRecordPlanWorkdays(ctx, eval, from, until); err == nil && workdays > 0 {
				duration = &workdays
			}
		}
		result = append(result, RecordPlanBaselineRow{
			ID:                      row.ID,
			Kind:                    row.Kind,
			ParentID:                row.ParentID,
			RecordID:                row.RecordID,
			NodeID:                  row.NodeID,
			MilestoneID:             row.MilestoneID,
			IsMilestone:             row.IsMilestone,
			Title:                   row.Title,
			Schedule:                sched,
			PlannedDurationWorkdays: duration,
			AssigneeIDs:             slices.Clone(row.AssigneeIDs),
		})
	}
	return result
}

func computeRecordPlanBaselineComparison(
	eval workCalendarEvaluator,
	baseRows []RecordPlanBaselineRow,
	targetRows []RecordPlanBaselineRow,
	input CompareRecordPlanBaselinesInput,
) (RecordPlanBaselineCompareSummary, []RecordPlanBaselineCompareRow) {
	var minDay, maxDay int64
	hasDate := false
	trackDateStr := func(text string) {
		if text == "" || !validScheduleDate(text) {
			return
		}
		parsed, _ := time.Parse(time.DateOnly, text)
		num := workCalendarDayNumber(parsed)
		if !hasDate {
			minDay, maxDay, hasDate = num, num, true
			return
		}
		if num < minDay {
			minDay = num
		}
		if num > maxDay {
			maxDay = num
		}
	}
	var baseProjectEnd, targetProjectEnd string
	for _, row := range baseRows {
		if row.Schedule != nil {
			trackDateStr(row.Schedule.StartDate)
			trackDateStr(row.Schedule.DueDate)
			if row.Schedule.DueDate != "" && validScheduleDate(row.Schedule.DueDate) && row.Schedule.DueDate > baseProjectEnd {
				baseProjectEnd = row.Schedule.DueDate
			}
		}
	}
	for _, row := range targetRows {
		if row.Schedule != nil {
			trackDateStr(row.Schedule.StartDate)
			trackDateStr(row.Schedule.DueDate)
			if row.Schedule.DueDate != "" && validScheduleDate(row.Schedule.DueDate) && row.Schedule.DueDate > targetProjectEnd {
				targetProjectEnd = row.Schedule.DueDate
			}
		}
	}

	var workIndex workdayCalendarIndex
	if hasDate {
		workIndex = buildWorkdayCalendarIndex(eval, minDay, maxDay)
	}
	startDateDiff := func(baseStr, targetStr string) *int {
		if baseStr == "" || targetStr == "" || !validScheduleDate(baseStr) || !validScheduleDate(targetStr) {
			return nil
		}
		b, _ := time.Parse(time.DateOnly, baseStr)
		t, _ := time.Parse(time.DateOnly, targetStr)
		delta := workIndex.next(t) - workIndex.next(b)
		return &delta
	}
	dueDateDiff := func(baseStr, targetStr string) *int {
		if baseStr == "" || targetStr == "" || !validScheduleDate(baseStr) || !validScheduleDate(targetStr) {
			return nil
		}
		b, _ := time.Parse(time.DateOnly, baseStr)
		t, _ := time.Parse(time.DateOnly, targetStr)
		delta := workIndex.prev(t) - workIndex.prev(b)
		return &delta
	}
	rowDuration := func(row RecordPlanBaselineRow) *int {
		if row.PlannedDurationWorkdays != nil {
			d := *row.PlannedDurationWorkdays
			return &d
		}
		if row.Schedule != nil && row.Schedule.StartDate != "" && row.Schedule.DueDate != "" &&
			!row.IsMilestone && row.Kind != "milestone" &&
			validScheduleDate(row.Schedule.StartDate) && validScheduleDate(row.Schedule.DueDate) &&
			row.Schedule.StartDate <= row.Schedule.DueDate {
			s, _ := time.Parse(time.DateOnly, row.Schedule.StartDate)
			f, _ := time.Parse(time.DateOnly, row.Schedule.DueDate)
			d := workIndex.prev(f) - workIndex.next(s) + 1
			if d > 0 {
				return &d
			}
		}
		return nil
	}

	baseByID := make(map[string]RecordPlanBaselineRow, len(baseRows))
	for _, row := range baseRows {
		baseByID[row.ID] = row
	}
	targetByID := make(map[string]RecordPlanBaselineRow, len(targetRows))
	for _, row := range targetRows {
		targetByID[row.ID] = row
	}

	// Deterministic order: all target rows in target order, followed by removed base rows in base order.
	orderedIDs := make([]string, 0, len(targetRows)+len(baseRows))
	seen := make(map[string]bool, len(targetRows)+len(baseRows))
	for _, row := range targetRows {
		if !seen[row.ID] {
			seen[row.ID] = true
			orderedIDs = append(orderedIDs, row.ID)
		}
	}
	for _, row := range baseRows {
		if !seen[row.ID] {
			seen[row.ID] = true
			orderedIDs = append(orderedIDs, row.ID)
		}
	}

	summary := RecordPlanBaselineCompareSummary{
		BaseProjectEndDate:         baseProjectEnd,
		TargetProjectEndDate:       targetProjectEnd,
		ProjectEndVarianceWorkdays: dueDateDiff(baseProjectEnd, targetProjectEnd),
	}

	kindFilter := make(map[string]bool, len(input.RowKinds))
	for _, kind := range input.RowKinds {
		kindFilter[kind] = true
	}

	filtered := make([]RecordPlanBaselineCompareRow, 0, len(orderedIDs))
	for _, id := range orderedIDs {
		baseRow, inBase := baseByID[id]
		targetRow, inTarget := targetByID[id]
		var cmpRow RecordPlanBaselineCompareRow
		switch {
		case !inBase && inTarget:
			summary.AddedRowCount++
			cmpRow = RecordPlanBaselineCompareRow{
				ID:                     targetRow.ID,
				Kind:                   targetRow.Kind,
				ParentID:               targetRow.ParentID,
				RecordID:               targetRow.RecordID,
				NodeID:                 targetRow.NodeID,
				MilestoneID:            targetRow.MilestoneID,
				IsMilestone:            targetRow.IsMilestone,
				Title:                  targetRow.Title,
				Status:                 "added",
				TargetSchedule:         cloneSchedule(targetRow.Schedule),
				TargetDurationWorkdays: rowDuration(targetRow),
				TargetAssigneeIDs:      sortedStringsClone(targetRow.AssigneeIDs),
			}
		case inBase && !inTarget:
			summary.RemovedRowCount++
			cmpRow = RecordPlanBaselineCompareRow{
				ID:                   baseRow.ID,
				Kind:                 baseRow.Kind,
				ParentID:             baseRow.ParentID,
				RecordID:             baseRow.RecordID,
				NodeID:               baseRow.NodeID,
				MilestoneID:          baseRow.MilestoneID,
				IsMilestone:          baseRow.IsMilestone,
				Title:                baseRow.Title,
				Status:               "removed",
				BaseSchedule:         cloneSchedule(baseRow.Schedule),
				BaseDurationWorkdays: rowDuration(baseRow),
				BaseAssigneeIDs:      sortedStringsClone(baseRow.AssigneeIDs),
			}
		default:
			baseStart, baseDue, baseEst := baseRow.Schedule.columns()
			targetStart, targetDue, targetEst := targetRow.Schedule.columns()
			startVar := startDateDiff(baseStart, targetStart)
			dueVar := dueDateDiff(baseDue, targetDue)
			baseDur := rowDuration(baseRow)
			targetDur := rowDuration(targetRow)
			var durVar *int
			if baseDur != nil && targetDur != nil {
				d := *targetDur - *baseDur
				durVar = &d
			}
			var estDelta *int
			estimateChanged := false
			switch {
			case baseEst != nil && targetEst != nil:
				d := *targetEst - *baseEst
				estDelta = &d
				estimateChanged = d != 0
			case baseEst != nil && targetEst == nil:
				d := -*baseEst
				estDelta = &d
				estimateChanged = true
			case baseEst == nil && targetEst != nil:
				d := *targetEst
				estDelta = &d
				estimateChanged = true
			}
			baseAssignees := sortedStringsClone(baseRow.AssigneeIDs)
			targetAssignees := sortedStringsClone(targetRow.AssigneeIDs)
			assigneesChanged := !slices.Equal(baseAssignees, targetAssignees)
			datesChanged := baseStart != targetStart || baseDue != targetDue
			durationChanged := (baseDur == nil) != (targetDur == nil) || (durVar != nil && *durVar != 0)
			changed := datesChanged || durationChanged || estimateChanged || assigneesChanged || baseRow.IsMilestone != targetRow.IsMilestone
			status := "unchanged"
			if changed {
				status = "changed"
				summary.ChangedRowCount++
				var primaryVar *int
				if dueVar != nil {
					primaryVar = dueVar
				} else if startVar != nil {
					primaryVar = startVar
				}
				if primaryVar != nil {
					if *primaryVar > 0 {
						summary.DelayedRowCount++
					} else if *primaryVar < 0 {
						summary.AheadRowCount++
					}
				}
			} else {
				summary.UnchangedRowCount++
			}
			cmpRow = RecordPlanBaselineCompareRow{
				ID:                       targetRow.ID,
				Kind:                     targetRow.Kind,
				ParentID:                 targetRow.ParentID,
				RecordID:                 targetRow.RecordID,
				NodeID:                   targetRow.NodeID,
				MilestoneID:              targetRow.MilestoneID,
				IsMilestone:              targetRow.IsMilestone,
				Title:                    targetRow.Title,
				Status:                   status,
				BaseSchedule:             cloneSchedule(baseRow.Schedule),
				TargetSchedule:           cloneSchedule(targetRow.Schedule),
				BaseDurationWorkdays:     baseDur,
				TargetDurationWorkdays:   targetDur,
				StartVarianceWorkdays:    startVar,
				DueVarianceWorkdays:      dueVar,
				DurationVarianceWorkdays: durVar,
				EstimateMinutesDelta:     estDelta,
				AssigneesChanged:         assigneesChanged,
				BaseAssigneeIDs:          baseAssignees,
				TargetAssigneeIDs:        targetAssignees,
			}
		}

		if len(kindFilter) > 0 && !kindFilter[cmpRow.Kind] {
			continue
		}
		if input.ChangedOnly && cmpRow.Status == "unchanged" {
			continue
		}
		if input.MinVarianceWorkdays != nil {
			threshold := *input.MinVarianceWorkdays
			if !rowMeetsVarianceThreshold(cmpRow, threshold) {
				continue
			}
		}
		filtered = append(filtered, cmpRow)
	}
	return summary, filtered
}

func rowMeetsVarianceThreshold(row RecordPlanBaselineCompareRow, threshold int) bool {
	abs := func(v int) int {
		if v < 0 {
			return -v
		}
		return v
	}
	if row.StartVarianceWorkdays != nil && abs(*row.StartVarianceWorkdays) >= threshold {
		return true
	}
	if row.DueVarianceWorkdays != nil && abs(*row.DueVarianceWorkdays) >= threshold {
		return true
	}
	if row.DurationVarianceWorkdays != nil && abs(*row.DurationVarianceWorkdays) >= threshold {
		return true
	}
	return false
}

func cloneSchedule(s *Schedule) *Schedule {
	if s == nil {
		return nil
	}
	copySched := *s
	if s.EstimateMinutes != nil {
		m := *s.EstimateMinutes
		copySched.EstimateMinutes = &m
	}
	return &copySched
}

func sortedStringsClone(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	cloned := slices.Clone(values)
	slices.Sort(cloned)
	return cloned
}
