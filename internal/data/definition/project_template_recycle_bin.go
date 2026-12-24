package definition

import (
	"context"
	"database/sql"
	"errors"
	"time"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
)

const templateManageableToMember = `EXISTS (
	SELECT 1 FROM space_effective_members m WHERE (m.tenant_id, m.space_id, m.member_id) = (t.tenant_id, t.space_id, $2)
	AND m.role = 'admin')`

const templateLifecycleQuery = `SELECT t.id, COALESCE(d.name, t.name), COALESCE(d.description, t.description),
	t.space_id, t.lifecycle_revision, t.deleted_at, COALESCE(t.deleted_by_member_id, '')
	FROM project_templates t LEFT JOIN project_template_drafts d ON (d.tenant_id, d.template_id) = (t.tenant_id, t.id)
	WHERE t.tenant_id = $1 AND ` + templateHomeActiveSQL + ` AND (` + templateManageableToMember + `)`

func scanTemplateLifecycle(row scanner) (definitionbiz.TemplateRecycleBinEntry, error) {
	var item definitionbiz.TemplateRecycleBinEntry
	err := row.Scan(&item.ID, &item.Name, &item.Description, &item.SpaceID, &item.Revision, &item.DeletedAt, &item.DeletedByMemberID)
	if item.DeletedAt != nil {
		at := item.DeletedAt.UTC()
		item.DeletedAt = &at
	}
	return item, err
}

func (s *Service) TemplateRecycleBin(ctx context.Context, actor definitionbiz.Actor, input definitionbiz.RecordPageQuery) (definitionbiz.TemplateRecycleBinPage, error) {
	limit, position, err := recycleBinPagination(input, actor, "project_template")
	if err != nil {
		return definitionbiz.TemplateRecycleBinPage{}, err
	}
	return readSpaceValue(ctx, s, func(tx *sql.Tx) (definitionbiz.TemplateRecycleBinPage, error) {
		if err := requireTenantMember(ctx, tx, actor); err != nil {
			return definitionbiz.TemplateRecycleBinPage{}, err
		}
		rows, err := tx.QueryContext(ctx, templateLifecycleQuery+` AND t.deleted_at IS NOT NULL
			AND ($3::timestamptz IS NULL OR (t.deleted_at, t.id) < ($3, $4)) ORDER BY t.deleted_at DESC, t.id DESC LIMIT $5`,
			actor.TenantID(), actor.MemberID(), position.DeletedAt, position.ID, limit+1)
		items, err := querySpaceRows(rows, err, scanTemplateLifecycle)
		if err != nil {
			return definitionbiz.TemplateRecycleBinPage{}, err
		}
		page := definitionbiz.TemplateRecycleBinPage{Items: sliceOrEmpty(items)}
		if len(items) > limit {
			page.Items = items[:limit]
			last := page.Items[limit-1]
			page.NextCursor, err = recycleBinCursor(position.Scope, last.ID, *last.DeletedAt)
			if err != nil {
				return definitionbiz.TemplateRecycleBinPage{}, err
			}
		}
		return page, nil
	})
}

func (s *Service) DeleteTemplate(ctx context.Context, actor definitionbiz.Actor, templateID string, revision int64) (definitionbiz.TemplateRecycleBinEntry, error) {
	return s.changeTemplateLifecycle(ctx, actor, templateID, revision, true)
}

func (s *Service) RestoreTemplateFromRecycleBin(ctx context.Context, actor definitionbiz.Actor, templateID string, revision int64) (definitionbiz.TemplateRecycleBinEntry, error) {
	return s.changeTemplateLifecycle(ctx, actor, templateID, revision, false)
}

func (s *Service) changeTemplateLifecycle(ctx context.Context, actor definitionbiz.Actor, templateID string, revision int64, deleting bool) (definitionbiz.TemplateRecycleBinEntry, error) {
	if actor.IsApplication() {
		return definitionbiz.TemplateRecycleBinEntry{}, applicationOperationForbidden()
	}
	if revision < 1 || !configIdentifier.MatchString(templateID) {
		return definitionbiz.TemplateRecycleBinEntry{}, invalid("invalid_template_revision", "请选择有效的模板和当前生命周期修订号")
	}
	return writeSpaceValue(ctx, s, func(tx *sql.Tx) (definitionbiz.TemplateRecycleBinEntry, error) {
		// Template consumers hold a shared tenant-directory lock while adopting a
		// source or establishing a live dependency. Serialize the tombstone with them.
		if err := lockTenantDirectory(ctx, tx, actor.TenantID(), true); err != nil {
			return definitionbiz.TemplateRecycleBinEntry{}, err
		}
		if err := requireTenantMember(ctx, tx, actor); err != nil {
			return definitionbiz.TemplateRecycleBinEntry{}, err
		}
		entry, err := scanTemplateLifecycle(tx.QueryRowContext(ctx, templateLifecycleQuery+` AND t.id = $3
			AND (t.deleted_at IS NULL) = $4 FOR UPDATE OF t`, actor.TenantID(), actor.MemberID(), templateID, deleting))
		if errors.Is(err, sql.ErrNoRows) {
			return definitionbiz.TemplateRecycleBinEntry{}, missing("template_not_found", "模板不存在或无法访问")
		}
		if err != nil {
			return definitionbiz.TemplateRecycleBinEntry{}, err
		}
		if entry.SpaceID != "" {
			if _, err := requireScopedSpaceAdmin(ctx, tx, actor, entry.SpaceID, "project_template.manage", true); err != nil {
				return definitionbiz.TemplateRecycleBinEntry{}, err
			}
		}
		if entry.Revision != revision {
			return definitionbiz.TemplateRecycleBinEntry{}, staleTemplateLifecycle()
		}
		var occurredAt time.Time
		err = tx.QueryRowContext(ctx, `UPDATE project_templates
			SET deleted_at = CASE WHEN $4 THEN statement_timestamp() END,
			    deleted_by_member_id = CASE WHEN $4 THEN $5::text END,
			    lifecycle_revision = lifecycle_revision + 1
			WHERE (tenant_id, id, lifecycle_revision) = ($1, $2, $3) AND (deleted_at IS NULL) = $4
			RETURNING lifecycle_revision, deleted_at, COALESCE(deleted_by_member_id, ''), statement_timestamp()`,
			actor.TenantID(), templateID, revision, deleting, actor.MemberID()).
			Scan(&entry.Revision, &entry.DeletedAt, &entry.DeletedByMemberID, &occurredAt)
		if errors.Is(err, sql.ErrNoRows) {
			return definitionbiz.TemplateRecycleBinEntry{}, staleTemplateLifecycle()
		}
		if err != nil {
			return definitionbiz.TemplateRecycleBinEntry{}, err
		}
		occurredAt = occurredAt.UTC()
		action := "restored"
		if deleting {
			entry.DeletedAt, action = &occurredAt, "deleted"
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO project_template_lifecycle_audit
			(tenant_id, template_id, revision, actor_member_id, request_id, action, occurred_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7)`, actor.TenantID(), entry.ID, entry.Revision, actor.MemberID(), actor.RequestID, action, occurredAt); err != nil {
			return definitionbiz.TemplateRecycleBinEntry{}, err
		}
		if entry.SpaceID != "" {
			resource := eventResource{Type: "project_template_lifecycle", ID: entry.ID, Revision: entry.Revision, Name: entry.Name}
			data := map[string]any{"templateId": entry.ID, "lifecycleRevision": entry.Revision}
			if err := appendSpaceEvent(ctx, tx, actor, entry.SpaceID, "space.project_template_"+action, resource, occurredAt, data, data); err != nil {
				return definitionbiz.TemplateRecycleBinEntry{}, err
			}
		}
		return entry, nil
	})
}

func staleTemplateLifecycle() error {
	return conflict("stale_template_lifecycle_revision", "模板生命周期已更改，请刷新后重试")
}
