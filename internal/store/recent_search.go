package store

import (
	"context"
	"database/sql"
	"strings"
	"time"
)

const (
	recentSearchLimit         = 100
	recentSearchLockNamespace = 397815014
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
	// Run each member's upsert and prune serially. READ COMMITTED lets a
	// writer that waited here see the previous writer's committed history.
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($3::int,
		hashtext(jsonb_build_array($1::text,$2::text)::text))`,
		actor.TenantID, actor.MemberID, recentSearchLockNamespace); err != nil {
		return err
	}
	if err := requireTenantMember(ctx, tx, actor); err != nil {
		return err
	}
	query := newRecentSearchQuery(actor)
	candidates := query.recentSearchTarget(ref)
	statement := query.recentSearchVisibility(candidates, ref.Kind) + `
		INSERT INTO search_recent_items (tenant_id,member_id,project_id,object_kind,object_id,accessed_at)
		SELECT $1,$2,NULLIF(item.project_id,''),item.object_kind,item.object_id,
			GREATEST(clock_timestamp(),(SELECT max(accessed_at)+interval '1 microsecond' FROM search_recent_items
				WHERE (tenant_id,member_id)=($1,$2)))
		FROM recent_search_visible item WHERE ` + tenantMemberActiveSQL + `
		ON CONFLICT (tenant_id,member_id,project_id,object_kind,object_id) DO UPDATE
		SET accessed_at=excluded.accessed_at`
	result, err := tx.ExecContext(ctx, statement, query.args...)
	if err != nil {
		return err
	}
	written, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if written == 0 {
		return missing("recent_item_not_found", "最近访问对象不存在或无法访问")
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM search_recent_items recent USING (
		SELECT project_id,object_kind,object_id FROM search_recent_items WHERE (tenant_id,member_id)=($1,$2)
		ORDER BY accessed_at DESC,object_kind COLLATE "C",COALESCE(project_id,'') COLLATE "C",object_id COLLATE "C" OFFSET $3
	) excess WHERE (recent.tenant_id,recent.member_id,recent.object_kind,recent.object_id)=($1,$2,excess.object_kind,excess.object_id)
		AND recent.project_id IS NOT DISTINCT FROM excess.project_id`, actor.TenantID, actor.MemberID, recentSearchLimit); err != nil {
		return err
	}
	return tx.Commit()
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
	if err := requireTenantMember(ctx, tx, actor); err != nil {
		return nil, err
	}
	items, err := readRecentSearchItems(ctx, tx, actor)
	if err != nil {
		return nil, err
	}
	return items, tx.Commit()
}

// The caller has checked the member's identity in this transaction.
func readRecentSearchItems(ctx context.Context, tx *sql.Tx, actor Principal) ([]RecentSearchItem, error) {
	query := newRecentSearchQuery(actor)
	candidates := `SELECT tenant_id,project_id,object_kind,object_id,'title','',5,true
		FROM search_recent_items WHERE (tenant_id,member_id)=($1,$2)`
	statement := query.recentSearchVisibility(candidates, "") + `
		SELECT item.object_kind,item.object_id,item.project_id,item.space_id,item.owner_kind,item.owner_id,
			item.title,item.type_id,item.status,item.status_category,item.archived,item.created_at,item.updated_at,recent.accessed_at
		FROM recent_search_visible item JOIN search_recent_items recent
			ON (recent.tenant_id,recent.member_id,recent.object_kind,recent.object_id)=($1,$2,item.object_kind,item.object_id)
			AND recent.project_id IS NOT DISTINCT FROM NULLIF(item.project_id,'')
		ORDER BY recent.accessed_at DESC,item.object_kind COLLATE "C",item.project_id COLLATE "C",item.object_id COLLATE "C"
		LIMIT ` + query.bind(recentSearchLimit)
	items, err := queryRows(ctx, tx, scanRecentSearchItem, statement, query.args...)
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

func newRecentSearchQuery(actor Principal) globalSearchSQL {
	query := globalSearchSQL{input: GlobalSearchInput{IncludeCompleted: true, IncludeArchived: true}, titleOnly: true}
	query.tenant = query.bind(actor.TenantID)
	query.member = query.bind(actor.MemberID)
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
	scopes := q.projectScopes(globalSearchAccess{})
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
