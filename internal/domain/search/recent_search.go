package search

import (
	"context"
	"database/sql"
	"errors"

	"ones.local/backend/internal/kernel/authz"
	"ones.local/backend/internal/kernel/authzsql"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/errs"
	platformid "ones.local/backend/internal/platform/id"
)

const (
	recentSearchLimit         = 100
	recentSearchLockNamespace = 397815014
	recentItemMarkPermission  = "recent_item.mark"

	sqlTenantMemberActive = `EXISTS (SELECT 1 FROM tenant_members m LEFT JOIN users u ON u.id = m.user_id
		WHERE m.tenant_id = $1 AND m.id = $2 AND m.disabled_at IS NULL AND (m.user_id IS NULL OR u.status = 'active'))`

	sqlRecentSearchScopes = `WITH search_authorized_projects AS NOT MATERIALIZED (
			SELECT p.tenant_id,p.id,p.space_id,member.role='admin' AS admin
			FROM project_members member JOIN active_projects p ON (p.tenant_id,p.id)=(member.tenant_id,member.project_id)
			WHERE member.tenant_id=$1 AND member.member_id=$2
		),
		search_projects AS NOT MATERIALIZED (SELECT * FROM search_authorized_projects WHERE true)`

	sqlRecentSearchWorkItemPrefix = sqlRecentSearchScopes + `,
		matched_search_targets(tenant_id,project_id,object_kind,object_id) AS (
			SELECT $1::text,NULLIF($4::text,''),'work_item'::text,$3::text
		),
		recent_search_visible(object_kind,object_id,project_id,space_id) AS (WITH scoped_work_item_hits AS MATERIALIZED (
			SELECT hit.*,scope.space_id,scope.admin
			FROM matched_search_targets hit
			JOIN search_projects scope ON (scope.tenant_id,scope.id)=(hit.tenant_id,hit.project_id)
			WHERE hit.object_kind='work_item'
		)
		SELECT hit.object_kind,hit.object_id,r.project_id,hit.space_id
		FROM scoped_work_item_hits hit
		JOIN records r ON (r.tenant_id,r.project_id,r.id)=(hit.tenant_id,hit.project_id,
			CASE WHEN pg_input_is_valid(hit.object_id,'uuid') THEN hit.object_id::uuid END)
			AND r.deleted_at IS NULL
		LEFT JOIN entity_types visible_type ON (visible_type.tenant_id,visible_type.project_id,visible_type.id)
			=(r.tenant_id,r.project_id,r.type_id)
		JOIN project_record_flows flow ON (flow.tenant_id,flow.project_id,flow.config_revision,flow.type_id,flow.flow_key)
			=(r.tenant_id,r.project_id,r.flow_config_revision,r.type_id,r.flow_key)
		WHERE (hit.admin OR (visible_type.id IS NOT NULL AND `

	sqlRecentSearchWorkItemSuffix = `)))`

	sqlRecentSearchViewHead = sqlRecentSearchScopes + `,
		matched_search_targets(tenant_id,project_id,object_kind,object_id) AS (
			SELECT $1::text,NULLIF($4::text,''),'view'::text,$3::text
		),
		recent_search_visible(object_kind,object_id,project_id,space_id) AS (SELECT hit.object_kind,hit.object_id,scope.id,scope.space_id
			FROM matched_search_targets hit
			JOIN search_projects scope ON (scope.tenant_id,scope.id)=(hit.tenant_id,hit.project_id)
			JOIN project_views ON (project_views.tenant_id,project_views.project_id,project_views.id)
				=(scope.tenant_id,scope.id,hit.object_id) LEFT JOIN LATERAL (
				SELECT $2::text AS member_id, candidate.role, candidate.is_direct
				FROM (
					SELECT grant_row.role, true AS is_direct FROM project_view_member_grants grant_row
					WHERE (grant_row.tenant_id,grant_row.project_id,grant_row.view_id) =
						(project_views.tenant_id,project_views.project_id,project_views.id) AND grant_row.member_id = $2
					UNION ALL
					SELECT group_grant.role, false FROM project_view_group_grants group_grant
					WHERE (group_grant.tenant_id,group_grant.project_id,group_grant.view_id) =
						(project_views.tenant_id,project_views.project_id,project_views.id) AND `

	sqlRecentSearchViewMiddle = `
				) candidate ORDER BY (candidate.role = 'collaborator') DESC, candidate.is_direct DESC LIMIT 1
			) view_grant ON project_views.visibility = 'shared'
			WHERE hit.object_kind='view' AND (project_views.deleted_at IS NULL AND (
				(project_views.visibility = 'private' AND project_views.created_by_member_id = $2)
				OR (project_views.visibility = 'shared' AND (scope.admin::boolean OR project_views.access_mode = 'project' OR view_grant.member_id IS NOT NULL))))
				AND (scope.admin::boolean OR NULLIF(project_views.settings->>'typeId', '') IS NULL OR EXISTS (
					SELECT 1 FROM entity_types kind WHERE (kind.tenant_id, kind.project_id, kind.id) =
						(project_views.tenant_id, project_views.project_id, project_views.settings->>'typeId')
					AND (cardinality(kind.read_group_ids) = 0 OR `

	sqlRecentSearchViewTail = `)))
			UNION ALL
			SELECT hit.object_kind,hit.object_id,''::text,v.space_id
			FROM matched_search_targets hit
			JOIN panorama_views v ON (v.tenant_id,v.id)=(hit.tenant_id,hit.object_id)
			JOIN active_spaces s ON (s.tenant_id,s.id)=(v.tenant_id,v.space_id)
			JOIN space_effective_members m ON (m.tenant_id,m.space_id,m.member_id)=(v.tenant_id,v.space_id,$2)
			LEFT JOIN LATERAL (
				SELECT candidate.role, candidate.is_direct
				FROM (
					SELECT grant_row.role, true AS is_direct FROM panorama_view_member_grants grant_row
					WHERE (grant_row.tenant_id,grant_row.view_id,grant_row.member_id) = (v.tenant_id,v.id,$2)
					UNION ALL
					SELECT group_grant.role, false FROM panorama_view_group_grants group_grant
					JOIN tenant_permission_groups g ON (g.tenant_id,g.id) = (group_grant.tenant_id,group_grant.group_id)
					JOIN tenant_permission_group_effective_members roster
						ON (roster.tenant_id,roster.group_id,roster.member_id) = (g.tenant_id,g.id,$2)
					WHERE (group_grant.tenant_id,group_grant.view_id) = (v.tenant_id,v.id)
					AND g.active AND permission_group_space_allows(g.tenant_id,g.space_id,NULL,v.space_id,$2)
				) candidate ORDER BY (candidate.role = 'collaborator') DESC, candidate.is_direct DESC LIMIT 1
			) view_grant ON v.visibility = 'shared'
			WHERE hit.object_kind='view' AND hit.project_id IS NULL
				AND v.deleted_at IS NULL AND ((v.visibility='private' AND v.created_by_member_id=$2)
				OR (v.visibility='shared' AND (m.role='admin' OR v.access_mode='space' OR view_grant.role IS NOT NULL))))`

	sqlRecentSearchDashboardVisible = sqlRecentSearchScopes + `,
		matched_search_targets(tenant_id,project_id,object_kind,object_id) AS (
			SELECT board.tenant_id,board.project_id,'dashboard',board.id::text
			FROM metric_boards board WHERE (board.tenant_id,board.id)=($1,$3::uuid)
				AND ($4::text='' OR board.project_id=$4::text)
		),
		recent_search_visible(object_kind,object_id,project_id,space_id) AS (SELECT hit.object_kind,hit.object_id,COALESCE(b.project_id,''),b.space_id
			FROM matched_search_targets hit
			JOIN metric_boards b ON b.tenant_id=hit.tenant_id
				AND b.id=CASE WHEN hit.object_kind='dashboard' AND pg_input_is_valid(hit.object_id,'uuid') THEN hit.object_id::uuid END
				AND b.project_id IS NOT DISTINCT FROM hit.project_id
			LEFT JOIN search_projects scope ON (scope.tenant_id,scope.id,scope.space_id)=(b.tenant_id,b.project_id,b.space_id)
			LEFT JOIN active_spaces space ON b.project_id IS NULL AND (space.tenant_id,space.id)=(b.tenant_id,b.space_id)
			LEFT JOIN space_effective_members member ON (member.tenant_id,member.space_id,member.member_id)=(space.tenant_id,space.id,$2)
			LEFT JOIN LATERAL (
				SELECT candidate.role,candidate.is_direct FROM (
					SELECT grant_row.role,true AS is_direct FROM metric_board_member_grants grant_row
					WHERE (grant_row.tenant_id,grant_row.board_id,grant_row.member_id)=(b.tenant_id,b.id,$2)
					UNION ALL
					SELECT grant_row.role,false FROM metric_board_group_grants grant_row
					JOIN tenant_permission_groups g ON (g.tenant_id,g.id)=(grant_row.tenant_id,grant_row.group_id)
					JOIN tenant_permission_group_effective_members roster ON (roster.tenant_id,roster.group_id,roster.member_id)=(g.tenant_id,g.id,$2)
					WHERE (grant_row.tenant_id,grant_row.board_id)=(b.tenant_id,b.id) AND g.active
					AND permission_group_space_allows(g.tenant_id,g.space_id,b.project_id,CASE WHEN b.project_id IS NULL THEN b.space_id END,$2)
				) candidate ORDER BY (candidate.role='collaborator') DESC,candidate.is_direct DESC LIMIT 1
			) board_grant ON $2<>''
			WHERE hit.object_kind='dashboard' AND (scope.id IS NOT NULL OR member.member_id IS NOT NULL)
				AND b.deleted_at IS NULL
				AND (b.access_mode<>'restricted' OR (COALESCE(scope.admin,member.role='admin',false))::boolean OR board_grant.role IS NOT NULL)
				AND ($2<>'' OR b.access_mode='project'))`

	sqlRecentSearchSelectScope = `
		SELECT item.project_id,item.space_id FROM recent_search_visible item`

	sqlRecentSearchUpsertTail = `
		INSERT INTO search_recent_items (tenant_id,member_id,project_id,object_kind,object_id,accessed_at)
		SELECT $1,$2,NULLIF(item.project_id,''),item.object_kind,item.object_id,
			GREATEST(clock_timestamp(),(SELECT max(accessed_at)+interval '1 microsecond' FROM search_recent_items
				WHERE (tenant_id,member_id)=($1,$2)))
		FROM recent_search_visible item WHERE ` + sqlTenantMemberActive + ` AND item.project_id=$5 AND item.space_id=$6
		ON CONFLICT (tenant_id,member_id,project_id,object_kind,object_id) DO UPDATE
		SET accessed_at=excluded.accessed_at`
)

// RecentSearchItemRef identifies a work item, view, or dashboard to record in
// the member's recent search history.
type RecentSearchItemRef struct {
	Kind      string `json:"kind"`
	ID        string `json:"id"`
	ProjectID string `json:"projectId,omitempty"`
}

func (ref RecentSearchItemRef) validate() error {
	badRef := errs.Invalid("invalid_recent_item", "请选择有效的工作项、视图或看板")
	if ref.ProjectID != "" && !configIdentifier.MatchString(ref.ProjectID) {
		return badRef
	}
	switch ref.Kind {
	case "work_item":
		if ref.ProjectID != "" && platformid.IsValidUUIDv7(ref.ID) {
			return nil
		}
	case "view":
		if configIdentifier.MatchString(ref.ID) {
			return nil
		}
	case "dashboard":
		if platformid.IsValidUUIDv7(ref.ID) {
			return nil
		}
	}
	return badRef
}

// RecordRecentSearchItem verifies current visibility under shared locks and
// records the resource in the member's recent items history (retaining 100).
func (s *Service) RecordRecentSearchItem(ctx context.Context, subject authz.Subject, ref RecentSearchItemRef) error {
	if s == nil || s.tx == nil {
		return platformdb.ErrNilDB
	}
	if subject.Kind() == authz.Installation || subject.Kind() == authz.Delegated {
		return applicationOperationForbidden()
	}
	if err := ref.validate(); err != nil {
		return err
	}
	return s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		scope, err := searchTenantContext(tx, subject, recentItemMarkPermission)
		if err != nil {
			return err
		}
		tenantID, memberID := scope.TenantID(), scope.Subject().MemberID()
		// Run each member's upsert and prune serially. READ COMMITTED lets a
		// writer that waited here see the previous writer's committed history.
		if _, err := scope.Transaction().ExecContext(ctx, `SELECT pg_advisory_xact_lock($3::int,
			hashtext(jsonb_build_array($1::text,$2::text)::text))`,
			tenantID, memberID, recentSearchLockNamespace); err != nil {
			return err
		}
		if err := lockRecentSearchMember(ctx, scope); err != nil {
			return err
		}
		target, err := lockRecentSearchTarget(ctx, scope, ref)
		if err != nil {
			return err
		}
		// A scope lock may have waited for a revocation. Recheck the same target
		// in a fresh statement while its authorization facts remain locked.
		written, err := upsertRecentSearchItem(ctx, scope, ref, target)
		if err != nil {
			return err
		}
		if written == 0 {
			return recentSearchItemMissing()
		}
		_, err = scope.Transaction().ExecContext(ctx, `DELETE FROM search_recent_items recent USING (
			SELECT project_id,object_kind,object_id FROM search_recent_items WHERE (tenant_id,member_id)=($1,$2)
			ORDER BY accessed_at DESC,object_kind COLLATE "C",COALESCE(project_id,'') COLLATE "C",object_id COLLATE "C" OFFSET $3
		) excess WHERE (recent.tenant_id,recent.member_id,recent.object_kind,recent.object_id)=($1,$2,excess.object_kind,excess.object_id)
			AND recent.project_id IS NOT DISTINCT FROM excess.project_id`, tenantID, memberID, recentSearchLimit)
		return err
	})
}

func lockRecentSearchMember(ctx context.Context, scope authz.Context) error {
	tx, tenantID, memberID := scope.Transaction(), scope.TenantID(), scope.Subject().MemberID()
	var lockedTenant string
	if err := tx.QueryRowContext(ctx, `SELECT id FROM tenants WHERE id = $1 FOR SHARE`, tenantID).Scan(&lockedTenant); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return tenantMembershipRequired()
		}
		return err
	}
	// Match the member-before-account order used by session issuance.
	var human bool
	if err := tx.QueryRowContext(ctx, `SELECT member.kind = 'human' FROM tenant_members member
		WHERE (member.tenant_id,member.id)=($1,$2) FOR SHARE OF member`, tenantID, memberID).Scan(&human); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return tenantMembershipRequired()
		}
		return err
	}
	// The global account lock keeps its active status stable through the mark.
	if _, err := tx.ExecContext(ctx, `SELECT account.id FROM tenant_members member
		JOIN users account ON account.id=member.user_id
		WHERE (member.tenant_id,member.id)=($1,$2) FOR SHARE OF account`, tenantID, memberID); err != nil {
		return err
	}
	if err := requireTenantMember(ctx, tx, tenantID, memberID); err != nil {
		return err
	}
	if !human {
		return errs.Forbidden("agent_token_read_only", "智能体成员令牌仅可用于获准的读取操作")
	}
	return nil
}

type recentSearchTargetScope struct {
	projectID string
	spaceID   string
}

func selectRecentSearchTargetScope(ctx context.Context, scope authz.Context, ref RecentSearchItemRef) (recentSearchTargetScope, error) {
	tx, tenantID, memberID := scope.Transaction(), scope.TenantID(), scope.Subject().MemberID()
	var target recentSearchTargetScope
	var err error
	switch ref.Kind {
	case "work_item":
		typeVis := authzsql.TypeVisible(authzsql.Table("r"), authzsql.Table("visible_type"), authzsql.Param(2))
		statement := sqlRecentSearchWorkItemPrefix + typeVis + sqlRecentSearchWorkItemSuffix + sqlRecentSearchSelectScope
		err = tx.QueryRowContext(ctx, statement, tenantID, memberID, ref.ID, ref.ProjectID).Scan(&target.projectID, &target.spaceID)
	case "view":
		viewGroupGrant := authzsql.ActivePermissionGroup(
			authzsql.Ref("group_grant.tenant_id"), authzsql.Ref("group_grant.project_id"),
			authzsql.Param(2), authzsql.OneGroupID(authzsql.Ref("group_grant.group_id")),
		)
		typeGroupGrant := authzsql.ActivePermissionGroup(
			authzsql.Ref("kind.tenant_id"), authzsql.Ref("kind.project_id"),
			authzsql.Param(2), authzsql.GroupIDsColumn(authzsql.Table("kind")),
		)
		statement := sqlRecentSearchViewHead + viewGroupGrant + sqlRecentSearchViewMiddle + typeGroupGrant + sqlRecentSearchViewTail + sqlRecentSearchSelectScope
		err = tx.QueryRowContext(ctx, statement, tenantID, memberID, ref.ID, ref.ProjectID).Scan(&target.projectID, &target.spaceID)
	case "dashboard":
		statement := sqlRecentSearchDashboardVisible + sqlRecentSearchSelectScope
		err = tx.QueryRowContext(ctx, statement, tenantID, memberID, ref.ID, ref.ProjectID).Scan(&target.projectID, &target.spaceID)
	default:
		return target, recentSearchItemMissing()
	}
	if errors.Is(err, sql.ErrNoRows) {
		return target, recentSearchItemMissing()
	}
	return target, err
}

func upsertRecentSearchItem(ctx context.Context, scope authz.Context, ref RecentSearchItemRef, target recentSearchTargetScope) (int64, error) {
	tx, tenantID, memberID := scope.Transaction(), scope.TenantID(), scope.Subject().MemberID()
	var result sql.Result
	var err error
	switch ref.Kind {
	case "work_item":
		typeVis := authzsql.TypeVisible(authzsql.Table("r"), authzsql.Table("visible_type"), authzsql.Param(2))
		statement := sqlRecentSearchWorkItemPrefix + typeVis + sqlRecentSearchWorkItemSuffix + sqlRecentSearchUpsertTail
		result, err = tx.ExecContext(ctx, statement, tenantID, memberID, ref.ID, ref.ProjectID, target.projectID, target.spaceID)
	case "view":
		viewGroupGrant := authzsql.ActivePermissionGroup(
			authzsql.Ref("group_grant.tenant_id"), authzsql.Ref("group_grant.project_id"),
			authzsql.Param(2), authzsql.OneGroupID(authzsql.Ref("group_grant.group_id")),
		)
		typeGroupGrant := authzsql.ActivePermissionGroup(
			authzsql.Ref("kind.tenant_id"), authzsql.Ref("kind.project_id"),
			authzsql.Param(2), authzsql.GroupIDsColumn(authzsql.Table("kind")),
		)
		statement := sqlRecentSearchViewHead + viewGroupGrant + sqlRecentSearchViewMiddle + typeGroupGrant + sqlRecentSearchViewTail + sqlRecentSearchUpsertTail
		result, err = tx.ExecContext(ctx, statement, tenantID, memberID, ref.ID, ref.ProjectID, target.projectID, target.spaceID)
	case "dashboard":
		statement := sqlRecentSearchDashboardVisible + sqlRecentSearchUpsertTail
		result, err = tx.ExecContext(ctx, statement, tenantID, memberID, ref.ID, ref.ProjectID, target.projectID, target.spaceID)
	default:
		return 0, recentSearchItemMissing()
	}
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

func lockRecentSearchTarget(ctx context.Context, scope authz.Context, ref RecentSearchItemRef) (recentSearchTargetScope, error) {
	tx, tenantID, memberID := scope.Transaction(), scope.TenantID(), scope.Subject().MemberID()
	target, err := selectRecentSearchTargetScope(ctx, scope, ref)
	if err != nil {
		return target, err
	}
	// Use the CTE's owning scope, including when a dashboard request omits
	// projectId. Project membership and configuration writers lock the project.
	var locked string
	if target.projectID != "" {
		err = tx.QueryRowContext(ctx, `SELECT project.id FROM projects project
			JOIN project_members membership ON (membership.tenant_id,membership.project_id)=(project.tenant_id,project.id)
			WHERE (project.tenant_id,project.id,project.space_id,membership.member_id)=($1,$2,$3,$4)
			FOR SHARE OF project, membership`, tenantID, target.projectID, target.spaceID, memberID).Scan(&locked)
		if errors.Is(err, sql.ErrNoRows) {
			return target, recentSearchItemMissing()
		}
		if err != nil {
			return target, err
		}
	}
	// Space membership, department-grant and lifecycle changes lock this row.
	err = tx.QueryRowContext(ctx, `SELECT space.id FROM spaces space
		WHERE (space.tenant_id,space.id)=($1,$2) FOR SHARE OF space`, tenantID, target.spaceID).Scan(&locked)
	if errors.Is(err, sql.ErrNoRows) {
		return target, recentSearchItemMissing()
	}
	if err != nil {
		return target, err
	}
	return target, target.lockResource(ctx, tx, tenantID, ref)
}

func (target recentSearchTargetScope) lockResource(ctx context.Context, tx *sql.Tx, tenantID string, ref RecentSearchItemRef) error {
	var locked string
	var err error
	// Scope and resource writes stabilize references to groups. Lock the
	// referenced groups before the fresh CTE, including redundant grants.
	switch {
	case ref.Kind == "work_item":
		err = tx.QueryRowContext(ctx, `SELECT r.id::text FROM records r
			WHERE (r.tenant_id,r.id,r.project_id)=($1,$2::uuid,$3) FOR SHARE OF r`,
			tenantID, ref.ID, target.projectID).Scan(&locked)
		if errors.Is(err, sql.ErrNoRows) {
			return recentSearchItemMissing()
		}
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `SELECT permission_group.id FROM tenant_permission_groups permission_group
			WHERE permission_group.tenant_id=$1 AND (permission_group.space_id IS NULL OR permission_group.space_id=$3)
				AND permission_group.id IN (SELECT unnest(kind.read_group_ids || `+authzsql.RecordAudienceGroupIDsSQL+`)
					FROM records r JOIN entity_types kind ON (kind.tenant_id,kind.project_id,kind.id)=(r.tenant_id,r.project_id,r.type_id)
					WHERE (r.tenant_id,r.id,r.project_id)=($1,$2::uuid,$4))
			ORDER BY permission_group.id FOR SHARE OF permission_group`,
			tenantID, ref.ID, target.spaceID, target.projectID)
		return err
	case ref.Kind == "view" && target.projectID != "":
		err = tx.QueryRowContext(ctx, `SELECT view.id FROM project_views view
			WHERE (view.tenant_id,view.id,view.project_id)=($1,$2,$3) FOR SHARE OF view`,
			tenantID, ref.ID, target.projectID).Scan(&locked)
		if errors.Is(err, sql.ErrNoRows) {
			return recentSearchItemMissing()
		}
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `SELECT permission_group.id FROM tenant_permission_groups permission_group
			WHERE permission_group.tenant_id=$1 AND (permission_group.space_id IS NULL OR permission_group.space_id=$3)
				AND permission_group.id IN (SELECT grant_row.group_id FROM project_view_group_grants grant_row
					WHERE (grant_row.tenant_id,grant_row.view_id,grant_row.project_id)=($1,$2,$4)
					UNION ALL
					SELECT unnest(kind.read_group_ids) FROM project_views view
					JOIN entity_types kind ON (kind.tenant_id,kind.project_id,kind.id)=(view.tenant_id,view.project_id,view.settings->>'typeId')
					WHERE (view.tenant_id,view.id,view.project_id)=($1,$2,$4))
			ORDER BY permission_group.id FOR SHARE OF permission_group`,
			tenantID, ref.ID, target.spaceID, target.projectID)
		return err
	case ref.Kind == "view":
		err = tx.QueryRowContext(ctx, `SELECT view.id FROM panorama_views view
			WHERE (view.tenant_id,view.id,view.space_id)=($1,$2,$3) FOR SHARE OF view`,
			tenantID, ref.ID, target.spaceID).Scan(&locked)
		if errors.Is(err, sql.ErrNoRows) {
			return recentSearchItemMissing()
		}
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `SELECT permission_group.id FROM tenant_permission_groups permission_group
			WHERE permission_group.tenant_id=$1 AND (permission_group.space_id IS NULL OR permission_group.space_id=$3)
				AND permission_group.id IN (SELECT grant_row.group_id FROM panorama_view_group_grants grant_row
					WHERE (grant_row.tenant_id,grant_row.view_id)=($1,$2))
			ORDER BY permission_group.id FOR SHARE OF permission_group`,
			tenantID, ref.ID, target.spaceID)
		return err
	case ref.Kind == "dashboard":
		err = tx.QueryRowContext(ctx, `SELECT board.id::text FROM metric_boards board
			WHERE (board.tenant_id,board.id,board.space_id)=($1,$2::uuid,$3)
				AND board.project_id IS NOT DISTINCT FROM NULLIF($4::text,'') FOR SHARE OF board`,
			tenantID, ref.ID, target.spaceID, target.projectID).Scan(&locked)
		if errors.Is(err, sql.ErrNoRows) {
			return recentSearchItemMissing()
		}
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `SELECT permission_group.id FROM tenant_permission_groups permission_group
			WHERE permission_group.tenant_id=$1 AND (permission_group.space_id IS NULL OR permission_group.space_id=$3)
				AND permission_group.id IN (SELECT grant_row.group_id FROM metric_board_group_grants grant_row
					WHERE (grant_row.tenant_id,grant_row.board_id)=($1,$2::uuid))
			ORDER BY permission_group.id FOR SHARE OF permission_group`,
			tenantID, ref.ID, target.spaceID)
		return err
	default:
		return recentSearchItemMissing()
	}
}
