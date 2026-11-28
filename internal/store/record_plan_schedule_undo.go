package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"

	"github.com/google/uuid"
)

type recordPlanScheduleAppliedChange struct {
	RowID                string                     `json:"rowId"`
	Before               *Schedule                  `json:"before"`
	After                *Schedule                  `json:"after"`
	RecordRevision       int64                      `json:"recordRevision,omitempty"`
	PlannedDuration      *recordPlanAppliedDuration `json:"plannedDuration,omitempty"`
	PlannedDurationAfter *int                       `json:"plannedDurationAfter,omitempty"`
}

func (change recordPlanScheduleAppliedChange) undoItem(row RecordPlanRow) RecordPlanScheduleItem {
	start, finish, estimate := change.Before.columns()
	item := RecordPlanScheduleItem{RowID: row.ID, Changed: true,
		Schedule: Schedule{StartDate: start, DueDate: finish, EstimateMinutes: estimate}}
	if change.PlannedDuration != nil {
		item.PlannedDurationChanged = true
		item.PlannedDurationWorkdays = change.PlannedDuration.Before
	}
	return item
}

type recordPlanScheduleChangeContainment struct {
	RowID            string   `json:"rowId"`
	Direction        string   `json:"direction"`
	AuthorityNodeIDs []string `json:"authorityNodeIds,omitempty"`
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

func saveRecordPlanScheduleApplication(ctx context.Context, access recordAccess, configRevision int64, snapshot recordPlanScheduleSnapshot,
	result RecordPlanScheduleApplyResult, changes []recordPlanScheduleAppliedChange, batch bool) error {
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
	receipt := recordPlanScheduleApplicationReceipt{Changes: changes, Fence: fence,
		CheckAutoContainment: batch, AutoContainmentNodeIDs: snapshot.autoContainmentNodeIDs(changed)}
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
	// A milestone anchors the application even when it only changes task rows.
	// Retain the plan revision to detect a date change followed by a reversion.
	if snapshot.milestone != nil || result.PlanRevision != snapshot.settings.Revision {
		receipt.PlanRevision = &result.PlanRevision
	}
	body, err := json.Marshal(receipt)
	if err != nil {
		return err
	}
	actor := access.actor
	_, err = access.tx.ExecContext(ctx, `INSERT INTO record_plan_schedule_applications
		(tenant_id, project_id, record_id, id, actor_member_id, actor_app_id, actor_installation_id, receipt)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		actor.TenantID, access.projectID, snapshot.root.ID, result.ApplicationID,
		actor.MemberID, actor.AppID, actor.InstallationID, string(body))
	return err
}

func (s *Store) UndoRecordPlanSchedule(ctx context.Context, actor Principal, projectID, recordID, applicationID string) (RecordPlanScheduleApplyResult, error) {
	id, err := uuid.Parse(applicationID)
	if err != nil || id.String() != applicationID {
		return RecordPlanScheduleApplyResult{}, invalid("invalid_record_plan_schedule_application", "须提供有效的排期应用标识")
	}
	var result RecordPlanScheduleApplyResult
	err = s.writeProjectWithTenantGuard(ctx, actor, projectID, ApplicationScopeWorkItemsWrite, true, func(tx *sql.Tx, configRevision int64) error {
		access, err := loadRecordWriteAccess(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		receipt, replay, err := loadRecordPlanScheduleApplication(ctx, access, recordID, applicationID)
		if err != nil {
			return err
		}
		request := RecordPlanScheduleInput{ContainNodeID: receipt.ContainNodeID, MilestoneNodeID: receipt.MilestoneNodeID}
		if receipt.CheckAutoContainment {
			// A batch receipt fences the same pairs in either direction.
			request.Direction = "forward"
		}
		if change := receipt.ChangeContainment; change != nil {
			// Only the directed scope is needed to verify the receipt. Do not
			// replay the original edit against the post-application dates.
			request.Direction = change.Direction
			request.Change = &RecordPlanScheduleChange{RowID: change.RowID}
		}
		snapshot, err := loadRecordPlanScheduleSnapshot(ctx, access, configRevision, recordID, request)
		if err != nil {
			return receipt.scopeLoadError(err)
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
				var domain *Error
				if errors.As(err, &domain) {
					return staleRecordPlanScheduleApplication()
				}
				return err
			}
			nodeIDs = append(nodeIDs, receipt.MilestoneAuthorityNodeIDs...)
		}
		if err := snapshot.requireAutoContainmentAccess(ctx, access, nodeIDs); err != nil {
			var domain *Error
			if errors.As(err, &domain) && domain.Code == "record_plan_schedule_incomplete_scope" {
				return staleRecordPlanScheduleApplication()
			}
			return err
		}
		rows := indexBy(snapshot.rows, func(row RecordPlanRow) string { return row.ID })
		for _, change := range receipt.Changes {
			row, active := rows[change.RowID]
			if !active {
				return staleRecordPlanScheduleApplication()
			}
			if row.Kind == "task" && !row.CanEditTaskDependencies {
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
		body, err := json.Marshal(result)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE record_plan_schedule_applications SET undo_result = $5, undone_at = now()
			WHERE tenant_id = $1 AND project_id = $2 AND record_id = $3 AND id = $4`,
			actor.TenantID, projectID, recordID, applicationID, string(body))
		return err
	})
	if err != nil {
		return RecordPlanScheduleApplyResult{}, err
	}
	return result, nil
}

func (receipt recordPlanScheduleApplicationReceipt) scopeLoadError(err error) error {
	var domain *Error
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

func loadRecordPlanScheduleApplication(ctx context.Context, access recordAccess, recordID, applicationID string) (recordPlanScheduleApplicationReceipt, *RecordPlanScheduleApplyResult, error) {
	var receipt recordPlanScheduleApplicationReceipt
	actor := access.actor
	var body, result []byte
	err := access.tx.QueryRowContext(ctx, `SELECT receipt, undo_result FROM record_plan_schedule_applications
		WHERE tenant_id = $1 AND project_id = $2 AND record_id = $3 AND id = $4
			AND actor_member_id = $5 AND actor_app_id = $6 AND actor_installation_id = $7`,
		actor.TenantID, access.projectID, recordID, applicationID, actor.MemberID, actor.AppID, actor.InstallationID).Scan(&body, &result)
	if errors.Is(err, sql.ErrNoRows) {
		return receipt, nil, missing("record_plan_schedule_application_not_found", "找不到可撤回的排期应用")
	}
	if err != nil {
		return receipt, nil, err
	}
	if err := json.Unmarshal(body, &receipt); err != nil {
		return receipt, nil, err
	}
	var replay *RecordPlanScheduleApplyResult
	if len(result) > 0 {
		if err := json.Unmarshal(result, &replay); err != nil {
			return receipt, nil, err
		}
	}
	return receipt, replay, nil
}

func (snapshot recordPlanScheduleSnapshot) undoItems(configRevision int64, receipt recordPlanScheduleApplicationReceipt, rows map[string]RecordPlanRow) ([]RecordPlanScheduleItem, error) {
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
		// Node schedules share a guarded plan revision. Tasks use their own revision.
		if (row.Kind == "task" && row.RecordRevision != change.RecordRevision) || !row.Schedule.equal(change.After) ||
			!equalRecordPlanDuration(row.PlannedDurationWorkdays, change.PlannedDurationAfter) {
			return nil, staleRecordPlanScheduleApplication()
		}
		items = append(items, change.undoItem(row))
	}
	return items, nil
}

func (snapshot recordPlanScheduleSnapshot) undoFence(configRevision int64, changes []recordPlanScheduleAppliedChange) (string, error) {
	changed := indexBy(changes, func(change recordPlanScheduleAppliedChange) string { return change.RowID })
	rows := indexBy(snapshot.rows, func(row RecordPlanRow) string { return row.ID })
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
	// Reverting these exact dates is safe while the surrounding constraints
	// still refer to the same endpoints and dates. Unrelated rows and titles
	// need not match their prior revisions.
	data, err := json.Marshal(struct {
		ConfigRevision   int64
		CalendarRevision int64
		Incident         []incidentFence
		Containment      *recordPlanNodeContainment          `json:",omitempty"`
		AutoContainment  *recordPlanAutoContainmentUndoFence `json:",omitempty"`
		Milestone        *recordPlanMilestoneUndoFence       `json:",omitempty"`
		OtherMilestones  []recordPlanMilestoneUndoFence      `json:",omitempty"`
	}{configRevision, snapshot.calendar.Revision, incident, snapshot.containment, snapshot.autoContainmentUndoFence(rows, changed),
		snapshot.milestoneUndoFence(rows), snapshot.milestoneBoundaryUndoFences(rows)})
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

func (snapshot recordPlanScheduleSnapshot) milestoneUndoFence(rows map[string]RecordPlanRow) *recordPlanMilestoneUndoFence {
	if snapshot.milestone == nil {
		return nil
	}
	anchor := (planActivityEndpoint{recordID: snapshot.root.ID, nodeID: snapshot.milestone.NodeID}).id()
	return &recordPlanMilestoneUndoFence{
		DueDate: recordPlanScheduleRowBoundaryDate(rows[anchor], "finish"), Membership: snapshot.milestone,
	}
}

func (snapshot recordPlanScheduleSnapshot) milestoneBoundaryUndoFences(rows map[string]RecordPlanRow) []recordPlanMilestoneUndoFence {
	var result []recordPlanMilestoneUndoFence
	for _, milestone := range snapshot.otherMilestones {
		membership := *milestone
		membership.Tasks = nil
		for _, task := range milestone.Tasks {
			if snapshot.milestoneBoundaryTasks[recordPlanRowID(task.ID)] {
				membership.Tasks = append(membership.Tasks, task)
			}
		}
		if len(membership.Tasks) == 0 {
			continue
		}
		rowID := (planActivityEndpoint{recordID: snapshot.root.ID, nodeID: milestone.NodeID}).id()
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
		if change, exists := changed[recordPlanRowID(task.ID)]; exists {
			task.StartDate, task.DueDate, _ = change.After.columns()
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

func (snapshot recordPlanScheduleSnapshot) autoContainmentUndoFence(rows map[string]RecordPlanRow,
	changed map[string]recordPlanScheduleAppliedChange) *recordPlanAutoContainmentUndoFence {
	links := snapshot.autoContainment
	if links == nil {
		return nil
	}
	fence := recordPlanAutoContainmentUndoFence{WorkflowID: links.WorkflowID,
		WorkflowRevision: links.WorkflowRevision, WorkflowEpoch: links.WorkflowEpoch}
	for _, pair := range links.Pairs {
		_, nodeChanged := changed[pair.NodeRowID]
		taskChange, taskChanged := changed[pair.TaskRowID]
		if !nodeChanged && !taskChanged && snapshot.changeContainment == nil {
			continue
		}
		entry := recordPlanAutoContainmentUndoPair{recordPlanAutoContainmentPair: pair}
		if !nodeChanged {
			entry.NodeStart, entry.NodeDue, _ = rows[pair.NodeRowID].Schedule.columns()
		}
		if taskChanged {
			entry.TaskRevision = taskChange.RecordRevision
		} else {
			task := rows[pair.TaskRowID]
			entry.TaskStart, entry.TaskDue, _ = task.Schedule.columns()
			entry.TaskRevision = task.RecordRevision
		}
		fence.Pairs = append(fence.Pairs, entry)
	}
	if len(fence.Pairs) == 0 {
		return nil
	}
	return &fence
}

func recordPlanScheduleBoundaryDate(schedule *Schedule, field string) string {
	start, finish, _ := schedule.columns()
	if field == "finish" {
		return finish
	}
	return start
}

func recordPlanScheduleRowBoundaryDate(row RecordPlanRow, field string) string {
	if row.IsMilestone {
		field = "finish"
	}
	return recordPlanScheduleBoundaryDate(row.Schedule, field)
}

func staleRecordPlanScheduleApplication() error {
	return conflict("stale_record_plan_schedule_application", "排期、依赖或日历已更新，无法撤回这次排期")
}
