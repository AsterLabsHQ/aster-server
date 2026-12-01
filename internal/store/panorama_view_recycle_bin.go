package store

import (
	"context"
	"database/sql"
	"errors"
)

const panoramaViewRecycleSelect = `SELECT v.id,v.settings->>'name',v.visibility,v.revision,v.deleted_at,COALESCE(v.deleted_by_member_id,'')
	FROM panorama_views v WHERE (v.tenant_id,v.space_id)=($1,$2) AND v.deleted_at IS NOT NULL
	AND ((v.visibility='private' AND v.created_by_member_id=$3) OR (v.visibility='shared' AND $4::boolean))`

func (s *Store) PanoramaViewRecycleBin(ctx context.Context, actor Principal, spaceID string, input RecordPageQuery) (ViewRecycleBinPage, error) {
	if actor.IsApplication() {
		return ViewRecycleBinPage{}, applicationOperationForbidden()
	}
	if !configIdentifier.MatchString(spaceID) {
		return ViewRecycleBinPage{}, invalid("invalid_view_recycle_bin", "请选择有效的回收站空间")
	}
	limit, position, err := recycleBinPagination(input, actor, "panorama_view", spaceID)
	if err != nil {
		return ViewRecycleBinPage{}, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return ViewRecycleBinPage{}, err
	}
	defer tx.Rollback()
	space, err := spaceAccess(ctx, tx, actor, spaceID, false)
	if err != nil {
		return ViewRecycleBinPage{}, err
	}
	items, err := queryRows(ctx, tx, scanViewRecycleBinEntry, panoramaViewRecycleSelect+`
		AND ($5::timestamptz IS NULL OR (v.deleted_at,v.id)<($5::timestamptz,$6::text))
		ORDER BY v.deleted_at DESC,v.id DESC LIMIT $7`,
		actor.TenantID, spaceID, actor.MemberID, space.Role == "admin", position.DeletedAt, position.ID, limit+1)
	if err != nil {
		return ViewRecycleBinPage{}, err
	}
	page, err := paginateViewRecycleBin(items, limit, position.Scope)
	if err != nil {
		return ViewRecycleBinPage{}, err
	}
	return page, tx.Commit()
}

func (s *Store) RestorePanoramaViewFromRecycleBin(ctx context.Context, actor Principal, spaceID, viewID string, revision int64) (ViewRecycleBinEntry, error) {
	if actor.IsApplication() {
		return ViewRecycleBinEntry{}, applicationOperationForbidden()
	}
	if !configIdentifier.MatchString(spaceID) || !configIdentifier.MatchString(viewID) || revision < 1 {
		return ViewRecycleBinEntry{}, invalid("invalid_panorama_view_revision", "请选择有效的空间、全景视图和回收站修订号")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ViewRecycleBinEntry{}, err
	}
	defer tx.Rollback()
	if err := lockPanoramaTenant(ctx, tx, actor); err != nil {
		return ViewRecycleBinEntry{}, err
	}
	space, err := spaceAccess(ctx, tx, actor, spaceID, true)
	if err != nil {
		return ViewRecycleBinEntry{}, err
	}
	entry, err := scanViewRecycleBinEntry(tx.QueryRowContext(ctx, panoramaViewRecycleSelect+` AND v.id=$5`,
		actor.TenantID, spaceID, actor.MemberID, space.Role == "admin", viewID))
	if errors.Is(err, sql.ErrNoRows) {
		return ViewRecycleBinEntry{}, missing("panorama_view_not_found", "全景视图不存在或无法访问")
	}
	if err != nil {
		return ViewRecycleBinEntry{}, err
	}
	if entry.Revision != revision {
		return ViewRecycleBinEntry{}, stalePanoramaViewRevision()
	}
	err = tx.QueryRowContext(ctx, `UPDATE panorama_views SET deleted_at=NULL,deleted_by_member_id=NULL,revision=revision+1
		WHERE (tenant_id,space_id,id,revision)=($1,$2,$3,$4) AND deleted_at IS NOT NULL RETURNING revision`,
		actor.TenantID, spaceID, viewID, revision).Scan(&entry.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return ViewRecycleBinEntry{}, stalePanoramaViewRevision()
	}
	if err != nil {
		return ViewRecycleBinEntry{}, err
	}
	if err := writeCatalogSearchTitle(ctx, tx, actor.TenantID, "", "view", entry.ID, entry.Name); err != nil {
		return ViewRecycleBinEntry{}, err
	}
	restored := PanoramaView{ID: entry.ID, PanoramaViewInput: PanoramaViewInput{SpaceID: spaceID, Visibility: entry.Visibility, Revision: entry.Revision}}
	if err := appendPanoramaViewEvent(ctx, tx, actor, restored, "space.panorama_view_restored"); err != nil {
		return ViewRecycleBinEntry{}, err
	}
	return entry, tx.Commit()
}
