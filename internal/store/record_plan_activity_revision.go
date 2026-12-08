package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"slices"

	"ones.local/backend/internal/authzsql"
)

// PlanActivityRevision binds a target activity and the dependency coordinates
// that the caller can currently read. It does not contain the raw work item revision.
type PlanActivityRevision string

func (revision PlanActivityRevision) Valid() bool {
	return WorkItemRevision(revision).Valid()
}

type planActivityRevisionCoordinate struct {
	target, peer          planActivityEndpoint
	peerProject, peerRoot string
	kind, stamp           string
	peerAdmin             bool
}

func (edge planActivityRevisionCoordinate) isCrossProject() bool {
	return edge.kind == "cross_dependency" || edge.kind == "cross_date_rule"
}

type planActivityRevisionVisibility struct {
	access     recordAccess
	localTasks map[string]bool
	localNodes map[planActivityEndpoint]bool
	remote     crossProjectPlanEndpointReader
}

func (scope planActivityRevisionVisibility) admits(ctx context.Context, rootID string, edge planActivityRevisionCoordinate) (bool, error) {
	if edge.isCrossProject() {
		ref := CrossProjectPlanEndpoint{ProjectID: edge.peerProject, RootRecordID: edge.peerRoot, ActivityID: edge.peer.id()}
		return scope.remote.visible(ctx, ref, edge.peer, edge.peerAdmin)
	}
	if edge.peer.nodeID == "" {
		return scope.localTasks[edge.peer.recordID], nil
	}
	if known, exists := scope.localNodes[edge.peer]; exists {
		return known, nil
	}
	err := scope.access.requirePlanActivityEndpoints(ctx, rootID, []planActivityEndpoint{edge.peer})
	var failure *Error
	if err != nil && (!errors.As(err, &failure) || failure.Status != http.StatusNotFound) {
		return false, err
	}
	scope.localNodes[edge.peer] = err == nil
	return err == nil, nil
}

func (access recordAccess) loadPlanActivityRevisions(ctx context.Context, rootID string, endpoints []planActivityEndpoint,
	workItems map[string]WorkItemRevision,
) (map[planActivityEndpoint]PlanActivityRevision, error) {
	result := make(map[planActivityEndpoint]PlanActivityRevision, len(endpoints))
	if len(endpoints) == 0 {
		return result, nil
	}
	ids, nodes := make([]string, 0, len(endpoints)), make([]string, 0, len(endpoints))
	nodeTargets := false
	for _, endpoint := range endpoints {
		ids, nodes = append(ids, endpoint.recordID), append(nodes, endpoint.nodeID)
		nodeTargets = nodeTargets || endpoint.nodeID != ""
	}
	if workItems == nil {
		var err error
		workItems, err = access.loadWorkItemRevisions(ctx, normalizeRecordNodeRevisionIDs(ids), authzsql.Active)
		if err != nil {
			return nil, err
		}
	}
	edges, err := access.planActivityRevisionCoordinates(ctx, rootID, ids, nodes)
	if err != nil {
		return nil, err
	}
	readAccess := access
	readAccess.writing = false
	var localTaskIDs []string
	for _, edge := range edges {
		if !edge.isCrossProject() && edge.peer.nodeID == "" {
			localTaskIDs = append(localTaskIDs, edge.peer.recordID)
		}
	}
	localTasks, err := readAccess.readablePlanTaskEndpoints(ctx, rootID, normalizeRecordNodeRevisionIDs(localTaskIDs))
	if err != nil {
		return nil, err
	}
	visibility := planActivityRevisionVisibility{access: readAccess, localTasks: localTasks, localNodes: make(map[planActivityEndpoint]bool),
		remote: crossProjectPlanEndpointReader{tx: access.tx, actor: access.actor, visibility: make(map[CrossProjectPlanEndpoint]bool)}}
	visibleStamps := make(map[planActivityEndpoint][]string, len(endpoints))
	for _, edge := range edges {
		allowed, err := visibility.admits(ctx, rootID, edge)
		if err != nil {
			return nil, err
		}
		if allowed {
			visibleStamps[edge.target] = append(visibleStamps[edge.target], edge.stamp)
		}
	}
	var pin recordPlanSettingsPin
	if nodeTargets {
		pin, err = access.loadRecordPlanSettingsPin(ctx, rootID)
		if err != nil {
			return nil, err
		}
	}
	for _, endpoint := range endpoints {
		workItem := workItems[endpoint.recordID]
		if !workItem.Valid() {
			return nil, invisibleRecord()
		}
		stamps := visibleStamps[endpoint]
		slices.Sort(stamps)
		type proof struct {
			Domain, ProjectID, RootID, TargetID, WorkflowKey, Migration string
			ConfigRevision                                              int64
			WorkItemRevision                                            WorkItemRevision
			Edges                                                       []string
		}
		coordinate := proof{Domain: "record-plan-activity:v1", ProjectID: access.projectID, RootID: rootID,
			TargetID: endpoint.id(), WorkItemRevision: workItem, Edges: sliceOrEmpty(stamps)}
		if endpoint.nodeID != "" {
			coordinate.ConfigRevision, coordinate.WorkflowKey, coordinate.Migration = pin.configRevision, pin.workflowKey, pin.migrationID
		}
		raw, err := json.Marshal(coordinate)
		if err != nil {
			return nil, err
		}
		digest := sha256.Sum256(raw)
		result[endpoint] = PlanActivityRevision(hex.EncodeToString(digest[:]))
	}
	return result, nil
}

func (access recordAccess) planActivityRevisionCoordinates(ctx context.Context, rootID string, records, nodes []string,
) ([]planActivityRevisionCoordinate, error) {
	projects, identity, _ := crossSpaceAccessibleProjects(access.actor)
	return queryRows(ctx, access.tx, func(row scanner) (planActivityRevisionCoordinate, error) {
		var item planActivityRevisionCoordinate
		err := row.Scan(&item.kind, &item.target.recordID, &item.target.nodeID, &item.peerProject, &item.peerRoot,
			&item.peer.recordID, &item.peer.nodeID, &item.stamp, &item.peerAdmin)
		return item, err
	}, `WITH `+projects+`, targets AS (
		SELECT DISTINCT * FROM unnest($5::uuid[],$6::text[]) AS requested(record_id,node_id)
	), incoming(kind,target_record_id,target_node_id,peer_project_id,peer_root_id,peer_record_id,peer_node_id,mutation_stamp) AS (
		SELECT 'task', d.task_id, '', d.project_id, $4::uuid, d.predecessor_id, '', d.mutation_stamp
		FROM task_dependencies d JOIN targets t ON (t.record_id,t.node_id)=(d.task_id,''::text)
		WHERE (d.tenant_id,d.project_id)=($1,$3)
		UNION ALL
		SELECT 'local_activity',d.target_record_id,d.target_node_id,d.project_id,d.root_record_id,
			d.predecessor_record_id,d.predecessor_node_id,d.mutation_stamp
		FROM record_plan_activity_dependencies d JOIN targets t ON (t.record_id,t.node_id)=(d.target_record_id,d.target_node_id)
		WHERE (d.tenant_id,d.project_id,d.root_record_id)=($1,$3,$4)
		UNION ALL
		SELECT 'cross_dependency',d.target_record_id,d.target_node_id,d.predecessor_project_id,d.predecessor_root_record_id,
			d.predecessor_record_id,d.predecessor_node_id,d.mutation_stamp
		FROM cross_project_plan_dependencies d JOIN targets t ON (t.record_id,t.node_id)=(d.target_record_id,d.target_node_id)
		WHERE (d.tenant_id,d.target_project_id,d.target_root_record_id)=($1,$3,$4)
		UNION ALL
		SELECT 'cross_date_rule',d.target_record_id,d.target_node_id,d.source_project_id,d.source_root_record_id,
			d.source_record_id,d.source_node_id,d.mutation_stamp
		FROM cross_project_plan_date_rules d JOIN targets t ON (t.record_id,t.node_id)=(d.target_record_id,d.target_node_id)
		WHERE (d.tenant_id,d.target_project_id,d.target_root_record_id)=($1,$3,$4)
	) SELECT incoming.kind,incoming.target_record_id::text,incoming.target_node_id,incoming.peer_project_id,
		incoming.peer_root_id::text,incoming.peer_record_id::text,incoming.peer_node_id,incoming.mutation_stamp::text,peer.admin
	FROM incoming JOIN accessible_projects peer ON peer.id=incoming.peer_project_id`,
		access.actor.TenantID, identity, access.projectID, rootID, records, nodes)
}

func (access recordAccess) planActivityRevision(ctx context.Context, rootID string, endpoint planActivityEndpoint) (PlanActivityRevision, error) {
	revisions, err := access.loadPlanActivityRevisions(ctx, rootID, []planActivityEndpoint{endpoint}, nil)
	return revisions[endpoint], err
}

func (access recordAccess) requirePlanActivityRevision(ctx context.Context, rootID string, endpoint planActivityEndpoint,
	expected PlanActivityRevision,
) error {
	revision, err := access.planActivityRevision(ctx, rootID, endpoint)
	if err != nil {
		return err
	}
	if revision != expected {
		return conflict("stale_revision", "计划活动已更新，请刷新后重试")
	}
	return nil
}

type RecordPlanActivityRevisionResult struct {
	ActivityID string               `json:"activityId"`
	Revision   PlanActivityRevision `json:"revision"`
}

func (s *Store) RecordPlanActivityRevision(ctx context.Context, actor Principal, projectID, rootID, activityID string) (RecordPlanActivityRevisionResult, error) {
	ctx = s.withWorkItemWriter(ctx)
	endpoint, valid := parsePlanActivityEndpoint(activityID)
	if !valid || !ValidWorkItemID(rootID) {
		return RecordPlanActivityRevisionResult{}, missingPlanActivityEndpoint()
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return RecordPlanActivityRevisionResult{}, err
	}
	defer tx.Rollback()
	if actor.IsApplication() {
		if err := appInstallationAccess(ctx, tx, actor, ApplicationScopeWorkItemsRead, false); err != nil {
			return RecordPlanActivityRevisionResult{}, err
		}
	}
	access, err := loadRecordAccess(ctx, tx, actor, projectID)
	if err != nil {
		return RecordPlanActivityRevisionResult{}, err
	}
	if err := access.requireRecordVisibility(ctx, rootID, true); err != nil {
		return RecordPlanActivityRevisionResult{}, err
	}
	if endpoint.nodeID == "" {
		err = access.requirePlanTaskEndpoints(ctx, rootID, []string{endpoint.recordID})
	} else {
		err = access.requirePlanActivityEndpoints(ctx, rootID, []planActivityEndpoint{endpoint})
	}
	if err != nil {
		return RecordPlanActivityRevisionResult{}, err
	}
	revision, err := access.planActivityRevision(ctx, rootID, endpoint)
	if err != nil {
		return RecordPlanActivityRevisionResult{}, err
	}
	return RecordPlanActivityRevisionResult{ActivityID: activityID, Revision: revision}, tx.Commit()
}
