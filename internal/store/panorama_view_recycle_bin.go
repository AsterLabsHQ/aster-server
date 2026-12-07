package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"
)

type PanoramaRecycleRevision string

func ValidPanoramaRecycleRevision(revision PanoramaRecycleRevision) bool {
	return ValidPanoramaSettingsRevision(PanoramaSettingsRevision(revision))
}

type PanoramaViewRecycleBinEntry struct {
	ID                string                  `json:"id"`
	Name              string                  `json:"name"`
	Visibility        string                  `json:"visibility"`
	Revision          PanoramaRecycleRevision `json:"revision"`
	DeletedAt         time.Time               `json:"deletedAt"`
	DeletedByMemberID string                  `json:"deletedByMemberId,omitempty"`
}

type PanoramaViewRecycleBinPage struct {
	Items      []PanoramaViewRecycleBinEntry `json:"items"`
	NextCursor string                        `json:"nextCursor,omitempty"`
}

const panoramaViewRecycleSelect = `SELECT v.id,v.settings->>'name',v.visibility,v.revision,v.deleted_at,COALESCE(v.deleted_by_member_id,'')
	FROM panorama_views v WHERE (v.tenant_id,v.space_id)=($1,$2) AND v.deleted_at IS NOT NULL
	AND ((v.visibility='private' AND v.created_by_member_id=$3) OR (v.visibility='shared' AND $4::boolean))`

type deletedPanoramaView struct {
	PanoramaViewRecycleBinEntry
	rowRevision int64
}

func scanDeletedPanoramaView(row scanner, actor Principal, spaceID string) (deletedPanoramaView, error) {
	var entry deletedPanoramaView
	if err := row.Scan(&entry.ID, &entry.Name, &entry.Visibility, &entry.rowRevision, &entry.DeletedAt, &entry.DeletedByMemberID); err != nil {
		return deletedPanoramaView{}, err
	}
	entry.DeletedAt = entry.DeletedAt.UTC()
	identity, err := json.Marshal([]string{"deleted-panorama-view", actor.TenantID, actor.MemberID,
		spaceID, entry.ID, entry.DeletedAt.Format(time.RFC3339Nano)})
	if err != nil {
		return deletedPanoramaView{}, err
	}
	digest := sha256.Sum256(identity)
	entry.Revision = PanoramaRecycleRevision(hex.EncodeToString(digest[:]))
	return entry, nil
}

func (s *Store) PanoramaViewRecycleBin(ctx context.Context, actor Principal, spaceID string, input RecordPageQuery) (PanoramaViewRecycleBinPage, error) {
	if actor.IsApplication() {
		return PanoramaViewRecycleBinPage{}, applicationOperationForbidden()
	}
	if !configIdentifier.MatchString(spaceID) {
		return PanoramaViewRecycleBinPage{}, invalid("invalid_view_recycle_bin", "请选择有效的回收站空间")
	}
	limit, position, err := recycleBinPagination(input, actor, "panorama_view", spaceID)
	if err != nil {
		return PanoramaViewRecycleBinPage{}, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return PanoramaViewRecycleBinPage{}, err
	}
	defer tx.Rollback()
	space, err := panoramaSpaceAccess(ctx, tx, actor, spaceID, "panorama_view.read_deleted", false)
	if err != nil {
		return PanoramaViewRecycleBinPage{}, err
	}
	items, err := queryRows(ctx, tx, func(row scanner) (PanoramaViewRecycleBinEntry, error) {
		entry, err := scanDeletedPanoramaView(row, actor, spaceID)
		return entry.PanoramaViewRecycleBinEntry, err
	}, panoramaViewRecycleSelect+`
		AND ($5::timestamptz IS NULL OR (v.deleted_at,v.id)<($5::timestamptz,$6::text))
		ORDER BY v.deleted_at DESC,v.id DESC LIMIT $7`,
		actor.TenantID, spaceID, actor.MemberID, space.Role == "admin", position.DeletedAt, position.ID, limit+1)
	if err != nil {
		return PanoramaViewRecycleBinPage{}, err
	}
	page := PanoramaViewRecycleBinPage{Items: sliceOrEmpty(items)}
	if len(items) > limit {
		page.Items = items[:limit]
		last := page.Items[limit-1]
		page.NextCursor, err = recycleBinCursor(position.Scope, last.ID, last.DeletedAt)
		if err != nil {
			return PanoramaViewRecycleBinPage{}, err
		}
	}
	return page, tx.Commit()
}

func (s *Store) RestorePanoramaViewFromRecycleBin(ctx context.Context, actor Principal, spaceID, viewID string, revision PanoramaRecycleRevision) (PanoramaView, error) {
	ctx = s.withSearchWriter(ctx)
	if actor.IsApplication() {
		return PanoramaView{}, applicationOperationForbidden()
	}
	if !configIdentifier.MatchString(spaceID) || !configIdentifier.MatchString(viewID) || !ValidPanoramaRecycleRevision(revision) {
		return PanoramaView{}, invalid("invalid_panorama_view_revision", "请选择有效的空间、全景视图和回收站修订号")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return PanoramaView{}, err
	}
	defer tx.Rollback()
	if err := lockPanoramaTenant(ctx, tx, actor); err != nil {
		return PanoramaView{}, err
	}
	space, err := panoramaSpaceAccess(ctx, tx, actor, spaceID, "panorama_view.restore", true)
	if err != nil {
		return PanoramaView{}, err
	}
	entry, err := scanDeletedPanoramaView(tx.QueryRowContext(ctx, panoramaViewRecycleSelect+` AND v.id=$5`,
		actor.TenantID, spaceID, actor.MemberID, space.Role == "admin", viewID), actor, spaceID)
	if errors.Is(err, sql.ErrNoRows) {
		return PanoramaView{}, missing("panorama_view_not_found", "全景视图不存在或无法访问")
	}
	if err != nil {
		return PanoramaView{}, err
	}
	if entry.Revision != revision {
		return PanoramaView{}, stalePanoramaViewRevision()
	}
	err = tx.QueryRowContext(ctx, `UPDATE panorama_views
		SET deleted_at=NULL,deleted_by_member_id=NULL,revision=revision+1,active_generation=active_generation+1
		WHERE (tenant_id,space_id,id,revision)=($1,$2,$3,$4) AND deleted_at IS NOT NULL RETURNING revision`,
		actor.TenantID, spaceID, viewID, entry.rowRevision).Scan(&entry.rowRevision)
	if errors.Is(err, sql.ErrNoRows) {
		return PanoramaView{}, stalePanoramaViewRevision()
	}
	if err != nil {
		return PanoramaView{}, err
	}
	if err := writeCatalogSearchTitle(ctx, tx, actor.TenantID, "", "view", entry.ID, entry.Name); err != nil {
		return PanoramaView{}, err
	}
	restored, err := findPanoramaView(ctx, tx, actor, entry.ID)
	if err != nil {
		return PanoramaView{}, err
	}
	if err := s.appendPanoramaViewEvent(ctx, tx, actor, restored, "space.panorama_view_restored"); err != nil {
		return PanoramaView{}, err
	}
	visible, err := projectPanoramaViewDetail(ctx, tx, actor, restored)
	if err != nil {
		return PanoramaView{}, err
	}
	return visible, tx.Commit()
}
