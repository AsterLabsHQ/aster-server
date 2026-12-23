package planning

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"slices"

	"github.com/google/uuid"

	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	planningtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/planning"
)

// PreviewRecordPlanSchedule calculates a deterministic single-project schedule preview and hash.
func (s *Service) PreviewRecordPlanSchedule(ctx context.Context, actor planningbiz.Actor, projectID, recordID string, input planningbiz.RecordPlanScheduleInput) (planningbiz.RecordPlanSchedulePreview, error) {
	ctx = planningtx.WithWriter(ctx, s.Writer())
	input, err := normalizeRecordPlanScheduleInput(input)
	if err != nil {
		return planningbiz.RecordPlanSchedulePreview{}, err
	}
	var preview planningbiz.RecordPlanSchedulePreview
	err = s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		txCtx, access, configRevision, err := s.scheduleAccess(ctx, tx, actor, projectID, scheduleProjectRead, input.Change != nil)
		if err != nil {
			return err
		}
		snapshot, err := loadRecordPlanScheduleSnapshot(txCtx, access, configRevision, recordID, input)
		if err != nil {
			return err
		}
		if err := requireRecordPlanLivePublication(txCtx, access, snapshot.root, snapshot.scheduleFlow); err != nil {
			return err
		}
		if err := snapshot.authorizeRecordPlanSchedule(txCtx, access); err != nil {
			return err
		}
		if err := snapshot.authorizeRecordPlanDurationChange(txCtx, access, input.Change); err != nil {
			return err
		}
		items, err := snapshot.plan(txCtx, input)
		if err != nil {
			return err
		}
		if err := validateRecordPlanMilestoneTaskChanges(txCtx, access, snapshot.rows, items); err != nil {
			return err
		}
		if err := snapshot.requireTaskPublication(txCtx, access, items); err != nil {
			return err
		}
		preview = planningbiz.RecordPlanSchedulePreview{
			PreviewHash:      snapshot.hash,
			CalendarRevision: snapshot.calendar.Revision,
			RecordRevision:   snapshot.root.Revision,
			PlanRevision:     snapshot.planRevision(snapshot.settings),
			Items:            items,
		}
		return nil
	})
	return preview, err
}

// ApplyRecordPlanSchedule verifies the preview hash, applies the schedule changes, and persists an undo receipt.
func (s *Service) ApplyRecordPlanSchedule(ctx context.Context, actor planningbiz.Actor, projectID, recordID string, input planningbiz.ApplyRecordPlanScheduleInput) (planningbiz.RecordPlanScheduleApplyResult, error) {
	ctx = planningtx.WithWriter(ctx, s.Writer())
	request, err := normalizeRecordPlanScheduleInput(input.RecordPlanScheduleInput)
	if err != nil {
		return planningbiz.RecordPlanScheduleApplyResult{}, err
	}
	hash, err := hex.DecodeString(input.PreviewHash)
	if err != nil || len(hash) != sha256.Size || hex.EncodeToString(hash) != input.PreviewHash {
		return planningbiz.RecordPlanScheduleApplyResult{}, planningbiz.Invalid("invalid_record_plan_schedule_preview", "须提供有效的排期预览标识")
	}
	var result planningbiz.RecordPlanScheduleApplyResult
	err = s.writeRecordPlanSchedule(ctx, actor, projectID, request.Change != nil, func(ctx context.Context, access planAccess, configRevision int64) error {
		locked, err := lockRecordPlanSchedule(ctx, access, recordID)
		if err != nil {
			return err
		}
		snapshot, err := loadRecordPlanScheduleSnapshot(ctx, access, configRevision, recordID, request)
		if err != nil {
			return err
		}
		if err := requireRecordPlanLivePublication(ctx, access, snapshot.root, snapshot.scheduleFlow); err != nil {
			return err
		}
		if !locked.covers(projectID, snapshot) || snapshot.hash != input.PreviewHash {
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
		return planningbiz.RecordPlanScheduleApplyResult{}, err
	}
	return result, nil
}

func (snapshot recordPlanScheduleSnapshot) plan(ctx context.Context, input planningbiz.RecordPlanScheduleInput) ([]RecordPlanScheduleItem, error) {
	rows := indexBy(snapshot.rows, func(row planningbiz.RecordPlanRow) string { return row.ID })
	if snapshot.containment != nil {
		rowID := (planningmodel.PlanActivityEndpoint{RecordID: snapshot.root.ID, NodeID: snapshot.containment.NodeID}).ID()
		return planRecordNodeContainment(ctx, snapshot.calendar, rows, snapshot.edges, rowID, snapshot.containment.Tasks)
	}
	if change := input.Change; change != nil {
		if snapshot.visibleOnly && rows[change.RowID].ID == "" {
			// A hidden row gets the same answer as one that does not exist.
			return nil, recordActionForbidden()
		}
		if err := requireRecordPlanScheduleChangeOrigin(rows[change.RowID], *change); err != nil {
			return nil, err
		}
		if !snapshot.canReschedule(rows[change.RowID]) {
			return nil, recordActionForbidden()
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
		if row := rows[item.RowID]; item.Changed && !snapshot.canReschedule(row) {
			return nil, forbidden("record_action_forbidden", "这次调整会改动“"+row.Title+"”的日期，当前身份没有权限")
		}
	}
	return items, nil
}

// canReschedule reports whether the caller may move the dates of a row. With a
// complete graph, the administrator check already covers the workflow nodes.
func (snapshot recordPlanScheduleSnapshot) canReschedule(row planningbiz.RecordPlanRow) bool {
	switch row.Kind {
	case "task":
		return row.CanEditTaskDependencies
	case "node":
		return !snapshot.visibleOnly || row.CanEditActivityDependencies
	}
	return true
}

// requireTaskPublication reports in the preview what the apply command would
// refuse, because the plan of a task publishes its dates through a draft.
func (snapshot recordPlanScheduleSnapshot) requireTaskPublication(ctx context.Context, access planAccess, items []RecordPlanScheduleItem) error {
	if access.admin {
		return nil
	}
	rows := indexBy(snapshot.rows, func(row planningbiz.RecordPlanRow) string { return row.ID })
	for _, item := range items {
		if row := rows[item.RowID]; item.Changed && row.Kind == "task" {
			task, err := findRecord(ctx, access.tx, access.tenantID(), access.projectID, row.RecordID)
			if err != nil {
				return err
			}
			if err := requireRecordSchedulePublication(ctx, access, task); err != nil {
				return err
			}
		}
	}
	return nil
}

func (snapshot recordPlanScheduleSnapshot) milestoneScheduleRows() (string, []string, []recordPlanAutoContainmentPair, []recordPlanScheduleEdge) {
	anchorID := (planningmodel.PlanActivityEndpoint{RecordID: snapshot.root.ID, NodeID: snapshot.milestone.NodeID}).ID()
	taskIDs := make([]string, 0, len(snapshot.milestone.Tasks))
	for _, task := range snapshot.milestone.Tasks {
		taskIDs = append(taskIDs, planningmodel.RecordPlanRowID(task.ID))
	}
	var pairs []recordPlanAutoContainmentPair
	if snapshot.autoContainment != nil {
		pairs = snapshot.autoContainment.Pairs
	}
	var otherMilestoneEdges []recordPlanScheduleEdge
	for _, milestone := range snapshot.otherMilestones {
		rowID := (planningmodel.PlanActivityEndpoint{RecordID: snapshot.root.ID, NodeID: milestone.NodeID}).ID()
		for _, task := range milestone.Tasks {
			otherMilestoneEdges = append(otherMilestoneEdges, recordPlanScheduleEdge{From: planningmodel.RecordPlanRowID(task.ID), To: rowID, Kind: planningmodel.TaskDependencyFinishToFinish})
		}
	}
	return anchorID, taskIDs, pairs, otherMilestoneEdges
}

func (snapshot *recordPlanScheduleSnapshot) authorizeRecordPlanSchedule(ctx context.Context, access planAccess) error {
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

func (snapshot recordPlanScheduleSnapshot) autoContainmentNodeIDs(changed map[string]recordPlanScheduleAppliedChange) []string {
	if snapshot.autoContainment == nil {
		return nil
	}
	ids := make([]string, 0, len(snapshot.autoContainment.Pairs))
	for _, pair := range snapshot.autoContainment.Pairs {
		if changed != nil && changed[pair.NodeRowID].RowID == "" && changed[pair.TaskRowID].RowID == "" {
			continue
		}
		endpoint, _ := planningmodel.ParseActivityEndpoint(pair.NodeRowID)
		ids = append(ids, endpoint.NodeID)
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}

func requireRecordPlanScheduleChangeOrigin(row planningbiz.RecordPlanRow, change RecordPlanScheduleChange) error {
	if row.Kind == "task" && !row.CanEditTaskDependencies {
		return recordActionForbidden()
	}
	if change.Schedule != nil && (!row.ScheduleRevision.Valid() || change.ExpectedScheduleRevision != row.ScheduleRevision) {
		return conflict("stale_record_plan_schedule_draft", "工作项或计划表已更新，请重新读取后再预览排期")
	}
	return nil
}

func (snapshot recordPlanScheduleSnapshot) authorizeRecordPlanDurationChange(ctx context.Context, access planAccess, change *RecordPlanScheduleChange) error {
	if change == nil || change.PlannedDuration == nil {
		return nil
	}
	for _, row := range snapshot.rows {
		if row.ID == change.RowID && row.Kind == "node" {
			if row.IsMilestone {
				return planningbiz.Invalid("invalid_record_milestone_schedule", "里程碑只填写截止日")
			}
			return snapshot.requireAutoContainmentAccess(ctx, access, []string{row.NodeID})
		}
	}
	return nil
}
