package store

import (
	"cmp"
	"context"
	"database/sql"
	"slices"
	"time"
)

func recordScheduleLocalDependencies(ctx context.Context, access recordAccess, plans map[string]recordSchedulePlan,
	roots []string,
) ([]RecordScheduleDependency, []recordPlanScheduleEdge, error) {
	var edges []RecordScheduleDependency
	var recordIDs []string
	readable := make(map[RecordScheduleEndpoint]bool)
	seenRecords := make(map[string]bool)
	endpoint := func(root, id string) RecordScheduleEndpoint {
		return RecordScheduleEndpoint{ProjectID: access.projectID, PlanRootID: root, ActivityID: id}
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
		for _, edge := range intrinsicRecordPlanScheduleEdges(root, rows) {
			edges = append(edges, RecordScheduleDependency{Predecessor: endpoint(root, edge.From), Target: endpoint(root, edge.To),
				Kind: edge.Kind, Source: "dependency"})
		}
		for _, row := range rows {
			for _, edge := range row.TaskDependencies {
				edges = append(edges, RecordScheduleDependency{Predecessor: endpoint(root, recordPlanRowID(edge.PredecessorID)),
					Target: endpoint(root, row.ID), Kind: edge.Kind, Source: "dependency", ScheduleLinked: edge.ScheduleLinked})
			}
		}
	}
	stored, err := queryRows(ctx, access.tx, func(row scanner) (RecordScheduleDependency, error) {
		var root, kind string
		var source, target planActivityEndpoint
		var linked bool
		err := row.Scan(&root, &source.recordID, &source.nodeID, &target.recordID, &target.nodeID, &kind, &linked)
		return RecordScheduleDependency{Predecessor: endpoint(root, source.id()), Target: endpoint(root, target.id()),
			Kind: kind, Source: "dependency", ScheduleLinked: &linked}, err
	}, `SELECT root_record_id,predecessor_record_id,predecessor_node_id,target_record_id,target_node_id,kind,schedule_linked
		FROM record_plan_activity_dependencies WHERE (tenant_id,project_id)=($1,$2)
		AND target_record_id=ANY($3::uuid[]) AND predecessor_record_id=ANY($3::uuid[])`,
		access.actor.TenantID, access.projectID, recordIDs)
	if err != nil {
		return nil, nil, err
	}
	var critical []recordPlanScheduleEdge
	for _, edge := range stored {
		if scheduleLinkEnabled(edge.ScheduleLinked) {
			critical = append(critical, recordPlanScheduleEdge{From: edge.Predecessor.ActivityID, To: edge.Target.ActivityID, Kind: edge.Kind})
		}
	}
	return slices.DeleteFunc(append(edges, stored...), func(edge RecordScheduleDependency) bool {
		return !readable[edge.Predecessor] || !readable[edge.Target]
	}), critical, nil
}

type recordSchedulePeerProjection struct {
	edges    []RecordScheduleDependency
	bars     map[RecordScheduleEndpoint]RecordScheduleBar
	critical map[string][]planCriticalExternalConstraint
	limited  map[string]bool
}

type recordSchedulePeerCandidate struct {
	id             string
	edge           RecordScheduleDependency
	source, target planActivityEndpoint
	sourceAdmin    bool
	targetAdmin    bool
	display        bool
}

func crossScopeScheduleEndpoint(endpoint RecordScheduleEndpoint) CrossProjectPlanEndpoint {
	return CrossProjectPlanEndpoint{ProjectID: endpoint.ProjectID, RootRecordID: endpoint.PlanRootID, ActivityID: endpoint.ActivityID}
}

func loadRecordSchedulePeers(ctx context.Context, access recordAccess, plans map[string]recordSchedulePlan, roots []string,
	includeDisplay bool,
) (recordSchedulePeerProjection, error) {
	result := recordSchedulePeerProjection{bars: make(map[RecordScheduleEndpoint]RecordScheduleBar),
		critical: make(map[string][]planCriticalExternalConstraint), limited: make(map[string]bool)}
	if automationExecutionForActor(ctx, access.actor) != nil {
		return result, nil
	}
	local := make(map[RecordScheduleEndpoint]bool)
	for root, plan := range plans {
		for _, row := range plan.rows {
			local[RecordScheduleEndpoint{ProjectID: access.projectID, PlanRootID: root, ActivityID: row.ID}] = true
		}
	}
	const batchSize = 256
	var admitted []recordSchedulePeerCandidate
	reader := crossProjectPlanEndpointReader{tx: access.tx, actor: access.actor, visibility: make(map[CrossProjectPlanEndpoint]bool)}
	var afterID, afterSource string
	for {
		rows, err := recordSchedulePeerCandidates(ctx, access, roots, includeDisplay, afterID, afterSource, batchSize)
		if err != nil {
			return recordSchedulePeerProjection{}, err
		}
		for _, candidate := range rows {
			edge := candidate.edge
			if !local[edge.Predecessor] && !local[edge.Target] {
				continue
			}
			remote, activity, admin := candidate.peer(access.projectID)
			peerOK, err := reader.visible(ctx, crossScopeScheduleEndpoint(remote), activity, admin)
			if err != nil {
				return recordSchedulePeerProjection{}, err
			}
			if !peerOK {
				continue
			}
			if includeDisplay {
				localEndpoint, localActivity, localAdmin := edge.Predecessor, candidate.source, candidate.sourceAdmin
				if remote == edge.Predecessor {
					localEndpoint, localActivity, localAdmin = edge.Target, candidate.target, candidate.targetAdmin
				}
				candidate.display, err = reader.visible(ctx, crossScopeScheduleEndpoint(localEndpoint), localActivity, localAdmin)
				if err != nil {
					return recordSchedulePeerProjection{}, err
				}
			}
			// Critical path uses the authorized local plan row, just as the
			// individual plan reader does. Drawing the link also requires the
			// dependency endpoint permission on the local side.
			if candidate.display || edge.Source == "dependency" && scheduleLinkEnabled(edge.ScheduleLinked) {
				admitted = append(admitted, candidate)
			}
		}
		if len(rows) < batchSize {
			break
		}
		last := rows[len(rows)-1]
		afterID, afterSource = last.id, last.edge.Source
	}
	projects := make(map[string]map[string]recordSchedulePeerCandidate)
	for _, candidate := range admitted {
		peer, coordinates, admin := candidate.peer(access.projectID)
		if projects[peer.ProjectID] == nil {
			projects[peer.ProjectID] = make(map[string]recordSchedulePeerCandidate)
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
	seeds := make(map[string]map[string]recordScheduleSeed, len(projects))
	for projectID, candidates := range projects {
		ids := make([]string, 0, len(candidates))
		peerAccess := newRecordAccess(access.tx, access.actor, projectID)
		for id, candidate := range candidates {
			ids = append(ids, id)
			_, _, peerAccess.admin = candidate.peer(access.projectID)
		}
		loaded, err := loadRecordScheduleSeeds(ctx, peerAccess, ids)
		if err != nil {
			return recordSchedulePeerProjection{}, err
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
			bar, exists = recordSchedulePeerBar(peer, coordinates, seed)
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
		start, finish, ok := criticalRecordSchedulePeerDates(bar)
		if !ok {
			continue
		}
		endpoint, predecessor := edge.Target, peer == edge.Predecessor
		if !predecessor {
			endpoint = edge.Predecessor
		}
		result.critical[endpoint.PlanRootID] = append(result.critical[endpoint.PlanRootID], planCriticalExternalConstraint{
			localRowID: endpoint.ActivityID, isPred: predecessor, kind: edge.Kind, peerStart: start, peerFinish: finish,
		})
	}
	return result, nil
}

func (candidate recordSchedulePeerCandidate) peer(projectID string) (RecordScheduleEndpoint, planActivityEndpoint, bool) {
	if candidate.edge.Predecessor.ProjectID == projectID {
		return candidate.edge.Target, candidate.target, candidate.targetAdmin
	}
	return candidate.edge.Predecessor, candidate.source, candidate.sourceAdmin
}

func recordSchedulePeerBar(peer RecordScheduleEndpoint, coordinates planActivityEndpoint, seed recordScheduleSeed) (RecordScheduleBar, bool) {
	if coordinates.nodeID == "" && seed.isTask {
		return scheduleBarFromActivity(peer.ProjectID, peer.PlanRootID, RecordPlanRow{
			ID: peer.ActivityID, RecordID: seed.record.ID, Kind: "task", Title: seed.record.Title,
			Status: seed.record.Status, Schedule: seed.record.Schedule, AssigneeIDs: seed.record.AssigneeIDs,
		}), true
	}
	for _, row := range assembleRecordPlanActivities(seed.record, seed.settings, &seed.flow, seed.state, seed.explicit, seed.editors) {
		if row.Kind == "node" && row.NodeID == coordinates.nodeID {
			bar := scheduleBarFromActivity(peer.ProjectID, peer.PlanRootID, row)
			bar.ScheduleRequired = recordScheduleNodeRequired(seed.flow, row.NodeID)
			return bar, true
		}
	}
	return RecordScheduleBar{}, false
}

// Use the existing external critical-path rule: a task needs both dates, and
// a node's due-only schedule is a point constraint. Keep the wire dates intact.
func criticalRecordSchedulePeerDates(bar RecordScheduleBar) (time.Time, time.Time, bool) {
	start, end := bar.StartDate, bar.EndDate
	if bar.Kind == "node" && start == "" {
		start = end
	}
	if start == "" || end == "" || !validScheduleDate(start) || !validScheduleDate(end) || start > end {
		return time.Time{}, time.Time{}, false
	}
	first, _ := time.Parse(time.DateOnly, start)
	last, _ := time.Parse(time.DateOnly, end)
	return first, last, true
}

func recordSchedulePeerCandidates(ctx context.Context, access recordAccess, roots []string, includeDisplay bool,
	afterID, afterSource string, limit int,
) ([]recordSchedulePeerCandidate, error) {
	projects, identity, _ := crossSpaceAccessibleProjects(access.actor)
	return queryRows(ctx, access.tx, func(row scanner) (recordSchedulePeerCandidate, error) {
		var candidate recordSchedulePeerCandidate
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
	}, `WITH `+projects+`, deps AS (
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
	WHERE $5::uuid IS NULL OR (c.id,c.source)>($5::uuid,$6::text) ORDER BY c.id,c.source LIMIT $8`,
		access.actor.TenantID, identity, access.projectID, roots, sql.NullString{String: afterID, Valid: afterID != ""},
		afterSource, includeDisplay, limit)
}

func attachRecordScheduleCriticalPaths(ctx context.Context, access recordAccess, holidays RegionalHolidayReader, plans map[string]recordSchedulePlan,
	roots []string, summaryRoots map[string]bool, local []RecordScheduleDependency, persisted []recordPlanScheduleEdge,
	peers recordSchedulePeerProjection, page *RecordSchedulePage,
) error {
	calendar, err := loadTenantWorkCalendarWithHolidays(ctx, access.tx, holidays, access.actor.TenantID)
	if err != nil {
		return err
	}
	evaluator := newWorkCalendarEvaluator(calendar)
	grouped := make(map[string][]recordPlanScheduleEdge)
	for _, edge := range local {
		if scheduleLinkEnabled(edge.ScheduleLinked) {
			root := edge.Target.PlanRootID
			grouped[root] = append(grouped[root], recordPlanScheduleEdge{From: edge.Predecessor.ActivityID, To: edge.Target.ActivityID, Kind: edge.Kind})
		}
	}
	incident := make(map[string][]recordPlanScheduleEdge)
	for _, edge := range persisted {
		incident[edge.From] = append(incident[edge.From], edge)
	}
	for _, root := range roots {
		plan := plans[root]
		known := indexBy(plan.rows, func(row RecordPlanRow) string { return row.ID })
		edges := grouped[root]
		// The plan reader considers persisted activity links by their incident
		// activities, including task links stored under a nested plan root.
		for _, row := range plan.rows {
			edges = append(edges, incident[row.ID]...)
		}
		edges = slices.DeleteFunc(edges, func(edge recordPlanScheduleEdge) bool {
			return known[edge.From].ID == "" || known[edge.To].ID == ""
		})
		slices.SortFunc(edges, func(a, b recordPlanScheduleEdge) int {
			return cmp.Or(cmp.Compare(a.From, b.From), cmp.Compare(a.To, b.To), cmp.Compare(a.Kind, b.Kind))
		})
		partial := plan.truncated || !access.admin || access.actor.IsApplication() || peers.limited[root]
		critical, err := computeRecordPlanCriticalPath(ctx, evaluator, plan.rows, slices.Compact(edges), peers.critical[root], partial)
		if err != nil {
			return err
		}
		if summaryRoots[root] {
			page.CriticalPaths = append(page.CriticalPaths, RecordScheduleCriticalPath{ProjectID: access.projectID, PlanRootID: root, Partial: critical.Partial})
		}
	}
	return nil
}

func projectRecordScheduleDependencies(input RecordScheduleQuery, settings ProjectViewScheduleSettings, budget int,
	local []RecordScheduleDependency, peers recordSchedulePeerProjection, page *RecordSchedulePage,
) {
	dated := make(map[RecordScheduleEndpoint]bool)
	localActivity := make(map[string]RecordScheduleEndpoint)
	for _, bar := range page.Bars {
		if bar.Scheduled && bar.ActivityID != "" && bar.PlanRootID != "" {
			dated[bar.endpoint()] = true
			localActivity[bar.ActivityID] = bar.endpoint()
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
		if !exists || !bar.Scheduled || !bar.overlaps(input) || bar.Kind == "task" && !settings.ShowTasks ||
			bar.Kind == "node" && !recordScheduleNodeMatches(bar, true, settings.NodeFilter) {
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
	compareEndpoint := func(a, b RecordScheduleEndpoint) int {
		return cmp.Or(cmp.Compare(a.ProjectID, b.ProjectID), cmp.Compare(a.PlanRootID, b.PlanRootID), cmp.Compare(a.ActivityID, b.ActivityID))
	}
	slices.SortStableFunc(page.Dependencies, func(a, b RecordScheduleDependency) int {
		return cmp.Or(compareEndpoint(a.Predecessor, b.Predecessor), compareEndpoint(a.Target, b.Target),
			cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Source, b.Source))
	})
	page.Dependencies = slices.CompactFunc(page.Dependencies, func(a, b RecordScheduleDependency) bool {
		return a.Predecessor == b.Predecessor && a.Target == b.Target && a.Kind == b.Kind && a.Source == b.Source
	})
}
