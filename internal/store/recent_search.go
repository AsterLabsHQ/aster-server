package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"ones.local/backend/internal/authz"
)

const (
	recentSearchLimit         = 100
	recentSearchLockNamespace = 397815014
	recentItemReadPermission  = "recent_item.read"
	recentItemMarkPermission  = "recent_item.mark"
)

type RecentSearchItemRef struct {
	Kind      string `json:"kind"`
	ID        string `json:"id"`
	ProjectID string `json:"projectId,omitempty"`
}

type RecentSearchItem struct {
	SearchItem
	AccessedAt time.Time `json:"accessedAt"`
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
	query := newRecentSearchQuery(scope)
	candidates := query.recentSearchTarget(ref)
	visibility := query.recentSearchVisibility(candidates, ref.Kind)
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

func (s *Store) RecentSearchItems(ctx context.Context, actor Principal) ([]RecentSearchItem, error) {
	if actor.IsApplication() {
		return nil, applicationOperationForbidden()
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	scope, err := searchTenantContext(tx, actor, recentItemReadPermission)
	if err != nil {
		return nil, err
	}
	if err := requireTenantMember(ctx, scope.Transaction(), actor); err != nil {
		return nil, err
	}
	items, err := readRecentSearchItems(ctx, scope)
	if err != nil {
		return nil, err
	}
	return items, tx.Commit()
}

// The caller has checked the member's identity in this transaction.
func readRecentSearchItems(ctx context.Context, scope authz.Context) ([]RecentSearchItem, error) {
	query := newRecentSearchQuery(scope)
	candidates := `SELECT tenant_id,project_id,object_kind,object_id,'title','',5,true
		FROM search_recent_items WHERE (tenant_id,member_id)=($1,$2)`
	updatedAt, timeJoin := query.workItemSearchTimestamp("item")
	statement := query.recentSearchVisibility(candidates, "") + `
		SELECT item.object_kind,item.object_id,item.project_id,item.space_id,item.owner_kind,item.owner_id,
			item.title,item.type_id,item.status,item.status_category,item.archived,item.created_at,` + updatedAt + `,recent.accessed_at
		FROM recent_search_visible item` + timeJoin + `
		JOIN search_recent_items recent
			ON (recent.tenant_id,recent.member_id,recent.object_kind,recent.object_id)=($1,$2,item.object_kind,item.object_id)
			AND recent.project_id IS NOT DISTINCT FROM NULLIF(item.project_id,'')
		ORDER BY recent.accessed_at DESC,item.object_kind COLLATE "C",item.project_id COLLATE "C",item.object_id COLLATE "C"
		LIMIT ` + query.bind(recentSearchLimit)
	items, err := queryRows(ctx, scope.Transaction(), scanRecentSearchItem, statement, query.args...)
	return sliceOrEmpty(items), err
}

func scanRecentSearchItem(row scanner) (RecentSearchItem, error) {
	item := RecentSearchItem{}
	if err := row.Scan(&item.Kind, &item.ID, &item.ProjectID, &item.SpaceID, &item.OwnerKind, &item.OwnerID,
		&item.Title, &item.TypeID, &item.Status, &item.StatusCategory, &item.Archived,
		&item.CreatedAt, &item.UpdatedAt, &item.AccessedAt); err != nil {
		return RecentSearchItem{}, err
	}
	item.CreatedAt, item.UpdatedAt, item.AccessedAt = item.CreatedAt.UTC(), item.UpdatedAt.UTC(), item.AccessedAt.UTC()
	item.APIPath = item.resourceAPIPath(false)
	item.MatchedScopes = []string{}
	item.Snippet.Highlights = []SearchHighlight{}
	return item, nil
}

func newRecentSearchQuery(scope authz.Context) globalSearchSQL {
	query := globalSearchSQL{input: GlobalSearchInput{IncludeCompleted: true, IncludeArchived: true}, titleOnly: true}
	query.tenant = query.bind(scope.TenantID())
	query.member = query.bind(scope.Subject().MemberID())
	return query
}

func (q *globalSearchSQL) recentSearchTarget(ref RecentSearchItemRef) string {
	id, project := q.bind(ref.ID), q.bind(ref.ProjectID)
	if ref.Kind == "dashboard" {
		return `SELECT board.tenant_id,board.project_id,'dashboard',board.id::text,'title','',5,true
			FROM metric_boards board WHERE (board.tenant_id,board.id)=($1,` + id + `::uuid)
				AND (` + project + `::text='' OR board.project_id=` + project + `::text)`
	}
	return `SELECT $1::text,NULLIF(` + project + `::text,''),` + q.bind(ref.Kind) + `::text,` + id + `::text,'title','',5,true`
}

func (q *globalSearchSQL) recentSearchVisibility(candidates, kind string) string {
	scopes := q.projectScopes("")
	var visible string
	switch kind {
	case "work_item":
		visible = q.workItemRows()
	case "view":
		visible = q.catalogRows(SearchViews)
	case "dashboard":
		visible = q.metricBoardCatalogRows(false)
	default:
		visible = strings.Join([]string{q.workItemRows(), q.catalogRows(SearchViews), q.metricBoardCatalogRows(false)}, " UNION ALL ")
	}
	return `WITH ` + scopes + `,
		matched_search_fragments(tenant_id,project_id,object_kind,object_id,fragment_kind,fragment_id,score,direct) AS (` + candidates + `),
		recent_search_visible(object_kind,object_id,project_id,space_id,owner_kind,owner_id,title,type_id,status,status_category,
			archived,created_at,updated_at,fragment_kind,fragment_id,score,direct,document_project_id) AS (` + visible + `)`
}
