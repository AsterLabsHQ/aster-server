package store

import (
	"cmp"
	"slices"
)

type RecordPlanDraftDates struct {
	StartDate string `json:"startDate,omitempty"`
	DueDate   string `json:"dueDate,omitempty"`
}

type RecordPlanDraftEstimate struct {
	Minutes *int `json:"minutes,omitempty"`
}

type RecordPlanDraftEdit struct {
	RowID           string                       `json:"rowId"`
	Dates           *RecordPlanDraftDates        `json:"dates,omitempty"`
	Estimate        *RecordPlanDraftEstimate     `json:"estimate,omitempty"`
	PlannedDuration *RecordPlanPlannedDuration   `json:"plannedDuration,omitempty"`
	Assignees       *[]string                    `json:"assignees,omitempty"`
	Dependencies    *[]PlanActivityDependency    `json:"dependencies,omitempty"`
	Deliverables    *RecordPlanDraftDeliverables `json:"deliverables,omitempty"`
	Revert          []string                     `json:"revert,omitempty"`

	// A scoped revert resets the base only for the portion it can edit.
	rebasedBase *recordPlanDraftRebasedBase
}

type recordPlanDraftRebasedBase struct {
	dependencies *[]PlanActivityDependency
	links        map[ProjectPlanDeliverableRelation]RecordPlanDraftDeliverableLink
}

const (
	planDraftDates        = "dates"
	planDraftEstimate     = "estimate"
	planDraftDuration     = "plannedDuration"
	planDraftAssignees    = "assignees"
	planDraftDependencies = "dependencies"
	planDraftDeliverables = "deliverables"
)

type recordPlanDraftCell struct {
	Edit RecordPlanDraftEdit            `json:"edit"`
	Base RecordPlanDraftEdit            `json:"base"`
	Pin  *taskTemplateOwnerNodeWorkflow `json:"pin,omitempty"`
}

func (edit RecordPlanDraftEdit) empty() bool { return !edit.hasSchedule() && !edit.hasDetails() }

func (edit RecordPlanDraftEdit) hasSchedule() bool {
	return edit.Dates != nil || edit.Estimate != nil || edit.PlannedDuration != nil
}

func (edit RecordPlanDraftEdit) hasDetails() bool {
	return edit.Assignees != nil || edit.Dependencies != nil || edit.Deliverables != nil
}

func normalizeRecordPlanDraftEdits(changes []RecordPlanDraftEdit) ([]RecordPlanDraftEdit, error) {
	if len(changes) == 0 || len(changes) > maxRecordPlanScheduleRows {
		return nil, invalidRecordPlanDraft()
	}
	edits := slices.Clone(changes)
	slices.SortFunc(edits, func(a, b RecordPlanDraftEdit) int { return cmp.Compare(a.RowID, b.RowID) })
	for index := range edits {
		edit := &edits[index]
		if _, valid := parsePlanActivityEndpoint(edit.RowID); !valid || index > 0 && edits[index-1].RowID == edit.RowID ||
			(edit.empty() && len(edit.Revert) == 0) || len(edit.Revert) > 6 {
			return nil, invalidRecordPlanDraft()
		}
		var schedule Schedule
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
			return nil, invalidRecordPlanDraft()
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
			dependencies := append([]PlanActivityDependency{}, (*edit.Dependencies)...)
			if len(dependencies) > 100 {
				return nil, invalidRecordPlanDraft()
			}
			slices.SortFunc(dependencies, func(a, b PlanActivityDependency) int { return cmp.Compare(a.PredecessorID, b.PredecessorID) })
			for index, edge := range dependencies {
				if _, valid := parsePlanActivityEndpoint(edge.PredecessorID); !valid || edge.PredecessorID == edit.RowID ||
					(edge.Kind != taskDependencyFinishToStart && edge.Kind != taskDependencyFinishToFinish) ||
					(index > 0 && dependencies[index-1].PredecessorID == edge.PredecessorID) {
					return nil, invalidRecordPlanDraft()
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
			if slices.Contains(edit.Revert[:cursor], field) || !edit.canRevert(field) {
				return nil, invalidRecordPlanDraft()
			}
		}
	}
	return edits, nil
}

func (edit RecordPlanDraftEdit) canRevert(field string) bool {
	switch field {
	case planDraftDates:
		return edit.Dates == nil
	case planDraftEstimate:
		return edit.Estimate == nil
	case planDraftDuration:
		return edit.PlannedDuration == nil
	case planDraftAssignees:
		return edit.Assignees == nil
	case planDraftDependencies:
		return edit.Dependencies == nil
	case planDraftDeliverables:
		return edit.Deliverables == nil
	default:
		return false
	}
}

// Keep the first live value of each staged field so edits by another writer to
// unrelated fields can be merged while edits to the same field require review.
func mergeRecordPlanDraftCells(prior []recordPlanDraftCell, edits []RecordPlanDraftEdit, rows map[string]RecordPlanRow,
	pin *taskTemplateOwnerNodeWorkflow, details map[string]RecordPlanDraftEdit) ([]recordPlanDraftCell, bool) {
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
		start, due, estimate := row.Schedule.columns()
		liveDates := RecordPlanDraftDates{StartDate: start, DueDate: due}
		if slices.Contains(edit.Revert, planDraftDates) || (edit.Dates != nil && *edit.Dates == liveDates) {
			cell.Base.Dates, cell.Edit.Dates = nil, nil
		} else if edit.Dates != nil {
			if cell.Base.Dates == nil {
				cell.Base.Dates = &liveDates
			}
			cell.Edit.Dates = edit.Dates
		}
		if slices.Contains(edit.Revert, planDraftEstimate) || (edit.Estimate != nil && equalRecordPlanDuration(edit.Estimate.Minutes, estimate)) {
			cell.Base.Estimate, cell.Edit.Estimate = nil, nil
		} else if edit.Estimate != nil {
			if cell.Base.Estimate == nil {
				cell.Base.Estimate = &RecordPlanDraftEstimate{Minutes: estimate}
			}
			cell.Edit.Estimate = edit.Estimate
		}
		if slices.Contains(edit.Revert, planDraftDuration) || (edit.PlannedDuration != nil && equalRecordPlanDuration(edit.PlannedDuration.Workdays, row.PlannedDurationWorkdays)) {
			cell.Base.PlannedDuration, cell.Edit.PlannedDuration = nil, nil
		} else if edit.PlannedDuration != nil {
			if cell.Base.PlannedDuration == nil {
				cell.Base.PlannedDuration = &RecordPlanPlannedDuration{Workdays: row.PlannedDurationWorkdays}
			}
			cell.Edit.PlannedDuration = edit.PlannedDuration
		}
		current := details[edit.RowID]
		mergeRecordPlanDraftWholeCell(&cell.Edit.Assignees, &cell.Base.Assignees, edit.Assignees, current.Assignees,
			slices.Contains(edit.Revert, planDraftAssignees), sameRecordPlanDraftAssignees)
		mergeRecordPlanDraftWholeCell(&cell.Edit.Dependencies, &cell.Base.Dependencies, edit.Dependencies, current.Dependencies,
			slices.Contains(edit.Revert, planDraftDependencies), sameRecordPlanDraftDependencies)
		if slices.Contains(edit.Revert, planDraftDeliverables) {
			cell.Edit.Deliverables, cell.Base.Deliverables = nil, nil
		} else if edit.Deliverables != nil {
			cell.Edit.Deliverables, cell.Base.Deliverables = mergeRecordPlanDraftDeliverables(cell.Edit.Deliverables, cell.Base.Deliverables,
				edit.Deliverables, current.Deliverables)
		}
		applyRecordPlanDraftRebasedBase(&cell, edit.rebasedBase)
		if cell.Edit.empty() {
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

func applyRecordPlanDraftRebasedBase(cell *recordPlanDraftCell, base *recordPlanDraftRebasedBase) {
	if base == nil {
		return
	}
	if cell.Edit.Dependencies != nil && base.dependencies != nil {
		cell.Base.Dependencies = base.dependencies
	}
	if cell.Edit.Deliverables == nil || cell.Base.Deliverables == nil || len(base.links) == 0 {
		return
	}
	for i, link := range cell.Base.Deliverables.Links {
		if rebased, ok := base.links[link.ProjectPlanDeliverableRelation]; ok {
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

func sameRecordPlanDraftDependencies(a, b *[]PlanActivityDependency) bool {
	return a == nil && b == nil || a != nil && b != nil && slices.EqualFunc(*a, *b, func(left, right PlanActivityDependency) bool {
		return left.PredecessorID == right.PredecessorID && left.Kind == right.Kind && scheduleLinkEnabled(left.ScheduleLinked) == scheduleLinkEnabled(right.ScheduleLinked)
	})
}

func sameRecordPlanDraftEdit(a, b RecordPlanDraftEdit) bool {
	return (a.Dates == nil && b.Dates == nil || a.Dates != nil && b.Dates != nil && *a.Dates == *b.Dates) &&
		(a.Estimate == nil && b.Estimate == nil || a.Estimate != nil && b.Estimate != nil && equalRecordPlanDuration(a.Estimate.Minutes, b.Estimate.Minutes)) &&
		(a.PlannedDuration == nil && b.PlannedDuration == nil || a.PlannedDuration != nil && b.PlannedDuration != nil && equalRecordPlanDuration(a.PlannedDuration.Workdays, b.PlannedDuration.Workdays)) &&
		sameRecordPlanDraftAssignees(a.Assignees, b.Assignees) && sameRecordPlanDraftDependencies(a.Dependencies, b.Dependencies) &&
		sameRecordPlanDraftDeliverables(a.Deliverables, b.Deliverables)
}

func requireLiveRecordPlanDraftBases(cells []recordPlanDraftCell, rows map[string]RecordPlanRow, details map[string]RecordPlanDraftEdit) error {
	for _, cell := range cells {
		row := rows[cell.Edit.RowID]
		start, due, estimate := row.Schedule.columns()
		current := details[cell.Edit.RowID]
		if base := cell.Base; (base.Dates != nil && *base.Dates != (RecordPlanDraftDates{StartDate: start, DueDate: due})) ||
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
