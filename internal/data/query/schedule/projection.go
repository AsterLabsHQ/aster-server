package schedule

import (
	"context"
	"slices"
	"strings"

	schedulequery "github.com/AsterLabsHQ/aster-server/internal/biz/query/schedule"
	viewsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/views"
)

func populateScheduleView(
	ctx context.Context,
	access readAccess,
	settings viewsquery.ProjectViewScheduleSettings,
	input schedulequery.Query,
	page *schedulequery.Page,
) error {
	if len(page.Rows) == 0 {
		return nil
	}
	ids := make([]string, 0, len(page.Rows))
	items := make(map[string]viewsquery.WorkItemQuerySnapshot, len(page.Rows))
	for _, row := range page.Rows {
		if _, exists := items[row.Record.ID]; !exists {
			ids = append(ids, row.Record.ID)
			items[row.Record.ID] = row.Record
		}
	}
	seeds, err := loadScheduleSeeds(ctx, access, ids)
	if err != nil {
		return err
	}
	var taskIDs []string
	for _, id := range ids {
		if seeds[id].isTask {
			taskIDs = append(taskIDs, id)
		}
	}
	taskRoots, err := loadScheduleTaskRoots(ctx, access, taskIDs)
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
		otherSeeds, err := loadScheduleSeeds(ctx, access, additional)
		if err != nil {
			return err
		}
		for id, seed := range otherSeeds {
			seeds[id] = seed
		}
	}
	relevant := append(slices.Clone(ids), additional...)
	plans, err := loadSchedulePlans(ctx, access, seeds, relevant)
	if err != nil {
		return err
	}
	local, criticalEdges, err := localDependencies(ctx, access, plans, relevant)
	if err != nil {
		return err
	}
	peers, err := loadSchedulePeers(ctx, access, plans, relevant, settings.ShowDependencies)
	if err != nil {
		return err
	}
	criticalRoots := make(map[string]bool, len(ids))
	for _, id := range ids {
		if root := taskRoots[id].root; root != "" && root != id {
			criticalRoots[root] = true
			if slices.ContainsFunc(plans[id].rows, func(row planRow) bool { return row.Kind == "node" }) {
				criticalRoots[id] = true
			}
		} else {
			criticalRoots[id] = true
		}
	}
	calendar, err := attachCriticalPaths(ctx, access, plans, relevant, criticalRoots, local, criticalEdges, peers, page)
	if err != nil {
		return err
	}
	activityByRoot := make(map[string]map[string]planRow, len(plans))
	for root, plan := range plans {
		activityByRoot[root] = indexBy(plan.rows, func(row planRow) string { return row.ID })
	}
	// activityBar returns false for an activity that the view does not show.
	activityBar := func(id string, row planRow) (schedulequery.Bar, bool) {
		seed, root := seeds[id], id
		bar := barFromActivity(access.projectID, root, row)
		switch row.Kind {
		case "node":
			bar.ScheduleRequired = nodeRequired(seed.flow, row.NodeID)
			return bar, nodeMatches(bar, row.Schedule != nil, settings.NodeFilter)
		case "task":
			if !settings.ShowTasks || row.Schedule == nil {
				return bar, false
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
			return bar, true
		default:
			return bar, false
		}
	}
	budget := maxTreeRows - len(page.Rows)
	seen := make(map[string]bool)
	// offPage holds readable activities of the same plans that have no bar here,
	// because they lie outside the window or belong to a row of another page.
	offPage := make(map[string]schedulequery.Bar)
	for _, id := range ids {
		seed := seeds[id]
		if seed.date.StartDate != "" {
			bar := schedulequery.Bar{
				Kind:             "work_item",
				ProjectID:        access.projectID,
				RecordID:         id,
				Title:            seed.record.Title,
				Status:           seed.record.Status,
				DateRangeFieldID: seed.dateFieldID,
				StartDate:        seed.date.StartDate,
				EndDate:          seed.date.EndDate,
				Scheduled:        true,
				WorkItemRevision: items[id].Revision,
			}
			if bar.Overlaps(input) {
				page.Bars = append(page.Bars, bar)
			}
		}
		for _, row := range plans[id].rows {
			bar, shown := activityBar(id, row)
			if !shown {
				continue
			}
			if bar.Scheduled && !bar.Overlaps(input) {
				offPage[bar.ActivityID] = bar
				continue
			}
			if seen[bar.ActivityID] {
				continue
			}
			if budget == 0 {
				page.Truncated = true
				continue
			}
			seen[bar.ActivityID] = true
			bar.WorkItemRevision = items[bar.RecordID].Revision
			page.Bars = append(page.Bars, bar)
			budget--
		}
	}
	if settings.ShowDependencies {
		for _, id := range additional {
			for _, row := range plans[id].rows {
				if bar, shown := activityBar(id, row); shown && bar.Scheduled {
					offPage[bar.ActivityID] = bar
				}
			}
		}
		projectDependencies(input, settings, budget, local, offPage, peers, page)
		markDependencies(calendar, page)
	}
	return nil
}

func nodeRequired(flow flowSnapshot, nodeID string) bool {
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

func nodeMatches(bar schedulequery.Bar, configured bool, filter *viewsquery.ProjectViewScheduleNodeFilter) bool {
	if filter == nil {
		return configured
	}
	if (filter.ScheduleRequired != nil && bar.ScheduleRequired != *filter.ScheduleRequired) ||
		(filter.Name != "" && !strings.Contains(strings.ToLower(bar.Title), strings.ToLower(filter.Name))) ||
		(len(filter.Statuses) != 0 && !slices.Contains(filter.Statuses, bar.Status)) ||
		(len(filter.AssigneeIDs) != 0 && !slices.ContainsFunc(bar.AssigneeIDs, func(id string) bool { return slices.Contains(filter.AssigneeIDs, id) })) {
		return false
	}
	if filter.Scheduled != nil {
		return bar.Scheduled == *filter.Scheduled
	}
	return configured
}
