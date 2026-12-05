package store

import (
	"context"
	"database/sql"
	"slices"

	"ones.local/backend/internal/authzsql"
)

const maxSpaceWorkloadSources = 200

func loadSpaceWorkloadProjectIDs(ctx context.Context, tx *sql.Tx, actor Principal, memberIDs []string) ([]string, error) {
	return queryRows(ctx, tx, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	}, `SELECT project.id
		FROM active_projects project
		JOIN project_members caller ON (caller.tenant_id,caller.project_id,caller.member_id)=(project.tenant_id,project.id,$2)
		JOIN tenant_members active_caller ON (active_caller.tenant_id,active_caller.id)=(caller.tenant_id,caller.member_id)
		WHERE project.tenant_id=$1 AND project.current_config_revision>0 AND active_caller.disabled_at IS NULL
		AND (COALESCE(cardinality($3::text[]),0)=0 OR EXISTS (
			SELECT 1 FROM project_members selected
			JOIN tenant_members member ON (member.tenant_id,member.id)=(selected.tenant_id,selected.member_id)
			WHERE (selected.tenant_id,selected.project_id)=(project.tenant_id,project.id)
			AND selected.member_id=ANY($3::text[]) AND member.disabled_at IS NULL
		)) ORDER BY project.id COLLATE "C"`, actor.TenantID, actor.MemberID, memberIDs)
}

func loadSpaceWorkloadSources(ctx context.Context, tx *sql.Tx, actor Principal, teamScope panoramaWorkloadTeamScope) ([]panoramaQuerySource, error) {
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
	refs, err := queryRows(ctx, tx, func(row scanner) (PanoramaViewSource, error) {
		var source PanoramaViewSource
		err := row.Scan(&source.ProjectID, &source.TypeID)
		return source, err
	}, `SELECT kind.project_id,kind.id
		FROM entity_types kind
		JOIN active_projects project ON (project.tenant_id,project.id)=(kind.tenant_id,kind.project_id)
		JOIN project_members caller ON (caller.tenant_id,caller.project_id,caller.member_id)=(kind.tenant_id,kind.project_id,$2)
		JOIN tenant_members active_caller ON (active_caller.tenant_id,active_caller.id)=(caller.tenant_id,caller.member_id)
		WHERE kind.tenant_id=$1 AND kind.project_id=ANY($3::text[]) AND project.current_config_revision>0
		AND active_caller.disabled_at IS NULL AND NOT kind.disabled AND `+panoramaTeamWorkloadEnabledSQL+`
		AND (caller.role='admin' OR cardinality(kind.read_group_ids)=0 OR `+
		authzsql.ActivePermissionGroup(authzsql.Ref("kind.tenant_id"), authzsql.Ref("kind.project_id"), authzsql.Param(2), authzsql.GroupIDsColumn(authzsql.Table("kind")))+`)
		AND EXISTS (
			SELECT 1 FROM records record
			LEFT JOIN project_record_flows flow ON (flow.tenant_id,flow.project_id,flow.config_revision,flow.type_id,flow.flow_key)
				=(record.tenant_id,record.project_id,record.flow_config_revision,record.type_id,record.flow_key)
			WHERE (record.tenant_id,record.project_id,record.type_id)=(kind.tenant_id,kind.project_id,kind.id)
			AND record.archived_at IS NULL AND `+authzsql.RowVisible(authzsql.Table("record"), authzsql.Param(2), authzsql.Ref("caller.role='admin'"), authzsql.NotDeleted)+`
			AND (kind.is_task OR CASE WHEN jsonb_typeof(kind.overall_schedule->'roleIds')='array'
				THEN jsonb_array_length(kind.overall_schedule->'roleIds')>0 ELSE false END OR EXISTS (
				SELECT 1 FROM jsonb_array_elements(CASE WHEN jsonb_typeof(flow.snapshot->'nodeFlow'->'nodes')='array'
					THEN flow.snapshot->'nodeFlow'->'nodes' ELSE '[]'::jsonb END) node
				WHERE COALESCE(node->>'completion','')<>'automatic' AND node->'milestone' IS DISTINCT FROM 'true'::jsonb
			))
		) ORDER BY kind.project_id COLLATE "C",kind.id COLLATE "C" LIMIT $4`,
		actor.TenantID, actor.MemberID, projectIDs, maxSpaceWorkloadSources+1)
	if err != nil {
		return nil, err
	}
	if len(refs) > maxSpaceWorkloadSources {
		return nil, invalid("panorama_workload_source_limit", "当前排期数据来源超过 200 项，请缩小团队或人员范围")
	}
	// Dynamic discovery only supplies source references. Build them through the
	// usual read path so project metadata and every downstream ACL stay intact.
	return loadPanoramaQuerySources(ctx, tx, actor, PanoramaView{PanoramaViewInput: PanoramaViewInput{Sources: refs}}, true)
}
