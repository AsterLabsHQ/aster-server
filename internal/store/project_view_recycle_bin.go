package store

import (
	"context"
	"database/sql"
	"errors"
)

const projectViewRecycleBinColumns = `project_views.id,project_views.settings->>'name',project_views.visibility,
	project_views.revision,project_views.deleted_at,COALESCE(project_views.deleted_by_member_id,'')`

const projectViewRecycleBinAccessible = `project_views.deleted_at IS NOT NULL
	AND ((project_views.visibility='private' AND project_views.created_by_member_id=$3)
		OR (project_views.visibility='shared' AND $4::boolean))`

func (s *Store) ViewRecycleBin(ctx context.Context, actor Principal, projectID string, input RecordPageQuery) (ViewRecycleBinPage, error) {
	if actor.IsApplication() {
		return ViewRecycleBinPage{}, applicationOperationForbidden()
	}
	limit, position, err := recycleBinPagination(input, actor, "project_view", projectID)
	if err != nil {
		return ViewRecycleBinPage{}, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return ViewRecycleBinPage{}, err
	}
	defer tx.Rollback()
	role, err := projectViewRole(ctx, tx, actor, projectID, "project_view.read_deleted", false)
	if err != nil {
		return ViewRecycleBinPage{}, err
	}
	items, err := queryRows(ctx, tx, scanViewRecycleBinEntry, `SELECT `+projectViewRecycleBinColumns+` FROM project_views
		WHERE (tenant_id,project_id)=($1,$2) AND `+projectViewRecycleBinAccessible+` AND `+savedViewTypeVisibleSQL("$3", "$4")+`
		AND ($5::timestamptz IS NULL OR (deleted_at,id)<($5,$6)) ORDER BY deleted_at DESC,id DESC LIMIT $7`,
		actor.TenantID, projectID, actor.MemberID, role == "admin", position.DeletedAt, position.ID, limit+1)
	if err != nil {
		return ViewRecycleBinPage{}, err
	}
	for i := range items {
		item := &items[i]
		item.Revision = projectViewLifecycleRevision(actor, projectID, item.ID, true, item.rowRevision)
	}
	page, err := paginateViewRecycleBin(items, limit, position.Scope)
	if err != nil {
		return ViewRecycleBinPage{}, err
	}
	return page, tx.Commit()
}

func (s *Store) RestoreViewFromRecycleBin(ctx context.Context, actor Principal, projectID, viewID string, revision ProjectViewLifecycleRevision) (ViewRecycleBinEntry, error) {
	ctx = s.withSearchWriter(ctx)
	if actor.IsApplication() {
		return ViewRecycleBinEntry{}, applicationOperationForbidden()
	}
	if !ValidProjectViewLifecycleRevision(revision) || !configIdentifier.MatchString(viewID) {
		return ViewRecycleBinEntry{}, invalid("invalid_view_revision", "请选择有效的视图和当前修订号")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ViewRecycleBinEntry{}, err
	}
	defer tx.Rollback()
	role, err := projectViewRole(ctx, tx, actor, projectID, "project_view.restore", true)
	if err != nil {
		return ViewRecycleBinEntry{}, err
	}
	entry, err := scanViewRecycleBinEntry(tx.QueryRowContext(ctx, `SELECT `+projectViewRecycleBinColumns+` FROM project_views
		WHERE (tenant_id,project_id,id)=($1,$2,$5) AND `+projectViewRecycleBinAccessible+` AND `+savedViewTypeVisibleSQL("$3", "$4"),
		actor.TenantID, projectID, actor.MemberID, role == "admin", viewID))
	if errors.Is(err, sql.ErrNoRows) {
		return ViewRecycleBinEntry{}, missing("view_not_found", "回收站中的视图不存在或无法访问")
	}
	if err != nil {
		return ViewRecycleBinEntry{}, err
	}
	if role != "admin" {
		var typeID string
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(settings->>'typeId','') FROM project_views
			WHERE (tenant_id,project_id,id)=($1,$2,$3)`, actor.TenantID, projectID, viewID).Scan(&typeID); err != nil {
			return ViewRecycleBinEntry{}, err
		}
		if err := requireViewTypeWriteAccess(ctx, tx, actor, projectID, typeID, role); err != nil {
			var denied *Error
			if errors.As(err, &denied) && denied.Code == "unknown_view_type" {
				return ViewRecycleBinEntry{}, missing("view_not_found", "回收站中的视图不存在或无法访问")
			}
			return ViewRecycleBinEntry{}, err
		}
	}
	if projectViewLifecycleRevision(actor, projectID, entry.ID, true, entry.rowRevision) != revision {
		return ViewRecycleBinEntry{}, conflict("stale_view_revision", "视图已更改，请刷新后重试")
	}
	if entry.Visibility == "shared" {
		view, err := scanView(tx.QueryRowContext(ctx, `SELECT id,revision,settings FROM project_views
			WHERE (tenant_id,project_id,id)=($1,$2,$3) AND deleted_at IS NOT NULL`, actor.TenantID, projectID, viewID))
		if err != nil {
			return ViewRecycleBinEntry{}, err
		}
		catalog, err := readViewCatalog(ctx, tx, actor.TenantID, projectID, []SavedView{view})
		if err != nil {
			return ViewRecycleBinEntry{}, err
		}
		if err := catalog.validateCriteriaAudience(view.ViewInput); err != nil {
			return ViewRecycleBinEntry{}, err
		}
		if view.Mode == projectViewModeTree {
			if tree, err := resolveProjectTreeView(catalog.definition, view); err == nil {
				if err := catalog.validateTreeCriteriaAudience(tree, view.ViewInput); err != nil {
					return ViewRecycleBinEntry{}, err
				}
			}
		}
	}
	err = tx.QueryRowContext(ctx, `UPDATE project_views SET deleted_at=NULL,deleted_by_member_id=NULL,revision=revision+1,active_generation=active_generation+1
		WHERE (tenant_id,project_id,id,revision)=($1,$2,$3,$4) AND deleted_at IS NOT NULL RETURNING revision`,
		actor.TenantID, projectID, viewID, entry.rowRevision).Scan(&entry.rowRevision)
	if errors.Is(err, sql.ErrNoRows) {
		return ViewRecycleBinEntry{}, conflict("stale_view_revision", "视图已更改，请刷新后重试")
	}
	if err != nil {
		return ViewRecycleBinEntry{}, err
	}
	if err := writeCatalogSearchTitle(ctx, tx, actor.TenantID, projectID, "view", entry.ID, entry.Name); err != nil {
		return ViewRecycleBinEntry{}, err
	}
	entry.Revision = projectViewLifecycleRevision(actor, projectID, entry.ID, false, entry.rowRevision)
	view := SavedView{ID: entry.ID, ViewInput: ViewInput{Visibility: entry.Visibility, Revision: entry.rowRevision}}
	if err := appendSharedViewEvent(ctx, tx, actor, projectID, view, "project.view_restored"); err != nil {
		return ViewRecycleBinEntry{}, err
	}
	return entry, tx.Commit()
}

func markProjectViewDeleted(ctx context.Context, tx *sql.Tx, actor Principal, projectID string, view SavedView) error {
	err := tx.QueryRowContext(ctx, `UPDATE project_views SET deleted_at=clock_timestamp(),deleted_by_member_id=$5,revision=revision+1
		WHERE (tenant_id,project_id,id,revision)=($1,$2,$3,$4) AND deleted_at IS NULL RETURNING revision`,
		actor.TenantID, projectID, view.ID, view.Revision, actor.MemberID).Scan(&view.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return conflict("stale_view_revision", "视图已更改，请刷新后重试")
	}
	if err != nil {
		return err
	}
	if err := writeCatalogSearchTitle(ctx, tx, actor.TenantID, projectID, "view", view.ID, ""); err != nil {
		return err
	}
	return appendSharedViewEvent(ctx, tx, actor, projectID, view, "project.view_deleted")
}
