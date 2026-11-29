package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

type TemplateRecycleBinEntry struct {
	ID                string     `json:"id"`
	Name              string     `json:"name"`
	Description       string     `json:"description,omitempty"`
	SpaceID           string     `json:"spaceId,omitempty"`
	Revision          int64      `json:"revision"`
	DeletedAt         *time.Time `json:"deletedAt,omitempty"`
	DeletedByMemberID string     `json:"deletedByMemberId,omitempty"`
}

type TemplateRecycleBinPage struct {
	Items      []TemplateRecycleBinEntry `json:"items"`
	NextCursor string                    `json:"nextCursor,omitempty"`
}

const templateManageableToMember = `(t.space_id IS NULL AND t.created_by_member_id = $2) OR EXISTS (
	SELECT 1 FROM space_effective_members m WHERE (m.tenant_id, m.space_id, m.member_id) = (t.tenant_id, t.space_id, $2)
	AND m.role = 'admin')`

const templateLifecycleQuery = `SELECT t.id, COALESCE(d.name, t.name), COALESCE(d.description, t.description),
	COALESCE(t.space_id, ''), t.lifecycle_revision, t.deleted_at, COALESCE(t.deleted_by_member_id, '')
	FROM project_templates t LEFT JOIN project_template_drafts d ON (d.tenant_id, d.template_id) = (t.tenant_id, t.id)
	WHERE t.tenant_id = $1 AND ` + templateHomeActiveSQL + ` AND (` + templateManageableToMember + `)`

func scanTemplateLifecycle(row scanner) (TemplateRecycleBinEntry, error) {
	var item TemplateRecycleBinEntry
	err := row.Scan(&item.ID, &item.Name, &item.Description, &item.SpaceID, &item.Revision, &item.DeletedAt, &item.DeletedByMemberID)
	if item.DeletedAt != nil {
		at := item.DeletedAt.UTC()
		item.DeletedAt = &at
	}
	return item, err
}

func (s *Store) TemplateRecycleBin(ctx context.Context, actor Principal, input RecordPageQuery) (TemplateRecycleBinPage, error) {
	limit, position, err := recycleBinPagination(input, actor, "project_template", "")
	if err != nil {
		return TemplateRecycleBinPage{}, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return TemplateRecycleBinPage{}, err
	}
	defer tx.Rollback()
	if err := requireTenantMember(ctx, tx, actor); err != nil {
		return TemplateRecycleBinPage{}, err
	}
	items, err := queryRows(ctx, tx, scanTemplateLifecycle, templateLifecycleQuery+` AND t.deleted_at IS NOT NULL
		AND ($3::timestamptz IS NULL OR (t.deleted_at, t.id) < ($3, $4)) ORDER BY t.deleted_at DESC, t.id DESC LIMIT $5`,
		actor.TenantID, actor.MemberID, position.DeletedAt, position.ID, limit+1)
	if err != nil {
		return TemplateRecycleBinPage{}, err
	}
	page := TemplateRecycleBinPage{Items: spaceList(items)}
	if len(items) > limit {
		page.Items = items[:limit]
		last := page.Items[limit-1]
		page.NextCursor, err = recycleBinCursor(position.Scope, last.ID, *last.DeletedAt)
		if err != nil {
			return TemplateRecycleBinPage{}, err
		}
	}
	return page, tx.Commit()
}

func (s *Store) DeleteTemplate(ctx context.Context, actor Principal, templateID string, revision int64) (TemplateRecycleBinEntry, error) {
	return s.changeTemplateLifecycle(ctx, actor, templateID, revision, true)
}

func (s *Store) RestoreTemplateFromRecycleBin(ctx context.Context, actor Principal, templateID string, revision int64) (TemplateRecycleBinEntry, error) {
	return s.changeTemplateLifecycle(ctx, actor, templateID, revision, false)
}

func (s *Store) changeTemplateLifecycle(ctx context.Context, actor Principal, templateID string, revision int64, deleting bool) (TemplateRecycleBinEntry, error) {
	if actor.IsApplication() {
		return TemplateRecycleBinEntry{}, applicationOperationForbidden()
	}
	if revision < 1 || !configIdentifier.MatchString(templateID) {
		return TemplateRecycleBinEntry{}, invalid("invalid_template_revision", "请选择有效的模板和当前生命周期修订号")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return TemplateRecycleBinEntry{}, err
	}
	defer tx.Rollback()
	// Template consumers hold a shared tenant-directory lock while adopting a
	// source or establishing a live dependency. Serialize the tombstone with them.
	if err := lockTenantDirectory(ctx, tx, actor.TenantID, true); err != nil {
		return TemplateRecycleBinEntry{}, err
	}
	if err := requireTenantMember(ctx, tx, actor); err != nil {
		return TemplateRecycleBinEntry{}, err
	}
	entry, err := scanTemplateLifecycle(tx.QueryRowContext(ctx, templateLifecycleQuery+` AND t.id = $3
		AND (t.deleted_at IS NULL) = $4 FOR UPDATE OF t`, actor.TenantID, actor.MemberID, templateID, deleting))
	if errors.Is(err, sql.ErrNoRows) {
		return TemplateRecycleBinEntry{}, missing("template_not_found", "模板不存在或无法访问")
	}
	if err != nil {
		return TemplateRecycleBinEntry{}, err
	}
	if entry.SpaceID != "" {
		if _, err := requireSpaceAdmin(ctx, tx, actor, entry.SpaceID, true); err != nil {
			return TemplateRecycleBinEntry{}, err
		}
	}
	if entry.Revision != revision {
		return TemplateRecycleBinEntry{}, staleTemplateLifecycle()
	}
	if deleting && entry.SpaceID != "" {
		if err := checkTemplateLifecycleDependencies(ctx, tx, actor.TenantID, entry.SpaceID, templateID); err != nil {
			return TemplateRecycleBinEntry{}, err
		}
	}
	var occurredAt time.Time
	err = tx.QueryRowContext(ctx, `UPDATE project_templates
		SET deleted_at = CASE WHEN $4 THEN statement_timestamp() END,
		    deleted_by_member_id = CASE WHEN $4 THEN $5::text END,
		    lifecycle_revision = lifecycle_revision + 1
		WHERE (tenant_id, id, lifecycle_revision) = ($1, $2, $3) AND (deleted_at IS NULL) = $4
		RETURNING lifecycle_revision, deleted_at, COALESCE(deleted_by_member_id, ''), statement_timestamp()`,
		actor.TenantID, templateID, revision, deleting, actor.MemberID).
		Scan(&entry.Revision, &entry.DeletedAt, &entry.DeletedByMemberID, &occurredAt)
	if errors.Is(err, sql.ErrNoRows) {
		return TemplateRecycleBinEntry{}, staleTemplateLifecycle()
	}
	if err != nil {
		return TemplateRecycleBinEntry{}, err
	}
	occurredAt = occurredAt.UTC()
	action := "restored"
	if deleting {
		entry.DeletedAt, action = &occurredAt, "deleted"
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO project_template_lifecycle_audit
		(tenant_id, template_id, revision, actor_member_id, request_id, action, occurred_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`, actor.TenantID, entry.ID, entry.Revision, actor.MemberID, actor.RequestID, action, occurredAt); err != nil {
		return TemplateRecycleBinEntry{}, err
	}
	if entry.SpaceID != "" {
		resource := eventResource{Type: "project_template_lifecycle", ID: entry.ID, Revision: entry.Revision}
		data := map[string]any{"templateId": entry.ID, "lifecycleRevision": entry.Revision}
		if err := appendSpaceConfigEvent(ctx, tx, actor, entry.SpaceID, "space.project_template_"+action, resource, nil, occurredAt, data, data); err != nil {
			return TemplateRecycleBinEntry{}, err
		}
	}
	return entry, tx.Commit()
}

func staleTemplateLifecycle() error {
	return conflict("stale_template_lifecycle_revision", "模板生命周期已更改，请刷新后重试")
}

func checkTemplateLifecycleDependencies(ctx context.Context, tx *sql.Tx, tenantID, spaceID, templateID string) error {
	var activeSync, liveRelation bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM space_template_sync_links
		WHERE (tenant_id, source_space_id, source_template_id) = ($1, $2, $3) AND detached_at IS NULL),
		EXISTS (SELECT 1 FROM cross_space_relations WHERE tenant_id = $1 AND state <> 'revoked'
		AND ((source_space_id, source_template_id) = ($2, $3) OR (target_space_id, target_template_id) = ($2, $3)))`,
		tenantID, spaceID, templateID).Scan(&activeSync, &liveRelation)
	if err != nil {
		return err
	}
	if activeSync || liveRelation {
		return conflict("template_has_live_dependencies", "模板仍用于空间同步或跨空间关联，请先解除关联")
	}
	return nil
}
