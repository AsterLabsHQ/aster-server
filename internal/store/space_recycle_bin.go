package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

type SpaceRecycleBinEntry struct {
	ID                string     `json:"id"`
	Name              string     `json:"name"`
	Revision          int64      `json:"revision"`
	DeletedAt         *time.Time `json:"deletedAt,omitempty"`
	DeletedByMemberID string     `json:"deletedByMemberId,omitempty"`
}

type SpaceRecycleBinPage struct {
	Items      []SpaceRecycleBinEntry `json:"items"`
	NextCursor string                 `json:"nextCursor,omitempty"`
}

type DeleteSpaceInput struct {
	Revision    int64  `json:"revision"`
	ConfirmName string `json:"confirmName"`
}

// Physical membership remains available to evaluate current recovery authority.
const spaceLifecycleQuery = `SELECT s.id, s.name, s.lifecycle_revision, s.deleted_at,
	COALESCE(s.deleted_by_member_id, '') FROM spaces s WHERE s.tenant_id = $1 AND (
		EXISTS (SELECT 1 FROM tenant_admins administrator
			WHERE (administrator.tenant_id,administrator.member_id)=(s.tenant_id,$2))
		OR EXISTS (SELECT 1 FROM space_effective_members member
			WHERE (member.tenant_id,member.space_id,member.member_id)=(s.tenant_id,s.id,$2) AND member.role='admin')
	)`

func scanSpaceLifecycle(row scanner) (SpaceRecycleBinEntry, error) {
	var entry SpaceRecycleBinEntry
	err := row.Scan(&entry.ID, &entry.Name, &entry.Revision, &entry.DeletedAt, &entry.DeletedByMemberID)
	if errors.Is(err, sql.ErrNoRows) {
		return SpaceRecycleBinEntry{}, missing("space_not_found", "空间不存在或无法访问")
	}
	if entry.DeletedAt != nil {
		at := entry.DeletedAt.UTC()
		entry.DeletedAt = &at
	}
	return entry, err
}

func (s *Store) SpaceLifecycle(ctx context.Context, actor Principal, spaceID string) (SpaceRecycleBinEntry, error) {
	if actor.IsApplication() {
		return SpaceRecycleBinEntry{}, applicationOperationForbidden()
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return SpaceRecycleBinEntry{}, err
	}
	defer tx.Rollback()
	if err := requireTenantMember(ctx, tx, actor); err != nil {
		return SpaceRecycleBinEntry{}, err
	}
	entry, err := scanSpaceLifecycle(tx.QueryRowContext(ctx, spaceLifecycleQuery+` AND s.id = $3`,
		actor.TenantID, actor.MemberID, spaceID))
	if err != nil {
		return SpaceRecycleBinEntry{}, err
	}
	return entry, tx.Commit()
}

func (s *Store) SpaceRecycleBin(ctx context.Context, actor Principal, input RecordPageQuery) (SpaceRecycleBinPage, error) {
	if actor.IsApplication() {
		return SpaceRecycleBinPage{}, applicationOperationForbidden()
	}
	limit, position, err := recycleBinPagination(input, actor, "space", "")
	if err != nil {
		return SpaceRecycleBinPage{}, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return SpaceRecycleBinPage{}, err
	}
	defer tx.Rollback()
	if err := requireTenantMember(ctx, tx, actor); err != nil {
		return SpaceRecycleBinPage{}, err
	}
	items, err := queryRows(ctx, tx, scanSpaceLifecycle, spaceLifecycleQuery+` AND s.deleted_at IS NOT NULL
		AND ($3::timestamptz IS NULL OR (s.deleted_at,s.id) < ($3,$4))
		ORDER BY s.deleted_at DESC,s.id DESC LIMIT $5`, actor.TenantID, actor.MemberID, position.DeletedAt, position.ID, limit+1)
	if err != nil {
		return SpaceRecycleBinPage{}, err
	}
	page := SpaceRecycleBinPage{Items: sliceOrEmpty(items)}
	if len(items) > limit {
		page.Items = items[:limit]
		last := page.Items[limit-1]
		page.NextCursor, err = recycleBinCursor(position.Scope, last.ID, *last.DeletedAt)
		if err != nil {
			return SpaceRecycleBinPage{}, err
		}
	}
	return page, tx.Commit()
}
