package planning

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"

	"ones.local/backend/internal/planningkit"
	"ones.local/backend/internal/platform/errs"
	"ones.local/backend/internal/workitemkit"
)

const recordPlanScheduleAlgorithmVersion = 7

type recordPlanScheduleSnapshot struct {
	root                 workitemkit.Record
	settings             RecordPlanSettings
	calendar             TenantWorkCalendar
	rows                 []RecordPlanRow
	edges                []recordPlanScheduleEdge
	containment          *recordPlanNodeContainment
	autoContainment      *recordPlanAutoContainment
	milestone            *recordPlanNodeContainment
	otherMilestones      []*recordPlanNodeContainment
	scheduleFlow         *workitemkit.RecordFlowSnapshot
	scheduleParticipants map[string]bool
	hash                 string
}

type recordPlanScheduleAppliedChange struct {
	RowID                string                     `json:"rowId"`
	RecordRevision       int64                      `json:"recordRevision,omitempty"`
	Before               *Schedule                  `json:"before,omitempty"`
	After                *Schedule                  `json:"after,omitempty"`
	PlannedDuration      *RecordPlanAppliedDuration `json:"plannedDuration,omitempty"`
	PlannedDurationAfter *int                       `json:"plannedDurationAfter,omitempty"`
}

type recordPlanScheduleWriteResult struct {
	RecordPlanScheduleApplyResult
	changes []recordPlanScheduleAppliedChange
}

func completeScheduleAuthorityRequired() error {
	return &errs.Error{
		Status:  403,
		Code:    "record_plan_schedule_authority_required",
		Message: "完整排期需要当前租户管理员及相关项目的直接管理员权限",
	}
}

func authorizePlanTopologyForCommand(ctx context.Context, tx *sql.Tx, actor Actor, write bool, denied error) (context.Context, error) {
	topology, err := authorizePlanTopology(ctx, tx, actor, write)
	var problem *errs.Error
	if errors.As(err, &problem) && problem.Code == "record_plan_topology_admin_required" {
		return ctx, denied
	}
	return topology, err
}

func requireCompleteScheduleProjectAdmin(ctx context.Context, tx *sql.Tx, actor Actor, projectID string, lock bool) (int64, error) {
	return requireCompleteProjectAdmin(ctx, tx, actor, projectID, lock, completeScheduleAuthorityRequired())
}

func completeScheduleProjectRevisions(ctx context.Context, tx *sql.Tx, actor Actor, projects []string, write bool) (map[string]int64, error) {
	ordered := slices.Clone(projects)
	slices.Sort(ordered)
	revisions := make(map[string]int64, len(ordered))
	for _, projectID := range slices.Compact(ordered) {
		revision, err := requireCompleteScheduleProjectAdmin(ctx, tx, actor, projectID, write)
		if err != nil {
			return nil, err
		}
		revisions[projectID] = revision
	}
	return revisions, nil
}

func (s *Service) writePlanTopologyProject(ctx context.Context, actor Actor, projectID string, denied error,
	command func(context.Context, planAccess, int64) error,
) error {
	return s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		txCtx, err := authorizePlanTopologyForCommand(ctx, tx, actor, true, denied)
		if err != nil {
			return err
		}
		revision, err := requireCompleteProjectAdmin(txCtx, tx, actor, projectID, true, denied)
		if err != nil {
			return err
		}
		access := newPlanAccess(tx, actor, projectID, s.workItemWriter(), s.projectEvents)
		access.admin, access.writing = true, true
		return command(txCtx, access, revision)
	})
}

func lockCrossProjectWriteProjects(ctx context.Context, tx *sql.Tx, actor Actor, projects []string) (map[string]int64, error) {
	if automationExecutionForActor(ctx, actor) != nil {
		return nil, applicationOperationForbidden()
	}
	if err := lockTenantDirectoryTx(ctx, tx, actor.TenantID(), false); err != nil {
		return nil, err
	}
	projectIDs := slices.Clone(projects)
	slices.Sort(projectIDs)
	projectIDs = slices.Compact(projectIDs)
	if actor.IsApplication() {
		qRows, qErr := tx.QueryContext(ctx, `SELECT p.id FROM projects p JOIN application_project_grants g
			ON (g.tenant_id,g.project_id) = (p.tenant_id,p.id)
			WHERE p.tenant_id = $1 AND p.id = ANY($2::text[]) AND g.installation_id = $3 AND project_scope_is_active(p.tenant_id,p.id)
			ORDER BY p.id COLLATE "C" FOR UPDATE OF p`, actor.TenantID(), projectIDs, actor.InstallationID())
		ids, err := scanRows(qRows, qErr, func(row scanner) (string, error) {
			var id string
			err := row.Scan(&id)
			return id, err
		})
		if err != nil {
			return nil, err
		}
		if len(ids) != len(projectIDs) {
			return nil, missing("project_not_found", "项目不存在或无法访问")
		}
	}
	revisions := make(map[string]int64, len(projectIDs))
	for _, id := range projectIDs {
		revision, err := projectRevisionForScope(ctx, tx, actor, id, applicationScopeWorkItemsWrite, true)
		if err != nil {
			return nil, err
		}
		if revision == 0 {
			return nil, conflict("project_unpublished", "项目配置尚未发布")
		}
		revisions[id] = revision
	}
	return revisions, nil
}

func lockCrossSpaceLinkProjects(ctx context.Context, tx *sql.Tx, actor Actor, projects ...string) error {
	_, err := lockCrossProjectWriteProjects(ctx, tx, actor, projects)
	var domain *errs.Error
	if actor.IsApplication() && errors.As(err, &domain) && domain.Code == "project_not_found" {
		return missing("cross_space_link_not_found", "跨空间关联不存在或无法访问")
	}
	return err
}

func loadRecordPlanScheduleSnapshot(ctx context.Context, access planAccess, configRevision int64, rootID string, input RecordPlanScheduleInput) (recordPlanScheduleSnapshot, error) {
	if err := requirePlanTopology(ctx, access.tx, access.tenantID()); err != nil {
		return recordPlanScheduleSnapshot{}, err
	}
	autoContainment := input.MilestoneNodeID != "" || ((input.Direction == "forward" || input.Direction == "backward") && input.Change == nil && input.ContainNodeID == "")
	snapshot, err := loadRecordPlanSchedulePartWithContainment(ctx, access, rootID, autoContainment)
	if err != nil {
		return recordPlanScheduleSnapshot{}, err
	}
	if err := requireRecordPlanScheduleEdgeScope(snapshot.rows, snapshot.edges); err != nil {
		return recordPlanScheduleSnapshot{}, err
	}
	var scope crossProjectScheduleCoordinates
	scope.addRows(access.projectID, snapshot.rows)
	linked, err := hasCrossProjectPlanScheduleLinks(ctx, access, scope)
	if err != nil {
		return recordPlanScheduleSnapshot{}, err
	}
	if linked {
		return recordPlanScheduleSnapshot{}, incompleteRecordPlanScheduleScope()
	}
	snapshot.calendar, err = loadTenantWorkCalendarTx(ctx, access.tx, access.tenantID())
	if err != nil {
		return recordPlanScheduleSnapshot{}, err
	}
	snapshot.hash, err = snapshot.previewHash(access, configRevision, input)
	return snapshot, err
}

func loadRecordPlanSchedulePart(ctx context.Context, access planAccess, rootID string) (recordPlanScheduleSnapshot, error) {
	return loadRecordPlanSchedulePartWithContainment(ctx, access, rootID, false)
}

func loadRecordPlanSchedulePartWithContainment(ctx context.Context, access planAccess, rootID string, autoContainment bool) (recordPlanScheduleSnapshot, error) {
	snapshot, flow, err := loadRecordPlanSchedulePartRows(ctx, access, rootID)
	if err != nil {
		return recordPlanScheduleSnapshot{}, err
	}
	if err := projectRecordPlanTaskEditAccess(ctx, access, snapshot.rows, false); err != nil {
		return recordPlanScheduleSnapshot{}, err
	}
	edges, linked, err := loadIncidentRecordPlanScheduleEdges(ctx, access, rootID, snapshot.rows)
	if err != nil {
		return recordPlanScheduleSnapshot{}, err
	}
	rules, err := loadEffectiveRecordPlanDateRules(ctx, access.tx, access.tenantID(), access.projectID, rootID, flow, snapshot.settings.DateRules)
	if err != nil {
		return recordPlanScheduleSnapshot{}, err
	}
	snapshot.scheduleFlow = flow
	snapshot.scheduleParticipants = recordPlanScheduleParticipants(linked, rules)
	snapshot.edges, err = appendRecordPlanRuleEdges(edges, snapshot.rows, rules)
	if err != nil {
		return recordPlanScheduleSnapshot{}, err
	}
	if autoContainment {
		snapshot.autoContainment, err = loadRecordPlanAutoContainmentWithParticipants(ctx, access, rootID, flow, snapshot.rows, snapshot.scheduleParticipants)
		if err != nil {
			return recordPlanScheduleSnapshot{}, err
		}
	}
	return snapshot, nil
}

func loadRecordPlanSchedulePartRows(ctx context.Context, access planAccess, rootID string) (recordPlanScheduleSnapshot, *workitemkit.RecordFlowSnapshot, error) {
	root, err := requireRecordPlanScheduleRoot(ctx, access, rootID)
	if err != nil {
		return recordPlanScheduleSnapshot{}, nil, err
	}
	settings, err := loadRecordPlanSettings(ctx, access.tx, access.tenantID(), access.projectID, rootID)
	if err != nil {
		return recordPlanScheduleSnapshot{}, nil, err
	}
	rows, flow, err := loadCompleteRecordPlanScheduleRows(ctx, access, root, settings)
	if err != nil {
		return recordPlanScheduleSnapshot{}, nil, err
	}
	return recordPlanScheduleSnapshot{root: root, settings: settings, rows: rows}, flow, nil
}

func recordPlanScheduleChangeStep(direction string) int {
	if direction == "backward" {
		return -1
	}
	return 1
}

func requireRecordPlanScheduleEdgeScope(rows []RecordPlanRow, edges []recordPlanScheduleEdge) error {
	byID := indexBy(rows, func(row RecordPlanRow) string { return row.ID })
	for _, edge := range edges {
		_, fromInside := byID[edge.From]
		_, toInside := byID[edge.To]
		if !fromInside || !toInside {
			return incompleteRecordPlanScheduleScope()
		}
	}
	return nil
}

func (snapshot recordPlanScheduleSnapshot) requireAutoContainmentAccess(ctx context.Context, access planAccess, ids []string) error {
	slices.Sort(ids)
	for _, nodeID := range slices.Compact(ids) {
		if err := validateRecordTaskOwnerNode(ctx, access, snapshot.root, nodeID, false); err != nil {
			var domain *errs.Error
			if errors.As(err, &domain) && domain.Code == "record_node_task_not_found" {
				return incompleteRecordPlanScheduleScope()
			}
			return err
		}
	}
	return nil
}

func validateRecordPlanMilestoneTaskChanges(ctx context.Context, access planAccess, rows []RecordPlanRow, items []RecordPlanScheduleItem) error {
	byID := indexBy(rows, func(row RecordPlanRow) string { return row.ID })
	dueByTaskID := make(map[string]string)
	for _, item := range items {
		if row := byID[item.RowID]; row.Kind == "task" && item.Changed && item.Schedule.DueDate != "" {
			dueByTaskID[row.RecordID] = item.Schedule.DueDate
		}
	}
	return validateRecordMilestoneTaskDates(ctx, access, dueByTaskID)
}

func applyRecordPlanSchedule(ctx context.Context, access planAccess, configRevision int64, snapshot recordPlanScheduleSnapshot, items []RecordPlanScheduleItem) (recordPlanScheduleWriteResult, error) {
	result := recordPlanScheduleWriteResult{RecordPlanScheduleApplyResult: RecordPlanScheduleApplyResult{
		CalendarRevision: snapshot.calendar.Revision,
		RecordRevision:   snapshot.root.Revision,
		PlanRevision:     snapshot.settings.Revision,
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
			scheduleUnchanged := row.Schedule.Equal(nextSchedule)
			if scheduleUnchanged && row.Kind == "task" && !access.admin {
				task, err := findRecord(ctx, access.tx, access.tenantID(), access.projectID, row.RecordID)
				if err != nil {
					return recordPlanScheduleWriteResult{}, err
				}
				if err := requireRecordSchedulePublication(ctx, access, task); err != nil {
					return recordPlanScheduleWriteResult{}, err
				}
			}
			if err := saveRecordPlanPlannedDuration(ctx, access.tx, access.tenantID(), access.projectID, row.RecordID, row.NodeID, item.PlannedDurationWorkdays); err != nil {
				return recordPlanScheduleWriteResult{}, err
			}
			durationModified = true
			change.PlannedDuration = &RecordPlanAppliedDuration{Before: row.PlannedDurationWorkdays}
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
		pipeline, err := access.requireWorkItemPipeline()
		if err != nil {
			return recordPlanScheduleWriteResult{}, err
		}
		updated, err := pipeline.UpdateRecordTx(ctx, access.tx, workitemkit.UpdateRecordTxRequest{
			Access:         access.workItemAccess(),
			ConfigRevision: configRevision,
			RecordID:       row.RecordID,
			Input: workitemkit.UpdateRecordTxInput{
				Revision: row.RecordRevision,
				Schedule: workItemSchedule(&item.Schedule),
			},
		})
		if err != nil {
			return recordPlanScheduleWriteResult{}, err
		}
		change.After = planSchedule(updated.Schedule)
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
	var err error
	settings, err = planningkit.NormalizeRecordPlanSettings(settings)
	if err != nil {
		return recordPlanScheduleWriteResult{}, err
	}
	settings.Revision++
	if err := insertRecordPlanRevision(ctx, access, snapshot.root.ID, settings); err != nil {
		return recordPlanScheduleWriteResult{}, err
	}
	if err := access.appendEvent(ctx, "work_item.plan_updated", "work_item_plan", snapshot.root.ID, settings.Revision,
		map[string]any{"planRevision": settings.Revision, "recordRevision": result.RecordRevision}); err != nil {
		return recordPlanScheduleWriteResult{}, err
	}
	result.PlanRevision = settings.Revision
	return result, nil
}

func (snapshot recordPlanScheduleSnapshot) previewHash(access planAccess, configRevision int64, input RecordPlanScheduleInput) (string, error) {
	return snapshot.fingerprint(access, configRevision, input, recordPlanScheduleAlgorithmVersion)
}

func (snapshot recordPlanScheduleSnapshot) fingerprint(access planAccess, configRevision int64, input RecordPlanScheduleInput, algorithmVersion int) (string, error) {
	type scheduleRowFingerprint struct {
		ID                      string
		Title                   string
		Kind                    string
		Revision                int64
		Schedule                *Schedule
		BaseDurationWorkdays    *int
		PlannedDurationWorkdays *int `json:",omitempty"`
		CanEdit                 bool
		IsMilestone             bool `json:",omitempty"`
	}
	rows := make([]scheduleRowFingerprint, 0, len(snapshot.rows))
	for _, row := range snapshot.rows {
		rows = append(rows, scheduleRowFingerprint{
			ID: row.ID, Title: row.Title, Kind: row.Kind, Revision: row.RecordRevision,
			Schedule: row.Schedule, BaseDurationWorkdays: row.BaseDurationWorkdays, PlannedDurationWorkdays: row.PlannedDurationWorkdays,
			CanEdit: row.CanEditTaskDependencies, IsMilestone: row.IsMilestone,
		})
	}
	actor := access.actor
	memberID := actorMemberID(actor)
	appID, installationID := "", ""
	if actor.IsApplication() {
		appID = actor.ApplicationID()
		installationID = actor.InstallationID()
	}
	data, err := json.Marshal(struct {
		AlgorithmVersion          int
		Tenant, Project, Root     string
		Member, App, Installation string
		ConfigRevision            int64
		RecordRevision            int64
		PlanRevision              int64
		Calendar                  TenantWorkCalendar
		Input                     RecordPlanScheduleInput
		Rows                      []scheduleRowFingerprint
		Edges                     []recordPlanScheduleEdge
		Containment               *recordPlanNodeContainment   `json:",omitempty"`
		AutoContainment           *recordPlanAutoContainment   `json:",omitempty"`
		Milestone                 *recordPlanNodeContainment   `json:",omitempty"`
		OtherMilestones           []*recordPlanNodeContainment `json:",omitempty"`
	}{
		AlgorithmVersion: algorithmVersion,
		Tenant:           access.tenantID(), Project: access.projectID, Root: snapshot.root.ID,
		Member: memberID, App: appID, Installation: installationID,
		ConfigRevision: configRevision, RecordRevision: snapshot.root.Revision, PlanRevision: snapshot.settings.Revision,
		Calendar: snapshot.calendar, Input: input, Rows: rows, Edges: snapshot.edges, Containment: snapshot.containment,
		AutoContainment: snapshot.autoContainment,
		Milestone:       snapshot.milestone,
		OtherMilestones: snapshot.otherMilestones,
	})
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:]), nil
}

func equalRecordPlanDuration(a, b *int) bool {
	return planningkit.EqualRecordPlanDuration(a, b)
}

func planSchedule(schedule *workitemkit.Schedule) *Schedule {
	if schedule == nil {
		return nil
	}
	converted := Schedule(*schedule)
	return &converted
}
