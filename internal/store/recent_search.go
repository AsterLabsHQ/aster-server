package store

import (
	"context"
	"database/sql"
	"errors"
	"strconv"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/authzsql"
)

const (
	recentSearchLimit         = 100
	recentSearchLockNamespace = 397815014
	recentItemMarkPermission  = "recent_item.mark"
)

type RecentSearchItemRef struct {
	Kind      string `json:"kind"`
	ID        string `json:"id"`
	ProjectID string `json:"projectId,omitempty"`
}

func (ref RecentSearchItemRef) validate() error {
	badRef := invalid("invalid_recent_item", "请选择有效的工作项、视图或看板")
	if ref.ProjectID != "" && !configIdentifier.MatchString(ref.ProjectID) {
		return badRef
	}
	switch ref.Kind {
	case "work_item":
		if ref.ProjectID != "" && ValidWorkItemID(ref.ID) {
			return nil
		}
	case "view":
		if configIdentifier.MatchString(ref.ID) {
			return nil
		}
	case "dashboard":
		if ValidMetricBoardID(ref.ID) {
			return nil
		}
	}
	return badRef
}

func searchTenantContext(tx *sql.Tx, actor Principal, permissionID string) (authz.Context, error) {
	subject, err := actor.AuthorizationSubject()
	if err != nil {
		if actor.IsApplication() {
			return authz.Context{}, invalidApplicationToken()
		}
		return authz.Context{}, tenantMembershipRequired()
	}
	scope, err := authz.NewTenantContext(tx, subject, actor.TenantID, permissionID)
	if errors.Is(err, authz.ErrSubjectNotAllowed) {
		return authz.Context{}, applicationOperationForbidden()
	}
	return scope, err
}

func (s *Store) RecordRecentSearchItem(ctx context.Context, actor Principal, ref RecentSearchItemRef) error {
	if actor.IsApplication() {
		return applicationOperationForbidden()
	}
	if err := ref.validate(); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	scope, err := searchTenantContext(tx, actor, recentItemMarkPermission)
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
	if err := lockRecentSearchMember(ctx, scope, actor); err != nil {
		return err
	}
	query := newRecentSearchMarkQuery(scope)
	candidates := query.target(ref)
	visibility := query.visibility(candidates, ref.Kind)
	target, err := lockRecentSearchTarget(ctx, scope, visibility, query.args, ref)
	if err != nil {
		return err
	}
	// A scope lock may have waited for a revocation. Recheck the same target
	// in a fresh statement while its authorization facts remain locked.
	targetScope := " AND item.project_id=" + query.bind(target.projectID) + " AND item.space_id=" + query.bind(target.spaceID)
	statement := visibility + `
		INSERT INTO search_recent_items (tenant_id,member_id,project_id,object_kind,object_id,accessed_at)
		SELECT $1,$2,NULLIF(item.project_id,''),item.object_kind,item.object_id,
			GREATEST(clock_timestamp(),(SELECT max(accessed_at)+interval '1 microsecond' FROM search_recent_items
				WHERE (tenant_id,member_id)=($1,$2)))
		FROM recent_search_visible item WHERE ` + tenantMemberActiveSQL + targetScope + `
		ON CONFLICT (tenant_id,member_id,project_id,object_kind,object_id) DO UPDATE
		SET accessed_at=excluded.accessed_at`
	result, err := scope.Transaction().ExecContext(ctx, statement, query.args...)
	if err != nil {
		return err
	}
	written, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if written == 0 {
		return recentSearchItemMissing()
	}
	if _, err := scope.Transaction().ExecContext(ctx, `DELETE FROM search_recent_items recent USING (
		SELECT project_id,object_kind,object_id FROM search_recent_items WHERE (tenant_id,member_id)=($1,$2)
		ORDER BY accessed_at DESC,object_kind COLLATE "C",COALESCE(project_id,'') COLLATE "C",object_id COLLATE "C" OFFSET $3
	) excess WHERE (recent.tenant_id,recent.member_id,recent.object_kind,recent.object_id)=($1,$2,excess.object_kind,excess.object_id)
		AND recent.project_id IS NOT DISTINCT FROM excess.project_id`, tenantID, memberID, recentSearchLimit); err != nil {
		return err
	}
	return tx.Commit()
}

func lockRecentSearchMember(ctx context.Context, scope authz.Context, actor Principal) error {
	tx, tenantID, memberID := scope.Transaction(), scope.TenantID(), scope.Subject().MemberID()
	if err := lockTenantDirectory(ctx, tx, tenantID, false); err != nil {
		var problem *Error
		if errors.As(err, &problem) && problem.Code == "tenant_not_found" {
			return tenantMembershipRequired()
		}
		return err
	}
	// Match the member-before-account order used by session issuance.
	if _, err := tx.ExecContext(ctx, `SELECT member.id FROM tenant_members member
		WHERE (member.tenant_id,member.id)=($1,$2) FOR SHARE OF member`, tenantID, memberID); err != nil {
		return err
	}
	// The global account lock keeps its active status stable through the mark.
	if _, err := tx.ExecContext(ctx, `SELECT account.id FROM tenant_members member
		JOIN users account ON account.id=member.user_id
		WHERE (member.tenant_id,member.id)=($1,$2) FOR SHARE OF account`, tenantID, memberID); err != nil {
		return err
	}
	return requireTenantMember(ctx, tx, actor)
}

type recentSearchTargetScope struct {
	projectID string
	spaceID   string
}

func lockRecentSearchTarget(ctx context.Context, scope authz.Context, visibility string, args []any,
	ref RecentSearchItemRef,
) (recentSearchTargetScope, error) {
	tx, tenantID, memberID := scope.Transaction(), scope.TenantID(), scope.Subject().MemberID()
	var target recentSearchTargetScope
	err := tx.QueryRowContext(ctx, visibility+`
		SELECT item.project_id,item.space_id FROM recent_search_visible item`, args...).Scan(&target.projectID, &target.spaceID)
	if errors.Is(err, sql.ErrNoRows) {
		return target, recentSearchItemMissing()
	}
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
	var resourceSQL, groupIDsSQL string
	resourceArgs := []any{tenantID, ref.ID, target.projectID}
	groupArgs := []any{tenantID, ref.ID, target.spaceID}
	switch {
	case ref.Kind == "work_item":
		resourceSQL = `SELECT r.id::text FROM records r WHERE (r.tenant_id,r.id,r.project_id)=($1,$2::uuid,$3) FOR SHARE OF r`
		groupIDsSQL = `SELECT unnest(kind.read_group_ids || ` + recordAudienceGroupIDsSQL + `)
			FROM records r JOIN entity_types kind ON (kind.tenant_id,kind.project_id,kind.id)=(r.tenant_id,r.project_id,r.type_id)
			WHERE (r.tenant_id,r.id,r.project_id)=($1,$2::uuid,$4)`
		groupArgs = append(groupArgs, target.projectID)
	case ref.Kind == "view" && target.projectID != "":
		resourceSQL = `SELECT view.id FROM project_views view
			WHERE (view.tenant_id,view.id,view.project_id)=($1,$2,$3) FOR SHARE OF view`
		groupIDsSQL = `SELECT grant_row.group_id FROM project_view_group_grants grant_row
			WHERE (grant_row.tenant_id,grant_row.view_id,grant_row.project_id)=($1,$2,$4)
			UNION ALL
			SELECT unnest(kind.read_group_ids) FROM project_views view
			JOIN entity_types kind ON (kind.tenant_id,kind.project_id,kind.id)=(view.tenant_id,view.project_id,view.settings->>'typeId')
			WHERE (view.tenant_id,view.id,view.project_id)=($1,$2,$4)`
		groupArgs = append(groupArgs, target.projectID)
	case ref.Kind == "view":
		resourceSQL = `SELECT view.id FROM panorama_views view
			WHERE (view.tenant_id,view.id,view.space_id)=($1,$2,$3) FOR SHARE OF view`
		resourceArgs[2] = target.spaceID
		groupIDsSQL = `SELECT grant_row.group_id FROM panorama_view_group_grants grant_row
			WHERE (grant_row.tenant_id,grant_row.view_id)=($1,$2)`
	case ref.Kind == "dashboard":
		resourceSQL = `SELECT board.id::text FROM metric_boards board
			WHERE (board.tenant_id,board.id,board.space_id)=($1,$2::uuid,$3)
				AND board.project_id IS NOT DISTINCT FROM NULLIF($4::text,'') FOR SHARE OF board`
		resourceArgs = append(groupArgs, target.projectID)
		groupIDsSQL = `SELECT grant_row.group_id FROM metric_board_group_grants grant_row
			WHERE (grant_row.tenant_id,grant_row.board_id)=($1,$2::uuid)`
	default:
		return recentSearchItemMissing()
	}
	var locked string
	err := tx.QueryRowContext(ctx, resourceSQL, resourceArgs...).Scan(&locked)
	if errors.Is(err, sql.ErrNoRows) {
		return recentSearchItemMissing()
	}
	if err != nil {
		return err
	}
	// Scope and resource writes stabilize references to groups. Lock the
	// referenced groups before the fresh CTE, including redundant grants.
	_, err = tx.ExecContext(ctx, `SELECT permission_group.id FROM tenant_permission_groups permission_group
		WHERE permission_group.tenant_id=$1 AND (permission_group.space_id IS NULL OR permission_group.space_id=$3)
			AND permission_group.id IN (`+groupIDsSQL+`)
		ORDER BY permission_group.id FOR SHARE OF permission_group`, groupArgs...)
	return err
}

func recentSearchItemMissing() error {
	return missing("recent_item_not_found", "最近访问对象不存在或无法访问")
}

type recentSearchMarkQuery struct {
	tenant string
	member string
	args   []any
}

func newRecentSearchMarkQuery(scope authz.Context) recentSearchMarkQuery {
	query := recentSearchMarkQuery{}
	query.tenant = query.bind(scope.TenantID())
	query.member = query.bind(scope.Subject().MemberID())
	return query
}

func (q *recentSearchMarkQuery) bind(value any) string {
	q.args = append(q.args, value)
	return "$" + strconv.Itoa(len(q.args))
}

func (q *recentSearchMarkQuery) target(ref RecentSearchItemRef) string {
	id, project := q.bind(ref.ID), q.bind(ref.ProjectID)
	if ref.Kind == "dashboard" {
		return `SELECT board.tenant_id,board.project_id,'dashboard',board.id::text
			FROM metric_boards board WHERE (board.tenant_id,board.id)=($1,` + id + `::uuid)
				AND (` + project + `::text='' OR board.project_id=` + project + `::text)`
	}
	return `SELECT $1::text,NULLIF(` + project + `::text,''),` + q.bind(ref.Kind) + `::text,` + id + `::text`
}

func (q *recentSearchMarkQuery) visibility(candidates, kind string) string {
	scopes := `search_authorized_projects AS NOT MATERIALIZED (
			SELECT p.tenant_id,p.id,p.space_id,member.role='admin' AS admin
			FROM project_members member JOIN active_projects p ON (p.tenant_id,p.id)=(member.tenant_id,member.project_id)
			WHERE member.tenant_id=` + q.tenant + ` AND member.member_id=` + q.member + `
		),
		search_projects AS NOT MATERIALIZED (SELECT * FROM search_authorized_projects WHERE true)`

	var visible string
	switch kind {
	case "work_item":
		visible = `WITH scoped_work_item_hits AS MATERIALIZED (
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
		WHERE (hit.admin OR (visible_type.id IS NOT NULL AND ` + authzsql.TypeVisible(authzsql.Table("r"), authzsql.Table("visible_type"), authzsql.Ref(q.member)) + `))`
	case "view":
		visible = `SELECT hit.object_kind,hit.object_id,scope.id,scope.space_id
			FROM matched_search_targets hit
			JOIN search_projects scope ON (scope.tenant_id,scope.id)=(hit.tenant_id,hit.project_id)
			JOIN project_views ON (project_views.tenant_id,project_views.project_id,project_views.id)
				=(scope.tenant_id,scope.id,hit.object_id)` + projectViewGrantJoinSQL(q.member) + `
			WHERE hit.object_kind='view' AND ` + savedViewAccessibleSQL(q.member, "scope.admin") + ` AND ` + savedViewTypeVisibleSQL(q.member, "scope.admin") + `
			UNION ALL
			SELECT hit.object_kind,hit.object_id,''::text,v.space_id
			FROM matched_search_targets hit
			JOIN panorama_views v ON (v.tenant_id,v.id)=(hit.tenant_id,hit.object_id)` + panoramaViewMemberJoinsSQL(q.member) + `
			WHERE hit.object_kind='view' AND hit.project_id IS NULL AND ` + panoramaViewVisibilitySQL(q.member)
	case "dashboard":
		visible = `SELECT hit.object_kind,hit.object_id,COALESCE(b.project_id,''),b.space_id
			FROM matched_search_targets hit
			JOIN metric_boards b ON b.tenant_id=hit.tenant_id
				AND b.id=CASE WHEN hit.object_kind='dashboard' AND pg_input_is_valid(hit.object_id,'uuid') THEN hit.object_id::uuid END
				AND b.project_id IS NOT DISTINCT FROM hit.project_id
			LEFT JOIN search_projects scope ON (scope.tenant_id,scope.id,scope.space_id)=(b.tenant_id,b.project_id,b.space_id)
			LEFT JOIN active_spaces space ON b.project_id IS NULL AND (space.tenant_id,space.id)=(b.tenant_id,b.space_id)
			LEFT JOIN space_effective_members member ON (member.tenant_id,member.space_id,member.member_id)=(space.tenant_id,space.id,` + q.member + `)` +
			metricBoardGrantJoinSQL(q.member) + `
			WHERE hit.object_kind='dashboard' AND (scope.id IS NOT NULL OR member.member_id IS NOT NULL)
				AND ` + metricBoardVisibilitySQL(q.member, "COALESCE(scope.admin,member.role='admin',false)")
	}
	return `WITH ` + scopes + `,
		matched_search_targets(tenant_id,project_id,object_kind,object_id) AS (` + candidates + `),
		recent_search_visible(object_kind,object_id,project_id,space_id) AS (` + visible + `)`
}
