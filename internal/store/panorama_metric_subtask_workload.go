package store

import (
	"context"
	"database/sql"
	"maps"
	"slices"
)

type panoramaSubtaskWorkloadScope struct {
	access  recordAccess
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
			scope.parents[parent.RecordID] = index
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
				child.item.SourceIndex = scope.parents[child.item.ParentRecordID]
				items[child.item.RecordID], schedules[child.item.RecordID] = child.item, child.schedule.schedule
			}
			if len(schedules) != 0 {
				result, err = appendPanoramaRecordWorkloadRows(ctx, tx, scope.access, nil, items, schedules, onlyMember, members, result)
				if err != nil {
					return nil, err
				}
			}
			if len(batch) < maxPanoramaMetricObjectParents {
				break
			}
			afterID = batch[len(batch)-1].item.RecordID
		}
	}
	return result, nil
}

func queryPanoramaSubtaskWorkloadBatch(ctx context.Context, tx *sql.Tx, access recordAccess, parentIDs []string,
	afterID string, team bool, selectedIDs []string, includeBlank bool,
) ([]panoramaSubtaskWorkloadCandidate, error) {
	after := sql.NullString{String: afterID, Valid: afterID != ""}
	query := &recordQueryStatement{args: []any{access.actor.TenantID, access.projectID, parentIDs, access.memberID(), access.admin, after, maxPanoramaMetricObjectParents}}
	var permission, rosterMember string
	if team {
		permission = ` AND ` + panoramaExpandedTeamWorkloadAllowedSQL(query.bind(access.projectEditor))
		if selectedIDs != nil {
			rosterMember = ` AND assigned.member_id=ANY(` + query.bind(selectedIDs) + `::text[])`
		}
	} else {
		rosterMember = ` AND assigned.member_id=$4`
	}
	hasSchedule := `NOT ` + panoramaTaskWorkloadScheduleBlankSQL
	unscheduled := `false`
	if includeBlank {
		unscheduled = panoramaTaskWorkloadScheduleBlankSQL
		hasSchedule = `(` + hasSchedule + ` OR ` + panoramaRecordWorkloadOpenStatusSQL(query) + `)`
	}
	// Explicitly selected children take precedence over expanded direct subtasks.
	statement := `SELECT owner.id,r.type_id,kind.name,r.title,r.status,r.revision,r.created_at,r.id,` +
		panoramaTaskWorkloadScheduleSQL + `,` + unscheduled + panoramaRecordWorkloadActionSQL(team) + `
	FROM records owner
	JOIN tasks task ON (task.tenant_id,task.project_id,task.owner_id)=(owner.tenant_id,owner.project_id,owner.id)
	JOIN records r ON (r.tenant_id,r.project_id,r.id)=(task.tenant_id,task.project_id,task.id)
	JOIN entity_types kind ON (kind.tenant_id,kind.project_id,kind.id)=(r.tenant_id,r.project_id,r.type_id) AND kind.is_task
	WHERE (owner.tenant_id,owner.project_id)=($1,$2) AND owner.id=ANY($3::uuid[]) AND owner.archived_at IS NULL
	AND NOT (r.id=ANY($3::uuid[])) AND r.archived_at IS NULL AND ($6::uuid IS NULL OR r.id > $6::uuid)
	AND ` + hasSchedule + `
	AND ` + panoramaTaskWorkloadUnboundSQL + ` AND ` + recordVisibilitySQL("r", "$4", "$5") + permission + `
	AND EXISTS (
		SELECT 1 FROM record_assignees assigned
		JOIN project_members pm ON (pm.tenant_id,pm.project_id,pm.member_id)=(assigned.tenant_id,assigned.project_id,assigned.member_id)
		JOIN tenant_members tm ON (tm.tenant_id,tm.id)=(assigned.tenant_id,assigned.member_id)
		WHERE (assigned.tenant_id,assigned.project_id,assigned.record_id)=(r.tenant_id,r.project_id,r.id)
		AND tm.disabled_at IS NULL` + rosterMember + `
	)
	ORDER BY r.id LIMIT $7`
	return queryRows(ctx, tx, func(row scanner) (panoramaSubtaskWorkloadCandidate, error) {
		var candidate panoramaSubtaskWorkloadCandidate
		item := &candidate.item
		item.ProjectID = access.projectID
		var err error
		candidate.schedule, err = scanPanoramaRecordWorkloadSchedule(row, &item.ParentRecordID, &item.RecordTypeID, &item.RecordTypeName,
			&item.RecordTitle, &item.RecordStatus, &item.RecordRevision, &item.RecordCreatedAt)
		item.RecordID, item.RecordCreatedAt = candidate.schedule.id, item.RecordCreatedAt.UTC()
		return candidate, err
	}, statement, query.args...)
}

// Keep the candidate window scoped to the same explicit member rule rechecked
// in Go. Only the task's own current type policy participates in this check.
func panoramaExpandedTeamWorkloadAllowedSQL(editorParam string) string {
	const rule = `kind.action_policy->'teamWorkload'`
	const groupIDs = `ARRAY(SELECT requested.value #>> '{}' FROM jsonb_array_elements(
		CASE WHEN jsonb_typeof(` + rule + `->'groupIds')='array' THEN ` + rule + `->'groupIds' ELSE '[]'::jsonb END
	) requested(value) WHERE jsonb_typeof(requested.value)='string')`
	groupGrant := activePermissionGroupSQL("r.tenant_id", "r.project_id", "$4", groupIDs)
	return panoramaTeamWorkloadEnabledSQL + ` AND ($5::boolean OR (NULLIF($4::text,'') IS NOT NULL AND (
		(` + rule + `->'projectEditors'='true'::jsonb AND ` + editorParam + `::boolean)
		OR (` + rule + `->'creator'='true'::jsonb AND r.created_by_member_id=$4)
		OR (` + rule + `->'assignees'='true'::jsonb AND EXISTS (
			SELECT 1 FROM record_assignees action_assignee
			WHERE (action_assignee.tenant_id,action_assignee.project_id,action_assignee.record_id,action_assignee.member_id)
			=(r.tenant_id,r.project_id,r.id,$4)))
		OR (jsonb_typeof(` + rule + `->'roleIds')='array' AND EXISTS (
			SELECT 1 FROM record_role_assignments action_role
			WHERE (action_role.tenant_id,action_role.project_id,action_role.record_id,action_role.member_id)
			=(r.tenant_id,r.project_id,r.id,$4) AND (` + rule + `->'roleIds') ? action_role.role_id))
		OR ` + groupGrant + `
	)))`
}
