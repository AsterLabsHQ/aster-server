package store

import (
	"context"
	"database/sql"
	"slices"
	"strings"
	"time"
)

const (
	maxPanoramaMetricObjectParents = 500
	maxPanoramaMetricObjects       = 5000
)

type panoramaMetricObjectRow struct {
	ProjectID                         string    `json:"project_id"`
	RecordID                          string    `json:"record_id"`
	ParentRecordID                    string    `json:"parent_record_id"`
	NodeID                            string    `json:"node_id"`
	Name                              string    `json:"name"`
	Status                            string    `json:"status"`
	EstimateMinutes                   *int      `json:"estimate_minutes"`
	PlannedStartDate                  string    `json:"planned_start_date,omitempty"`
	PlannedDueDate                    string    `json:"planned_due_date,omitempty"`
	AllocatedMinutes                  *string   `json:"allocated_minutes,omitempty"`
	ActualMinutes                     *int64    `json:"actual_minutes,omitempty"`
	MemberID                          string    `json:"member_id,omitempty"`
	EntryCount                        *int64    `json:"entry_count,omitempty"`
	SourceIndex                       int       `json:"source_index"`
	RecordTypeID                      string    `json:"record_type_id"`
	RecordTypeName                    string    `json:"record_type_name"`
	RecordTitle                       string    `json:"record_title"`
	RecordStatus                      string    `json:"record_status"`
	RecordRevision                    int64     `json:"record_revision"`
	RecordCreatedAt                   time.Time `json:"record_created_at"`
	actualTimeEligible                bool
	personalPlanScope                 string
	personalWorkloadSchedules         []Schedule
	personalWorkloadHasResidual       bool
	personalWorkloadResidualSynthetic bool
	workloadTask                      bool
	workloadUnscheduled               bool
}

type panoramaWorkloadMembers map[string]bool

func (members panoramaWorkloadMembers) includes(memberID string) bool {
	return members == nil || members[memberID]
}

type panoramaWorkloadTeamScope map[string]map[string]bool

func (teams panoramaWorkloadTeamScope) forProject(projectID string) panoramaWorkloadMembers {
	if teams == nil {
		return nil
	}
	if members := teams[projectID]; members != nil {
		return members
	}
	return panoramaWorkloadMembers{}
}

func loadPanoramaMetricObjects(ctx context.Context, tx *sql.Tx, actor Principal, sources []panoramaQuerySource,
	object, search string, includeDirectSubtasks bool, teamMembers panoramaWorkloadTeamScope, includeBlank bool,
) ([]panoramaMetricObjectRow, error) {
	if panoramaMetricUsesMemberSchedule(object) && actor.IsApplication() {
		return nil, applicationOperationForbidden()
	}
	parentsBySource := make([][]panoramaMetricObjectRow, len(sources))
	parentCount := 0
	workItemWorkload := panoramaMetricIsWorkItemWorkload(object)
	teamWorkload := panoramaMetricIsTeamWorkload(object)
	expandSubtasks := workItemWorkload && includeDirectSubtasks
	for index, source := range sources {
		if members := teamMembers.forProject(source.access.projectID); members != nil && len(members) == 0 {
			continue
		}
		if teamWorkload && !source.teamWorkloadEnabled && !expandSubtasks {
			continue
		}
		if workItemWorkload && !source.isTask && source.overallSchedule == nil && !expandSubtasks {
			continue
		}
		parents, err := queryPanoramaMetricObjectParents(ctx, tx, source, index, search, maxPanoramaMetricObjectParents-parentCount)
		if err != nil {
			return nil, err
		}
		parentCount += len(parents)
		if parentCount > maxPanoramaMetricObjectParents {
			return nil, invalid("panorama_metric_object_limit", "全景指标的上级工作项超过 500 条，请缩小查询范围")
		}
		parentsBySource[index] = parents
	}
	if workItemWorkload {
		return loadPanoramaRecordWorkloads(ctx, tx, actor, sources, parentsBySource, teamWorkload, expandSubtasks, teamMembers, includeBlank)
	}
	rows := []panoramaMetricObjectRow{}
	projectNodes := projectPanoramaMetricNodes
	switch object {
	case panoramaMetricObjectNodePersonalPlan:
		projectNodes = projectPanoramaMetricPersonalPlans
	case panoramaMetricObjectNodePersonalWorkload:
		projectNodes = func(ctx context.Context, access recordAccess, parent panoramaMetricObjectRow, remaining int) ([]panoramaMetricObjectRow, error) {
			return projectPanoramaMetricPersonalWorkload(ctx, access, parent, remaining, includeBlank, sources[parent.SourceIndex].workloadNodeIDs)
		}
	case panoramaMetricObjectNodeTeamWorkload:
		if err := filterPanoramaNodeTeamWorkloadParents(ctx, tx, sources, parentsBySource); err != nil {
			return nil, err
		}
		projectNodes = func(ctx context.Context, access recordAccess, parent panoramaMetricObjectRow, remaining int) ([]panoramaMetricObjectRow, error) {
			return projectPanoramaMetricTeamWorkload(ctx, access, parent, teamMembers.forProject(access.projectID), remaining, includeBlank,
				sources[parent.SourceIndex].workloadNodeIDs)
		}
	}
	for index, parents := range parentsBySource {
		if len(parents) == 0 {
			continue
		}
		source := sources[index]
		if object == panoramaMetricObjectSubtask {
			tasks, err := queryPanoramaMetricSubtasks(ctx, tx, actor, source, index, parents, maxPanoramaMetricObjects-len(rows))
			if err != nil {
				return nil, err
			}
			if len(rows)+len(tasks) > maxPanoramaMetricObjects {
				return nil, panoramaMetricObjectsLimit()
			}
			rows = append(rows, tasks...)
			continue
		}
		for _, parent := range parents {
			nodes, err := projectNodes(ctx, source.access, parent, maxPanoramaMetricObjects-len(rows))
			if err != nil {
				return nil, err
			}
			rows = append(rows, nodes...)
		}
	}
	return rows, nil
}

func panoramaMetricObjectsLimit() error {
	return invalid("panorama_metric_object_limit", "全景指标的节点或子任务超过 5000 条，请缩小查询范围")
}

func queryPanoramaMetricObjectParents(ctx context.Context, tx *sql.Tx, source panoramaQuerySource, sourceIndex int,
	search string, remaining int,
) ([]panoramaMetricObjectRow, error) {
	query := newPanoramaCandidateQuery(source, 0)
	if err := source.addRecordCriteria(ctx, query, RecordQueryInput{Search: search}); err != nil {
		return nil, err
	}
	statement := `SELECT r.id, r.title, r.status, r.revision, r.created_at FROM records r WHERE ` +
		strings.Join(query.predicates, " AND ") + " LIMIT " + query.bind(remaining+1)
	return queryRows(ctx, tx, func(row scanner) (panoramaMetricObjectRow, error) {
		parent := panoramaMetricObjectRow{ProjectID: source.source.ProjectID, SourceIndex: sourceIndex,
			RecordTypeID: source.source.TypeID, RecordTypeName: source.typeName}
		err := row.Scan(&parent.RecordID, &parent.RecordTitle, &parent.RecordStatus, &parent.RecordRevision, &parent.RecordCreatedAt)
		parent.ParentRecordID, parent.RecordCreatedAt = parent.RecordID, parent.RecordCreatedAt.UTC()
		return parent, err
	}, statement, query.args...)
}

func projectPanoramaMetricNodes(ctx context.Context, access recordAccess, parent panoramaMetricObjectRow, remaining int) ([]panoramaMetricObjectRow, error) {
	tx, tenantID, projectID := access.tx, access.actor.TenantID, access.projectID
	flow, err := recordNodeFlow(ctx, tx, tenantID, projectID, parent.RecordID)
	if err != nil || flow == nil || flow.NodeFlow == nil {
		return nil, err
	}
	state, err := loadRecordNodeState(ctx, tx, tenantID, projectID, parent.RecordID, flow.NodeFlow.Nodes)
	if err != nil {
		return nil, err
	}
	projection := projectRecordNodeFlow(Record{Status: parent.RecordStatus}, *flow, state)
	if !access.publicMetricRead && !access.admin && slices.ContainsFunc(flow.NodeFlow.Nodes, func(node ProjectWorkflowNode) bool { return node.Restricted }) {
		record, err := findRecord(ctx, tx, tenantID, projectID, parent.RecordID)
		if err != nil {
			return nil, err
		}
		if err := projectRecordNodeAssignees(ctx, access, record, *flow, &projection); err != nil {
			return nil, err
		}
	}
	var rows []panoramaMetricObjectRow
	for i, node := range flow.NodeFlow.Nodes {
		projected := projection.Nodes[i]
		if node.Restricted && (access.publicMetricRead || node.Completion == automaticNodeCompletion ||
			(!access.admin && !projected.CanReadPersonalPlan && !projected.CanReadNodeTasks)) {
			continue
		}
		if len(rows) >= remaining {
			return nil, panoramaMetricObjectsLimit()
		}
		row := parent
		row.NodeID, row.Name, row.Status = node.ID, node.Name, projected.State
		row.actualTimeEligible = node.Completion != automaticNodeCompletion && !node.Milestone
		rows = append(rows, row)
	}
	if len(rows) == 0 {
		return nil, nil
	}
	// Published plan schedules are separate from personal and draft estimates.
	settings, err := loadRecordPlanSettings(ctx, tx, tenantID, projectID, parent.RecordID)
	if err != nil {
		return nil, err
	}
	schedules := indexBy(settings.NodeSchedules, func(schedule RecordPlanNodeSchedule) string { return schedule.NodeID })
	for i := range rows {
		schedule := schedules[rows[i].NodeID].Schedule
		rows[i].PlannedStartDate, rows[i].PlannedDueDate, rows[i].EstimateMinutes = schedule.columns()
	}
	return rows, nil
}

func queryPanoramaMetricSubtasks(ctx context.Context, tx *sql.Tx, actor Principal, source panoramaQuerySource, sourceIndex int,
	parents []panoramaMetricObjectRow, remaining int,
) ([]panoramaMetricObjectRow, error) {
	parentIDs := make([]string, 0, len(parents))
	for _, parent := range parents {
		parentIDs = append(parentIDs, parent.RecordID)
	}
	query := &recordQueryStatement{args: []any{actor.TenantID, source.source.ProjectID, parentIDs}}
	var visibility string
	if source.access.publicMetricRead {
		visibility = metricPublicRecordVisibilitySQL("child")
	} else {
		visibility = "child.archived_at IS NULL AND " + recordVisibilitySQL("child", query.bind(source.access.memberID()), query.bind(source.access.admin))
	}
	// Direct ownership and the current child ACL are independent of any node binding.
	statement := `SELECT child.id, parent.id, child.type_id, COALESCE(kind.name,''), child.title, child.status,
		child.revision, child.created_at, child.estimate_minutes,
		COALESCE(to_char(child.planned_start_date, 'YYYY-MM-DD'), ''), COALESCE(to_char(child.planned_due_date, 'YYYY-MM-DD'), '')
		FROM unnest($3::uuid[]) AS picked(id)
		JOIN records parent ON (parent.tenant_id,parent.project_id,parent.id)=($1,$2,picked.id)
		JOIN tasks task ON (task.tenant_id,task.project_id,task.owner_id)=(parent.tenant_id,parent.project_id,parent.id)
		JOIN records child ON (child.tenant_id,child.project_id,child.id)=(task.tenant_id,task.project_id,task.id)
		LEFT JOIN entity_types kind ON (kind.tenant_id,kind.project_id,kind.id)=(child.tenant_id,child.project_id,child.type_id)
		WHERE ` + visibility + ` LIMIT ` + query.bind(remaining+1)
	return queryRows(ctx, tx, func(row scanner) (panoramaMetricObjectRow, error) {
		task := panoramaMetricObjectRow{ProjectID: source.source.ProjectID, SourceIndex: sourceIndex, actualTimeEligible: true}
		err := row.Scan(&task.RecordID, &task.ParentRecordID, &task.RecordTypeID, &task.RecordTypeName, &task.Name, &task.Status,
			&task.RecordRevision, &task.RecordCreatedAt, &task.EstimateMinutes, &task.PlannedStartDate, &task.PlannedDueDate)
		task.RecordTitle, task.RecordStatus, task.RecordCreatedAt = task.Name, task.Status, task.RecordCreatedAt.UTC()
		return task, err
	}, statement, query.args...)
}
