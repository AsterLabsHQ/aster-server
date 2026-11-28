package store

import "context"

type recordLifecycleEdge struct {
	before, after string
}

func (access recordAccess) planRecordLifecycleOrder(ctx context.Context, plan *recordBatchLifecyclePlan, archived bool) error {
	return planRecordBatchOrder(plan, archived, false, func(record Record, earlier []string) error {
		return access.checkLifecycleChange(ctx, record, archived, earlier)
	})
}

func planRecordBatchOrder(plan *recordBatchLifecyclePlan, removing, recycle bool,
	check func(Record, []string) error,
) error {
	if len(plan.changes) == 0 {
		return nil
	}
	blockedBy, dependents := recordBatchLifecycleDependencies(plan.changes, removing, recycle)
	processed := make(map[string]bool, len(plan.changes))
	// The items are sorted by ID. Pick the lowest ready ID at each step, and
	// expose only earlier successful changes to each ordinary lifecycle guard.
	for len(processed) < len(plan.changes) {
		next := -1
		for index, item := range plan.preview.Items {
			if _, changing := plan.changes[item.ID]; changing && !processed[item.ID] && blockedBy[item.ID] == 0 {
				next = index
				break
			}
		}
		if next < 0 {
			message := "所选工作项的归档或恢复顺序受循环依赖阻塞"
			if recycle {
				message = "所选工作项的删除或恢复顺序受循环依赖阻塞"
			}
			issue := conflict("record_batch_lifecycle_dependency_cycle", message)
			for index, item := range plan.preview.Items {
				if _, changing := plan.changes[item.ID]; changing && !processed[item.ID] {
					if err := plan.blockItem(index, issue); err != nil {
						return err
					}
				}
			}
			break
		}
		item := &plan.preview.Items[next]
		if err := check(plan.changes[item.ID], plan.preview.ExecutionOrder); err != nil {
			if err := plan.blockItem(next, err); err != nil {
				return err
			}
		} else {
			item.WillChange = true
			plan.preview.ExecutionOrder = append(plan.preview.ExecutionOrder, item.ID)
		}
		processed[item.ID] = true
		for _, dependent := range dependents[item.ID] {
			blockedBy[dependent]--
		}
	}
	return nil
}

func recordBatchLifecycleDependencies(changes map[string]Record, removing, recycle bool) (map[string]int, map[string][]string) {
	blockedBy := make(map[string]int, len(changes))
	dependents := make(map[string][]string, len(changes))
	seen := make(map[recordLifecycleEdge]bool)
	add := func(before, after string) {
		if removing {
			before, after = after, before
		}
		edge := recordLifecycleEdge{before: before, after: after}
		if !seen[edge] {
			seen[edge] = true
			blockedBy[after]++
			dependents[before] = append(dependents[before], after)
		}
	}
	for _, record := range changes {
		if owner, exists := changes[record.OwnerID]; exists {
			add(owner.ID, record.ID)
		}
		if !recycle && !removing && statusCategory(record.Workflow, record.Status) == "todo" {
			continue
		}
		for _, predecessorID := range record.PredecessorIDs {
			if predecessor, exists := changes[predecessorID]; exists && (recycle || statusCategory(predecessor.Workflow, predecessor.Status) != "done") {
				add(predecessor.ID, record.ID)
			}
		}
	}
	return blockedBy, dependents
}
