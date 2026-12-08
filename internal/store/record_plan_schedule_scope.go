package store

import (
	"context"
	"database/sql"
	"errors"
	"slices"
)

type RecordPlanScheduleScope struct {
	Mode             string                        `json:"mode"`
	CalendarRevision int64                         `json:"calendarRevision"`
	Plans            []RecordPlanScheduleScopePlan `json:"plans"`
}

type RecordPlanScheduleScopePlan struct {
	CrossProjectPlanReference
	RecordRevision int64                             `json:"recordRevision"`
	PlanRevision   int64                             `json:"planRevision"`
	ActivityCount  int                               `json:"activityCount"`
	Activities     []RecordPlanScheduleScopeActivity `json:"activities"`
}

type RecordPlanScheduleScopeActivity struct {
	RowID          string `json:"rowId"`
	RecordRevision int64  `json:"recordRevision"`
}

func (s *Store) DiscoverRecordPlanScheduleScope(ctx context.Context, actor Principal, projectID, recordID string) (RecordPlanScheduleScope, error) {
	ctx = s.withWorkItemWriter(ctx)
	if !configIdentifier.MatchString(projectID) || !ValidWorkItemID(recordID) {
		return RecordPlanScheduleScope{}, invalid("invalid_record_plan_schedule", "请选择有效的排期计划根")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return RecordPlanScheduleScope{}, err
	}
	defer tx.Rollback()

	ctx, err = authorizeScheduleTopology(ctx, tx, actor, false)
	if err != nil {
		return RecordPlanScheduleScope{}, err
	}
	snapshot, err := s.discoverRecordPlanScheduleSnapshot(ctx, tx, actor,
		CrossProjectPlanReference{ProjectID: projectID, RecordID: recordID})
	if err != nil {
		return RecordPlanScheduleScope{}, err
	}
	result := RecordPlanScheduleScope{Mode: "local", CalendarRevision: snapshot.calendar.Revision,
		Plans: make([]RecordPlanScheduleScopePlan, 0, len(snapshot.parts))}
	for _, part := range snapshot.parts {
		if part.ref.ProjectID != projectID {
			result.Mode = "joint"
		}
		activities := make([]RecordPlanScheduleScopeActivity, 0, len(part.snapshot.rows))
		for _, row := range part.snapshot.rows {
			if row.RecordRevision > 0 {
				activities = append(activities, RecordPlanScheduleScopeActivity{RowID: row.ID, RecordRevision: row.RecordRevision})
			}
		}
		result.Plans = append(result.Plans, RecordPlanScheduleScopePlan{CrossProjectPlanReference: part.ref,
			RecordRevision: part.snapshot.root.Revision, PlanRevision: part.snapshot.settings.Revision, ActivityCount: len(part.snapshot.rows), Activities: activities})
	}
	if result.Mode == "local" && len(result.Plans) != 1 {
		return RecordPlanScheduleScope{}, incompleteRecordPlanScheduleScope()
	}
	slices.SortFunc(result.Plans, func(a, b RecordPlanScheduleScopePlan) int {
		return compareCrossProjectPlanReferences(a.CrossProjectPlanReference, b.CrossProjectPlanReference)
	})
	return result, tx.Commit()
}

func (s *Store) discoverRecordPlanScheduleSnapshot(ctx context.Context, tx *sql.Tx, actor Principal, seed CrossProjectPlanReference) (crossProjectPlanScheduleSnapshot, error) {
	if err := requirePlanTopology(ctx, tx, actor.TenantID); err != nil {
		return crossProjectPlanScheduleSnapshot{}, err
	}
	calendar, err := s.loadTenantWorkCalendar(ctx, tx, actor.TenantID)
	if err != nil {
		return crossProjectPlanScheduleSnapshot{}, err
	}
	snapshot := crossProjectPlanScheduleSnapshot{
		calendar: calendar, positions: make(map[string]int), discoveredProjectRevisions: make(map[string]int64),
	}
	frontier := []CrossProjectPlanReference{seed}
	queued := map[CrossProjectPlanReference]bool{seed: true}
	add := func(ref CrossProjectPlanReference) error {
		if queued[ref] {
			return nil
		}
		if len(frontier) >= maxCrossProjectSchedulePlans {
			return incompleteRecordPlanScheduleScope()
		}
		queued[ref] = true
		frontier = append(frontier, ref)
		return nil
	}
	var scope crossProjectScheduleCoordinates
	for head := 0; ; {
		for ; head < len(frontier); head++ {
			ref := frontier[head]
			local, err := snapshot.discoverPart(ctx, tx, actor, ref)
			if err != nil {
				return crossProjectPlanScheduleSnapshot{}, maskScheduleScopeDiscoveryPeer(err, head != 0)
			}
			if len(local.rows) == 0 {
				return crossProjectPlanScheduleSnapshot{}, maskScheduleScopeDiscoveryPeer(
					invalid("invalid_record_plan_schedule", "计划表须包含可排期的活动"), head != 0)
			}
			var current crossProjectScheduleCoordinates
			current.addRows(ref.ProjectID, local.rows)
			scope.addRows(ref.ProjectID, local.rows)
			pins, err := snapshot.discoverPinnedReferences(ctx, tx, actor, current)
			if err != nil {
				return crossProjectPlanScheduleSnapshot{}, err
			}
			for _, pin := range pins {
				if err := add(pin); err != nil {
					return crossProjectPlanScheduleSnapshot{}, err
				}
			}
		}
		missing, err := snapshot.uncoveredNativeScopeCoordinates()
		if err != nil {
			return crossProjectPlanScheduleSnapshot{}, err
		}
		if len(missing.records) == 0 {
			break
		}
		missing, err = snapshot.expandNativeScopeCoordinates(ctx, tx, actor.TenantID, missing)
		if err != nil {
			return crossProjectPlanScheduleSnapshot{}, err
		}
		// Explicit persisted roots and workflow node roots are authoritative. Load
		// them before inferring standalone task plans from native dependencies.
		pins, err := snapshot.discoverPinnedReferences(ctx, tx, actor, missing)
		if err != nil {
			return crossProjectPlanScheduleSnapshot{}, err
		}
		for index, nodeID := range missing.nodes {
			if nodeID != "" {
				pins = append(pins, CrossProjectPlanReference{ProjectID: missing.projects[index], RecordID: missing.records[index]})
			}
		}
		for _, pin := range pins {
			if err := add(pin); err != nil {
				return crossProjectPlanScheduleSnapshot{}, err
			}
		}
		if head < len(frontier) {
			continue
		}
		candidate, err := inferScheduleScopeTaskReference(ctx, tx, actor.TenantID, missing)
		if err != nil {
			return crossProjectPlanScheduleSnapshot{}, err
		}
		if candidate.RecordID == "" || queued[candidate] {
			return crossProjectPlanScheduleSnapshot{}, incompleteRecordPlanScheduleScope()
		}
		if err := add(candidate); err != nil {
			return crossProjectPlanScheduleSnapshot{}, err
		}
	}
	if err := snapshot.loadRelations(ctx, tx, actor.TenantID, scope); err != nil {
		return crossProjectPlanScheduleSnapshot{}, err
	}
	if err := snapshot.requireAcyclic(); err != nil {
		return crossProjectPlanScheduleSnapshot{}, err
	}
	return snapshot, nil
}

func (snapshot *crossProjectPlanScheduleSnapshot) discoverPart(ctx context.Context, tx *sql.Tx, actor Principal,
	ref CrossProjectPlanReference,
) (recordPlanScheduleSnapshot, error) {
	revision, err := snapshot.admitDiscoveryProject(ctx, tx, actor, ref.ProjectID)
	if err != nil {
		return recordPlanScheduleSnapshot{}, err
	}
	access, err := loadRecordAccess(ctx, tx, actor, ref.ProjectID)
	if err != nil {
		return recordPlanScheduleSnapshot{}, err
	}
	local, err := loadRecordPlanSchedulePart(ctx, access, ref.RecordID)
	if err != nil {
		return recordPlanScheduleSnapshot{}, err
	}
	return local, snapshot.appendPart(ref, access, revision, local)
}

func (snapshot *crossProjectPlanScheduleSnapshot) admitDiscoveryProject(ctx context.Context, tx *sql.Tx, actor Principal,
	projectID string,
) (int64, error) {
	if revision, admitted := snapshot.discoveredProjectRevisions[projectID]; admitted {
		return revision, nil
	}
	revision, err := requireCompleteScheduleProjectAdmin(ctx, tx, actor, projectID, false)
	if err == nil {
		snapshot.discoveredProjectRevisions[projectID] = revision
	}
	return revision, err
}

func maskScheduleScopeDiscoveryPeer(err error, peer bool) error {
	var domain *Error
	if peer && errors.As(err, &domain) {
		return incompleteRecordPlanScheduleScope()
	}
	return err
}

func (snapshot *crossProjectPlanScheduleSnapshot) discoverPinnedReferences(ctx context.Context, tx *sql.Tx, actor Principal,
	scope crossProjectScheduleCoordinates,
) ([]CrossProjectPlanReference, error) {
	projects, err := loadCrossProjectScheduleIncidentRuleProjects(ctx, tx, actor.TenantID, scope)
	if err != nil {
		return nil, err
	}
	for _, projectID := range projects {
		if _, err := snapshot.admitDiscoveryProject(ctx, tx, actor, projectID); err != nil {
			return nil, maskScheduleScopeDiscoveryPeer(err, true)
		}
	}
	return queryRows(ctx, tx, func(row scanner) (CrossProjectPlanReference, error) {
		var ref CrossProjectPlanReference
		err := row.Scan(&ref.ProjectID, &ref.RecordID)
		return ref, err
	}, crossProjectScheduleIncidentSQL+crossProjectScheduleRulesSQL+`, matched AS (
		SELECT DISTINCT id FROM incident
	)
	SELECT d.target_project_id AS project_id, d.target_root_record_id AS root_id
	FROM matched i JOIN cross_project_plan_dependencies d ON (d.tenant_id,d.id)=($1,i.id)
	UNION
	SELECT d.predecessor_project_id, d.predecessor_root_record_id
	FROM matched i JOIN cross_project_plan_dependencies d ON (d.tenant_id,d.id)=($1,i.id)
	UNION
	SELECT target_project_id, target_root_record_id FROM active_rules
	UNION
	SELECT source_project_id, source_root_record_id FROM active_rules
	ORDER BY project_id, root_id LIMIT $5`, actor.TenantID, scope.projects, scope.records, scope.nodes, maxCrossProjectSchedulePlans+1)
}

func (snapshot crossProjectPlanScheduleSnapshot) uncoveredNativeScopeCoordinates() (crossProjectScheduleCoordinates, error) {
	var missing crossProjectScheduleCoordinates
	seen := make(map[string]bool)
	for _, part := range snapshot.parts {
		for _, edge := range part.snapshot.edges {
			for _, id := range [...]string{edge.From, edge.To} {
				key := crossProjectScheduleRowID(part.ref.ProjectID, id)
				if _, present := snapshot.positions[key]; present || seen[key] {
					continue
				}
				endpoint, valid := parsePlanActivityEndpoint(id)
				if !valid || len(snapshot.positions)+len(missing.records) >= maxRecordPlanScheduleRows {
					return crossProjectScheduleCoordinates{}, incompleteRecordPlanScheduleScope()
				}
				seen[key] = true
				missing.projects = append(missing.projects, part.ref.ProjectID)
				missing.records = append(missing.records, endpoint.recordID)
				missing.nodes = append(missing.nodes, endpoint.nodeID)
			}
		}
	}
	return missing, nil
}

func (snapshot crossProjectPlanScheduleSnapshot) expandNativeScopeCoordinates(ctx context.Context, tx *sql.Tx, tenantID string, scope crossProjectScheduleCoordinates) (crossProjectScheduleCoordinates, error) {
	type coordinate struct {
		projectID string
		planActivityEndpoint
	}
	// Follow persistent native edges before selecting inferred task roots. A
	// later hop may reveal an ancestor that covers an initial task candidate.
	// Archived targets and disabled date links have the same treatment as the
	// ordinary schedule snapshot. Distinct coordinates bound cycles and fan-out.
	reachable, err := queryRows(ctx, tx, func(row scanner) (coordinate, error) {
		var activity coordinate
		err := row.Scan(&activity.projectID, &activity.recordID, &activity.nodeID)
		return activity, err
	}, `WITH RECURSIVE frontier(project_id,record_id,node_id) AS (
		SELECT * FROM unnest($2::text[],$3::uuid[],$4::text[])
		UNION
		SELECT f.project_id, neighbor.record_id, neighbor.node_id FROM frontier f
		CROSS JOIN LATERAL (
			SELECT CASE WHEN d.task_id=f.record_id THEN d.predecessor_id ELSE d.task_id END, ''::text
			FROM task_dependencies d
			JOIN records target ON (target.tenant_id,target.project_id,target.id)=(d.tenant_id,d.project_id,d.task_id)
			WHERE (d.tenant_id,d.project_id)=($1,f.project_id) AND f.node_id=''
				AND d.schedule_linked AND target.archived_at IS NULL AND target.deleted_at IS NULL
				AND (d.task_id=f.record_id OR d.predecessor_id=f.record_id)
			UNION ALL
			SELECT CASE WHEN (d.target_record_id,d.target_node_id)=(f.record_id,f.node_id) THEN d.predecessor_record_id ELSE d.target_record_id END,
				CASE WHEN (d.target_record_id,d.target_node_id)=(f.record_id,f.node_id) THEN d.predecessor_node_id ELSE d.target_node_id END
			FROM record_plan_activity_dependencies d
			JOIN records target ON (target.tenant_id,target.project_id,target.id)=(d.tenant_id,d.project_id,d.target_record_id)
			WHERE (d.tenant_id,d.project_id)=($1,f.project_id) AND d.schedule_linked AND target.archived_at IS NULL AND target.deleted_at IS NULL
				AND ((d.target_record_id,d.target_node_id)=(f.record_id,f.node_id)
					OR (d.predecessor_record_id,d.predecessor_node_id)=(f.record_id,f.node_id))
		) neighbor(record_id,node_id)
	) SELECT project_id,record_id,node_id FROM frontier LIMIT $5`, tenantID, scope.projects, scope.records, scope.nodes, maxRecordPlanScheduleRows+1)
	if err != nil {
		return crossProjectScheduleCoordinates{}, err
	}
	if len(reachable) > maxRecordPlanScheduleRows {
		return crossProjectScheduleCoordinates{}, incompleteRecordPlanScheduleScope()
	}
	var missing crossProjectScheduleCoordinates
	for _, row := range reachable {
		if _, covered := snapshot.positions[crossProjectScheduleRowID(row.projectID, row.id())]; covered {
			continue
		}
		if len(snapshot.positions)+len(missing.records) >= maxRecordPlanScheduleRows {
			return crossProjectScheduleCoordinates{}, incompleteRecordPlanScheduleScope()
		}
		missing.projects = append(missing.projects, row.projectID)
		missing.records = append(missing.records, row.recordID)
		missing.nodes = append(missing.nodes, row.nodeID)
	}
	return missing, nil
}

func inferScheduleScopeTaskReference(ctx context.Context, tx *sql.Tx, tenantID string, scope crossProjectScheduleCoordinates) (CrossProjectPlanReference, error) {
	var ref CrossProjectPlanReference
	// Prefer a task that contains other uncovered task candidates so choosing a
	// descendant cannot introduce avoidable overlap. All candidates are checked
	// again using actor-scoped plan loading before disclosure.
	err := tx.QueryRowContext(ctx, `WITH RECURSIVE candidates(project_id, id) AS (
		SELECT project_id,id FROM unnest($2::text[],$3::uuid[],$4::text[]) AS missing(project_id,id,node_id)
		WHERE node_id=''
	), owners(project_id, id, owner_id, depth) AS (
		SELECT t.project_id,t.id,t.owner_id,0 FROM candidates c
		JOIN tasks t ON (t.tenant_id,t.project_id,t.id)=($1,c.project_id,c.id)
		UNION ALL
		SELECT t.project_id,t.id,t.owner_id,o.depth+1 FROM owners o
		JOIN tasks t ON (t.tenant_id,t.project_id,t.id)=($1,o.project_id,o.owner_id)
		WHERE o.depth<$5
	) SELECT o.project_id,o.id FROM owners o JOIN candidates c ON (c.project_id,c.id)=(o.project_id,o.id)
	GROUP BY o.project_id,o.id ORDER BY max(o.depth) DESC,o.project_id,o.id LIMIT 1`,
		tenantID, scope.projects, scope.records, scope.nodes, maxRecordPlanDescendants).Scan(&ref.ProjectID, &ref.RecordID)
	if errors.Is(err, sql.ErrNoRows) {
		return ref, nil
	}
	return ref, err
}
