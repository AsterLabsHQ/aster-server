package planning

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"slices"

	"ones.local/backend/internal/contracts/planningcontract"
	"ones.local/backend/internal/contracts/workitemcontract"
	"ones.local/backend/internal/platform/errs"
)

type planActivityRevisionCoordinate struct {
	target, peer          planningcontract.PlanActivityEndpoint
	peerProject, peerRoot string
	kind, stamp           string
	peerAdmin             bool
}

func (edge planActivityRevisionCoordinate) isCrossProject() bool {
	return edge.kind == "cross_dependency" || edge.kind == "cross_date_rule"
}

type planActivityRevisionVisibility struct {
	access     planAccess
	localTasks map[string]bool
	localNodes map[planningcontract.PlanActivityEndpoint]bool
	remote     crossProjectPlanEndpointReader
}

func (scope planActivityRevisionVisibility) admits(ctx context.Context, rootID string, edge planActivityRevisionCoordinate) (bool, error) {
	if edge.isCrossProject() {
		ref := CrossProjectPlanEndpoint{ProjectID: edge.peerProject, RootRecordID: edge.peerRoot, ActivityID: edge.peer.ID()}
		return scope.remote.visible(ctx, ref, edge.peer, edge.peerAdmin)
	}
	if edge.peer.NodeID == "" {
		return scope.localTasks[edge.peer.RecordID], nil
	}
	if known, exists := scope.localNodes[edge.peer]; exists {
		return known, nil
	}
	err := scope.access.requirePlanActivityEndpoints(ctx, rootID, []planningcontract.PlanActivityEndpoint{edge.peer})
	var failure *errs.Error
	if err != nil && (!errors.As(err, &failure) || failure.Status != http.StatusNotFound) {
		return false, err
	}
	scope.localNodes[edge.peer] = err == nil
	return err == nil, nil
}

func (access planAccess) loadPlanActivityRevisions(ctx context.Context, rootID string, endpoints []planningcontract.PlanActivityEndpoint,
	workItems map[string]WorkItemRevision,
) (map[planningcontract.PlanActivityEndpoint]PlanActivityRevision, error) {
	result := make(map[planningcontract.PlanActivityEndpoint]PlanActivityRevision, len(endpoints))
	if len(endpoints) == 0 {
		return result, nil
	}
	ids, nodes := make([]string, 0, len(endpoints)), make([]string, 0, len(endpoints))
	nodeTargets := false
	for _, endpoint := range endpoints {
		ids, nodes = append(ids, endpoint.RecordID), append(nodes, endpoint.NodeID)
		nodeTargets = nodeTargets || endpoint.NodeID != ""
	}
	if workItems == nil {
		var err error
		workItems, err = access.loadWorkItemRevisions(ctx, workitemcontract.NormalizeRecordNodeRevisionIDs(ids), true)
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
		if !edge.isCrossProject() && edge.peer.NodeID == "" {
			localTaskIDs = append(localTaskIDs, edge.peer.RecordID)
		}
	}
	localTasks, err := readAccess.readablePlanTaskEndpoints(ctx, rootID, workitemcontract.NormalizeRecordNodeRevisionIDs(localTaskIDs))
	if err != nil {
		return nil, err
	}
	visibility := planActivityRevisionVisibility{
		access:     readAccess,
		localTasks: localTasks,
		localNodes: make(map[planningcontract.PlanActivityEndpoint]bool),
		remote: crossProjectPlanEndpointReader{
			tx:         access.tx,
			actor:      access.actor,
			workItem:   access.workItem,
			events:     access.events,
			visibility: make(map[CrossProjectPlanEndpoint]bool),
		},
	}
	visibleStamps := make(map[planningcontract.PlanActivityEndpoint][]string, len(endpoints))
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
		workItem := workItems[endpoint.RecordID]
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
		coordinate := proof{
			Domain:           "record-plan-activity:v1",
			ProjectID:        access.projectID,
			RootID:           rootID,
			TargetID:         endpoint.ID(),
			WorkItemRevision: workItem,
			Edges:            sliceOrEmpty(stamps),
		}
		if endpoint.NodeID != "" {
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

func (access planAccess) planActivityRevisionCoordinates(ctx context.Context, rootID string, records, nodes []string,
) ([]planActivityRevisionCoordinate, error) {
	const tailSQL = `, targets AS (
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
	FROM incoming JOIN accessible_projects peer ON peer.id=incoming.peer_project_id`
	var _qRows *sql.Rows
	var _qErr error
	if access.actor.IsApplication() {
		_qRows, _qErr = access.tx.QueryContext(ctx, `WITH `+accessibleProjectsAppCTE+tailSQL,
			access.actor.TenantID(), access.actor.InstallationID(), access.projectID, rootID, records, nodes)
	} else {
		_qRows, _qErr = access.tx.QueryContext(ctx, `WITH `+accessibleProjectsMemberCTE+tailSQL,
			access.actor.TenantID(), access.actor.MemberID(), access.projectID, rootID, records, nodes)
	}
	return scanRows(_qRows, _qErr, func(row scanner) (planActivityRevisionCoordinate, error) {
		var item planActivityRevisionCoordinate
		err := row.Scan(&item.kind, &item.target.RecordID, &item.target.NodeID, &item.peerProject, &item.peerRoot,
			&item.peer.RecordID, &item.peer.NodeID, &item.stamp, &item.peerAdmin)
		return item, err
	})
}

func (access planAccess) planActivityRevision(ctx context.Context, rootID string, endpoint planningcontract.PlanActivityEndpoint) (PlanActivityRevision, error) {
	revisions, err := access.loadPlanActivityRevisions(ctx, rootID, []planningcontract.PlanActivityEndpoint{endpoint}, nil)
	return revisions[endpoint], err
}

func (access planAccess) requirePlanActivityRevision(ctx context.Context, rootID string, endpoint planningcontract.PlanActivityEndpoint,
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

// RecordPlanActivityRevision computes the caller-scoped revision token of one plan activity.
func (s *Service) RecordPlanActivityRevision(ctx context.Context, actor Actor, projectID, rootID, activityID string) (RecordPlanActivityRevisionResult, error) {
	endpoint, valid := planningcontract.ParseActivityEndpoint(activityID)
	if !valid || !validWorkItemID(rootID) {
		return RecordPlanActivityRevisionResult{}, missingPlanActivityEndpoint()
	}
	var result RecordPlanActivityRevisionResult
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		if actor.IsApplication() {
			if err := appInstallationAccess(ctx, tx, actor, applicationScopeWorkItemsRead, false); err != nil {
				return err
			}
		}
		access, err := s.loadPlanAccess(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		if err := access.requireRecordVisibility(ctx, rootID, true); err != nil {
			return err
		}
		if endpoint.NodeID == "" {
			err = access.requirePlanTaskEndpoints(ctx, rootID, []string{endpoint.RecordID})
		} else {
			err = access.requirePlanActivityEndpoints(ctx, rootID, []planningcontract.PlanActivityEndpoint{endpoint})
		}
		if err != nil {
			return err
		}
		revision, err := access.planActivityRevision(ctx, rootID, endpoint)
		if err != nil {
			return err
		}
		result = RecordPlanActivityRevisionResult{ActivityID: activityID, Revision: revision}
		return nil
	})
	return result, err
}

func projectRecordPlanPublicRevisions(ctx context.Context, access planAccess, rootID string, rows []RecordPlanRow) (WorkItemRevision, error) {
	records := make([]string, 0, len(rows))
	var targets []planningcontract.PlanActivityEndpoint
	for _, row := range rows {
		if row.Kind == "work_item" || row.Kind == "task" {
			records = append(records, row.RecordID)
		}
		if row.CanEditActivityDependencies || row.CanEditTaskDependencies {
			targets = append(targets, planningcontract.PlanActivityEndpoint{RecordID: row.RecordID, NodeID: row.NodeID})
		}
	}
	workItems, err := access.loadWorkItemRevisions(ctx, records, true)
	if err != nil {
		return "", err
	}
	activityRevisions, err := access.loadPlanActivityRevisions(ctx, rootID, targets, workItems)
	if err != nil {
		return "", err
	}
	for i := range rows {
		row := &rows[i]
		if row.Kind == "work_item" || row.Kind == "task" {
			row.WorkItemRevision = workItems[row.RecordID]
			if !row.WorkItemRevision.Valid() {
				return "", invisibleRecord()
			}
		}
		row.ActivityRevision = activityRevisions[planningcontract.PlanActivityEndpoint{RecordID: row.RecordID, NodeID: row.NodeID}]
	}
	revision := workItems[rootID]
	if !revision.Valid() {
		return "", invisibleRecord()
	}
	return revision, nil
}

func (access planAccess) requirePlanMutationReadScope(ctx context.Context) error {
	if !access.actor.IsApplication() {
		return nil
	}
	return appInstallationAccess(ctx, access.tx, access.actor, applicationScopeWorkItemsRead, false)
}
