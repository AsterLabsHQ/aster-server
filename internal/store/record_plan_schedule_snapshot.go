package store

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"

	"ones.local/backend/internal/authzsql"
)

type recordPlanScheduleSnapshot struct {
	root                      Record
	settings                  RecordPlanSettings
	calendar                  TenantWorkCalendar
	rows                      []RecordPlanRow
	edges                     []recordPlanScheduleEdge
	containment               *recordPlanNodeContainment
	autoContainment           *recordPlanAutoContainment
	milestone                 *recordPlanNodeContainment
	otherMilestones           []*recordPlanNodeContainment
	milestoneBoundaryTasks    map[string]bool
	milestoneAuthorityNodeIDs []string
	scheduleFlow              *recordFlowSnapshot
	scheduleParticipants      map[string]bool
	changeContainment         *recordPlanScheduleChangeContainment
	hash                      string
}

func loadRecordPlanScheduleSnapshot(ctx context.Context, access recordAccess, holidays RegionalHolidayReader, configRevision int64, rootID string, input RecordPlanScheduleInput) (recordPlanScheduleSnapshot, error) {
	if err := requirePlanTopology(ctx, access.tx, access.actor.TenantID); err != nil {
		return recordPlanScheduleSnapshot{}, err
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
	var scope crossProjectScheduleCoordinates
	scope.addRows(access.projectID, snapshot.rows)
	linked, err := hasCrossProjectPlanScheduleLinks(ctx, access, scope)
	if err != nil {
		return recordPlanScheduleSnapshot{}, err
	}
	if linked {
		return recordPlanScheduleSnapshot{}, incompleteRecordPlanScheduleScope()
	}
	snapshot.calendar, err = loadTenantWorkCalendarWithHolidays(ctx, access.tx, holidays, access.actor.TenantID)
	if err != nil {
		return recordPlanScheduleSnapshot{}, err
	}
	if input.Change != nil {
		if err := snapshot.loadChangeContainment(ctx, access, input.Direction, *input.Change); err != nil {
			return recordPlanScheduleSnapshot{}, err
		}
	}
	snapshot.hash, err = snapshot.previewHash(access, configRevision, input)
	return snapshot, err
}

func (snapshot *recordPlanScheduleSnapshot) loadChangeContainment(ctx context.Context, access recordAccess, direction string, change RecordPlanScheduleChange) error {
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

func recordPlanScheduleHasUnchangedExactDates(rows []RecordPlanRow, change RecordPlanScheduleChange) bool {
	if change.Schedule == nil {
		return false
	}
	index := slices.IndexFunc(rows, func(row RecordPlanRow) bool { return row.ID == change.RowID })
	if index < 0 {
		return false
	}
	start, due, _ := rows[index].Schedule.columns()
	return start == change.Schedule.StartDate && due == change.Schedule.DueDate
}

func recordPlanScheduleHasUnchangedAnchoredDates(ctx context.Context, calendar TenantWorkCalendar, rows []RecordPlanRow,
	change RecordPlanScheduleChange, step int) bool {
	if change.Schedule != nil || (change.Date == "" && change.Workdays == nil && change.PlannedDuration == nil) {
		return false
	}
	index := slices.IndexFunc(rows, func(row RecordPlanRow) bool { return row.ID == change.RowID })
	if index < 0 {
		return false
	}
	item, _, err := prepareRecordPlanChange(ctx, newWorkCalendarEvaluator(calendar), rows[index], change, step)
	return err == nil && !recordPlanChangeMovesDates(item)
}

func recordPlanScheduleChangeStep(direction string) int {
	if direction == "backward" {
		return -1
	}
	return 1
}

func loadRecordPlanScheduleMilestone(ctx context.Context, access recordAccess, snapshot recordPlanScheduleSnapshot, nodeID string) (*recordPlanNodeContainment, error) {
	if err := validateRecordTaskOwnerNode(ctx, access, snapshot.root, nodeID, false); err != nil {
		return nil, err
	}
	rows := indexBy(snapshot.rows, func(row RecordPlanRow) string { return row.ID })
	anchor := (planActivityEndpoint{recordID: snapshot.root.ID, nodeID: nodeID}).id()
	if row := rows[anchor]; row.Kind != "node" || !row.IsMilestone {
		return nil, invalid("invalid_record_milestone_schedule", "请选择当前计划表中的里程碑节点")
	}
	milestone, err := loadRecordPlanNodeContainment(ctx, access, snapshot.root.ID, nodeID)
	if err != nil {
		return nil, err
	}
	for _, task := range milestone.Tasks {
		if rows[recordPlanRowID(task.ID)].Kind != "task" {
			return nil, incompleteRecordPlanScheduleScope()
		}
	}
	return milestone, nil
}

func loadRecordPlanScheduleOtherMilestones(ctx context.Context, access recordAccess, snapshot recordPlanScheduleSnapshot) ([]*recordPlanNodeContainment, error) {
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
	// The complete plan scope was already checked. Use the same visit and
	// task identity that node ownership uses, across all other saved deadlines.
	bindings, err := queryRows(ctx, access.tx, func(row scanner) (boundTask, error) {
		var binding boundTask
		err := row.Scan(&binding.nodeID, &binding.task.ID, &binding.task.Revision, &binding.task.StartDate, &binding.task.DueDate)
		return binding, err
	}, `SELECT binding.owner_node_id,task.id,task.revision,
		COALESCE(to_char(task.planned_start_date,'YYYY-MM-DD'),''),COALESCE(to_char(task.planned_due_date,'YYYY-MM-DD'),'')
		FROM records r JOIN record_node_task_bindings binding ON `+currentRecordTaskNodeScope+`
		JOIN records task ON (task.tenant_id,task.project_id,task.id)=
			(binding.tenant_id,binding.project_id,binding.task_id)
		WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3) AND binding.owner_node_id=ANY($4::text[])
		AND `+authzsql.RowVisible(authzsql.Table("task"), authzsql.Param(5), authzsql.Param(6), authzsql.Active)+`
		ORDER BY binding.owner_node_id COLLATE "C",task.id`, access.actor.TenantID, access.projectID,
		snapshot.root.ID, nodeIDs, access.memberID(), access.admin)
	if err != nil {
		return nil, err
	}
	rows := indexBy(snapshot.rows, func(row RecordPlanRow) string { return row.ID })
	tasksByNode := make(map[string][]recordPlanNodeContainmentTask, len(nodeIDs))
	for _, binding := range bindings {
		if rows[recordPlanRowID(binding.task.ID)].Kind != "task" {
			return nil, incompleteRecordPlanScheduleScope()
		}
		tasksByNode[binding.nodeID] = append(tasksByNode[binding.nodeID], binding.task)
	}
	result := make([]*recordPlanNodeContainment, 0, len(nodeIDs))
	for _, nodeID := range nodeIDs {
		result = append(result, &recordPlanNodeContainment{NodeID: nodeID, WorkflowID: anchor.WorkflowID,
			WorkflowRevision: anchor.WorkflowRevision, WorkflowEpoch: anchor.WorkflowEpoch, Tasks: tasksByNode[nodeID]})
	}
	return result, nil
}

func loadRecordPlanSchedulePart(ctx context.Context, access recordAccess, rootID string) (recordPlanScheduleSnapshot, error) {
	return loadRecordPlanSchedulePartWithContainment(ctx, access, rootID, "", false)
}

func loadRecordPlanSchedulePartWithContainment(ctx context.Context, access recordAccess, rootID, nodeID string, autoContainment bool) (recordPlanScheduleSnapshot, error) {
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
	rules, err := loadEffectiveRecordPlanDateRules(ctx, access, rootID, flow, snapshot.settings.dateRules)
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

func loadRecordPlanSchedulePartRows(ctx context.Context, access recordAccess, rootID string) (recordPlanScheduleSnapshot, *recordFlowSnapshot, error) {
	return loadRecordPlanSchedulePartRowsWithContainment(ctx, access, rootID, "")
}

func loadRecordPlanSchedulePartRowsWithContainment(ctx context.Context, access recordAccess, rootID, nodeID string) (recordPlanScheduleSnapshot, *recordFlowSnapshot, error) {
	actor, projectID, tx := access.actor, access.projectID, access.tx
	root, err := requireRecordPlanScheduleRoot(ctx, access, rootID)
	if err != nil {
		return recordPlanScheduleSnapshot{}, nil, err
	}
	if nodeID != "" {
		if err := validateRecordTaskOwnerNode(ctx, access, root, nodeID, false); err != nil {
			return recordPlanScheduleSnapshot{}, nil, err
		}
	}
	settings, err := loadRecordPlanSettings(ctx, tx, actor.TenantID, projectID, rootID)
	if err != nil {
		return recordPlanScheduleSnapshot{}, nil, err
	}
	rows, flow, err := loadCompleteRecordPlanScheduleRows(ctx, access, root, settings)
	if err != nil {
		return recordPlanScheduleSnapshot{}, nil, err
	}
	snapshot := recordPlanScheduleSnapshot{root: root, settings: settings, rows: rows}
	if nodeID != "" {
		snapshot.containment, err = loadRecordPlanNodeContainment(ctx, access, rootID, nodeID)
		if err != nil {
			return recordPlanScheduleSnapshot{}, nil, err
		}
	}
	return snapshot, flow, nil
}

func requireRecordPlanScheduleRoot(ctx context.Context, access recordAccess, rootID string) (Record, error) {
	actor, projectID, tx := access.actor, access.projectID, access.tx
	if actor.IsApplication() {
		if err := appInstallationAccess(ctx, tx, actor, ApplicationScopeWorkItemsRead, false); err != nil {
			return Record{}, err
		}
	}
	if err := access.requireRecordVisibility(ctx, rootID, true); err != nil {
		return Record{}, err
	}
	root, err := findRecord(ctx, tx, actor.TenantID, projectID, rootID)
	if err != nil {
		return Record{}, err
	}
	action, err := access.loadRecordActionAccess(ctx, rootID)
	if err != nil {
		return Record{}, err
	}
	if err := action.require(ctx, access, root, action.policy.Update, access.writing); err != nil {
		return Record{}, err
	}
	return root, nil
}

func loadCompleteRecordPlanScheduleRows(ctx context.Context, access recordAccess, root Record, settings RecordPlanSettings) ([]RecordPlanRow, *recordFlowSnapshot, error) {
	records, truncated, err := selectRecordPlanRows(ctx, access, root.ID)
	if err != nil {
		return nil, nil, err
	}
	if truncated {
		return nil, nil, incompleteRecordPlanScheduleScope()
	}
	if err := requireCompleteRecordPlanScheduleTree(ctx, access, root.ID, records); err != nil {
		return nil, nil, err
	}
	activities, flow, err := projectRecordPlanActivities(ctx, access, root, settings)
	if err != nil {
		return nil, nil, err
	}
	rows := orderRecordPlanRows(root.ID, records, activities)
	rows = slices.DeleteFunc(rows, func(row RecordPlanRow) bool { return row.Kind != "task" && row.Kind != "node" })
	if err := projectRecordPlanPlannedDurations(ctx, access, rows); err != nil {
		return nil, nil, err
	}
	return rows, flow, nil
}

func requireCompleteRecordPlanScheduleTree(ctx context.Context, access recordAccess, rootID string, visible []RecordPlanRow) error {
	var total int
	// The unfiltered walk only compares counts. Hidden row identifiers and titles
	// never enter the response, and the same breadth cap bounds both tree walks.
	err := access.tx.QueryRowContext(ctx, `WITH RECURSIVE plan_tree(id) AS (
		SELECT $3::uuid
		UNION ALL
		SELECT child.id FROM plan_tree parent
		CROSS JOIN LATERAL (
			SELECT t.id FROM tasks t
			JOIN records r ON (r.tenant_id,r.project_id,r.id)=(t.tenant_id,t.project_id,t.id)
			WHERE (t.tenant_id,t.project_id,t.owner_id)=($1,$2,parent.id)
				AND t.id<>$3 AND r.archived_at IS NULL AND r.deleted_at IS NULL
			ORDER BY t.id LIMIT $4
		) child
	) SELECT count(*) FROM (SELECT id FROM plan_tree LIMIT $4) selected`,
		access.actor.TenantID, access.projectID, rootID, maxRecordPlanDescendants+2).Scan(&total)
	if err != nil {
		return err
	}
	if total != len(visible) {
		return incompleteRecordPlanScheduleScope()
	}
	if !access.writing || access.admin || access.actor.IsApplication() {
		return nil
	}
	// A fixed task also needs to remain readable until commit. Group membership
	// changes can run outside the project lock.
	ids := make([]string, 0, len(visible)-1)
	for _, row := range visible {
		if row.RecordID != rootID {
			ids = append(ids, row.RecordID)
		}
	}
	if err := access.requirePlanTaskAncestorsVisible(ctx, ids); err != nil {
		var domain *Error
		if errors.As(err, &domain) && domain.Code == "task_dependency_endpoint_not_found" {
			return incompleteRecordPlanScheduleScope()
		}
		return err
	}
	return nil
}

func incompleteRecordPlanScheduleScope() error {
	return conflict("record_plan_schedule_incomplete_scope", "无法对当前计划表进行完整排期，请检查计划范围和依赖")
}

func loadRecordPlanScheduleEdges(ctx context.Context, access recordAccess, rootID string, rows []RecordPlanRow) ([]recordPlanScheduleEdge, error) {
	edges, _, err := loadIncidentRecordPlanScheduleEdges(ctx, access, rootID, rows)
	if err != nil {
		return nil, err
	}
	if err := requireRecordPlanScheduleEdgeScope(rows, edges); err != nil {
		return nil, err
	}
	return edges, nil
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

func intrinsicRecordPlanScheduleEdges(rootID string, rows []RecordPlanRow) []recordPlanScheduleEdge {
	edges := make([]recordPlanScheduleEdge, 0)
	var nodeIDs []string
	rootIsTask := false
	for _, row := range rows {
		if row.Kind == "node" {
			nodeIDs = append(nodeIDs, row.NodeID)
			for _, predecessor := range row.PredecessorIDs {
				edges = append(edges, recordPlanScheduleEdge{From: predecessor, To: row.ID, Kind: taskDependencyFinishToStart})
			}
		} else if row.Kind == "task" && row.RecordID == rootID {
			rootIsTask = true
		}
	}
	if rootIsTask {
		rootTaskID := recordPlanRowID(rootID)
		// A task with its own node workflow completes after its nodes. These
		// implicit constraints also exist in runtime dependency cycle checks.
		for _, nodeID := range nodeIDs {
			node := planActivityEndpoint{recordID: rootID, nodeID: nodeID}
			edges = append(edges, recordPlanScheduleEdge{From: node.id(), To: rootTaskID, Kind: taskDependencyFinishToFinish})
		}
	}
	return edges
}

func loadIncidentRecordPlanScheduleEdges(ctx context.Context, access recordAccess, rootID string, rows []RecordPlanRow) ([]recordPlanScheduleEdge, []recordPlanScheduleEdge, error) {
	taskIDs := make([]string, 0, len(rows))
	var nodeIDs []string
	for _, row := range rows {
		if row.Kind == "node" {
			nodeIDs = append(nodeIDs, row.NodeID)
		} else {
			taskIDs = append(taskIDs, row.RecordID)
		}
	}
	edges := intrinsicRecordPlanScheduleEdges(rootID, rows)
	// Select incoming and outgoing constraints for active targets. Dependencies
	// retained on archived targets do not constrain the active plan.
	persisted, err := queryRows(ctx, access.tx, func(row scanner) (recordPlanScheduleEdge, error) {
		var predecessor, target planActivityEndpoint
		var kind string
		err := row.Scan(&predecessor.recordID, &predecessor.nodeID, &target.recordID, &target.nodeID, &kind)
		return recordPlanScheduleEdge{From: predecessor.id(), To: target.id(), Kind: kind}, err
	}, `SELECT edge.predecessor_id, ''::text, edge.task_id, ''::text, edge.kind
		FROM task_dependencies edge
		JOIN records target ON (target.tenant_id,target.project_id,target.id)=(edge.tenant_id,edge.project_id,edge.task_id)
		WHERE (edge.tenant_id,edge.project_id)=($1,$2) AND target.archived_at IS NULL AND target.deleted_at IS NULL AND edge.schedule_linked
			AND (edge.task_id=ANY($3::uuid[]) OR edge.predecessor_id=ANY($3::uuid[]))
		UNION ALL
		SELECT edge.predecessor_record_id, edge.predecessor_node_id, edge.target_record_id, edge.target_node_id, edge.kind
		FROM record_plan_activity_dependencies edge
		JOIN records target ON (target.tenant_id,target.project_id,target.id)=(edge.tenant_id,edge.project_id,edge.target_record_id)
		WHERE (edge.tenant_id,edge.project_id)=($1,$2) AND target.archived_at IS NULL AND target.deleted_at IS NULL AND edge.schedule_linked
			AND ((edge.target_record_id=ANY($3::uuid[]) AND edge.target_node_id='')
				OR (edge.predecessor_record_id=ANY($3::uuid[]) AND edge.predecessor_node_id='')
				OR (edge.target_record_id=$4 AND edge.target_node_id=ANY($5::text[]))
				OR (edge.predecessor_record_id=$4 AND edge.predecessor_node_id=ANY($5::text[])))`,
		access.actor.TenantID, access.projectID, taskIDs, rootID, nodeIDs)
	if err != nil {
		return nil, nil, err
	}
	edges = append(edges, persisted...)
	slices.SortFunc(edges, func(a, b recordPlanScheduleEdge) int {
		if from := cmp.Compare(a.From, b.From); from != 0 {
			return from
		}
		if to := cmp.Compare(a.To, b.To); to != 0 {
			return to
		}
		return cmp.Compare(a.Kind, b.Kind)
	})
	return slices.Compact(edges), persisted, nil
}

const recordPlanScheduleAlgorithmVersion = 7

func (snapshot recordPlanScheduleSnapshot) previewHash(access recordAccess, configRevision int64, input RecordPlanScheduleInput) (string, error) {
	return snapshot.fingerprint(access, configRevision, input, recordPlanScheduleAlgorithmVersion)
}

func (snapshot recordPlanScheduleSnapshot) fingerprint(access recordAccess, configRevision int64, input RecordPlanScheduleInput, algorithmVersion int) (string, error) {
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
	// The planner is deterministic over these normalized inputs and the complete
	// visible snapshot. Compare the snapshot before running it again on apply.
	actor := access.actor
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
		Tenant:           actor.TenantID, Project: access.projectID, Root: snapshot.root.ID,
		Member: actor.MemberID, App: actor.AppID, Installation: actor.InstallationID,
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
