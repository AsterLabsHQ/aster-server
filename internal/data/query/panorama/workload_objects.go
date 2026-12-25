package panorama

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	panoramaquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/panorama"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

const (
	workloadObjectNodePersonal     = "node_personal_workload"
	workloadObjectNodeTeam         = "node_team_workload"
	workloadObjectWorkItemPersonal = "work_item_personal_workload"
	workloadObjectWorkItemTeam     = "work_item_team_workload"

	planningTeamVisibleInSpaceSQL = `team.active AND EXISTS (
		SELECT 1 FROM tenant_planning_team_spaces scope WHERE (scope.tenant_id,scope.team_id,scope.space_id)=(team.tenant_id,team.id,$2)
	) AND (team.visibility='spaces' OR EXISTS (
		SELECT 1 FROM tenant_admins admin WHERE (admin.tenant_id,admin.member_id)=(team.tenant_id,$3)
	) OR EXISTS (
		SELECT 1 FROM tenant_planning_team_effective_members roster WHERE (roster.tenant_id,roster.team_id,roster.member_id)=(team.tenant_id,team.id,$3)
	))`

	recordWorkflowEpochForRecordSQL = `COALESCE((SELECT migration.record_revision FROM record_workflow_migrations migration
		WHERE (migration.tenant_id,migration.project_id,migration.record_id)=(r.tenant_id,r.project_id,r.id)
		ORDER BY migration.record_revision DESC LIMIT 1),0)`

	recordNodePersonalPlanFlowMatch = `(p.tenant_id,p.project_id,p.record_id,p.flow_config_revision,p.flow_key)
		= (r.tenant_id,r.project_id,r.id,r.flow_config_revision,r.flow_key)`

	currentRecordNodePersonalPlan = recordNodePersonalPlanFlowMatch + ` AND p.workflow_epoch=` + recordWorkflowEpochForRecordSQL + ` AND p.node_id=$4`

	currentRecordTaskNodeScope = `(binding.tenant_id,binding.project_id,binding.owner_id,binding.owner_flow_revision,binding.owner_flow_key,binding.owner_workflow_epoch)
		= (r.tenant_id,r.project_id,r.id,r.flow_config_revision,r.flow_key,` + recordWorkflowEpochForRecordSQL + `)`

	activeRecordNodeEditorSQL = `pm.role IN ('admin','editor') AND m.disabled_at IS NULL`

	panoramaTaskWorkloadScheduleSQL = `COALESCE(to_char(r.planned_start_date,'YYYY-MM-DD'),''),
		COALESCE(to_char(r.planned_due_date,'YYYY-MM-DD'),''),r.estimate_minutes,NULL::jsonb`

	panoramaTaskWorkloadScheduleBlankSQL = `(r.planned_start_date IS NULL AND r.planned_due_date IS NULL AND r.estimate_minutes IS NULL)`

	panoramaRecordWorkloadOpenStatusSQL = `r.terminated_at IS NULL AND EXISTS (SELECT 1 FROM project_record_flows flow
		CROSS JOIN LATERAL jsonb_array_elements(flow.snapshot->'statuses') AS status_definition
		WHERE (flow.tenant_id,flow.project_id,flow.config_revision,flow.type_id,flow.flow_key)
			=(r.tenant_id,r.project_id,r.flow_config_revision,r.type_id,r.flow_key)
			AND status_definition->>'id'=r.status AND status_definition->>'category' IN ('todo','in_progress'))`

	panoramaTaskWorkloadUnboundSQL = `NOT EXISTS (SELECT 1 FROM record_node_task_bindings binding
		WHERE (binding.tenant_id,binding.project_id,binding.task_id)=(r.tenant_id,r.project_id,r.id))`

	panoramaTeamWorkloadEnabledSQL = `jsonb_typeof(kind.action_policy->'teamWorkload')='object'`

	actorRecordActionRolesSQL = `COALESCE((SELECT jsonb_agg(assignment.role_id) FROM record_role_assignments assignment
		WHERE (assignment.tenant_id, assignment.project_id, assignment.record_id, assignment.member_id)
			= (r.tenant_id, r.project_id, r.id, $4)), '[]'::jsonb)`

	panoramaTeamActionColsSQL = `,kind.action_policy->'teamWorkload',COALESCE(r.created_by_member_id,''),
		EXISTS (SELECT 1 FROM record_assignees a
			WHERE (a.tenant_id,a.project_id,a.record_id,a.member_id)=(r.tenant_id,r.project_id,r.id,$4)),` + actorRecordActionRolesSQL

	panoramaPersonalActionColsSQL = `,NULL::jsonb,''::text,false,'[]'::jsonb`
)

type panoramaMetricObjectRow struct {
	projectID                         string
	recordID                          string
	parentRecordID                    string
	nodeID                            string
	name                              string
	status                            string
	estimateMinutes                   *int
	plannedStartDate                  string
	plannedDueDate                    string
	allocatedMinutes                  *string
	memberID                          string
	sourceIndex                       int
	recordTypeID                      string
	recordTypeName                    string
	recordTitle                       string
	recordStatus                      string
	recordCreatedAt                   time.Time
	personalPlanScope                 string
	personalWorkloadSchedules         []itemSchedule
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

func panoramaMetricObjectsLimit() error {
	return errs.Invalid("panorama_metric_object_limit", "全景指标的节点或子任务超过 5000 条，请缩小查询范围")
}

func loadPanoramaMetricObjects(ctx context.Context, tx *sql.Tx, subject authz.Subject, sources []panoramaQuerySource,
	object, search string, includeDirectSubtasks bool, teamMembers panoramaWorkloadTeamScope, includeBlank bool,
) ([]panoramaMetricObjectRow, error) {
	if subject.Kind() == authz.Installation {
		return nil, applicationOperationForbidden()
	}
	parentsBySource := make([][]panoramaMetricObjectRow, len(sources))
	parentCount := 0
	workItemWorkload := object == workloadObjectWorkItemPersonal || object == workloadObjectWorkItemTeam
	teamWorkload := object == workloadObjectNodeTeam || object == workloadObjectWorkItemTeam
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
		parents, err := queryPanoramaMetricObjectParents(ctx, tx, source, index, search, panoramaquery.MaxPanoramaMetricObjectParents-parentCount)
		if err != nil {
			return nil, err
		}
		parentCount += len(parents)
		if parentCount > panoramaquery.MaxPanoramaMetricObjectParents {
			return nil, errs.Invalid("panorama_metric_object_limit", "全景指标的上级工作项超过 500 条，请缩小查询范围")
		}
		parentsBySource[index] = parents
	}
	if workItemWorkload {
		return loadPanoramaRecordWorkloads(ctx, tx, subject, sources, parentsBySource, teamWorkload, expandSubtasks, teamMembers, includeBlank)
	}
	if object == workloadObjectNodeTeam {
		if err := filterPanoramaNodeTeamWorkloadParents(ctx, tx, sources, parentsBySource); err != nil {
			return nil, err
		}
	}
	rows := []panoramaMetricObjectRow{}
	for index, parents := range parentsBySource {
		if len(parents) == 0 {
			continue
		}
		source := sources[index]
		for _, parent := range parents {
			var nodes []panoramaMetricObjectRow
			var err error
			if object == workloadObjectNodeTeam {
				nodes, err = projectPanoramaMetricTeamWorkload(ctx, source.access, parent, teamMembers.forProject(source.access.projectID),
					panoramaquery.MaxPanoramaMetricObjects-len(rows), includeBlank, source.workloadNodeIDs)
			} else {
				nodes, err = projectPanoramaNodePlans(ctx, source.access, parent, panoramaquery.MaxPanoramaMetricObjects-len(rows), includeBlank, source.workloadNodeIDs)
			}
			if err != nil {
				return nil, err
			}
			rows = append(rows, nodes...)
		}
	}
	return rows, nil
}

func queryPanoramaMetricObjectParents(ctx context.Context, tx *sql.Tx, source panoramaQuerySource, sourceIndex int,
	search string, remaining int,
) ([]panoramaMetricObjectRow, error) {
	filterJSON, err := compileSourceFilterJSON(source.source.Filter, source.catalogFields)
	if err != nil {
		return nil, err
	}
	lifecycle := authzsql.RecordLifecycle(authzsql.Table("r"), authzsql.Active)
	rowVisible := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(4), authzsql.Ref("false"), authzsql.Active)
	fieldReadable := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("filter_field"), authzsql.Param(4), authzsql.Param(5))
	unrestricted := source.access.admin || source.typeUnrestricted
	query := `SELECT r.id, r.title, r.status, r.created_at FROM records r
		WHERE r.tenant_id = $1 AND r.project_id = $2 AND r.type_id = $3 AND r.terminated_at IS NULL AND ` + lifecycle + `
		AND ($6::boolean OR ` + rowVisible + `)
		AND ($7::text = '' OR EXISTS (SELECT 1 FROM panorama_view_records pinned
			WHERE (pinned.tenant_id, pinned.view_id, pinned.project_id, pinned.record_id) = (r.tenant_id, $7::text, r.project_id, r.id)))
		AND ($8::text = '' OR strpos(lower(r.title), lower($8::text)) > 0)
		AND ($9::jsonb IS NULL OR ` + sqlFilterNodesCTEPrefix + `$9::jsonb` + sqlFilterLeafRPrefix + fieldReadable + sqlFilterLeafRBody + sqlFilterNodesRollupSuffix + `)
		LIMIT $10`
	rows, err := tx.QueryContext(ctx, query,
		source.access.tenantID(), source.source.ProjectID, source.source.TypeID,
		source.access.memberID(), source.access.admin, unrestricted,
		source.fixedViewID, search, filterJSON, remaining+1)
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, func(row platformdb.RowScanner) (panoramaMetricObjectRow, error) {
		parent := panoramaMetricObjectRow{
			projectID:      source.source.ProjectID,
			sourceIndex:    sourceIndex,
			recordTypeID:   source.source.TypeID,
			recordTypeName: source.typeName,
		}
		err := row.Scan(&parent.recordID, &parent.recordTitle, &parent.recordStatus, &parent.recordCreatedAt)
		parent.parentRecordID = parent.recordID
		parent.recordCreatedAt = parent.recordCreatedAt.UTC()
		return parent, err
	})
}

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
		if access.subject.Kind() == authz.Installation {
			parentsBySource[index] = nil
			continue
		}
		key := scope{access.tenantID(), access.projectID, access.memberID(), access.admin, access.projectEditor}
		group := byScope[key]
		if group == nil {
			group = &batch{scope: key}
			batches = append(batches, group)
			byScope[key] = group
		}
		group.sourceIndexes = append(group.sourceIndexes, index)
		for _, parent := range parents {
			group.recordIDs = append(group.recordIDs, parent.recordID)
		}
	}

	rule := authzsql.ActionPolicy(authzsql.Table("kind"), authzsql.TeamWorkload)
	roleGrant := authzsql.ActionRoleGrant(authzsql.Table("r"), authzsql.Param(4), rule)
	groupGrant := authzsql.ActivePermissionGroup(
		authzsql.Column(authzsql.Table("r"), "tenant_id"),
		authzsql.Column(authzsql.Table("r"), "project_id"),
		authzsql.Param(4),
		authzsql.ActionGroupIDs(rule),
	)
	lifecycle := authzsql.RecordLifecycle(authzsql.Table("r"), authzsql.Active)
	query := `SELECT r.id FROM records r
		JOIN entity_types kind ON (kind.tenant_id,kind.project_id,kind.id)=(r.tenant_id,r.project_id,r.type_id)
		WHERE (r.tenant_id,r.project_id)=($1,$2) AND r.id=ANY($3::uuid[])
		AND r.terminated_at IS NULL AND ` + lifecycle + ` AND ` + panoramaTeamWorkloadEnabledSQL + ` AND ($5::boolean OR (NULLIF(($4)::text,'') IS NOT NULL AND COALESCE((
			((kind.action_policy->'teamWorkload')->'projectEditors'='true'::jsonb AND ($6)::boolean)
			OR ((kind.action_policy->'teamWorkload')->'creator'='true'::jsonb AND r.created_by_member_id=$4)
			OR ((kind.action_policy->'teamWorkload')->'assignees'='true'::jsonb AND EXISTS (
				SELECT 1 FROM record_assignees action_assignee
				WHERE (action_assignee.tenant_id,action_assignee.project_id,action_assignee.record_id,action_assignee.member_id)
				=(r.tenant_id,r.project_id,r.id,$4)))
			OR (jsonb_typeof((kind.action_policy->'teamWorkload')->'roleIds')='array' AND ` + roleGrant + `)
			OR ` + groupGrant + `
		), false)))`

	for _, group := range batches {
		rows, err := tx.QueryContext(ctx, query,
			group.tenantID, group.projectID, group.recordIDs, group.memberID, group.admin, group.editor)
		if err != nil {
			return err
		}
		allowed, err := platformdb.ScanRows(rows, scanString)
		if err != nil {
			return err
		}
		allowedIDs := make(map[string]bool, len(allowed))
		for _, id := range allowed {
			allowedIDs[id] = true
		}
		for _, index := range group.sourceIndexes {
			parentsBySource[index] = slices.DeleteFunc(parentsBySource[index], func(row panoramaMetricObjectRow) bool {
				return !allowedIDs[row.recordID]
			})
		}
	}
	return nil
}

// Node flow / record metadata helpers for workload projection.
type nodeRecord struct {
	id              string
	status          string
	archivedAt      *time.Time
	businessLineID  string
	roleAssignments map[string][]string
}

type recordFlowSnapshot struct {
	NodeFlow *nodeFlowDef `json:"nodeFlow,omitempty"`
}

type recordNodeAttempt struct {
	NodeID               string     `json:"nodeId"`
	Attempt              int        `json:"attempt"`
	State                string     `json:"state"`
	InvalidatedAt        *time.Time `json:"invalidatedAt,omitempty"`
	SelectedSuccessorIDs []string   `json:"selectedSuccessorIds,omitempty"`
}

type recordNodeState struct {
	attempts []recordNodeAttempt
}

func (state recordNodeState) currentAttempts() map[string]int {
	current := make(map[string]int)
	for i, attempt := range state.attempts {
		if attempt.InvalidatedAt == nil {
			current[attempt.NodeID] = i
		}
	}
	return current
}

type recordPlanNodeSchedule struct {
	NodeID   string       `json:"nodeId"`
	Schedule itemSchedule `json:"schedule"`
}

func loadNodeRecord(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (nodeRecord, error) {
	if !validWorkItemID(recordID) {
		return nodeRecord{}, invisibleRecord()
	}
	lifecycle := authzsql.RecordLifecycle(authzsql.Table("r"), authzsql.Active)
	query := `SELECT r.id, r.status, r.archived_at, COALESCE(r.business_line_id, ''),
		(SELECT jsonb_object_agg(roles.role_id, roles.member_ids) FROM (
			SELECT a.role_id, jsonb_agg(a.member_id ORDER BY a.member_id) AS member_ids FROM record_role_assignments a
			WHERE (a.tenant_id, a.project_id, a.record_id) = (r.tenant_id, r.project_id, r.id) GROUP BY a.role_id
		) roles)
		FROM records r
		WHERE r.tenant_id = $1 AND r.project_id = $2 AND r.id = $3 AND ` + lifecycle
	var record nodeRecord
	var roles []byte
	err := tx.QueryRowContext(ctx, query, tenantID, projectID, recordID).Scan(
		&record.id, &record.status, &record.archivedAt, &record.businessLineID, &roles,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nodeRecord{}, invisibleRecord()
	}
	if err != nil {
		return nodeRecord{}, err
	}
	if len(roles) > 0 {
		if err := json.Unmarshal(roles, &record.roleAssignments); err != nil {
			return nodeRecord{}, err
		}
	}
	return record, nil
}

func recordNodeFlow(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (*recordFlowSnapshot, error) {
	var raw []byte
	err := tx.QueryRowContext(ctx, `SELECT f.snapshot
		FROM records r JOIN project_record_flows f
		ON (f.tenant_id, f.project_id, f.config_revision, f.type_id, f.flow_key)
		 = (r.tenant_id, r.project_id, r.flow_config_revision, r.type_id, r.flow_key)
		WHERE r.tenant_id = $1 AND r.project_id = $2 AND r.id = $3 AND f.snapshot ? 'nodeFlow'`,
		tenantID, projectID, recordID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var flow recordFlowSnapshot
	if err := json.Unmarshal(raw, &flow); err != nil {
		return nil, err
	}
	return &flow, nil
}

func loadRecordNodeState(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, nodes []workflowNode) (recordNodeState, error) {
	nodeIDs := make([]string, 0, len(nodes))
	for _, node := range nodes {
		nodeIDs = append(nodeIDs, node.ID)
	}
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT ON (position) snapshot FROM (
		SELECT latest.position, latest.snapshot
		FROM unnest($4::text[]) AS node(id)
		CROSS JOIN LATERAL (
			SELECT position, snapshot FROM record_node_attempts
			WHERE tenant_id = $1 AND project_id = $2 AND record_id = $3 AND node_id = node.id
			ORDER BY attempt DESC LIMIT 1
		) latest
		UNION ALL
		(SELECT position, snapshot FROM record_node_attempts
		 WHERE tenant_id = $1 AND project_id = $2 AND record_id = $3
		 ORDER BY position DESC LIMIT $5)
	) attempts ORDER BY position`, tenantID, projectID, recordID, nodeIDs, panoramaquery.RecordNodeAttemptPage+1)
	if err != nil {
		return recordNodeState{}, err
	}
	attempts, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (recordNodeAttempt, error) {
		var raw []byte
		if err := row.Scan(&raw); err != nil {
			return recordNodeAttempt{}, err
		}
		var attempt recordNodeAttempt
		err := json.Unmarshal(raw, &attempt)
		return attempt, err
	})
	return recordNodeState{attempts: attempts}, err
}

func loadPanoramaNodePlanStatuses(ctx context.Context, access readAccess, record nodeRecord, flow recordFlowSnapshot) (map[string]string, error) {
	state, err := loadRecordNodeState(ctx, access.tx, access.tenantID(), access.projectID, record.id, flow.NodeFlow.Nodes)
	if err != nil {
		return nil, err
	}
	current := state.currentAttempts()
	waiting := recordNodeWaitingForStart(*flow.NodeFlow, state, current)
	statuses := make(map[string]string, len(flow.NodeFlow.Nodes))
	for _, definition := range flow.NodeFlow.Nodes {
		nodeState := panoramaquery.NodeInactive
		if index, exists := current[definition.ID]; exists {
			nodeState = state.attempts[index].State
		} else if waiting[definition.ID] {
			nodeState = panoramaquery.NodeWaiting
		}
		statuses[definition.ID] = nodeState
	}
	return statuses, nil
}

func recordNodeWaitingForStart(flow nodeFlowDef, state recordNodeState, current map[string]int) map[string]bool {
	incoming := make(map[string][]string, len(flow.Nodes))
	outgoing := make(map[string][]workflowNodeEdge, len(flow.Nodes))
	remaining := make(map[string]int, len(flow.Nodes))
	for _, edge := range flow.Edges {
		incoming[edge.To] = append(incoming[edge.To], edge.From)
		outgoing[edge.From] = append(outgoing[edge.From], edge)
		remaining[edge.To]++
	}
	ordered := make([]string, 0, len(flow.Nodes))
	ordered = append(ordered, flow.StartNodeID)
	for i := 0; i < len(ordered); i++ {
		for _, edge := range outgoing[ordered[i]] {
			remaining[edge.To]--
			if remaining[edge.To] == 0 {
				ordered = append(ordered, edge.To)
			}
		}
	}
	var waiting map[string]bool
	for _, nodeID := range ordered {
		if _, exists := current[nodeID]; exists {
			continue
		}
		parents := incoming[nodeID]
		selected := len(parents) == 0
		ready := true
		for _, parent := range parents {
			index, exists := current[parent]
			if !exists || state.attempts[index].State == panoramaquery.NodeActive {
				ready = false
				break
			}
			selected = selected || slices.Contains(state.attempts[index].SelectedSuccessorIDs, nodeID)
		}
		if ready && selected {
			if waiting == nil {
				waiting = make(map[string]bool)
			}
			waiting[nodeID] = true
		}
	}
	return waiting
}

func populatePanoramaNodePlanStatuses(ctx context.Context, access readAccess, record nodeRecord, flow recordFlowSnapshot,
	rows []panoramaMetricObjectRow, statuses map[string]string,
) error {
	if statuses == nil {
		var err error
		statuses, err = loadPanoramaNodePlanStatuses(ctx, access, record, flow)
		if err != nil {
			return err
		}
	}
	for i := range rows {
		rows[i].status = statuses[rows[i].nodeID]
	}
	return nil
}

func loadRecordPlanNodeSchedules(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) ([]recordPlanNodeSchedule, error) {
	var nodes []byte
	err := tx.QueryRowContext(ctx, `SELECT
		CASE WHEN plan.flow_config_revision = r.flow_config_revision AND plan.flow_key = r.flow_key
			THEN plan.node_schedules ELSE '[]'::jsonb END
	FROM records r LEFT JOIN LATERAL (
		SELECT revision, flow_config_revision, flow_key, node_schedules
		FROM record_plan_revisions
		WHERE tenant_id = r.tenant_id AND project_id = r.project_id AND record_id = r.id
		ORDER BY revision DESC LIMIT 1
	) plan ON true
	WHERE r.tenant_id = $1 AND r.project_id = $2 AND r.id = $3`, tenantID, projectID, recordID).Scan(&nodes)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, invisibleRecord()
	}
	if err != nil {
		return nil, err
	}
	var schedules []recordPlanNodeSchedule
	if err := json.Unmarshal(nodes, &schedules); err != nil {
		return nil, err
	}
	return schedules, nil
}

func recordNodePlanBaseline(schedules []recordPlanNodeSchedule, nodeID string) *itemSchedule {
	for i := range schedules {
		if schedules[i].NodeID == nodeID {
			return &schedules[i].Schedule
		}
	}
	return nil
}

func loadRecordNodeAssigneeSets(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (map[string][]string, error) {
	type assignment struct{ nodeID, memberID string }
	rows, err := tx.QueryContext(ctx, `SELECT owner.node_id, owner.member_id
		FROM record_node_assignees owner JOIN records r
		ON (r.tenant_id,r.project_id,r.id,r.type_id,r.flow_config_revision,r.flow_key)
		 = (owner.tenant_id,owner.project_id,owner.record_id,owner.type_id,owner.flow_config_revision,owner.flow_key)
		WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3)`, tenantID, projectID, recordID)
	if err != nil {
		return nil, err
	}
	entries, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (assignment, error) {
		var entry assignment
		err := row.Scan(&entry.nodeID, &entry.memberID)
		return entry, err
	})
	if err != nil {
		return nil, err
	}
	sets := make(map[string][]string)
	for _, entry := range entries {
		sets[entry.nodeID] = append(sets[entry.nodeID], entry.memberID)
	}
	for _, members := range sets {
		slices.Sort(members)
	}
	return sets, nil
}

func recordNodeProjectEditors(ctx context.Context, tx *sql.Tx, tenantID, projectID string, memberIDs []string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT pm.member_id FROM project_members pm
		JOIN tenant_members m ON (m.tenant_id,m.id)=(pm.tenant_id,pm.member_id)
		WHERE (pm.tenant_id,pm.project_id)=($1,$2) AND ($3::text[] IS NULL OR pm.member_id=ANY($3))
		AND `+activeRecordNodeEditorSQL, tenantID, projectID, memberIDs)
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, scanString)
}

func recordNodeAssignableEditors(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, memberIDs []string) ([]string, error) {
	rowVisible := authzsql.RowVisible(authzsql.Table("r"), authzsql.Ref("pm.member_id"), authzsql.Ref("pm.role='admin'"), authzsql.NotDeleted)
	query := `SELECT pm.member_id FROM project_members pm
		JOIN tenant_members m ON (m.tenant_id,m.id)=(pm.tenant_id,pm.member_id)
		JOIN records r ON (r.tenant_id,r.project_id,r.id)=(pm.tenant_id,pm.project_id,$3)
		WHERE (pm.tenant_id,pm.project_id)=($1,$2) AND ($4::text[] IS NULL OR pm.member_id=ANY($4))
		AND ` + activeRecordNodeEditorSQL + ` AND ` + rowVisible
	rows, err := tx.QueryContext(ctx, query, tenantID, projectID, recordID, memberIDs)
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, scanString)
}

func containsNodeRole(roles []string, assignments map[string][]string, memberID string) bool {
	return slices.ContainsFunc(roles, func(role string) bool { return slices.Contains(assignments[role], memberID) })
}

func recordNodeAssigneesFromEditors(roles map[string][]string, node workflowNode, explicit, editors []string) map[string]bool {
	eligible := make(map[string]bool)
	mode := effectiveNodeAssigneeMode(node)
	for _, memberID := range editors {
		assigned := slices.Contains(explicit, memberID)
		if mode == panoramaquery.NodeAssigneeModeRoleLinked {
			assigned = containsNodeRole(node.RoleIDs, roles, memberID)
		} else if mode == panoramaquery.NodeAssigneeModeRoleScope {
			assigned = assigned && containsNodeRole(node.RoleIDs, roles, memberID)
		}
		if assigned {
			eligible[memberID] = true
		}
	}
	return eligible
}

func resolveBusinessLineNodeGrant(ctx context.Context, access readAccess, record nodeRecord) (string, error) {
	if record.businessLineID == "" || record.archivedAt != nil || (!access.admin && !access.projectEditor) || access.subject.Kind() == authz.Installation {
		return "", nil
	}
	var role string
	err := access.tx.QueryRowContext(ctx, `WITH RECURSIVE ancestors(space_id, id, parent_id, active, depth) AS (
		SELECT line.space_id, line.id, line.parent_id, line.active, 1
		FROM records record
		JOIN projects project ON (project.tenant_id, project.id, project.space_id)
			= (record.tenant_id, record.project_id, record.business_line_space_id)
		JOIN space_business_lines line ON (line.tenant_id, line.space_id, line.id)
			= (record.tenant_id, project.space_id, record.business_line_id)
		WHERE (record.tenant_id, record.project_id, record.id, record.business_line_id) = ($1, $2, $3, $4)
			AND record.archived_at IS NULL
		UNION ALL
		SELECT parent.space_id, parent.id, parent.parent_id, parent.active, child.depth + 1
		FROM ancestors child
		JOIN space_business_lines parent ON (parent.tenant_id, parent.space_id, parent.id) = ($1, child.space_id, child.parent_id)
		WHERE child.depth < $6
	)
	SELECT COALESCE((
		SELECT grant_entry.role FROM ancestors line
		JOIN space_business_line_node_grants grant_entry ON (grant_entry.tenant_id, grant_entry.space_id, grant_entry.business_line_id, grant_entry.member_id)
			= ($1, line.space_id, line.id, $5)
		JOIN tenant_members member ON (member.tenant_id, member.id) = (grant_entry.tenant_id, grant_entry.member_id)
		WHERE (line.depth = 1 OR grant_entry.include_descendants) AND member.disabled_at IS NULL
			AND (SELECT bool_and(active) AND bool_or(parent_id IS NULL) FROM ancestors)
		ORDER BY (grant_entry.role = 'super_admin') DESC LIMIT 1
	), '')`, access.tenantID(), access.projectID, record.id, record.businessLineID, access.memberID(), panoramaquery.MaxBusinessLineDepth).Scan(&role)
	return role, err
}

func canReadRecordManualNode(ctx context.Context, access readAccess, record nodeRecord, node workflowNode, owner bool) (bool, error) {
	if !node.Restricted || owner || access.admin {
		return true, nil
	}
	delegation, err := resolveBusinessLineNodeGrant(ctx, access, record)
	return delegation == panoramaquery.BusinessLineNodeSuperAdmin, err
}

// Node personal & team workload projection.
type panoramaNodePersonalPlanMode struct {
	nodeID string
	mode   string
	pin    string
}

type panoramaNodePersonalPlanCandidate struct {
	node         workflowNode
	mode         panoramaNodePersonalPlanMode
	baseline     *itemSchedule
	owner        bool
	taskPlan     bool
	canEmitBlank bool
	knownEmpty   bool
}

type panoramaNodePlanEditors struct {
	linked, manual []string
}

func (editors panoramaNodePlanEditors) owners(record nodeRecord, node workflowNode, explicit []string) []string {
	relevant := editors.manual
	if effectiveNodeAssigneeMode(node) == panoramaquery.NodeAssigneeModeRoleLinked {
		relevant = editors.linked
	}
	return slices.Sorted(maps.Keys(recordNodeAssigneesFromEditors(record.roleAssignments, node, explicit, relevant)))
}

func loadPanoramaNodePlanEditors(ctx context.Context, access readAccess, record nodeRecord, nodes []workflowNode,
	sets map[string][]string,
) (panoramaNodePlanEditors, error) {
	var linkedMembers, manualMembers []string
	for _, node := range nodes {
		if effectiveNodeAssigneeMode(node) == panoramaquery.NodeAssigneeModeRoleLinked {
			for _, role := range node.RoleIDs {
				linkedMembers = append(linkedMembers, record.roleAssignments[role]...)
			}
		} else {
			manualMembers = append(manualMembers, sets[node.ID]...)
		}
	}
	var editors panoramaNodePlanEditors
	var err error
	if len(linkedMembers) != 0 {
		slices.Sort(linkedMembers)
		editors.linked, err = recordNodeProjectEditors(ctx, access.tx, access.tenantID(), access.projectID, slices.Compact(linkedMembers))
		if err != nil {
			return panoramaNodePlanEditors{}, err
		}
	}
	if len(manualMembers) != 0 {
		slices.Sort(manualMembers)
		editors.manual, err = recordNodeAssignableEditors(ctx, access.tx, access.tenantID(), access.projectID, record.id, slices.Compact(manualMembers))
		if err != nil {
			return panoramaNodePlanEditors{}, err
		}
	}
	return editors, nil
}

func loadPanoramaPlanAssigneeSets(ctx context.Context, access readAccess, recordID string, nodes []workflowNode,
	modes map[string]panoramaNodePersonalPlanMode,
) (map[string][]string, error) {
	if !slices.ContainsFunc(nodes, func(node workflowNode) bool {
		return modes[node.ID].mode != "" && effectiveNodeAssigneeMode(node) != panoramaquery.NodeAssigneeModeRoleLinked
	}) {
		return nil, nil
	}
	return loadRecordNodeAssigneeSets(ctx, access.tx, access.tenantID(), access.projectID, recordID)
}

func loadPanoramaNodePersonalPlanModes(ctx context.Context, access readAccess, recordID string, definitions []workflowNode, workload bool) (map[string]panoramaNodePersonalPlanMode, error) {
	var nodeIDs, configuredModes []string
	for _, node := range definitions {
		if recordNodeSupportsPersonalPlan(node) {
			nodeIDs = append(nodeIDs, node.ID)
			configuredModes = append(configuredModes, effectiveNodeScheduleMode(node))
		}
	}
	if len(nodeIDs) == 0 {
		return nil, nil
	}
	allowedModes := []string{panoramaquery.NodeScheduleModePerPerson, panoramaquery.NodeScheduleModeDynamic}
	if workload {
		allowedModes = append(allowedModes, panoramaquery.NodeScheduleModeNodeTotal)
	}
	rows, err := access.tx.QueryContext(ctx, `WITH record_pin AS MATERIALIZED (
		SELECT r.tenant_id,r.project_id,r.id,r.flow_config_revision,r.type_id,r.flow_key,
			`+recordWorkflowEpochForRecordSQL+` AS workflow_epoch FROM records r
		WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3) AND r.archived_at IS NULL AND r.terminated_at IS NULL
	)
	SELECT selected.node_id, COALESCE(head.mode,selected.configured_mode),
		jsonb_build_array(r.flow_config_revision,r.type_id,r.flow_key,r.workflow_epoch)::text
	FROM record_pin r CROSS JOIN unnest($4::text[],$5::text[]) selected(node_id,configured_mode)
	LEFT JOIN LATERAL (
		SELECT p.mode FROM record_node_personal_plan_revisions p WHERE `+recordNodePersonalPlanFlowMatch+`
		AND p.workflow_epoch=r.workflow_epoch AND p.node_id=selected.node_id ORDER BY p.revision DESC LIMIT 1
	) head ON true
	WHERE COALESCE(head.mode,selected.configured_mode)=ANY($6::text[])`,
		access.tenantID(), access.projectID, recordID, nodeIDs, configuredModes, allowedModes)
	if err != nil {
		return nil, err
	}
	modes, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (panoramaNodePersonalPlanMode, error) {
		var mode panoramaNodePersonalPlanMode
		err := row.Scan(&mode.nodeID, &mode.mode, &mode.pin)
		return mode, err
	})
	return indexBy(modes, func(mode panoramaNodePersonalPlanMode) string { return mode.nodeID }), err
}

type recordNodePlanContribution struct {
	memberID string
	schedule itemSchedule
}

func loadRecordNodePlanContributions(ctx context.Context, access readAccess, recordID, nodeID string, owners []string) ([]recordNodePlanContribution, error) {
	rows, err := access.tx.QueryContext(ctx, `SELECT owner.member_id, COALESCE(to_char(latest.start_date,'YYYY-MM-DD'),''),
		COALESCE(to_char(latest.due_date,'YYYY-MM-DD'),''),latest.estimate_minutes
		FROM records r CROSS JOIN unnest($5::text[]) owner(member_id)
		CROSS JOIN LATERAL (
			SELECT start_date,due_date,estimate_minutes FROM record_node_personal_plan_revisions p
			WHERE `+currentRecordNodePersonalPlan+` AND actor_member_id=owner.member_id AND change_kind='schedule'
			ORDER BY revision DESC LIMIT 1
		) latest
		WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3)
		AND (latest.start_date IS NOT NULL OR latest.due_date IS NOT NULL OR latest.estimate_minutes IS NOT NULL)`,
		access.tenantID(), access.projectID, recordID, nodeID, owners)
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, func(row platformdb.RowScanner) (recordNodePlanContribution, error) {
		var contribution recordNodePlanContribution
		err := row.Scan(&contribution.memberID, &contribution.schedule.StartDate, &contribution.schedule.DueDate, &contribution.schedule.EstimateMinutes)
		return contribution, err
	})
}

func loadPanoramaOwnNodeSchedule(ctx context.Context, access readAccess, recordID, nodeID string) (*itemSchedule, error) {
	entries, err := loadRecordNodePlanContributions(ctx, access, recordID, nodeID, []string{access.memberID()})
	if err != nil || len(entries) == 0 {
		return nil, err
	}
	return &entries[0].schedule, nil
}

func loadPanoramaCallerNodeTaskPlans(ctx context.Context, access readAccess, recordID string, nodeIDs []string) (map[string]bool, error) {
	if len(nodeIDs) == 0 {
		return nil, nil
	}
	rowVisible := authzsql.RowVisible(authzsql.Table("task"), authzsql.Param(5), authzsql.Param(6), authzsql.NotDeleted)
	query := `SELECT binding.owner_node_id, bool_or(task.estimate_minutes IS NOT NULL)
		FROM records r JOIN record_node_task_bindings binding ON ` + currentRecordTaskNodeScope + `
		JOIN records task ON (task.tenant_id,task.project_id,task.id)=(binding.tenant_id,binding.project_id,binding.task_id)
		JOIN record_assignees assignee ON (assignee.tenant_id,assignee.project_id,assignee.record_id,assignee.member_id)=
			(task.tenant_id,task.project_id,task.id,$5)
		WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3) AND binding.owner_node_id=ANY($4::text[])
		AND task.archived_at IS NULL AND task.terminated_at IS NULL AND (task.planned_start_date IS NOT NULL OR task.planned_due_date IS NOT NULL OR task.estimate_minutes IS NOT NULL)
		AND ` + rowVisible + ` GROUP BY binding.owner_node_id`
	rows, err := access.tx.QueryContext(ctx, query,
		access.tenantID(), access.projectID, recordID, nodeIDs, access.memberID(), access.admin)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	plans := make(map[string]bool)
	for rows.Next() {
		var id string
		var hasEstimate bool
		if err := rows.Scan(&id, &hasEstimate); err != nil {
			return nil, err
		}
		plans[id] = hasEstimate
	}
	return plans, rows.Err()
}

func projectPanoramaNodePlans(ctx context.Context, access readAccess, parent panoramaMetricObjectRow,
	remaining int, includeBlank bool, nodeIDs []string,
) ([]panoramaMetricObjectRow, error) {
	return projectPanoramaNodePlansMode(ctx, access, parent, remaining, true, includeBlank, nodeIDs)
}

func projectPanoramaNodePlansMode(ctx context.Context, access readAccess, parent panoramaMetricObjectRow,
	remaining int, workload, includeBlank bool, nodeIDs []string,
) ([]panoramaMetricObjectRow, error) {
	tx, tenantID, projectID, recordID := access.tx, access.tenantID(), access.projectID, parent.recordID
	flow, err := recordNodeFlow(ctx, tx, tenantID, projectID, recordID)
	if err != nil || flow == nil || flow.NodeFlow == nil {
		return nil, err
	}
	nodes := panoramaSelectedWorkloadNodes(flow.NodeFlow.Nodes, nodeIDs)
	modes, err := loadPanoramaNodePersonalPlanModes(ctx, access, recordID, nodes, workload)
	if err != nil || len(modes) == 0 {
		return nil, err
	}
	record, err := loadNodeRecord(ctx, tx, tenantID, projectID, recordID)
	if err != nil {
		return nil, err
	}
	sets, err := loadPanoramaPlanAssigneeSets(ctx, access, recordID, nodes, modes)
	if err != nil {
		return nil, err
	}
	candidates, err := preparePanoramaNodePersonalPlanCandidates(ctx, access, record, nodes, modes, sets, workload, includeBlank)
	if err != nil || len(candidates) == 0 {
		return nil, err
	}
	var statuses map[string]string
	if record.status != flow.NodeFlow.CompletedStatusID && slices.ContainsFunc(candidates, func(candidate panoramaNodePersonalPlanCandidate) bool {
		return candidate.canEmitBlank
	}) {
		statuses, err = loadPanoramaNodePlanStatuses(ctx, access, record, *flow)
		if err != nil {
			return nil, err
		}
	}
	var ownerNodes []workflowNode
	for _, candidate := range candidates {
		if candidate.mode.mode != panoramaquery.NodeScheduleModePerPerson && !candidate.knownEmpty {
			ownerNodes = append(ownerNodes, candidate.node)
		}
	}
	editors, err := loadPanoramaNodePlanEditors(ctx, access, record, ownerNodes, sets)
	if err != nil {
		return nil, err
	}
	var rows []panoramaMetricObjectRow
	memberID := access.memberID()
	for _, candidate := range candidates {
		node, mode := candidate.node, candidate.mode
		canEmitBlank := candidate.canEmitBlank && statuses[node.ID] == panoramaquery.NodeActive
		if candidate.knownEmpty && !canEmitBlank {
			continue
		}
		var owners []string
		if mode.mode != panoramaquery.NodeScheduleModePerPerson && !candidate.knownEmpty {
			owners = editors.owners(record, node, sets[node.ID])
		}
		var schedule *itemSchedule
		var components []itemSchedule
		var residual bool
		switch {
		case candidate.knownEmpty:
		case workload:
			schedule, components, residual, err = projectPanoramaNodeWorkload(ctx, access, recordID, candidate, owners)
		case mode.mode == panoramaquery.NodeScheduleModePerPerson:
			schedule, err = loadPanoramaOwnNodeSchedule(ctx, access, recordID, node.ID)
		default:
			_, schedule, _, err = projectRecordNodeDynamicPlan(ctx, access, recordID, node.ID, candidate.baseline, owners)
		}
		if err != nil {
			return nil, err
		}
		if schedule == nil && !canEmitBlank {
			continue
		}
		if len(rows) >= remaining {
			return nil, panoramaMetricObjectsLimit()
		}
		row := parent
		row.nodeID, row.name, row.memberID = node.ID, node.Name, memberID
		row.personalPlanScope = mode.pin + ":" + mode.mode
		row.plannedStartDate, row.plannedDueDate, row.estimateMinutes = schedule.columns()
		row.personalWorkloadSchedules = components
		row.personalWorkloadHasResidual = residual
		row.personalWorkloadResidualSynthetic = residual && mode.mode != panoramaquery.NodeScheduleModePerPerson && !candidate.owner
		row.workloadUnscheduled = schedule == nil
		rows = append(rows, row)
	}
	if len(rows) == 0 {
		return nil, nil
	}
	return rows, populatePanoramaNodePlanStatuses(ctx, access, record, *flow, rows, statuses)
}

func projectRecordNodeDynamicPlan(ctx context.Context, access readAccess, recordID, nodeID string,
	baseline *itemSchedule, owners []string,
) (*itemSchedule, *itemSchedule, recordNodeDynamicPlan, error) {
	var inputs recordNodeDynamicInputs
	err := visitRecordNodePlanningTasks(ctx, access, recordID, nodeID, false, func(schedule itemSchedule, assignees []string) error {
		return inputs.addTaskForAssignees(schedule, sortedRecordNodeTaskAssignees(assignees))
	})
	if err != nil {
		return nil, nil, recordNodeDynamicPlan{}, err
	}
	return inputs.allocate(baseline, owners, access.memberID())
}

func preparePanoramaNodePersonalPlanCandidates(ctx context.Context, access readAccess, record nodeRecord, nodes []workflowNode,
	modes map[string]panoramaNodePersonalPlanMode, sets map[string][]string, workload, includeBlank bool,
) ([]panoramaNodePersonalPlanCandidate, error) {
	var taskNodeIDs []string
	for _, node := range nodes {
		if mode, included := modes[node.ID]; included && (workload || mode.mode == panoramaquery.NodeScheduleModeDynamic) {
			taskNodeIDs = append(taskNodeIDs, node.ID)
		}
	}
	taskPlans, err := loadPanoramaCallerNodeTaskPlans(ctx, access, record.id, taskNodeIDs)
	if err != nil {
		return nil, err
	}
	memberID := access.memberID()
	var callerEditor []string
	if access.admin || access.projectEditor {
		callerEditor = []string{memberID}
	}
	var nodeSchedules []recordPlanNodeSchedule
	var schedulesLoaded bool
	var candidates []panoramaNodePersonalPlanCandidate
	for _, node := range nodes {
		mode, included := modes[node.ID]
		if !included {
			continue
		}
		owner := recordNodeAssigneesFromEditors(record.roleAssignments, node, sets[node.ID], callerEditor)[memberID]
		hasTaskEstimate, hasTaskPlan := taskPlans[node.ID]
		if !owner && !hasTaskPlan {
			continue
		}
		readable, err := canReadRecordManualNode(ctx, access, record, node, owner)
		if err != nil {
			return nil, err
		}
		if !readable {
			continue
		}
		candidate := panoramaNodePersonalPlanCandidate{
			node: node, mode: mode, owner: owner, taskPlan: hasTaskPlan,
			canEmitBlank: includeBlank && owner && node.TrackUnscheduled,
		}
		if mode.mode == panoramaquery.NodeScheduleModePerPerson {
			candidates = append(candidates, candidate)
			continue
		}
		if !schedulesLoaded {
			nodeSchedules, err = loadRecordPlanNodeSchedules(ctx, access.tx, access.tenantID(), access.projectID, record.id)
			if err != nil {
				return nil, err
			}
			schedulesLoaded = true
		}
		candidate.baseline = recordNodePlanBaseline(nodeSchedules, node.ID)
		if owner && !hasTaskEstimate && (!workload || !hasTaskPlan) {
			start, due, estimate := candidate.baseline.columns()
			if start == "" && due == "" && estimate == nil {
				if !candidate.canEmitBlank {
					continue
				}
				candidate.knownEmpty = true
			}
		}
		candidates = append(candidates, candidate)
	}
	return candidates, nil
}

// Dynamic node task allocation & workload composition.
type recordNodeDynamicPlan struct {
	baselineEstimateMinutes      *int64
	visibleTaskCount             int
	participantCount             int
	taskEstimateMinutes          int64
	allocatedEstimateMinutes     int64
	unallocatedEstimateMinutes   int64
	overAllocatedEstimateMinutes int64
}

type recordNodeDynamicContribution struct {
	startDate   string
	dueDate     string
	minutes     int64
	hasEstimate bool
}

type recordNodeDynamicInputs struct {
	visibleTaskCount  int
	taskMinutes       int64
	unassignedMinutes int64
	hasTaskEstimate   bool
	byMember          map[string]recordNodeDynamicContribution
}

func visitRecordNodePlanningTasks(ctx context.Context, access readAccess, recordID, nodeID string, onlyCallerTasks bool,
	visit func(itemSchedule, []string) error,
) error {
	rowVisible := authzsql.RowVisible(authzsql.Table("task"), authzsql.Param(5), authzsql.Param(6), authzsql.NotDeleted)
	const selectCols = `SELECT
		COALESCE(to_char(task.planned_start_date,'YYYY-MM-DD'),''),
		COALESCE(to_char(task.planned_due_date,'YYYY-MM-DD'),''),task.estimate_minutes,
		COALESCE((SELECT jsonb_agg(a.member_id ORDER BY a.member_id COLLATE "C")
			FROM record_assignees a
			JOIN project_members pm ON (pm.tenant_id,pm.project_id,pm.member_id)=(a.tenant_id,a.project_id,a.member_id)
			JOIN tenant_members tm ON (tm.tenant_id,tm.id)=(a.tenant_id,a.member_id)
			WHERE (a.tenant_id,a.project_id,a.record_id)=(task.tenant_id,task.project_id,task.id)
			AND tm.disabled_at IS NULL), '[]'::jsonb)
		FROM records r JOIN record_node_task_bindings binding ON ` + currentRecordTaskNodeScope + `
		JOIN records task ON (task.tenant_id,task.project_id,task.id)=(binding.tenant_id,binding.project_id,binding.task_id)
		WHERE (r.tenant_id,r.project_id,r.id,binding.owner_node_id)=($1,$2,$3,$4)
		AND task.archived_at IS NULL AND task.terminated_at IS NULL AND `
	var rows *sql.Rows
	var err error
	if onlyCallerTasks {
		query := selectCols + rowVisible + ` AND EXISTS (SELECT 1 FROM record_assignees caller
			WHERE (caller.tenant_id,caller.project_id,caller.record_id,caller.member_id)=(task.tenant_id,task.project_id,task.id,$5))`
		rows, err = access.tx.QueryContext(ctx, query, access.tenantID(), access.projectID, recordID, nodeID, access.memberID(), access.admin)
	} else {
		query := selectCols + rowVisible
		rows, err = access.tx.QueryContext(ctx, query, access.tenantID(), access.projectID, recordID, nodeID, access.memberID(), access.admin)
	}
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var schedule itemSchedule
		var assignees []byte
		if err := rows.Scan(&schedule.StartDate, &schedule.DueDate, &schedule.EstimateMinutes, &assignees); err != nil {
			return err
		}
		var memberIDs []string
		if err := json.Unmarshal(assignees, &memberIDs); err != nil {
			return err
		}
		if err := visit(schedule, memberIDs); err != nil {
			return err
		}
	}
	return rows.Err()
}

func (inputs *recordNodeDynamicInputs) addTaskForAssignees(schedule itemSchedule, memberIDs []string) error {
	inputs.visibleTaskCount++
	var minutes int64
	if schedule.EstimateMinutes != nil {
		minutes = int64(*schedule.EstimateMinutes)
		if minutes < 0 || minutes > math.MaxInt64-inputs.taskMinutes {
			return errors.New("dynamic node task estimates exceed the supported range")
		}
		inputs.hasTaskEstimate = true
		inputs.taskMinutes += minutes
	}
	if len(memberIDs) == 0 {
		inputs.unassignedMinutes += minutes
		return nil
	}
	if inputs.byMember == nil {
		inputs.byMember = make(map[string]recordNodeDynamicContribution)
	}
	for i, id := range memberIDs {
		entry := inputs.byMember[id]
		if schedule.StartDate != "" && (entry.startDate == "" || schedule.StartDate < entry.startDate) {
			entry.startDate = schedule.StartDate
		}
		entry.dueDate = max(entry.dueDate, schedule.DueDate)
		entry.minutes += recordNodeTaskShare(minutes, i, len(memberIDs))
		entry.hasEstimate = entry.hasEstimate || schedule.EstimateMinutes != nil
		inputs.byMember[id] = entry
	}
	return nil
}

func sortedRecordNodeTaskAssignees(memberIDs []string) []string {
	sorted := slices.Clone(memberIDs)
	slices.Sort(sorted)
	return slices.Compact(sorted)
}

func recordNodeTaskShare(minutes int64, index, count int) int64 {
	share := minutes / int64(count)
	if int64(index) < minutes%int64(count) {
		share++
	}
	return share
}

func (inputs recordNodeDynamicInputs) allocate(baseline *itemSchedule, owners []string, callerID string) (*itemSchedule, *itemSchedule, recordNodeDynamicPlan, error) {
	result := recordNodeDynamicPlan{visibleTaskCount: inputs.visibleTaskCount, taskEstimateMinutes: inputs.taskMinutes}
	var summary itemSchedule
	if baseline != nil {
		summary.StartDate, summary.DueDate = baseline.StartDate, baseline.DueDate
		if baseline.EstimateMinutes != nil {
			minutes := int64(*baseline.EstimateMinutes)
			if minutes < 0 {
				return nil, nil, recordNodeDynamicPlan{}, errors.New("dynamic node baseline estimate must be nonnegative")
			}
			result.baselineEstimateMinutes = &minutes
		}
	}
	total := inputs.taskMinutes
	if result.baselineEstimateMinutes != nil {
		total = max(total, *result.baselineEstimateMinutes)
		result.overAllocatedEstimateMinutes = total - *result.baselineEstimateMinutes
	}
	if total > int64(math.MaxInt) {
		return nil, nil, recordNodeDynamicPlan{}, errors.New("dynamic node estimate cannot be represented in a schedule")
	}
	if result.baselineEstimateMinutes != nil || inputs.hasTaskEstimate {
		minutes := int(total)
		summary.EstimateMinutes = &minutes
	}

	ownerIDs := slices.Clone(owners)
	slices.Sort(ownerIDs)
	ownerIDs = slices.Compact(ownerIDs)
	remaining := total - inputs.unassignedMinutes
	for id, contribution := range inputs.byMember {
		if _, owner := slices.BinarySearch(ownerIDs, id); !owner {
			result.participantCount++
			remaining -= contribution.minutes
		}
	}
	result.unallocatedEstimateMinutes = inputs.unassignedMinutes
	if len(ownerIDs) == 0 {
		result.unallocatedEstimateMinutes += remaining
	}
	result.allocatedEstimateMinutes = total - result.unallocatedEstimateMinutes

	var own itemSchedule
	if entry, participant := inputs.byMember[callerID]; callerID != "" && participant {
		own.StartDate, own.DueDate = entry.startDate, entry.dueDate
		if own.DueDate != "" && own.StartDate > own.DueDate {
			own.StartDate, own.DueDate = own.DueDate, own.StartDate
		}
		if entry.hasEstimate {
			minutes := int(entry.minutes)
			own.EstimateMinutes = &minutes
		}
	}
	if _, owner := slices.BinarySearch(ownerIDs, callerID); callerID != "" && owner {
		own.StartDate, own.DueDate = summary.StartDate, summary.DueDate
		if result.baselineEstimateMinutes != nil || inputs.byMember[callerID].hasEstimate {
			minutes := int(allocateRecordNodeDynamicOwner(remaining, ownerIDs, inputs.byMember, callerID))
			own.EstimateMinutes = &minutes
		}
	}
	return nonemptyDynamicSchedule(summary), nonemptyDynamicSchedule(own), result, nil
}

func allocateRecordNodeDynamicOwner(minutes int64, ownerIDs []string, contributions map[string]recordNodeDynamicContribution, callerID string) int64 {
	fixed, shared, remaining := splitRecordNodeDynamicOwnerPool(minutes, ownerIDs, contributions)
	if slices.Contains(fixed, callerID) {
		return contributions[callerID].minutes
	}
	index, _ := slices.BinarySearch(shared, callerID)
	return recordNodeTaskShare(remaining, index, len(shared))
}

func splitRecordNodeDynamicOwnerPool(minutes int64, ownerIDs []string, contributions map[string]recordNodeDynamicContribution) ([]string, []string, int64) {
	byFloor := slices.Clone(ownerIDs)
	slices.SortStableFunc(byFloor, func(a, b string) int {
		return cmp.Compare(contributions[b].minutes, contributions[a].minutes)
	})
	fixed := 0
	for fixed < len(byFloor) {
		floor := contributions[byFloor[fixed]].minutes
		if floor <= minutes/int64(len(byFloor)-fixed) {
			break
		}
		minutes -= floor
		fixed++
	}
	shared := byFloor[fixed:]
	slices.Sort(shared)
	return byFloor[:fixed], shared, minutes
}

func nonemptyDynamicSchedule(schedule itemSchedule) *itemSchedule {
	if schedule.StartDate == "" && schedule.DueDate == "" && schedule.EstimateMinutes == nil {
		return nil
	}
	return &schedule
}

type workloadScheduleDates struct {
	start, due string
}

type panoramaWorkloadTaskShares map[workloadScheduleDates]*int

func projectPanoramaNodeWorkload(ctx context.Context, access readAccess, recordID string,
	candidate panoramaNodePersonalPlanCandidate, owners []string,
) (*itemSchedule, []itemSchedule, bool, error) {
	manual := candidate.mode.mode == panoramaquery.NodeScheduleModePerPerson
	var own *itemSchedule
	if manual && candidate.owner {
		var err error
		own, err = loadPanoramaOwnNodeSchedule(ctx, access, recordID, candidate.node.ID)
		if err != nil {
			return nil, nil, false, err
		}
	}
	var inputs recordNodeDynamicInputs
	taskShares := make(panoramaWorkloadTaskShares)
	if !manual || candidate.taskPlan {
		caller := access.memberID()
		err := visitRecordNodePlanningTasks(ctx, access, recordID, candidate.node.ID, manual, func(schedule itemSchedule, assignees []string) error {
			assignees = sortedRecordNodeTaskAssignees(assignees)
			if !manual {
				if err := inputs.addTaskForAssignees(schedule, assignees); err != nil {
					return err
				}
			}
			if index, assigned := slices.BinarySearch(assignees, caller); assigned && nonemptyDynamicSchedule(schedule) != nil {
				return taskShares.add(panoramaNodeTaskShareSchedule(schedule, index, len(assignees)))
			}
			return nil
		})
		if err != nil {
			return nil, nil, false, err
		}
	}
	if !manual {
		var err error
		_, own, _, err = inputs.allocate(candidate.baseline, owners, access.memberID())
		if err != nil {
			return nil, nil, false, err
		}
	}
	schedule, components, err := composePanoramaNodeWorkload(own, taskShares)
	return schedule, components, own != nil, err
}

func panoramaNodeTaskShareSchedule(schedule itemSchedule, index, assigneeCount int) itemSchedule {
	if schedule.EstimateMinutes != nil {
		minutes := int(recordNodeTaskShare(int64(*schedule.EstimateMinutes), index, assigneeCount))
		schedule.EstimateMinutes = &minutes
	}
	return schedule
}

func (shares panoramaWorkloadTaskShares) add(schedule itemSchedule) error {
	dates := workloadScheduleDates{start: schedule.StartDate, due: schedule.DueDate}
	if schedule.EstimateMinutes == nil {
		if _, exists := shares[dates]; !exists {
			shares[dates] = nil
		}
		return nil
	}
	minutes := *schedule.EstimateMinutes
	if minutes < 0 {
		return errors.New("node workload estimates exceed the supported range")
	}
	if total := shares[dates]; total != nil {
		if minutes > math.MaxInt-*total {
			return errors.New("node workload estimates exceed the supported range")
		}
		*total += minutes
	} else {
		shares[dates] = &minutes
	}
	return nil
}

func composePanoramaNodeWorkload(own *itemSchedule, taskShares panoramaWorkloadTaskShares) (*itemSchedule, []itemSchedule, error) {
	if own == nil && len(taskShares) == 0 {
		return nil, nil, nil
	}
	var full itemSchedule
	var bounds workloadScheduleBounds
	var taskMinutes int
	components := []itemSchedule{}
	for dates, minutes := range taskShares {
		bounds.add(dates.start, dates.due)
		components = append(components, itemSchedule{StartDate: dates.start, DueDate: dates.due, EstimateMinutes: minutes})
		if minutes == nil {
			continue
		}
		if *minutes > math.MaxInt-taskMinutes {
			return nil, nil, errors.New("node workload estimates exceed the supported range")
		}
		taskMinutes += *minutes
		full.EstimateMinutes = &taskMinutes
	}
	if own != nil {
		bounds.add(own.StartDate, own.DueDate)
		residual := *own
		if own.EstimateMinutes != nil {
			minutes := max(*own.EstimateMinutes-taskMinutes, 0)
			residual.EstimateMinutes = &minutes
			total := max(*own.EstimateMinutes, taskMinutes)
			full.EstimateMinutes = &total
		}
		components = append(components, residual)
	}
	if bounds.hasStart {
		full.StartDate = bounds.first
	}
	if bounds.hasDue {
		full.DueDate = bounds.last
	}
	return &full, components, nil
}

type workloadScheduleBounds struct {
	first, last      string
	hasStart, hasDue bool
}

func (bounds *workloadScheduleBounds) add(start, due string) {
	bounds.hasStart = bounds.hasStart || start != ""
	bounds.hasDue = bounds.hasDue || due != ""
	for _, date := range [...]string{start, due} {
		if date == "" {
			continue
		}
		if bounds.first == "" || date < bounds.first {
			bounds.first = date
		}
		bounds.last = max(bounds.last, date)
	}
}

// Team node workload projection.
func projectPanoramaMetricTeamWorkload(ctx context.Context, access readAccess, parent panoramaMetricObjectRow,
	teamMembers panoramaWorkloadMembers, remaining int, includeBlank bool, nodeIDs []string,
) ([]panoramaMetricObjectRow, error) {
	tx, tenantID, projectID := access.tx, access.tenantID(), access.projectID
	record, err := loadNodeRecord(ctx, tx, tenantID, projectID, parent.recordID)
	if err != nil {
		return nil, err
	}
	flow, err := recordNodeFlow(ctx, tx, tenantID, projectID, record.id)
	if err != nil || flow == nil || flow.NodeFlow == nil {
		return nil, err
	}
	candidates := panoramaSelectedWorkloadNodes(flow.NodeFlow.Nodes, nodeIDs)
	modes, err := loadPanoramaNodePersonalPlanModes(ctx, access, record.id, candidates, true)
	if err != nil || len(modes) == 0 {
		return nil, err
	}
	sets, err := loadPanoramaPlanAssigneeSets(ctx, access, record.id, candidates, modes)
	if err != nil {
		return nil, err
	}
	var callerEditor []string
	if access.admin || access.projectEditor {
		callerEditor = []string{access.memberID()}
	}
	var nodes []workflowNode
	for _, node := range candidates {
		if _, supported := modes[node.ID]; !supported {
			continue
		}
		callerOwns := recordNodeAssigneesFromEditors(record.roleAssignments, node, sets[node.ID], callerEditor)[access.memberID()]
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
	availability, err := loadPanoramaTeamPlanAvailability(ctx, access, record.id, nodes, modes)
	if err != nil {
		return nil, err
	}
	editors, err := loadPanoramaNodePlanEditors(ctx, access, record, nodes, sets)
	if err != nil {
		return nil, err
	}
	var nodeSchedules []recordPlanNodeSchedule
	var schedulesLoaded bool
	var statuses map[string]string
	var rows []panoramaMetricObjectRow
	for _, node := range nodes {
		mode := modes[node.ID]
		owners := editors.owners(record, node, sets[node.ID])
		var baseline *itemSchedule
		if mode.mode != panoramaquery.NodeScheduleModePerPerson && len(owners) != 0 {
			if !schedulesLoaded {
				nodeSchedules, err = loadRecordPlanNodeSchedules(ctx, tx, tenantID, projectID, record.id)
				if err != nil {
					return nil, err
				}
				schedulesLoaded = true
			}
			baseline = recordNodePlanBaseline(nodeSchedules, node.ID)
		}
		subjects, err := loadPanoramaTeamNodeWorkloads(ctx, access, record.id, node.ID, mode.mode, baseline, owners,
			availability[node.ID], teamMembers, remaining-len(rows))
		if err != nil {
			return nil, err
		}
		if includeBlank && node.TrackUnscheduled && record.status != flow.NodeFlow.CompletedStatusID {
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
				if statuses[node.ID] == panoramaquery.NodeActive {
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
			row.nodeID, row.name, row.memberID = node.ID, node.Name, memberID
			row.personalPlanScope = mode.pin + ":" + mode.mode
			row.plannedStartDate, row.plannedDueDate, row.estimateMinutes = schedule.columns()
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

func loadPanoramaTeamPlanAvailability(ctx context.Context, access readAccess, recordID string, nodes []workflowNode,
	modes map[string]panoramaNodePersonalPlanMode,
) (map[string]panoramaTeamPlanAvailability, error) {
	nodeIDs := make([]string, 0, len(nodes))
	var manualIDs []string
	for _, node := range nodes {
		nodeIDs = append(nodeIDs, node.ID)
		if modes[node.ID].mode == panoramaquery.NodeScheduleModePerPerson {
			manualIDs = append(manualIDs, node.ID)
		}
	}
	rowVisible := authzsql.RowVisible(authzsql.Table("task"), authzsql.Param(5), authzsql.Param(6), authzsql.NotDeleted)
	query := `WITH team_task_plan_nodes AS (
		SELECT DISTINCT binding.owner_node_id
		FROM records r JOIN record_node_task_bindings binding ON ` + currentRecordTaskNodeScope + `
		JOIN records task ON (task.tenant_id,task.project_id,task.id)=(binding.tenant_id,binding.project_id,binding.task_id)
		WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3) AND binding.owner_node_id=ANY($4::text[])
		AND task.archived_at IS NULL AND task.terminated_at IS NULL AND (task.planned_start_date IS NOT NULL OR task.planned_due_date IS NOT NULL OR task.estimate_minutes IS NOT NULL)
		AND ` + rowVisible + `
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
		SELECT 1 FROM record_node_personal_plan_revisions p WHERE ` + recordNodePersonalPlanFlowMatch + `
		AND p.workflow_epoch=` + recordWorkflowEpochForRecordSQL + ` AND p.node_id=selected.node_id AND p.change_kind='schedule'
		AND (p.start_date IS NOT NULL OR p.due_date IS NOT NULL OR p.estimate_minutes IS NOT NULL)
	)`
	rows, err := access.tx.QueryContext(ctx, query,
		access.tenantID(), access.projectID, recordID, nodeIDs, access.memberID(), access.admin, manualIDs)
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
	plan       *itemSchedule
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

func loadPanoramaTeamNodeWorkloads(ctx context.Context, access readAccess, recordID, nodeID, mode string, baseline *itemSchedule,
	owners []string, availability panoramaTeamPlanAvailability, teamMembers panoramaWorkloadMembers, limit int,
) (panoramaTeamNodeWorkloads, error) {
	workloads := make(panoramaTeamNodeWorkloads)
	manual := mode == panoramaquery.NodeScheduleModePerPerson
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

func loadPanoramaTeamNodeTaskShares(ctx context.Context, access readAccess, recordID, nodeID string, workloads panoramaTeamNodeWorkloads,
	allocateOwners bool, inputs *recordNodeDynamicInputs, teamMembers panoramaWorkloadMembers, limit int,
) error {
	return visitRecordNodePlanningTasks(ctx, access, recordID, nodeID, false, func(schedule itemSchedule, assignees []string) error {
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
	baseline *itemSchedule, owners []string, teamMembers panoramaWorkloadMembers, limit int,
) error {
	_, _, totals, err := inputs.allocate(baseline, owners, "")
	if err != nil {
		return err
	}
	pool := totals.allocatedEstimateMinutes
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

func (workloads panoramaTeamNodeWorkloads) setDynamicOwnerPlan(memberID string, baseline *itemSchedule, contribution recordNodeDynamicContribution,
	minutes int64, limit int,
) error {
	startDate, dueDate, baselineEstimate := baseline.columns()
	plan := itemSchedule{StartDate: startDate, DueDate: dueDate}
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

// Work item & direct subtask workloads.
type panoramaWorkloadSchedule struct {
	itemSchedule
	unscheduled bool
}

type panoramaRecordWorkloadSchedule struct {
	id              string
	schedule        panoramaWorkloadSchedule
	rawRange        []byte
	teamRule        *actionRule
	creatorMemberID string
	callerAssignee  bool
	callerRoleIDs   []string
}

func (item panoramaRecordWorkloadSchedule) allowsTeamWorkload(ctx context.Context, access readAccess) (bool, error) {
	if item.teamRule == nil || access.subject.Kind() == authz.Installation {
		return false, nil
	}
	if access.admin {
		return true, nil
	}
	memberID := access.memberID()
	if memberID == "" {
		return false, nil
	}
	rule := item.teamRule
	if (rule.ProjectEditors && access.projectEditor) ||
		(rule.Creator && item.creatorMemberID == memberID) ||
		(rule.Assignees && item.callerAssignee) ||
		slices.ContainsFunc(rule.RoleIDs, func(roleID string) bool { return slices.Contains(item.callerRoleIDs, roleID) }) {
		return true, nil
	}
	return access.matchesGroups(ctx, rule.GroupIDs)
}

func scanPanoramaRecordWorkloadSchedule(row platformdb.RowScanner, prefix ...any) (panoramaRecordWorkloadSchedule, error) {
	var item panoramaRecordWorkloadSchedule
	var rule, roles []byte
	if err := row.Scan(append(prefix, &item.id, &item.schedule.StartDate, &item.schedule.DueDate, &item.schedule.EstimateMinutes, &item.rawRange,
		&item.schedule.unscheduled, &rule, &item.creatorMemberID, &item.callerAssignee, &roles)...); err != nil {
		return item, err
	}
	if len(rule) == 0 {
		return item, nil
	}
	if err := json.Unmarshal(rule, &item.teamRule); err != nil {
		return item, err
	}
	return item, json.Unmarshal(roles, &item.callerRoleIDs)
}

func loadPanoramaRecordWorkloads(ctx context.Context, tx *sql.Tx, subject authz.Subject, sources []panoramaQuerySource,
	parentsBySource [][]panoramaMetricObjectRow, team, includeDirectSubtasks bool, teamMembers panoramaWorkloadTeamScope, includeBlank bool,
) ([]panoramaMetricObjectRow, error) {
	if subject.Kind() == authz.Installation {
		return nil, applicationOperationForbidden()
	}
	rows := []panoramaMetricObjectRow{}
	onlyMember := subject.MemberID()
	if team {
		onlyMember = ""
	}
	for index, source := range sources {
		parents := parentsBySource[index]
		if len(parents) == 0 || (!source.isTask && (source.overallSchedule == nil || len(source.overallSchedule.RoleIDs) == 0)) ||
			(team && !source.teamWorkloadEnabled) {
			continue
		}
		byID := indexBy(parents, func(parent panoramaMetricObjectRow) string { return parent.recordID })
		schedules, err := loadPanoramaRecordWorkloadSchedules(ctx, tx, source, slices.Sorted(maps.Keys(byID)), team, includeBlank)
		if err != nil {
			return nil, err
		}
		if len(schedules) == 0 {
			continue
		}
		var roleIDs []string
		if !source.isTask {
			roleIDs = source.overallSchedule.RoleIDs
		}
		rows, err = appendPanoramaRecordWorkloadRows(ctx, tx, source.access, roleIDs, byID, schedules, onlyMember,
			teamMembers.forProject(source.access.projectID), rows)
		if err != nil {
			return nil, err
		}
	}
	if includeDirectSubtasks {
		return appendPanoramaDirectSubtaskWorkloads(ctx, tx, sources, parentsBySource, team, onlyMember, teamMembers, includeBlank, rows)
	}
	return rows, nil
}

func loadPanoramaRecordWorkloadSchedules(ctx context.Context, tx *sql.Tx, source panoramaQuerySource, recordIDs []string, team, includeBlank bool) (map[string]panoramaWorkloadSchedule, error) {
	access := source.access
	rowVisible := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(4), authzsql.Param(5), authzsql.NotDeleted)
	var dbRows *sql.Rows
	var err error
	if source.isTask {
		if team {
			query := `SELECT r.id,` + panoramaTaskWorkloadScheduleSQL + `,
				($7::boolean AND ` + panoramaTaskWorkloadScheduleBlankSQL + ` AND ` + panoramaRecordWorkloadOpenStatusSQL + `)` +
				panoramaTeamActionColsSQL + `
				FROM records r JOIN entity_types kind ON (kind.tenant_id,kind.project_id,kind.id)=(r.tenant_id,r.project_id,r.type_id)
				JOIN tasks task ON (task.tenant_id,task.project_id,task.id)=(r.tenant_id,r.project_id,r.id)
				WHERE (r.tenant_id,r.project_id,r.type_id)=($1,$2,$6) AND r.id=ANY($3::uuid[]) AND r.archived_at IS NULL AND r.terminated_at IS NULL
				AND kind.is_task AND ` + panoramaTaskWorkloadUnboundSQL + ` AND ` + panoramaTeamWorkloadEnabledSQL + `
				AND ` + rowVisible
			dbRows, err = tx.QueryContext(ctx, query, access.tenantID(), access.projectID, recordIDs, access.memberID(), access.admin, source.source.TypeID, includeBlank)
		} else {
			query := `SELECT r.id,` + panoramaTaskWorkloadScheduleSQL + `,
				($7::boolean AND ` + panoramaTaskWorkloadScheduleBlankSQL + ` AND ` + panoramaRecordWorkloadOpenStatusSQL + `)` +
				panoramaPersonalActionColsSQL + `
				FROM records r JOIN entity_types kind ON (kind.tenant_id,kind.project_id,kind.id)=(r.tenant_id,r.project_id,r.type_id)
				JOIN tasks task ON (task.tenant_id,task.project_id,task.id)=(r.tenant_id,r.project_id,r.id)
				WHERE (r.tenant_id,r.project_id,r.type_id)=($1,$2,$6) AND r.id=ANY($3::uuid[]) AND r.archived_at IS NULL AND r.terminated_at IS NULL
				AND kind.is_task AND ` + panoramaTaskWorkloadUnboundSQL + `
				AND ` + rowVisible
			dbRows, err = tx.QueryContext(ctx, query, access.tenantID(), access.projectID, recordIDs, access.memberID(), access.admin, source.source.TypeID, includeBlank)
		}
	} else {
		definition := source.overallSchedule
		dateReadable := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("date_field"), authzsql.Param(4), authzsql.Param(5))
		estReadable := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("estimate_field"), authzsql.Param(4), authzsql.Param(5))
		const overallJoinsAndPreds = `
			FROM records r JOIN entity_types kind ON (kind.tenant_id,kind.project_id,kind.id)=(r.tenant_id,r.project_id,r.type_id)
			JOIN field_defs date_field ON (date_field.tenant_id,date_field.project_id,date_field.type_id,date_field.id,date_field.kind)
				=(r.tenant_id,r.project_id,r.type_id,$7,'date_range')
			JOIN field_defs estimate_field ON (estimate_field.tenant_id,estimate_field.project_id,estimate_field.type_id,estimate_field.id,estimate_field.kind)
				=(r.tenant_id,r.project_id,r.type_id,$8,'number')
			CROSS JOIN LATERAL (SELECT CASE WHEN jsonb_typeof(r.attributes->estimate_field.id)='number'
				THEN (r.attributes->>estimate_field.id)::numeric END AS minutes) estimate
			WHERE (r.tenant_id,r.project_id,r.type_id)=($1,$2,$6) AND r.id=ANY($3::uuid[]) AND r.archived_at IS NULL AND r.terminated_at IS NULL
			AND NOT kind.is_task AND NOT EXISTS (SELECT 1 FROM project_record_flows flow
				WHERE (flow.tenant_id,flow.project_id,flow.config_revision,flow.type_id,flow.flow_key)
				=(r.tenant_id,r.project_id,r.flow_config_revision,r.type_id,r.flow_key) AND jsonb_typeof(flow.snapshot->'nodeFlow')='object')`
		const overallSelect = `SELECT r.id,''::text,''::text,CASE WHEN estimate.minutes BETWEEN 0 AND 525600 AND trunc(estimate.minutes)=estimate.minutes
			THEN estimate.minutes::integer END,r.attributes->date_field.id,
			($9::boolean AND COALESCE(r.attributes->date_field.id,'null'::jsonb)='null'::jsonb
				AND COALESCE(r.attributes->estimate_field.id,'null'::jsonb)='null'::jsonb AND ` + panoramaRecordWorkloadOpenStatusSQL + `)`
		if team {
			query := overallSelect + panoramaTeamActionColsSQL + overallJoinsAndPreds +
				` AND ` + dateReadable + ` AND ` + estReadable + ` AND ` + panoramaTeamWorkloadEnabledSQL + ` AND ` + rowVisible
			dbRows, err = tx.QueryContext(ctx, query, access.tenantID(), access.projectID, recordIDs, access.memberID(), access.admin,
				source.source.TypeID, definition.DateRangeFieldID, definition.EstimateFieldID, includeBlank)
		} else {
			query := overallSelect + panoramaPersonalActionColsSQL + overallJoinsAndPreds +
				` AND ` + dateReadable + ` AND ` + estReadable + ` AND ` + rowVisible
			dbRows, err = tx.QueryContext(ctx, query, access.tenantID(), access.projectID, recordIDs, access.memberID(), access.admin,
				source.source.TypeID, definition.DateRangeFieldID, definition.EstimateFieldID, includeBlank)
		}
	}
	if err != nil {
		return nil, err
	}
	candidates, err := platformdb.ScanRows(dbRows, func(row platformdb.RowScanner) (panoramaRecordWorkloadSchedule, error) {
		return scanPanoramaRecordWorkloadSchedule(row)
	})
	if err != nil {
		return nil, err
	}
	schedules := make(map[string]panoramaWorkloadSchedule, len(candidates))
	for _, candidate := range candidates {
		if team {
			allowed, err := candidate.allowsTeamWorkload(ctx, access)
			if err != nil {
				return nil, err
			}
			if !allowed {
				continue
			}
		}
		schedule := candidate.schedule
		if len(candidate.rawRange) != 0 {
			if dates, err := parseFieldDateRange(candidate.rawRange); err == nil {
				schedule.StartDate, schedule.DueDate = dates.StartDate, dates.EndDate
			}
		}
		if schedule.unscheduled || nonemptyDynamicSchedule(schedule.itemSchedule) != nil {
			schedules[candidate.id] = schedule
		}
	}
	return schedules, nil
}

func appendPanoramaRecordWorkloadRows(ctx context.Context, tx *sql.Tx, access readAccess, roleIDs []string, items map[string]panoramaMetricObjectRow,
	schedules map[string]panoramaWorkloadSchedule, onlyMember string, teamMembers panoramaWorkloadMembers, result []panoramaMetricObjectRow,
) ([]panoramaMetricObjectRow, error) {
	sortedIDs := slices.Sorted(maps.Keys(schedules))
	var assignments *sql.Rows
	var err error
	if len(roleIDs) != 0 {
		assignments, err = tx.QueryContext(ctx, `SELECT a.record_id, a.role_id, jsonb_agg(a.member_id ORDER BY a.member_id COLLATE "C")
			FROM record_role_assignments a
			JOIN records r ON (r.tenant_id,r.project_id,r.id)=(a.tenant_id,a.project_id,a.record_id)
			JOIN project_members pm ON (pm.tenant_id,pm.project_id,pm.member_id)=(a.tenant_id,a.project_id,a.member_id)
			JOIN tenant_members tm ON (tm.tenant_id,tm.id)=(a.tenant_id,a.member_id)
			WHERE (a.tenant_id,a.project_id)=($1,$2) AND a.record_id=ANY($3::uuid[]) AND tm.disabled_at IS NULL
			AND a.role_id=ANY($4::text[]) AND NOT COALESCE(r.inactive_role_ids ? a.role_id,false)
			GROUP BY a.record_id,a.role_id ORDER BY a.record_id`,
			access.tenantID(), access.projectID, sortedIDs, roleIDs)
	} else {
		assignments, err = tx.QueryContext(ctx, `SELECT a.record_id, ''::text, jsonb_agg(a.member_id ORDER BY a.member_id COLLATE "C")
			FROM record_assignees a
			JOIN records r ON (r.tenant_id,r.project_id,r.id)=(a.tenant_id,a.project_id,a.record_id)
			JOIN project_members pm ON (pm.tenant_id,pm.project_id,pm.member_id)=(a.tenant_id,a.project_id,a.member_id)
			JOIN tenant_members tm ON (tm.tenant_id,tm.id)=(a.tenant_id,a.member_id)
			WHERE (a.tenant_id,a.project_id)=($1,$2) AND a.record_id=ANY($3::uuid[]) AND tm.disabled_at IS NULL
			GROUP BY a.record_id ORDER BY a.record_id`,
			access.tenantID(), access.projectID, sortedIDs)
	}
	if err != nil {
		return nil, err
	}
	defer assignments.Close()
	var recordID string
	membersByRole := make(map[string][]string)
	appendRecord := func() error {
		schedule := schedules[recordID]
		minutes, err := splitPanoramaRecordWorkload(schedule.EstimateMinutes, membersByRole, onlyMember, teamMembers, panoramaquery.MaxPanoramaMetricObjects-len(result))
		if err != nil {
			return err
		}
		for _, memberID := range slices.Sorted(maps.Keys(minutes)) {
			row := items[recordID]
			row.name, row.status, row.memberID = row.recordTitle, row.recordStatus, memberID
			row.workloadTask = len(roleIDs) == 0
			row.workloadUnscheduled = schedule.unscheduled
			row.plannedStartDate, row.plannedDueDate = schedule.StartDate, schedule.DueDate
			if schedule.EstimateMinutes != nil {
				share := minutes[memberID]
				row.estimateMinutes = &share
			}
			result = append(result, row)
		}
		return nil
	}
	for assignments.Next() {
		var id, roleID string
		var raw []byte
		if err := assignments.Scan(&id, &roleID, &raw); err != nil {
			return nil, err
		}
		if recordID != id {
			if err := appendRecord(); err != nil {
				return nil, err
			}
			recordID = id
			clear(membersByRole)
		}
		var members []string
		if err := json.Unmarshal(raw, &members); err != nil {
			return nil, err
		}
		membersByRole[roleID] = members
	}
	if err := assignments.Err(); err != nil {
		return nil, err
	}
	if err := appendRecord(); err != nil {
		return nil, err
	}
	return result, nil
}

func splitPanoramaRecordWorkload(estimate *int, membersByRole map[string][]string, onlyMember string,
	teamMembers panoramaWorkloadMembers, remaining int,
) (map[string]int, error) {
	var roleIDs []string
	for roleID, members := range membersByRole {
		if len(members) != 0 {
			roleIDs = append(roleIDs, roleID)
		}
	}
	slices.Sort(roleIDs)
	minutes := make(map[string]int)
	for roleIndex, roleID := range roleIDs {
		members := sortedRecordNodeTaskAssignees(membersByRole[roleID])
		var roleMinutes int64
		if estimate != nil {
			roleMinutes = recordNodeTaskShare(int64(*estimate), roleIndex, len(roleIDs))
		}
		first, last := 0, len(members)
		if onlyMember != "" {
			index, found := slices.BinarySearch(members, onlyMember)
			if !found {
				continue
			}
			first, last = index, index+1
		}
		for index := first; index < last; index++ {
			memberID := members[index]
			if !teamMembers.includes(memberID) {
				continue
			}
			if _, known := minutes[memberID]; !known && len(minutes) >= remaining {
				return nil, errs.Invalid("panorama_metric_object_limit", "全景指标的工作项投入对象超过 5000 条，请缩小查询范围")
			}
			minutes[memberID] += int(recordNodeTaskShare(roleMinutes, index, len(members)))
		}
	}
	return minutes, nil
}

type panoramaSubtaskWorkloadScope struct {
	access  readAccess
	parents map[string]int
}

type panoramaSubtaskWorkloadCandidate struct {
	item     panoramaMetricObjectRow
	schedule panoramaRecordWorkloadSchedule
}

func appendPanoramaDirectSubtaskWorkloads(ctx context.Context, tx *sql.Tx, sources []panoramaQuerySource,
	parentsBySource [][]panoramaMetricObjectRow, team bool, onlyMember string, teamMembers panoramaWorkloadTeamScope, includeBlank bool, result []panoramaMetricObjectRow,
) ([]panoramaMetricObjectRow, error) {
	projects := make(map[string]*panoramaSubtaskWorkloadScope)
	for index, parents := range parentsBySource {
		if len(parents) == 0 {
			continue
		}
		source := sources[index]
		projectID := source.access.projectID
		scope := projects[projectID]
		if scope == nil {
			scope = &panoramaSubtaskWorkloadScope{access: source.access, parents: make(map[string]int)}
			projects[projectID] = scope
		}
		for _, parent := range parents {
			scope.parents[parent.recordID] = index
		}
	}
	for _, projectID := range slices.Sorted(maps.Keys(projects)) {
		scope := projects[projectID]
		members := teamMembers.forProject(projectID)
		if members != nil && len(members) == 0 {
			continue
		}
		parentIDs := slices.Sorted(maps.Keys(scope.parents))
		var selectedIDs []string
		if members != nil {
			selectedIDs = slices.Sorted(maps.Keys(members))
		}
		var afterID string
		for {
			batch, err := queryPanoramaSubtaskWorkloadBatch(ctx, tx, scope.access, parentIDs, afterID, team, selectedIDs, includeBlank)
			if err != nil {
				return nil, err
			}
			items := make(map[string]panoramaMetricObjectRow, len(batch))
			schedules := make(map[string]panoramaWorkloadSchedule, len(batch))
			for _, child := range batch {
				if team {
					allowed, err := child.schedule.allowsTeamWorkload(ctx, scope.access)
					if err != nil {
						return nil, err
					}
					if !allowed {
						continue
					}
				}
				child.item.sourceIndex = scope.parents[child.item.parentRecordID]
				items[child.item.recordID], schedules[child.item.recordID] = child.item, child.schedule.schedule
			}
			if len(schedules) != 0 {
				result, err = appendPanoramaRecordWorkloadRows(ctx, tx, scope.access, nil, items, schedules, onlyMember, members, result)
				if err != nil {
					return nil, err
				}
			}
			if len(batch) < panoramaquery.MaxPanoramaMetricObjectParents {
				break
			}
			afterID = batch[len(batch)-1].item.recordID
		}
	}
	return result, nil
}

func queryPanoramaSubtaskWorkloadBatch(ctx context.Context, tx *sql.Tx, access readAccess, parentIDs []string,
	afterID string, team bool, selectedIDs []string, includeBlank bool,
) ([]panoramaSubtaskWorkloadCandidate, error) {
	after := sql.NullString{String: afterID, Valid: afterID != ""}
	rowVisible := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(4), authzsql.Param(5), authzsql.NotDeleted)
	const subtaskFromWhere = `
		FROM records owner
		JOIN tasks task ON (task.tenant_id,task.project_id,task.owner_id)=(owner.tenant_id,owner.project_id,owner.id)
		JOIN records r ON (r.tenant_id,r.project_id,r.id)=(task.tenant_id,task.project_id,task.id)
		JOIN entity_types kind ON (kind.tenant_id,kind.project_id,kind.id)=(r.tenant_id,r.project_id,r.type_id) AND kind.is_task
		WHERE (owner.tenant_id,owner.project_id)=($1,$2) AND owner.id=ANY($3::uuid[]) AND owner.archived_at IS NULL AND owner.terminated_at IS NULL
		AND NOT (r.id=ANY($3::uuid[])) AND r.archived_at IS NULL AND r.terminated_at IS NULL AND ($6::uuid IS NULL OR r.id > $6::uuid)
		AND (NOT ` + panoramaTaskWorkloadScheduleBlankSQL + ` OR ($8::boolean AND ` + panoramaRecordWorkloadOpenStatusSQL + `))
		AND ` + panoramaTaskWorkloadUnboundSQL + ` AND `
	const subtaskSelectPrefix = `SELECT owner.id,r.type_id,kind.name,r.title,r.status,r.created_at,r.id,` +
		panoramaTaskWorkloadScheduleSQL + `,($8::boolean AND ` + panoramaTaskWorkloadScheduleBlankSQL + `)`

	var rows *sql.Rows
	var err error
	if team {
		rule := authzsql.ActionPolicy(authzsql.Table("kind"), authzsql.TeamWorkload)
		roleGrant := authzsql.ActionRoleGrant(authzsql.Table("r"), authzsql.Param(4), rule)
		groupGrant := authzsql.ActivePermissionGroup(
			authzsql.Column(authzsql.Table("r"), "tenant_id"),
			authzsql.Column(authzsql.Table("r"), "project_id"),
			authzsql.Param(4),
			authzsql.ActionGroupIDs(rule),
		)
		teamPred := panoramaTeamWorkloadEnabledSQL + ` AND ($5::boolean OR (NULLIF(($4)::text,'') IS NOT NULL AND COALESCE((
			((kind.action_policy->'teamWorkload')->'projectEditors'='true'::jsonb AND ($9)::boolean)
			OR ((kind.action_policy->'teamWorkload')->'creator'='true'::jsonb AND r.created_by_member_id=$4)
			OR ((kind.action_policy->'teamWorkload')->'assignees'='true'::jsonb AND EXISTS (
				SELECT 1 FROM record_assignees action_assignee
				WHERE (action_assignee.tenant_id,action_assignee.project_id,action_assignee.record_id,action_assignee.member_id)
				=(r.tenant_id,r.project_id,r.id,$4)))
			OR (jsonb_typeof((kind.action_policy->'teamWorkload')->'roleIds')='array' AND ` + roleGrant + `)
			OR ` + groupGrant + `
		), false)))`
		query := subtaskSelectPrefix + panoramaTeamActionColsSQL + subtaskFromWhere + rowVisible + ` AND ` + teamPred + `
			AND EXISTS (
				SELECT 1 FROM record_assignees assigned
				JOIN project_members pm ON (pm.tenant_id,pm.project_id,pm.member_id)=(assigned.tenant_id,assigned.project_id,assigned.member_id)
				JOIN tenant_members tm ON (tm.tenant_id,tm.id)=(assigned.tenant_id,assigned.member_id)
				WHERE (assigned.tenant_id,assigned.project_id,assigned.record_id)=(r.tenant_id,r.project_id,r.id)
				AND tm.disabled_at IS NULL AND ($10::text[] IS NULL OR assigned.member_id=ANY($10::text[]))
			)
			ORDER BY r.id LIMIT $7`
		rows, err = tx.QueryContext(ctx, query, access.tenantID(), access.projectID, parentIDs, access.memberID(), access.admin,
			after, panoramaquery.MaxPanoramaMetricObjectParents, includeBlank, access.projectEditor, selectedIDs)
	} else {
		query := subtaskSelectPrefix + panoramaPersonalActionColsSQL + subtaskFromWhere + rowVisible + `
			AND EXISTS (
				SELECT 1 FROM record_assignees assigned
				JOIN project_members pm ON (pm.tenant_id,pm.project_id,pm.member_id)=(assigned.tenant_id,assigned.project_id,assigned.member_id)
				JOIN tenant_members tm ON (tm.tenant_id,tm.id)=(assigned.tenant_id,assigned.member_id)
				WHERE (assigned.tenant_id,assigned.project_id,assigned.record_id)=(r.tenant_id,r.project_id,r.id)
				AND tm.disabled_at IS NULL AND assigned.member_id=$4
			)
			ORDER BY r.id LIMIT $7`
		rows, err = tx.QueryContext(ctx, query, access.tenantID(), access.projectID, parentIDs, access.memberID(), access.admin,
			after, panoramaquery.MaxPanoramaMetricObjectParents, includeBlank)
	}
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, func(row platformdb.RowScanner) (panoramaSubtaskWorkloadCandidate, error) {
		var candidate panoramaSubtaskWorkloadCandidate
		item := &candidate.item
		item.projectID = access.projectID
		var err error
		candidate.schedule, err = scanPanoramaRecordWorkloadSchedule(row, &item.parentRecordID, &item.recordTypeID, &item.recordTypeName,
			&item.recordTitle, &item.recordStatus, &item.recordCreatedAt)
		item.recordID, item.recordCreatedAt = candidate.schedule.id, item.recordCreatedAt.UTC()
		return candidate, err
	})
}

type panoramaTimelineTaskIdentity struct {
	projectID, recordID string
}

func filterPanoramaWorkloadTimelineNestedTasks(ctx context.Context, tx *sql.Tx, tenantID string, sources []panoramaQuerySource,
	nodes, items []panoramaMetricObjectRow,
) ([]panoramaMetricObjectRow, []panoramaMetricObjectRow, error) {
	selectedWithNodes := make(map[panoramaTimelineTaskIdentity]bool)
	for _, row := range nodes {
		if sources[row.sourceIndex].isTask {
			selectedWithNodes[panoramaTimelineTaskIdentity{row.projectID, row.recordID}] = true
		}
	}
	for _, row := range items {
		if row.workloadTask && row.recordID == row.parentRecordID {
			id := panoramaTimelineTaskIdentity{row.projectID, row.recordID}
			if _, exists := selectedWithNodes[id]; !exists {
				selectedWithNodes[id] = false
			}
		}
	}
	if len(selectedWithNodes) == 0 {
		return nodes, items, nil
	}
	projectIDs, recordIDs := make([]string, 0, len(selectedWithNodes)), make([]string, 0, len(selectedWithNodes))
	for task := range selectedWithNodes {
		projectIDs, recordIDs = append(projectIDs, task.projectID), append(recordIDs, task.recordID)
	}
	type placement struct {
		id                   panoramaTimelineTaskIdentity
		nodeFlow, outerBound bool
	}
	dbRows, err := tx.QueryContext(ctx, `SELECT r.project_id,r.id,EXISTS (SELECT 1 FROM project_record_flows flow
		WHERE (flow.tenant_id,flow.project_id,flow.config_revision,flow.type_id,flow.flow_key)
			=(r.tenant_id,r.project_id,r.flow_config_revision,r.type_id,r.flow_key) AND jsonb_typeof(flow.snapshot->'nodeFlow')='object'),
		NOT (`+panoramaTaskWorkloadUnboundSQL+`)
		FROM unnest($2::text[],$3::uuid[]) picked(project_id,record_id)
		JOIN records r ON (r.tenant_id,r.project_id,r.id)=($1,picked.project_id,picked.record_id)
		WHERE r.archived_at IS NULL`, tenantID, projectIDs, recordIDs)
	if err != nil {
		return nil, nil, err
	}
	placements, err := platformdb.ScanRows(dbRows, func(row platformdb.RowScanner) (placement, error) {
		var task placement
		err := row.Scan(&task.id.projectID, &task.id.recordID, &task.nodeFlow, &task.outerBound)
		return task, err
	})
	if err != nil {
		return nil, nil, err
	}
	byID := make(map[panoramaTimelineTaskIdentity]placement, len(placements))
	for _, task := range placements {
		byID[task.id] = task
	}
	nodes = slices.DeleteFunc(nodes, func(row panoramaMetricObjectRow) bool {
		return byID[panoramaTimelineTaskIdentity{row.projectID, row.recordID}].outerBound
	})
	items = slices.DeleteFunc(items, func(row panoramaMetricObjectRow) bool {
		id := panoramaTimelineTaskIdentity{row.projectID, row.recordID}
		return row.workloadTask && (row.recordID == row.parentRecordID || selectedWithNodes[id]) && byID[id].nodeFlow
	})
	return nodes, items, nil
}

func loadPanoramaWorkloadTimelineMembers(ctx context.Context, tx *sql.Tx, tenantID string,
	rows []panoramaWorkloadTimelineRow,
) (map[string]string, map[string]planningbiz.MemberWorkTime, error) {
	ids := make(map[string]bool)
	for _, row := range rows {
		if row.memberID != "" {
			ids[row.memberID] = true
		}
	}
	labels := make(map[string]string, len(ids))
	workTimes := make(map[string]planningbiz.MemberWorkTime)
	if len(ids) == 0 {
		return labels, workTimes, nil
	}
	type memberRecord struct {
		id           string
		name         string
		dailyMinutes sql.NullInt64
		absences     []byte
	}
	// Load display names and personal work time in one statement for the whole page.
	dbRows, err := tx.QueryContext(ctx, `SELECT m.id,COALESCE(m.name, u.nickname, u.name),wt.daily_minutes,wt.absences
		FROM tenant_members m
		LEFT JOIN users u ON u.id=m.user_id
		LEFT JOIN member_work_times wt ON (wt.tenant_id,wt.member_id)=(m.tenant_id,m.id)
		WHERE m.tenant_id=$1 AND m.id=ANY($2::text[]) AND m.disabled_at IS NULL`, tenantID, slices.Sorted(maps.Keys(ids)))
	if err != nil {
		return nil, nil, err
	}
	members, err := platformdb.ScanRows(dbRows, func(row platformdb.RowScanner) (memberRecord, error) {
		var item memberRecord
		err := row.Scan(&item.id, &item.name, &item.dailyMinutes, &item.absences)
		return item, err
	})
	if err != nil {
		return nil, nil, err
	}
	for _, member := range members {
		labels[member.id] = member.name
		if !member.dailyMinutes.Valid && len(member.absences) == 0 {
			continue
		}
		wt := planningbiz.MemberWorkTime{MemberID: member.id}
		if member.dailyMinutes.Valid {
			value := int(member.dailyMinutes.Int64)
			wt.DailyMinutes = &value
		}
		if len(member.absences) != 0 {
			if err := json.Unmarshal(member.absences, &wt.Absences); err != nil {
				return nil, nil, err
			}
		}
		workTimes[member.id] = wt
	}
	return labels, workTimes, nil
}

// Planning teams, space sources, and workload defaults availability.
func planningTeamUnavailable() error {
	return errs.Concealed("planning_team_unavailable", "部分规划团队不可用或无法访问")
}

func resolvePanoramaPlanningTeamMembers(ctx context.Context, tx *sql.Tx, subject authz.Subject,
	homeSpaceID string, projectIDs, teamIDs []string,
) (map[string]map[string]bool, string, error) {
	if len(teamIDs) == 0 {
		return nil, "", nil
	}
	if subject.Kind() == authz.Installation {
		return nil, "", applicationOperationForbidden()
	}
	if !validDefinitionIDs(teamIDs, 20) || slices.ContainsFunc(teamIDs, func(id string) bool { return !validPlanningTeamID(id) }) || homeSpaceID == "" {
		return nil, "", planningTeamUnavailable()
	}
	if err := requireSpaceAccess(ctx, tx, subject, homeSpaceID); err != nil {
		if denied, ok := errs.As(err); ok && (denied.Status == 403 || denied.Status == 404) {
			return nil, "", planningTeamUnavailable()
		}
		return nil, "", err
	}
	rows, err := tx.QueryContext(ctx, `SELECT team.cursor_salt::text FROM tenant_planning_teams team
		WHERE team.tenant_id=$1 AND team.id=ANY($4::text[]::uuid[]) AND `+planningTeamVisibleInSpaceSQL+` ORDER BY team.id`,
		subject.TenantID(), homeSpaceID, subject.MemberID(), teamIDs)
	if err != nil {
		return nil, "", err
	}
	salts, err := platformdb.ScanRows(rows, scanString)
	if err != nil {
		return nil, "", err
	}
	if len(salts) != len(teamIDs) {
		return nil, "", planningTeamUnavailable()
	}
	roster := make(map[string]map[string]bool)
	if len(projectIDs) != 0 {
		if err := loadPanoramaPlanningTeamRoster(ctx, tx, subject, projectIDs, teamIDs, roster); err != nil {
			return nil, "", err
		}
	}
	canonical := make(map[string][]string, len(roster))
	for projectID, members := range roster {
		canonical[projectID] = slices.Sorted(maps.Keys(members))
	}
	snapshot, err := json.Marshal(canonical)
	if err != nil {
		return nil, "", err
	}
	digest := hmac.New(sha256.New, []byte(strings.Join(salts, "")))
	_, _ = digest.Write(snapshot)
	return roster, hex.EncodeToString(digest.Sum(nil)), nil
}

func loadPanoramaPlanningTeamRoster(ctx context.Context, tx *sql.Tx, subject authz.Subject, projectIDs, teamIDs []string,
	roster map[string]map[string]bool,
) error {
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT project.id,roster.member_id
		FROM active_projects project
		JOIN project_members viewer ON (viewer.tenant_id,viewer.project_id,viewer.member_id)=(project.tenant_id,project.id,$4)
		JOIN space_effective_members space_viewer ON (space_viewer.tenant_id,space_viewer.space_id,space_viewer.member_id)
			=(project.tenant_id,project.space_id,$4)
		JOIN tenant_planning_team_spaces scope ON (scope.tenant_id,scope.space_id)=(project.tenant_id,project.space_id)
		JOIN tenant_planning_team_effective_members roster ON (roster.tenant_id,roster.team_id)=(scope.tenant_id,scope.team_id)
		JOIN project_members participant ON (participant.tenant_id,participant.project_id,participant.member_id)
			=(project.tenant_id,project.id,roster.member_id)
		WHERE project.tenant_id=$1 AND project.id=ANY($2::text[]) AND scope.team_id=ANY($3::text[]::uuid[])`,
		subject.TenantID(), projectIDs, teamIDs, subject.MemberID())
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var projectID, memberID string
		if err := rows.Scan(&projectID, &memberID); err != nil {
			return err
		}
		members := roster[projectID]
		if members == nil {
			members = make(map[string]bool)
			roster[projectID] = members
		}
		members[memberID] = true
	}
	return rows.Err()
}

func loadSpaceWorkloadMemberIDs(ctx context.Context, tx *sql.Tx, tenantID, spaceID string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT member_id FROM space_effective_members
		WHERE (tenant_id,space_id)=($1,$2) ORDER BY member_id COLLATE "C"`, tenantID, spaceID)
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, scanString)
}

func loadSpaceWorkloadProjectIDs(ctx context.Context, tx *sql.Tx, subject authz.Subject, memberIDs []string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT project.id
		FROM active_projects project
		JOIN project_members caller ON (caller.tenant_id,caller.project_id,caller.member_id)=(project.tenant_id,project.id,$2)
		JOIN tenant_members active_caller ON (active_caller.tenant_id,active_caller.id)=(caller.tenant_id,caller.member_id)
		WHERE project.tenant_id=$1 AND project.current_config_revision>0 AND active_caller.disabled_at IS NULL
		AND (COALESCE(cardinality($3::text[]),0)=0 OR EXISTS (
			SELECT 1 FROM project_members selected
			JOIN tenant_members member ON (member.tenant_id,member.id)=(selected.tenant_id,selected.member_id)
			WHERE (selected.tenant_id,selected.project_id)=(project.tenant_id,project.id)
			AND selected.member_id=ANY($3::text[]) AND member.disabled_at IS NULL
		)) ORDER BY project.id COLLATE "C"`, subject.TenantID(), subject.MemberID(), memberIDs)
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, scanString)
}

func loadSpaceWorkloadSources(ctx context.Context, tx *sql.Tx, subject authz.Subject, teamScope panoramaWorkloadTeamScope) ([]panoramaQuerySource, error) {
	projectIDs := make([]string, 0, len(teamScope))
	for projectID, members := range teamScope {
		if len(members) != 0 {
			projectIDs = append(projectIDs, projectID)
		}
	}
	if len(projectIDs) == 0 {
		return []panoramaQuerySource{}, nil
	}
	slices.Sort(projectIDs)
	groupGrant := authzsql.ActivePermissionGroup(
		authzsql.Ref("kind.tenant_id"),
		authzsql.Ref("kind.project_id"),
		authzsql.Param(2),
		authzsql.GroupIDsColumn(authzsql.Table("kind")),
	)
	rowVisible := authzsql.RowVisible(authzsql.Table("record"), authzsql.Param(2), authzsql.Ref("caller.role='admin'"), authzsql.NotDeleted)
	query := `SELECT kind.project_id,kind.id
		FROM entity_types kind
		JOIN active_projects project ON (project.tenant_id,project.id)=(kind.tenant_id,kind.project_id)
		JOIN project_members caller ON (caller.tenant_id,caller.project_id,caller.member_id)=(kind.tenant_id,kind.project_id,$2)
		JOIN tenant_members active_caller ON (active_caller.tenant_id,active_caller.id)=(caller.tenant_id,caller.member_id)
		WHERE kind.tenant_id=$1 AND kind.project_id=ANY($3::text[]) AND project.current_config_revision>0
		AND active_caller.disabled_at IS NULL AND NOT kind.disabled AND ` + panoramaTeamWorkloadEnabledSQL + `
		AND (caller.role='admin' OR cardinality(kind.read_group_ids)=0 OR ` + groupGrant + `)
		AND EXISTS (
			SELECT 1 FROM records record
			LEFT JOIN project_record_flows flow ON (flow.tenant_id,flow.project_id,flow.config_revision,flow.type_id,flow.flow_key)
				=(record.tenant_id,record.project_id,record.flow_config_revision,record.type_id,record.flow_key)
			WHERE (record.tenant_id,record.project_id,record.type_id)=(kind.tenant_id,kind.project_id,kind.id)
			AND record.archived_at IS NULL AND record.terminated_at IS NULL AND ` + rowVisible + `
			AND (kind.is_task OR CASE WHEN jsonb_typeof(kind.overall_schedule->'roleIds')='array'
				THEN jsonb_array_length(kind.overall_schedule->'roleIds')>0 ELSE false END OR EXISTS (
				SELECT 1 FROM jsonb_array_elements(CASE WHEN jsonb_typeof(flow.snapshot->'nodeFlow'->'nodes')='array'
					THEN flow.snapshot->'nodeFlow'->'nodes' ELSE '[]'::jsonb END) node
				WHERE COALESCE(node->>'completion','')<>'automatic' AND node->'milestone' IS DISTINCT FROM 'true'::jsonb
			))
		) ORDER BY kind.project_id COLLATE "C",kind.id COLLATE "C" LIMIT $4`
	rows, err := tx.QueryContext(ctx, query, subject.TenantID(), subject.MemberID(), projectIDs, panoramaquery.MaxSpaceWorkloadSources+1)
	if err != nil {
		return nil, err
	}
	refs, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (viewSource, error) {
		var source viewSource
		err := row.Scan(&source.ProjectID, &source.TypeID)
		return source, err
	})
	if err != nil {
		return nil, err
	}
	if len(refs) > panoramaquery.MaxSpaceWorkloadSources {
		return nil, errs.Invalid("panorama_workload_source_limit", "当前排期数据来源超过 200 项，请缩小团队或人员范围")
	}
	return loadPanoramaQuerySources(ctx, tx, subject, storedPanoramaView{Sources: refs}, true)
}

func panoramaWorkloadTimelineDefaultsAvailable(ctx context.Context, tx *sql.Tx, subject authz.Subject,
	homeSpaceID string, projectIDs []string, defaults panoramaquery.WorkloadTimelineDefaults,
) (bool, error) {
	if len(defaults.TeamIDs) != 0 {
		if _, _, err := resolvePanoramaPlanningTeamMembers(ctx, tx, subject, homeSpaceID, nil, defaults.TeamIDs); err != nil {
			if errs.HasCode(err, "planning_team_unavailable") {
				return false, nil
			}
			return false, err
		}
	}
	if len(defaults.MemberIDs) == 0 {
		return true, nil
	}
	if len(projectIDs) == 0 {
		return false, nil
	}
	var available int
	err := tx.QueryRowContext(ctx, `SELECT count(DISTINCT participant.member_id)
		FROM active_projects project
		JOIN project_members participant ON (participant.tenant_id,participant.project_id)=(project.tenant_id,project.id)
		JOIN project_members viewer_project ON (viewer_project.tenant_id,viewer_project.project_id,viewer_project.member_id)=
			(project.tenant_id,project.id,$3)
		JOIN tenant_members member ON (member.tenant_id,member.id)=(participant.tenant_id,participant.member_id)
		WHERE project.tenant_id=$1 AND project.id=ANY($2::text[]) AND participant.member_id=ANY($4::text[])
			AND member.disabled_at IS NULL`,
		subject.TenantID(), projectIDs, subject.MemberID(), defaults.MemberIDs).Scan(&available)
	return available == len(defaults.MemberIDs), err
}

func panoramaReadableWorkloadDefaults(ctx context.Context, tx *sql.Tx, subject authz.Subject, view storedPanoramaView) (bool, error) {
	defaults := view.WorkloadTimelineDefaults
	if defaults == nil {
		return false, nil
	}
	var projectIDs []string
	if len(defaults.MemberIDs) != 0 || len(defaults.NodeFilters) != 0 {
		sources, err := loadPanoramaQuerySources(ctx, tx, subject, view, false)
		if err != nil {
			return false, err
		}
		if err := validatePanoramaWorkloadQuerySources(defaults.NodeFilters, sources, true); err != nil {
			return false, nil
		}
		projectIDs = panoramaWorkloadTimelineProjectIDs(sources)
	}
	return panoramaWorkloadTimelineDefaultsAvailable(ctx, tx, subject, view.SpaceID, projectIDs, *defaults)
}
