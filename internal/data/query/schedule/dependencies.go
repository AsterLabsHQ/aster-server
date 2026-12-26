package schedule

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"time"

	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	schedulequery "github.com/AsterLabsHQ/aster-server/internal/biz/query/schedule"
	viewsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/views"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

const (
	sqlAccessibleProjectsApp    = authzsql.AccessibleProjectsAppCTE
	sqlAccessibleProjectsMember = authzsql.AccessibleProjectsMemberCTE

	sqlSchedulePeerCandidatesBody = `, deps AS (
		SELECT * FROM cross_project_plan_dependencies d
		WHERE (d.tenant_id,d.target_project_id)=($1,$3) AND d.target_root_record_id=ANY($4::uuid[])
		UNION ALL
		SELECT * FROM cross_project_plan_dependencies d
		WHERE (d.tenant_id,d.predecessor_project_id)=($1,$3) AND d.predecessor_root_record_id=ANY($4::uuid[])
	), rules AS (
		SELECT * FROM cross_project_plan_date_rules r
		WHERE $7 AND (r.tenant_id,r.target_project_id)=($1,$3) AND r.target_root_record_id=ANY($4::uuid[])
		AND r.source_date='start' AND r.target_date='finish'
		UNION ALL
		SELECT * FROM cross_project_plan_date_rules r
		WHERE $7 AND (r.tenant_id,r.source_project_id)=($1,$3) AND r.source_root_record_id=ANY($4::uuid[])
		AND r.source_date='start' AND r.target_date='finish'
	), candidates AS (
		SELECT d.id,'dependency'::text AS source,d.kind,NULL::int AS offset,d.schedule_linked,
			d.predecessor_project_id AS source_project,d.predecessor_root_record_id,d.predecessor_record_id,d.predecessor_node_id,
			d.target_project_id AS target_project,d.target_root_record_id,d.target_record_id,d.target_node_id
		FROM deps d WHERE $7 OR d.schedule_linked
		UNION ALL
		SELECT r.id,'date_rule','start_to_finish',r.offset_workdays,NULL::boolean,
			r.source_project_id,r.source_root_record_id,r.source_record_id,r.source_node_id,
			r.target_project_id,r.target_root_record_id,r.target_record_id,r.target_node_id FROM rules r
	)
	SELECT c.*,source.admin,target.admin FROM candidates c
	JOIN accessible_projects source ON source.id=c.source_project
	JOIN accessible_projects target ON target.id=c.target_project
	WHERE $5::uuid IS NULL OR (c.id,c.source)>($5::uuid,$6::text) ORDER BY c.id,c.source LIMIT $8`

	sqlPlanTaskEndpointAncestry = `WITH RECURSIVE ancestry(endpoint, id) AS (
		SELECT id, id FROM tasks WHERE (tenant_id, project_id)=($1,$2) AND id=ANY($4::uuid[])
		UNION
		SELECT ancestry.endpoint, t.owner_id FROM ancestry
		JOIN tasks t ON (t.tenant_id,t.project_id,t.id)=($1,$2,ancestry.id)
		WHERE ancestry.id<>$3 AND t.owner_id IS NOT NULL
	)`
)

func intrinsicPlanScheduleEdges(rootID string, rows []planRow) []planScheduleEdge {
	edges := make([]planScheduleEdge, 0)
	var nodeIDs []string
	rootIsTask := false
	for _, row := range rows {
		if row.Kind == "node" {
			nodeIDs = append(nodeIDs, row.NodeID)
			for _, predecessor := range row.PredecessorIDs {
				edges = append(edges, planScheduleEdge{From: predecessor, To: row.ID, Kind: dependencyFinishToStart})
			}
		} else if row.Kind == "task" && row.RecordID == rootID {
			rootIsTask = true
		}
	}
	if rootIsTask {
		rootTaskID := planRowID(rootID)
		// A task with its own node workflow completes after its nodes. These
		// implicit constraints also exist in runtime dependency cycle checks.
		for _, nodeID := range nodeIDs {
			node := planActivityEndpoint{recordID: rootID, nodeID: nodeID}
			edges = append(edges, planScheduleEdge{From: node.id(), To: rootTaskID, Kind: dependencyFinishToFinish})
		}
	}
	return edges
}

func localDependencies(
	ctx context.Context,
	access readAccess,
	plans map[string]schedulePlan,
	roots []string,
) ([]schedulequery.Dependency, []planScheduleEdge, error) {
	var edges []schedulequery.Dependency
	var recordIDs []string
	readable := make(map[schedulequery.Endpoint]bool)
	seenRecords := make(map[string]bool)
	endpoint := func(root, id string) schedulequery.Endpoint {
		return schedulequery.Endpoint{ProjectID: access.projectID, PlanRootID: root, ActivityID: id}
	}
	for _, root := range roots {
		rows := plans[root].rows
		for _, row := range rows {
			readable[endpoint(root, row.ID)] = true
			if !seenRecords[row.RecordID] {
				recordIDs = append(recordIDs, row.RecordID)
				seenRecords[row.RecordID] = true
			}
		}
		for _, edge := range intrinsicPlanScheduleEdges(root, rows) {
			edges = append(edges, schedulequery.Dependency{
				Predecessor: endpoint(root, edge.From),
				Target:      endpoint(root, edge.To),
				Kind:        edge.Kind,
				Source:      "dependency",
			})
		}
		for _, row := range rows {
			for _, edge := range row.TaskDependencies {
				edges = append(edges, schedulequery.Dependency{
					Predecessor:    endpoint(root, planRowID(edge.PredecessorID)),
					Target:         endpoint(root, row.ID),
					Kind:           edge.Kind,
					Source:         "dependency",
					ScheduleLinked: edge.ScheduleLinked,
				})
			}
		}
	}
	rows, err := access.tx.QueryContext(ctx, `SELECT root_record_id,predecessor_record_id,predecessor_node_id,target_record_id,target_node_id,kind,schedule_linked
		FROM record_plan_activity_dependencies WHERE (tenant_id,project_id)=($1,$2)
		AND target_record_id=ANY($3::uuid[]) AND predecessor_record_id=ANY($3::uuid[])`,
		access.tenantID(), access.projectID, recordIDs)
	if err != nil {
		return nil, nil, err
	}
	stored, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (schedulequery.Dependency, error) {
		var root, kind string
		var source, target planActivityEndpoint
		var linked bool
		err := row.Scan(&root, &source.recordID, &source.nodeID, &target.recordID, &target.nodeID, &kind, &linked)
		return schedulequery.Dependency{
			Predecessor:    endpoint(root, source.id()),
			Target:         endpoint(root, target.id()),
			Kind:           kind,
			Source:         "dependency",
			ScheduleLinked: &linked,
		}, err
	})
	if err != nil {
		return nil, nil, err
	}
	var critical []planScheduleEdge
	for _, edge := range stored {
		if scheduleLinkEnabled(edge.ScheduleLinked) {
			critical = append(critical, planScheduleEdge{From: edge.Predecessor.ActivityID, To: edge.Target.ActivityID, Kind: edge.Kind})
		}
	}
	return slices.DeleteFunc(append(edges, stored...), func(edge schedulequery.Dependency) bool {
		return !readable[edge.Predecessor] || !readable[edge.Target]
	}), critical, nil
}

type peerProjection struct {
	edges    []schedulequery.Dependency
	bars     map[schedulequery.Endpoint]schedulequery.Bar
	critical map[string][]externalConstraint
	limited  map[string]bool
}

type peerCandidate struct {
	id             string
	edge           schedulequery.Dependency
	source, target planActivityEndpoint
	sourceAdmin    bool
	targetAdmin    bool
	display        bool
}

func (candidate peerCandidate) peer(projectID string) (schedulequery.Endpoint, planActivityEndpoint, bool) {
	if candidate.edge.Predecessor.ProjectID == projectID {
		return candidate.edge.Target, candidate.target, candidate.targetAdmin
	}
	return candidate.edge.Predecessor, candidate.source, candidate.sourceAdmin
}

type peerEndpointReader struct {
	tx         *sql.Tx
	caller     viewsquery.Caller
	visibility map[schedulequery.Endpoint]bool
}

func (reader peerEndpointReader) visible(ctx context.Context, ref schedulequery.Endpoint, endpoint planActivityEndpoint, admin bool) (bool, error) {
	if visible, cached := reader.visibility[ref]; cached {
		return visible, nil
	}
	access := readAccess{tx: reader.tx, caller: reader.caller, projectID: ref.ProjectID, admin: admin}
	ok, err := checkCrossProjectPlanEndpoint(ctx, access, ref.PlanRootID, endpoint)
	if err != nil {
		return false, err
	}
	reader.visibility[ref] = ok
	return ok, nil
}

func checkCrossProjectPlanEndpoint(ctx context.Context, access readAccess, rootID string, endpoint planActivityEndpoint) (bool, error) {
	if !platformid.IsValidUUIDv7(rootID) {
		return false, nil
	}
	visible, err := checkActiveRecordVisible(ctx, access, rootID)
	if err != nil || !visible {
		return false, err
	}
	var rootHasOwner bool
	if err := access.tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM tasks
		WHERE (tenant_id,project_id,id)=($1,$2,$3) AND owner_id IS NOT NULL)`,
		access.tenantID(), access.projectID, rootID).Scan(&rootHasOwner); err != nil {
		return false, err
	}
	if endpoint.nodeID != "" {
		if rootHasOwner {
			topRoot, err := visiblePlanTaskRoot(ctx, access, rootID)
			if err != nil || topRoot == "" {
				return false, err
			}
			topVisible, err := checkActiveRecordVisible(ctx, access, topRoot)
			if err != nil || !topVisible {
				return false, err
			}
			rooted, err := checkPlanTaskEndpointVisible(ctx, access, topRoot, rootID)
			if err != nil || !rooted {
				return false, err
			}
		}
		return checkPlanNodeEndpointVisible(ctx, access, rootID, endpoint)
	}
	if rootHasOwner {
		return false, nil
	}
	return checkPlanTaskEndpointVisible(ctx, access, rootID, endpoint.recordID)
}

func checkActiveRecordVisible(ctx context.Context, access readAccess, recordID string) (bool, error) {
	if !platformid.IsValidUUIDv7(recordID) {
		return false, nil
	}
	rowVisible := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(4), authzsql.Param(5), authzsql.Active)
	var visible bool
	err := access.tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM records r
		WHERE r.tenant_id = $1 AND r.project_id = $2 AND r.id = $3 AND `+rowVisible+`)`,
		access.tenantID(), access.projectID, recordID, access.memberID(), access.admin).Scan(&visible)
	return visible, err
}

func visiblePlanTaskRoot(ctx context.Context, access readAccess, recordID string) (string, error) {
	rowVisible := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(4), authzsql.Param(5), authzsql.NotDeleted)
	var rootID string
	err := access.tx.QueryRowContext(ctx, `WITH RECURSIVE owners(id, owner_id, path) AS (
		SELECT t.id,t.owner_id,ARRAY[t.id]
		FROM tasks t WHERE (t.tenant_id,t.project_id,t.id)=($1,$2,$3)
		UNION ALL
		SELECT r.id,t.owner_id,owners.path||r.id
		FROM owners JOIN records r ON (r.tenant_id,r.project_id,r.id)=($1,$2,owners.owner_id)
		LEFT JOIN tasks t ON (t.tenant_id,t.project_id,t.id)=(r.tenant_id,r.project_id,r.id)
		WHERE r.archived_at IS NULL AND NOT r.id=ANY(owners.path) AND cardinality(owners.path)<$6
			AND `+rowVisible+`
	) SELECT id FROM owners WHERE owner_id IS NULL`,
		access.tenantID(), access.projectID, recordID, access.memberID(), access.admin, maxPlanDescendants+1).Scan(&rootID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return rootID, err
}

func checkPlanTaskEndpointVisible(ctx context.Context, access readAccess, rootID, taskID string) (bool, error) {
	rows, err := access.tx.QueryContext(ctx, sqlPlanTaskEndpointAncestry+` SELECT endpoint, id FROM ancestry`,
		access.tenantID(), access.projectID, rootID, []string{taskID})
	if err != nil {
		return false, err
	}
	type ancestor struct{ endpoint, id string }
	ancestors, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (ancestor, error) {
		var link ancestor
		err := row.Scan(&link.endpoint, &link.id)
		return link, err
	})
	if err != nil {
		return false, err
	}
	var rooted int
	ids := make([]string, 0, len(ancestors))
	seen := make(map[string]bool)
	for _, link := range ancestors {
		if link.id == rootID {
			rooted++
		} else if !seen[link.id] {
			seen[link.id] = true
			ids = append(ids, link.id)
		}
	}
	if rooted != 1 {
		return false, nil
	}
	if len(ids) == 0 {
		return true, nil
	}
	rowVisible := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(4), authzsql.Param(5), authzsql.NotDeleted)
	var count int
	if err := access.tx.QueryRowContext(ctx, `SELECT count(*) FROM records r
		WHERE (r.tenant_id,r.project_id)=($1,$2) AND r.id=ANY($3::uuid[])
		AND r.archived_at IS NULL AND `+rowVisible,
		access.tenantID(), access.projectID, ids, access.memberID(), access.admin).Scan(&count); err != nil {
		return false, err
	}
	return count == len(ids), nil
}

func checkPlanNodeEndpointVisible(ctx context.Context, access readAccess, rootID string, endpoint planActivityEndpoint) (bool, error) {
	if endpoint.recordID != rootID {
		return false, nil
	}
	flow, err := loadPinnedNodeFlow(ctx, access.tx, access.tenantID(), access.projectID, rootID)
	if err != nil || flow == nil || flow.NodeFlow == nil {
		return false, err
	}
	index := slices.IndexFunc(flow.NodeFlow.Nodes, func(node workflowNode) bool {
		return node.ID == endpoint.nodeID
	})
	if index < 0 {
		return false, nil
	}
	node := flow.NodeFlow.Nodes[index]
	if !node.Restricted || node.Completion == automaticNodeCompletion || access.admin {
		return true, nil
	}
	if access.isApplication() {
		return false, nil
	}
	roles, businessLineID, err := loadRecordRolesAndBusinessLine(ctx, access.tx, access.tenantID(), access.projectID, rootID)
	if err != nil {
		return false, err
	}
	mode := effectiveNodeAssigneeMode(node)
	var explicit []string
	var selected []string
	if mode == nodeAssigneeModeLinked {
		for _, role := range node.RoleIDs {
			selected = append(selected, roles[role]...)
		}
	} else {
		explicit, err = loadRecordNodeExplicitAssignees(ctx, access.tx, access.tenantID(), access.projectID, rootID, node.ID)
		if err != nil {
			return false, err
		}
		selected = explicit
	}
	var owners map[string]bool
	if len(selected) > 0 {
		var editors []string
		if mode == nodeAssigneeModeLinked {
			editors, err = loadNodeProjectEditors(ctx, access.tx, access.tenantID(), access.projectID, selected)
		} else {
			editors, err = loadNodeAssignableEditors(ctx, access.tx, access.tenantID(), access.projectID, rootID, selected)
		}
		if err != nil {
			return false, err
		}
		owners = nodeAssigneesFromEditors(roles, node, explicit, editors)
	}
	if owners[access.memberID()] {
		return true, nil
	}
	delegation, err := resolveBusinessLineNodeGrant(ctx, access, rootID, businessLineID)
	if err != nil {
		return false, err
	}
	return delegation == businessLineSuperAdmin, nil
}

func loadPinnedNodeFlow(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (*flowSnapshot, error) {
	var raw []byte
	err := tx.QueryRowContext(ctx, `SELECT f.snapshot FROM records r
		JOIN project_record_flows f ON (f.tenant_id, f.project_id, f.config_revision, f.type_id, f.flow_key)
			= (r.tenant_id, r.project_id, r.flow_config_revision, r.type_id, r.flow_key)
		WHERE r.tenant_id = $1 AND r.project_id = $2 AND r.id = $3 AND f.snapshot ? 'nodeFlow'`,
		tenantID, projectID, recordID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var flow flowSnapshot
	if err := json.Unmarshal(raw, &flow); err != nil {
		return nil, err
	}
	return &flow, nil
}

func loadRecordRolesAndBusinessLine(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (map[string][]string, string, error) {
	var businessLineID string
	var rawRoles []byte
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(r.business_line_id, ''),
		COALESCE((SELECT jsonb_object_agg(roles.role_id, roles.members) FROM (
			SELECT a.role_id, jsonb_agg(a.member_id ORDER BY a.member_id) members
			FROM record_role_assignments a WHERE (a.tenant_id, a.project_id, a.record_id) = (r.tenant_id, r.project_id, r.id)
			GROUP BY a.role_id
		) roles), '{}'::jsonb)
		FROM records r WHERE (r.tenant_id, r.project_id, r.id) = ($1, $2, $3)`,
		tenantID, projectID, recordID).Scan(&businessLineID, &rawRoles)
	if err != nil {
		return nil, "", err
	}
	roles := make(map[string][]string)
	if err := json.Unmarshal(rawRoles, &roles); err != nil {
		return nil, "", err
	}
	return roles, businessLineID, nil
}

func loadRecordNodeExplicitAssignees(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, nodeID string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT owner.member_id FROM record_node_assignees owner
		JOIN records r ON (r.tenant_id,r.project_id,r.id,r.type_id,r.flow_config_revision,r.flow_key)
			= (owner.tenant_id,owner.project_id,owner.record_id,owner.type_id,owner.flow_config_revision,owner.flow_key)
		WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3) AND owner.node_id=$4
		ORDER BY owner.member_id`, tenantID, projectID, recordID, nodeID)
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, func(row platformdb.RowScanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	})
}

func loadNodeProjectEditors(ctx context.Context, tx *sql.Tx, tenantID, projectID string, memberIDs []string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT pm.member_id FROM project_members pm
		JOIN tenant_members m ON (m.tenant_id,m.id)=(pm.tenant_id,pm.member_id)
		WHERE (pm.tenant_id,pm.project_id)=($1,$2) AND ($3::text[] IS NULL OR pm.member_id=ANY($3))
		AND `+activeNodeEditorSQL, tenantID, projectID, memberIDs)
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, func(row platformdb.RowScanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	})
}

func loadNodeAssignableEditors(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, memberIDs []string) ([]string, error) {
	editorVisible := authzsql.RowVisible(authzsql.Table("r"), authzsql.Ref("pm.member_id"), authzsql.Ref("pm.role='admin'"), authzsql.NotDeleted)
	rows, err := tx.QueryContext(ctx, `SELECT pm.member_id FROM project_members pm
		JOIN tenant_members m ON (m.tenant_id,m.id)=(pm.tenant_id,pm.member_id)
		JOIN records r ON (r.tenant_id,r.project_id,r.id)=(pm.tenant_id,pm.project_id,$3)
		WHERE (pm.tenant_id,pm.project_id)=($1,$2) AND ($4::text[] IS NULL OR pm.member_id=ANY($4))
		AND `+activeNodeEditorSQL+` AND `+editorVisible, tenantID, projectID, recordID, memberIDs)
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, func(row platformdb.RowScanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	})
}

func loadSchedulePeers(
	ctx context.Context,
	access readAccess,
	plans map[string]schedulePlan,
	roots []string,
	includeDisplay bool,
) (peerProjection, error) {
	result := peerProjection{
		bars:     make(map[schedulequery.Endpoint]schedulequery.Bar),
		critical: make(map[string][]externalConstraint),
		limited:  make(map[string]bool),
	}
	local := make(map[schedulequery.Endpoint]bool)
	for root, plan := range plans {
		for _, row := range plan.rows {
			local[schedulequery.Endpoint{ProjectID: access.projectID, PlanRootID: root, ActivityID: row.ID}] = true
		}
	}
	const batchSize = 256
	var admitted []peerCandidate
	reader := peerEndpointReader{tx: access.tx, caller: access.caller, visibility: make(map[schedulequery.Endpoint]bool)}
	var afterID, afterSource string
	for {
		rows, err := querySchedulePeerCandidates(ctx, access, roots, includeDisplay, afterID, afterSource, batchSize)
		if err != nil {
			return peerProjection{}, err
		}
		for _, candidate := range rows {
			edge := candidate.edge
			if !local[edge.Predecessor] && !local[edge.Target] {
				continue
			}
			remote, activity, admin := candidate.peer(access.projectID)
			peerOK, err := reader.visible(ctx, remote, activity, admin)
			if err != nil {
				return peerProjection{}, err
			}
			if !peerOK {
				continue
			}
			if includeDisplay {
				localEndpoint, localActivity, localAdmin := edge.Predecessor, candidate.source, candidate.sourceAdmin
				if remote == edge.Predecessor {
					localEndpoint, localActivity, localAdmin = edge.Target, candidate.target, candidate.targetAdmin
				}
				candidate.display, err = reader.visible(ctx, localEndpoint, localActivity, localAdmin)
				if err != nil {
					return peerProjection{}, err
				}
			}
			// Critical path uses the authorized local plan row, just as the
			// individual plan reader does. Drawing the link also requires the
			// dependency endpoint permission on the local side.
			if candidate.display || (edge.Source == "dependency" && scheduleLinkEnabled(edge.ScheduleLinked)) {
				admitted = append(admitted, candidate)
			}
		}
		if len(rows) < batchSize {
			break
		}
		last := rows[len(rows)-1]
		afterID, afterSource = last.id, last.edge.Source
	}
	projects := make(map[string]map[string]peerCandidate)
	for _, candidate := range admitted {
		peer, coordinates, admin := candidate.peer(access.projectID)
		if projects[peer.ProjectID] == nil {
			projects[peer.ProjectID] = make(map[string]peerCandidate)
		}
		projects[peer.ProjectID][coordinates.recordID] = candidate
		if candidate.edge.Source == "dependency" && scheduleLinkEnabled(candidate.edge.ScheduleLinked) && !admin {
			root := candidate.edge.Target.PlanRootID
			if candidate.edge.Predecessor.ProjectID == access.projectID {
				root = candidate.edge.Predecessor.PlanRootID
			}
			result.limited[root] = true
		}
	}
	seeds := make(map[string]map[string]scheduleSeed, len(projects))
	for projectID, candidates := range projects {
		ids := make([]string, 0, len(candidates))
		peerAccess := readAccess{tx: access.tx, caller: access.caller, projectID: projectID}
		for id, candidate := range candidates {
			ids = append(ids, id)
			_, _, peerAccess.admin = candidate.peer(access.projectID)
		}
		loaded, err := loadScheduleSeeds(ctx, peerAccess, ids)
		if err != nil {
			return peerProjection{}, err
		}
		seeds[projectID] = loaded
	}
	for _, candidate := range admitted {
		edge := candidate.edge
		peer, coordinates, _ := candidate.peer(access.projectID)
		bar, exists := result.bars[peer]
		if !exists {
			seed, ok := seeds[peer.ProjectID][coordinates.recordID]
			if !ok {
				continue
			}
			bar, exists = peerBar(peer, coordinates, seed)
			if !exists {
				continue
			}
			result.bars[peer] = bar
		}
		if candidate.display {
			result.edges = append(result.edges, edge)
		}
		if edge.Source != "dependency" || !scheduleLinkEnabled(edge.ScheduleLinked) {
			continue
		}
		start, finish, ok := criticalPeerDates(bar)
		if !ok {
			continue
		}
		endpoint, predecessor := edge.Target, peer == edge.Predecessor
		if !predecessor {
			endpoint = edge.Predecessor
		}
		result.critical[endpoint.PlanRootID] = append(result.critical[endpoint.PlanRootID], externalConstraint{
			localRowID: endpoint.ActivityID,
			isPred:     predecessor,
			kind:       edge.Kind,
			peerStart:  start,
			peerFinish: finish,
		})
	}
	return result, nil
}

func peerBar(peer schedulequery.Endpoint, coordinates planActivityEndpoint, seed scheduleSeed) (schedulequery.Bar, bool) {
	if coordinates.nodeID == "" && seed.isTask {
		return barFromActivity(peer.ProjectID, peer.PlanRootID, planRow{
			ID:          peer.ActivityID,
			RecordID:    seed.record.ID,
			Kind:        "task",
			Title:       seed.record.Title,
			Status:      seed.record.Status,
			Schedule:    seed.record.Schedule,
			AssigneeIDs: seed.record.AssigneeIDs,
		}), true
	}
	for _, row := range assemblePlanActivities(seed.record, seed.settings, &seed.flow, seed.state, seed.explicit, seed.editors) {
		if row.Kind == "node" && row.NodeID == coordinates.nodeID {
			bar := barFromActivity(peer.ProjectID, peer.PlanRootID, row)
			bar.ScheduleRequired = nodeRequired(seed.flow, row.NodeID)
			return bar, true
		}
	}
	return schedulequery.Bar{}, false
}

// Use the existing external critical-path rule: a task needs both dates, and
// a node's due-only schedule is a point constraint. Keep the wire dates intact.
func criticalPeerDates(bar schedulequery.Bar) (time.Time, time.Time, bool) {
	start, end := bar.StartDate, bar.EndDate
	if bar.Kind == "node" && start == "" {
		start = end
	}
	if start == "" || end == "" || !schedulequery.ValidScheduleDate(start) || !schedulequery.ValidScheduleDate(end) || start > end {
		return time.Time{}, time.Time{}, false
	}
	first, _ := time.Parse(time.DateOnly, start)
	last, _ := time.Parse(time.DateOnly, end)
	return first, last, true
}

func querySchedulePeerCandidates(
	ctx context.Context,
	access readAccess,
	roots []string,
	includeDisplay bool,
	afterID, afterSource string,
	limit int,
) ([]peerCandidate, error) {
	var (
		rows *sql.Rows
		err  error
	)
	after := sql.NullString{String: afterID, Valid: afterID != ""}
	if access.isApplication() {
		rows, err = access.tx.QueryContext(ctx, `WITH `+sqlAccessibleProjectsApp+sqlSchedulePeerCandidatesBody,
			access.tenantID(), access.caller.Subject.InstallationID(), access.projectID, roots, after, afterSource, includeDisplay, limit)
	} else {
		rows, err = access.tx.QueryContext(ctx, `WITH `+sqlAccessibleProjectsMember+sqlSchedulePeerCandidatesBody,
			access.tenantID(), access.memberID(), access.projectID, roots, after, afterSource, includeDisplay, limit)
	}
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, func(row platformdb.RowScanner) (peerCandidate, error) {
		var candidate peerCandidate
		edge := &candidate.edge
		var offset sql.NullInt32
		var linked sql.NullBool
		err := row.Scan(&candidate.id, &edge.Source, &edge.Kind, &offset, &linked,
			&edge.Predecessor.ProjectID, &edge.Predecessor.PlanRootID, &candidate.source.recordID, &candidate.source.nodeID,
			&edge.Target.ProjectID, &edge.Target.PlanRootID, &candidate.target.recordID, &candidate.target.nodeID,
			&candidate.sourceAdmin, &candidate.targetAdmin)
		edge.Predecessor.ActivityID, edge.Target.ActivityID = candidate.source.id(), candidate.target.id()
		if offset.Valid {
			value := int(offset.Int32)
			edge.OffsetWorkdays = &value
		}
		if linked.Valid {
			edge.ScheduleLinked = &linked.Bool
		}
		return candidate, err
	})
}

func projectDependencies(
	input schedulequery.Query,
	settings viewsquery.ProjectViewScheduleSettings,
	budget int,
	local []schedulequery.Dependency,
	offPage map[string]schedulequery.Bar,
	peers peerProjection,
	page *schedulequery.Page,
) {
	compareEndpoint := func(a, b schedulequery.Endpoint) int {
		return cmp.Or(cmp.Compare(a.ProjectID, b.ProjectID), cmp.Compare(a.PlanRootID, b.PlanRootID), cmp.Compare(a.ActivityID, b.ActivityID))
	}
	compareEdge := func(a, b schedulequery.Dependency) int {
		return cmp.Or(compareEndpoint(a.Predecessor, b.Predecessor), compareEndpoint(a.Target, b.Target),
			cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Source, b.Source))
	}
	dated := make(map[schedulequery.Endpoint]bool)
	localActivity := make(map[string]schedulequery.Endpoint)
	for _, bar := range page.Bars {
		if bar.Scheduled && bar.ActivityID != "" && bar.PlanRootID != "" {
			dated[bar.Endpoint()] = true
			localActivity[bar.ActivityID] = bar.Endpoint()
		}
	}
	for _, edge := range peers.edges {
		if dated[edge.Predecessor] == dated[edge.Target] {
			continue
		}
		peer := edge.Predecessor
		if dated[edge.Predecessor] {
			peer = edge.Target
		}
		bar, exists := peers.bars[peer]
		if !exists || !bar.Scheduled || !bar.Overlaps(input) || (bar.Kind == "task" && !settings.ShowTasks) ||
			(bar.Kind == "node" && !nodeMatches(bar, true, settings.NodeFilter)) {
			continue
		}
		if budget == 0 {
			page.Truncated = true
			continue
		}
		budget--
		dated[peer] = true
		page.PeerBars = append(page.PeerBars, bar)
	}
	// If only one end has a bar, the other end becomes a peer bar, so that the
	// link can be drawn to the edge of the window.
	slices.SortStableFunc(local, compareEdge)
	onPage := maps.Clone(localActivity)
	for _, edge := range local {
		_, fromOK := onPage[edge.Predecessor.ActivityID]
		_, toOK := onPage[edge.Target.ActivityID]
		if fromOK == toOK {
			continue
		}
		missing := edge.Predecessor.ActivityID
		if fromOK {
			missing = edge.Target.ActivityID
		}
		bar, readable := offPage[missing]
		if _, added := localActivity[missing]; added || !readable {
			continue
		}
		if budget == 0 {
			page.Truncated = true
			continue
		}
		budget--
		localActivity[missing] = bar.Endpoint()
		page.PeerBars = append(page.PeerBars, bar)
	}
	for _, edge := range local {
		// A task's display coordinate can use its top plan even if a local
		// constraint is stored in a nested node plan. Both endpoints have
		// already passed the stored plan's visible-row check.
		from, fromOK := localActivity[edge.Predecessor.ActivityID]
		to, toOK := localActivity[edge.Target.ActivityID]
		if fromOK && toOK {
			edge.Predecessor, edge.Target = from, to
			page.Dependencies = append(page.Dependencies, edge)
		}
	}
	for _, edge := range peers.edges {
		if dated[edge.Predecessor] && dated[edge.Target] {
			page.Dependencies = append(page.Dependencies, edge)
		}
	}
	slices.SortStableFunc(page.Dependencies, compareEdge)
	page.Dependencies = slices.CompactFunc(page.Dependencies, func(a, b schedulequery.Dependency) bool { return compareEdge(a, b) == 0 })
}
