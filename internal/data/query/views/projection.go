package views

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	viewsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/views"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

var configIdentifier = validate.ConfigIdentifierPattern

func configText(value string, maxLen int) bool { return validate.ConfigText(value, maxLen) }

func validDefinitionIDs(ids []string, limit int) bool {
	return validate.ValidDefinitionIDs(ids, limit)
}

func sliceOrEmpty[T any](items []T) []T { return validate.SliceOrEmpty(items) }

func indexBy[T any](items []T, key func(T) string) map[string]T { return validate.IndexBy(items, key) }

func recordQueryChecksum(raw []byte) string {
	checksum := sha256.Sum256(raw)
	return base64.RawURLEncoding.EncodeToString(checksum[:])
}

type readAccess struct {
	tx               *sql.Tx
	caller           viewsquery.Caller
	projectID        string
	admin            bool
	projectEditor    bool
	publicMetricRead bool
	rollupCapture    func(id string, traversedIDs []string, withheld, overflow, evidenceOverflow bool) error
	groupAccess      *groupAccessCache
	formulaAccess    *formulaAccessCache
}

type groupAccessCache struct {
	loaded bool
	ids    []string
}

type formulaAccessCache struct {
	byType  map[string][]fieldDef
	rollups map[string]projectRollup
}

func newReadAccess(tx *sql.Tx, caller viewsquery.Caller, projectID string) readAccess {
	return readAccess{
		tx:            tx,
		caller:        caller,
		projectID:     projectID,
		groupAccess:   &groupAccessCache{},
		formulaAccess: &formulaAccessCache{},
	}
}

func (access readAccess) memberID() string {
	if access.caller.Subject.Kind() != authz.Member {
		return ""
	}
	return access.caller.Subject.MemberID()
}

func (access readAccess) matchesGroups(ctx context.Context, groups []string) (bool, error) {
	if len(groups) == 0 || access.memberID() == "" {
		return false, nil
	}
	if !access.groupAccess.loaded {
		ids, err := activePermissionGroupIDs(ctx, access.tx, access.caller.Subject, access.projectID)
		if err != nil {
			return false, err
		}
		access.groupAccess.ids, access.groupAccess.loaded = ids, true
	}
	return slices.ContainsFunc(groups, func(id string) bool { return slices.Contains(access.groupAccess.ids, id) }), nil
}

func (access readAccess) allowsUnscopedFieldRead(ctx context.Context, field fieldDef) (bool, error) {
	if access.admin || (len(field.ReadRoleIDs) == 0 && len(field.ReadGroupIDs) == 0) {
		return true, nil
	}
	return access.matchesGroups(ctx, field.ReadGroupIDs)
}

func activePermissionGroupIDs(ctx context.Context, tx *sql.Tx, subject authz.Subject, projectID string) ([]string, error) {
	if subject.Kind() != authz.Member || subject.MemberID() == "" {
		return nil, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT permission_group.id FROM tenant_permission_groups permission_group
		JOIN tenant_permission_group_effective_members roster
			ON (roster.tenant_id, roster.group_id) = (permission_group.tenant_id, permission_group.id)
		JOIN tenant_members member ON (member.tenant_id, member.id) = (roster.tenant_id, roster.member_id)
		WHERE roster.tenant_id = $1 AND roster.member_id = $2 AND permission_group.active AND member.disabled_at IS NULL
		AND permission_group_space_allows(permission_group.tenant_id, permission_group.space_id,
			NULLIF($3, ''), NULLIF($4, ''), roster.member_id)
		ORDER BY permission_group.id`, subject.TenantID(), subject.MemberID(), projectID, "")
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, scanString)
}

func scanString(row platformdb.RowScanner) (string, error) {
	var id string
	err := row.Scan(&id)
	return id, err
}

// Runtime catalog types for view projection and validation.
type workflowStatus struct {
	ID       string `json:"id"`
	Category string `json:"category"`
}

type workflowDef struct {
	Statuses []workflowStatus `json:"statuses"`
}

type optionDef struct {
	ID       string `json:"id"`
	Label    string `json:"label"`
	Disabled bool   `json:"disabled,omitempty"`
	ParentID string `json:"parentId,omitempty"`
}

type fieldDef struct {
	ID            string             `json:"id"`
	Kind          string             `json:"kind"`
	Options       []optionDef        `json:"options,omitempty"`
	ReadRoleIDs   []string           `json:"readRoleIds,omitempty"`
	ReadGroupIDs  []string           `json:"readGroupIds,omitempty"`
	Formula       *formulaDefinition `json:"formula,omitempty"`
	Required      bool               `json:"required"`
	WriteRoleIDs  []string           `json:"writeRoleIds,omitempty"`
	WriteGroupIDs []string           `json:"writeGroupIds,omitempty"`
}

func (field fieldDef) hasReadRestrictions() bool {
	return len(field.ReadRoleIDs) > 0 || len(field.ReadGroupIDs) > 0
}

type entityTypeDef struct {
	ID              string            `json:"id"`
	IsTask          bool              `json:"isTask"`
	Disabled        bool              `json:"disabled,omitempty"`
	Visibility      string            `json:"visibility,omitempty"`
	ReadGroupIDs    []string          `json:"readGroupIds,omitempty"`
	VisibilityRules []json.RawMessage `json:"visibilityRules,omitempty"`
	Fields          []fieldDef        `json:"fields"`
	Workflow        *workflowDef      `json:"workflow,omitempty"`
}

func entityTypeUnrestricted(kind entityTypeDef) bool {
	return (kind.Visibility == "" || kind.Visibility == "project") && len(kind.ReadGroupIDs) == 0 && len(kind.VisibilityRules) == 0
}

type relationDef struct {
	ID            string `json:"id"`
	SourceTypeID  string `json:"sourceTypeId"`
	TargetTypeID  string `json:"targetTypeId"`
	TargetFieldID string `json:"targetFieldId,omitempty"`
	Hierarchy     bool   `json:"hierarchy,omitempty"`
}

type (
	hierarchyTreeLevel = configmodel.ProjectHierarchyTreeLevel
	hierarchyTree      = configmodel.ProjectHierarchyTree
)

type projectWorkflowDef struct {
	ID       string           `json:"id"`
	Statuses []workflowStatus `json:"statuses"`
}

type projectWorkItemTypeDef struct {
	ID           string   `json:"id"`
	IsTask       bool     `json:"isTask,omitempty"`
	Disabled     bool     `json:"disabled,omitempty"`
	ReadGroupIDs []string `json:"readGroupIds,omitempty"`
	WorkflowIDs  []string `json:"workflowIds"`
}

type (
	projectRollup    = configmodel.ProjectRollup
	projectRollupHop = configmodel.ProjectRollupHop
)

type projectDefinition struct {
	Revision       int64                    `json:"revision"`
	Types          []projectWorkItemTypeDef `json:"types"`
	Relations      []relationDef            `json:"relations"`
	HierarchyTrees []hierarchyTree          `json:"hierarchyTrees,omitempty"`
	Workflows      []projectWorkflowDef     `json:"workflows"`
	Rollups        []projectRollup          `json:"rollups,omitempty"`
}

func loadProjectDefinition(ctx context.Context, tx *sql.Tx, tenantID, projectID string, revision int64) (projectDefinition, error) {
	var definition projectDefinition
	var snapshot []byte
	err := tx.QueryRowContext(ctx, `SELECT definition FROM project_config_revisions
		WHERE (tenant_id, project_id, revision) = ($1, $2, $3)`, tenantID, projectID, revision).Scan(&snapshot)
	if errors.Is(err, sql.ErrNoRows) {
		return definition, errs.Concealed("project_config_not_found", "项目配置版本不存在或无法访问")
	}
	if err != nil {
		return definition, err
	}
	if err := json.Unmarshal(snapshot, &definition); err != nil {
		return definition, err
	}
	definition.Revision = revision
	return definition, nil
}

func loadProjectTypes(ctx context.Context, tx *sql.Tx, tenantID, projectID string) ([]entityTypeDef, error) {
	rows, err := tx.QueryContext(ctx, `SELECT t.id, t.is_task, t.disabled, t.workflow, COALESCE(NULLIF(t.visibility, 'project'), ''),
		to_jsonb(t.read_group_ids), t.visibility_rules, COALESCE((
		SELECT jsonb_agg(jsonb_build_object('id', f.id, 'kind', f.kind,
			'required', f.required, 'formula', f.formula,
			'readRoleIds', NULLIF(f.read_role_ids, '{}'::text[]),
			'writeRoleIds', NULLIF(f.write_role_ids, '{}'::text[]),
			'readGroupIds', NULLIF(f.read_group_ids, '{}'::text[]),
			'writeGroupIds', NULLIF(f.write_group_ids, '{}'::text[]),
			'options', COALESCE((SELECT jsonb_agg(jsonb_build_object('id', o.id, 'label', o.label, 'color', o.color, 'disabled', o.disabled, 'parentId', o.parent_id)
				ORDER BY o.position, o.id) FROM field_options o WHERE
				(o.tenant_id, o.project_id, o.type_id, o.field_id) = (f.tenant_id, f.project_id, f.type_id, f.id)
			), '[]'::jsonb)) ORDER BY f.position, f.id)
		FROM field_defs f WHERE (f.tenant_id, f.project_id, f.type_id) = (t.tenant_id, t.project_id, t.id)
	), '[]'::jsonb)
	FROM entity_types t WHERE t.tenant_id = $1 AND t.project_id = $2 ORDER BY t.position, t.id`, tenantID, projectID)
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, func(row platformdb.RowScanner) (entityTypeDef, error) {
		var result entityTypeDef
		var workflow, readGroups, visibilityRules, fields []byte
		if err := row.Scan(&result.ID, &result.IsTask, &result.Disabled, &workflow, &result.Visibility, &readGroups, &visibilityRules, &fields); err != nil {
			return entityTypeDef{}, err
		}
		if err := json.Unmarshal(fields, &result.Fields); err != nil {
			return entityTypeDef{}, err
		}
		result.Workflow, err = decodeWorkflow(workflow)
		if err != nil {
			return entityTypeDef{}, err
		}
		if err := json.Unmarshal(readGroups, &result.ReadGroupIDs); err != nil {
			return entityTypeDef{}, err
		}
		if len(result.ReadGroupIDs) == 0 {
			result.ReadGroupIDs = nil
		}
		if len(visibilityRules) != 0 {
			if err := json.Unmarshal(visibilityRules, &result.VisibilityRules); err != nil {
				return entityTypeDef{}, err
			}
			if len(result.VisibilityRules) == 0 {
				result.VisibilityRules = nil
			}
		}
		return result, nil
	})
}

func decodeWorkflow(raw []byte) (*workflowDef, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return &workflowDef{
			Statuses: []workflowStatus{
				{ID: "todo", Category: "todo"},
				{ID: "in_progress", Category: "in_progress"},
				{ID: "done", Category: "done"},
			},
		}, nil
	}
	var result workflowDef
	return &result, json.Unmarshal(raw, &result)
}

type viewCatalog struct {
	definition       *projectDefinition
	types            map[string]entityTypeDef
	members          map[string]bool
	businessLineIDs  map[string]bool
	workflowStatuses map[string]map[string]bool
	historical       map[string]map[string]bool
	boardHistorical  map[string]map[string]bool
	boardTypes       map[string]bool
}

func (catalog viewCatalog) boardCatalog() configengine.ViewCatalog {
	return configengine.ViewCatalog{WorkflowStatuses: catalog.workflowStatuses, BoardHistorical: catalog.boardHistorical, BoardTypes: catalog.boardTypes}
}

func readViewCatalog(ctx context.Context, access readAccess, views []viewsquery.SavedView) (viewCatalog, error) {
	tx, tenantID, projectID := access.tx, access.caller.Subject.TenantID(), access.projectID
	var types []entityTypeDef
	for _, view := range views {
		if view.TypeID == "" {
			continue
		}
		var err error
		types, err = loadProjectTypes(ctx, tx, tenantID, projectID)
		if err != nil {
			return viewCatalog{}, err
		}
		break
	}
	byType := indexBy(types, func(kind entityTypeDef) string { return kind.ID })
	var definition *projectDefinition
	for _, view := range views {
		kind, ok := byType[view.TypeID]
		needsStatus := ok && view.StatusID != "" && !workflowHasStatus(kind.Workflow, view.StatusID)
		needsCriteria := view.CriteriaAudience == projectViewCriteriaReaders && len(projectViewExplicitCriteria(view.ViewInput)) != 0
		if !needsStatus && !needsCriteria && !view.Board.HasLimits() && view.Mode != projectViewModeTree {
			continue
		}
		var revision int64
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(current_config_revision, 0) FROM projects
			WHERE tenant_id = $1 AND id = $2`, tenantID, projectID).Scan(&revision); err != nil {
			return viewCatalog{}, err
		}
		loaded, err := loadProjectDefinition(ctx, tx, tenantID, projectID, revision)
		if err != nil {
			return viewCatalog{}, err
		}
		definition = &loaded
		break
	}
	result := viewCatalog{definition: definition, types: byType, workflowStatuses: viewWorkflowStatuses(definition)}
	if !access.admin && definition != nil && slices.ContainsFunc(views, func(view viewsquery.SavedView) bool {
		return view.TypeID == "" && view.Board.HasLimits()
	}) {
		result.boardTypes = make(map[string]bool, len(definition.Types))
		for _, kind := range definition.Types {
			visible, err := access.matchesGroups(ctx, kind.ReadGroupIDs)
			if err != nil {
				return viewCatalog{}, err
			}
			result.boardTypes[kind.ID] = len(kind.ReadGroupIDs) == 0 || visible
		}
	}
	var withAssignee bool
	var lineIDs []string
	var unresolved []string
	var boardTypes []string
	for _, view := range views {
		withAssignee = withAssignee || view.AssigneeID != "" || len(view.Schedule.Assignees()) != 0
		if view.BusinessLineFilter != nil {
			lineIDs = append(lineIDs, view.BusinessLineFilter.LineIDs...)
		}
		kind, ok := result.types[view.TypeID]
		if ok && view.StatusID != "" && !workflowHasStatus(kind.Workflow, view.StatusID) && !result.workflowStatuses[view.TypeID][view.StatusID] {
			unresolved = append(unresolved, view.TypeID)
		}
		boardTypes = append(boardTypes, result.boardCatalog().BoardHistoryTypes(view.TypeID, view.Board)...)
	}
	if len(unresolved) > 0 {
		historical, err := historicalViewStatuses(ctx, access, unresolved, false)
		if err != nil {
			return viewCatalog{}, err
		}
		result.historical = historical
	}
	if len(boardTypes) > 0 {
		slices.Sort(boardTypes)
		historical, err := historicalViewStatuses(ctx, access, slices.Compact(boardTypes), true)
		if err != nil {
			return viewCatalog{}, err
		}
		result.boardHistorical = historical
	}
	if withAssignee {
		rows, err := tx.QueryContext(ctx, `SELECT member_id FROM project_members WHERE tenant_id = $1 AND project_id = $2`, tenantID, projectID)
		if err != nil {
			return viewCatalog{}, err
		}
		members, err := platformdb.ScanRows(rows, scanString)
		if err != nil {
			return viewCatalog{}, err
		}
		result.members = make(map[string]bool, len(members))
		for _, id := range members {
			result.members[id] = true
		}
	}
	if len(lineIDs) > 0 {
		rows, err := tx.QueryContext(ctx, `SELECT line.id FROM projects project JOIN space_business_lines line
			ON (line.tenant_id, line.space_id) = (project.tenant_id, project.space_id)
			WHERE (project.tenant_id, project.id) = ($1, $2) AND line.id = ANY($3::text[])`,
			tenantID, projectID, lineIDs)
		if err != nil {
			return viewCatalog{}, err
		}
		lines, err := platformdb.ScanRows(rows, scanString)
		if err != nil {
			return viewCatalog{}, err
		}
		result.businessLineIDs = make(map[string]bool, len(lines))
		for _, id := range lines {
			result.businessLineIDs[id] = true
		}
	}
	return result, nil
}

func viewWorkflowStatuses(definition *projectDefinition) map[string]map[string]bool {
	if definition == nil {
		return nil
	}
	workflows := indexBy(definition.Workflows, func(workflow projectWorkflowDef) string { return workflow.ID })
	result := make(map[string]map[string]bool, len(definition.Types))
	for _, kind := range definition.Types {
		statusIDs := map[string]bool{}
		for _, id := range kind.WorkflowIDs {
			for _, status := range workflows[id].Statuses {
				statusIDs[status.ID] = true
			}
		}
		result[kind.ID] = statusIDs
	}
	return result
}

func historicalViewStatuses(ctx context.Context, access readAccess, typeIDs []string, visibleOnly bool) (map[string]map[string]bool, error) {
	type statusRef struct{ typeID, statusID string }
	rows, err := access.tx.QueryContext(ctx, `SELECT DISTINCT pinned.type_id, status->>'id'
		FROM (
			SELECT DISTINCT r.type_id, r.flow_config_revision, r.flow_key FROM records r
			WHERE r.tenant_id = $1 AND r.project_id = $2 AND r.type_id = ANY($3::text[]) AND r.archived_at IS NULL
			AND (NOT $4::boolean OR `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(5), authzsql.Param(6), authzsql.Active)+`)
		) pinned
		JOIN project_record_flows actual ON (actual.tenant_id, actual.project_id, actual.config_revision, actual.type_id, actual.flow_key)
			= ($1, $2, pinned.flow_config_revision, pinned.type_id, pinned.flow_key)
		CROSS JOIN LATERAL jsonb_array_elements(actual.snapshot->'statuses') status`,
		access.caller.Subject.TenantID(), access.projectID, typeIDs, visibleOnly, access.memberID(), access.admin)
	if err != nil {
		return nil, err
	}
	items, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (statusRef, error) {
		var ref statusRef
		err := row.Scan(&ref.typeID, &ref.statusID)
		return ref, err
	})
	if err != nil {
		return nil, err
	}
	result := map[string]map[string]bool{}
	for _, item := range items {
		if result[item.typeID] == nil {
			result[item.typeID] = map[string]bool{}
		}
		result[item.typeID][item.statusID] = true
	}
	return result, nil
}

func workflowHasStatus(workflow *workflowDef, id string) bool {
	if workflow == nil {
		return false
	}
	for _, status := range workflow.Statuses {
		if status.ID == id {
			return true
		}
	}
	return false
}

// View settings projection and capability/revision derivation.
type viewSettingsProjection struct {
	access       readAccess
	catalog      viewCatalog
	readable     map[string]map[string]bool
	visibleTypes map[string]bool
	role         string
}

func newViewSettingsProjection(access readAccess, catalog viewCatalog, role string) viewSettingsProjection {
	access.admin = role == "admin"
	return viewSettingsProjection{
		access:       access,
		catalog:      catalog,
		readable:     make(map[string]map[string]bool),
		visibleTypes: make(map[string]bool),
		role:         role,
	}
}

func projectViewMetadata(ctx context.Context, access readAccess, role string, view *viewsquery.SavedView) error {
	catalog, err := readViewCatalog(ctx, access, []viewsquery.SavedView{*view})
	if err != nil {
		return err
	}
	return newViewSettingsProjection(access, catalog, role).metadata(ctx, view)
}

func (projection viewSettingsProjection) metadata(ctx context.Context, view *viewsquery.SavedView) error {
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
		view.Board = projection.catalog.boardCatalog().ProjectSavedViewBoard(view.Board, view.TypeID, fields)
		if view.Schedule != nil {
			schedule := *view.Schedule
			schedule.Columns = projectSavedViewFieldSettings(viewsquery.ViewInput{Columns: schedule.Columns}, fields, nil, nil).Columns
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
	if view.CanDelete && projection.access.caller.Subject.Kind() == authz.Member {
		view.LifecycleRevision = projectViewLifecycleRevision(projection.access.caller.Subject, projection.access.projectID, view.ID, false, view.Revision)
	}
	view.Stale = projection.catalog.validateSaved(*view) != nil
	if view.Mode == projectViewModeTree && view.Stale {
		view.CanQuery = false
	}
	revision, err := projectViewSettingsRevisionFor(projection.access, *view)
	view.SettingsRevision = revision
	return err
}

func (projection viewSettingsProjection) projectTreeSettings(ctx context.Context, view *viewsquery.SavedView) error {
	tree, err := resolveProjectTreeView(projection.catalog.definition, *view)
	if err != nil {
		view.TreeRevisionState = "stale"
		if view.Tree != nil && !projection.access.admin {
			settings := *view.Tree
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
	var schedule *viewsquery.ProjectViewScheduleSettings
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
		readableTypes, readableSprints, err := projection.readableFilterPropertyTargets(ctx, viewsquery.ViewInput{Filter: override.Filter})
		if err != nil {
			return err
		}
		projected := projectSavedViewFieldSettings(viewsquery.ViewInput{Filter: override.Filter, FormulaSort: override.FormulaSort, Columns: override.Columns}, fields, readableTypes, readableSprints)
		override.Filter, override.FormulaSort, override.Columns = projected.Filter, projected.FormulaSort, projected.Columns
		if override.Filter != nil || override.FormulaSort != nil || override.Columns != nil || override.Sort != "" {
			settings.Levels = append(settings.Levels, override)
		}
		if schedule != nil {
			level := number + 2
			if columns := view.Schedule.ColumnsForLevel(level); columns != nil {
				visibleCols := projectSavedViewFieldSettings(viewsquery.ViewInput{Columns: columns}, fields, nil, nil).Columns
				schedule.Levels = append(schedule.Levels, viewsquery.ProjectViewScheduleLevel{Level: level, Columns: visibleCols})
			}
		}
	}
	view.Tree = &settings
	view.Schedule = schedule
	return nil
}

func (projection viewSettingsProjection) treeLevelFields(ctx context.Context, typeID string) (map[string]bool, bool, error) {
	if projection.access.admin {
		return nil, true, nil
	}
	visible, cached := projection.visibleTypes[typeID]
	if !cached {
		kind, exists := projection.catalog.types[typeID]
		visible = exists && len(kind.ReadGroupIDs) == 0
		if exists && !visible {
			var err error
			visible, err = projection.access.matchesGroups(ctx, kind.ReadGroupIDs)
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

func (projection viewSettingsProjection) readableFields(ctx context.Context, typeID string) (map[string]bool, error) {
	if cached, exists := projection.readable[typeID]; exists {
		return cached, nil
	}
	fields := indexBy(projection.catalog.types[typeID].Fields, func(field fieldDef) string { return field.ID })
	readable := make(map[string]bool, len(fields))
	for id, field := range fields {
		ok, err := projection.access.allowsUnscopedFieldRead(ctx, field)
		if err != nil {
			return nil, err
		}
		readable[id] = ok
	}
	canRead := formulaReadabilityWithRollups(fields, func(id string) bool { return readable[id] },
		func(formulaRollupRef) bool { return false })
	visible := make(map[string]bool, len(readable))
	for id := range readable {
		if canRead(id) {
			visible[id] = true
		}
	}
	projection.readable[typeID] = visible
	return visible, nil
}

func (projection viewSettingsProjection) readableFilterPropertyTargets(ctx context.Context, input viewsquery.ViewInput) (map[string]bool, map[string]bool, error) {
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
			projection.access.caller.Subject.TenantID(), projection.access.projectID, typeIDs, projection.access.memberID())
		if err != nil {
			return nil, nil, err
		}
		visible, err := platformdb.ScanRows(rows, scanString)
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
			projection.access.caller.Subject.TenantID(), projection.access.projectID, sprintIDs, projection.access.memberID())
		if err != nil {
			return nil, nil, err
		}
		visible, err := platformdb.ScanRows(rows, scanString)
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

func projectSavedViewFieldSettings(input viewsquery.ViewInput, fields, readableTypes, readableSprints map[string]bool) viewsquery.ViewInput {
	input.Filter = configengine.ProjectSavedViewFilter(input.Filter, fields, readableTypes, readableSprints)
	input.QuickFilters = configengine.ProjectSavedViewQuickFilters(input.QuickFilters, fields, readableTypes, readableSprints)
	if input.FormulaSort != nil && !fields[input.FormulaSort.FieldID] {
		input.FormulaSort = nil
	}
	input.FieldSorts = readableFieldSorts(input.FieldSorts, fields)
	if input.GroupFieldID != "" && !fields[input.GroupFieldID] {
		input.GroupFieldID = ""
	}
	if id := input.GroupBy.Field(); id != "" && !fields[id] {
		input.GroupBy = nil
	}
	if input.Columns != nil {
		columns := slices.DeleteFunc(slices.Clone(*input.Columns), func(id string) bool {
			return !projectViewSystemColumn(id) && !fields[id]
		})
		input.Columns = &columns
	}
	return input
}

func readableFieldSorts(sorts []viewsquery.RecordFieldSort, fields map[string]bool) []viewsquery.RecordFieldSort {
	return slices.DeleteFunc(slices.Clone(sorts), func(sort viewsquery.RecordFieldSort) bool {
		return sort.FieldID != "" && !fields[sort.FieldID]
	})
}

func projectViewSystemColumn(id string) bool {
	switch id {
	case "__status", "__assignees", "__schedule", "__type":
		return true
	default:
		return false
	}
}

func applyProjectViewCapabilities(view *viewsquery.SavedView, projectRole string) {
	view.CanQuery = projectViewMayQuery(*view, projectRole == "admin")
	admin := projectRole == "admin"
	private := view.Visibility == "private"
	view.CanEdit = private || admin || view.MemberGrantRole == viewAccessCollaborator
	view.CanDelete = private || admin
	view.CanManageAccess = !private && admin
	if private {
		view.AccessMode = ""
	}
}

func projectViewMayQuery(view viewsquery.SavedView, directAdmin bool) bool {
	switch view.Visibility {
	case "private":
		return view.CriteriaAudience == ""
	case "shared":
		return view.CriteriaAudience == projectViewCriteriaReaders ||
			(view.CriteriaAudience == projectViewCriteriaAdmins && directAdmin)
	default:
		return false
	}
}

func projectViewLifecycleRevision(subject authz.Subject, projectID, viewID string, deleted bool, rowRevision int64) viewsquery.ProjectViewLifecycleRevision {
	scope := strings.Join([]string{"project-view-lifecycle:v1", subject.TenantID(), projectID, subject.MemberID(), viewID,
		strconv.FormatBool(deleted), strconv.FormatInt(rowRevision, 10)}, "\x00")
	sum := sha256.Sum256([]byte(scope))
	return viewsquery.ProjectViewLifecycleRevision(hex.EncodeToString(sum[:]))
}

func projectViewSettingsRevisionFor(access readAccess, view viewsquery.SavedView) (viewsquery.ProjectViewSettingsRevision, error) {
	input := view.ViewInput
	input.Revision = 0
	scope := struct {
		TenantID, MemberID, ProjectID, ViewID, AccessMode string
		AppID, InstallationID                             string `json:",omitempty"`
		ActiveGeneration                                  int64
		CanEdit, CanManageAccess                          bool
		TreeState                                         string `json:",omitempty"`
		Settings                                          viewsquery.ViewInput
	}{
		TenantID:         access.caller.Subject.TenantID(),
		MemberID:         access.memberID(),
		ProjectID:        access.projectID,
		ViewID:           view.ID,
		AccessMode:       view.AccessMode,
		ActiveGeneration: view.ActiveGeneration,
		CanEdit:          view.CanEdit,
		AppID:            access.caller.Subject.ApplicationID(),
		InstallationID:   access.caller.Subject.InstallationID(),
		CanManageAccess:  view.CanManageAccess,
		TreeState:        view.TreeRevisionState,
		Settings:         input,
	}
	raw, err := json.Marshal(scope)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(append([]byte("project-view-settings:v1\x00"), raw...))
	return viewsquery.ProjectViewSettingsRevision(hex.EncodeToString(sum[:])), nil
}

func projectViewMembershipMetadata(ctx context.Context, access readAccess, view *viewsquery.SavedView) error {
	if view.Scope != viewScopeFixed || !view.CanEdit {
		return nil
	}
	revision, err := projectViewMembershipRevision(ctx, access, *view)
	if err != nil {
		return err
	}
	view.MembershipRevision = revision
	if access.admin {
		allowed, err := isTenantAdmin(ctx, access.tx, access.caller.Subject)
		if err != nil {
			return err
		}
		view.CanAddFixedMembers = allowed
	}
	return nil
}

func projectViewMembershipRevision(ctx context.Context, access readAccess, view viewsquery.SavedView) (viewsquery.ProjectViewMembershipRevision, error) {
	members, err := projectViewVisibleFixedMembers(ctx, access, view, authzsql.NotDeleted, true)
	if err != nil {
		return "", err
	}
	var rowRevision int64
	if access.admin {
		rowRevision = view.Revision
	}
	payload, err := json.Marshal(struct {
		Settings    viewsquery.ProjectViewSettingsRevision
		Members     json.RawMessage
		RowRevision int64 `json:",omitempty"`
	}{view.SettingsRevision, members, rowRevision})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(append([]byte("project-view-membership:v1\x00"), payload...))
	return viewsquery.ProjectViewMembershipRevision(hex.EncodeToString(sum[:])), nil
}

func projectViewReadRevision(ctx context.Context, access readAccess, view viewsquery.SavedView) (viewsquery.ProjectViewReadRevision, error) {
	return projectedViewReadRevision(ctx, access, &view)
}

func projectedViewReadRevision(ctx context.Context, access readAccess, view *viewsquery.SavedView) (viewsquery.ProjectViewReadRevision, error) {
	if view.ID == "" {
		return "", nil
	}
	role := "viewer"
	if access.admin {
		role = "admin"
	}
	if err := projectViewMetadata(ctx, access, role, view); err != nil {
		return "", err
	}
	var members json.RawMessage
	if view.Scope == viewScopeFixed {
		var err error
		members, err = projectViewVisibleFixedMembers(ctx, access, *view, authzsql.Active, false)
		if err != nil {
			return "", err
		}
	}
	raw, err := json.Marshal(struct {
		Settings viewsquery.ProjectViewSettingsRevision
		Members  json.RawMessage
	}{view.SettingsRevision, members})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(append([]byte("project-view-read:v1\x00"), raw...))
	return viewsquery.ProjectViewReadRevision(hex.EncodeToString(sum[:])), nil
}

func projectViewVisibleFixedMembers(ctx context.Context, access readAccess, view viewsquery.SavedView, lifecycle authzsql.Lifecycle,
	bindEdgeIdentity bool,
) (json.RawMessage, error) {
	var members json.RawMessage
	var err error
	if lifecycle == authzsql.Active {
		query := `SELECT COALESCE(jsonb_agg(
			CASE WHEN $7::boolean THEN jsonb_build_array(r.id,member.binding_stamp) ELSE to_jsonb(r.id) END
			ORDER BY r.id),'[]'::jsonb)
			FROM project_view_records member JOIN records r
				ON (r.tenant_id,r.project_id,r.id)=(member.tenant_id,member.project_id,member.record_id)
			WHERE (member.tenant_id,member.project_id,member.view_id)=($1,$2,$3)
				AND r.type_id=$4 AND ` + authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(5), authzsql.Param(6), authzsql.Active)
		err = access.tx.QueryRowContext(ctx, query,
			access.caller.Subject.TenantID(), access.projectID, view.ID, view.TypeID, access.memberID(), access.admin, bindEdgeIdentity).Scan(&members)
	} else {
		query := `SELECT COALESCE(jsonb_agg(
			CASE WHEN $7::boolean THEN jsonb_build_array(r.id,member.binding_stamp) ELSE to_jsonb(r.id) END
			ORDER BY r.id),'[]'::jsonb)
			FROM project_view_records member JOIN records r
				ON (r.tenant_id,r.project_id,r.id)=(member.tenant_id,member.project_id,member.record_id)
			WHERE (member.tenant_id,member.project_id,member.view_id)=($1,$2,$3)
				AND r.type_id=$4 AND ` + authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(5), authzsql.Param(6), authzsql.NotDeleted)
		err = access.tx.QueryRowContext(ctx, query,
			access.caller.Subject.TenantID(), access.projectID, view.ID, view.TypeID, access.memberID(), access.admin, bindEdgeIdentity).Scan(&members)
	}
	return members, err
}

func normalizeProjectViewColumns(input *[]string) (*[]string, error) {
	if input == nil {
		return nil, nil
	}
	if !validDefinitionIDs(*input, 84) {
		return nil, errs.Invalid("invalid_view_columns", "显示列最多 84 项，标识须有效且不重复")
	}
	columns := sliceOrEmpty(*input)
	return &columns, nil
}

func normalizeProjectTreeViewSettings(settings *viewsquery.ProjectTreeViewSettings, rootFormulaSort *viewsquery.RecordFormulaSort) (*viewsquery.ProjectTreeViewSettings, error) {
	if settings == nil {
		return nil, nil
	}
	if !configIdentifier.MatchString(settings.TreeID) || settings.Depth < 1 || settings.Depth > maxProjectHierarchyTreeLevels+1 {
		return nil, errs.Invalid("invalid_tree_view_settings", "树形视图须选择层级树并显示 1 至 10 层")
	}
	if !validProjectTreeViewSort(settings.RootSort, rootFormulaSort) {
		return nil, errs.Invalid("invalid_tree_view_sort", "根层的常规排序和公式排序只能选择一种")
	}
	if len(settings.Levels) > settings.Depth-1 {
		return nil, errs.Invalid("invalid_tree_view_level", "子层设置必须位于已选择的显示层级内")
	}
	result := *settings
	result.Levels = slices.Clone(settings.Levels)
	seen := make(map[int]bool, len(result.Levels))
	for i := range result.Levels {
		level := &result.Levels[i]
		if level.Level < 2 || level.Level > settings.Depth || seen[level.Level] {
			return nil, errs.Invalid("invalid_tree_view_level", "子层设置必须引用不重复的已显示子层")
		}
		seen[level.Level] = true
		if !validProjectTreeViewSort(level.Sort, level.FormulaSort) {
			return nil, errs.Invalid("invalid_tree_view_sort", "子层的常规排序和公式排序只能选择一种")
		}
		if err := configengine.NormalizeRecordFormulaSort(level.FormulaSort); err != nil {
			return nil, err
		}
		var err error
		level.Filter, err = configengine.NormalizeRecordQueryFilterForRead(level.Filter)
		if err != nil {
			return nil, err
		}
		level.Columns, err = normalizeProjectViewColumns(level.Columns)
		if err != nil {
			return nil, err
		}
	}
	slices.SortFunc(result.Levels, func(left, right viewsquery.ProjectTreeViewLevel) int { return cmp.Compare(left.Level, right.Level) })
	return &result, nil
}

func validProjectTreeViewSort(sort string, formulaSort *viewsquery.RecordFormulaSort) bool {
	switch sort {
	case "":
		return true
	case recordQueryCreatedDesc, recordQueryCreatedAsc, recordQueryTitleAsc, recordQueryTitleDesc:
		return formulaSort == nil
	default:
		return false
	}
}

func normalizeProjectViewScheduleSettings(settings *viewsquery.ProjectViewScheduleSettings, mode string) (*viewsquery.ProjectViewScheduleSettings, error) {
	if settings == nil {
		return nil, nil
	}
	if mode != "list" && mode != projectViewModeTree || mode != projectViewModeTree && len(settings.Levels) != 0 {
		return nil, errs.Invalid("invalid_view_schedule", "只有列表和树形视图可配置排期显示，只有树形视图可按层配置")
	}
	if len(settings.Levels) > maxProjectHierarchyTreeLevels {
		return nil, invalidViewScheduleLevel()
	}
	switch settings.Layout {
	case "", "table", "gantt", "calendar":
	default:
		return nil, errs.Invalid("invalid_view_schedule", "布局须为 table、gantt 或 calendar")
	}
	if calendar := settings.Calendar; calendar != nil && (!configIdentifier.MatchString(calendar.StartFieldID) ||
		calendar.EndFieldID == calendar.StartFieldID || calendar.EndFieldID != "" && !configIdentifier.MatchString(calendar.EndFieldID)) {
		return nil, invalidViewCalendar()
	}
	if err := configengine.CheckScheduleAppearance(settings.Zoom, settings.ColorBy); err != nil {
		return nil, err
	}
	result := *settings
	var err error
	result.Columns, err = normalizeProjectViewColumns(settings.Columns)
	if err != nil {
		return nil, err
	}
	result.Levels = slices.Clone(settings.Levels)
	seen := make(map[int]bool, len(result.Levels))
	for i := range result.Levels {
		level := &result.Levels[i]
		if level.Level < 2 || level.Level > maxProjectHierarchyTreeLevels+1 || seen[level.Level] || level.Columns == nil {
			return nil, invalidViewScheduleLevel()
		}
		seen[level.Level] = true
		level.Columns, err = normalizeProjectViewColumns(level.Columns)
		if err != nil {
			return nil, err
		}
	}
	slices.SortFunc(result.Levels, func(a, b viewsquery.ProjectViewScheduleLevel) int { return cmp.Compare(a.Level, b.Level) })
	result.NodeFilter, err = normalizeProjectViewScheduleNodeFilter(settings.NodeFilter)
	return &result, err
}

func normalizeProjectViewScheduleNodeFilter(filter *viewsquery.ProjectViewScheduleNodeFilter) (*viewsquery.ProjectViewScheduleNodeFilter, error) {
	if filter == nil {
		return nil, nil
	}
	result := *filter
	result.Name = strings.TrimSpace(result.Name)
	if result.Name != "" && !configText(result.Name, 120) || !validDefinitionIDs(result.AssigneeIDs, maxProjectViewScheduleAssignees) ||
		!validDefinitionIDs(result.Statuses, 5) || slices.ContainsFunc(result.Statuses, func(status string) bool {
		return status != nodeInactive && status != nodeWaiting && status != nodeActive && status != nodeCompleted && status != nodeSkipped
	}) {
		return nil, errs.Invalid("invalid_view_schedule_node_filter", "节点筛选须使用有效节点名称、状态及不重复的成员标识")
	}
	if result.ScheduleRequired == nil && result.Scheduled == nil && result.Name == "" && len(result.Statuses)+len(result.AssigneeIDs) == 0 {
		return nil, nil
	}
	result.Statuses = slices.Sorted(slices.Values(result.Statuses))
	result.AssigneeIDs = slices.Sorted(slices.Values(result.AssigneeIDs))
	return &result, nil
}

func invalidViewCalendar() error {
	return errs.Invalid("invalid_view_schedule_calendar", "日历须使用所选工作项类型的一个日期区间字段，或一至两个日期字段")
}

func invalidViewScheduleLevel() error {
	return errs.Invalid("invalid_view_schedule_level", "每组排期列须引用一个不重复的已显示子层")
}

func projectTreeViewDefinition(definition *projectDefinition, input viewsquery.ViewInput) (hierarchyTree, string, error) {
	settings := input.Tree
	if definition == nil || settings == nil || input.Scope == viewScopeFixed || settings.Depth < 1 {
		return hierarchyTree{}, "", errs.Invalid("invalid_tree_view_reference", "树形视图须使用条件范围并选择有效的层级树")
	}
	index := slices.IndexFunc(definition.HierarchyTrees, func(tree hierarchyTree) bool { return tree.ID == settings.TreeID })
	if index < 0 {
		return hierarchyTree{}, "", errs.Invalid("invalid_tree_view_reference", "所选层级树不存在")
	}
	tree := definition.HierarchyTrees[index]
	if tree.RootTypeID != input.TypeID || settings.Depth-1 > len(tree.Levels) {
		return hierarchyTree{}, "", errs.Invalid("invalid_tree_view_reference", "所选层级树须与视图根类型和显示深度相符")
	}
	tree.Levels = tree.Levels[:settings.Depth-1]
	binding, err := configengine.ProjectTreeBinding(tree)
	return tree, binding, err
}

func resolveProjectTreeView(definition *projectDefinition, view viewsquery.SavedView) (hierarchyTree, error) {
	tree, binding, err := projectTreeViewDefinition(definition, view.ViewInput)
	if err != nil || binding != view.TreeBinding {
		return hierarchyTree{}, errs.Conflict("stale_tree_view", "视图使用的层级结构已变化，请重新配置")
	}
	return tree, nil
}

func projectTreeLevelType(tree hierarchyTree, number int) string {
	if number == 1 {
		return tree.RootTypeID
	}
	if number < 2 || number-2 >= len(tree.Levels) {
		return ""
	}
	return tree.Levels[number-2].TypeID
}

func (catalog viewCatalog) validateSaved(view viewsquery.SavedView) error {
	input := view.ViewInput
	var fields map[string]fieldDef
	if input.TypeID != "" {
		kind, ok := catalog.types[input.TypeID]
		if !ok {
			return errs.Invalid("unknown_view_type", "请选择当前项目的工作项类型")
		}
		fields = indexBy(kind.Fields, func(field fieldDef) string { return field.ID })
		if input.StatusID != "" && !workflowHasStatus(kind.Workflow, input.StatusID) &&
			!catalog.workflowStatuses[input.TypeID][input.StatusID] && !catalog.historical[input.TypeID][input.StatusID] {
			return errs.Invalid("unknown_view_status", "请选择该工作项类型中的状态")
		}
	} else if input.StatusID != "" && input.StatusID != "todo" && input.StatusID != "in_progress" && input.StatusID != "done" {
		return errs.Invalid("unknown_view_status", "全部工作项视图请使用状态分类")
	}
	if input.AssigneeID != "" && !catalog.members[input.AssigneeID] {
		return errs.Invalid("unknown_view_assignee", "请选择当前项目的执行人员")
	}
	if input.BusinessLineFilter != nil && slices.ContainsFunc(input.BusinessLineFilter.LineIDs, func(id string) bool {
		return !catalog.businessLineIDs[id]
	}) {
		return errs.Invalid("unknown_view_business_line", "请选择项目所在空间中的业务线")
	}
	if input.GroupFieldID != "" && fields[input.GroupFieldID].Kind != "select" {
		return errs.Invalid("unknown_view_group", "视图分组须使用根类型的单选字段")
	}
	group := fields[input.GroupBy.Field()]
	if err := configengine.ValidateViewGroupBy(input.GroupBy, group.Kind, group.Formula != nil); err != nil {
		return err
	}
	if input.Board != nil {
		field := fields[input.Board.SwimlaneFieldID()]
		options := make(map[string]string)
		for _, option := range field.Options {
			if option.ParentID != "" {
				options[option.ID] = option.ParentID
			}
		}
		settings := configengine.ViewInput{Mode: input.Mode, TypeID: input.TypeID, GroupFieldID: input.GroupFieldID, GroupBy: input.GroupBy, Board: input.Board}
		if err := catalog.boardCatalog().ValidateBoard(settings, configengine.RecordFilterField{Kind: field.Kind, Formula: field.Formula != nil, OptionParents: options}); err != nil {
			return err
		}
	}
	if err := validateViewColumns(input.Columns, fields); err != nil {
		return err
	}
	if err := validateViewFieldCriteria(input, fields); err != nil {
		return err
	}
	if err := catalog.validateCriteriaAudience(input); err != nil {
		return err
	}
	if input.Mode != projectViewModeTree {
		return catalog.validateSchedule(input.Schedule, hierarchyTree{}, fields)
	}
	if input.Tree != nil && !validProjectTreeViewSort(input.Tree.RootSort, input.FormulaSort) {
		return errs.Invalid("invalid_tree_view_sort", "根层的常规排序和公式排序只能选择一种")
	}
	tree, err := resolveProjectTreeView(catalog.definition, view)
	if err != nil {
		return err
	}
	if err := catalog.validateTreeLevels(tree, input.Tree); err != nil {
		return err
	}
	if err := catalog.validateSchedule(input.Schedule, tree, fields); err != nil {
		return err
	}
	return catalog.validateTreeCriteriaAudience(tree, input)
}

func (catalog viewCatalog) validateSchedule(settings *viewsquery.ProjectViewScheduleSettings, tree hierarchyTree, rootFields map[string]fieldDef) error {
	if settings == nil {
		return nil
	}
	if err := validateViewColumns(settings.Columns, rootFields); err != nil {
		return err
	}
	if calendar := settings.Calendar; calendar != nil {
		start := rootFields[calendar.StartFieldID].Kind
		if start != "date" && (start != "date_range" || calendar.EndFieldID != "") ||
			calendar.EndFieldID != "" && rootFields[calendar.EndFieldID].Kind != "date" {
			return invalidViewCalendar()
		}
	}
	color := rootFields[settings.ColorBy.Field()]
	if err := configengine.ValidateScheduleColor(settings.ColorBy, color.Kind, color.Formula != nil); err != nil {
		return err
	}
	for _, id := range settings.Assignees() {
		if !catalog.members[id] {
			return errs.Invalid("unknown_view_schedule_assignee", "请选择当前项目的节点负责人")
		}
	}
	for _, level := range settings.Levels {
		kind, exists := catalog.types[projectTreeLevelType(tree, level.Level)]
		if !exists || level.Level > len(tree.Levels)+1 {
			return invalidViewScheduleLevel()
		}
		if err := validateViewColumns(level.Columns, indexBy(kind.Fields, func(field fieldDef) string { return field.ID })); err != nil {
			return err
		}
	}
	return nil
}

func (catalog viewCatalog) validateTreeCriteriaAudience(tree hierarchyTree, input viewsquery.ViewInput) error {
	for _, level := range input.Tree.Levels {
		criteria := viewsquery.ViewInput{
			TypeID:           projectTreeLevelType(tree, level.Level),
			Visibility:       input.Visibility,
			CriteriaAudience: input.CriteriaAudience,
			Filter:           level.Filter,
			FormulaSort:      level.FormulaSort,
		}
		if err := catalog.validateCriteriaAudience(criteria); err != nil {
			return err
		}
	}
	return nil
}

func (catalog viewCatalog) validateTreeLevels(tree hierarchyTree, settings *viewsquery.ProjectTreeViewSettings) error {
	for _, level := range settings.Levels {
		typeID := projectTreeLevelType(tree, level.Level)
		kind, exists := catalog.types[typeID]
		if !exists {
			return errs.Invalid("invalid_tree_view_level", "子层须引用当前项目的工作项类型")
		}
		fields := indexBy(kind.Fields, func(field fieldDef) string { return field.ID })
		if err := validateViewColumns(level.Columns, fields); err != nil {
			return err
		}
		if err := validateViewFieldCriteria(viewsquery.ViewInput{TypeID: typeID, Filter: level.Filter, FormulaSort: level.FormulaSort}, fields); err != nil {
			return err
		}
	}
	return nil
}

func validateViewColumns(columns *[]string, fields map[string]fieldDef) error {
	if columns == nil {
		return nil
	}
	for _, id := range *columns {
		if !projectViewSystemColumn(id) && fields[id].ID == "" {
			return errs.Invalid("unknown_view_column", "显示列必须属于所选工作项类型")
		}
	}
	return nil
}

func validateViewFieldCriteria(input viewsquery.ViewInput, fields map[string]fieldDef) error {
	if input.TypeID == "" {
		if input.Filter != nil && len(configengine.CollectRecordFilterFields(*input.Filter, nil)) != 0 {
			return errs.Invalid("record_filter_requires_type", "按字段筛选时请为视图选择一个工作项类型")
		}
		for _, quickFilter := range input.QuickFilters {
			if quickFilter.Filter != nil && len(configengine.CollectRecordFilterFields(*quickFilter.Filter, nil)) != 0 {
				return errs.Invalid("record_filter_requires_type", "按字段筛选时请为视图选择一个工作项类型")
			}
		}
		if input.FormulaSort != nil {
			return errs.Invalid("record_formula_sort_requires_type", "按公式排序时请为视图选择一个工作项类型")
		}
	}
	filter, err := configengine.NormalizeRecordQueryFilterForRead(input.Filter)
	if err != nil {
		return err
	}
	input.Filter = filter
	input.QuickFilters, err = configengine.NormalizeViewQuickFilters(input.QuickFilters)
	if err != nil {
		return err
	}
	if err := configengine.NormalizeRecordFormulaSort(input.FormulaSort); err != nil {
		return err
	}
	if input.FieldSorts, err = configengine.NormalizeViewFieldSorts(configengine.ViewInput{TypeID: input.TypeID, Mode: input.Mode,
		FormulaSort: input.FormulaSort, FieldSorts: input.FieldSorts}); err != nil {
		return err
	}
	if sort := input.FormulaSort; sort != nil {
		field := fields[sort.FieldID]
		if field.Kind != formulaFieldKind || field.Formula == nil || !isFormulaResultKind(field.Formula.ResultKind) {
			return errs.Invalid("invalid_record_formula_sort", "排序字段须为当前工作项类型的公式字段")
		}
	}
	ids := configengine.RecordFieldSortFields(input.FieldSorts)
	if input.Filter != nil {
		ids = configengine.CollectRecordFilterFields(*input.Filter, ids)
	}
	for _, quickFilter := range input.QuickFilters {
		if quickFilter.Filter != nil {
			ids = configengine.CollectRecordFilterFields(*quickFilter.Filter, ids)
		}
	}
	if len(ids) == 0 && input.Filter == nil && len(input.QuickFilters) == 0 {
		return nil
	}
	filterFields := make(map[string]configengine.RecordFilterField, len(ids))
	configengine.AllowRecordFilterProperties(filterFields, "")
	for _, id := range ids {
		field, exists := fields[id]
		if !exists {
			continue
		}
		definition := configengine.RecordFilterField{Kind: field.Kind, Formula: field.Kind == formulaFieldKind}
		if definition.Formula && field.Formula != nil && isFormulaResultKind(field.Formula.ResultKind) {
			definition.Kind = field.Formula.ResultKind
		}
		for _, option := range field.Options {
			definition.Options = append(definition.Options, option.ID)
			if option.ParentID != "" {
				if definition.OptionParents == nil {
					definition.OptionParents = make(map[string]string)
				}
				definition.OptionParents[option.ID] = option.ParentID
			}
		}
		filterFields[id] = definition
	}
	if err := configengine.ValidateRecordFieldSorts(input.FieldSorts, filterFields); err != nil {
		return err
	}
	if input.Filter != nil {
		if err := configengine.ValidateRecordFilter(*input.Filter, filterFields); err != nil {
			return err
		}
	}
	for _, quickFilter := range input.QuickFilters {
		if err := configengine.ValidateRecordFilter(*quickFilter.Filter, filterFields); err != nil {
			return err
		}
	}
	return nil
}

func validProjectViewCriteriaAudience(input viewsquery.ViewInput) bool {
	switch input.Visibility {
	case "private":
		return input.CriteriaAudience == ""
	case "shared":
		return input.CriteriaAudience == projectViewCriteriaReaders || input.CriteriaAudience == projectViewCriteriaAdmins
	default:
		return false
	}
}

func projectViewExplicitCriteria(input viewsquery.ViewInput) []string {
	var ids []string
	if input.Filter != nil {
		ids = configengine.CollectRecordFilterFields(*input.Filter, ids)
	}
	for _, quickFilter := range input.QuickFilters {
		if quickFilter.Filter != nil {
			ids = configengine.CollectRecordFilterFields(*quickFilter.Filter, ids)
		}
	}
	if input.FormulaSort != nil {
		ids = append(ids, input.FormulaSort.FieldID)
	}
	ids = append(ids, configengine.RecordFieldSortFields(input.FieldSorts)...)
	if input.GroupFieldID != "" {
		ids = append(ids, input.GroupFieldID)
	}
	if id := input.GroupBy.Field(); id != "" {
		ids = append(ids, id)
	}
	if id := input.Board.SwimlaneFieldID(); id != "" {
		ids = append(ids, id)
	}
	return ids
}

func (catalog viewCatalog) validateCriteriaAudience(input viewsquery.ViewInput) error {
	if input.Visibility != "shared" {
		return nil
	}
	if !validProjectViewCriteriaAudience(input) {
		return errs.Invalid("invalid_project_view_criteria_audience", "请选择有效的共享视图查询范围")
	}
	ids := projectViewExplicitCriteria(input)
	if input.CriteriaAudience != projectViewCriteriaReaders || len(ids) == 0 {
		return nil
	}
	readable := catalog.sharedCriteriaReadability(input.TypeID)
	if slices.ContainsFunc(ids, func(id string) bool { return !readable(id) }) {
		return errs.Invalid("project_view_criteria_audience_conflict", "共享视图查询使用的字段及依赖必须对视图读者可读")
	}
	return nil
}

func (catalog viewCatalog) sharedCriteriaReadability(typeID string) func(string) bool {
	fields := indexBy(catalog.types[typeID].Fields, func(field fieldDef) string { return field.ID })
	rollups := catalog.sharedCriteriaRollups(typeID)
	return formulaReadabilityWithRollups(fields, func(id string) bool {
		return !fields[id].hasReadRestrictions()
	}, func(ref formulaRollupRef) bool { return rollups[ref.ID] })
}

func (catalog viewCatalog) sharedCriteriaRollups(sourceTypeID string) map[string]bool {
	if catalog.definition == nil || len(catalog.definition.Rollups) == 0 {
		return nil
	}
	types := make(map[string]projectWorkItemTypeDef, len(catalog.definition.Types))
	for _, kind := range catalog.definition.Types {
		if resolved, found := catalog.types[kind.ID]; found && entityTypeUnrestricted(resolved) {
			types[kind.ID] = kind
		}
	}
	relations := indexBy(catalog.definition.Relations, func(relation relationDef) string { return relation.ID })
	readable := make(map[string]bool)
	for _, rollup := range catalog.definition.Rollups {
		if rollup.SourceTypeID != sourceTypeID {
			continue
		}
		terminals, err := rollupTerminalTypes(rollup, types, relations)
		if err != nil || slices.ContainsFunc(rollup.Path, func(hop projectRollupHop) bool {
			if hop.Kind == rollupDescendantsHop {
				return false
			}
			relation := relations[hop.RelationID]
			return hop.Kind == rollupChildrenHop || !catalog.publicCriteriaField(relation.TargetTypeID, relation.TargetFieldID)
		}) {
			continue
		}
		readable[rollup.ID] = true
		for terminal := range terminals {
			if !catalog.publicCriteriaField(terminal, rollup.FieldID) {
				readable[rollup.ID] = false
				break
			}
		}
	}
	return readable
}

func (catalog viewCatalog) publicCriteriaField(typeID, fieldID string) bool {
	if fieldID == "" {
		return true
	}
	return slices.ContainsFunc(catalog.types[typeID].Fields, func(field fieldDef) bool {
		return field.ID == fieldID && !field.hasReadRestrictions()
	})
}

func rollupTerminalTypes(rollup projectRollup, types map[string]projectWorkItemTypeDef, relations map[string]relationDef) (map[string]bool, error) {
	if types[rollup.SourceTypeID].ID == "" {
		return nil, errs.Invalid("invalid_project_rollup_path", "汇总起始工作项类型不存在")
	}
	current := map[string]bool{rollup.SourceTypeID: true}
	for _, hop := range rollup.Path {
		switch hop.Kind {
		case rollupChildrenHop:
			if !types[hop.TypeID].IsTask {
				return nil, errs.Invalid("invalid_project_rollup_path", "子任务路径的目标须为已定义的子任务类型")
			}
			current = map[string]bool{hop.TypeID: true}
		case rollupDescendantsHop:
			var err error
			current, err = rollupDescendantTypes(current, hop.RelationIDs, types, relations)
			if err != nil {
				return nil, err
			}
		default:
			relation := relations[hop.RelationID]
			from, to := relation.SourceTypeID, relation.TargetTypeID
			if hop.Direction == rollupReverse {
				from, to = to, from
			}
			if relation.ID == "" || !current[from] || types[to].ID == "" {
				return nil, errs.Invalid("invalid_project_rollup_path", "汇总路径须使用已定义的关系，且前后类型连续")
			}
			current = map[string]bool{to: true}
		}
	}
	return current, nil
}

func rollupDescendantTypes(start map[string]bool, relationIDs []string, types map[string]projectWorkItemTypeDef, relations map[string]relationDef) (map[string]bool, error) {
	bySource := make(map[string][]relationDef)
	for _, id := range relationIDs {
		relation := relations[id]
		source, target := types[relation.SourceTypeID], types[relation.TargetTypeID]
		if relation.ID == "" || !relation.Hierarchy || source.ID == "" || source.Disabled || target.ID == "" || target.Disabled {
			return nil, errs.Invalid("invalid_project_rollup_path", "后代路径只能引用连接已启用工作项类型的层级关系")
		}
		bySource[source.ID] = append(bySource[source.ID], relation)
	}
	terminal := make(map[string]bool)
	reachedRelations := make(map[string]bool)
	frontier := start
	for depth := 0; depth < maxRecordHierarchyDepth && len(frontier) != 0; depth++ {
		next := make(map[string]bool)
		for source := range frontier {
			for _, relation := range bySource[source] {
				reachedRelations[relation.ID] = true
				target := relation.TargetTypeID
				if !terminal[target] {
					terminal[target] = true
					next[target] = true
				}
			}
		}
		frontier = next
	}
	if len(terminal) == 0 || len(reachedRelations) != len(relationIDs) {
		return nil, errs.Invalid("invalid_project_rollup_path", "后代路径的全部关系须能从前一跳在 10 层深度内到达")
	}
	return terminal, nil
}
