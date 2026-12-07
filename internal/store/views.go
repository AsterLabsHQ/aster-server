package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"ones.local/backend/internal/authzsql"
	"ones.local/backend/internal/viewskit"
)

type (
	ViewInput = viewskit.ViewInput
	SavedView = viewskit.SavedView
)

func projectViewRole(ctx context.Context, tx *sql.Tx, actor Principal, projectID, permissionID string, lock bool) (string, error) {
	scope, err := recordAuthorizationContext(tx, actor, projectID, permissionID)
	if err != nil {
		return "", err
	}
	_, _, role, err := projectRoleAccess(ctx, scope.Transaction(), actor, scope.ProjectID(), lock)
	return role, err
}

func findView(ctx context.Context, tx *sql.Tx, actor Principal, projectID, viewID string, admin bool) (SavedView, error) {
	return scanAccessibleView(tx.QueryRowContext(ctx, `SELECT `+accessibleViewColumns+` FROM project_views`+projectViewGrantJoinSQL("$4")+`
		WHERE (project_views.tenant_id,project_views.project_id,project_views.id) = ($1,$2,$3)
		AND `+savedViewAccessibleSQL("$4", "$5")+` AND `+savedViewTypeVisibleSQL("$4", "$5"), actor.TenantID, projectID, viewID, actor.MemberID, admin))
}

func savedViewTypeVisibleSQL(memberExpression, adminExpression string) string {
	grant := authzsql.ActivePermissionGroup(authzsql.Ref("kind.tenant_id"), authzsql.Ref("kind.project_id"), authzsql.Ref(memberExpression), authzsql.GroupIDsColumn(authzsql.Table("kind")))
	// An administrator can repair a stale view. Other readers of a typed
	// view must still have access to its type, including disabled types.
	return fmt.Sprintf(`(%s::boolean OR NULLIF(project_views.settings->>'typeId', '') IS NULL OR EXISTS (
		SELECT 1 FROM entity_types kind WHERE (kind.tenant_id, kind.project_id, kind.id) =
			(project_views.tenant_id, project_views.project_id, project_views.settings->>'typeId')
		AND (cardinality(kind.read_group_ids) = 0 OR %s)))`, adminExpression, grant)
}

func requireViewTypeWriteAccess(ctx context.Context, tx *sql.Tx, actor Principal, projectID, typeID, role string) error {
	if role == "admin" || typeID == "" {
		return nil
	}
	var raw []byte
	err := tx.QueryRowContext(ctx, `SELECT to_jsonb(read_group_ids) FROM entity_types
		WHERE (tenant_id,project_id,id)=($1,$2,$3)`, actor.TenantID, projectID, typeID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		// Reference validation still rejects unknown types on create and update.
		return nil
	}
	if err != nil {
		return err
	}
	var groups []string
	if err := json.Unmarshal(raw, &groups); err != nil {
		return err
	}
	if len(groups) == 0 {
		return nil
	}
	allowed, err := matchesPermissionGroup(ctx, tx, actor, permissionGroupScope{projectID: projectID}, groups, true)
	if err == nil && !allowed {
		return invalid("unknown_view_type", "请选择当前项目的工作项类型")
	}
	return err
}

func scanView(row scanner) (SavedView, error) {
	return scanProjectView(row, false, false)
}

func scanAccessibleView(row scanner) (SavedView, error) {
	return scanProjectView(row, true, true)
}

func scanProjectView(row scanner, withMode, withGrant bool) (SavedView, error) {
	var item SavedView
	var revision int64
	var data []byte
	targets := []any{&item.ID, &revision, &data}
	if withMode {
		targets = append(targets, &item.AccessMode)
	}
	if withGrant {
		targets = append(targets, &item.MemberGrantRole, &item.MemberGrantDirect, &item.ActiveGeneration)
	}
	if err := row.Scan(targets...); err != nil {
		return SavedView{}, err
	}
	var settings storedProjectViewSettings
	if err := json.Unmarshal(data, &settings); err != nil {
		return SavedView{}, err
	}
	item.ViewInput, item.TreeBinding = settings.ViewInput, settings.TreeBinding
	item.RecordIDs, item.Access = nil, nil
	normalizeStoredProjectView(&item)
	item.Revision = revision
	return item, nil
}

func normalizeStoredProjectView(item *SavedView) {
	// JSONB rewrites numbers to decimal notation. Reapply the filter's
	// canonical JSON so equivalent edits preserve the saved view revision.
	if filter, err := normalizeRecordQueryFilter(item.Filter); err == nil {
		item.Filter = filter
	}
	if tree, err := normalizeProjectTreeViewSettings(item.Tree, item.FormulaSort); err == nil {
		item.Tree = tree
	}
	if schedule, err := normalizeProjectViewScheduleSettings(item.Schedule, item.Mode); err == nil {
		item.Schedule = schedule
	}
}

func normalizeView(input *ViewInput) error {
	input.Name, input.Search = strings.TrimSpace(input.Name), strings.TrimSpace(input.Search)
	if !configText(input.Name, 120) {
		return invalid("invalid_view_name", "视图名称须为 1 至 120 字")
	}
	if strings.ContainsRune(input.Search, 0) || utf8.RuneCountInString(input.Search) > 200 {
		return invalid("invalid_view_search", "搜索词最多 200 字")
	}
	if input.Visibility != "private" && input.Visibility != "shared" {
		return invalid("invalid_view_visibility", "请选择个人视图或共享视图")
	}
	if input.Mode != "list" && input.Mode != "board" && input.Mode != "metrics" && input.Mode != projectViewModeTree {
		return invalid("invalid_view_mode", "请选择列表、看板、树形或度量模式")
	}
	for _, id := range []string{input.TypeID, input.StatusID, input.AssigneeID, input.GroupFieldID} {
		if id != "" && !configIdentifier.MatchString(id) {
			return invalid("invalid_view_filter", "视图筛选标识无效")
		}
	}
	if err := normalizeProjectViewCriteriaAudience(input); err != nil {
		return err
	}
	if err := normalizeViewScope(input); err != nil {
		return err
	}
	if input.GroupFieldID != "" && ((input.Mode != "board" && input.Mode != projectViewModeTree) || input.TypeID == "") {
		return invalid("invalid_view_grouping", "看板和树形视图须先选择工作项类型才能分组")
	}
	var err error
	input.Columns, err = normalizeProjectViewColumns(input.Columns)
	if err != nil {
		return err
	}
	if input.Mode != projectViewModeTree && input.Tree != nil || input.Mode == projectViewModeTree && input.Scope == viewScopeFixed {
		return invalid("invalid_tree_view_settings", "树形设置只能用于条件范围的树形视图")
	}
	input.Tree, err = normalizeProjectTreeViewSettings(input.Tree, input.FormulaSort)
	if err != nil {
		return err
	}
	input.Schedule, err = normalizeProjectViewScheduleSettings(input.Schedule, input.Mode)
	if err != nil {
		return err
	}
	input.BusinessLineFilter, err = normalizeBusinessLineFilter(input.BusinessLineFilter)
	if err != nil {
		return err
	}
	return normalizeViewFieldCriteria(input)
}

func normalizeProjectViewColumns(input *[]string) (*[]string, error) {
	if input == nil {
		return nil, nil
	}
	if !validDefinitionIDs(*input, 84) {
		return nil, invalid("invalid_view_columns", "显示列最多 84 项，标识须有效且不重复")
	}
	columns := sliceOrEmpty(*input)
	return &columns, nil
}

func normalizeViewFieldCriteria(input *ViewInput) error {
	if input.TypeID == "" {
		if input.Filter != nil {
			return invalid("record_filter_requires_type", "按字段筛选时请为视图选择一个工作项类型")
		}
		if input.FormulaSort != nil {
			return invalid("record_formula_sort_requires_type", "按公式排序时请为视图选择一个工作项类型")
		}
	}
	filter, err := normalizeRecordQueryFilter(input.Filter)
	if err != nil {
		return err
	}
	input.Filter = filter
	return normalizeRecordFormulaSort(input.FormulaSort)
}

func appendSharedViewEvent(ctx context.Context, tx *sql.Tx, actor Principal, projectID string, view SavedView, eventType string) error {
	if view.Visibility == "private" {
		return nil
	}
	return appendEvent(ctx, tx, actor, projectID, eventType,
		eventResource{Type: "project_view", ID: view.ID, Revision: view.Revision},
		map[string]string{"viewId": view.ID})
}
