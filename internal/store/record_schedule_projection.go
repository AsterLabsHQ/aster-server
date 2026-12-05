package store

import (
	"context"
	"slices"
	"strings"
)

func populateRecordScheduleView(ctx context.Context, access recordAccess, holidays RegionalHolidayReader, settings ProjectViewScheduleSettings,
	input RecordScheduleQuery, page *RecordSchedulePage,
) error {
	if len(page.Rows) == 0 {
		return nil
	}
	ids := make([]string, 0, len(page.Rows))
	items := make(map[string]RecordQueryItem, len(page.Rows))
	for _, row := range page.Rows {
		if _, exists := items[row.Record.ID]; !exists {
			ids = append(ids, row.Record.ID)
			items[row.Record.ID] = row.Record
		}
	}
	seeds, err := loadRecordScheduleSeeds(ctx, access, ids)
	if err != nil {
		return err
	}
	var taskIDs []string
	for _, id := range ids {
		if seeds[id].isTask {
			taskIDs = append(taskIDs, id)
		}
	}
	taskRoots, err := loadRecordScheduleTaskRoots(ctx, access, taskIDs)
	if err != nil {
		return err
	}
	var additional []string
	requested := make(map[string]bool, len(taskRoots))
	for _, id := range taskIDs {
		root := taskRoots[id].root
		if _, loaded := seeds[root]; root != "" && !loaded && !requested[root] {
			additional = append(additional, root)
			requested[root] = true
		}
	}
	if len(additional) != 0 {
		otherSeeds, err := loadRecordScheduleSeeds(ctx, access, additional)
		if err != nil {
			return err
		}
		for id, seed := range otherSeeds {
			seeds[id] = seed
		}
	}
	relevant := append(slices.Clone(ids), additional...)
	plans, err := loadRecordSchedulePlans(ctx, access, seeds, relevant)
	if err != nil {
		return err
	}
	local, criticalEdges, err := recordScheduleLocalDependencies(ctx, access, plans, relevant)
	if err != nil {
		return err
	}
	peers, err := loadRecordSchedulePeers(ctx, access, plans, relevant, settings.ShowDependencies)
	if err != nil {
		return err
	}
	criticalRoots := make(map[string]bool, len(ids))
	for _, id := range ids {
		if root := taskRoots[id].root; root != "" && root != id {
			criticalRoots[root] = true
			if slices.ContainsFunc(plans[id].rows, func(row RecordPlanRow) bool { return row.Kind == "node" }) {
				criticalRoots[id] = true
			}
		} else {
			criticalRoots[id] = true
		}
	}
	if err := attachRecordScheduleCriticalPaths(ctx, access, holidays, plans, relevant, criticalRoots, local, criticalEdges, peers, page); err != nil {
		return err
	}
	activityByRoot := make(map[string]map[string]RecordPlanRow, len(plans))
	for root, plan := range plans {
		activityByRoot[root] = indexBy(plan.rows, func(row RecordPlanRow) string { return row.ID })
	}
	budget := maxRecordTreeRows - len(page.Rows)
	seen := make(map[string]bool)
	for _, id := range ids {
		seed := seeds[id]
		if seed.date.StartDate != "" {
			bar := RecordScheduleBar{Kind: "work_item", ProjectID: access.projectID, RecordID: id,
				Title: seed.record.Title, Status: seed.record.Status, DateRangeFieldID: seed.dateFieldID,
				StartDate: seed.date.StartDate, EndDate: seed.date.EndDate, Scheduled: true,
				WorkItemRevision: items[id].WorkItemRevision}
			if bar.overlaps(input) {
				page.Bars = append(page.Bars, bar)
			}
		}
		for _, row := range plans[id].rows {
			root := id
			bar := scheduleBarFromActivity(access.projectID, root, row)
			switch row.Kind {
			case "node":
				bar.ScheduleRequired = recordScheduleNodeRequired(seed.flow, row.NodeID)
				if !recordScheduleNodeMatches(bar, row.Schedule != nil, settings.NodeFilter) {
					continue
				}
			case "task":
				if !settings.ShowTasks || row.Schedule == nil {
					continue
				}
				// End at the highest readable ancestor, regardless of whether
				// that record has an unreadable owner. Writes still resolve the
				// canonical scope through the schedule-scope command.
				if owner := taskRoots[id]; seed.isTask && owner.root != "" {
					root = owner.root
					if row.RecordID == id {
						bar.ParentID = owner.parent
					}
				}
				bar.PlanRootID = root
				bar.CriticalPath = activityByRoot[root][row.ID].CriticalPath
			default:
				continue
			}
			if bar.Scheduled && !bar.overlaps(input) || seen[bar.ActivityID] {
				continue
			}
			if budget == 0 {
				page.Truncated = true
				continue
			}
			seen[bar.ActivityID] = true
			bar.WorkItemRevision = items[bar.RecordID].WorkItemRevision
			page.Bars = append(page.Bars, bar)
			budget--
		}
	}
	if settings.ShowDependencies {
		projectRecordScheduleDependencies(input, settings, budget, local, peers, page)
	}
	return nil
}

func recordScheduleNodeRequired(flow recordFlowSnapshot, nodeID string) bool {
	if flow.NodeFlow == nil {
		return false
	}
	for _, node := range flow.NodeFlow.Nodes {
		if node.ID == nodeID {
			return node.ScheduleRequired
		}
	}
	return false
}

func recordScheduleNodeMatches(bar RecordScheduleBar, configured bool, filter *ProjectViewScheduleNodeFilter) bool {
	if filter == nil {
		return configured
	}
	if filter.ScheduleRequired != nil && bar.ScheduleRequired != *filter.ScheduleRequired ||
		filter.Name != "" && !strings.Contains(strings.ToLower(bar.Title), strings.ToLower(filter.Name)) ||
		len(filter.Statuses) != 0 && !slices.Contains(filter.Statuses, bar.Status) ||
		len(filter.AssigneeIDs) != 0 && !slices.ContainsFunc(bar.AssigneeIDs, func(id string) bool { return slices.Contains(filter.AssigneeIDs, id) }) {
		return false
	}
	if filter.Scheduled != nil {
		return bar.Scheduled == *filter.Scheduled
	}
	return configured
}
