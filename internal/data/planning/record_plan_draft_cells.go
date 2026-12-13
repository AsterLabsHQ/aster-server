package planning

import (
	"cmp"
	"slices"

	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
)

type recordPlanDraftCell struct {
	Edit planningbiz.RecordPlanDraftEdit              `json:"edit"`
	Base planningbiz.RecordPlanDraftEdit              `json:"base"`
	Pin  *planningmodel.TaskTemplateOwnerNodeWorkflow `json:"pin,omitempty"`
}

func validNodeBaseDuration(days *int) bool {
	return days == nil || (*days >= 1 && *days <= 366)
}

func normalizePresetScheduleLink(linked *bool) *bool {
	if linked == nil || *linked {
		return nil
	}
	value := false
	return &value
}

func normalizeRecordPlanDraftEdits(changes []planningbiz.RecordPlanDraftEdit) ([]planningbiz.RecordPlanDraftEdit, error) {
	if len(changes) == 0 || len(changes) > maxRecordPlanScheduleRows {
		return nil, planningbiz.InvalidRecordPlanDraft()
	}
	edits := slices.Clone(changes)
	slices.SortFunc(edits, func(a, b planningbiz.RecordPlanDraftEdit) int { return cmp.Compare(a.RowID, b.RowID) })
	for index := range edits {
		edit := &edits[index]
		if _, valid := planningmodel.ParseActivityEndpoint(edit.RowID); !valid || index > 0 && edits[index-1].RowID == edit.RowID ||
			(edit.Empty() && len(edit.Revert) == 0) || len(edit.Revert) > 6 {
			return nil, planningbiz.InvalidRecordPlanDraft()
		}
		var schedule planningbiz.Schedule
		if edit.Dates != nil {
			schedule.StartDate, schedule.DueDate = edit.Dates.StartDate, edit.Dates.DueDate
		}
		if edit.Estimate != nil {
			schedule.EstimateMinutes = edit.Estimate.Minutes
		}
		if _, err := normalizeSchedule(&schedule); err != nil {
			return nil, err
		}
		if edit.PlannedDuration != nil && !validNodeBaseDuration(edit.PlannedDuration.Workdays) {
			return nil, planningbiz.InvalidRecordPlanDraft()
		}
		if edit.Assignees != nil {
			members, err := normalizeRecordPlanDraftAssignees(*edit.Assignees)
			if err != nil {
				return nil, err
			}
			members = append([]string{}, members...)
			edit.Assignees = &members
		}
		if edit.Dependencies != nil {
			dependencies := append([]planningbiz.PlanActivityDependency{}, (*edit.Dependencies)...)
			if len(dependencies) > 100 {
				return nil, planningbiz.InvalidRecordPlanDraft()
			}
			slices.SortFunc(dependencies, func(a, b planningbiz.PlanActivityDependency) int {
				return cmp.Compare(a.PredecessorID, b.PredecessorID)
			})
			for index, edge := range dependencies {
				if _, valid := planningmodel.ParseActivityEndpoint(edge.PredecessorID); !valid || edge.PredecessorID == edit.RowID ||
					(edge.Kind != planningmodel.TaskDependencyFinishToStart && edge.Kind != planningmodel.TaskDependencyFinishToFinish) ||
					(index > 0 && dependencies[index-1].PredecessorID == edge.PredecessorID) {
					return nil, planningbiz.InvalidRecordPlanDraft()
				}
				dependencies[index].ScheduleLinked = normalizePresetScheduleLink(edge.ScheduleLinked)
			}
			edit.Dependencies = &dependencies
		}
		if edit.Deliverables != nil {
			value, err := normalizeRecordPlanDraftDeliverables(edit.Deliverables)
			if err != nil {
				return nil, err
			}
			edit.Deliverables = value
		}
		for cursor, field := range edit.Revert {
			if slices.Contains(edit.Revert[:cursor], field) || !edit.CanRevert(field) {
				return nil, planningbiz.InvalidRecordPlanDraft()
			}
		}
	}
	return edits, nil
}

func mergeRecordPlanDraftCells(prior []recordPlanDraftCell, edits []planningbiz.RecordPlanDraftEdit, rows map[string]planningbiz.RecordPlanRow,
	pin *planningmodel.TaskTemplateOwnerNodeWorkflow, details map[string]planningbiz.RecordPlanDraftEdit) ([]recordPlanDraftCell, bool) {
	byRow := indexBy(prior, func(cell recordPlanDraftCell) string { return cell.Edit.RowID })
	changed := false
	for _, edit := range edits {
		cell, found := byRow[edit.RowID]
		row := rows[edit.RowID]
		if !found {
			cell.Edit.RowID = edit.RowID
			if row.Kind == "node" {
				cell.Pin = pin
			}
		}
		before := cell
		start, due, estimate := row.Schedule.Columns()
		liveDates := planningbiz.RecordPlanDraftDates{StartDate: start, DueDate: due}
		if slices.Contains(edit.Revert, planningbiz.PlanDraftDates) || (edit.Dates != nil && *edit.Dates == liveDates) {
			cell.Base.Dates, cell.Edit.Dates = nil, nil
		} else if edit.Dates != nil {
			if cell.Base.Dates == nil {
				cell.Base.Dates = &liveDates
			}
			cell.Edit.Dates = edit.Dates
		}
		if slices.Contains(edit.Revert, planningbiz.PlanDraftEstimate) || (edit.Estimate != nil && equalRecordPlanDuration(edit.Estimate.Minutes, estimate)) {
			cell.Base.Estimate, cell.Edit.Estimate = nil, nil
		} else if edit.Estimate != nil {
			if cell.Base.Estimate == nil {
				cell.Base.Estimate = &planningbiz.RecordPlanDraftEstimate{Minutes: estimate}
			}
			cell.Edit.Estimate = edit.Estimate
		}
		if slices.Contains(edit.Revert, planningbiz.PlanDraftDuration) || (edit.PlannedDuration != nil && equalRecordPlanDuration(edit.PlannedDuration.Workdays, row.PlannedDurationWorkdays)) {
			cell.Base.PlannedDuration, cell.Edit.PlannedDuration = nil, nil
		} else if edit.PlannedDuration != nil {
			if cell.Base.PlannedDuration == nil {
				cell.Base.PlannedDuration = &planningbiz.RecordPlanPlannedDuration{Workdays: row.PlannedDurationWorkdays}
			}
			cell.Edit.PlannedDuration = edit.PlannedDuration
		}
		current := details[edit.RowID]
		mergeRecordPlanDraftWholeCell(&cell.Edit.Assignees, &cell.Base.Assignees, edit.Assignees, current.Assignees,
			slices.Contains(edit.Revert, planningbiz.PlanDraftAssignees), sameRecordPlanDraftAssignees)
		mergeRecordPlanDraftWholeCell(&cell.Edit.Dependencies, &cell.Base.Dependencies, edit.Dependencies, current.Dependencies,
			slices.Contains(edit.Revert, planningbiz.PlanDraftDependencies), sameRecordPlanDraftDependencies)
		if slices.Contains(edit.Revert, planningbiz.PlanDraftDeliverables) {
			cell.Edit.Deliverables, cell.Base.Deliverables = nil, nil
		} else if edit.Deliverables != nil {
			cell.Edit.Deliverables, cell.Base.Deliverables = mergeRecordPlanDraftDeliverables(cell.Edit.Deliverables, cell.Base.Deliverables,
				edit.Deliverables, current.Deliverables)
		}
		applyRecordPlanDraftRebasedBase(&cell, edit.RebasedBase)
		if cell.Edit.Empty() {
			delete(byRow, edit.RowID)
			changed = changed || found
			continue
		}
		byRow[edit.RowID] = cell
		changed = changed || !sameRecordPlanDraftEdit(before.Edit, cell.Edit) || !sameRecordPlanDraftEdit(before.Base, cell.Base)
	}
	merged := make([]recordPlanDraftCell, 0, len(byRow))
	for _, cell := range byRow {
		merged = append(merged, cell)
	}
	slices.SortFunc(merged, func(a, b recordPlanDraftCell) int { return cmp.Compare(a.Edit.RowID, b.Edit.RowID) })
	return merged, changed
}

func applyRecordPlanDraftRebasedBase(cell *recordPlanDraftCell, base *planningbiz.RecordPlanDraftRebasedBase) {
	if base == nil {
		return
	}
	if cell.Edit.Dependencies != nil && base.Dependencies != nil {
		cell.Base.Dependencies = base.Dependencies
	}
	if cell.Edit.Deliverables == nil || cell.Base.Deliverables == nil || len(base.Links) == 0 {
		return
	}
	for i, link := range cell.Base.Deliverables.Links {
		if rebased, ok := base.Links[link.ProjectPlanDeliverableRelation]; ok {
			cell.Base.Deliverables.Links[i] = rebased
		}
	}
}

func mergeRecordPlanDraftWholeCell[T any](staged, base **T, edit, live *T, revert bool, equal func(*T, *T) bool) {
	if revert || edit != nil && equal(edit, live) {
		*staged, *base = nil, nil
	} else if edit != nil {
		if *base == nil {
			*base = live
		}
		*staged = edit
	}
}

func sameRecordPlanDraftAssignees(a, b *[]string) bool {
	return a == nil && b == nil || a != nil && b != nil && slices.Equal(*a, *b)
}

func sameRecordPlanDraftDependencies(a, b *[]planningbiz.PlanActivityDependency) bool {
	return a == nil && b == nil || a != nil && b != nil && slices.EqualFunc(*a, *b, func(left, right planningbiz.PlanActivityDependency) bool {
		return left.PredecessorID == right.PredecessorID && left.Kind == right.Kind && scheduleLinkEnabled(left.ScheduleLinked) == scheduleLinkEnabled(right.ScheduleLinked)
	})
}

func sameRecordPlanDraftEdit(a, b planningbiz.RecordPlanDraftEdit) bool {
	return (a.Dates == nil && b.Dates == nil || a.Dates != nil && b.Dates != nil && *a.Dates == *b.Dates) &&
		(a.Estimate == nil && b.Estimate == nil || a.Estimate != nil && b.Estimate != nil && equalRecordPlanDuration(a.Estimate.Minutes, b.Estimate.Minutes)) &&
		(a.PlannedDuration == nil && b.PlannedDuration == nil || a.PlannedDuration != nil && b.PlannedDuration != nil && equalRecordPlanDuration(a.PlannedDuration.Workdays, b.PlannedDuration.Workdays)) &&
		sameRecordPlanDraftAssignees(a.Assignees, b.Assignees) && sameRecordPlanDraftDependencies(a.Dependencies, b.Dependencies) &&
		sameRecordPlanDraftDeliverables(a.Deliverables, b.Deliverables)
}

func requireLiveRecordPlanDraftBases(cells []recordPlanDraftCell, rows map[string]planningbiz.RecordPlanRow, details map[string]planningbiz.RecordPlanDraftEdit) error {
	for _, cell := range cells {
		row := rows[cell.Edit.RowID]
		start, due, estimate := row.Schedule.Columns()
		current := details[cell.Edit.RowID]
		if base := cell.Base; (base.Dates != nil && *base.Dates != (planningbiz.RecordPlanDraftDates{StartDate: start, DueDate: due})) ||
			(base.Estimate != nil && !equalRecordPlanDuration(base.Estimate.Minutes, estimate)) ||
			(base.PlannedDuration != nil && !equalRecordPlanDuration(base.PlannedDuration.Workdays, row.PlannedDurationWorkdays)) ||
			(base.Assignees != nil && !sameRecordPlanDraftAssignees(base.Assignees, current.Assignees)) ||
			(base.Dependencies != nil && !sameRecordPlanDraftDependencies(base.Dependencies, current.Dependencies)) ||
			(base.Deliverables != nil && !sameRecordPlanDraftDeliverables(base.Deliverables, current.Deliverables)) {
			return conflict("stale_record_plan_draft_cell", "草稿中的活动已在线上发生同项修改，请移除冲突项后重新编辑")
		}
	}
	return nil
}
