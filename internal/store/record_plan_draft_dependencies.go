package store

import (
	"cmp"
	"context"
	"slices"
)

type recordPlanDraftDependencyChange struct {
	target         planActivityEndpoint
	added          []planActivityEndpoint
	taskSet        []TaskDependency
	taskRemove     []string
	activitySet    []planActivityEdge
	activityRemove []planActivityEndpoint
	reconcile      bool
}

func (draft recordPlanDraftAccess) loadDraftDependencies(ctx context.Context, snapshot recordPlanScheduleSnapshot, row RecordPlanRow) ([]PlanActivityDependency, error) {
	access := draft.access
	type storedDependency struct {
		PlanActivityDependency
		rootID string
	}
	entries, err := queryRows(ctx, access.tx, func(row scanner) (storedDependency, error) {
		var result storedDependency
		var predecessor planActivityEndpoint
		err := row.Scan(&result.rootID, &predecessor.recordID, &predecessor.nodeID, &result.Kind, &result.ScheduleLinked)
		result.PredecessorID = predecessor.id()
		if scheduleLinkEnabled(result.ScheduleLinked) {
			result.ScheduleLinked = nil
		}
		return result, err
	}, `SELECT $3::uuid, d.predecessor_id, ''::text, d.kind, d.schedule_linked FROM task_dependencies d
		WHERE $5='' AND (d.tenant_id,d.project_id,d.task_id)=($1,$2,$4)
		UNION ALL
		SELECT d.root_record_id, d.predecessor_record_id, d.predecessor_node_id, d.kind, d.schedule_linked
		FROM record_plan_activity_dependencies d
		WHERE (d.tenant_id,d.project_id,d.target_record_id,d.target_node_id)=($1,$2,$4,$5)`,
		access.actor.TenantID, access.projectID, draft.root.ID, row.RecordID, row.NodeID)
	if err != nil {
		return nil, err
	}
	current := make([]PlanActivityDependency, 0, len(entries))
	for _, edge := range entries {
		if edge.rootID != draft.root.ID {
			return nil, incompleteRecordPlanScheduleScope()
		}
		current = append(current, edge.PlanActivityDependency)
	}
	slices.SortFunc(current, func(a, b PlanActivityDependency) int { return cmp.Compare(a.PredecessorID, b.PredecessorID) })
	if err := draft.validateDraftDependencyRefs(ctx, snapshot, row, current); err != nil {
		return nil, err
	}
	return current, nil
}

func (draft recordPlanDraftAccess) validateDraftDependencyRefs(ctx context.Context, snapshot recordPlanScheduleSnapshot, row RecordPlanRow,
	desired []PlanActivityDependency) error {
	if row.Kind != "task" && row.Kind != "node" {
		return invalidRecordPlanDraft()
	}
	rows := indexBy(snapshot.rows, func(row RecordPlanRow) string { return row.ID })
	references := []string{row.ID}
	seen := map[string]bool{row.ID: true}
	for _, edge := range desired {
		if seen[edge.PredecessorID] || (edge.Kind != taskDependencyFinishToStart && edge.Kind != taskDependencyFinishToFinish) {
			return invalidRecordPlanDraft()
		}
		predecessor, found := rows[edge.PredecessorID]
		if !found || (predecessor.Kind != "task" && predecessor.Kind != "node") {
			return incompleteRecordPlanScheduleScope()
		}
		if row.Kind == "task" && predecessor.Kind == "node" && predecessor.RecordID == row.RecordID && edge.Kind == taskDependencyFinishToStart {
			return invalid("invalid_plan_activity_dependency", "任务开始不可依赖自身流程节点完成")
		}
		seen[edge.PredecessorID] = true
		references = append(references, predecessor.ID)
	}
	return snapshot.requireAutoContainmentAccess(ctx, draft.access, restrictedRecordPlanScheduleNodeIDs(snapshot.scheduleFlow, references))
}

func (draft recordPlanDraftAccess) overlayDraftDependencies(ctx context.Context, snapshot *recordPlanScheduleSnapshot,
	edits []RecordPlanDraftEdit, linked bool) ([]recordPlanDraftDependencyChange, error) {
	var changes []recordPlanDraftDependencyChange
	rows := indexBy(snapshot.rows, func(row RecordPlanRow) string { return row.ID })
	for _, edit := range edits {
		if edit.Dependencies == nil {
			continue
		}
		row, found := rows[edit.RowID]
		if !found {
			return nil, incompleteRecordPlanScheduleScope()
		}
		if err := draft.validateDraftDependencyRefs(ctx, *snapshot, row, *edit.Dependencies); err != nil {
			return nil, err
		}
		current, err := draft.loadDraftDependencies(ctx, *snapshot, row)
		if err != nil {
			return nil, err
		}
		change := diffRecordPlanDraftDependencies(row, current, *edit.Dependencies)
		if len(change.taskSet)+len(change.taskRemove)+len(change.activitySet)+len(change.activityRemove) == 0 {
			continue
		}
		if err := draft.validateDraftDependencyBoundaries(ctx, change, current); err != nil {
			return nil, err
		}
		changes = append(changes, change)
	}
	if len(changes) == 0 {
		return nil, nil
	}
	if err := draft.requireAcyclicDraftDependencies(ctx, changes); err != nil {
		return nil, err
	}
	if err := draft.overlayDraftDateDependencies(ctx, snapshot, changes, linked); err != nil {
		return nil, err
	}
	return changes, nil
}

func diffRecordPlanDraftDependencies(row RecordPlanRow, current, desired []PlanActivityDependency) recordPlanDraftDependencyChange {
	change := recordPlanDraftDependencyChange{target: planActivityEndpoint{recordID: row.RecordID, nodeID: row.NodeID}}
	previous := indexBy(current, func(edge PlanActivityDependency) string { return edge.PredecessorID })
	for _, edge := range desired {
		before, exists := previous[edge.PredecessorID]
		delete(previous, edge.PredecessorID)
		if exists && before.Kind == edge.Kind && scheduleLinkEnabled(before.ScheduleLinked) == scheduleLinkEnabled(edge.ScheduleLinked) {
			continue
		}
		predecessor, _ := parsePlanActivityEndpoint(edge.PredecessorID)
		if !exists {
			change.added = append(change.added, predecessor)
		}
		if change.target.nodeID == "" && predecessor.nodeID == "" {
			change.taskSet = append(change.taskSet, TaskDependency{PredecessorID: predecessor.recordID, Kind: edge.Kind, ScheduleLinked: edge.ScheduleLinked})
		} else {
			change.activitySet = append(change.activitySet, planActivityEdge{predecessor: predecessor, kind: edge.Kind, scheduleLinked: edge.ScheduleLinked})
			change.reconcile = change.reconcile || (change.target.nodeID != "" && before.Kind != edge.Kind)
		}
	}
	for _, edge := range current {
		if _, removed := previous[edge.PredecessorID]; !removed {
			continue
		}
		predecessor, _ := parsePlanActivityEndpoint(edge.PredecessorID)
		if change.target.nodeID == "" && predecessor.nodeID == "" {
			change.taskRemove = append(change.taskRemove, predecessor.recordID)
		} else {
			change.activityRemove = append(change.activityRemove, predecessor)
			change.reconcile = change.reconcile || change.target.nodeID != ""
		}
	}
	return change
}

func (draft recordPlanDraftAccess) validateDraftDependencyBoundaries(ctx context.Context, change recordPlanDraftDependencyChange,
	current []PlanActivityDependency) error {
	access := draft.access
	previous := indexBy(current, func(edge PlanActivityDependency) string { return edge.PredecessorID })
	var tasks []TaskDependency
	var activities []planActivityEdge
	for _, edge := range change.taskSet {
		if previous[recordPlanRowID(edge.PredecessorID)].Kind != edge.Kind {
			tasks = append(tasks, edge)
		}
	}
	for _, edge := range change.activitySet {
		if previous[edge.predecessor.id()].Kind != edge.kind {
			activities = append(activities, edge)
		}
	}
	if len(tasks)+len(activities) == 0 {
		return nil
	}
	target, err := findRecord(ctx, access.tx, access.actor.TenantID, access.projectID, change.target.recordID)
	if err != nil {
		return err
	}
	if err := validateTaskDependencyBoundaries(ctx, access.tx, access.actor.TenantID, access.projectID, target, tasks); err != nil {
		return err
	}
	return validatePlanActivityBoundaries(ctx, access.tx, access.actor.TenantID, access.projectID, target, change.target.nodeID, activities)
}

func (draft recordPlanDraftAccess) requireAcyclicDraftDependencies(ctx context.Context, changes []recordPlanDraftDependencyChange) error {
	access := draft.access
	if !slices.ContainsFunc(changes, func(change recordPlanDraftDependencyChange) bool { return len(change.added) != 0 }) {
		return nil
	}
	if access.writing {
		if _, err := access.tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(20261126, hashtext($1))`, access.actor.TenantID); err != nil {
			return err
		}
	}
	var projected []projectedPlanDependency
	for _, change := range changes {
		add := func(predecessor planActivityEndpoint, remove bool) {
			projected = append(projected, projectedPlanDependency{TargetRecord: change.target.recordID, TargetNode: change.target.nodeID,
				PredecessorRecord: predecessor.recordID, PredecessorNode: predecessor.nodeID, Remove: remove})
		}
		for _, predecessor := range change.taskRemove {
			add(planActivityEndpoint{recordID: predecessor}, true)
		}
		for _, predecessor := range change.activityRemove {
			add(predecessor, true)
		}
		for _, predecessor := range change.added {
			add(predecessor, false)
		}
	}
	for _, change := range changes {
		cycle, err := planDependencyCycleProjected(ctx, access.tx, access.actor.TenantID, access.projectID, change.target, access.projectID, change.added, projected)
		if err != nil {
			return err
		}
		if cycle {
			return conflict("plan_activity_dependency_cycle", "草稿中的计划表依赖不能形成循环")
		}
	}
	return nil
}

func (draft recordPlanDraftAccess) overlayDraftDateDependencies(ctx context.Context, snapshot *recordPlanScheduleSnapshot,
	changes []recordPlanDraftDependencyChange, linked bool) error {
	_, persisted, err := loadIncidentRecordPlanScheduleEdges(ctx, draft.access, draft.root.ID, snapshot.rows)
	if err != nil {
		return err
	}
	projected := replaceRecordPlanDraftDateDependencies(persisted, changes)
	if !linked && introducesDraftDateDependency(persisted, projected) {
		// The shared draft operates on one plan. It cannot prove that a new
		// local date edge is acyclic through cross-project date-only rules.
		var scope crossProjectScheduleCoordinates
		scope.addRows(draft.access.projectID, snapshot.rows)
		crossLinks, err := hasCrossProjectPlanScheduleLinks(ctx, draft.access, scope)
		if err != nil {
			return err
		}
		if crossLinks {
			return incompleteRecordPlanScheduleScope()
		}
	}
	rules, err := loadEffectiveRecordPlanDateRules(ctx, draft.access, draft.root.ID, snapshot.scheduleFlow, snapshot.settings.dateRules)
	if err != nil {
		return err
	}
	edges, err := appendRecordPlanRuleEdges(append(intrinsicRecordPlanScheduleEdges(draft.root.ID, snapshot.rows), projected...), snapshot.rows, rules)
	if err != nil {
		return err
	}
	if recordPlanDateRuleCycle(edges) {
		return conflict("record_plan_schedule_cycle", "日期规则与草稿计划表依赖组合后不能成环")
	}
	if !linked {
		return nil
	}
	if err := requireRecordPlanScheduleEdgeScope(snapshot.rows, edges); err != nil {
		return err
	}
	snapshot.edges = edges
	snapshot.scheduleParticipants = recordPlanScheduleParticipants(projected, rules)
	snapshot.autoContainment, err = loadRecordPlanAutoContainmentWithParticipants(ctx, draft.access, draft.root.ID,
		snapshot.scheduleFlow, snapshot.rows, snapshot.scheduleParticipants)
	return err
}

func introducesDraftDateDependency(current, projected []recordPlanScheduleEdge) bool {
	previous := make(map[[2]string]bool, len(current))
	for _, edge := range current {
		previous[[2]string{edge.From, edge.To}] = true
	}
	return slices.ContainsFunc(projected, func(edge recordPlanScheduleEdge) bool {
		return !previous[[2]string{edge.From, edge.To}]
	})
}

func replaceRecordPlanDraftDateDependencies(persisted []recordPlanScheduleEdge, changes []recordPlanDraftDependencyChange) []recordPlanScheduleEdge {
	type coordinates struct{ from, to string }
	replacements := make(map[coordinates]bool)
	var added []recordPlanScheduleEdge
	for _, change := range changes {
		targetID := change.target.id()
		set := func(predecessorID, kind string, linked *bool) {
			replacements[coordinates{predecessorID, targetID}] = true
			if scheduleLinkEnabled(linked) {
				added = append(added, recordPlanScheduleEdge{From: predecessorID, To: targetID, Kind: kind})
			}
		}
		for _, edge := range change.taskSet {
			set(recordPlanRowID(edge.PredecessorID), edge.Kind, edge.ScheduleLinked)
		}
		for _, edge := range change.activitySet {
			set(edge.predecessor.id(), edge.kind, edge.scheduleLinked)
		}
		for _, predecessor := range change.taskRemove {
			replacements[coordinates{recordPlanRowID(predecessor), targetID}] = true
		}
		for _, predecessor := range change.activityRemove {
			replacements[coordinates{predecessor.id(), targetID}] = true
		}
	}
	for _, edge := range persisted {
		if !replacements[coordinates{edge.From, edge.To}] {
			added = append(added, edge)
		}
	}
	slices.SortFunc(added, func(a, b recordPlanScheduleEdge) int {
		return cmp.Or(cmp.Compare(a.From, b.From), cmp.Compare(a.To, b.To), cmp.Compare(a.Kind, b.Kind))
	})
	return slices.Compact(added)
}

func (draft recordPlanDraftAccess) applyDraftDependencies(ctx context.Context, changes []recordPlanDraftDependencyChange) error {
	access := draft.access
	actor, projectID, tx := access.actor, access.projectID, access.tx
	for _, change := range changes {
		if len(change.taskSet)+len(change.taskRemove) == 0 {
			continue
		}
		target, err := findRecord(ctx, tx, actor.TenantID, projectID, change.target.recordID)
		if err != nil {
			return err
		}
		if err := requireRecordSchedulePublication(ctx, access, target); err != nil {
			return err
		}
	}
	for _, change := range changes {
		if err := writeTaskDependencyRows(ctx, tx, actor.TenantID, projectID, change.target.recordID, nil, change.taskRemove); err != nil {
			return err
		}
		if err := writePlanActivityDependencyRows(ctx, tx, actor.TenantID, projectID, draft.root.ID, change.target, nil, change.activityRemove); err != nil {
			return err
		}
	}
	for _, change := range changes {
		if err := writeTaskDependencyRows(ctx, tx, actor.TenantID, projectID, change.target.recordID, change.taskSet, nil); err != nil {
			return err
		}
		if err := writePlanActivityDependencyRows(ctx, tx, actor.TenantID, projectID, draft.root.ID, change.target, change.activitySet, nil); err != nil {
			return err
		}
	}
	for _, change := range changes {
		target, err := findRecord(ctx, tx, actor.TenantID, projectID, change.target.recordID)
		if err != nil {
			return err
		}
		if err := bumpPlanDependencyRevision(ctx, tx, actor.TenantID, projectID, &target); err != nil {
			return err
		}
		if len(change.taskSet)+len(change.taskRemove) > 0 {
			if err := appendEvent(ctx, tx, actor, projectID, "work_item.task_dependencies_updated", recordResource(target),
				map[string]any{"setCount": len(change.taskSet), "removeCount": len(change.taskRemove), "recordRevision": target.Revision}); err != nil {
				return err
			}
		}
		if len(change.activitySet)+len(change.activityRemove) > 0 {
			if err := appendEvent(ctx, tx, actor, projectID, "work_item.plan_activity_dependencies_updated", recordResource(target),
				map[string]any{"setCount": len(change.activitySet), "removeCount": len(change.activityRemove), "recordRevision": target.Revision}); err != nil {
				return err
			}
		}
	}
	return nil
}

func (draft recordPlanDraftAccess) reconcileDraftDependencies(ctx context.Context, changes []recordPlanDraftDependencyChange) error {
	access := draft.access
	if slices.ContainsFunc(changes, func(change recordPlanDraftDependencyChange) bool { return change.reconcile }) {
		if err := reconcileRecordNodeStartAttempts(ctx, access.tx, access.actor, access.projectID, draft.root.ID, true); err != nil {
			return err
		}
	}
	seeds := make([]string, 0, len(changes))
	for _, change := range changes {
		seeds = append(seeds, change.target.recordID)
	}
	_, err := reconcileDeliverableAutomaticNodes(ctx, access.tx, access.actor, access.projectID, seeds...)
	return err
}
