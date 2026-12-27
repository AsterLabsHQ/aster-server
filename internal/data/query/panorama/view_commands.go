package panorama

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	panoramaquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/panorama"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzread"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	viewstx "github.com/AsterLabsHQ/aster-server/internal/data/tx/views"
)

type (
	PanoramaViewInput                = viewsmodel.PanoramaViewInput
	PanoramaViewEditInput            = viewsmodel.PanoramaViewEditInput
	PanoramaView                     = viewsmodel.PanoramaView
	PanoramaViewSource               = viewsmodel.PanoramaViewSource
	PanoramaViewColumn               = viewsmodel.PanoramaViewColumn
	PanoramaViewColumnMapping        = viewsmodel.PanoramaViewColumnMapping
	PanoramaViewOperations           = viewsmodel.PanoramaViewOperations
	PanoramaSettingsRevision         = viewsmodel.PanoramaSettingsRevision
	PanoramaWorkloadTimelineDefaults = viewsmodel.PanoramaWorkloadTimelineDefaults
)

func ViewCommands(checkRecords func(context.Context, *sql.Tx, viewsmodel.Actor, []viewsmodel.PanoramaViewSource, map[string]string, []viewsmodel.PanoramaViewRecordRef, bool) error) viewstx.PanoramaViewCollaborators {
	return viewstx.PanoramaViewCollaborators{
		NormalizeCreate: func(input PanoramaViewInput) (PanoramaViewInput, error) {
			if err := normalizePanoramaViewScope(&input); err != nil {
				return PanoramaViewInput{}, err
			}
			return normalizePanoramaView(input)
		},
		NormalizeEdit:            normalizePanoramaViewEdit,
		NormalizeWorkloadDefault: normalizePanoramaWorkloadViewDefaults,
		ProjectDetail:            projectPanoramaViewDetail,
		Summarize:                summarizePanoramaView,
		LockWorkloadDefaultTeams: lockPanoramaWorkloadDefaultTeams,
		LockProjectsForWrite:     lockPanoramaProjectsForWrite,
		LockSourceGroupsForWrite: lockPanoramaSourceGroupsForWrite,
		VisibleSourcesBeforeLock: func(ctx context.Context, tx *sql.Tx, actor viewsmodel.Actor, view PanoramaView) ([]PanoramaViewSource, error) {
			visible, err := projectPanoramaView(ctx, tx, actor, view)
			return visible.Sources, err
		},
		ValidateSourcesForWrite:  validatePanoramaSourcesForWrite,
		BindDefaults:             bindPanoramaDefaults,
		ApplySourceAndColumnEdit: applyPanoramaSourceAndColumnEdit,
		ReadableWorkloadDefaults: func(ctx context.Context, tx *sql.Tx, actor viewsmodel.Actor, view PanoramaView) (bool, error) {
			return panoramaReadableWorkloadDefaults(ctx, tx, actor.Subject, commandStoredView(view))
		},
		CheckViewRecords: checkRecords,
	}
}

func commandStoredView(view PanoramaView) storedPanoramaView {
	return storedPanoramaView{
		ID: view.ID, SpaceID: view.SpaceID, Visibility: view.Visibility, Scope: view.Scope, Name: view.Name, Sort: view.Sort,
		Sources: view.Sources, Columns: view.Columns, DefaultOperations: (*ViewOperations)(view.DefaultOperations),
		WorkloadTimelineDefaults: view.WorkloadTimelineDefaults, ColumnKinds: view.ColumnKinds, WorkloadNavigationPublished: view.WorkloadNavigationPublished,
	}
}

// CaptureMetricPublicationTx freezes only a complete authorized source set.
func CaptureMetricPublicationTx(ctx context.Context, tx *sql.Tx, actor viewsmodel.Actor, view PanoramaView) (*viewsmodel.PanoramaMetricSourcePublication, error) {
	catalog, err := loadMetricCatalogEntriesTx(ctx, tx, Caller{
		Subject: actor.Subject, InstallationTokenDigest: actor.Bearer.TokenDigest(),
	}, "metric_chart.read_sources", view.Sources, false)
	if err != nil {
		return nil, err
	}
	catalog, _ = usableSourceCatalog(catalog)
	if !catalogCoversPublished(view.Sources, catalog) {
		return nil, errs.Conflict("metric_chart_unavailable", "图表的数据源不存在、不可访问或超出看板范围")
	}
	var bindings viewsmodel.ColumnBindings
	if view.DefaultOperations != nil {
		bindings = view.DefaultOperations.Bindings
	}
	return &viewsmodel.PanoramaMetricSourcePublication{
		DefaultBindings: bindings,
		Sort:            view.Sort, Scope: view.Scope, Sources: view.Sources, Columns: view.Columns,
		ColumnKinds: view.ColumnKinds, DefaultOperations: view.DefaultOperations,
	}, nil
}

func panoramaSourceUnavailable(err error) bool {
	problem, ok := errs.As(err)
	return ok && (problem.Status == 403 || problem.Status == 404)
}

func unavailablePanoramaSource() error {
	return errs.Concealed("panorama_view_source_unavailable", "全景视图来源不存在、不可访问或筛选条件已失效")
}

const maxPanoramaColumns = 20

func normalizePanoramaView(input PanoramaViewInput) (PanoramaViewInput, error) {
	input.Name = strings.TrimSpace(input.Name)
	if !configIdentifier.MatchString(input.SpaceID) || !validate.ConfigText(input.Name, 120) ||
		(input.Visibility != "private" && input.Visibility != "shared") ||
		len(input.Sources) == 0 || len(input.Sources) > panoramaquery.MaxSources || len(input.Columns) > maxPanoramaColumns {
		return PanoramaViewInput{}, errs.Invalid("invalid_panorama_view", "请提供有效的视图名称、空间、共享范围和 1 至 200 个来源，最多配置 20 个映射列")
	}
	switch input.Sort {
	case "":
		input.Sort = panoramaquery.RecordQueryCreatedDesc
	case panoramaquery.RecordQueryCreatedDesc, panoramaquery.RecordQueryCreatedAsc, panoramaquery.RecordQueryTitleAsc, panoramaquery.RecordQueryTitleDesc:
	default:
		return PanoramaViewInput{}, errs.Invalid("invalid_panorama_view", "请选择有效的排序方式")
	}
	var err error
	input.Sources, input.Columns, err = NormalizePanoramaSourceMappings(input.Sources, input.Columns)
	if err != nil {
		return PanoramaViewInput{}, err
	}
	if input.DefaultOperations != nil {
		operations, err := normalizePanoramaOperations(ViewOperations(*input.DefaultOperations))
		if err != nil {
			return PanoramaViewInput{}, err
		}
		input.DefaultOperations = (*viewsmodel.PanoramaViewOperations)(&operations)
	}
	defaults, err := normalizePanoramaWorkloadViewDefaults(input.WorkloadTimelineDefaults)
	if err != nil {
		return PanoramaViewInput{}, err
	}
	input.WorkloadTimelineDefaults = defaults
	return input, nil
}

// NormalizePanoramaSourceMappings validates the source coordinates and their
// mapped columns for panorama and board settings.
func NormalizePanoramaSourceMappings(inputSources []PanoramaViewSource, inputColumns []PanoramaViewColumn) ([]PanoramaViewSource, []PanoramaViewColumn, error) {
	if len(inputSources) == 0 || len(inputSources) > panoramaquery.MaxSources || len(inputColumns) > maxPanoramaColumns {
		return nil, nil, invalidPanoramaSource()
	}
	sources := make(map[[2]string]bool, len(inputSources))
	inputSources = slices.Clone(inputSources)
	for i := range inputSources {
		source := &inputSources[i]
		source.Unavailable = false
		key := [2]string{source.ProjectID, source.TypeID}
		if !configIdentifier.MatchString(source.ProjectID) || !configIdentifier.MatchString(source.TypeID) || sources[key] {
			return nil, nil, errs.Invalid("invalid_panorama_view_source", "每个工作项来源须有有效且唯一的项目和类型")
		}
		sources[key] = true
		filter, err := configengine.NormalizeRecordQueryFilter(source.Filter)
		if err != nil {
			return nil, nil, err
		}
		if configengine.RecordFilterIsDynamic(filter) {
			return nil, nil, invalidRecordFilter("全景来源不支持当前成员和相对日期条件")
		}
		source.Filter = filter
	}
	columnIDs := make(map[string]bool, len(inputColumns))
	inputColumns = slices.Clone(inputColumns)
	for i := range inputColumns {
		column := &inputColumns[i]
		column.Unavailable = false
		column.Name = strings.TrimSpace(column.Name)
		column.OperationsKind = ""
		if !configIdentifier.MatchString(column.ID) || columnIDs[column.ID] || !validate.ConfigText(column.Name, 120) ||
			len(column.Mappings) == 0 || len(column.Mappings) > len(inputSources) {
			return nil, nil, errs.Invalid("invalid_panorama_view_column", "映射列须有唯一标识、名称和至少一个有效字段")
		}
		columnIDs[column.ID] = true
		mapped := make(map[[2]string]bool, len(column.Mappings))
		for _, mapping := range column.Mappings {
			key := [2]string{mapping.ProjectID, mapping.TypeID}
			if !sources[key] || mapped[key] || !configIdentifier.MatchString(mapping.FieldID) {
				return nil, nil, errs.Invalid("invalid_panorama_view_column", "同一映射列对每个已选来源只能引用一个字段")
			}
			mapped[key] = true
		}
	}
	return inputSources, inputColumns, nil
}

func normalizePanoramaViewEdit(input PanoramaViewEditInput) (PanoramaViewEditInput, error) {
	if !viewsmodel.ValidPanoramaSettingsRevision(input.Revision) {
		return PanoramaViewEditInput{}, errs.Invalid("invalid_panorama_view_revision", "请选择有效的全景视图和当前修订号")
	}
	if input.RebindFields && input.DefaultOperations == nil {
		return PanoramaViewEditInput{}, errs.Invalid("invalid_panorama_view_defaults", "重新绑定须提交默认操作")
	}
	if input.Name != nil {
		name := strings.TrimSpace(*input.Name)
		if !validate.ConfigText(name, 120) {
			return PanoramaViewEditInput{}, errs.Invalid("invalid_panorama_view", "请提供有效的视图名称")
		}
		input.Name = &name
	}
	if input.Sort != nil {
		switch *input.Sort {
		case panoramaquery.RecordQueryCreatedDesc, panoramaquery.RecordQueryCreatedAsc, panoramaquery.RecordQueryTitleAsc, panoramaquery.RecordQueryTitleDesc:
		default:
			return PanoramaViewEditInput{}, errs.Invalid("invalid_panorama_view", "请选择有效的排序方式")
		}
	}
	if input.Sources != nil && len(*input.Sources) > 0 {
		sources, _, err := NormalizePanoramaSourceMappings(*input.Sources, nil)
		if err != nil {
			return PanoramaViewEditInput{}, err
		}
		input.Sources = &sources
	}
	if input.Columns != nil && len(*input.Columns) > maxPanoramaColumns {
		return PanoramaViewEditInput{}, errs.Invalid("panorama_view_limit", "单次最多编辑 20 个映射列")
	}
	if input.DefaultOperations != nil {
		operations, err := normalizePanoramaOperations(ViewOperations(*input.DefaultOperations))
		if err != nil {
			return PanoramaViewEditInput{}, err
		}
		input.DefaultOperations = (*viewsmodel.PanoramaViewOperations)(&operations)
	}
	if input.WorkloadTimelineDefaults != nil {
		defaults, err := normalizePanoramaWorkloadViewDefaults(input.WorkloadTimelineDefaults)
		if err != nil {
			return PanoramaViewEditInput{}, err
		}
		if defaults == nil {
			defaults = &PanoramaWorkloadTimelineDefaults{}
		}
		input.WorkloadTimelineDefaults = defaults
	}
	return input, nil
}

func normalizePanoramaViewScope(input *PanoramaViewInput) error {
	switch input.Scope {
	case "", "condition":
		input.Scope = "condition"
	case panoramaquery.ViewScopeFixed:
	default:
		return errs.Invalid("invalid_panorama_view_scope", "请选择条件范围或固定范围全景视图")
	}
	return nil
}

func lockPanoramaProjectsForWrite(ctx context.Context, tx *sql.Tx, actor viewsmodel.Actor, previous, submitted []PanoramaViewSource) error {
	projects := make(map[string]bool, len(previous)+len(submitted))
	for _, source := range previous {
		projects[source.ProjectID] = false
	}
	for _, source := range submitted {
		projects[source.ProjectID] = true
	}
	for _, projectID := range slices.Sorted(maps.Keys(projects)) {
		if projects[projectID] {
			_, _, err := authzread.ProjectRoleAccess(ctx, tx, actor.Subject, projectID, true)
			if panoramaSourceUnavailable(err) {
				return invalidPanoramaSource()
			}
			if err != nil {
				return err
			}
			continue
		}
		// These IDs came from the authorized prior definition. A removed project
		// must not prevent an editor from explicitly dropping its stale source.
		var id string
		err := tx.QueryRowContext(ctx, `SELECT id FROM projects WHERE tenant_id = $1 AND id = $2 FOR UPDATE`, actor.TenantID(), projectID).Scan(&id)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	return nil
}

func lockPanoramaSourceGroupsForWrite(ctx context.Context, tx *sql.Tx, actor viewsmodel.Actor, previous, submitted []PanoramaViewSource) error {
	projectIDs, typeIDs := make([]string, 0, len(previous)+len(submitted)), make([]string, 0, len(previous)+len(submitted))
	for _, candidates := range [][]PanoramaViewSource{previous, submitted} {
		for _, source := range candidates {
			projectIDs = append(projectIDs, source.ProjectID)
			typeIDs = append(typeIDs, source.TypeID)
		}
	}
	// A local group can protect a mapped field or formula dependency only in
	// the space of the source that references it. Lock all valid groups together
	// before reading the current grants in fresh statements.
	rows, err := tx.QueryContext(ctx, `SELECT g.id FROM tenant_permission_groups g JOIN (
		SELECT DISTINCT groups.id FROM unnest($2::text[], $3::text[]) AS source(project_id, type_id)
		JOIN entity_types kind ON (kind.tenant_id, kind.project_id, kind.id) = ($1, source.project_id, source.type_id)
		JOIN projects p ON (p.tenant_id, p.id) = (kind.tenant_id, kind.project_id)
		CROSS JOIN LATERAL unnest(kind.read_group_ids || ARRAY(
			SELECT unnest(field.read_group_ids) FROM field_defs field
			WHERE (field.tenant_id, field.project_id, field.type_id) = (kind.tenant_id, kind.project_id, kind.id)
		)) AS groups(id)
		JOIN tenant_permission_groups candidate ON (candidate.tenant_id, candidate.id) = (kind.tenant_id, groups.id)
		WHERE candidate.space_id IS NULL OR candidate.space_id = p.space_id
	) source_groups ON g.id = source_groups.id
	WHERE g.tenant_id = $1 ORDER BY g.id FOR SHARE OF g`, actor.TenantID(), projectIDs, typeIDs)
	if err != nil {
		return err
	}
	_, err = platformdb.ScanRows(rows, scanString)
	return err
}

func invalidPanoramaSource() error {
	return errs.Invalid("invalid_panorama_view_source", "请选择当前可访问的工作项类型，并使用公开字段设置有效筛选")
}

func validatePanoramaSourcesForWrite(ctx context.Context, tx *sql.Tx, actor viewsmodel.Actor, input PanoramaViewInput) (map[string]string, error) {
	catalog, err := loadPanoramaSourceCatalog(ctx, tx, actor.Subject, input.Sources, false)
	if err != nil {
		return nil, err
	}
	if len(catalog) != len(input.Sources) {
		return nil, invalidPanoramaSource()
	}
	fields := make(map[[2]string]map[string]fieldDef, len(input.Sources))
	for _, entry := range catalog {
		visible, err := panoramaAuthorFields(ctx, entry.access, entry.kind)
		if panoramaSourceUnavailable(err) {
			return nil, invalidPanoramaSource()
		}
		if err != nil {
			return nil, err
		}
		fields[[2]string{entry.source.ProjectID, entry.source.TypeID}] = visible
	}
	kinds := make(map[string]string, len(input.Columns))
	for _, column := range input.Columns {
		for _, mapping := range column.Mappings {
			field := fields[[2]string{mapping.ProjectID, mapping.TypeID}][mapping.FieldID]
			if field.ID == "" || (kinds[column.ID] != "" && kinds[column.ID] != panoramaFieldKind(field)) {
				return nil, errs.Invalid("invalid_panorama_view_column", "同一映射列须选择当前可见且类型一致的字段")
			}
			kinds[column.ID] = panoramaFieldKind(field)
		}
	}
	return kinds, nil
}

func summarizePanoramaView(view PanoramaView) PanoramaView {
	view.Sources = nil
	view.DefaultOperations = nil
	view.WorkloadTimelineDefaults = nil
	view.ColumnKinds = nil
	view.Columns = slices.Clone(view.Columns)
	for i := range view.Columns {
		view.Columns[i].Mappings = nil
		view.Columns[i].OperationsKind = ""
	}
	return view
}

func projectPanoramaView(ctx context.Context, tx *sql.Tx, actor viewsmodel.Actor, view PanoramaView) (PanoramaView, error) {
	catalog, err := loadAuthorizedSourceCatalog(ctx, tx, actor.Subject, view.Sources, false)
	if err != nil {
		return PanoramaView{}, err
	}
	visibility := make(panoramaSettingsVisibility, len(catalog))
	view.Sources = slices.Clone(view.Sources)
	for _, entry := range catalog {
		key := panoramaSettingsSourceID(entry.source)
		if !validPanoramaFilter(entry.source.Filter, entry.kind.Fields) {
			if view.CanEdit && entry.access.admin {
				// Keep the repair target but never echo an invalid criterion.
				visibility[key] = nil
				for i, source := range view.Sources {
					if panoramaSettingsSourceID(source) == key {
						view.Sources[i].Unavailable, view.Sources[i].Filter = true, nil
					}
				}
			}
			continue
		}
		fields, err := panoramaAuthorFields(ctx, entry.access, entry.kind)
		if err == nil {
			visibility[key] = fields
		} else if !panoramaSourceUnavailable(err) {
			return PanoramaView{}, err
		}
	}
	return visibility.viewProjection(view), nil
}

func panoramaAuthorFields(ctx context.Context, access readAccess, kind entityTypeDef) (map[string]fieldDef, error) {
	if !access.admin && kind.Visibility == panoramaquery.ParticipantsRecordVisibility {
		return nil, unavailablePanoramaSource()
	}
	fields := validate.IndexBy(kind.Fields, func(field fieldDef) string { return field.ID })
	if access.admin {
		return fields, nil
	}
	var groups []string
	if slices.ContainsFunc(kind.Fields, func(field fieldDef) bool { return len(field.ReadGroupIDs) != 0 }) {
		var err error
		groups, err = activePermissionGroupIDs(ctx, access.tx, access.subject, access.projectID)
		if err != nil {
			return nil, err
		}
	}
	canRead := formulaReadability(fields, func(id string) bool {
		field := fields[id]
		return !field.hasReadRestrictions() || slices.ContainsFunc(field.ReadGroupIDs, func(id string) bool { return slices.Contains(groups, id) })
	})
	visible := make(map[string]fieldDef, len(fields))
	for id, field := range fields {
		if canRead(id) {
			visible[id] = field
		}
	}
	return visible, nil
}

func applyPanoramaSourceAndColumnEdit(ctx context.Context, tx *sql.Tx, actor viewsmodel.Actor,
	stored, visible PanoramaView, edit PanoramaViewEditInput,
) (PanoramaView, error) {
	known := make(map[panoramaSettingsSourceKey]bool, len(visible.Sources))
	for _, source := range visible.Sources {
		known[panoramaSettingsSourceID(source)] = true
	}
	candidates := visible.Sources
	if edit.Sources != nil {
		candidates = append(slices.Clone(candidates), *edit.Sources...)
	}
	// Resolve the submitted filter for each source that appears on both sides.
	requested := make(map[panoramaSettingsSourceKey]PanoramaViewSource, len(candidates))
	var normalized []PanoramaViewSource
	for _, source := range candidates {
		key := panoramaSettingsSourceID(source)
		if _, exists := requested[key]; !exists {
			normalized = append(normalized, source)
		}
		requested[key] = source
	}
	for i, source := range normalized {
		normalized[i] = requested[panoramaSettingsSourceID(source)]
	}
	catalog, err := loadPanoramaSourceCatalog(ctx, tx, actor.Subject, normalized, false)
	if err != nil {
		return PanoramaView{}, err
	}
	access := panoramaSettingsMappingAccess{
		fields: make(panoramaSettingsVisibility, len(catalog)), completeSources: make(map[panoramaSettingsSourceKey]bool),
	}
	for _, entry := range catalog {
		fields, err := panoramaAuthorFields(ctx, entry.access, entry.kind)
		if panoramaSourceUnavailable(err) {
			continue
		}
		if err != nil {
			return PanoramaView{}, err
		}
		key := panoramaSettingsSourceID(entry.source)
		access.fields[key], access.completeSources[key] = fields, entry.access.admin
	}
	if edit.Sources != nil {
		replaced := make(map[panoramaSettingsSourceKey]bool, len(known))
		for key := range known {
			replaced[key] = true
		}
		for _, source := range *edit.Sources {
			key := panoramaSettingsSourceID(source)
			if _, allowed := access.fields[key]; !allowed {
				return PanoramaView{}, invalidPanoramaSource()
			}
			// Adding a slot with no visible prior value requires authority to
			// replace a stale stored value in that source's namespace.
			if !known[key] {
				if !access.completeSources[key] {
					return PanoramaView{}, invalidPanoramaSource()
				}
				replaced[key] = true
			}
		}
		prior := make([]PanoramaViewSource, 0, len(replaced))
		for _, source := range stored.Sources {
			if replaced[panoramaSettingsSourceID(source)] {
				prior = append(prior, source)
			}
		}
		stored.Sources = mergePanoramaVisibleSources(stored.Sources, prior, *edit.Sources)
	}
	var columns []PanoramaViewColumn
	if edit.Columns != nil {
		columns = *edit.Columns
	}
	stored.Columns, stored.ColumnKinds, err = mergePanoramaVisibleColumns(stored, visible, stored.Sources, columns, access)
	if err != nil {
		return PanoramaView{}, err
	}
	return stored, nil
}

type panoramaSettingsSourceKey struct {
	projectID string
	typeID    string
}

func panoramaSettingsSourceID(source PanoramaViewSource) panoramaSettingsSourceKey {
	return panoramaSettingsSourceKey{projectID: source.ProjectID, typeID: source.TypeID}
}

func panoramaSettingsMappingSourceID(mapping PanoramaViewColumnMapping) panoramaSettingsSourceKey {
	return panoramaSettingsSourceKey{projectID: mapping.ProjectID, typeID: mapping.TypeID}
}

// The ability to read a source and the ability to read a mapping on that
// source are independent. A protected cell cannot remove a readable donor
// from the caller's settings or revision.
type panoramaSettingsVisibility map[panoramaSettingsSourceKey]map[string]fieldDef

func (visibility panoramaSettingsVisibility) viewProjection(view PanoramaView) PanoramaView {
	view.Sources = slices.DeleteFunc(slices.Clone(view.Sources), func(source PanoramaViewSource) bool {
		_, visible := visibility[panoramaSettingsSourceID(source)]
		return !visible
	})
	view.Columns = slices.Clone(view.Columns)
	for i := range view.Columns {
		column := &view.Columns[i]
		column.Mappings = slices.DeleteFunc(slices.Clone(column.Mappings), func(mapping PanoramaViewColumnMapping) bool {
			field := visibility[panoramaSettingsMappingSourceID(mapping)][mapping.FieldID]
			return field.ID == "" || (view.ColumnKinds[column.ID] != "" && view.ColumnKinds[column.ID] != panoramaFieldKind(field))
		})
	}
	view.Columns = slices.DeleteFunc(view.Columns, func(column PanoramaViewColumn) bool {
		return len(column.Mappings) == 0
	})
	return view
}

// Replace only the previously visible source entries. Protected entries
// keep their stored value and relative order. All submitted source keys
// must already have passed the current source authorization check.
func mergePanoramaVisibleSources(stored, visible, submitted []PanoramaViewSource) []PanoramaViewSource {
	known := make(map[panoramaSettingsSourceKey]bool, len(visible))
	for _, source := range visible {
		known[panoramaSettingsSourceID(source)] = true
	}
	next := make([]PanoramaViewSource, 0, len(stored)+len(submitted))
	for _, source := range stored {
		if !known[panoramaSettingsSourceID(source)] {
			next = append(next, source)
			continue
		}
		if len(submitted) != 0 {
			next = append(next, submitted[0])
			submitted = submitted[1:]
		}
	}
	return append(next, submitted...)
}

type panoramaSettingsMappingAccess struct {
	fields panoramaSettingsVisibility
	// Complete authority must come from the source project or another
	// independent policy. It cannot depend on which mappings are stored.
	completeSources map[panoramaSettingsSourceKey]bool
}

// mergePanoramaVisibleColumns edits existing visible columns in place and
// appends new columns with system IDs. A nil request leaves columns untouched.
// The retained source list already includes the sources hidden from the editor.
// The field catalog covers both retained and submitted readable sources in
// the same locked snapshot that produced projected.
func mergePanoramaVisibleColumns(stored, projected PanoramaView, retained []PanoramaViewSource,
	requested []PanoramaViewColumn, access panoramaSettingsMappingAccess,
) ([]PanoramaViewColumn, map[string]string, error) {
	retainedKeys := make(map[panoramaSettingsSourceKey]bool, len(retained))
	for _, source := range retained {
		retainedKeys[panoramaSettingsSourceID(source)] = true
	}
	removed := make(map[panoramaSettingsSourceKey]bool)
	for _, source := range projected.Sources {
		key := panoramaSettingsSourceID(source)
		if !retainedKeys[key] {
			if !access.completeSources[key] {
				return nil, nil, errs.Invalid("panorama_view_source_removal_requires_authority", "移除来源须有该来源的完整映射管理权限")
			}
			removed[key] = true
		}
	}
	if requested == nil && len(removed) == 0 {
		return stored.Columns, stored.ColumnKinds, nil
	}

	visible := validate.IndexBy(projected.Columns, func(column PanoramaViewColumn) string { return column.ID })
	updates := make(map[string]PanoramaViewColumn, len(requested))
	explicitMappings := map[string]bool{}
	var added []PanoramaViewColumn
	kinds := maps.Clone(stored.ColumnKinds)
	if kinds == nil {
		kinds = make(map[string]string)
	}
	for _, column := range requested {
		previous, known := visible[column.ID]
		if column.ID != "" && (!known || updates[column.ID].ID != "") {
			return nil, nil, invalidPanoramaScopedColumn()
		}
		column.Unavailable = false
		explicitMappings[column.ID] = column.Mappings != nil
		if column.Mappings == nil {
			column.Mappings = previous.Mappings
		}
		if column.Name == "" {
			column.Name = previous.Name
		}
		column.Name = strings.TrimSpace(column.Name)
		column.OperationsKind = ""
		if !validate.ConfigText(column.Name, 120) || (column.ID == "" && len(column.Mappings) == 0) {
			return nil, nil, invalidPanoramaScopedColumn()
		}
		kind, err := access.validateScopedColumnMappings(column, previous, retainedKeys)
		if err != nil {
			return nil, nil, err
		}
		if column.ID == "" {
			column.ID, err = platformid.NewString()
			if err != nil {
				return nil, nil, err
			}
			added = append(added, column)
		} else {
			if kind == "" {
				kind = kinds[column.ID]
			}
			updates[column.ID] = column
		}
		kinds[column.ID] = kind
	}

	next := make([]PanoramaViewColumn, 0, len(stored.Columns)+len(added))
	for _, column := range stored.Columns {
		if previous, known := visible[column.ID]; requested != nil && known {
			update, keep := updates[column.ID]
			if previous.Unavailable && (!keep || explicitMappings[column.ID]) {
				// Administrators may remove retired slots in their own source.
				// Other projects' concealed mappings must survive this edit.
				previous.Mappings = slices.Clone(previous.Mappings)
				for _, m := range column.Mappings {
					if access.completeSources[panoramaSettingsMappingSourceID(m)] {
						previous.Mappings = append(previous.Mappings, m)
					}
				}
			}
			column.Mappings = mergePanoramaColumnMappings(column.Mappings, previous.Mappings, update.Mappings)
			if keep {
				column.Name = update.Name
			}
		}
		if len(removed) != 0 {
			column.Mappings = slices.DeleteFunc(slices.Clone(column.Mappings), func(mapping PanoramaViewColumnMapping) bool {
				return removed[panoramaSettingsMappingSourceID(mapping)]
			})
		}
		if len(column.Mappings) == 0 {
			delete(kinds, column.ID)
			continue
		}
		next = append(next, column)
	}
	return append(next, added...), kinds, nil
}

func invalidPanoramaScopedColumn() error {
	return errs.Invalid("invalid_panorama_view_column", "请选择可编辑的列及其可管理的来源映射")
}

func (access panoramaSettingsMappingAccess) validateScopedColumnMappings(column, prior PanoramaViewColumn,
	retained map[panoramaSettingsSourceKey]bool,
) (string, error) {
	known := make(map[panoramaSettingsSourceKey]bool, len(prior.Mappings))
	var kind string
	for _, mapping := range prior.Mappings {
		key := panoramaSettingsMappingSourceID(mapping)
		known[key] = true
		if kind == "" {
			kind = panoramaFieldKind(access.fields[key][mapping.FieldID])
		}
	}
	seen := make(map[panoramaSettingsSourceKey]bool, len(column.Mappings))
	for _, mapping := range column.Mappings {
		key := panoramaSettingsMappingSourceID(mapping)
		field := access.fields[key][mapping.FieldID]
		if !retained[key] || seen[key] || field.ID == "" ||
			(prior.ID != "" && !known[key] && !access.completeSources[key]) {
			return "", invalidPanoramaScopedColumn()
		}
		fieldKind := panoramaFieldKind(field)
		if kind != "" && kind != fieldKind {
			return "", invalidPanoramaScopedColumn()
		}
		kind = fieldKind
		seen[key] = true
	}
	return kind, nil
}

func mergePanoramaColumnMappings(stored, visible, requested []PanoramaViewColumnMapping) []PanoramaViewColumnMapping {
	known := make(map[panoramaSettingsSourceKey]bool, len(visible))
	for _, mapping := range visible {
		known[panoramaSettingsMappingSourceID(mapping)] = true
	}
	submitted := make(map[panoramaSettingsSourceKey]PanoramaViewColumnMapping, len(requested))
	for _, mapping := range requested {
		submitted[panoramaSettingsMappingSourceID(mapping)] = mapping
	}
	next := make([]PanoramaViewColumnMapping, 0, len(stored)+len(requested))
	for _, mapping := range stored {
		key := panoramaSettingsMappingSourceID(mapping)
		replacement, editing := submitted[key]
		if known[key] {
			if editing {
				next = append(next, replacement)
				delete(submitted, key)
			}
		} else if !editing {
			next = append(next, mapping)
		}
	}
	// New slots follow the request order even when one replaces a stale cell
	// that the actor has complete authority to manage.
	for _, mapping := range requested {
		if _, adding := submitted[panoramaSettingsMappingSourceID(mapping)]; adding {
			next = append(next, mapping)
		}
	}
	return next
}

func panoramaSettingsRevisionFor(actor viewsmodel.Actor, projected PanoramaView) (PanoramaSettingsRevision, error) {
	// Only include caller-visible settings. In particular, do not marshal
	// PanoramaView itself, which also holds the SQL revision and access flags.
	scope := struct {
		Tenant, Member, Application, Installation  string
		View, Space, Name, Visibility, Scope, Sort string
		ActiveGeneration                           int64
		Membership                                 string                            `json:",omitempty"`
		Sources                                    []PanoramaViewSource              `json:",omitempty"`
		Columns                                    []PanoramaViewColumn              `json:",omitempty"`
		Bindings                                   viewsmodel.ColumnBindings         `json:",omitempty"`
		Operations                                 *PanoramaViewOperations           `json:",omitempty"`
		Workload                                   *PanoramaWorkloadTimelineDefaults `json:",omitempty"`
		HasWorkloadDefaults, PublishedNavigation   bool
	}{
		Tenant: actor.TenantID(), Member: actor.MemberID(),
		Application: actor.ApplicationID(), Installation: actor.InstallationID(),
		View: projected.ID, Space: projected.SpaceID, Name: projected.Name, Visibility: projected.Visibility,
		ActiveGeneration: projected.ActiveGeneration,
		Scope:            projected.Scope, Sort: projected.Sort, Sources: projected.Sources, Columns: projected.Columns,
		Operations: projected.DefaultOperations, Workload: projected.WorkloadTimelineDefaults,
		Membership: projected.MembershipFingerprint, HasWorkloadDefaults: projected.HasWorkloadTimelineDefaults,
		PublishedNavigation: projected.WorkloadNavigationPublished,
	}
	if projected.DefaultOperations != nil {
		scope.Bindings = projected.DefaultOperations.Bindings
	}
	encoded, err := json.Marshal(scope)
	if err != nil {
		return "", err
	}
	hash := sha256.New()
	hash.Write([]byte("panorama-settings:v1\x00"))
	hash.Write(encoded)
	return PanoramaSettingsRevision(hex.EncodeToString(hash.Sum(nil))), nil
}

func projectPanoramaViewDetail(ctx context.Context, tx *sql.Tx, actor viewsmodel.Actor, view PanoramaView) (PanoramaView, error) {
	visible, err := projectPanoramaView(ctx, tx, actor, view)
	if err != nil {
		return PanoramaView{}, err
	}
	defaults := view.WorkloadTimelineDefaults
	checkingWorkloadSources := defaults != nil && (len(defaults.MemberIDs) != 0 || len(defaults.NodeFilters) != 0)
	var projectIDs []string
	var readable []PanoramaViewSource
	var operationKinds map[string]string
	visible.DefaultOperations = nil
	visible.WorkloadTimelineDefaults = nil
	visible.HasWorkloadTimelineDefaults, visible.WorkloadNavigationPublished = false, false
	if len(visible.Columns) > 0 || (visible.CanEdit && len(view.Columns) > 0) || checkingWorkloadSources || visible.Scope == panoramaquery.ViewScopeFixed {
		// Readable pins may belong to a type the caller cannot configure.
		sources, err := loadPanoramaQuerySources(ctx, tx, actor.Subject, commandStoredView(view), false)
		if err != nil {
			return PanoramaView{}, err
		}
		operationKinds = panoramaOperationKinds(commandStoredView(visible), sources)
		markUnavailableColumns(&visible, view, sources)
		for _, column := range visible.Columns {
			if column.Unavailable {
				delete(operationKinds, column.ID)
			}
		}
		if checkingWorkloadSources {
			for _, source := range sources {
				projectIDs = append(projectIDs, source.access.projectID)
				readable = append(readable, source.source)
			}
		}
		if visible.CanEdit && view.DefaultOperations != nil && validPanoramaDefaultOperations(ViewOperations(*view.DefaultOperations), operationKinds) &&
			!slices.ContainsFunc(visible.Sources, func(s PanoramaViewSource) bool { return s.Unavailable }) {
			_, projected, _, err := panoramaRecordReadProjection(ctx, tx, actor.Subject, commandStoredView(view), sources)
			if err != nil {
				return PanoramaView{}, err
			}
			defaults := *view.DefaultOperations
			if ValidColumnBindings(wrapMetricSources(projected), panoramaOperationColumnIDs(ViewOperations(defaults)), defaults.Bindings, viewsmodel.FilterLabels(defaults.Filter)) {
				defaults.Bindings = visibleColumnBindings(defaults.Bindings, visible.Columns)
				visible.DefaultOperations = &defaults
			}
		}
		if visible.Scope == panoramaquery.ViewScopeFixed {
			visible.MembershipFingerprint, visible.VisibleMembershipCount, err = panoramaVisibleMembershipFingerprint(ctx, tx, actor.Subject, sources)
			if err != nil {
				return PanoramaView{}, err
			}
		}
	}
	if defaults != nil {
		available := validatePanoramaWorkloadTimelineNodeFilterSources(defaults.NodeFilters, readable)
		if available {
			available, err = panoramaWorkloadTimelineDefaultsAvailable(ctx, tx, actor.Subject, view.SpaceID, projectIDs, *defaults)
			if err != nil {
				return PanoramaView{}, err
			}
		}
		if available {
			visible.WorkloadTimelineDefaults = defaults
			visible.HasWorkloadTimelineDefaults = true
			visible.WorkloadNavigationPublished = view.WorkloadNavigationPublished
		}
	}
	if !visible.CanEdit {
		visible = summarizePanoramaView(visible)
	}
	for i := range visible.Columns {
		visible.Columns[i].OperationsKind = operationKinds[visible.Columns[i].ID]
	}
	visible.Revision, err = panoramaSettingsRevisionFor(actor, visible)
	return visible, err
}

func invalidPanoramaWorkloadTimelineDefaults() error {
	return errs.Invalid("invalid_panorama_workload_defaults", "请选择有效且当前可访问的工作量时间表默认设置、规划团队和成员")
}

func normalizePanoramaWorkloadViewDefaults(input *PanoramaWorkloadTimelineDefaults) (*PanoramaWorkloadTimelineDefaults, error) {
	if input == nil || (input.Scope == "" && input.TeamIDs == nil && input.MemberIDs == nil &&
		!input.IncludeDirectSubtasks && !input.IncludeUnscheduled && !input.IncludeNodeTasks && !input.OnlyScheduledMembers &&
		input.NodeFilters == nil && input.MemberSort == "") {
		return nil, nil
	}
	normalized := *input
	if err := normalizePanoramaWorkloadTimelinePreferences(&normalized); err != nil {
		return nil, invalidPanoramaWorkloadTimelineDefaults()
	}
	return &normalized, nil
}

func lockPanoramaWorkloadDefaultTeams(ctx context.Context, tx *sql.Tx, actor viewsmodel.Actor,
	homeSpaceID string, defaults *PanoramaWorkloadTimelineDefaults,
) (bool, error) {
	if defaults == nil || len(defaults.TeamIDs) == 0 {
		return true, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT team.id::text FROM tenant_planning_teams team
		WHERE team.tenant_id=$1 AND team.id=ANY($4::text[]::uuid[]) AND `+planningTeamVisibleInSpaceSQL+`
		ORDER BY team.id FOR SHARE OF team`, actor.TenantID(), homeSpaceID, actor.MemberID(), defaults.TeamIDs)
	if err != nil {
		return false, err
	}
	ids, err := platformdb.ScanRows(rows, scanString)
	return len(ids) == len(defaults.TeamIDs), err
}

func panoramaVisibleMembershipFingerprint(ctx context.Context, tx *sql.Tx, subject authz.Subject, sources []panoramaQuerySource) (string, int, error) {
	records, err := panoramaVisibleFixedMembers(ctx, tx, subject, sources)
	if err != nil || len(records) == 0 {
		return "", 0, err
	}
	state, err := json.Marshal(records)
	if err != nil {
		return "", 0, err
	}
	return recordQueryChecksum(state), len(records), nil
}
