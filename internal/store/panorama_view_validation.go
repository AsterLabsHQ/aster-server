package store

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"slices"
	"strings"
)

const maxPanoramaSources = 20
const maxPanoramaColumns = 20

func normalizePanoramaView(input PanoramaViewInput) (PanoramaViewInput, error) {
	input.Name = strings.TrimSpace(input.Name)
	if !configIdentifier.MatchString(input.SpaceID) || !configText(input.Name, 120) ||
		(input.Visibility != "private" && input.Visibility != "shared") ||
		len(input.Sources) == 0 || len(input.Sources) > maxPanoramaSources || len(input.Columns) > maxPanoramaColumns {
		return PanoramaViewInput{}, invalid("invalid_panorama_view", "请提供有效的视图名称、空间、共享范围和 1 至 20 个来源，最多配置 20 个映射列")
	}
	switch input.Sort {
	case "":
		input.Sort = recordQueryCreatedDesc
	case recordQueryCreatedDesc, recordQueryCreatedAsc, recordQueryTitleAsc, recordQueryTitleDesc:
	default:
		return PanoramaViewInput{}, invalid("invalid_panorama_view", "请选择有效的排序方式")
	}
	sources := make(map[[2]string]bool, len(input.Sources))
	input.Sources = slices.Clone(input.Sources)
	for i := range input.Sources {
		source := &input.Sources[i]
		key := [2]string{source.ProjectID, source.TypeID}
		if !configIdentifier.MatchString(source.ProjectID) || !configIdentifier.MatchString(source.TypeID) || sources[key] {
			return PanoramaViewInput{}, invalid("invalid_panorama_view_source", "每个工作项来源须有有效且唯一的项目和类型")
		}
		sources[key] = true
		filter, err := normalizeRecordQueryFilter(source.Filter)
		if err != nil {
			return PanoramaViewInput{}, err
		}
		source.Filter = filter
	}
	columnIDs := make(map[string]bool, len(input.Columns))
	input.Columns = slices.Clone(input.Columns)
	for i := range input.Columns {
		column := &input.Columns[i]
		column.Name = strings.TrimSpace(column.Name)
		column.OperationsKind = ""
		if !configIdentifier.MatchString(column.ID) || columnIDs[column.ID] || !configText(column.Name, 120) ||
			len(column.Mappings) == 0 || len(column.Mappings) > len(input.Sources) {
			return PanoramaViewInput{}, invalid("invalid_panorama_view_column", "映射列须有唯一标识、名称和至少一个有效字段")
		}
		columnIDs[column.ID] = true
		mapped := make(map[[2]string]bool, len(column.Mappings))
		for _, mapping := range column.Mappings {
			key := [2]string{mapping.ProjectID, mapping.TypeID}
			if !sources[key] || mapped[key] || !configIdentifier.MatchString(mapping.FieldID) {
				return PanoramaViewInput{}, invalid("invalid_panorama_view_column", "同一映射列对每个已选来源只能引用一个字段")
			}
			mapped[key] = true
		}
	}
	if input.DefaultOperations != nil {
		operations, err := normalizePanoramaOperations(*input.DefaultOperations)
		if err != nil {
			return PanoramaViewInput{}, err
		}
		input.DefaultOperations = &operations
	}
	defaults, err := normalizePanoramaWorkloadViewDefaults(input.WorkloadTimelineDefaults)
	if err != nil {
		return PanoramaViewInput{}, err
	}
	input.WorkloadTimelineDefaults = defaults
	return input, nil
}

func panoramaViewSourceAccess(ctx context.Context, tx *sql.Tx, actor Principal, source PanoramaViewSource) (recordAccess, Type, int64, error) {
	_, revision, _, err := projectRoleAccess(ctx, tx, actor, source.ProjectID, false)
	if err != nil {
		return recordAccess{}, Type{}, 0, err
	}
	if revision == 0 {
		return recordAccess{}, Type{}, 0, unavailablePanoramaSource()
	}
	access, err := loadRecordAccess(ctx, tx, actor, source.ProjectID)
	if err != nil {
		return recordAccess{}, Type{}, 0, err
	}
	kind, err := scanType(tx.QueryRowContext(ctx, projectTypesQuery+` AND t.id = $3`, actor.TenantID, source.ProjectID, source.TypeID))
	if errors.Is(err, sql.ErrNoRows) {
		return recordAccess{}, Type{}, 0, unavailablePanoramaSource()
	}
	if err != nil {
		return recordAccess{}, Type{}, 0, err
	}
	allowed, err := access.canReadTypeGroups(ctx, kind.ReadGroupIDs, false)
	if err != nil {
		return recordAccess{}, Type{}, 0, err
	}
	if !allowed || !validPanoramaFilter(source.Filter, kind.Fields) {
		return recordAccess{}, Type{}, 0, unavailablePanoramaSource()
	}
	return access, kind, revision, nil
}

func unavailablePanoramaSource() error {
	return missing("panorama_view_source_unavailable", "全景视图来源不存在、不可访问或筛选条件已失效")
}

func panoramaSourceUnavailable(err error) bool {
	var domain *Error
	return errors.As(err, &domain) && (domain.Status == 403 || domain.Status == 404)
}

func validPanoramaFilter(filter *RecordQueryFilter, fields []Field) bool {
	if filter == nil {
		return true
	}
	names := collectRecordFilterFields(*filter, nil)
	filterFields := make(map[string]recordFilterField, len(names))
	for _, field := range fields {
		if field.hasReadRestrictions() || !slices.Contains(names, field.ID) {
			continue
		}
		var options []string
		for _, option := range field.Options {
			options = append(options, option.ID)
		}
		filterFields[field.ID] = recordFilterField{kind: field.Kind, options: options}
	}
	// Reuse the regular query compiler to validate operators and operands.
	_, err := recordFilterPredicate(*filter, filterFields, func(any) string { return "$1" })
	return err == nil
}

func panoramaFieldKind(field Field) string {
	if field.Formula != nil {
		return "formula:" + field.Formula.ResultKind
	}
	return field.Kind
}

func panoramaAuthorFields(ctx context.Context, access recordAccess, kind Type) (map[string]Field, error) {
	if !access.admin && kind.Visibility == participantsRecordVisibility {
		return nil, unavailablePanoramaSource()
	}
	fields := indexBy(kind.Fields, func(field Field) string { return field.ID })
	if access.admin {
		return fields, nil
	}
	groups, err := activePermissionGroupIDs(ctx, access.tx, access.actor, permissionGroupScope{projectID: access.projectID})
	if err != nil {
		return nil, err
	}
	canRead := formulaReadability(fields, func(id string) bool {
		field := fields[id]
		return !field.hasReadRestrictions() || matchesGroupIDs(groups, field.ReadGroupIDs)
	})
	visible := make(map[string]Field, len(fields))
	for id, field := range fields {
		if canRead(id) {
			visible[id] = field
		}
	}
	return visible, nil
}

func lockPanoramaProjectsForWrite(ctx context.Context, tx *sql.Tx, actor Principal, previous, submitted []PanoramaViewSource) error {
	projects := make(map[string]bool, len(previous)+len(submitted))
	for _, source := range previous {
		projects[source.ProjectID] = false
	}
	for _, source := range submitted {
		projects[source.ProjectID] = true
	}
	for _, projectID := range slices.Sorted(maps.Keys(projects)) {
		if projects[projectID] {
			_, _, _, err := projectRoleAccess(ctx, tx, actor, projectID, true)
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
		err := tx.QueryRowContext(ctx, `SELECT id FROM projects WHERE tenant_id = $1 AND id = $2 FOR UPDATE`, actor.TenantID, projectID).Scan(&id)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	return nil
}

func lockPanoramaSourceGroupsForWrite(ctx context.Context, tx *sql.Tx, actor Principal, previous, submitted []PanoramaViewSource) error {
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
	_, err := queryRows(ctx, tx, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	}, `SELECT g.id FROM tenant_permission_groups g JOIN (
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
	WHERE g.tenant_id = $1 ORDER BY g.id FOR SHARE OF g`, actor.TenantID, projectIDs, typeIDs)
	return err
}

func invalidPanoramaSource() error {
	return invalid("invalid_panorama_view_source", "请选择当前可访问的工作项类型，并使用公开字段设置有效筛选")
}

func validatePanoramaSourcesForWrite(ctx context.Context, tx *sql.Tx, actor Principal, input PanoramaViewInput) (map[string]string, error) {
	fields := make(map[[2]string]map[string]Field, len(input.Sources))
	for _, source := range input.Sources {
		access, kind, _, err := panoramaViewSourceAccess(ctx, tx, actor, source)
		if err == nil {
			fields[[2]string{source.ProjectID, source.TypeID}], err = panoramaAuthorFields(ctx, access, kind)
		}
		if panoramaSourceUnavailable(err) {
			return nil, invalidPanoramaSource()
		}
		if err != nil {
			return nil, err
		}
	}
	kinds := make(map[string]string, len(input.Columns))
	for _, column := range input.Columns {
		for _, mapping := range column.Mappings {
			field := fields[[2]string{mapping.ProjectID, mapping.TypeID}][mapping.FieldID]
			if field.ID == "" || (kinds[column.ID] != "" && kinds[column.ID] != panoramaFieldKind(field)) {
				return nil, invalid("invalid_panorama_view_column", "同一映射列须选择当前可见且类型一致的字段")
			}
			kinds[column.ID] = panoramaFieldKind(field)
		}
	}
	return kinds, nil
}

func summarizePanoramaView(view PanoramaView) PanoramaView {
	view.Sources = nil
	view.DefaultOperations = nil
	view.DefaultOperationsUnavailable = false
	view.WorkloadTimelineDefaults = nil
	view.WorkloadTimelineDefaultsUnavailable = false
	view.columnKinds = nil
	view.Columns = slices.Clone(view.Columns)
	for i := range view.Columns {
		view.Columns[i].Mappings = nil
		view.Columns[i].OperationsKind = ""
	}
	return view
}

func projectPanoramaView(ctx context.Context, tx *sql.Tx, actor Principal, view PanoramaView) (PanoramaView, error) {
	if !view.CanEdit {
		return summarizePanoramaView(view), nil
	}
	fieldsBySource := make(map[[2]string]map[string]Field, len(view.Sources))
	for _, source := range view.Sources {
		access, kind, _, err := panoramaViewSourceAccess(ctx, tx, actor, source)
		if err == nil {
			var fields map[string]Field
			fields, err = panoramaAuthorFields(ctx, access, kind)
			if err == nil {
				fieldsBySource[[2]string{source.ProjectID, source.TypeID}] = fields
			}
		}
		if err != nil && !panoramaSourceUnavailable(err) {
			return PanoramaView{}, err
		}
	}
	for _, column := range view.Columns {
		for _, mapping := range column.Mappings {
			key := [2]string{mapping.ProjectID, mapping.TypeID}
			field := fieldsBySource[key][mapping.FieldID]
			if field.ID == "" || (view.columnKinds[column.ID] != "" && view.columnKinds[column.ID] != panoramaFieldKind(field)) {
				delete(fieldsBySource, key)
			}
		}
	}
	if len(fieldsBySource) == len(view.Sources) {
		return view, nil
	}
	view.UnavailableSources = len(view.Sources) - len(fieldsBySource)
	view.Sources = slices.DeleteFunc(slices.Clone(view.Sources), func(source PanoramaViewSource) bool {
		return fieldsBySource[[2]string{source.ProjectID, source.TypeID}] == nil
	})
	view.Columns = slices.Clone(view.Columns)
	for i := range view.Columns {
		column := &view.Columns[i]
		column.Mappings = slices.DeleteFunc(slices.Clone(column.Mappings), func(mapping PanoramaViewColumnMapping) bool {
			return fieldsBySource[[2]string{mapping.ProjectID, mapping.TypeID}] == nil
		})
	}
	view.Columns = slices.DeleteFunc(view.Columns, func(column PanoramaViewColumn) bool { return len(column.Mappings) == 0 })
	return view, nil
}
