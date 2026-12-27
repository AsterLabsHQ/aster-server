package planning

import (
	"context"
	"database/sql"
	"slices"
	"time"

	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
)

func normalizeCompareRecordPlanBaselinesInput(input planningbiz.CompareRecordPlanBaselinesInput) (planningbiz.CompareRecordPlanBaselinesInput, error) {
	if !validWorkItemID(input.BaselineID) {
		return planningbiz.CompareRecordPlanBaselinesInput{}, planningbiz.Invalid("invalid_plan_baseline_compare", "请提供有效的基线标识")
	}
	if input.TargetBaselineID != "" && !validWorkItemID(input.TargetBaselineID) {
		return planningbiz.CompareRecordPlanBaselinesInput{}, planningbiz.Invalid("invalid_plan_baseline_compare", "请提供有效的对比目标基线标识")
	}
	if input.MinVarianceWorkdays != nil && *input.MinVarianceWorkdays < 0 {
		return planningbiz.CompareRecordPlanBaselinesInput{}, planningbiz.Invalid("invalid_plan_baseline_compare", "偏差阈值不能为负数")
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
				return planningbiz.CompareRecordPlanBaselinesInput{}, planningbiz.Invalid("invalid_plan_baseline_compare", "行类型筛选仅支持 work_item、node、task、milestone")
			}
		}
		input.RowKinds = kinds
	}
	return input, nil
}

// CompareRecordPlanBaselines compares a saved baseline against either another baseline or the live plan.
func (s *Service) CompareRecordPlanBaselines(ctx context.Context, actor planningbiz.Actor, projectID, recordID string, input planningbiz.CompareRecordPlanBaselinesInput) (planningbiz.RecordPlanBaselineCompareResult, error) {
	if !validWorkItemID(recordID) {
		return planningbiz.RecordPlanBaselineCompareResult{}, invisibleRecord()
	}
	input, err := normalizeCompareRecordPlanBaselinesInput(input)
	if err != nil {
		return planningbiz.RecordPlanBaselineCompareResult{}, err
	}
	var result planningbiz.RecordPlanBaselineCompareResult
	err = s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		access, _, err := s.authorizeRecordResourceRead(ctx, tx, actor, projectID, "record_plan.read")
		if err != nil {
			return err
		}
		activeOnly := actor.IsApplication()
		if err := access.requireRecordVisibility(ctx, recordID, activeOnly); err != nil {
			return err
		}
		root, err := lookupRecord(ctx, tx, actor.TenantID(), projectID, recordID, !activeOnly)
		if err != nil {
			return err
		}
		baseBaseline, err := loadAndProjectRecordPlanBaseline(ctx, access, root, input.BaselineID)
		if err != nil {
			return err
		}
		calendar, err := loadTenantWorkCalendarTx(ctx, tx, actor.TenantID())
		if err != nil {
			return err
		}
		eval := newWorkCalendarEvaluator(calendar)

		partial := baseBaseline.Partial || !access.admin || access.actor.IsApplication()
		var targetSummary *planningbiz.RecordPlanBaselineSummary
		var targetRows []RecordPlanBaselineRow

		if input.TargetBaselineID != "" {
			targetBaseline, err := loadAndProjectRecordPlanBaseline(ctx, access, root, input.TargetBaselineID)
			if err != nil {
				return err
			}
			if targetBaseline.Partial {
				partial = true
			}
			copySummary := targetBaseline.RecordPlanBaselineSummary
			targetSummary = &copySummary
			targetRows = targetBaseline.Rows
		} else {
			settings, err := loadRecordPlanSettings(ctx, tx, actor.TenantID(), projectID, recordID)
			if err != nil {
				return err
			}
			records, truncated, err := selectRecordPlanRows(ctx, access, recordID)
			if err != nil {
				return err
			}
			if truncated {
				partial = true
			}
			extras, _, err := projectRecordPlanActivities(ctx, access, root, settings)
			if err != nil {
				return err
			}
			liveRows := orderRecordPlanRows(recordID, records, extras)
			if err := projectRecordPlanPlannedDurations(ctx, tx, actor.TenantID(), projectID, liveRows); err != nil {
				return err
			}
			targetRows = livePlanRowsToBaselineRows(ctx, eval, liveRows)
		}

		summary, comparedRows := computeRecordPlanBaselineComparison(eval, baseBaseline.Rows, targetRows, input)
		result = planningbiz.RecordPlanBaselineCompareResult{
			BaseBaseline:   baseBaseline.RecordPlanBaselineSummary,
			TargetBaseline: targetSummary,
			Summary:        summary,
			Rows:           comparedRows,
			Partial:        partial,
		}
		return nil
	})
	return result, err
}

func livePlanRowsToBaselineRows(ctx context.Context, eval workCalendarEvaluator, rows []planningbiz.RecordPlanRow) []RecordPlanBaselineRow {
	result := make([]RecordPlanBaselineRow, 0, len(rows))
	for _, row := range rows {
		sched := planningmodel.CloneSchedule(row.Schedule)
		var duration *int
		if row.PlannedDurationWorkdays != nil {
			d := *row.PlannedDurationWorkdays
			duration = &d
		} else if sched != nil && sched.StartDate != "" && sched.DueDate != "" && !row.IsMilestone && row.Kind != "milestone" &&
			planningbiz.ValidScheduleDate(sched.StartDate) && planningbiz.ValidScheduleDate(sched.DueDate) && sched.StartDate <= sched.DueDate {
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

func scheduleColumns(s *planningbiz.Schedule) (start, due string, estimate *int) {
	if s == nil {
		return "", "", nil
	}
	return s.StartDate, s.DueDate, s.EstimateMinutes
}

func computeRecordPlanBaselineComparison(
	eval workCalendarEvaluator,
	baseRows []RecordPlanBaselineRow,
	targetRows []RecordPlanBaselineRow,
	input planningbiz.CompareRecordPlanBaselinesInput,
) (RecordPlanBaselineCompareSummary, []RecordPlanBaselineCompareRow) {
	var minDay, maxDay int64
	hasDate := false
	trackDateStr := func(text string) {
		if text == "" || !planningbiz.ValidScheduleDate(text) {
			return
		}
		parsed, _ := time.Parse(time.DateOnly, text)
		num := planningbiz.WorkCalendarDayNumber(parsed)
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
			if row.Schedule.DueDate != "" && planningbiz.ValidScheduleDate(row.Schedule.DueDate) && row.Schedule.DueDate > baseProjectEnd {
				baseProjectEnd = row.Schedule.DueDate
			}
		}
	}
	for _, row := range targetRows {
		if row.Schedule != nil {
			trackDateStr(row.Schedule.StartDate)
			trackDateStr(row.Schedule.DueDate)
			if row.Schedule.DueDate != "" && planningbiz.ValidScheduleDate(row.Schedule.DueDate) && row.Schedule.DueDate > targetProjectEnd {
				targetProjectEnd = row.Schedule.DueDate
			}
		}
	}

	var workIndex workdayCalendarIndex
	if hasDate {
		workIndex = buildWorkdayCalendarIndex(eval, minDay, maxDay)
	}
	startDateDiff := func(baseStr, targetStr string) *int {
		if baseStr == "" || targetStr == "" || !planningbiz.ValidScheduleDate(baseStr) || !planningbiz.ValidScheduleDate(targetStr) {
			return nil
		}
		b, _ := time.Parse(time.DateOnly, baseStr)
		t, _ := time.Parse(time.DateOnly, targetStr)
		delta := workIndex.next(t) - workIndex.next(b)
		return &delta
	}
	dueDateDiff := func(baseStr, targetStr string) *int {
		if baseStr == "" || targetStr == "" || !planningbiz.ValidScheduleDate(baseStr) || !planningbiz.ValidScheduleDate(targetStr) {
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
			planningbiz.ValidScheduleDate(row.Schedule.StartDate) && planningbiz.ValidScheduleDate(row.Schedule.DueDate) &&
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
				TargetSchedule:         planningmodel.CloneSchedule(targetRow.Schedule),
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
				BaseSchedule:         planningmodel.CloneSchedule(baseRow.Schedule),
				BaseDurationWorkdays: rowDuration(baseRow),
				BaseAssigneeIDs:      sortedStringsClone(baseRow.AssigneeIDs),
			}
		default:
			baseStart, baseDue, baseEst := scheduleColumns(baseRow.Schedule)
			targetStart, targetDue, targetEst := scheduleColumns(targetRow.Schedule)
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
				BaseSchedule:             planningmodel.CloneSchedule(baseRow.Schedule),
				TargetSchedule:           planningmodel.CloneSchedule(targetRow.Schedule),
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

func sortedStringsClone(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	cloned := slices.Clone(values)
	slices.Sort(cloned)
	return cloned
}
