package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

type ProjectRecycleBinEntry struct {
	ID                string     `json:"id"`
	Name              string     `json:"name"`
	SpaceID           string     `json:"spaceId"`
	Revision          int64      `json:"revision"`
	DeletedAt         *time.Time `json:"deletedAt,omitempty"`
	DeletedByMemberID string     `json:"deletedByMemberId,omitempty"`
}

type ProjectRecycleBinPage struct {
	Items      []ProjectRecycleBinEntry `json:"items"`
	NextCursor string                   `json:"nextCursor,omitempty"`
}

const projectLifecycleAdminSQL = `EXISTS (SELECT 1 FROM project_members member
	WHERE (member.tenant_id, member.project_id, member.member_id) = (p.tenant_id, p.id, $2)
	AND member.role = 'admin') OR EXISTS (SELECT 1 FROM space_effective_members member
	WHERE (member.tenant_id, member.space_id, member.member_id) = (p.tenant_id, p.space_id, $2)
	AND member.role = 'admin')`

const projectLifecycleQuery = `SELECT p.id, p.name, p.space_id, p.lifecycle_revision, p.deleted_at,
	COALESCE(p.deleted_by_member_id, '') FROM projects p WHERE p.tenant_id = $1 AND (` + projectLifecycleAdminSQL + `)
	AND EXISTS (SELECT 1 FROM active_spaces s WHERE (s.tenant_id,s.id)=(p.tenant_id,p.space_id))`

func scanProjectLifecycle(row scanner) (ProjectRecycleBinEntry, error) {
	var entry ProjectRecycleBinEntry
	err := row.Scan(&entry.ID, &entry.Name, &entry.SpaceID, &entry.Revision, &entry.DeletedAt, &entry.DeletedByMemberID)
	if errors.Is(err, sql.ErrNoRows) {
		return ProjectRecycleBinEntry{}, missing("project_not_found", "项目不存在或无法访问")
	}
	if entry.DeletedAt != nil {
		at := entry.DeletedAt.UTC()
		entry.DeletedAt = &at
	}
	return entry, err
}

func (s *Store) ProjectLifecycle(ctx context.Context, actor Principal, projectID string) (ProjectRecycleBinEntry, error) {
	if actor.IsApplication() {
		return ProjectRecycleBinEntry{}, applicationOperationForbidden()
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return ProjectRecycleBinEntry{}, err
	}
	defer tx.Rollback()
	if err := requireTenantMember(ctx, tx, actor); err != nil {
		return ProjectRecycleBinEntry{}, err
	}
	entry, err := scanProjectLifecycle(tx.QueryRowContext(ctx, projectLifecycleQuery+` AND p.id = $3`,
		actor.TenantID, actor.MemberID, projectID))
	if err != nil {
		return ProjectRecycleBinEntry{}, err
	}
	return entry, tx.Commit()
}

func (s *Store) ProjectRecycleBin(ctx context.Context, actor Principal, input RecordPageQuery) (ProjectRecycleBinPage, error) {
	if actor.IsApplication() {
		return ProjectRecycleBinPage{}, applicationOperationForbidden()
	}
	limit, position, err := recycleBinPagination(input, actor, "project", "")
	if err != nil {
		return ProjectRecycleBinPage{}, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return ProjectRecycleBinPage{}, err
	}
	defer tx.Rollback()
	if err := requireTenantMember(ctx, tx, actor); err != nil {
		return ProjectRecycleBinPage{}, err
	}
	items, err := queryRows(ctx, tx, scanProjectLifecycle, projectLifecycleQuery+` AND p.deleted_at IS NOT NULL
		AND ($3::timestamptz IS NULL OR (p.deleted_at, p.id) < ($3, $4))
		ORDER BY p.deleted_at DESC, p.id DESC LIMIT $5`, actor.TenantID, actor.MemberID, position.DeletedAt, position.ID, limit+1)
	if err != nil {
		return ProjectRecycleBinPage{}, err
	}
	page := ProjectRecycleBinPage{Items: sliceOrEmpty(items)}
	if len(items) > limit {
		page.Items = items[:limit]
		last := page.Items[limit-1]
		page.NextCursor, err = recycleBinCursor(position.Scope, last.ID, *last.DeletedAt)
		if err != nil {
			return ProjectRecycleBinPage{}, err
		}
	}
	return page, tx.Commit()
}

func (s *Store) DeleteProject(ctx context.Context, actor Principal, projectID string, revision int64) (ProjectRecycleBinEntry, error) {
	return s.changeProjectLifecycle(ctx, actor, projectID, revision, true)
}

func (s *Store) RestoreProjectFromRecycleBin(ctx context.Context, actor Principal, projectID string, revision int64) (ProjectRecycleBinEntry, error) {
	return s.changeProjectLifecycle(ctx, actor, projectID, revision, false)
}

func (s *Store) changeProjectLifecycle(ctx context.Context, actor Principal, projectID string, revision int64, deleting bool) (ProjectRecycleBinEntry, error) {
	ctx = s.withSearchWriter(ctx)
	if actor.IsApplication() {
		return ProjectRecycleBinEntry{}, applicationOperationForbidden()
	}
	if revision < 1 || !configIdentifier.MatchString(projectID) {
		return ProjectRecycleBinEntry{}, invalid("invalid_project_revision", "请选择有效的项目和当前生命周期修订号")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return ProjectRecycleBinEntry{}, err
	}
	defer tx.Rollback()
	// Serialize against relationship creation, then use the lock order shared with project and space commands.
	if err := lockTenantDirectory(ctx, tx, actor.TenantID, true); err != nil {
		return ProjectRecycleBinEntry{}, err
	}
	if err := requireTenantMember(ctx, tx, actor); err != nil {
		return ProjectRecycleBinEntry{}, err
	}
	query := projectLifecycleQuery + ` AND p.id = $3 AND (p.deleted_at IS NULL) = $4`
	entry, err := scanProjectLifecycle(tx.QueryRowContext(ctx, query+` FOR UPDATE OF p`, actor.TenantID, actor.MemberID, projectID, deleting))
	if err != nil {
		return ProjectRecycleBinEntry{}, err
	}
	var spaceID string
	if err := tx.QueryRowContext(ctx, `SELECT id FROM spaces WHERE (tenant_id, id) = ($1, $2) FOR UPDATE`,
		actor.TenantID, entry.SpaceID).Scan(&spaceID); err != nil {
		return ProjectRecycleBinEntry{}, err
	}
	if err := requireTenantMember(ctx, tx, actor); err != nil {
		return ProjectRecycleBinEntry{}, err
	}
	// Re-evaluate permissions in a new snapshot after both the project and home space have been locked.
	entry, err = scanProjectLifecycle(tx.QueryRowContext(ctx, query, actor.TenantID, actor.MemberID, projectID, deleting))
	if err != nil {
		return ProjectRecycleBinEntry{}, err
	}
	if entry.Revision != revision {
		return ProjectRecycleBinEntry{}, staleProjectLifecycle()
	}
	if deleting {
		if err := checkProjectRecycleDependencies(ctx, tx, actor.TenantID, projectID); err != nil {
			return ProjectRecycleBinEntry{}, err
		}
	}

	var occurredAt time.Time
	err = tx.QueryRowContext(ctx, `UPDATE projects SET
		deleted_at = CASE WHEN $4 THEN statement_timestamp() END,
		deleted_by_member_id = CASE WHEN $4 THEN $5::text END,
		lifecycle_revision = lifecycle_revision + 1
		WHERE (tenant_id, id, lifecycle_revision) = ($1, $2, $3) AND (deleted_at IS NULL) = $4
		RETURNING lifecycle_revision, deleted_at, COALESCE(deleted_by_member_id, ''), statement_timestamp()`,
		actor.TenantID, projectID, revision, deleting, actor.MemberID).
		Scan(&entry.Revision, &entry.DeletedAt, &entry.DeletedByMemberID, &occurredAt)
	if errors.Is(err, sql.ErrNoRows) {
		return ProjectRecycleBinEntry{}, staleProjectLifecycle()
	}
	if err != nil {
		return ProjectRecycleBinEntry{}, err
	}
	occurredAt = occurredAt.UTC()
	action := "restored"
	title := entry.Name
	if deleting {
		entry.DeletedAt, action = &occurredAt, "deleted"
		title = ""
	}
	if err := writeCatalogSearchTitle(ctx, tx, actor.TenantID, projectID, "project", projectID, title); err != nil {
		return ProjectRecycleBinEntry{}, err
	}
	resource := eventResource{Type: "project_lifecycle", ID: projectID, Revision: entry.Revision}
	data := map[string]any{"projectId": projectID, "lifecycleRevision": entry.Revision}
	if err := appendEvent(ctx, tx, actor, projectID, "project."+action, resource, data); err != nil {
		return ProjectRecycleBinEntry{}, err
	}
	if err := s.appendSpaceEvent(ctx, tx, actor, spaceID, "space.project_"+action, resource, occurredAt, data, data); err != nil {
		return ProjectRecycleBinEntry{}, err
	}
	return entry, tx.Commit()
}

func staleProjectLifecycle() error {
	return conflict("stale_project_lifecycle_revision", "项目生命周期已更改，请刷新后重试")
}
