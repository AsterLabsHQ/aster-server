package planning

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzread"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	planningtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/planning"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
)

const recordPlanScheduleAlgorithmVersion = 9

type recordPlanScheduleSnapshot struct {
	root                      workitemmodel.Record
	settings                  planningbiz.RecordPlanSettings
	calendar                  planningbiz.TenantWorkCalendar
	rows                      []planningbiz.RecordPlanRow
	edges                     []recordPlanScheduleEdge
	containment               *recordPlanNodeContainment
	autoContainment           *recordPlanAutoContainment
	milestone                 *recordPlanNodeContainment
	otherMilestones           []*recordPlanNodeContainment
	milestoneBoundaryTasks    map[string]bool
	milestoneAuthorityNodeIDs []string
	scheduleFlow              *workitemmodel.RecordFlowSnapshot
	scheduleParticipants      map[string]bool
	changeContainment         *recordPlanScheduleChangeContainment
	hash                      string
	visibleOnly               bool
}

type recordPlanScheduleAppliedChange struct {
	RowID                string                     `json:"rowId"`
	RecordRevision       int64                      `json:"recordRevision,omitempty"`
	Before               *planningbiz.Schedule      `json:"before,omitempty"`
	After                *planningbiz.Schedule      `json:"after,omitempty"`
	PlannedDuration      *RecordPlanAppliedDuration `json:"plannedDuration,omitempty"`
	PlannedDurationAfter *int                       `json:"plannedDurationAfter,omitempty"`
}

type recordPlanScheduleWriteResult struct {
	planningbiz.RecordPlanScheduleApplyResult
	changes []recordPlanScheduleAppliedChange
}

func completeScheduleAuthorityRequired() error {
	return &errs.Error{
		Status:  403,
		Code:    "record_plan_schedule_authority_required",
		Message: "完整排期需要当前租户管理员及相关项目的直接管理员权限",
	}
}

func authorizePlanTopologyForCommand(ctx context.Context, tx *sql.Tx, actor planningbiz.Actor, write bool, denied error) (context.Context, error) {
	topology, err := authorizePlanTopology(ctx, tx, actor, write)
	var problem *errs.Error
	if errors.As(err, &problem) && problem.Code == "record_plan_topology_admin_required" {
		return ctx, denied
	}
	return topology, err
}

type scheduleProjectLock uint8

const (
	scheduleProjectRead scheduleProjectLock = iota
	scheduleProjectShared
	scheduleProjectExclusive
)

func requireCompleteScheduleProjectAdmin(ctx context.Context, tx *sql.Tx, actor planningbiz.Actor, projectID string, lock scheduleProjectLock) (int64, error) {
	denied := completeScheduleAuthorityRequired()
	if lock == scheduleProjectShared {
		revision, role, err := authzread.ShareProjectRoleAccess(ctx, tx, actor.Subject, projectID)
		return completeProjectAdminRevision(revision, role, err, denied)
	}
	return requireCompleteProjectAdmin(ctx, tx, actor, projectID, lock == scheduleProjectExclusive, denied)
}

func completeScheduleProjectRevisions(ctx context.Context, tx *sql.Tx, actor planningbiz.Actor, projects []string, lock scheduleProjectLock) (map[string]int64, error) {
	ordered := slices.Clone(projects)
	slices.Sort(ordered)
	revisions := make(map[string]int64, len(ordered))
	for _, projectID := range slices.Compact(ordered) {
		revision, err := requireCompleteScheduleProjectAdmin(ctx, tx, actor, projectID, lock)
		if err != nil {
			return nil, err
		}
		revisions[projectID] = revision
	}
	return revisions, nil
}

func authorizeScheduleTopology(ctx context.Context, tx *sql.Tx, actor planningbiz.Actor, write bool) (context.Context, error) {
	if actor.IsApplication() {
		return ctx, applicationOperationForbidden()
	}
	return authorizePlanTopologyForCommand(ctx, tx, actor, write, completeScheduleAuthorityRequired())
}

// scheduleAccess decides how much of a plan a command may use. An administrator
// of the tenant and the project works on the complete graph. If partial is set,
// any other project editor works on the rows that they can see. Hidden rows and
// links are treated as absent, so they never change the answer.
func (s *Service) scheduleAccess(ctx context.Context, tx *sql.Tx, actor planningbiz.Actor, projectID string, lock scheduleProjectLock, partial bool,
) (context.Context, planAccess, int64, error) {
	access := newPlanAccess(tx, actor, projectID, s.workItemWriter(), s.projectEvents, s.automationDates)
	access.writing = lock != scheduleProjectRead
	var revision int64
	txCtx, err := authorizeScheduleTopology(ctx, tx, actor, access.writing)
	if err == nil {
		revision, err = requireCompleteScheduleProjectAdmin(txCtx, tx, actor, projectID, lock)
	}
	if err == nil {
		access.admin = true
		return txCtx, access, revision, nil
	}
	var problem *errs.Error
	if !partial || !errors.As(err, &problem) || problem.Code != "record_plan_schedule_authority_required" {
		return ctx, planAccess{}, 0, err
	}
	var role string
	if access.writing {
		revision, role, err = authzread.ShareProjectRoleAccess(ctx, tx, actor.Subject, projectID)
	} else {
		revision, role, err = projectRoleAccessTx(ctx, tx, actor, projectID, false)
	}
	switch {
	case err != nil:
		return ctx, planAccess{}, 0, err
	case role == "viewer":
		return ctx, planAccess{}, 0, forbidden("project_read_only", "当前成员没有项目写权限")
	case revision == 0:
		return ctx, planAccess{}, 0, conflict("project_unpublished", "项目配置尚未发布")
	}
	access.admin, access.projectEditor, access.visibleOnly = role == "admin", role == "editor", true
	return ctx, access, revision, nil
}

func (s *Service) writeRecordPlanSchedule(ctx context.Context, actor planningbiz.Actor, projectID string, partial bool,
	command func(context.Context, planAccess, int64) error,
) error {
	return s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		txCtx, access, revision, err := s.scheduleAccess(ctx, tx, actor, projectID, scheduleProjectShared, partial)
		if err != nil {
			return err
		}
		if err := lockScheduleGraphForApply(txCtx, tx, actor.TenantID(), projectID); err != nil {
			return err
		}
		return command(txCtx, access, revision)
	})
}

func (s *Service) lockPlanTopologyProject(ctx context.Context, tx *sql.Tx, actor planningbiz.Actor, projectID string, denied error,
) (context.Context, planAccess, int64, error) {
	txCtx, err := authorizePlanTopologyForCommand(ctx, tx, actor, true, denied)
	if err != nil {
		return ctx, planAccess{}, 0, err
	}
	revision, err := requireCompleteProjectAdmin(txCtx, tx, actor, projectID, true, denied)
	if err != nil {
		return ctx, planAccess{}, 0, err
	}
	access := newPlanAccess(tx, actor, projectID, s.workItemWriter(), s.projectEvents, s.automationDates)
	access.admin, access.writing = true, true
	return txCtx, access, revision, nil
}

func lockCrossProjectWriteProjects(ctx context.Context, tx *sql.Tx, actor planningbiz.Actor, projects []string) (map[string]int64, error) {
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
			return nil, planningbiz.Missing("project_not_found", "项目不存在或无法访问")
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

func lockCrossSpaceLinkProjects(ctx context.Context, tx *sql.Tx, actor planningbiz.Actor, projects ...string) error {
	_, err := lockCrossProjectWriteProjects(ctx, tx, actor, projects)
	var domain *errs.Error
	if actor.IsApplication() && errors.As(err, &domain) && domain.Code == "project_not_found" {
		return planningbiz.Missing("cross_space_link_not_found", "跨空间关联不存在或无法访问")
	}
	return err
}

func loadRecordPlanScheduleSnapshot(ctx context.Context, access planAccess, configRevision int64, rootID string, input planningbiz.RecordPlanScheduleInput) (recordPlanScheduleSnapshot, error) {
	if !access.visibleOnly {
		if err := requirePlanTopology(ctx, access.tx, access.tenantID()); err != nil {
			return recordPlanScheduleSnapshot{}, err
		}
	}
	autoContainment := input.MilestoneNodeID != "" || ((input.Direction == "forward" || input.Direction == "backward") && input.Change == nil && input.ContainNodeID == "")
	snapshot, err := loadRecordPlanSchedulePartWithContainment(ctx, access, rootID, input.ContainNodeID, autoContainment)
	if err != nil {
		return recordPlanScheduleSnapshot{}, err
	}
	if err := requireRecordPlanScheduleEdgeScope(snapshot.rows, snapshot.edges); err != nil {
		return recordPlanScheduleSnapshot{}, err
	}
	if input.MilestoneNodeID != "" {
		snapshot.milestone, err = loadRecordPlanScheduleMilestone(ctx, access, snapshot, input.MilestoneNodeID)
		if err != nil {
			return recordPlanScheduleSnapshot{}, err
		}
		snapshot.otherMilestones, err = loadRecordPlanScheduleOtherMilestones(ctx, access, snapshot)
		if err != nil {
			return recordPlanScheduleSnapshot{}, err
		}
	}
	if !access.visibleOnly {
		var scope crossProjectScheduleCoordinates
		scope.addRows(access.projectID, snapshot.rows)
		linked, err := hasCrossProjectPlanScheduleLinks(ctx, access, scope)
		if err != nil {
			return recordPlanScheduleSnapshot{}, err
		}
		if linked {
			return recordPlanScheduleSnapshot{}, incompleteRecordPlanScheduleScope()
		}
	}
	snapshot.calendar, err = loadTenantWorkCalendarTx(ctx, access.tx, access.tenantID())
	if err != nil {
		return recordPlanScheduleSnapshot{}, err
	}
	if input.Change != nil {
		if input.Change.Schedule != nil {
			if err := snapshot.projectScheduleRevisions(ctx, access); err != nil {
				return recordPlanScheduleSnapshot{}, err
			}
		}
		if err := snapshot.loadChangeContainment(ctx, access, input.Direction, *input.Change); err != nil {
			return recordPlanScheduleSnapshot{}, err
		}
	}
	snapshot.hash, err = snapshot.previewHash(access, configRevision, input)
	return snapshot, err
}

func (snapshot *recordPlanScheduleSnapshot) loadChangeContainment(ctx context.Context, access planAccess, direction string, change RecordPlanScheduleChange) error {
	if recordPlanScheduleHasUnchangedExactDates(snapshot.rows, change) {
		return nil
	}
	containment, err := loadRecordPlanAutoContainmentWithParticipants(ctx, access, snapshot.root.ID,
		snapshot.scheduleFlow, snapshot.rows, snapshot.scheduleParticipants)
	if err != nil {
		return err
	}
	step := recordPlanScheduleChangeStep(direction)
	if containment != nil && recordPlanScheduleHasUnchangedAnchoredDates(ctx, snapshot.calendar, snapshot.rows, change, step) {
		return nil
	}
	snapshot.changeContainment = &recordPlanScheduleChangeContainment{RowID: change.RowID, Direction: direction}
	if containment == nil {
		return nil
	}
	scope, err := selectRecordPlanChangeContainmentScope(snapshot.rows, snapshot.edges, change.RowID, step, containment.Pairs)
	if err != nil {
		return err
	}
	if len(scope.pairs) == 0 {
		return nil
	}
	containment.Pairs = scope.pairs
	snapshot.autoContainment = containment
	snapshot.changeContainment.AuthorityNodeIDs = restrictedRecordPlanScheduleNodeIDs(snapshot.scheduleFlow, scope.relevantRowIDs)
	return nil
}

func recordPlanScheduleHasUnchangedExactDates(rows []planningbiz.RecordPlanRow, change RecordPlanScheduleChange) bool {
	if change.Schedule == nil {
		return false
	}
	index := slices.IndexFunc(rows, func(row planningbiz.RecordPlanRow) bool { return row.ID == change.RowID })
	if index < 0 {
		return false
	}
	start, due, _ := rows[index].Schedule.Columns()
	return start == change.Schedule.StartDate && due == change.Schedule.DueDate
}

func recordPlanScheduleHasUnchangedAnchoredDates(ctx context.Context, calendar planningbiz.TenantWorkCalendar, rows []planningbiz.RecordPlanRow,
	change RecordPlanScheduleChange, step int) bool {
	if change.Schedule != nil || (change.Date == "" && change.Workdays == nil && change.PlannedDuration == nil) {
		return false
	}
	index := slices.IndexFunc(rows, func(row planningbiz.RecordPlanRow) bool { return row.ID == change.RowID })
	if index < 0 {
		return false
	}
	item, _, err := prepareRecordPlanChange(ctx, newWorkCalendarEvaluator(calendar), rows[index], change, step)
	return err == nil && !recordPlanChangeMovesDates(item)
}

func loadRecordPlanScheduleMilestone(ctx context.Context, access planAccess, snapshot recordPlanScheduleSnapshot, nodeID string) (*recordPlanNodeContainment, error) {
	if err := validateRecordTaskOwnerNode(ctx, access, snapshot.root, nodeID, false); err != nil {
		return nil, err
	}
	rows := indexBy(snapshot.rows, func(row planningbiz.RecordPlanRow) string { return row.ID })
	anchor := (planningmodel.PlanActivityEndpoint{RecordID: snapshot.root.ID, NodeID: nodeID}).ID()
	if row := rows[anchor]; row.Kind != "node" || !row.IsMilestone {
		return nil, planningbiz.Invalid("invalid_record_milestone_schedule", "请选择当前计划表中的里程碑节点")
	}
	milestone, err := loadRecordPlanNodeContainment(ctx, access, snapshot.root.ID, nodeID)
	if err != nil {
		return nil, err
	}
	for _, task := range milestone.Tasks {
		if rows[planningmodel.RecordPlanRowID(task.ID)].Kind != "task" {
			return nil, incompleteRecordPlanScheduleScope()
		}
	}
	return milestone, nil
}

func loadRecordPlanScheduleOtherMilestones(ctx context.Context, access planAccess, snapshot recordPlanScheduleSnapshot) ([]*recordPlanNodeContainment, error) {
	var nodeIDs []string
	anchor := snapshot.milestone
	for _, row := range snapshot.rows {
		if row.Kind == "node" && row.IsMilestone && row.NodeID != anchor.NodeID && recordPlanScheduleRowBoundaryDate(row, "finish") != "" {
			nodeIDs = append(nodeIDs, row.NodeID)
		}
	}
	if len(nodeIDs) == 0 {
		return nil, nil
	}
	slices.Sort(nodeIDs)
	type boundTask struct {
		nodeID string
		task   recordPlanNodeContainmentTask
	}
	qRows, qErr := access.tx.QueryContext(ctx, `SELECT binding.owner_node_id,task.id,task.revision,
		COALESCE(to_char(task.planned_start_date,'YYYY-MM-DD'),''),COALESCE(to_char(task.planned_due_date,'YYYY-MM-DD'),'')
		FROM records r JOIN record_node_task_bindings binding ON `+planningtx.CurrentRecordTaskNodeScopeSQL+`
		JOIN records task ON (task.tenant_id,task.project_id,task.id)=
			(binding.tenant_id,binding.project_id,binding.task_id)
		WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3) AND binding.owner_node_id=ANY($4::text[])
		AND `+authzsql.RowVisible(authzsql.Table("task"), authzsql.Param(5), authzsql.Param(6), authzsql.Active)+`
		ORDER BY binding.owner_node_id COLLATE "C",task.id`, access.tenantID(), access.projectID,
		snapshot.root.ID, nodeIDs, access.memberID(), access.admin)
	bindings, err := scanRows(qRows, qErr, func(row scanner) (boundTask, error) {
		var binding boundTask
		err := row.Scan(&binding.nodeID, &binding.task.ID, &binding.task.Revision, &binding.task.StartDate, &binding.task.DueDate)
		return binding, err
	})
	if err != nil {
		return nil, err
	}
	rows := indexBy(snapshot.rows, func(row planningbiz.RecordPlanRow) string { return row.ID })
	tasksByNode := make(map[string][]recordPlanNodeContainmentTask, len(nodeIDs))
	for _, binding := range bindings {
		if rows[planningmodel.RecordPlanRowID(binding.task.ID)].Kind != "task" {
			return nil, incompleteRecordPlanScheduleScope()
		}
		tasksByNode[binding.nodeID] = append(tasksByNode[binding.nodeID], binding.task)
	}
	result := make([]*recordPlanNodeContainment, 0, len(nodeIDs))
	for _, nodeID := range nodeIDs {
		result = append(result, &recordPlanNodeContainment{
			NodeID: nodeID, WorkflowID: anchor.WorkflowID,
			WorkflowRevision: anchor.WorkflowRevision, WorkflowEpoch: anchor.WorkflowEpoch, Tasks: tasksByNode[nodeID],
		})
	}
	return result, nil
}

func loadRecordPlanSchedulePart(ctx context.Context, access planAccess, rootID string) (recordPlanScheduleSnapshot, error) {
	return loadRecordPlanSchedulePartWithContainment(ctx, access, rootID, "", false)
}

func loadRecordPlanSchedulePartWithContainment(ctx context.Context, access planAccess, rootID, nodeID string, autoContainment bool) (recordPlanScheduleSnapshot, error) {
	snapshot, flow, err := loadRecordPlanSchedulePartRowsWithContainment(ctx, access, rootID, nodeID)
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
	if access.visibleOnly {
		rules = projectRecordPlanDateRules(snapshot.rows, rules)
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

func loadRecordPlanSchedulePartRows(ctx context.Context, access planAccess, rootID string) (recordPlanScheduleSnapshot, *workitemmodel.RecordFlowSnapshot, error) {
	return loadRecordPlanSchedulePartRowsWithContainment(ctx, access, rootID, "")
}

func loadRecordPlanSchedulePartRowsWithContainment(ctx context.Context, access planAccess, rootID, nodeID string) (recordPlanScheduleSnapshot, *workitemmodel.RecordFlowSnapshot, error) {
	root, err := requireRecordPlanScheduleRoot(ctx, access, rootID)
	if err != nil {
		return recordPlanScheduleSnapshot{}, nil, err
	}
	if nodeID != "" {
		if err := validateRecordTaskOwnerNode(ctx, access, root, nodeID, false); err != nil {
			return recordPlanScheduleSnapshot{}, nil, err
		}
	}
	settings, err := loadRecordPlanSettings(ctx, access.tx, access.tenantID(), access.projectID, rootID)
	if err != nil {
		return recordPlanScheduleSnapshot{}, nil, err
	}
	rows, flow, err := loadCompleteRecordPlanScheduleRows(ctx, access, root, settings)
	if err != nil {
		return recordPlanScheduleSnapshot{}, nil, err
	}
	snapshot := recordPlanScheduleSnapshot{root: root, settings: settings, rows: rows, visibleOnly: access.visibleOnly}
	if nodeID != "" {
		snapshot.containment, err = loadRecordPlanNodeContainment(ctx, access, rootID, nodeID)
		if err != nil {
			return recordPlanScheduleSnapshot{}, nil, err
		}
	}
	return snapshot, flow, nil
}

func recordPlanScheduleChangeStep(direction string) int {
	if direction == "backward" {
		return -1
	}
	return 1
}

func requireRecordPlanScheduleEdgeScope(rows []planningbiz.RecordPlanRow, edges []recordPlanScheduleEdge) error {
	byID := indexBy(rows, func(row planningbiz.RecordPlanRow) string { return row.ID })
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

func validateRecordPlanMilestoneTaskChanges(ctx context.Context, access planAccess, rows []planningbiz.RecordPlanRow, items []RecordPlanScheduleItem) error {
	byID := indexBy(rows, func(row planningbiz.RecordPlanRow) string { return row.ID })
	dueByTaskID := make(map[string]string)
	for _, item := range items {
		if row := byID[item.RowID]; row.Kind == "task" && item.Changed && item.Schedule.DueDate != "" {
			dueByTaskID[row.RecordID] = item.Schedule.DueDate
		}
	}
	return validateRecordMilestoneTaskDates(ctx, access, dueByTaskID)
}

func applyRecordPlanSchedule(ctx context.Context, access planAccess, configRevision int64, snapshot recordPlanScheduleSnapshot, items []RecordPlanScheduleItem) (recordPlanScheduleWriteResult, error) {
	result := recordPlanScheduleWriteResult{RecordPlanScheduleApplyResult: planningbiz.RecordPlanScheduleApplyResult{
		CalendarRevision: snapshot.calendar.Revision,
		RecordRevision:   snapshot.root.Revision,
		PlanRevision:     snapshot.planRevision(snapshot.settings),
	}}
	rows := indexBy(snapshot.rows, func(row planningbiz.RecordPlanRow) string { return row.ID })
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
			if scheduleUnchanged && row.Kind == "task" {
				task, err := findRecord(ctx, access.tx, access.tenantID(), access.projectID, row.RecordID)
				if err != nil {
					return recordPlanScheduleWriteResult{}, err
				}
				if err := requireRecordMutable(task); err != nil {
					return recordPlanScheduleWriteResult{}, err
				}
				if !access.admin {
					if err := requireRecordSchedulePublication(ctx, access, task); err != nil {
						return recordPlanScheduleWriteResult{}, err
					}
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
		updated, err := pipeline.UpdateRecordTx(ctx, access.tx, workitemtx.UpdateRecordTxRequest{
			Access:         access.workItemAccess(),
			ConfigRevision: configRevision,
			RecordID:       row.RecordID,
			Input: workitemtx.UpdateRecordTxInput{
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
	settings, err = planningmodel.NormalizeRecordPlanSettings(settings)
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
	result.PlanRevision = snapshot.planRevision(settings)
	return result, nil
}

// planRevision is zero for a caller who sees a part of the plan, because the
// number also changes with activities that they cannot see.
func (snapshot recordPlanScheduleSnapshot) planRevision(settings planningbiz.RecordPlanSettings) int64 {
	if snapshot.visibleOnly {
		return 0
	}
	return settings.Revision
}

func (snapshot recordPlanScheduleSnapshot) previewHash(access planAccess, configRevision int64, input planningbiz.RecordPlanScheduleInput) (string, error) {
	if snapshot.visibleOnly {
		// This counter also moves when the plan of a hidden node changes.
		snapshot.settings.Revision = 0
	}
	return snapshot.fingerprint(access, configRevision, input, recordPlanScheduleAlgorithmVersion, false)
}

type scheduleHolidayFingerprint struct {
	Years []int
	Days  []scheduleHolidayDay
}

type scheduleHolidayDay struct {
	DayNumber int64
	Working   bool
}

// A year with no overrides still counts as covered. Names are display-only.
func scheduleHolidayContent(lookup *planningbiz.RegionalHolidayLookup) *scheduleHolidayFingerprint {
	if lookup == nil {
		return nil
	}
	content := &scheduleHolidayFingerprint{
		Years: make([]int, 0, len(lookup.Years)),
		Days:  make([]scheduleHolidayDay, 0, len(lookup.Days)),
	}
	for year, present := range lookup.Years {
		if present {
			content.Years = append(content.Years, year)
		}
	}
	slices.Sort(content.Years)
	for day, entry := range lookup.Days {
		content.Days = append(content.Days, scheduleHolidayDay{DayNumber: day, Working: entry.Working})
	}
	slices.SortFunc(content.Days, func(a, b scheduleHolidayDay) int { return cmp.Compare(a.DayNumber, b.DayNumber) })
	return content
}

func (snapshot recordPlanScheduleSnapshot) fingerprint(access planAccess, configRevision int64, input planningbiz.RecordPlanScheduleInput, algorithmVersion int, bindStorageRevisions bool) (string, error) {
	type scheduleRowFingerprint struct {
		ID                      string
		Title                   string
		Kind                    string
		Revision                int64
		ScheduleRevision        planningmodel.ScheduleRevision `json:",omitempty"`
		Schedule                *planningbiz.Schedule
		BaseDurationWorkdays    *int
		PlannedDurationWorkdays *int `json:",omitempty"`
		CanEdit                 bool
		IsMilestone             bool `json:",omitempty"`
	}
	rows := make([]scheduleRowFingerprint, 0, len(snapshot.rows))
	for _, row := range snapshot.rows {
		if !bindStorageRevisions {
			row.RecordRevision = 0
		}
		rows = append(rows, scheduleRowFingerprint{
			ID: row.ID, Title: row.Title, Kind: row.Kind, Revision: row.RecordRevision,
			ScheduleRevision: row.ScheduleRevision,
			Schedule:         row.Schedule, BaseDurationWorkdays: row.BaseDurationWorkdays, PlannedDurationWorkdays: row.PlannedDurationWorkdays,
			CanEdit: row.CanEditTaskDependencies, IsMilestone: row.IsMilestone,
		})
	}
	// Keep the stricter storage fences for undo and shared draft publication.
	// A schedule preview binds the actual graph and intervals instead.
	if !bindStorageRevisions {
		snapshot.root.Revision = 0
		snapshot.containment = previewContainment(snapshot.containment)
		snapshot.milestone = previewContainment(snapshot.milestone)
		snapshot.otherMilestones = slices.Clone(snapshot.otherMilestones)
		for i, other := range snapshot.otherMilestones {
			snapshot.otherMilestones[i] = previewContainment(other)
		}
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
		Calendar                  planningbiz.TenantWorkCalendar
		Holidays                  *scheduleHolidayFingerprint `json:",omitempty"`
		Input                     planningbiz.RecordPlanScheduleInput
		Rows                      []scheduleRowFingerprint
		Edges                     []recordPlanScheduleEdge
		Containment               *recordPlanNodeContainment   `json:",omitempty"`
		AutoContainment           *recordPlanAutoContainment   `json:",omitempty"`
		Milestone                 *recordPlanNodeContainment   `json:",omitempty"`
		OtherMilestones           []*recordPlanNodeContainment `json:",omitempty"`
		VisibleOnly               bool                         `json:",omitempty"`
	}{
		AlgorithmVersion: algorithmVersion, VisibleOnly: snapshot.visibleOnly,
		Tenant: access.tenantID(), Project: access.projectID, Root: snapshot.root.ID,
		Member: memberID, App: appID, Installation: installationID,
		ConfigRevision: configRevision, RecordRevision: snapshot.root.Revision, PlanRevision: snapshot.settings.Revision,
		Calendar: snapshot.calendar, Holidays: scheduleHolidayContent(snapshot.calendar.Holidays),
		Input: input, Rows: rows, Edges: snapshot.edges, Containment: snapshot.containment,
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

func previewContainment(input *recordPlanNodeContainment) *recordPlanNodeContainment {
	if input == nil {
		return nil
	}
	result := *input
	result.Tasks = slices.Clone(input.Tasks)
	for i := range result.Tasks {
		result.Tasks[i].Revision = 0
	}
	return &result
}

func equalRecordPlanDuration(a, b *int) bool {
	return planningmodel.EqualRecordPlanDuration(a, b)
}

func planSchedule(schedule *workitemmodel.Schedule) *planningbiz.Schedule {
	if schedule == nil {
		return nil
	}
	converted := planningbiz.Schedule(*schedule)
	return &converted
}
