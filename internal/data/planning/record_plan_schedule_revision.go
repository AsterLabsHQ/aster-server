package planning

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"

	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
)

// Both the ordinary plan and the scheduling scope use this projection. Hash
// the plan once, then bind each proof to its origin. A predecessor can affect
// the requested move even if the target's storage revision has not changed.
func (access planAccess) projectScheduleRevisions(ctx context.Context, rootID string, rows []planningbiz.RecordPlanRow,
	settings PlanSettingsRevision, calendarRevision int64,
) error {
	type activity struct {
		ID, ParentID, Title, Kind     string
		Schedule                      *planningbiz.Schedule
		BaseDuration, PlannedDuration *int
		Milestone                     bool
		Predecessors                  []string
		Tasks                         []planningbiz.TaskDependency
		Activities                    []planningbiz.PlanActivityDependency
	}
	var nodes, tasks []string
	for _, row := range rows {
		switch row.Kind {
		case "node":
			nodes = append(nodes, row.NodeID)
		case "task":
			tasks = append(tasks, row.RecordID)
		}
	}
	bindings, err := loadRecordPlanNodeBindings(ctx, access, rootID, nodes, tasks)
	if err != nil {
		return err
	}
	// settings binds tenant, project, root, member, workflow pin and plan version.
	projection := struct {
		Settings   PlanSettingsRevision
		Calendar   int64
		Activities []activity
		Bindings   *recordPlanAutoContainment
		// A revision of a partial view never matches one of the complete graph.
		VisibleOnly bool `json:",omitempty"`
	}{Settings: settings, Calendar: calendarRevision, Bindings: bindings, VisibleOnly: access.visibleOnly}
	for _, row := range rows {
		if row.Kind != "task" && row.Kind != "node" {
			continue
		}
		projection.Activities = append(projection.Activities, activity{
			ID: row.ID, ParentID: row.ParentID, Title: row.Title, Kind: row.Kind,
			Schedule: row.Schedule, BaseDuration: row.BaseDurationWorkdays, PlannedDuration: row.PlannedDurationWorkdays,
			Milestone: row.IsMilestone, Predecessors: row.PredecessorIDs,
			Tasks: row.TaskDependencies, Activities: row.ActivityDependencies,
		})
	}
	raw, err := json.Marshal(projection)
	if err != nil {
		return err
	}
	plan := sha256.Sum256(raw)
	prefix := "record-plan-schedule:v1:" + hex.EncodeToString(plan[:]) + ":"
	for i, row := range rows {
		if row.Kind == "task" || row.Kind == "node" {
			digest := sha256.Sum256([]byte(prefix + row.ID))
			rows[i].ScheduleRevision = planningmodel.ScheduleRevision(hex.EncodeToString(digest[:]))
		}
	}
	return nil
}

func (snapshot recordPlanScheduleSnapshot) projectScheduleRevisions(ctx context.Context, access planAccess) error {
	pin, err := access.loadRecordPlanSettingsPin(ctx, snapshot.root.ID)
	if err != nil {
		return err
	}
	settings := pin.revision(access, snapshot.root.ID, snapshot.settings.Revision)
	if access.visibleOnly {
		settings = pin.revision(access, snapshot.root.ID, 0)
	}
	// Ordinary GET has already loaded the same ordered, visible edges. Use
	// a single batch for all activities here, including workflow nodes.
	if err := projectPlanActivityDependencies(ctx, access, snapshot.root.ID, snapshot.rows); err != nil {
		return err
	}
	return access.projectScheduleRevisions(ctx, snapshot.root.ID, snapshot.rows, settings, snapshot.calendar.Revision)
}

// projectVisibleScheduleRevisions issues proofs to an editor without authority
// over the complete graph, for the rows whose dates they may change.
func (access planAccess) projectVisibleScheduleRevisions(ctx context.Context, rootID string, rows []planningbiz.RecordPlanRow, calendarRevision int64) error {
	access.visibleOnly = true
	pin, err := access.loadRecordPlanSettingsPin(ctx, rootID)
	if err != nil {
		return err
	}
	visible := planRowsWithVisibleSchedule(rows)
	byID := indexBy(visible, func(row planningbiz.RecordPlanRow) string { return row.ID })
	for i := range visible {
		visible[i].PredecessorIDs = slices.DeleteFunc(slices.Clone(visible[i].PredecessorIDs), func(id string) bool { return byID[id].ID == "" })
	}
	if err := access.projectScheduleRevisions(ctx, rootID, visible, pin.revision(access, rootID, 0), calendarRevision); err != nil {
		return err
	}
	byID = indexBy(visible, func(row planningbiz.RecordPlanRow) string { return row.ID })
	snapshot := recordPlanScheduleSnapshot{visibleOnly: true}
	for i, row := range rows {
		if snapshot.canReschedule(row) {
			rows[i].ScheduleRevision = byID[row.ID].ScheduleRevision
		}
	}
	return nil
}
