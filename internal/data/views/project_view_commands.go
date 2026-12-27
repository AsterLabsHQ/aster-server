package views

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	formulaexpr "github.com/AsterLabsHQ/aster-server/internal/biz/formula"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzread"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	viewstx "github.com/AsterLabsHQ/aster-server/internal/data/tx/views"
)

type projectViewAccess struct {
	tx          *sql.Tx
	actor       Actor
	projectID   string
	admin       bool
	tenantAdmin func(context.Context, *sql.Tx, authz.Subject, bool) error
}

func (a projectViewAccess) memberID() string {
	if a.actor.Subject.Kind() == authz.Member {
		return a.actor.MemberID()
	}
	return ""
}

func projectViewTenantAdmin(ctx context.Context, tx *sql.Tx, actor Actor, lock bool, denied error, check func(context.Context, *sql.Tx, authz.Subject, bool) error) error {
	if actor.IsApplication() {
		return forbidden("application_operation_forbidden", "应用身份不能执行此操作")
	}
	err := check(ctx, tx, actor.Subject, lock)
	if problem, ok := errs.As(err); ok && problem.Code == errs.CodeTenantAdminRequired {
		return denied
	}
	return err
}

func (a projectViewAccess) lockRecordVisibilityGroups(ctx context.Context, groups []string) error {
	if len(groups) == 0 || a.actor.IsApplication() {
		return nil
	}
	rows, err := a.tx.QueryContext(ctx, `SELECT g.id FROM tenant_permission_groups g WHERE g.tenant_id=$1 AND g.id=ANY($2::text[])
AND (g.space_id IS NULL OR g.space_id=(SELECT p.space_id FROM projects p WHERE (p.tenant_id,p.id)=($1,$3)))
ORDER BY g.id FOR SHARE OF g`, a.actor.TenantID(), groups, a.projectID)
	if err != nil {
		return err
	}
	_, err = platformdb.ScanRows(rows, scanProjectViewGroupID)
	return err
}

func scanProjectViewGroupID(row platformdb.RowScanner) (string, error) {
	var id string
	err := row.Scan(&id)
	return id, err
}

func ProjectViewCommands(readCatalog func(context.Context, *sql.Tx, viewsmodel.Actor, string, string, []SavedView) (configengine.ViewCatalog, error), requireTenantAdmin func(context.Context, *sql.Tx, authz.Subject, bool) error) viewstx.ProjectViewCollaborators {
	return viewstx.ProjectViewCollaborators{
		NormalizeView:       configengine.NormalizeView,
		NormalizeStoredView: configengine.NormalizeStoredProjectView,
		PrepareCreate: func(ctx context.Context, tx *sql.Tx, actor viewsmodel.Actor, projectID, role string, input ViewInput, view *SavedView) (string, error) {

			catalog, err := readCatalog(ctx, tx, actor, projectID, role, []SavedView{*view})
			if err != nil {
				return "", err
			}
			viewAccess := projectViewAccess{tx: tx, actor: actor, projectID: projectID, tenantAdmin: requireTenantAdmin}

			projection := newProjectViewSettingsProjection(viewAccess, catalog, role)
			if err := projection.validateTreeSelection(ctx, view.ViewInput); err != nil {
				return "", err
			}
			if err := projection.validateSubmittedFields(ctx, view.ViewInput); err != nil {
				return "", err
			}
			if err := catalog.Validate(view.ViewInput); err != nil {
				return "", err
			}
			view.TreeBinding, err = configengine.BindProjectTreeView(catalog.Definition, view.ViewInput)
			if err != nil {
				return "", err
			}
			if err := projection.validateSubmittedScheduleColumns(ctx, input, input.Schedule, view.TreeBinding); err != nil {
				return "", err
			}
			data, err := configengine.MarshalProjectViewSettings(input, view.TreeBinding)
			if err != nil {
				return "", err
			}
			return string(data), nil
		},
		PrepareUpdate: func(ctx context.Context, tx *sql.Tx, actor viewsmodel.Actor, projectID, role string, item SavedView, edit ProjectViewEditInput) (viewsmodel.ProjectViewUpdatePlan, error) {

			input := edit.ViewInput
			fullCriteria := role == "admin" || (item.Visibility == "private" && edit.ReplaceCriteria)
			candidate := item
			candidate.ViewInput = input
			catalog, err := readCatalog(ctx, tx, actor, projectID, role, []SavedView{item, candidate})
			if err != nil {
				return viewsmodel.ProjectViewUpdatePlan{}, err
			}
			viewAccess := projectViewAccess{tx: tx, actor: actor, projectID: projectID, tenantAdmin: requireTenantAdmin}

			projection := newProjectViewSettingsProjection(viewAccess, catalog, role)
			visible := item
			if err := projection.metadata(ctx, &visible); err != nil {
				return viewsmodel.ProjectViewUpdatePlan{}, err
			}
			if visible.SettingsRevision != edit.Revision {
				return viewsmodel.ProjectViewUpdatePlan{}, conflict("stale_view_revision", "视图已更改，请刷新后重试")
			}
			if item.TypeID != input.TypeID {

				if err := requireViewUnbound(ctx, tx, actor.TenantID(), projectID, item.ID); err != nil {
					return viewsmodel.ProjectViewUpdatePlan{}, err
				}
			}
			if edit.ReplaceCriteria {
				if err := projection.validateTreeSelection(ctx, input); err != nil {
					return viewsmodel.ProjectViewUpdatePlan{}, err
				}
			}
			if err := projection.validateSubmittedFields(ctx, input); err != nil {
				return viewsmodel.ProjectViewUpdatePlan{}, err
			}
			if !fullCriteria || (item.CriteriaAudience == projectViewCriteriaAdmins && !edit.ReplaceCriteria) {
				// A scoped editor must echo the entire visible board. Preserve hidden settings.
				if !reflect.DeepEqual(input.Board, visible.Board) {
					return viewsmodel.ProjectViewUpdatePlan{}, projectViewCriteriaForbidden()
				}
				input.Board = item.Board
			}
			if item.CriteriaAudience == projectViewCriteriaAdmins && !edit.ReplaceCriteria {
				input.Search, input.StatusID, input.AssigneeID = item.Search, item.StatusID, item.AssigneeID
				input.BusinessLineFilter, input.Descending = item.BusinessLineFilter, item.Descending
				if fullCriteria {
					input.Filter, input.QuickFilters, input.FormulaSort, input.GroupFieldID = item.Filter, item.QuickFilters, item.FormulaSort, item.GroupFieldID
					input.FieldSorts, input.GroupBy = item.FieldSorts, configengine.KeptViewGroupBy(item.ViewInput, input.Mode)
				}
			}
			candidate.TreeBinding, err = projection.prepareTreeViewUpdate(ctx, item, visible, &input, edit.ReplaceCriteria)
			if err != nil {
				return viewsmodel.ProjectViewUpdatePlan{}, err
			}
			submittedSchedule := input.Schedule
			if err := projection.validateSubmittedScheduleColumns(ctx, input, submittedSchedule, candidate.TreeBinding); err != nil {
				return viewsmodel.ProjectViewUpdatePlan{}, err
			}
			if err := projection.prepareScheduleUpdate(ctx, item, visible, &input, edit.ReplaceCriteria); err != nil {
				return viewsmodel.ProjectViewUpdatePlan{}, err
			}
			validation := input
			if item.Mode == input.Mode && item.TypeID == input.TypeID && item.GroupFieldID == input.GroupFieldID && reflect.DeepEqual(item.GroupBy, input.GroupBy) &&
				item.CriteriaAudience == input.CriteriaAudience && reflect.DeepEqual(input.Board, item.Board) {
				// An unchanged stale limit must not prevent a rename.
				validation.Board = nil
			}
			if !fullCriteria {
				fields, err := projection.readableFields(ctx, item.TypeID)
				if err != nil {
					return viewsmodel.ProjectViewUpdatePlan{}, err
				}
				readableTypes, readableSprints, err := projection.readableFilterPropertyTargets(ctx, input)
				if err != nil {
					return viewsmodel.ProjectViewUpdatePlan{}, err
				}
				input, err = mergeScopedProjectViewSettings(item.ViewInput, visible.ViewInput, input, fields, readableTypes, readableSprints)
				if err != nil {
					return viewsmodel.ProjectViewUpdatePlan{}, err
				}
				validation.Filter, validation.QuickFilters, validation.FormulaSort, validation.GroupFieldID = nil, nil, nil, ""
				validation.FieldSorts, validation.GroupBy = nil, nil
				validation.Board = nil
				validation.Schedule = submittedSchedule
				if validation.Tree != nil {
					settings := *validation.Tree
					settings.Levels = nil
					validation.Tree = &settings
				}
			}
			validationView := candidate
			validationView.ViewInput = validation
			if err := catalog.ValidateSaved(validationView); err != nil && (edit.ReplaceCriteria || !configengine.IsStaleProjectTreeView(err)) {
				return viewsmodel.ProjectViewUpdatePlan{}, err
			}
			input.Revision = item.Revision
			if item.TreeBinding == candidate.TreeBinding && reflect.DeepEqual(item.ViewInput, input) {
				if err := projectViewMembershipMetadata(ctx, projection.access, &visible); err != nil {
					return viewsmodel.ProjectViewUpdatePlan{}, err
				}
				return viewsmodel.ProjectViewUpdatePlan{Visible: visible, Unchanged: true}, nil
			}
			candidate.ViewInput = input
			input.Revision = 0
			data, err := configengine.MarshalProjectViewSettings(input, candidate.TreeBinding)
			if err != nil {
				return viewsmodel.ProjectViewUpdatePlan{}, err
			}
			return viewsmodel.ProjectViewUpdatePlan{Candidate: candidate, SettingsJSON: string(data)}, nil
		},
		ProjectCommandMetadata: func(ctx context.Context, tx *sql.Tx, actor viewsmodel.Actor, projectID, role string, view *SavedView) error {

			catalog, err := readCatalog(ctx, tx, actor, projectID, role, []SavedView{*view})
			if err != nil {
				return err
			}
			access := projectViewAccess{tx: tx, actor: actor, projectID: projectID, tenantAdmin: requireTenantAdmin}
			access.admin = role == "admin"
			return newProjectViewSettingsProjection(access, catalog, role).commandMetadata(ctx, view)
		},
		CheckMembershipRevision: func(ctx context.Context, tx *sql.Tx, actor viewsmodel.Actor, projectID, role string, view SavedView, expected ProjectViewMembershipRevision) error {

			catalog, err := readCatalog(ctx, tx, actor, projectID, role, []SavedView{view})
			if err != nil {
				return err
			}
			access := projectViewAccess{tx: tx, actor: actor, projectID: projectID, tenantAdmin: requireTenantAdmin}
			access.admin = role == "admin"
			projection := newProjectViewSettingsProjection(access, catalog, role)
			visible := view
			if err := projection.metadata(ctx, &visible); err != nil {
				return err
			}
			revision, err := projectViewMembershipRevision(ctx, access, visible)
			if err != nil {
				return err
			}
			if revision != expected {
				return conflict("stale_view_revision", "视图已更改，请刷新后重试")
			}
			return nil
		},
		CheckFixedViewRecords: func(ctx context.Context, tx *sql.Tx, actor viewsmodel.Actor, projectID, typeID, role string, ids []string, activeOnly bool) error {
			return checkFixedViewRecords(ctx, tx, actor, projectID, typeID, role, ids, activeOnly)
		},
		AuthorizeCompleteWrite: func(ctx context.Context, tx *sql.Tx, actor viewsmodel.Actor, projectID string) error {

			denied := fixedViewAddAuthorityRequired()
			if err := projectViewTenantAdmin(ctx, tx, actor, true, denied, requireTenantAdmin); err != nil {
				return err
			}
			revision, role, err := authzread.ProjectRoleAccess(ctx, tx, actor.Subject, projectID, true)
			if err != nil {
				return err
			}
			if role != "admin" {
				return denied
			}
			if revision == 0 {
				return conflict("project_unpublished", "项目配置尚未发布")
			}
			return nil
		},
		ValidateSharedRestore: func(ctx context.Context, tx *sql.Tx, actor viewsmodel.Actor, projectID string, view SavedView) error {

			catalog, err := readCatalog(ctx, tx, actor, projectID, "admin", []SavedView{view})
			if err != nil {
				return err
			}
			if err := catalog.ValidateCriteriaAudience(view.ViewInput); err != nil {
				return err
			}
			if view.Mode == projectViewModeTree {
				if tree, err := configengine.ResolveProjectTreeView(catalog.Definition, view); err == nil {
					if err := catalog.ValidateTreeCriteriaAudience(tree, view.ViewInput); err != nil {
						return err
					}
				}
			}
			return nil
		},
	}
}

type projectViewSettingsProjection struct {
	access       projectViewAccess
	catalog      configengine.ViewCatalog
	readable     map[string]map[string]bool
	visibleTypes map[string]bool
	role         string
}

func newProjectViewSettingsProjection(access projectViewAccess, catalog configengine.ViewCatalog, role string) projectViewSettingsProjection {
	access.admin = role == "admin"
	return projectViewSettingsProjection{
		access: access, catalog: catalog, readable: make(map[string]map[string]bool), visibleTypes: make(map[string]bool), role: role,
	}
}

func (projection projectViewSettingsProjection) metadata(ctx context.Context, view *SavedView) error {
	if !projection.access.admin {
		fields, err := projection.readableFields(ctx, view.TypeID)
		if err != nil {
			return err
		}
		readableTypes, readableSprints, err := projection.readableFilterPropertyTargets(ctx, view.ViewInput)
		if err != nil {
			return err
		}
		view.ViewInput = projectSavedViewFieldSettings(view.ViewInput, fields, readableTypes, readableSprints)
		view.Board = projection.catalog.ProjectSavedViewBoard(view.Board, view.TypeID, fields)
		if view.Schedule != nil {
			schedule := *view.Schedule
			schedule.Columns = projectSavedViewFieldSettings(ViewInput{Columns: schedule.Columns}, fields, nil, nil).Columns
			if view.CriteriaAudience == projectViewCriteriaAdmins {
				schedule.NodeFilter = nil
			}
			if slices.ContainsFunc(schedule.Calendar.FieldIDs(), func(id string) bool { return !fields[id] }) {
				schedule.Calendar = nil
			}
			if id := schedule.ColorBy.Field(); id != "" && !fields[id] {
				schedule.ColorBy = nil
			}
			view.Schedule = &schedule
		}
	}
	if view.Mode == projectViewModeTree {
		if err := projection.projectTreeSettings(ctx, view); err != nil {
			return err
		}
	}
	applyProjectViewCapabilities(view, projection.role)
	if view.CanDelete && !projection.access.actor.IsApplication() {
		view.LifecycleRevision = projectViewLifecycleRevision(projection.access.actor, projection.access.projectID, view.ID, false, view.Revision)
	}
	view.Stale = projection.catalog.ValidateSaved(*view) != nil
	if view.Mode == projectViewModeTree && view.Stale {
		view.CanQuery = false
	}
	revision, err := projectViewSettingsRevisionFor(projection.access, *view)
	view.SettingsRevision = revision
	return err
}

func (projection projectViewSettingsProjection) projectTreeSettings(ctx context.Context, view *SavedView) error {
	tree, err := configengine.ResolveProjectTreeView(projection.catalog.Definition, *view)
	if err != nil {
		view.TreeRevisionState = "stale"
		if view.Tree != nil && !projection.access.admin {
			settings := *view.Tree
			// The current type at this position may have a different field ACL
			// from the old type. A stale binding cannot project its old layers.
			settings.Levels = nil
			view.Tree = &settings
		}
		if view.Schedule != nil && !projection.access.admin {
			schedule := *view.Schedule
			schedule.Levels = nil
			view.Schedule = &schedule
		}
		return nil
	}
	view.TreeRevisionState = view.TreeBinding
	if projection.access.admin {
		return nil
	}
	settings := *view.Tree
	settings.Levels = nil
	var schedule *ProjectViewScheduleSettings
	if view.Schedule != nil {
		clone := *view.Schedule
		clone.Levels = nil
		schedule = &clone
	}
	for number, layer := range tree.Levels {
		fields, visible, err := projection.treeLevelFields(ctx, layer.TypeID)
		if err != nil {
			return err
		}
		if !visible {
			view.TreeRevisionState = ""
			continue
		}
		override := view.Tree.Level(number + 2)
		readableTypes, readableSprints, err := projection.readableFilterPropertyTargets(ctx, ViewInput{Filter: override.Filter})
		if err != nil {
			return err
		}
		projected := projectSavedViewFieldSettings(ViewInput{Filter: override.Filter, FormulaSort: override.FormulaSort, Columns: override.Columns}, fields, readableTypes, readableSprints)
		override.Filter, override.FormulaSort, override.Columns = projected.Filter, projected.FormulaSort, projected.Columns
		if override.Filter != nil || override.FormulaSort != nil || override.Columns != nil || override.Sort != "" {
			settings.Levels = append(settings.Levels, override)
		}
		if schedule != nil {
			level := number + 2
			if columns := view.Schedule.ColumnsForLevel(level); columns != nil {
				visible := projectSavedViewFieldSettings(ViewInput{Columns: columns}, fields, nil, nil).Columns
				schedule.Levels = append(schedule.Levels, ProjectViewScheduleLevel{Level: level, Columns: visible})
			}
		}
	}
	view.Tree = &settings
	view.Schedule = schedule
	return nil
}

func (projection projectViewSettingsProjection) treeLevelFields(ctx context.Context, typeID string) (map[string]bool, bool, error) {
	if projection.access.admin {
		return nil, true, nil
	}
	visible, cached := projection.visibleTypes[typeID]
	if !cached {
		kind, exists := projection.catalog.Types[typeID]
		visible = exists && len(kind.ReadGroupIDs) == 0
		if exists && !visible {
			var err error
			visible, err = authzread.MatchesPermissionGroup(ctx, projection.access.tx, projection.access.actor.Subject, projection.access.projectID, "", kind.ReadGroupIDs, true)
			if err != nil {
				return nil, false, err
			}
		}
		projection.visibleTypes[typeID] = visible
	}
	if !visible {
		return nil, false, nil
	}
	fields, err := projection.readableFields(ctx, typeID)
	return fields, true, err
}

func (projection projectViewSettingsProjection) readableFields(ctx context.Context, typeID string) (map[string]bool, error) {
	if cached, exists := projection.readable[typeID]; exists {
		return cached, nil
	}
	fields := validate.IndexBy(projection.catalog.Types[typeID].Fields, func(field configmodel.Field) string { return field.ID })
	readable := make(map[string]bool, len(fields))
	groups, err := lockProjectViewReadableGroups(ctx, projection.access, fields)
	if err != nil {
		return nil, err
	}
	specs := make(map[string]formulaexpr.FieldSpec, len(fields))
	for id, field := range fields {
		readable[id] = !field.HasReadRestrictions() || slices.ContainsFunc(field.ReadGroupIDs, func(group string) bool { return slices.Contains(groups, group) })
		specs[id] = formulaexpr.FieldSpec{ID: field.ID, Kind: field.Kind, Formula: field.Formula}
	}
	// An aggregate may traverse record or relation restrictions. Without a
	// concrete record projection, its values cannot authorize metadata.
	canRead := formulaexpr.ReadabilityWithRollups(specs, func(id string) bool { return readable[id] },
		func(formulaexpr.RollupRef) bool { return false })
	visible := make(map[string]bool, len(readable))
	for id := range readable {
		if canRead(id) {
			visible[id] = true
		}
	}
	projection.readable[typeID] = visible
	return visible, nil
}

// Take shared locks only on relevant groups that currently grant this actor
// access, then recheck membership after waiting for a revocation.
func lockProjectViewReadableGroups(ctx context.Context, access projectViewAccess, fields map[string]configmodel.Field) ([]string, error) {
	needed := make(map[string]bool)
	for _, field := range fields {
		for _, id := range field.ReadGroupIDs {
			needed[id] = true
		}
	}
	if len(needed) == 0 {
		return nil, nil
	}
	rows, err := access.tx.QueryContext(ctx, `SELECT g.id FROM tenant_permission_groups g WHERE g.tenant_id=$1 AND g.id=ANY($3::text[])
		AND `+authzsql.ActivePermissionGroup(authzsql.Param(1), authzsql.Param(4), authzsql.Param(2), authzsql.OneGroupID(authzsql.Ref("g.id")))+`
		ORDER BY g.id FOR SHARE OF g`, access.actor.TenantID(), access.memberID(), slices.Sorted(maps.Keys(needed)), access.projectID)
	if err != nil {
		return nil, err
	}
	locked, err := platformdb.ScanRows(rows, scanProjectViewGroupID)
	if err != nil || len(locked) == 0 {
		return nil, err
	}
	active, err := authzread.ActivePermissionGroupIDs(ctx, access.tx, access.actor.Subject, access.projectID, "")
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(locked, func(id string) bool { return !slices.Contains(active, id) }), nil
}

func (projection projectViewSettingsProjection) readableFilterPropertyTargets(ctx context.Context, input ViewInput) (map[string]bool, map[string]bool, error) {
	typeIDs := configengine.CollectRecordFilterPropertyTypes(input.Filter, nil)
	sprintIDs := configengine.CollectRecordFilterSprintIDs(input.Filter, nil)
	for _, qf := range input.QuickFilters {
		typeIDs = configengine.CollectRecordFilterPropertyTypes(qf.Filter, typeIDs)
		sprintIDs = configengine.CollectRecordFilterSprintIDs(qf.Filter, sprintIDs)
	}
	var readableTypes, readableSprints map[string]bool
	if len(typeIDs) != 0 {
		groupGrant := authzsql.ActivePermissionGroup(
			authzsql.Ref("kind.tenant_id"),
			authzsql.Ref("kind.project_id"),
			authzsql.Param(4),
			authzsql.GroupIDsColumn(authzsql.Table("kind")),
		)
		rows, err := projection.access.tx.QueryContext(ctx, `SELECT kind.id FROM entity_types kind
			WHERE (kind.tenant_id, kind.project_id) = ($1, $2) AND kind.id = ANY($3::text[])
			  AND (cardinality(kind.read_group_ids) = 0 OR `+groupGrant+`)`,
			projection.access.actor.TenantID(), projection.access.projectID, typeIDs, projection.access.memberID())
		if err != nil {
			return nil, nil, err
		}
		visible, err := platformdb.ScanRows(rows, scanProjectViewGroupID)
		if err != nil {
			return nil, nil, err
		}
		readableTypes = make(map[string]bool, len(visible))
		for _, id := range visible {
			readableTypes[id] = true
		}
	}
	if len(sprintIDs) != 0 {
		rows, err := projection.access.tx.QueryContext(ctx, `SELECT r.id::text FROM records r
			WHERE (r.tenant_id, r.project_id) = ($1, $2) AND r.id = ANY($3::uuid[])
			  AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(4), authzsql.Ref("false"), authzsql.Active),
			projection.access.actor.TenantID(), projection.access.projectID, sprintIDs, projection.access.memberID())
		if err != nil {
			return nil, nil, err
		}
		visible, err := platformdb.ScanRows(rows, scanProjectViewGroupID)
		if err != nil {
			return nil, nil, err
		}
		readableSprints = make(map[string]bool, len(visible))
		for _, id := range visible {
			readableSprints[id] = true
		}
	}
	return readableTypes, readableSprints, nil
}

// This is a projection for settings responses. Queries still receive the
// original saved expression, including its exact grouping semantics.
func projectSavedViewFieldSettings(input ViewInput, fields, readableTypes, readableSprints map[string]bool) ViewInput {
	input.Filter = configengine.ProjectSavedViewFilter(input.Filter, fields, readableTypes, readableSprints)
	input.QuickFilters = configengine.ProjectSavedViewQuickFilters(input.QuickFilters, fields, readableTypes, readableSprints)
	if input.FormulaSort != nil && !fields[input.FormulaSort.FieldID] {
		input.FormulaSort = nil
	}
	input.FieldSorts = slices.DeleteFunc(slices.Clone(input.FieldSorts), func(sort viewsmodel.RecordFieldSort) bool {
		return sort.FieldID != "" && !fields[sort.FieldID]
	})
	if input.GroupFieldID != "" && !fields[input.GroupFieldID] {
		input.GroupFieldID = ""
	}
	if id := input.GroupBy.Field(); id != "" && !fields[id] {
		input.GroupBy = nil
	}
	if input.Columns != nil {
		columns := slices.DeleteFunc(slices.Clone(*input.Columns), func(id string) bool {
			return !configengine.ProjectViewSystemColumn(id) && !fields[id]
		})
		input.Columns = &columns
	}
	return input
}

func projectViewSettingsRevisionFor(access projectViewAccess, view SavedView) (ProjectViewSettingsRevision, error) {
	input := view.ViewInput
	input.Revision = 0
	scope := struct {
		TenantID, MemberID, ProjectID, ViewID, AccessMode string
		AppID, InstallationID                             string `json:",omitempty"`
		ActiveGeneration                                  int64
		CanEdit, CanManageAccess                          bool
		TreeState                                         string `json:",omitempty"`
		Settings                                          ViewInput
	}{
		TenantID: access.actor.TenantID(), MemberID: access.memberID(), ProjectID: access.projectID, ViewID: view.ID,
		AccessMode: view.AccessMode, ActiveGeneration: view.ActiveGeneration, CanEdit: view.CanEdit,
		AppID: access.actor.ApplicationID(), InstallationID: access.actor.InstallationID(),
		CanManageAccess: view.CanManageAccess, TreeState: view.TreeRevisionState, Settings: input,
	}
	raw, err := json.Marshal(scope)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(append([]byte("project-view-settings:v1\x00"), raw...))
	return ProjectViewSettingsRevision(hex.EncodeToString(sum[:])), nil
}

func (projection projectViewSettingsProjection) validateSubmittedFields(ctx context.Context, input ViewInput) error {
	if projection.access.admin {
		return nil
	}
	fields, err := projection.readableFields(ctx, input.TypeID)
	if err != nil {
		return err
	}
	readableTypes, readableSprints, err := projection.readableFilterPropertyTargets(ctx, input)
	if err != nil {
		return err
	}
	projected := projectSavedViewFieldSettings(input, fields, readableTypes, readableSprints)
	board := projection.catalog.ProjectSavedViewBoard(input.Board, input.TypeID, fields)
	if (input.Filter != nil && savedViewFilterHasUnreadableTarget(*input.Filter, fields, readableTypes, readableSprints)) ||
		!reflect.DeepEqual(input.Board, board) ||
		savedViewQuickFiltersHaveUnreadableTarget(input.QuickFilters, fields, readableTypes, readableSprints) ||
		input.FormulaSort != projected.FormulaSort || input.GroupFieldID != projected.GroupFieldID || input.GroupBy != projected.GroupBy ||
		len(input.FieldSorts) != len(projected.FieldSorts) ||
		(input.Columns != nil && slices.ContainsFunc(*input.Columns, func(id string) bool {
			return !configengine.ProjectViewSystemColumn(id) && !fields[id]
		})) {
		return projectViewCriteriaForbidden()
	}
	return projection.validateSubmittedTreeLevels(ctx, input)
}

func (projection projectViewSettingsProjection) validateSubmittedTreeLevels(ctx context.Context, input ViewInput) error {
	if input.Tree == nil || len(input.Tree.Levels) == 0 {
		return nil
	}
	tree, _, err := configengine.ProjectTreeViewDefinition(projection.catalog.Definition, input)
	if err != nil {
		return err
	}
	for _, level := range input.Tree.Levels {
		fields, visible, err := projection.treeLevelFields(ctx, configengine.ProjectTreeLevelType(tree, level.Level))
		if err != nil {
			return err
		}
		readableTypes, readableSprints, err := projection.readableFilterPropertyTargets(ctx, ViewInput{Filter: level.Filter})
		if err != nil {
			return err
		}
		if !visible || (level.Filter != nil && savedViewFilterHasUnreadableTarget(*level.Filter, fields, readableTypes, readableSprints)) ||
			(level.FormulaSort != nil && !fields[level.FormulaSort.FieldID]) ||
			(level.Columns != nil && slices.ContainsFunc(*level.Columns, func(id string) bool {
				return !configengine.ProjectViewSystemColumn(id) && !fields[id]
			})) {
			return projectViewCriteriaForbidden()
		}
	}
	return nil
}

func (projection projectViewSettingsProjection) validateTreeSelection(ctx context.Context, input ViewInput) error {
	if projection.access.admin || input.Mode != projectViewModeTree {
		return nil
	}
	unavailable := invalid("invalid_tree_view_reference", "所选层级树不存在或无法访问")
	tree, _, err := configengine.ProjectTreeViewDefinition(projection.catalog.Definition, input)
	if err != nil {
		return unavailable
	}
	for _, level := range tree.Levels {
		_, allowed, err := projection.treeLevelFields(ctx, level.TypeID)
		if err != nil {
			return err
		}
		if !allowed {
			return unavailable
		}
	}
	return nil
}

func savedViewFilterHasUnreadableField(filter RecordQueryFilter, readable map[string]bool) bool {
	return slices.ContainsFunc(configengine.CollectRecordFilterFields(filter, nil), func(id string) bool { return !readable[id] })
}

func savedViewFilterHasUnreadableTarget(filter RecordQueryFilter, readableFields, readableTypes, readableSprints map[string]bool) bool {
	return savedViewFilterHasUnreadableField(filter, readableFields) ||
		slices.ContainsFunc(configengine.CollectRecordFilterPropertyTypes(&filter, nil), func(id string) bool { return !readableTypes[id] }) ||
		slices.ContainsFunc(configengine.CollectRecordFilterSprintIDs(&filter, nil), func(id string) bool { return !readableSprints[id] })
}

func savedViewQuickFiltersHaveUnreadableTarget(quickFilters []viewsmodel.ViewQuickFilter, readableFields, readableTypes, readableSprints map[string]bool) bool {
	return slices.ContainsFunc(quickFilters, func(item viewsmodel.ViewQuickFilter) bool {
		return item.Filter != nil && savedViewFilterHasUnreadableTarget(*item.Filter, readableFields, readableTypes, readableSprints)
	})
}

func (projection projectViewSettingsProjection) prepareTreeViewUpdate(ctx context.Context, stored, visible SavedView, input *ViewInput, replace bool) (string, error) {
	if input.Mode != stored.Mode && (input.Mode == projectViewModeTree || stored.Mode == projectViewModeTree) && !replace {
		return "", projectViewCriteriaForbidden()
	}
	if input.Mode != projectViewModeTree || replace {
		return configengine.BindProjectTreeView(projection.catalog.Definition, *input)
	}
	if input.Tree == nil {
		input.Tree = stored.Tree
		return stored.TreeBinding, nil
	}
	if stored.Tree == nil || input.Tree.TreeID != stored.Tree.TreeID || input.Tree.Depth != stored.Tree.Depth ||
		input.Tree.RootSort != stored.Tree.RootSort || input.Tree.HideEmptyAncestors != stored.Tree.HideEmptyAncestors {
		return "", projectViewCriteriaForbidden()
	}
	tree, err := configengine.ResolveProjectTreeView(projection.catalog.Definition, stored)
	if err != nil {
		if len(input.Tree.Levels) != 0 && !reflect.DeepEqual(input.Tree.Levels, visible.Tree.Levels) {
			return "", projectViewCriteriaForbidden()
		}
		input.Tree = stored.Tree
		return stored.TreeBinding, nil
	}
	merged := *stored.Tree
	merged.Levels = slices.Clone(stored.Tree.Levels)
	for _, level := range input.Tree.Levels {
		shown := visible.Tree.Level(level.Level)
		if (level.Filter != nil && !reflect.DeepEqual(level.Filter, shown.Filter)) ||
			(level.FormulaSort != nil && !reflect.DeepEqual(level.FormulaSort, shown.FormulaSort)) ||
			(level.Sort != "" && level.Sort != shown.Sort) {
			return "", projectViewCriteriaForbidden()
		}
		if level.Columns == nil {
			continue
		}
		oldLevel := stored.Tree.Level(level.Level)
		if projection.access.admin {
			oldLevel.Columns = level.Columns
		} else {
			fields, allowed, err := projection.treeLevelFields(ctx, configengine.ProjectTreeLevelType(tree, level.Level))
			if err != nil {
				return "", err
			}
			if !allowed {
				return "", projectViewCriteriaForbidden()
			}
			oldLevel.Columns, err = mergeScopedProjectViewColumns(oldLevel.Columns, shown.Columns, level.Columns, fields)
			if err != nil {
				return "", err
			}
		}
		index := slices.IndexFunc(merged.Levels, func(item ProjectTreeViewLevel) bool { return item.Level == level.Level })
		if index < 0 {
			merged.Levels = append(merged.Levels, oldLevel)
		} else {
			merged.Levels[index] = oldLevel
		}
	}
	input.Tree, err = configengine.NormalizeProjectTreeViewSettings(&merged, input.FormulaSort)
	return stored.TreeBinding, err
}

// Scoped saves may update neighboring settings. Omission retains exact stored
// criteria; echoing the visible criteria does not replace their private terms.
func mergeScopedProjectViewSettings(stored, visible, input ViewInput, fields, readableTypes, readableSprints map[string]bool) (ViewInput, error) {
	if (input.Filter != nil && !reflect.DeepEqual(configengine.ProjectSavedViewFilter(input.Filter, fields, readableTypes, readableSprints), visible.Filter)) ||
		(len(input.QuickFilters) != 0 && !reflect.DeepEqual(configengine.ProjectSavedViewQuickFilters(input.QuickFilters, fields, readableTypes, readableSprints), visible.QuickFilters)) ||
		(input.FormulaSort != nil && !reflect.DeepEqual(input.FormulaSort, visible.FormulaSort)) ||
		(len(input.FieldSorts) != 0 && !slices.Equal(input.FieldSorts, visible.FieldSorts)) ||
		(input.GroupFieldID != "" && input.GroupFieldID != visible.GroupFieldID) ||
		(input.GroupBy != nil && !reflect.DeepEqual(input.GroupBy, visible.GroupBy)) {
		return ViewInput{}, projectViewCriteriaForbidden()
	}
	input.Filter, input.QuickFilters, input.FormulaSort, input.GroupFieldID = stored.Filter, stored.QuickFilters, stored.FormulaSort, stored.GroupFieldID
	input.FieldSorts, input.GroupBy = stored.FieldSorts, configengine.KeptViewGroupBy(stored, input.Mode)
	var err error
	input.Columns, err = mergeScopedProjectViewColumns(stored.Columns, visible.Columns, input.Columns, fields)
	return input, err
}

func mergeScopedProjectViewColumns(stored, visible, submitted *[]string, fields map[string]bool) (*[]string, error) {
	if submitted == nil {
		return stored, nil
	}
	// Replace visible slots only. Unknown occupied slots cannot affect how
	// many columns a scoped command may submit.
	var visibleColumns []string
	if visible != nil {
		visibleColumns = *visible
	}
	remaining := *submitted
	if len(remaining) > len(visibleColumns) {
		return nil, projectViewCriteriaForbidden()
	}
	columns := make([]string, 0, len(remaining))
	if stored != nil {
		for _, id := range *stored {
			if !configengine.ProjectViewSystemColumn(id) && !fields[id] {
				columns = append(columns, id)
				continue
			}
			if len(remaining) != 0 {
				columns = append(columns, remaining[0])
				remaining = remaining[1:]
			}
		}
	}
	return &columns, nil
}

func (projection projectViewSettingsProjection) validateSubmittedScheduleColumns(ctx context.Context, input ViewInput,
	submitted *ProjectViewScheduleSettings, treeBinding string,
) error {
	if projection.access.admin || submitted == nil {
		return nil
	}
	fields, err := projection.readableFields(ctx, input.TypeID)
	if err != nil {
		return err
	}
	display := submitted.Calendar.FieldIDs()
	if id := submitted.ColorBy.Field(); id != "" {
		display = append(display, id)
	}
	if viewScheduleColumnsUnreadable(submitted.Columns, fields) || viewScheduleColumnsUnreadable(&display, fields) {
		return projectViewCriteriaForbidden()
	}
	if len(submitted.Levels) == 0 {
		return nil
	}
	tree, err := configengine.ResolveProjectTreeView(projection.catalog.Definition, SavedView{ViewInput: input, TreeBinding: treeBinding})
	if err != nil {
		return projectViewCriteriaForbidden()
	}
	for _, level := range submitted.Levels {
		fields, allowed, err := projection.treeLevelFields(ctx, configengine.ProjectTreeLevelType(tree, level.Level))
		if err != nil {
			return err
		}
		if !allowed || viewScheduleColumnsUnreadable(level.Columns, fields) {
			return projectViewCriteriaForbidden()
		}
	}
	return nil
}

func viewScheduleColumnsUnreadable(columns *[]string, readable map[string]bool) bool {
	return columns != nil && slices.ContainsFunc(*columns, func(id string) bool {
		return !configengine.ProjectViewSystemColumn(id) && !readable[id]
	})
}

func (projection projectViewSettingsProjection) prepareScheduleUpdate(ctx context.Context, stored, visible SavedView, input *ViewInput, replace bool) error {
	if replace {
		return nil
	}
	if input.Schedule == nil {
		if stored.Schedule != nil && input.Mode != "list" && input.Mode != projectViewModeTree {
			return projectViewCriteriaForbidden()
		}
		input.Schedule = stored.Schedule
		return nil
	}
	if stored.Schedule == nil || input.Schedule.ShowTasks != stored.Schedule.ShowTasks || input.Schedule.ShowDependencies != stored.Schedule.ShowDependencies ||
		(input.Schedule.NodeFilter != nil && !reflect.DeepEqual(input.Schedule.NodeFilter, visible.Schedule.NodeFilter)) {
		return projectViewCriteriaForbidden()
	}
	merged := *stored.Schedule
	if input.Schedule.Layout != "" {
		merged.Layout = input.Schedule.Layout
	}
	if input.Schedule.Calendar != nil {
		if stored.Schedule.Calendar != nil && visible.Schedule.Calendar == nil {
			return projectViewCriteriaForbidden()
		}
		merged.Calendar = input.Schedule.Calendar
	}
	if input.Schedule.Zoom != "" {
		merged.Zoom = input.Schedule.Zoom
	}
	if input.Schedule.ColorBy != nil {
		if stored.Schedule.ColorBy != nil && visible.Schedule.ColorBy == nil {
			return projectViewCriteriaForbidden()
		}
		merged.ColorBy = input.Schedule.ColorBy
	}
	var err error
	if input.Schedule.Columns != nil {
		if projection.access.admin {
			merged.Columns = input.Schedule.Columns
		} else {
			fields, err := projection.readableFields(ctx, stored.TypeID)
			if err != nil {
				return err
			}
			merged.Columns, err = mergeScopedProjectViewColumns(stored.Schedule.Columns, visible.Schedule.Columns, input.Schedule.Columns, fields)
			if err != nil {
				return err
			}
		}
	}
	if len(input.Schedule.Levels) != 0 {
		tree, err := configengine.ResolveProjectTreeView(projection.catalog.Definition, stored)
		if err != nil {
			if !reflect.DeepEqual(input.Schedule.Levels, visible.Schedule.Levels) {
				return projectViewCriteriaForbidden()
			}
		} else {
			merged.Levels, err = projection.mergeScheduleLevels(ctx, stored.Schedule, visible.Schedule, input.Schedule.Levels, tree)
			if err != nil {
				return err
			}
		}
	}
	input.Schedule, err = configengine.NormalizeProjectViewScheduleSettings(&merged, input.Mode)
	return err
}

func (projection projectViewSettingsProjection) mergeScheduleLevels(ctx context.Context, stored, visible *ProjectViewScheduleSettings,
	levels []ProjectViewScheduleLevel, tree configmodel.ProjectHierarchyTree,
) ([]ProjectViewScheduleLevel, error) {
	merged := slices.Clone(stored.Levels)
	for _, level := range levels {
		if !projection.access.admin {
			fields, allowed, err := projection.treeLevelFields(ctx, configengine.ProjectTreeLevelType(tree, level.Level))
			if err != nil {
				return nil, err
			}
			if !allowed {
				return nil, projectViewCriteriaForbidden()
			}
			level.Columns, err = mergeScopedProjectViewColumns(stored.ColumnsForLevel(level.Level), visible.ColumnsForLevel(level.Level), level.Columns, fields)
			if err != nil {
				return nil, err
			}
		}
		index := slices.IndexFunc(merged, func(item ProjectViewScheduleLevel) bool { return item.Level == level.Level })
		if index < 0 {
			merged = append(merged, level)
		} else {
			merged[index] = level
		}
	}
	return merged, nil
}

func fixedViewAddAuthorityRequired() error {
	return forbidden("fixed_view_add_authority_required", "向固定范围视图添加工作项需要当前租户管理员及项目直接管理员权限")
}

func (projection projectViewSettingsProjection) commandMetadata(ctx context.Context, view *SavedView) error {
	if err := projection.metadata(ctx, view); err != nil {
		return err
	}
	return projectViewMembershipMetadata(ctx, projection.access, view)
}

func projectViewMembershipMetadata(ctx context.Context, access projectViewAccess, view *SavedView) error {
	if view.Scope != viewScopeFixed || !view.CanEdit {
		return nil
	}
	revision, err := projectViewMembershipRevision(ctx, access, *view)
	if err != nil {
		return err
	}
	view.MembershipRevision = revision
	if access.admin {
		denied := fixedViewAddAuthorityRequired()
		err := projectViewTenantAdmin(ctx, access.tx, access.actor, false, denied, access.tenantAdmin)
		if err != nil && !errors.Is(err, denied) {
			return err
		}
		view.CanAddFixedMembers = err == nil
	}
	return nil
}

func projectViewMembershipRevision(ctx context.Context, access projectViewAccess, view SavedView) (ProjectViewMembershipRevision, error) {
	members, err := projectViewVisibleFixedMembers(ctx, access, view, authzsql.NotDeleted, true)
	if err != nil {
		return "", err
	}
	// A complete project reader may bind the exact row version, including
	// visible administrative changes and visible ABA. Scoped removers bind
	// only the current readable edge identities, including a visible re-add.
	// Private edge identities cannot affect the proof.
	var rowRevision int64
	if access.admin {
		rowRevision = view.Revision
	}
	payload, err := json.Marshal(struct {
		Settings    ProjectViewSettingsRevision
		Members     json.RawMessage
		RowRevision int64 `json:",omitempty"`
	}{view.SettingsRevision, members, rowRevision})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(append([]byte("project-view-membership:v1\x00"), payload...))
	return ProjectViewMembershipRevision(hex.EncodeToString(sum[:])), nil
}

func projectViewVisibleFixedMembers(ctx context.Context, access projectViewAccess, view SavedView, lifecycle authzsql.Lifecycle,
	bindEdgeIdentity bool,
) (json.RawMessage, error) {
	var members json.RawMessage
	// Query cursors bind membership content. Removal also needs the identity
	// of each current edge so a re-added member does not inherit its old proof.
	err := access.tx.QueryRowContext(ctx, `SELECT COALESCE(jsonb_agg(
		CASE WHEN $7::boolean THEN jsonb_build_array(r.id,member.binding_stamp) ELSE to_jsonb(r.id) END
		ORDER BY r.id),'[]'::jsonb)
		FROM project_view_records member JOIN records r
			ON (r.tenant_id,r.project_id,r.id)=(member.tenant_id,member.project_id,member.record_id)
		WHERE (member.tenant_id,member.project_id,member.view_id)=($1,$2,$3)
			AND r.type_id=$4 AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(5), authzsql.Param(6), lifecycle),
		access.actor.TenantID(), access.projectID, view.ID, view.TypeID, access.memberID(), access.admin, bindEdgeIdentity).Scan(&members)
	return members, err
}

func checkFixedViewRecords(ctx context.Context, tx *sql.Tx, actor Actor, projectID, typeID, role string, ids []string, activeOnly bool) error {
	if len(ids) == 0 {
		return nil
	}
	access := projectViewAccess{tx: tx, actor: actor, projectID: projectID, admin: role == "admin"}
	args := []any{actor.TenantID(), projectID, typeID, ids, activeOnly}
	const scope = ` (r.tenant_id, r.project_id, r.type_id) = ($1,$2,$3) AND r.id = ANY($4::uuid[])
		AND (NOT $5::boolean OR r.archived_at IS NULL)`
	if !access.admin {
		// Keep live type and related-audience group grants stable for the write.
		// The project lock already fixes records, their links, and reporting grants.
		rows, err := tx.QueryContext(ctx, `SELECT DISTINCT groups.id FROM records r JOIN entity_types kind
			ON (kind.tenant_id,kind.project_id,kind.id)=(r.tenant_id,r.project_id,r.type_id)
			CROSS JOIN LATERAL unnest(kind.read_group_ids || `+authzsql.RecordAudienceGroupIDsSQL+`) AS groups(id) WHERE`+scope, args...)
		if err != nil {
			return err
		}
		groups, err := platformdb.ScanRows(rows, scanProjectViewGroupID)
		if err != nil {
			return err
		}
		if err := access.lockRecordVisibilityGroups(ctx, groups); err != nil {
			return err
		}
	}
	var count int
	err := tx.QueryRowContext(ctx, `SELECT count(*) FROM records r WHERE`+scope+` AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(6), authzsql.Param(7), authzsql.NotDeleted),
		append(args, access.memberID(), access.admin)...).Scan(&count)
	if err != nil {
		return err
	}
	if count != len(ids) {
		return invalidFixedViewMembership()
	}
	return nil
}
