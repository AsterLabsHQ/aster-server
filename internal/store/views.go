package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

	"ones.local/backend/internal/authzsql"
)

type ViewInput struct {
	Name               string                       `json:"name"`
	Visibility         string                       `json:"visibility"`
	CriteriaAudience   string                       `json:"criteriaAudience,omitempty"`
	Scope              string                       `json:"scope,omitempty"`
	TypeID             string                       `json:"typeId,omitempty"`
	Mode               string                       `json:"mode"`
	Search             string                       `json:"search,omitempty"`
	StatusID           string                       `json:"statusId,omitempty"`
	Descending         bool                         `json:"descending"`
	Columns            *[]string                    `json:"columns,omitempty"`
	AssigneeID         string                       `json:"assigneeId,omitempty"`
	BusinessLineFilter *BusinessLineFilter          `json:"businessLineFilter,omitempty"`
	Filter             *RecordQueryFilter           `json:"filter,omitempty"`
	FormulaSort        *RecordFormulaSort           `json:"formulaSort,omitempty"`
	GroupFieldID       string                       `json:"groupFieldId,omitempty"`
	Tree               *ProjectTreeViewSettings     `json:"tree,omitempty"`
	Schedule           *ProjectViewScheduleSettings `json:"schedule,omitempty"`
	Revision           int64                        `json:"revision,omitempty"`
	RecordIDs          *[]string                    `json:"recordIds,omitempty"`
	Access             *ViewAccessSettings          `json:"access,omitempty"`
}

type SavedView struct {
	ViewInput
	ID                 string `json:"id"`
	AccessMode         string `json:"accessMode,omitempty"`
	CanEdit            bool   `json:"canEdit"`
	CanQuery           bool   `json:"canQuery"`
	CanDelete          bool   `json:"canDelete"`
	CanManageAccess    bool   `json:"canManageAccess"`
	Stale              bool   `json:"stale,omitempty"`
	memberGrantRole    string
	memberGrantDirect  bool
	activeGeneration   int64
	treeBinding        string
	treeRevisionState  string
	SettingsRevision   ProjectViewSettingsRevision   `json:"-"`
	MembershipRevision ProjectViewMembershipRevision `json:"-"`
	LifecycleRevision  ProjectViewLifecycleRevision  `json:"-"`
	CanAddFixedMembers bool                          `json:"-"`
}

func (s *Store) Views(ctx context.Context, actor Principal, projectID string) ([]SavedView, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	role, err := projectViewRole(ctx, tx, actor, projectID, "project_view.read", false)
	if err != nil {
		return nil, err
	}
	views, err := queryRows(ctx, tx, scanAccessibleView, `SELECT `+accessibleViewColumns+` FROM project_views`+projectViewGrantJoinSQL("$3")+`
		WHERE project_views.tenant_id = $1 AND project_views.project_id = $2 AND `+savedViewAccessibleSQL("$3", "$4")+`
		AND `+savedViewTypeVisibleSQL("$3", "$4")+` ORDER BY project_views.visibility, project_views.settings->>'name', project_views.id`,
		actor.TenantID, projectID, actor.MemberID, role == "admin")
	if err != nil {
		return nil, err
	}
	if len(views) > 0 {
		catalog, err := readViewCatalog(ctx, tx, actor.TenantID, projectID, views)
		if err != nil {
			return nil, err
		}
		projection := newProjectViewSettingsProjection(newRecordAccess(tx, actor, projectID), catalog, role)
		for i := range views {
			if err := projection.metadata(ctx, &views[i]); err != nil {
				return nil, err
			}
		}
	}
	return views, tx.Commit()
}

func (s *Store) CreateView(ctx context.Context, actor Principal, projectID string, input ViewInput) (SavedView, error) {
	if actor.IsApplication() {
		return SavedView{}, applicationOperationForbidden()
	}
	if input.Revision != 0 {
		return SavedView{}, invalid("invalid_view_revision", "新建视图时省略版本号")
	}
	if err := normalizeView(&input); err != nil {
		return SavedView{}, err
	}
	seed, err := fixedViewSeed(input)
	if err != nil {
		return SavedView{}, err
	}
	access, err := initialViewAccess(input)
	if err != nil {
		return SavedView{}, err
	}
	input.RecordIDs, input.Access = nil, nil
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return SavedView{}, err
	}
	defer tx.Rollback()
	if err := lockTenantDirectory(ctx, tx, actor.TenantID, false); err != nil {
		return SavedView{}, err
	}
	role, err := projectViewRole(ctx, tx, actor, projectID, "project_view.create", true)
	if err != nil {
		return SavedView{}, err
	}
	if err := allowViewWrite(input.Visibility, role); err != nil {
		return SavedView{}, err
	}
	if err := requireViewTypeWriteAccess(ctx, tx, actor, projectID, input.TypeID, role); err != nil {
		return SavedView{}, err
	}
	view := SavedView{ViewInput: input, ID: uuid.NewString(), AccessMode: access.Mode, activeGeneration: 1}
	catalog, err := readViewCatalog(ctx, tx, actor.TenantID, projectID, []SavedView{view})
	if err != nil {
		return SavedView{}, err
	}
	viewAccess := newRecordAccess(tx, actor, projectID)
	viewAccess.writing = true
	projection := newProjectViewSettingsProjection(viewAccess, catalog, role)
	if err := projection.validateTreeSelection(ctx, view.ViewInput); err != nil {
		return SavedView{}, err
	}
	if err := projection.validateSubmittedFields(ctx, view.ViewInput); err != nil {
		return SavedView{}, err
	}
	if err := catalog.validate(view.ViewInput); err != nil {
		return SavedView{}, err
	}
	view.treeBinding, err = bindProjectTreeView(catalog.definition, view.ViewInput)
	if err != nil {
		return SavedView{}, err
	}
	if err := projection.validateSubmittedScheduleColumns(ctx, input, input.Schedule, view.treeBinding); err != nil {
		return SavedView{}, err
	}
	if len(seed) != 0 {
		if err := checkFixedViewRecords(ctx, tx, actor, projectID, input.TypeID, role, seed, true); err != nil {
			return SavedView{}, err
		}
	}
	if err := validateViewAccessMembers(ctx, tx, actor.TenantID, projectID, access.Grants); err != nil {
		return SavedView{}, err
	}
	if err := validateViewAccessGroups(ctx, tx, actor.TenantID, projectID, nil, access.GroupGrants); err != nil {
		return SavedView{}, err
	}
	data, err := marshalProjectViewSettings(input, view.treeBinding)
	if err != nil {
		return SavedView{}, err
	}
	view.Revision = 1
	if _, err := tx.ExecContext(ctx, `INSERT INTO project_views (tenant_id, project_id, id, created_by_member_id, visibility, revision, settings, access_mode)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		actor.TenantID, projectID, view.ID, actor.MemberID, view.Visibility, view.Revision, string(data), access.Mode); err != nil {
		return SavedView{}, err
	}
	if err := writeCatalogSearchTitle(ctx, tx, actor.TenantID, projectID, "view", view.ID, view.Name); err != nil {
		return SavedView{}, err
	}
	if err := insertViewAccessGrants(ctx, tx, actor.TenantID, projectID, view.ID, access.Grants); err != nil {
		return SavedView{}, err
	}
	if err := insertViewAccessGroupGrants(ctx, tx, actor.TenantID, projectID, view.ID, access.GroupGrants); err != nil {
		return SavedView{}, err
	}
	if len(seed) != 0 {
		if _, err := addFixedViewRecords(ctx, tx, actor.TenantID, projectID, view.ID, seed); err != nil {
			return SavedView{}, err
		}
	}
	if err := appendSharedViewEvent(ctx, tx, actor, projectID, view, "project.view_created"); err != nil {
		return SavedView{}, err
	}
	if err := projection.commandMetadata(ctx, &view); err != nil {
		return SavedView{}, err
	}
	return view, tx.Commit()
}

func (s *Store) UpdateView(ctx context.Context, actor Principal, projectID, viewID string, edit ProjectViewEditInput) (SavedView, error) {
	if !ValidProjectViewSettingsRevision(edit.Revision) {
		return SavedView{}, invalid("invalid_view_revision", "请提供当前可编辑视图设置的版本")
	}
	input := edit.ViewInput
	input.Revision = 0
	if input.RecordIDs != nil {
		return SavedView{}, invalidFixedViewMembership()
	}
	if input.Access != nil {
		return SavedView{}, invalidViewAccess("请通过视图权限接口修改授权")
	}
	scopeSpecified := input.Scope != ""
	requestedAudience := input.CriteriaAudience
	if err := normalizeView(&input); err != nil {
		return SavedView{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return SavedView{}, err
	}
	defer tx.Rollback()
	if err := lockTenantDirectory(ctx, tx, actor.TenantID, false); err != nil {
		return SavedView{}, err
	}
	role, err := projectViewRole(ctx, tx, actor, projectID, "project_view.edit", true)
	if err != nil {
		return SavedView{}, err
	}
	item, err := findView(ctx, tx, actor, projectID, viewID, role == "admin")
	if errors.Is(err, sql.ErrNoRows) {
		return SavedView{}, missing("view_not_found", "视图不存在或无法访问")
	}
	if err != nil {
		return SavedView{}, err
	}
	if err := allowViewEdit(ctx, tx, actor, projectID, item, role); err != nil {
		return SavedView{}, err
	}
	if err := requireViewTypeWriteAccess(ctx, tx, actor, projectID, item.TypeID, role); err != nil {
		return SavedView{}, err
	}
	if item.Visibility != input.Visibility {
		return SavedView{}, invalid("immutable_view_visibility", "可见范围不可修改，可另存为新视图")
	}
	if scopeSpecified && item.Scope != input.Scope {
		return SavedView{}, conflict("immutable_view_scope", "不能修改已保存视图的范围方式，请另存为新视图")
	}
	input.Scope = item.Scope
	if input.Scope == viewScopeFixed && item.TypeID != input.TypeID {
		return SavedView{}, conflict("immutable_fixed_view_type", "不能修改固定范围视图的工作项类型")
	}
	if requestedAudience == "" {
		input.CriteriaAudience = item.CriteriaAudience
	}
	audienceChanged := item.CriteriaAudience != input.CriteriaAudience
	if audienceChanged && (role != "admin" || !edit.ReplaceCriteria) {
		return SavedView{}, projectViewCriteriaForbidden()
	}
	fullCriteria := role == "admin" || (item.Visibility == "private" && edit.ReplaceCriteria)
	if edit.ReplaceCriteria && !fullCriteria {
		return SavedView{}, projectViewCriteriaForbidden()
	}
	if !fullCriteria && (item.TypeID != input.TypeID || item.Mode != input.Mode) {
		return SavedView{}, projectViewCriteriaForbidden()
	}
	if item.TypeID != input.TypeID {
		if err := requireViewTypeWriteAccess(ctx, tx, actor, projectID, input.TypeID, role); err != nil {
			return SavedView{}, err
		}
	}
	candidate := item
	candidate.ViewInput = input
	catalog, err := readViewCatalog(ctx, tx, actor.TenantID, projectID, []SavedView{item, candidate})
	if err != nil {
		return SavedView{}, err
	}
	viewAccess := newRecordAccess(tx, actor, projectID)
	viewAccess.writing = true
	projection := newProjectViewSettingsProjection(viewAccess, catalog, role)
	visible := item
	if err := projection.metadata(ctx, &visible); err != nil {
		return SavedView{}, err
	}
	if visible.SettingsRevision != edit.Revision {
		return SavedView{}, conflict("stale_view_revision", "视图已更改，请刷新后重试")
	}
	if item.TypeID != input.TypeID {
		scope := configScope{tx: tx, tenant: actor.TenantID, project: projectID}
		if err := scope.requireViewUnbound(ctx, viewID); err != nil {
			return SavedView{}, err
		}
	}
	if edit.ReplaceCriteria {
		if err := projection.validateTreeSelection(ctx, input); err != nil {
			return SavedView{}, err
		}
	}
	if err := projection.validateSubmittedFields(ctx, input); err != nil {
		return SavedView{}, err
	}
	if item.CriteriaAudience == projectViewCriteriaAdmins && !edit.ReplaceCriteria {
		// An unrelated edit retains this audience's query. An administrator
		// explicitly confirms a replacement, including clearing a criterion.
		input.Search, input.StatusID, input.AssigneeID = item.Search, item.StatusID, item.AssigneeID
		input.BusinessLineFilter, input.Descending = item.BusinessLineFilter, item.Descending
		if fullCriteria {
			input.Filter, input.FormulaSort, input.GroupFieldID = item.Filter, item.FormulaSort, item.GroupFieldID
		}
	}
	candidate.treeBinding, err = projection.prepareTreeViewUpdate(ctx, item, visible, &input, edit.ReplaceCriteria)
	if err != nil {
		return SavedView{}, err
	}
	submittedSchedule := input.Schedule
	if err := projection.validateSubmittedScheduleColumns(ctx, input, submittedSchedule, candidate.treeBinding); err != nil {
		return SavedView{}, err
	}
	if err := projection.prepareScheduleUpdate(ctx, item, visible, &input, edit.ReplaceCriteria); err != nil {
		return SavedView{}, err
	}
	validation := input
	if !fullCriteria {
		fields, err := projection.readableFields(ctx, item.TypeID)
		if err != nil {
			return SavedView{}, err
		}
		input, err = mergeScopedProjectViewSettings(item.ViewInput, visible.ViewInput, input, fields)
		if err != nil {
			return SavedView{}, err
		}
		// Existing fields can become stale after a configuration release.
		// Unrelated changes must not be rejected based on retained private settings.
		validation.Filter, validation.FormulaSort, validation.GroupFieldID = nil, nil, ""
		validation.Schedule = submittedSchedule
		if validation.Tree != nil {
			settings := *validation.Tree
			settings.Levels = nil
			validation.Tree = &settings
		}
	}
	validationView := candidate
	validationView.ViewInput = validation
	if err := catalog.validateSaved(validationView); err != nil && (edit.ReplaceCriteria || !isStaleProjectTreeView(err)) {
		return SavedView{}, err
	}

	input.Revision = item.Revision
	if item.treeBinding == candidate.treeBinding && reflect.DeepEqual(item.ViewInput, input) {
		if err := projectViewMembershipMetadata(ctx, projection.access, &visible); err != nil {
			return SavedView{}, err
		}
		return visible, tx.Commit()
	}
	candidate.ViewInput = input
	input.Revision = 0
	data, err := marshalProjectViewSettings(input, candidate.treeBinding)
	if err != nil {
		return SavedView{}, err
	}
	candidate.Revision++
	if _, err := tx.ExecContext(ctx, `UPDATE project_views SET settings = $4, revision = $5
		WHERE tenant_id = $1 AND project_id = $2 AND id = $3`,
		actor.TenantID, projectID, viewID, string(data), candidate.Revision); err != nil {
		return SavedView{}, err
	}
	if item.Name != candidate.Name {
		if err := writeCatalogSearchTitle(ctx, tx, actor.TenantID, projectID, "view", viewID, candidate.Name); err != nil {
			return SavedView{}, err
		}
	}
	if err := appendSharedViewEvent(ctx, tx, actor, projectID, candidate, "project.view_updated"); err != nil {
		return SavedView{}, err
	}
	if err := projection.commandMetadata(ctx, &candidate); err != nil {
		return SavedView{}, err
	}
	return candidate, tx.Commit()
}

func (s *Store) DeleteView(ctx context.Context, actor Principal, projectID, viewID string, revision ProjectViewLifecycleRevision) error {
	if !ValidProjectViewLifecycleRevision(revision) {
		return invalid("invalid_view_revision", "请提供视图版本号")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	role, err := projectViewRole(ctx, tx, actor, projectID, "project_view.delete", true)
	if err != nil {
		return err
	}
	item, err := findView(ctx, tx, actor, projectID, viewID, role == "admin")
	if errors.Is(err, sql.ErrNoRows) {
		return tx.Commit()
	}
	if err != nil {
		return err
	}
	if err := allowViewWrite(item.Visibility, role); err != nil {
		return err
	}
	if err := requireViewTypeWriteAccess(ctx, tx, actor, projectID, item.TypeID, role); err != nil {
		return err
	}
	if projectViewLifecycleRevision(actor, projectID, item.ID, false, item.Revision) != revision {
		return conflict("stale_view_revision", "视图已更改，请刷新后重试")
	}
	scope := configScope{tx: tx, tenant: actor.TenantID, project: projectID}
	if err := scope.requireViewUnbound(ctx, viewID); err != nil {
		return err
	}
	if err := markProjectViewDeleted(ctx, tx, actor, projectID, item); err != nil {
		return err
	}
	return tx.Commit()
}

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
		targets = append(targets, &item.memberGrantRole, &item.memberGrantDirect, &item.activeGeneration)
	}
	if err := row.Scan(targets...); err != nil {
		return SavedView{}, err
	}
	var settings storedProjectViewSettings
	if err := json.Unmarshal(data, &settings); err != nil {
		return SavedView{}, err
	}
	item.ViewInput, item.treeBinding = settings.ViewInput, settings.TreeBinding
	item.RecordIDs, item.Access = nil, nil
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
	item.Revision = revision
	return item, nil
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

func allowViewWrite(visibility, role string) error {
	if visibility == "shared" && role != "admin" {
		return &Error{Code: "project_admin_required", Message: "需要项目管理员权限管理共享视图", Status: 403}
	}
	return nil
}

func appendSharedViewEvent(ctx context.Context, tx *sql.Tx, actor Principal, projectID string, view SavedView, eventType string) error {
	if view.Visibility == "private" {
		return nil
	}
	return appendEvent(ctx, tx, actor, projectID, eventType,
		eventResource{Type: "project_view", ID: view.ID, Revision: view.Revision},
		map[string]string{"viewId": view.ID})
}
