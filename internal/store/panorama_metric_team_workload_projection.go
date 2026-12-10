package store

import (
	"context"
	"database/sql"
	"maps"
	"slices"

	"ones.local/backend/internal/authzsql"
)

// The candidate window has already applied each source's row visibility and
// parent limit. Keep its order and filter only by the current team action.
func filterPanoramaNodeTeamWorkloadParents(ctx context.Context, tx *sql.Tx, sources []panoramaQuerySource,
	parentsBySource [][]panoramaMetricObjectRow,
) error {
	type scope struct {
		tenantID, projectID, memberID string
		admin, editor                 bool
	}
	type batch struct {
		scope
		sourceIndexes []int
		recordIDs     []string
	}
	byScope := make(map[scope]*batch)
	var batches []*batch
	for index, parents := range parentsBySource {
		if len(parents) == 0 {
			continue
		}
		access := sources[index].access
		if access.actor.IsApplication() {
			parentsBySource[index] = nil
			continue
		}
		key := scope{access.actor.TenantID, access.projectID, access.memberID(), access.admin, access.projectEditor}
		group := byScope[key]
		if group == nil {
			group = &batch{scope: key}
			batches = append(batches, group)
			byScope[key] = group
		}
		group.sourceIndexes = append(group.sourceIndexes, index)
		for _, parent := range parents {
			group.recordIDs = append(group.recordIDs, parent.RecordID)
		}
	}

	for _, group := range batches {
		allowed, err := queryRows(ctx, tx, func(row scanner) (string, error) {
			var id string
			err := row.Scan(&id)
			return id, err
		}, `SELECT r.id FROM records r
		JOIN entity_types kind ON (kind.tenant_id,kind.project_id,kind.id)=(r.tenant_id,r.project_id,r.type_id)
		WHERE (r.tenant_id,r.project_id)=($1,$2) AND r.id=ANY($3::uuid[])
		AND `+authzsql.RecordLifecycle(authzsql.Table("r"), authzsql.Active)+` AND `+panoramaTeamWorkloadAllowedSQL("$4", "$5", "$6"),
			group.tenantID, group.projectID, group.recordIDs, group.memberID, group.admin, group.editor)
		if err != nil {
			return err
		}
		allowedIDs := make(map[string]bool, len(allowed))
		for _, id := range allowed {
			allowedIDs[id] = true
		}
		for _, index := range group.sourceIndexes {
			parentsBySource[index] = slices.DeleteFunc(parentsBySource[index], func(row panoramaMetricObjectRow) bool {
				return !allowedIDs[row.RecordID]
			})
		}
	}
	return nil
}

func panoramaTeamWorkloadAllowedSQL(memberParam, adminParam, editorParam string) string {
	rule := authzsql.ActionPolicy(authzsql.Table("kind"), authzsql.TeamWorkload)
	return panoramaTeamWorkloadEnabledSQL + ` AND (` + adminParam + `::boolean OR ` +
		recordMemberActionGrantSQL("r", rule, memberParam, editorParam) + `)`
}

// The caller has authorized the parent for team workload in this transaction.
func projectPanoramaMetricTeamWorkload(ctx context.Context, access recordAccess, parent panoramaMetricObjectRow,
	teamMembers panoramaWorkloadMembers, remaining int, includeBlank bool, nodeIDs []string,
) ([]panoramaMetricObjectRow, error) {
	tx, tenantID, projectID := access.tx, access.actor.TenantID, access.projectID
	record, err := findRecord(ctx, tx, tenantID, projectID, parent.RecordID)
	if err != nil {
		return nil, err
	}
	flow, err := recordNodeFlow(ctx, tx, tenantID, projectID, record.ID)
	if err != nil || flow == nil || flow.NodeFlow == nil {
		return nil, err
	}
	candidates := panoramaSelectedWorkloadNodes(flow.NodeFlow.Nodes, nodeIDs)
	modes, err := loadPanoramaNodePersonalPlanModes(ctx, access, record.ID, candidates, true)
	if err != nil || len(modes) == 0 {
		return nil, err
	}
	sets, err := loadPanoramaPlanAssigneeSets(ctx, access, record.ID, candidates, modes)
	if err != nil {
		return nil, err
	}
	var callerEditor []string
	if access.admin || access.projectEditor {
		// The panorama source checked the caller's active project membership
		// and current parent visibility in this snapshot.
		callerEditor = []string{access.memberID()}
	}
	var nodes []ProjectWorkflowNode
	for _, node := range candidates {
		if _, supported := modes[node.ID]; !supported {
			continue
		}
		callerOwns := recordNodeAssigneesFromEditors(record.RoleAssignments, node, sets[node.ID], callerEditor)[access.memberID()]
		readable, err := canReadRecordManualNode(ctx, access, record, node, callerOwns)
		if err != nil {
			return nil, err
		}
		if readable {
			nodes = append(nodes, node)
		}
	}
	if len(nodes) == 0 {
		return nil, nil
	}
	availability, err := loadPanoramaTeamPlanAvailability(ctx, access, record.ID, nodes, modes)
	if err != nil {
		return nil, err
	}
	editors, err := loadPanoramaNodePlanEditors(ctx, access, record, nodes, sets)
	if err != nil {
		return nil, err
	}
	var settings *RecordPlanSettings
	var statuses map[string]string
	var rows []panoramaMetricObjectRow
	for _, node := range nodes {
		mode := modes[node.ID]
		owners := editors.owners(record, node, sets[node.ID])
		var baseline *Schedule
		if mode.mode != NodeScheduleModePerPerson && len(owners) != 0 {
			if settings == nil {
				loaded, err := loadRecordPlanSettings(ctx, tx, tenantID, projectID, record.ID)
				if err != nil {
					return nil, err
				}
				settings = &loaded
			}
			baseline = recordNodePlanBaseline(*settings, node.ID)
		}
		subjects, err := loadPanoramaTeamNodeWorkloads(ctx, access, record.ID, node.ID, mode.mode, baseline, owners,
			availability[node.ID], teamMembers, remaining-len(rows))
		if err != nil {
			return nil, err
		}
		if includeBlank && node.TrackUnscheduled && record.Status != flow.NodeFlow.CompletedStatusID {
			for _, memberID := range owners {
				if !teamMembers.includes(memberID) || subjects[memberID] != nil {
					continue
				}
				if statuses == nil {
					statuses, err = loadPanoramaNodePlanStatuses(ctx, access, record, *flow)
					if err != nil {
						return nil, err
					}
				}
				if statuses[node.ID] == nodeActive {
					if _, err := subjects.subject(memberID, remaining-len(rows)); err != nil {
						return nil, err
					}
				}
			}
		}
		for _, memberID := range slices.Sorted(maps.Keys(subjects)) {
			subject := subjects[memberID]
			schedule, components, err := composePanoramaNodeWorkload(subject.plan, subject.taskShares)
			if err != nil {
				return nil, err
			}
			row := parent
			row.NodeID, row.Name, row.MemberID = node.ID, node.Name, memberID
			row.personalPlanScope = mode.pin + ":" + mode.mode
			row.PlannedStartDate, row.PlannedDueDate, row.EstimateMinutes = schedule.Columns()
			row.personalWorkloadSchedules = components
			row.personalWorkloadHasResidual = subject.plan != nil
			row.workloadUnscheduled = schedule == nil
			rows = append(rows, row)
		}
	}
	if len(rows) == 0 {
		return nil, nil
	}
	return rows, populatePanoramaNodePlanStatuses(ctx, access, record, *flow, rows, statuses)
}

type panoramaTeamPlanAvailability struct {
	tasks, manual bool
}

// Scan the current parent once for nodes that might have work to project. The
// manual flag is conservative: a cleared schedule or former owner might still
// have history, which the current owner and latest-schedule lookup filters out.
func loadPanoramaTeamPlanAvailability(ctx context.Context, access recordAccess, recordID string, nodes []ProjectWorkflowNode,
	modes map[string]panoramaNodePersonalPlanMode,
) (map[string]panoramaTeamPlanAvailability, error) {
	nodeIDs := make([]string, 0, len(nodes))
	var manualIDs []string
	for _, node := range nodes {
		nodeIDs = append(nodeIDs, node.ID)
		if modes[node.ID].mode == NodeScheduleModePerPerson {
			manualIDs = append(manualIDs, node.ID)
		}
	}
	rows, err := access.tx.QueryContext(ctx, `WITH team_task_plan_nodes AS (
		SELECT DISTINCT binding.owner_node_id
		FROM records r JOIN record_node_task_bindings binding ON `+currentRecordTaskNodeScope+`
		JOIN records task ON (task.tenant_id,task.project_id,task.id)=(binding.tenant_id,binding.project_id,binding.task_id)
		WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3) AND binding.owner_node_id=ANY($4::text[])
		AND task.archived_at IS NULL AND (task.planned_start_date IS NOT NULL OR task.planned_due_date IS NOT NULL OR task.estimate_minutes IS NOT NULL)
		AND `+authzsql.RowVisible(authzsql.Table("task"), authzsql.Param(5), authzsql.Param(6), authzsql.NotDeleted)+`
		AND EXISTS (
			SELECT 1 FROM record_assignees a
			JOIN project_members pm ON (pm.tenant_id,pm.project_id,pm.member_id)=(a.tenant_id,a.project_id,a.member_id)
			JOIN tenant_members tm ON (tm.tenant_id,tm.id)=(a.tenant_id,a.member_id)
			WHERE (a.tenant_id,a.project_id,a.record_id)=(task.tenant_id,task.project_id,task.id) AND tm.disabled_at IS NULL
		)
	)
	SELECT owner_node_id, true FROM team_task_plan_nodes
	UNION ALL
	SELECT selected.node_id, false FROM records r CROSS JOIN unnest($7::text[]) selected(node_id)
	WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3) AND EXISTS (
		SELECT 1 FROM record_node_personal_plan_revisions p WHERE `+recordNodePersonalPlanFlowMatch+`
		AND p.workflow_epoch=`+recordWorkflowEpochForRecordSQL+` AND p.node_id=selected.node_id AND p.change_kind='schedule'
		AND (p.start_date IS NOT NULL OR p.due_date IS NOT NULL OR p.estimate_minutes IS NOT NULL)
	)`, access.actor.TenantID, access.projectID, recordID, nodeIDs, access.memberID(), access.admin, manualIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make(map[string]panoramaTeamPlanAvailability)
	for rows.Next() {
		var nodeID string
		var task bool
		if err := rows.Scan(&nodeID, &task); err != nil {
			return nil, err
		}
		available := result[nodeID]
		if task {
			available.tasks = true
		} else {
			available.manual = true
		}
		result[nodeID] = available
	}
	return result, rows.Err()
}

type panoramaTeamNodeWorkload struct {
	plan       *Schedule
	taskShares panoramaWorkloadTaskShares
}

type panoramaTeamNodeWorkloads map[string]*panoramaTeamNodeWorkload

func (workloads panoramaTeamNodeWorkloads) subject(memberID string, limit int) (*panoramaTeamNodeWorkload, error) {
	if found := workloads[memberID]; found != nil {
		return found, nil
	}
	if len(workloads) >= limit {
		return nil, panoramaMetricObjectsLimit()
	}
	subject := &panoramaTeamNodeWorkload{}
	workloads[memberID] = subject
	return subject, nil
}

func loadPanoramaTeamNodeWorkloads(ctx context.Context, access recordAccess, recordID, nodeID, mode string, baseline *Schedule,
	owners []string, availability panoramaTeamPlanAvailability, teamMembers panoramaWorkloadMembers, limit int,
) (panoramaTeamNodeWorkloads, error) {
	workloads := make(panoramaTeamNodeWorkloads)
	manual := mode == NodeScheduleModePerPerson
	if manual && availability.manual && len(owners) != 0 {
		contributions, err := loadRecordNodePlanContributions(ctx, access, recordID, nodeID, owners)
		if err != nil {
			return nil, err
		}
		for i := range contributions {
			entry := &contributions[i]
			if !teamMembers.includes(entry.memberID) {
				continue
			}
			subject, err := workloads.subject(entry.memberID, limit)
			if err != nil {
				return nil, err
			}
			subject.plan = &entry.schedule
		}
	}
	allocateOwners := !manual && len(owners) != 0
	if allocateOwners && baseline != nil && nonemptyDynamicSchedule(*baseline) != nil && len(owners) > limit {
		selected := 0
		for _, memberID := range owners {
			if teamMembers.includes(memberID) {
				selected++
			}
		}
		if selected > limit {
			return nil, panoramaMetricObjectsLimit()
		}
	}
	var inputs recordNodeDynamicInputs
	// Unassigned visible work still consumes the pool of an estimated baseline.
	// Without that baseline it cannot create an effective member schedule.
	if availability.tasks || allocateOwners && baseline != nil && baseline.EstimateMinutes != nil {
		if err := loadPanoramaTeamNodeTaskShares(ctx, access, recordID, nodeID, workloads, allocateOwners, &inputs, teamMembers, limit); err != nil {
			return nil, err
		}
	}
	if allocateOwners {
		if err := applyPanoramaTeamNodeOwnerPlans(workloads, inputs, baseline, owners, teamMembers, limit); err != nil {
			return nil, err
		}
	}
	return workloads, nil
}

func loadPanoramaTeamNodeTaskShares(ctx context.Context, access recordAccess, recordID, nodeID string, workloads panoramaTeamNodeWorkloads,
	allocateOwners bool, inputs *recordNodeDynamicInputs, teamMembers panoramaWorkloadMembers, limit int,
) error {
	// The subjects are attribution targets. Every task is read as the current
	// viewer, and the shared scan only supplies active assigned project members.
	return visitRecordNodePlanningTasks(ctx, access, recordID, nodeID, false, func(schedule Schedule, assignees []string) error {
		assignees = sortedRecordNodeTaskAssignees(assignees)
		if allocateOwners {
			if err := inputs.addTaskForAssignees(schedule, assignees); err != nil {
				return err
			}
		}
		if nonemptyDynamicSchedule(schedule) == nil {
			return nil
		}
		for index, memberID := range assignees {
			if !teamMembers.includes(memberID) {
				continue
			}
			subject, err := workloads.subject(memberID, limit)
			if err != nil {
				return err
			}
			if subject.taskShares == nil {
				subject.taskShares = make(panoramaWorkloadTaskShares)
			}
			if err := subject.taskShares.add(panoramaNodeTaskShareSchedule(schedule, index, len(assignees))); err != nil {
				return err
			}
		}
		return nil
	})
}

func applyPanoramaTeamNodeOwnerPlans(workloads panoramaTeamNodeWorkloads, inputs recordNodeDynamicInputs,
	baseline *Schedule, owners []string, teamMembers panoramaWorkloadMembers, limit int,
) error {
	_, _, totals, err := inputs.allocate(baseline, owners, "")
	if err != nil {
		return err
	}
	pool := totals.AllocatedEstimateMinutes
	for memberID, contribution := range inputs.byMember {
		if _, owner := slices.BinarySearch(owners, memberID); !owner {
			pool -= contribution.minutes
		}
	}
	fixed, shared, remaining := splitRecordNodeDynamicOwnerPool(pool, owners, inputs.byMember)
	for _, memberID := range fixed {
		if !teamMembers.includes(memberID) {
			continue
		}
		if err := workloads.setDynamicOwnerPlan(memberID, baseline, inputs.byMember[memberID], inputs.byMember[memberID].minutes, limit); err != nil {
			return err
		}
	}
	for index, memberID := range shared {
		if !teamMembers.includes(memberID) {
			continue
		}
		minutes := recordNodeTaskShare(remaining, index, len(shared))
		if err := workloads.setDynamicOwnerPlan(memberID, baseline, inputs.byMember[memberID], minutes, limit); err != nil {
			return err
		}
	}
	return nil
}

func (workloads panoramaTeamNodeWorkloads) setDynamicOwnerPlan(memberID string, baseline *Schedule, contribution recordNodeDynamicContribution,
	minutes int64, limit int,
) error {
	startDate, dueDate, baselineEstimate := baseline.Columns()
	plan := Schedule{StartDate: startDate, DueDate: dueDate}
	if baselineEstimate != nil || contribution.hasEstimate {
		estimate := int(minutes)
		plan.EstimateMinutes = &estimate
	}
	if nonemptyDynamicSchedule(plan) == nil {
		return nil
	}
	subject, err := workloads.subject(memberID, limit)
	if err != nil {
		return err
	}
	subject.plan = &plan
	return nil
}
