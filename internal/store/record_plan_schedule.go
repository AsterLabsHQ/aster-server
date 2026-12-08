package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"slices"

	"github.com/google/uuid"

	"ones.local/backend/internal/workitemkit"
)

type RecordPlanSchedulePreview struct {
	PreviewHash      string                   `json:"previewHash"`
	CalendarRevision int64                    `json:"calendarRevision"`
	RecordRevision   int64                    `json:"recordRevision"`
	PlanRevision     int64                    `json:"planRevision"`
	Items            []RecordPlanScheduleItem `json:"items"`
}

type ApplyRecordPlanScheduleInput struct {
	RecordPlanScheduleInput
	PreviewHash string `json:"previewHash"`
}

type RecordPlanScheduleApplyResult struct {
	ApplicationID    string `json:"applicationId,omitempty"`
	CalendarRevision int64  `json:"calendarRevision"`
	RecordRevision   int64  `json:"recordRevision"`
	PlanRevision     int64  `json:"planRevision"`
	ChangedCount     int    `json:"changedCount"`
}

func (s *Store) PreviewRecordPlanSchedule(ctx context.Context, actor Principal, projectID, recordID string, input RecordPlanScheduleInput) (RecordPlanSchedulePreview, error) {
	ctx = s.withWorkItemWriter(ctx)
	input, err := normalizeRecordPlanScheduleInput(input)
	if err != nil {
		return RecordPlanSchedulePreview{}, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return RecordPlanSchedulePreview{}, err
	}
	defer tx.Rollback()
	ctx, err = authorizeScheduleTopology(ctx, tx, actor, false)
	if err != nil {
		return RecordPlanSchedulePreview{}, err
	}
	configRevision, err := requireCompleteScheduleProjectAdmin(ctx, tx, actor, projectID, false)
	if err != nil {
		return RecordPlanSchedulePreview{}, err
	}
	access := newRecordAccess(tx, actor, projectID)
	access.admin = true
	snapshot, err := loadRecordPlanScheduleSnapshot(ctx, access, s.regionalHolidays, configRevision, recordID, input)
	if err != nil {
		return RecordPlanSchedulePreview{}, err
	}
	if err := snapshot.authorizeRecordPlanSchedule(ctx, access); err != nil {
		return RecordPlanSchedulePreview{}, err
	}
	if err := snapshot.authorizeRecordPlanDurationChange(ctx, access, input.Change); err != nil {
		return RecordPlanSchedulePreview{}, err
	}
	items, err := snapshot.plan(ctx, input)
	if err != nil {
		return RecordPlanSchedulePreview{}, err
	}
	if err := validateRecordPlanMilestoneTaskChanges(ctx, access, snapshot.rows, items); err != nil {
		return RecordPlanSchedulePreview{}, err
	}
	return RecordPlanSchedulePreview{
		PreviewHash: snapshot.hash, CalendarRevision: snapshot.calendar.Revision,
		RecordRevision: snapshot.root.Revision, PlanRevision: snapshot.settings.Revision,
		Items: items,
	}, tx.Commit()
}

func (s *Store) ApplyRecordPlanSchedule(ctx context.Context, actor Principal, projectID, recordID string, input ApplyRecordPlanScheduleInput) (RecordPlanScheduleApplyResult, error) {
	ctx = s.withNotificationWriter(ctx)
	ctx = s.withWorkItemWriter(ctx)
	request, err := normalizeRecordPlanScheduleInput(input.RecordPlanScheduleInput)
	if err != nil {
		return RecordPlanScheduleApplyResult{}, err
	}
	hash, err := hex.DecodeString(input.PreviewHash)
	if err != nil || len(hash) != sha256.Size || hex.EncodeToString(hash) != input.PreviewHash {
		return RecordPlanScheduleApplyResult{}, invalid("invalid_record_plan_schedule_preview", "须提供有效的排期预览标识")
	}
	var result RecordPlanScheduleApplyResult
	err = s.writeCompleteRecordPlanSchedule(ctx, actor, projectID, func(ctx context.Context, access recordAccess, configRevision int64) error {
		snapshot, err := loadRecordPlanScheduleSnapshot(ctx, access, s.regionalHolidays, configRevision, recordID, request)
		if err != nil {
			return err
		}
		if err := requireRecordPlanLivePublication(ctx, access, snapshot.root, snapshot.scheduleFlow); err != nil {
			return err
		}
		if snapshot.hash != input.PreviewHash {
			return conflict("stale_record_plan_schedule_preview", "排期预览已失效，请重新预览后再提交")
		}
		if err := snapshot.authorizeRecordPlanSchedule(ctx, access); err != nil {
			return err
		}
		if err := snapshot.authorizeRecordPlanDurationChange(ctx, access, request.Change); err != nil {
			return err
		}
		items, err := snapshot.plan(ctx, request)
		if err != nil {
			return err
		}
		applied, err := applyRecordPlanSchedule(ctx, access, configRevision, snapshot, items)
		if err != nil {
			return err
		}
		result = applied.RecordPlanScheduleApplyResult
		if result.ChangedCount == 0 {
			return nil
		}
		result.ApplicationID = uuid.NewString()
		batch := request.Direction != "" && request.Change == nil
		return saveRecordPlanScheduleApplication(ctx, access, configRevision, snapshot, result, applied.changes, batch)
	})
	if err != nil {
		return RecordPlanScheduleApplyResult{}, err
	}
	return result, nil
}

func (snapshot recordPlanScheduleSnapshot) plan(ctx context.Context, input RecordPlanScheduleInput) ([]RecordPlanScheduleItem, error) {
	rows := indexBy(snapshot.rows, func(row RecordPlanRow) string { return row.ID })
	if snapshot.containment != nil {
		rowID := (planActivityEndpoint{recordID: snapshot.root.ID, nodeID: snapshot.containment.NodeID}).id()
		return planRecordNodeContainment(ctx, snapshot.calendar, rows, snapshot.edges, rowID, snapshot.containment.Tasks)
	}
	if change := input.Change; change != nil {
		if err := requireRecordPlanScheduleChangeOrigin(rows[change.RowID], snapshot.settings.Revision, *change); err != nil {
			return nil, err
		}
	}
	var items []RecordPlanScheduleItem
	var err error
	if snapshot.milestone != nil {
		anchorID, ownedTaskIDs, pairs, otherMilestoneEdges := snapshot.milestoneScheduleRows()
		items, err = planRecordScheduleAroundMilestone(ctx, snapshot.calendar, snapshot.rows, snapshot.edges, input, anchorID, ownedTaskIDs, otherMilestoneEdges, pairs...)
	} else if snapshot.autoContainment == nil {
		items, err = planRecordSchedule(ctx, snapshot.calendar, snapshot.rows, snapshot.edges, input)
	} else if input.Change != nil {
		items, err = planRecordScheduleChangeWithContainment(ctx, newWorkCalendarEvaluator(snapshot.calendar), snapshot.rows, snapshot.edges,
			*input.Change, recordPlanScheduleChangeStep(input.Direction), snapshot.autoContainment.Pairs)
	} else {
		items, err = planRecordScheduleWithContainment(ctx, snapshot.calendar, snapshot.rows, snapshot.edges, input, snapshot.autoContainment.Pairs)
	}
	if err != nil {
		return nil, err
	}
	for _, item := range items {
		row := rows[item.RowID]
		if item.Changed && row.Kind == "task" && !row.CanEditTaskDependencies {
			return nil, recordActionForbidden()
		}
	}
	return items, nil
}

func (snapshot recordPlanScheduleSnapshot) milestoneScheduleRows() (string, []string, []recordPlanAutoContainmentPair, []recordPlanScheduleEdge) {
	anchorID := (planActivityEndpoint{recordID: snapshot.root.ID, nodeID: snapshot.milestone.NodeID}).id()
	taskIDs := make([]string, 0, len(snapshot.milestone.Tasks))
	for _, task := range snapshot.milestone.Tasks {
		taskIDs = append(taskIDs, recordPlanRowID(task.ID))
	}
	var pairs []recordPlanAutoContainmentPair
	if snapshot.autoContainment != nil {
		pairs = snapshot.autoContainment.Pairs
	}
	var otherMilestoneEdges []recordPlanScheduleEdge
	for _, milestone := range snapshot.otherMilestones {
		rowID := (planActivityEndpoint{recordID: snapshot.root.ID, nodeID: milestone.NodeID}).id()
		for _, task := range milestone.Tasks {
			otherMilestoneEdges = append(otherMilestoneEdges, recordPlanScheduleEdge{From: recordPlanRowID(task.ID), To: rowID, Kind: taskDependencyFinishToFinish})
		}
	}
	return anchorID, taskIDs, pairs, otherMilestoneEdges
}

func (snapshot *recordPlanScheduleSnapshot) authorizeRecordPlanSchedule(ctx context.Context, access recordAccess) error {
	if snapshot.milestone == nil {
		nodeIDs := snapshot.autoContainmentNodeIDs(nil)
		if snapshot.changeContainment != nil {
			nodeIDs = append(nodeIDs, snapshot.changeContainment.AuthorityNodeIDs...)
		}
		return snapshot.requireAutoContainmentAccess(ctx, access, nodeIDs)
	}
	anchorID, ownedTaskIDs, pairs, otherMilestoneEdges := snapshot.milestoneScheduleRows()
	scope, err := selectRecordPlanMilestoneScheduleScope(snapshot.rows, snapshot.edges, anchorID, ownedTaskIDs, pairs, otherMilestoneEdges)
	if err != nil {
		return err
	}
	if snapshot.scheduleFlow == nil || snapshot.scheduleFlow.NodeFlow == nil {
		return incompleteRecordPlanScheduleScope()
	}
	nodeIDs := restrictedRecordPlanScheduleNodeIDs(snapshot.scheduleFlow, scope.relevantRowIDs)
	if err := snapshot.requireAutoContainmentAccess(ctx, access, nodeIDs); err != nil {
		return err
	}
	snapshot.milestoneAuthorityNodeIDs = nodeIDs
	snapshot.milestoneBoundaryTasks = make(map[string]bool)
	for rowID := range scope.phaseByRowID {
		snapshot.milestoneBoundaryTasks[rowID] = true
	}
	return nil
}

func restrictedRecordPlanScheduleNodeIDs(flow *recordFlowSnapshot, rowIDs []string) []string {
	if flow == nil || flow.NodeFlow == nil {
		return nil
	}
	byID := indexBy(flow.NodeFlow.Nodes, func(node ProjectWorkflowNode) string { return node.ID })
	var nodeIDs []string
	for _, rowID := range rowIDs {
		endpoint, _ := parsePlanActivityEndpoint(rowID)
		if node := byID[endpoint.nodeID]; node.Restricted && node.Completion != automaticNodeCompletion {
			nodeIDs = append(nodeIDs, node.ID)
		}
	}
	return nodeIDs
}

func (snapshot recordPlanScheduleSnapshot) autoContainmentNodeIDs(changed map[string]recordPlanScheduleAppliedChange) []string {
	if snapshot.autoContainment == nil {
		return nil
	}
	ids := make([]string, 0, len(snapshot.autoContainment.Pairs))
	for _, pair := range snapshot.autoContainment.Pairs {
		if changed != nil && changed[pair.NodeRowID].RowID == "" && changed[pair.TaskRowID].RowID == "" {
			continue
		}
		endpoint, _ := parsePlanActivityEndpoint(pair.NodeRowID)
		ids = append(ids, endpoint.nodeID)
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}

func (snapshot recordPlanScheduleSnapshot) requireAutoContainmentAccess(ctx context.Context, access recordAccess, ids []string) error {
	slices.Sort(ids)
	for _, nodeID := range slices.Compact(ids) {
		if err := validateRecordTaskOwnerNode(ctx, access, snapshot.root, nodeID, false); err != nil {
			var domain *Error
			if errors.As(err, &domain) && domain.Code == "record_node_task_not_found" {
				return incompleteRecordPlanScheduleScope()
			}
			return err
		}
	}
	return nil
}

func requireRecordPlanScheduleChangeOrigin(row RecordPlanRow, planRevision int64, change RecordPlanScheduleChange) error {
	if row.Kind == "task" && !row.CanEditTaskDependencies {
		return recordActionForbidden()
	}
	if (change.ExpectedRecordRevision != nil && *change.ExpectedRecordRevision != row.RecordRevision) ||
		(change.ExpectedPlanRevision != nil && *change.ExpectedPlanRevision != planRevision) {
		return conflict("stale_record_plan_schedule_draft", "工作项或计划表已更新，请重新读取后再预览排期")
	}
	return nil
}

func (snapshot recordPlanScheduleSnapshot) authorizeRecordPlanDurationChange(ctx context.Context, access recordAccess, change *RecordPlanScheduleChange) error {
	if change == nil || change.PlannedDuration == nil {
		return nil
	}
	for _, row := range snapshot.rows {
		if row.ID == change.RowID && row.Kind == "node" {
			if row.IsMilestone {
				return invalid("invalid_record_milestone_schedule", "里程碑只填写截止日")
			}
			return snapshot.requireAutoContainmentAccess(ctx, access, []string{row.NodeID})
		}
	}
	return nil
}

func validateRecordPlanMilestoneTaskChanges(ctx context.Context, access recordAccess, rows []RecordPlanRow, items []RecordPlanScheduleItem) error {
	byID := indexBy(rows, func(row RecordPlanRow) string { return row.ID })
	dueByTaskID := make(map[string]string)
	for _, item := range items {
		if row := byID[item.RowID]; row.Kind == "task" && item.Changed && item.Schedule.DueDate != "" {
			dueByTaskID[row.RecordID] = item.Schedule.DueDate
		}
	}
	return validateRecordMilestoneTaskDates(ctx, access, dueByTaskID)
}

type recordPlanScheduleWriteResult struct {
	RecordPlanScheduleApplyResult
	changes []recordPlanScheduleAppliedChange
}

func applyRecordPlanSchedule(ctx context.Context, access recordAccess, configRevision int64, snapshot recordPlanScheduleSnapshot, items []RecordPlanScheduleItem) (recordPlanScheduleWriteResult, error) {
	result := recordPlanScheduleWriteResult{RecordPlanScheduleApplyResult: RecordPlanScheduleApplyResult{
		CalendarRevision: snapshot.calendar.Revision, RecordRevision: snapshot.root.Revision,
		PlanRevision: snapshot.settings.Revision,
	}}
	rows := indexBy(snapshot.rows, func(row RecordPlanRow) string { return row.ID })
	settings := snapshot.settings
	var nodeChanges map[string]RecordPlanNodeSchedule
	durationModified := false
	for _, item := range items {
		if !item.Changed {
			continue
		}
		result.ChangedCount++
		row := rows[item.RowID]
		change := recordPlanScheduleAppliedChange{RowID: item.RowID, Before: row.Schedule, PlannedDurationAfter: row.PlannedDurationWorkdays}
		if item.PlannedDurationChanged {
			nextSchedule, err := normalizeSchedule(&item.Schedule)
			if err != nil {
				return recordPlanScheduleWriteResult{}, err
			}
			scheduleUnchanged := row.Schedule.equal(nextSchedule)
			if scheduleUnchanged && row.Kind == "task" && !access.admin {
				// A duration-only update skips the record writer and its own and
				// ancestor plan checks, so enforce them before storing metadata.
				task, err := findRecord(ctx, access.tx, access.actor.TenantID, access.projectID, row.RecordID)
				if err != nil {
					return recordPlanScheduleWriteResult{}, err
				}
				if err := requireRecordSchedulePublication(ctx, access, task); err != nil {
					return recordPlanScheduleWriteResult{}, err
				}
			}
			if err := saveRecordPlanPlannedDuration(ctx, access, row, item.PlannedDurationWorkdays); err != nil {
				return recordPlanScheduleWriteResult{}, err
			}
			durationModified = true
			change.PlannedDuration = &recordPlanAppliedDuration{Before: row.PlannedDurationWorkdays}
			change.PlannedDurationAfter = item.PlannedDurationWorkdays
			if scheduleUnchanged {
				change.After = row.Schedule
				if row.Kind == "task" {
					change.RecordRevision = row.RecordRevision
				}
				result.changes = append(result.changes, change)
				continue
			}
		}
		if row.Kind == "node" {
			if nodeChanges == nil {
				nodeChanges = indexBy(settings.NodeSchedules, func(node RecordPlanNodeSchedule) string { return node.NodeID })
			}
			next, err := normalizeSchedule(&item.Schedule)
			if err != nil {
				return recordPlanScheduleWriteResult{}, err
			}
			if next == nil {
				delete(nodeChanges, row.NodeID)
			} else {
				nodeChanges[row.NodeID] = RecordPlanNodeSchedule{NodeID: row.NodeID, Schedule: *next}
			}
			change.After = next
			result.changes = append(result.changes, change)
			continue
		}
		pipeline, err := recordPipelineFrom(ctx)
		if err != nil {
			return recordPlanScheduleWriteResult{}, err
		}
		accessCtx, err := workItemAccessFromRecordAccess(access)
		if err != nil {
			return recordPlanScheduleWriteResult{}, err
		}
		updatedWorkItem, err := pipeline.UpdateRecordTx(ctx, access.tx, workitemkit.UpdateRecordTxRequest{
			Access:         accessCtx,
			ConfigRevision: configRevision,
			RecordID:       row.RecordID,
			Input: workitemkit.UpdateRecordTxInput{
				Revision: row.RecordRevision,
				Schedule: (*workitemkit.Schedule)(&item.Schedule),
			},
		})
		if err != nil {
			return recordPlanScheduleWriteResult{}, err
		}
		updated := storeRecordFromWorkItem(updatedWorkItem)
		change.After = updated.Schedule
		change.RecordRevision = updated.Revision
		result.changes = append(result.changes, change)
		if row.RecordID == snapshot.root.ID {
			snapshot.root = updated
			result.RecordRevision = updated.Revision
		}
	}
	if nodeChanges == nil && !durationModified {
		return result, nil
	}
	if nodeChanges != nil {
		settings.NodeSchedules = make([]RecordPlanNodeSchedule, 0, len(nodeChanges))
		for _, node := range nodeChanges {
			settings.NodeSchedules = append(settings.NodeSchedules, node)
		}
	}
	settings, err := normalizeRecordPlanSettings(settings)
	if err != nil {
		return recordPlanScheduleWriteResult{}, err
	}
	// The plan revision captures the post-change work-item revision when the root is also a scheduled task.
	settings.Revision++
	if err := insertRecordPlanRevision(ctx, access.tx, access.actor.TenantID, access.projectID, snapshot.root, settings); err != nil {
		return recordPlanScheduleWriteResult{}, err
	}
	if err := appendEvent(ctx, access.tx, access.actor, access.projectID, "work_item.plan_updated",
		eventResource{Type: "work_item_plan", ID: snapshot.root.ID, Revision: settings.Revision},
		map[string]any{"planRevision": settings.Revision, "recordRevision": result.RecordRevision}); err != nil {
		return recordPlanScheduleWriteResult{}, err
	}
	result.PlanRevision = settings.Revision
	return result, nil
}
