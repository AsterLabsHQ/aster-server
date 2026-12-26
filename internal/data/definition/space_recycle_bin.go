package definition

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"time"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
)

// Physical membership remains available to evaluate current recovery authority.
const spaceLifecycleQuery = `SELECT s.id, s.name, s.lifecycle_revision, s.deleted_at,
	COALESCE(s.deleted_by_member_id, '') FROM spaces s WHERE s.tenant_id = $1 AND (
		EXISTS (SELECT 1 FROM tenant_admins administrator
			WHERE (administrator.tenant_id,administrator.member_id)=(s.tenant_id,$2))
		OR EXISTS (SELECT 1 FROM space_effective_members member
			WHERE (member.tenant_id,member.space_id,member.member_id)=(s.tenant_id,s.id,$2) AND member.role='admin')
	)`

func scanSpaceLifecycle(row scanner) (definitionbiz.SpaceRecycleBinEntry, error) {
	var entry definitionbiz.SpaceRecycleBinEntry
	err := row.Scan(&entry.ID, &entry.Name, &entry.Revision, &entry.DeletedAt, &entry.DeletedByMemberID)
	if errors.Is(err, sql.ErrNoRows) {
		return definitionbiz.SpaceRecycleBinEntry{}, missing("space_not_found", "空间不存在或无法访问")
	}
	if entry.DeletedAt != nil {
		at := entry.DeletedAt.UTC()
		entry.DeletedAt = &at
	}
	return entry, err
}

func (s *Service) SpaceLifecycle(ctx context.Context, actor definitionbiz.Actor, spaceID string) (definitionbiz.SpaceRecycleBinEntry, error) {
	if actor.IsApplication() {
		return definitionbiz.SpaceRecycleBinEntry{}, applicationOperationForbidden()
	}
	return readSpaceValue(ctx, s, func(tx *sql.Tx) (definitionbiz.SpaceRecycleBinEntry, error) {
		if err := requireTenantMember(ctx, tx, actor); err != nil {
			return definitionbiz.SpaceRecycleBinEntry{}, err
		}
		return scanSpaceLifecycle(tx.QueryRowContext(ctx, spaceLifecycleQuery+` AND s.id = $3`,
			actor.TenantID(), actor.MemberID(), spaceID))
	})
}

type recycleBinPosition struct {
	Scope     string     `json:"scope"`
	DeletedAt *time.Time `json:"at"`
	ID        string     `json:"id"`
}

func recycleBinPagination(input definitionbiz.RecordPageQuery, actor definitionbiz.Actor, kind string) (int, recycleBinPosition, error) {
	limit := input.Limit
	switch {
	case limit == 0:
		limit = 50
	case limit < 1 || limit > 100:
		return 0, recycleBinPosition{}, invalid("invalid_limit", "每页工作项数量须为 1 至 100")
	}
	scopeBytes, err := json.Marshal([]string{actor.TenantID(), actor.MemberID(), kind, ""})
	if err != nil {
		return 0, recycleBinPosition{}, err
	}
	checksum := sha256.Sum256(scopeBytes)
	scope := base64.RawURLEncoding.EncodeToString(checksum[:])
	if input.Cursor == "" {
		return limit, recycleBinPosition{Scope: scope}, nil
	}
	invalidCursor := invalid("invalid_cursor", "回收站分页标识无效")
	if len(input.Cursor) > 512 {
		return 0, recycleBinPosition{}, invalidCursor
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(input.Cursor)
	var position recycleBinPosition
	if err != nil || json.Unmarshal(raw, &position) != nil || position.Scope != scope || position.DeletedAt == nil ||
		position.DeletedAt.IsZero() || !configIdentifier.MatchString(position.ID) {
		return 0, recycleBinPosition{}, invalidCursor
	}
	return limit, position, nil
}

func recycleBinCursor(scope, id string, deletedAt time.Time) (string, error) {
	encoded, err := json.Marshal(recycleBinPosition{Scope: scope, DeletedAt: &deletedAt, ID: id})
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(encoded), nil
}

func (s *Service) SpaceRecycleBin(ctx context.Context, actor definitionbiz.Actor, input definitionbiz.RecordPageQuery) (definitionbiz.SpaceRecycleBinPage, error) {
	if actor.IsApplication() {
		return definitionbiz.SpaceRecycleBinPage{}, applicationOperationForbidden()
	}
	limit, position, err := recycleBinPagination(input, actor, "space")
	if err != nil {
		return definitionbiz.SpaceRecycleBinPage{}, err
	}
	return readSpaceValue(ctx, s, func(tx *sql.Tx) (definitionbiz.SpaceRecycleBinPage, error) {
		if err := requireTenantMember(ctx, tx, actor); err != nil {
			return definitionbiz.SpaceRecycleBinPage{}, err
		}
		rows, err := tx.QueryContext(ctx, spaceLifecycleQuery+` AND s.deleted_at IS NOT NULL
			AND ($3::timestamptz IS NULL OR (s.deleted_at,s.id) < ($3,$4))
			ORDER BY s.deleted_at DESC,s.id DESC LIMIT $5`, actor.TenantID(), actor.MemberID(), position.DeletedAt, position.ID, limit+1)
		items, err := querySpaceRows(rows, err, scanSpaceLifecycle)
		if err != nil {
			return definitionbiz.SpaceRecycleBinPage{}, err
		}
		page := definitionbiz.SpaceRecycleBinPage{Items: sliceOrEmpty(items)}
		if len(items) > limit {
			page.Items = items[:limit]
			last := page.Items[limit-1]
			page.NextCursor, err = recycleBinCursor(position.Scope, last.ID, *last.DeletedAt)
			if err != nil {
				return definitionbiz.SpaceRecycleBinPage{}, err
			}
		}
		return page, nil
	})
}

func (s *Service) DeleteSpace(ctx context.Context, actor definitionbiz.Actor, spaceID string, input definitionbiz.DeleteSpaceInput) (definitionbiz.SpaceRecycleBinEntry, error) {
	return s.changeSpaceLifecycle(ctx, actor, spaceID, input.Revision, &input.ConfirmName)
}

func (s *Service) RestoreSpaceFromRecycleBin(ctx context.Context, actor definitionbiz.Actor, spaceID string, revision int64) (definitionbiz.SpaceRecycleBinEntry, error) {
	return s.changeSpaceLifecycle(ctx, actor, spaceID, revision, nil)
}

func (s *Service) changeSpaceLifecycle(ctx context.Context, actor definitionbiz.Actor, spaceID string, revision int64, confirmName *string) (definitionbiz.SpaceRecycleBinEntry, error) {
	if actor.IsApplication() {
		return definitionbiz.SpaceRecycleBinEntry{}, applicationOperationForbidden()
	}
	if revision < 1 || !configIdentifier.MatchString(spaceID) {
		return definitionbiz.SpaceRecycleBinEntry{}, invalid("invalid_space_lifecycle_revision", "请选择有效的空间和当前生命周期修订号")
	}
	deleting := confirmName != nil
	if deleting && !configText(*confirmName, 120) {
		return definitionbiz.SpaceRecycleBinEntry{}, invalid("invalid_space_confirmation", "请输入 1 至 120 字的空间名称以确认回收")
	}
	return writeSpaceValue(ctx, s, func(tx *sql.Tx) (definitionbiz.SpaceRecycleBinEntry, error) {
		if err := lockTenantDirectory(ctx, tx, actor.TenantID(), true); err != nil {
			return definitionbiz.SpaceRecycleBinEntry{}, err
		}
		if err := requireTenantMember(ctx, tx, actor); err != nil {
			return definitionbiz.SpaceRecycleBinEntry{}, err
		}
		const query = spaceLifecycleQuery + ` AND s.id = $3 AND (s.deleted_at IS NULL) = $4`
		if _, err := scanSpaceLifecycle(tx.QueryRowContext(ctx, query, actor.TenantID(), actor.MemberID(), spaceID, deleting)); err != nil {
			return definitionbiz.SpaceRecycleBinEntry{}, err
		}
		// Exclude project creation with the tenant lock and drain project writers.
		var lockedProjects int64
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM (
			SELECT id FROM projects WHERE (tenant_id,space_id)=($1,$2) ORDER BY id COLLATE "C" FOR UPDATE
		) children`, actor.TenantID(), spaceID).Scan(&lockedProjects); err != nil {
			return definitionbiz.SpaceRecycleBinEntry{}, err
		}
		if _, err := scanSpaceLifecycle(tx.QueryRowContext(ctx, query+` FOR UPDATE OF s`, actor.TenantID(), actor.MemberID(), spaceID, deleting)); err != nil {
			return definitionbiz.SpaceRecycleBinEntry{}, err
		}
		// A concurrent space-only change can take effect while this command waits.
		// Resolve current permissions, state, and name again after the wait.
		entry, err := scanSpaceLifecycle(tx.QueryRowContext(ctx, query, actor.TenantID(), actor.MemberID(), spaceID, deleting))
		if err != nil {
			return definitionbiz.SpaceRecycleBinEntry{}, err
		}
		if err := requireTenantMember(ctx, tx, actor); err != nil {
			return definitionbiz.SpaceRecycleBinEntry{}, err
		}
		if entry.Revision != revision {
			return definitionbiz.SpaceRecycleBinEntry{}, staleSpaceLifecycle()
		}
		if deleting {
			if entry.Name != *confirmName {
				return definitionbiz.SpaceRecycleBinEntry{}, conflict("space_confirmation_mismatch", "请输入当前空间的完整名称以确认回收")
			}
			if err := checkSpaceRecycleDependencies(ctx, tx, actor.TenantID(), spaceID); err != nil {
				return definitionbiz.SpaceRecycleBinEntry{}, err
			}
			if err := s.closeRecycledProjectAccessRequests(ctx, tx, actor.TenantID(), "", spaceID); err != nil {
				return definitionbiz.SpaceRecycleBinEntry{}, err
			}
		}

		var occurredAt time.Time
		err = tx.QueryRowContext(ctx, `UPDATE spaces SET
			deleted_at = CASE WHEN $4 THEN statement_timestamp() END,
			deleted_by_member_id = CASE WHEN $4 THEN $5::text END,
			lifecycle_revision = lifecycle_revision + 1
			WHERE (tenant_id,id,lifecycle_revision)=($1,$2,$3) AND (deleted_at IS NULL) = $4
			RETURNING lifecycle_revision, deleted_at, COALESCE(deleted_by_member_id, ''), statement_timestamp()`,
			actor.TenantID(), spaceID, revision, deleting, actor.MemberID()).
			Scan(&entry.Revision, &entry.DeletedAt, &entry.DeletedByMemberID, &occurredAt)
		if errors.Is(err, sql.ErrNoRows) {
			return definitionbiz.SpaceRecycleBinEntry{}, staleSpaceLifecycle()
		}
		if err != nil {
			return definitionbiz.SpaceRecycleBinEntry{}, err
		}
		occurredAt = occurredAt.UTC()
		eventType := "space.restored"
		if deleting {
			entry.DeletedAt, eventType = &occurredAt, "space.deleted"
		}
		resource := eventResource{Type: "space_lifecycle", ID: spaceID, Revision: entry.Revision, Name: entry.Name}
		data := map[string]any{"spaceId": spaceID, "lifecycleRevision": entry.Revision}
		if err := appendSpaceEvent(ctx, tx, actor, spaceID, eventType, resource, occurredAt, data, data); err != nil {
			return definitionbiz.SpaceRecycleBinEntry{}, err
		}
		return entry, nil
	})
}

func staleSpaceLifecycle() error {
	return conflict("stale_space_lifecycle_revision", "空间生命周期已更改，请刷新后重试")
}
