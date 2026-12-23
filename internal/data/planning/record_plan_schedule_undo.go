package planning

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"

	"github.com/google/uuid"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	planningtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/planning"
)

// Preserve internal counters in the persisted receipt, never in public responses.
type recordPlanScheduleUndoResult struct {
	planningbiz.RecordPlanScheduleApplyResult
	RootRevision int64 `json:"recordRevision"`
}

func (change recordPlanScheduleAppliedChange) undoItem(row planningbiz.RecordPlanRow) RecordPlanScheduleItem {
	start, finish, estimate := change.Before.Columns()
	item := RecordPlanScheduleItem{
		RowID:    row.ID,
		Changed:  true,
		Schedule: planningbiz.Schedule{StartDate: start, DueDate: finish, EstimateMinutes: estimate},
	}
	if change.PlannedDuration != nil {
		item.PlannedDurationChanged = true
		item.PlannedDurationWorkdays = change.PlannedDuration.Before
	}
	return item
}

type recordPlanScheduleApplicationReceipt struct {
	PlanRevision              *int64                               `json:"planRevision,omitempty"`
	Fence                     string                               `json:"fence"`
	Changes                   []recordPlanScheduleAppliedChange    `json:"changes"`
	ContainNodeID             string                               `json:"containNodeId,omitempty"`
	CheckAutoContainment      bool                                 `json:"checkAutoContainment,omitempty"`
	AutoContainmentNodeIDs    []string                             `json:"autoContainmentNodeIds,omitempty"`
	ChangeContainment         *recordPlanScheduleChangeContainment `json:"changeContainment,omitempty"`
	MilestoneNodeID           string                               `json:"milestoneNodeId,omitempty"`
	MilestoneAuthorityNodeIDs []string                             `json:"milestoneAuthorityNodeIds,omitempty"`
}

func saveRecordPlanScheduleApplication(ctx context.Context, access planAccess, configRevision int64, snapshot recordPlanScheduleSnapshot,
	result planningbiz.RecordPlanScheduleApplyResult, changes []recordPlanScheduleAppliedChange, batch bool) error {
	changed := indexBy(changes, func(change recordPlanScheduleAppliedChange) string { return change.RowID })
	if snapshot.milestone != nil {
		snapshot.milestone = recordPlanScheduleAppliedMilestone(snapshot.milestone, changed)
		snapshot.otherMilestones = slices.Clone(snapshot.otherMilestones)
		for index, milestone := range snapshot.otherMilestones {
			snapshot.otherMilestones[index] = recordPlanScheduleAppliedMilestone(milestone, changed)
		}
	}
	fence, err := snapshot.undoFence(configRevision, changes)
	if err != nil {
		return err
	}
	receipt := recordPlanScheduleApplicationReceipt{
		Changes: changes, Fence: fence,
		CheckAutoContainment: batch, AutoContainmentNodeIDs: snapshot.autoContainmentNodeIDs(changed),
	}
	if snapshot.changeContainment != nil {
		receipt.ChangeContainment = snapshot.changeContainment
		receipt.AutoContainmentNodeIDs = snapshot.autoContainmentNodeIDs(nil)
	}
	if snapshot.containment != nil {
		receipt.ContainNodeID = snapshot.containment.NodeID
	}
	if snapshot.milestone != nil {
		receipt.MilestoneNodeID = snapshot.milestone.NodeID
		receipt.MilestoneAuthorityNodeIDs = snapshot.milestoneAuthorityNodeIDs
	}
	if snapshot.milestone != nil || (!snapshot.visibleOnly && result.PlanRevision != snapshot.settings.Revision) {
		receipt.PlanRevision = &result.PlanRevision
	}
	body, err := json.Marshal(receipt)
	if err != nil {
		return err
	}
	_, err = access.tx.ExecContext(ctx, `INSERT INTO record_plan_schedule_applications
		(tenant_id, project_id, record_id, id, actor_member_id, receipt)
		VALUES ($1, $2, $3, $4, $5, $6)`,
		access.tenantID(), access.projectID, snapshot.root.ID, result.ApplicationID, access.memberID(), string(body))
	return err
}

// UndoRecordPlanSchedule reverts a previously applied single-project schedule atomically and idempotently.
func (s *Service) UndoRecordPlanSchedule(ctx context.Context, actor planningbiz.Actor, projectID, recordID, applicationID string) (planningbiz.RecordPlanScheduleApplyResult, error) {
	ctx = planningtx.WithWriter(ctx, s.Writer())
	id, err := uuid.Parse(applicationID)
	if err != nil || id.String() != applicationID {
		return planningbiz.RecordPlanScheduleApplyResult{}, planningbiz.Invalid("invalid_record_plan_schedule_application", "须提供有效的排期应用标识")
	}
	var result planningbiz.RecordPlanScheduleApplyResult
	err = s.writeRecordPlanSchedule(ctx, actor, projectID, true, func(ctx context.Context, access planAccess, configRevision int64) error {
		receipt, replay, err := loadRecordPlanScheduleApplication(ctx, access, recordID, applicationID)
		if err != nil {
			return err
		}
		if access.visibleOnly && (receipt.CheckAutoContainment || receipt.ContainNodeID != "" || receipt.MilestoneNodeID != "") {
			return completeScheduleAuthorityRequired()
		}
		locked, err := lockRecordPlanSchedule(ctx, access, recordID)
		if err != nil {
			return receipt.scopeLoadError(err)
		}
		request := planningbiz.RecordPlanScheduleInput{ContainNodeID: receipt.ContainNodeID, MilestoneNodeID: receipt.MilestoneNodeID}
		if receipt.CheckAutoContainment {
			request.Direction = "forward"
		}
		if change := receipt.ChangeContainment; change != nil {
			request.Direction = change.Direction
			request.Change = &RecordPlanScheduleChange{RowID: change.RowID}
		}
		snapshot, err := loadRecordPlanScheduleSnapshot(ctx, access, configRevision, recordID, request)
		if err != nil {
			return receipt.scopeLoadError(err)
		}
		if !locked.covers(projectID, snapshot) {
			return staleRecordPlanScheduleApplication()
		}
		if err := requireRecordPlanLivePublication(ctx, access, snapshot.root, snapshot.scheduleFlow); err != nil {
			return err
		}
		changed := indexBy(receipt.Changes, func(change recordPlanScheduleAppliedChange) string { return change.RowID })
		nodeIDs := snapshot.autoContainmentNodeIDs(changed)
		if change := receipt.ChangeContainment; change != nil {
			nodeIDs = snapshot.autoContainmentNodeIDs(nil)
			nodeIDs = append(nodeIDs, snapshot.changeContainment.AuthorityNodeIDs...)
			nodeIDs = append(nodeIDs, change.AuthorityNodeIDs...)
		}
		nodeIDs = append(nodeIDs, receipt.AutoContainmentNodeIDs...)
		if receipt.MilestoneNodeID != "" {
			if err := snapshot.authorizeRecordPlanSchedule(ctx, access); err != nil {
				var domain *errs.Error
				if errors.As(err, &domain) {
					return staleRecordPlanScheduleApplication()
				}
				return err
			}
			nodeIDs = append(nodeIDs, receipt.MilestoneAuthorityNodeIDs...)
		}
		if err := snapshot.requireAutoContainmentAccess(ctx, access, nodeIDs); err != nil {
			var domain *errs.Error
			if errors.As(err, &domain) && domain.Code == "record_plan_schedule_incomplete_scope" {
				return staleRecordPlanScheduleApplication()
			}
			return err
		}
		rows := indexBy(snapshot.rows, func(row planningbiz.RecordPlanRow) string { return row.ID })
		for _, change := range receipt.Changes {
			row, active := rows[change.RowID]
			if !active {
				return staleRecordPlanScheduleApplication()
			}
			if !snapshot.canReschedule(row) {
				return recordActionForbidden()
			}
			if change.PlannedDuration != nil && row.Kind == "node" {
				if err := snapshot.requireAutoContainmentAccess(ctx, access, []string{row.NodeID}); err != nil {
					return receipt.scopeLoadError(err)
				}
			}
		}
		if replay != nil {
			result = *replay
			return nil
		}
		items, err := snapshot.undoItems(configRevision, receipt, rows)
		if err != nil {
			return err
		}
		undone, err := applyRecordPlanSchedule(ctx, access, configRevision, snapshot, items)
		if err != nil {
			return err
		}
		result = undone.RecordPlanScheduleApplyResult
		body, err := json.Marshal(recordPlanScheduleUndoResult{result, result.RecordRevision})
		if err != nil {
			return err
		}
		_, err = access.tx.ExecContext(ctx, `UPDATE record_plan_schedule_applications SET undo_result = $5, undone_at = now()
			WHERE tenant_id = $1 AND project_id = $2 AND record_id = $3 AND id = $4`,
			access.tenantID(), projectID, recordID, applicationID, string(body))
		return err
	})
	if err != nil {
		return planningbiz.RecordPlanScheduleApplyResult{}, err
	}
	return result, nil
}

func (receipt recordPlanScheduleApplicationReceipt) scopeLoadError(err error) error {
	var domain *errs.Error
	if !errors.As(err, &domain) {
		return err
	}
	switch domain.Code {
	case "record_plan_schedule_incomplete_scope", "record_node_task_not_found", "invalid_record_milestone_schedule":
		if receipt.ContainNodeID != "" || len(receipt.AutoContainmentNodeIDs) > 0 || receipt.MilestoneNodeID != "" || receipt.ChangeContainment != nil {
			return staleRecordPlanScheduleApplication()
		}
	case "invalid_record_plan_schedule", "record_plan_schedule_incomplete", "record_plan_schedule_cycle", "invalid_record_milestone_date_rule":
		if receipt.ChangeContainment != nil {
			return staleRecordPlanScheduleApplication()
		}
	}
	return err
}

func loadRecordPlanScheduleApplication(ctx context.Context, access planAccess, recordID, applicationID string) (recordPlanScheduleApplicationReceipt, *planningbiz.RecordPlanScheduleApplyResult, error) {
	var receipt recordPlanScheduleApplicationReceipt
	var body, result []byte
	err := access.tx.QueryRowContext(ctx, `SELECT receipt, undo_result FROM record_plan_schedule_applications
		WHERE tenant_id = $1 AND project_id = $2 AND record_id = $3 AND id = $4
			AND actor_member_id = $5 FOR UPDATE`,
		access.tenantID(), access.projectID, recordID, applicationID, access.memberID()).Scan(&body, &result)
	if errors.Is(err, sql.ErrNoRows) {
		return receipt, nil, planningbiz.Missing("record_plan_schedule_application_not_found", "找不到可撤回的排期应用")
	}
	if err != nil {
		return receipt, nil, err
	}
	if err := json.Unmarshal(body, &receipt); err != nil {
		return receipt, nil, err
	}
	if len(result) == 0 {
		return receipt, nil, nil
	}
	var replay recordPlanScheduleUndoResult
	if err := json.Unmarshal(result, &replay); err != nil {
		return receipt, nil, err
	}
	replay.RecordRevision = replay.RootRevision
	return receipt, &replay.RecordPlanScheduleApplyResult, nil
}

func (snapshot recordPlanScheduleSnapshot) undoItems(configRevision int64, receipt recordPlanScheduleApplicationReceipt, rows map[string]planningbiz.RecordPlanRow) ([]RecordPlanScheduleItem, error) {
	if receipt.PlanRevision != nil && *receipt.PlanRevision != snapshot.settings.Revision {
		return nil, staleRecordPlanScheduleApplication()
	}
	fence, err := snapshot.undoFence(configRevision, receipt.Changes)
	if err != nil {
		return nil, err
	}
	if receipt.Fence != fence {
		return nil, staleRecordPlanScheduleApplication()
	}
	items := make([]RecordPlanScheduleItem, 0, len(receipt.Changes))
	for _, change := range receipt.Changes {
		row := rows[change.RowID]
		if (row.Kind == "task" && row.RecordRevision != change.RecordRevision) || !row.Schedule.Equal(change.After) ||
			!equalRecordPlanDuration(row.PlannedDurationWorkdays, change.PlannedDurationAfter) {
			return nil, staleRecordPlanScheduleApplication()
		}
		items = append(items, change.undoItem(row))
	}
	return items, nil
}

func (snapshot recordPlanScheduleSnapshot) undoFence(configRevision int64, changes []recordPlanScheduleAppliedChange) (string, error) {
	changed := indexBy(changes, func(change recordPlanScheduleAppliedChange) string { return change.RowID })
	rows := indexBy(snapshot.rows, func(row planningbiz.RecordPlanRow) string { return row.ID })
	type incidentFence struct {
		Edge         recordPlanScheduleEdge
		BoundaryDate string
	}
	var incident []incidentFence
	for _, edge := range snapshot.edges {
		_, fromChanged := changed[edge.From]
		_, toChanged := changed[edge.To]
		if !fromChanged && !toChanged {
			continue
		}
		entry := incidentFence{Edge: edge}
		constraint, valid := edge.constraint()
		if !valid {
			return "", staleRecordPlanScheduleApplication()
		}
		if !fromChanged {
			entry.BoundaryDate = recordPlanScheduleRowBoundaryDate(rows[edge.From], constraint.sourceDate)
		}
		if !toChanged {
			entry.BoundaryDate = recordPlanScheduleRowBoundaryDate(rows[edge.To], constraint.targetDate)
		}
		incident = append(incident, entry)
	}
	data, err := json.Marshal(struct {
		ConfigRevision   int64
		CalendarRevision int64
		Holidays         *scheduleHolidayFingerprint `json:",omitempty"`
		Incident         []incidentFence
		Containment      *recordPlanNodeContainment          `json:",omitempty"`
		AutoContainment  *recordPlanAutoContainmentUndoFence `json:",omitempty"`
		Milestone        *recordPlanMilestoneUndoFence       `json:",omitempty"`
		OtherMilestones  []recordPlanMilestoneUndoFence      `json:",omitempty"`
	}{
		configRevision, snapshot.calendar.Revision, scheduleHolidayContent(snapshot.calendar.Holidays),
		incident, snapshot.containment, snapshot.autoContainmentUndoFence(rows, changed),
		snapshot.milestoneUndoFence(rows), snapshot.milestoneBoundaryUndoFences(rows),
	})
	if err != nil {
		return "", err
	}
	hash := sha256.Sum256(data)
	return hex.EncodeToString(hash[:]), nil
}

type recordPlanMilestoneUndoFence struct {
	DueDate    string
	Membership *recordPlanNodeContainment
}

func (snapshot recordPlanScheduleSnapshot) milestoneUndoFence(rows map[string]planningbiz.RecordPlanRow) *recordPlanMilestoneUndoFence {
	if snapshot.milestone == nil {
		return nil
	}
	anchor := (planningmodel.PlanActivityEndpoint{RecordID: snapshot.root.ID, NodeID: snapshot.milestone.NodeID}).ID()
	return &recordPlanMilestoneUndoFence{
		DueDate: recordPlanScheduleRowBoundaryDate(rows[anchor], "finish"), Membership: snapshot.milestone,
	}
}

func (snapshot recordPlanScheduleSnapshot) milestoneBoundaryUndoFences(rows map[string]planningbiz.RecordPlanRow) []recordPlanMilestoneUndoFence {
	var result []recordPlanMilestoneUndoFence
	for _, milestone := range snapshot.otherMilestones {
		membership := *milestone
		membership.Tasks = nil
		for _, task := range milestone.Tasks {
			if snapshot.milestoneBoundaryTasks[planningmodel.RecordPlanRowID(task.ID)] {
				membership.Tasks = append(membership.Tasks, task)
			}
		}
		if len(membership.Tasks) == 0 {
			continue
		}
		rowID := (planningmodel.PlanActivityEndpoint{RecordID: snapshot.root.ID, NodeID: milestone.NodeID}).ID()
		result = append(result, recordPlanMilestoneUndoFence{
			DueDate: recordPlanScheduleRowBoundaryDate(rows[rowID], "finish"), Membership: &membership,
		})
	}
	return result
}

func recordPlanScheduleAppliedMilestone(milestone *recordPlanNodeContainment, changed map[string]recordPlanScheduleAppliedChange) *recordPlanNodeContainment {
	applied := *milestone
	applied.Tasks = slices.Clone(milestone.Tasks)
	for i := range applied.Tasks {
		task := &applied.Tasks[i]
		if change, exists := changed[planningmodel.RecordPlanRowID(task.ID)]; exists {
			task.StartDate, task.DueDate, _ = change.After.Columns()
			task.Revision = change.RecordRevision
		}
	}
	return &applied
}

type recordPlanAutoContainmentUndoPair struct {
	recordPlanAutoContainmentPair
	NodeStart, NodeDue string
	TaskStart, TaskDue string
	TaskRevision       int64
}

type recordPlanAutoContainmentUndoFence struct {
	WorkflowID                      string
	WorkflowRevision, WorkflowEpoch int64
	Pairs                           []recordPlanAutoContainmentUndoPair
}

func (snapshot recordPlanScheduleSnapshot) autoContainmentUndoFence(rows map[string]planningbiz.RecordPlanRow,
	changed map[string]recordPlanScheduleAppliedChange) *recordPlanAutoContainmentUndoFence {
	links := snapshot.autoContainment
	if links == nil {
		return nil
	}
	fence := recordPlanAutoContainmentUndoFence{
		WorkflowID: links.WorkflowID, WorkflowRevision: links.WorkflowRevision, WorkflowEpoch: links.WorkflowEpoch,
	}
	for _, pair := range links.Pairs {
		_, nodeChanged := changed[pair.NodeRowID]
		taskChange, taskChanged := changed[pair.TaskRowID]
		if !nodeChanged && !taskChanged && snapshot.changeContainment == nil {
			continue
		}
		entry := recordPlanAutoContainmentUndoPair{recordPlanAutoContainmentPair: pair}
		if !nodeChanged {
			entry.NodeStart, entry.NodeDue, _ = rows[pair.NodeRowID].Schedule.Columns()
		}
		if taskChanged {
			entry.TaskRevision = taskChange.RecordRevision
		} else {
			task := rows[pair.TaskRowID]
			entry.TaskStart, entry.TaskDue, _ = task.Schedule.Columns()
			entry.TaskRevision = task.RecordRevision
		}
		fence.Pairs = append(fence.Pairs, entry)
	}
	if len(fence.Pairs) == 0 {
		return nil
	}
	return &fence
}

func staleRecordPlanScheduleApplication() error {
	return conflict("stale_record_plan_schedule_application", "排期、依赖或日历已更新，无法撤回这次排期")
}
