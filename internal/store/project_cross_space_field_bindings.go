package store

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"slices"
)

type ProjectCrossSpaceFieldBinding struct {
	TypeID         string                    `json:"typeId"`
	FieldID        string                    `json:"fieldId"`
	RelationID     string                    `json:"relationId"`
	CandidateScope *CrossSpaceCandidateScope `json:"candidateScope,omitempty"`
}

type crossSpaceFieldBindingKey struct {
	typeID, fieldID, relationID string
}

func (binding ProjectCrossSpaceFieldBinding) key() crossSpaceFieldBindingKey {
	return crossSpaceFieldBindingKey{binding.TypeID, binding.FieldID, binding.RelationID}
}

type ProjectCrossSpaceField struct {
	TypeID   string `json:"typeId"`
	FieldID  string `json:"fieldId"`
	TypeName string `json:"typeName"`
	Name     string `json:"name"`
}

type ProjectCrossSpaceFieldBindingOption struct {
	ProjectCrossSpaceFieldBinding
	Name                  string                                `json:"name"`
	Max                   *int                                  `json:"max,omitempty"`
	CandidateFields       []CrossSpaceCandidateField            `json:"candidateFields,omitempty"`
	SourceCandidateFields []CrossSpaceCandidateField            `json:"sourceCandidateFields,omitempty"`
	SharedPathOptions     []CrossSpaceCandidateSharedPathOption `json:"sharedPathOptions,omitempty"`
}

type ProjectCrossSpaceFieldBindings struct {
	Revision       int64                                 `json:"revision"`
	ConfigRevision int64                                 `json:"configRevision"`
	Fields         []ProjectCrossSpaceField              `json:"fields"`
	Bindings       []ProjectCrossSpaceFieldBinding       `json:"bindings"`
	Options        []ProjectCrossSpaceFieldBindingOption `json:"options"`
}

type ReplaceProjectCrossSpaceFieldBindingsInput struct {
	ExpectedRevision       int64                           `json:"expectedRevision"`
	ExpectedConfigRevision *int64                          `json:"expectedConfigRevision,omitempty"`
	Bindings               []ProjectCrossSpaceFieldBinding `json:"bindings"`
}

func (s *Store) ProjectCrossSpaceFieldBindings(ctx context.Context, actor Principal, projectID string) (ProjectCrossSpaceFieldBindings, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return ProjectCrossSpaceFieldBindings{}, err
	}
	defer tx.Rollback()
	configRevision, err := requireConfigAdmin(ctx, tx, actor, projectID, false)
	if err != nil {
		return ProjectCrossSpaceFieldBindings{}, err
	}
	result, err := readProjectCrossSpaceFieldBindings(ctx, tx, actor, projectID, configRevision)
	if err != nil {
		return ProjectCrossSpaceFieldBindings{}, err
	}
	return result, tx.Commit()
}

func (s *Store) ReplaceProjectCrossSpaceFieldBindings(ctx context.Context, actor Principal, projectID string, input ReplaceProjectCrossSpaceFieldBindingsInput) (ProjectCrossSpaceFieldBindings, error) {
	const maxBindings = 80 * maxCrossSpaceFieldsPerType
	if input.ExpectedRevision < 0 || input.Bindings == nil || len(input.Bindings) > maxBindings {
		return ProjectCrossSpaceFieldBindings{}, invalid("invalid_cross_space_field_bindings", "请提供有效的映射修订号和字段绑定列表")
	}
	if input.ExpectedConfigRevision != nil && *input.ExpectedConfigRevision < 1 {
		return ProjectCrossSpaceFieldBindings{}, invalid("invalid_revision", "请提供有效的项目配置修订号")
	}
	bindings, err := normalizeCrossSpaceFieldBindings(input.Bindings)
	if err != nil {
		return ProjectCrossSpaceFieldBindings{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ProjectCrossSpaceFieldBindings{}, err
	}
	defer tx.Rollback()
	if err := lockTenantDirectory(ctx, tx, actor.TenantID, false); err != nil {
		return ProjectCrossSpaceFieldBindings{}, err
	}
	configRevision, err := requireConfigAdmin(ctx, tx, actor, projectID, true)
	if err != nil {
		return ProjectCrossSpaceFieldBindings{}, err
	}
	if input.ExpectedConfigRevision != nil && *input.ExpectedConfigRevision != configRevision {
		return ProjectCrossSpaceFieldBindings{}, conflict("stale_config_revision", "项目配置已更新，请刷新后再保存跨空间字段映射")
	}
	result, err := loadCrossSpaceFieldBindings(ctx, tx, actor.TenantID, projectID)
	if err != nil {
		return ProjectCrossSpaceFieldBindings{}, err
	}
	if result.Revision != input.ExpectedRevision {
		return ProjectCrossSpaceFieldBindings{}, conflict("stale_cross_space_field_bindings_revision", "跨空间字段映射已更新，请刷新后重试")
	}
	previous := make(map[crossSpaceFieldBindingKey]*CrossSpaceCandidateScope, len(result.Bindings))
	for _, binding := range result.Bindings {
		previous[binding.key()] = binding.CandidateScope
	}
	if err := lockCrossSpaceFieldBindingRelations(ctx, tx, actor.TenantID, bindings, previous); err != nil {
		return ProjectCrossSpaceFieldBindings{}, err
	}
	// Read active options after the locks so a waiting save observes a
	// revocation that committed first.
	if err := populateCrossSpaceFieldBindingOptions(ctx, tx, actor, projectID, configRevision, &result); err != nil {
		return ProjectCrossSpaceFieldBindings{}, err
	}
	allowed := make(map[crossSpaceFieldBindingKey]ProjectCrossSpaceFieldBindingOption, len(result.Options))
	for _, option := range result.Options {
		allowed[option.key()] = option
	}
	for i := range bindings {
		binding := &bindings[i]
		option, ok := allowed[binding.key()]
		if !ok {
			return ProjectCrossSpaceFieldBindings{}, invalid("invalid_cross_space_field_binding", "请选择当前字段可用且已获双边授权的跨空间关系")
		}
		if binding.CandidateScope == nil {
			// Pre-scope clients can save an unchanged binding without widening it.
			binding.CandidateScope = previous[binding.key()]
		} else if binding.CandidateScope.empty() {
			binding.CandidateScope = nil
		}
		if path := changedCrossSpaceSharedPath(binding.CandidateScope, previous[binding.key()]); path != nil &&
			!slices.ContainsFunc(option.SharedPathOptions, func(option CrossSpaceCandidateSharedPathOption) bool {
				return option.CrossSpaceCandidateSharedPath == *path
			}) {
			return ProjectCrossSpaceFieldBindings{}, invalidCrossSpaceSharedPath()
		}
		if err := validateNewCrossSpaceCandidateFields(binding.CandidateScope, previous[binding.key()], option.SourceCandidateFields, option.CandidateFields); err != nil {
			return ProjectCrossSpaceFieldBindings{}, err
		}
	}
	if err := validateCrossSpaceCandidateBusinessLines(ctx, tx, actor.TenantID, projectID, bindings); err != nil {
		return ProjectCrossSpaceFieldBindings{}, err
	}
	if !slices.EqualFunc(result.Bindings, bindings, func(a, b ProjectCrossSpaceFieldBinding) bool {
		return a.key() == b.key() && reflect.DeepEqual(a.CandidateScope, b.CandidateScope)
	}) {
		result.Revision++
		result.Bindings = bindings
		if err := persistCrossSpaceFieldBindings(ctx, tx, actor, projectID, result); err != nil {
			return ProjectCrossSpaceFieldBindings{}, err
		}
	}
	return result, tx.Commit()
}

func readProjectCrossSpaceFieldBindings(ctx context.Context, tx *sql.Tx, actor Principal, projectID string, configRevision int64) (ProjectCrossSpaceFieldBindings, error) {
	result, err := loadCrossSpaceFieldBindings(ctx, tx, actor.TenantID, projectID)
	if err != nil {
		return ProjectCrossSpaceFieldBindings{}, err
	}
	err = populateCrossSpaceFieldBindingOptions(ctx, tx, actor, projectID, configRevision, &result)
	return result, err
}

func loadCrossSpaceFieldBindings(ctx context.Context, tx *sql.Tx, tenantID, projectID string) (ProjectCrossSpaceFieldBindings, error) {
	result := ProjectCrossSpaceFieldBindings{Fields: []ProjectCrossSpaceField{}, Options: []ProjectCrossSpaceFieldBindingOption{}}
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT revision FROM project_cross_space_field_binding_revisions
		WHERE tenant_id = $1 AND project_id = $2), 0)`, tenantID, projectID).Scan(&result.Revision); err != nil {
		return ProjectCrossSpaceFieldBindings{}, err
	}
	bindings, err := queryRows(ctx, tx, func(row scanner) (ProjectCrossSpaceFieldBinding, error) {
		var binding ProjectCrossSpaceFieldBinding
		var scope []byte
		if err := row.Scan(&binding.TypeID, &binding.FieldID, &binding.RelationID, &scope); err != nil {
			return binding, err
		}
		if len(scope) != 0 {
			if err := json.Unmarshal(scope, &binding.CandidateScope); err != nil {
				return binding, err
			}
		}
		return binding, nil
	}, `SELECT type_id, field_id, relation_id, candidate_scope FROM project_cross_space_field_bindings
		WHERE tenant_id = $1 AND project_id = $2 ORDER BY type_id COLLATE "C", field_id COLLATE "C"`, tenantID, projectID)
	result.Bindings = bindings
	return result, err
}

func populateCrossSpaceFieldBindingOptions(ctx context.Context, tx *sql.Tx, actor Principal, projectID string, configRevision int64, result *ProjectCrossSpaceFieldBindings) error {
	result.ConfigRevision = configRevision
	tenantID := actor.TenantID
	release, err := loadAdoptedSpaceRelease(ctx, tx, tenantID, projectID, configRevision)
	if err != nil {
		return err
	}
	if _, _, supported := crossSpaceDefinitionEndpoint(release); !supported {
		return nil
	}
	result.Fields = projectCrossSpaceFields(&release.Configuration)
	if len(result.Fields) == 0 {
		return nil
	}
	var spaceID string
	if err := tx.QueryRowContext(ctx, `SELECT space_id FROM projects WHERE tenant_id = $1 AND id = $2`, tenantID, projectID).Scan(&spaceID); err != nil {
		return err
	}
	relations, err := queryRows(ctx, tx, scanCrossSpaceRelation, `SELECT `+crossSpaceRelationColumns+` FROM cross_space_relations
		WHERE tenant_id = $1 AND state = 'active' AND (source_space_id = $2 OR target_space_id = $2)
		ORDER BY name, id`, tenantID, spaceID)
	if err != nil {
		return err
	}
	sharedPaths, err := loadCrossSpaceSharedPathCatalog(ctx, tx, tenantID, spaceID, relations)
	if err != nil {
		return err
	}
	byType := make(map[string][]CrossSpaceRelation)
	for _, relation := range relations {
		typeID := relation.Source.TypeID
		if relation.Target.SpaceID == spaceID {
			typeID = relation.Target.TypeID
		}
		byType[typeID] = append(byType[typeID], relation)
	}
	type catalogKey struct{ spaceID, projectID, templateID, typeID string }
	catalogs := make(map[catalogKey][]CrossSpaceCandidateField)
	sourceFields := indexBy(release.Configuration.Fields, func(field SpaceField) string { return field.ID })
	for _, kind := range release.Configuration.Types {
		sourceCatalog := publicCrossSpaceCandidateFields(sourceFields, kind)
		for _, field := range kind.CrossSpaceFields {
			for _, relation := range byType[kind.ID] {
				option, ok := crossSpaceFieldBindingOption(spaceID, release, kind, field, relation)
				if !ok {
					continue
				}
				peer := relation.Target
				if peer.SpaceID == spaceID {
					peer = relation.Source
				}
				key := catalogKey{peer.SpaceID, peer.ProjectID, peer.TemplateID, peer.TypeID}
				catalog, loaded := catalogs[key]
				if !loaded {
					peer.WorkflowIDs = nil
					catalog, err = crossSpaceCandidateFieldCatalog(ctx, tx, actor, peer)
					if err != nil {
						return err
					}
					catalogs[key] = catalog
				}
				option.CandidateFields = catalog
				option.SourceCandidateFields = sourceCatalog
				if !kind.Disabled {
					option.SharedPathOptions, err = sharedPaths.relationOptions(ctx, tx, actor, spaceID, relation)
					if err != nil {
						return err
					}
				}
				result.Options = append(result.Options, option)
			}
		}
	}
	return nil
}

func crossSpaceCandidateFieldCatalog(ctx context.Context, tx *sql.Tx, actor Principal, peer CrossSpaceRelationEndpoint) ([]CrossSpaceCandidateField, error) {
	definition, kind, err := readCrossSpaceCandidateDefinition(ctx, tx, actor, peer)
	if unavailableCrossSpaceCandidateDefinition(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	fields := indexBy(definition.Fields, func(field SpaceField) string { return field.ID })
	return publicCrossSpaceCandidateFields(fields, kind), nil
}

func readCrossSpaceCandidateDefinition(ctx context.Context, tx *sql.Tx, actor Principal, endpoint CrossSpaceRelationEndpoint) (SpaceConfiguration, SpaceType, error) {
	if endpoint.ProjectID != "" {
		if _, _, err := projectAccess(ctx, tx, actor, endpoint.ProjectID, false); err != nil {
			return SpaceConfiguration{}, SpaceType{}, err
		}
	}
	// Binding writes already hold the relation lock when reading this catalog.
	_, definition, kind, err := readCrossSpaceRelationEndpoint(ctx, tx, actor, endpoint, false)
	return definition, kind, err
}

func unavailableCrossSpaceCandidateDefinition(err error) bool {
	var failure *Error
	return errors.As(err, &failure) && (failure.Code == "space_not_found" || failure.Code == "project_not_found" || failure.Code == "cross_space_relation_definition_not_found" ||
		failure.Code == workItemTypeDisabledCode)
}

func publicCrossSpaceCandidateFields(fields map[string]SpaceField, kind SpaceType) []CrossSpaceCandidateField {
	var catalog []CrossSpaceCandidateField
	for _, binding := range kind.FieldBindings {
		field := fields[binding.FieldID]
		if binding.hasReadRestrictions() || (field.Kind != "text" && field.Kind != "select" && field.Kind != "multi_select") {
			continue
		}
		catalog = append(catalog, CrossSpaceCandidateField{ID: field.ID, Name: field.Name, Kind: field.Kind, Options: field.Options})
	}
	return catalog
}

func projectCrossSpaceFields(definition *SpaceConfiguration) []ProjectCrossSpaceField {
	fields := []ProjectCrossSpaceField{}
	for _, kind := range definition.Types {
		for _, field := range kind.CrossSpaceFields {
			fields = append(fields, ProjectCrossSpaceField{TypeID: kind.ID, FieldID: field.ID, TypeName: kind.Name, Name: field.Name})
		}
	}
	return fields
}

func crossSpaceFieldBindingOption(spaceID string, release *SpaceRelease, kind SpaceType, field SpaceCrossSpaceField, relation CrossSpaceRelation) (ProjectCrossSpaceFieldBindingOption, bool) {
	endpoint, name, limit := relation.Source, relation.Name, relation.SourceMax
	if relation.Target.SpaceID == spaceID {
		endpoint, name, limit = relation.Target, relation.ReverseName, relation.TargetMax
	}
	if endpoint.SpaceID != spaceID || endpoint.TypeID != kind.ID || !crossSpaceDefinitionMatchesEndpoint(release, endpoint) ||
		!crossSpaceFieldCoveredByEndpoint(kind, field, endpoint) {
		return ProjectCrossSpaceFieldBindingOption{}, false
	}
	return ProjectCrossSpaceFieldBindingOption{
		ProjectCrossSpaceFieldBinding: ProjectCrossSpaceFieldBinding{TypeID: kind.ID, FieldID: field.ID, RelationID: relation.ID},
		Name:                          name, Max: limit,
	}, true
}

func crossSpaceFieldCoveredByEndpoint(kind SpaceType, field SpaceCrossSpaceField, endpoint CrossSpaceRelationEndpoint) bool {
	if len(endpoint.WorkflowIDs) == 0 {
		return true
	}
	eligible := field.WorkflowIDs
	if len(eligible) == 0 {
		eligible = kind.WorkflowIDs
	}
	return len(eligible) > 0 && !slices.ContainsFunc(eligible, func(id string) bool {
		return !slices.Contains(endpoint.WorkflowIDs, id)
	})
}

func normalizeCrossSpaceFieldBindings(input []ProjectCrossSpaceFieldBinding) ([]ProjectCrossSpaceFieldBinding, error) {
	fields := make(map[[2]string]bool, len(input))
	relations := make(map[[2]string]bool, len(input))
	bindings := slices.Clone(input)
	for i := range bindings {
		binding := &bindings[i]
		fieldKey := [2]string{binding.TypeID, binding.FieldID}
		relationKey := [2]string{binding.TypeID, binding.RelationID}
		if !configIdentifier.MatchString(binding.TypeID) || !configIdentifier.MatchString(binding.FieldID) ||
			!configIdentifier.MatchString(binding.RelationID) || fields[fieldKey] || relations[relationKey] {
			return nil, invalid("invalid_cross_space_field_binding", "每个类型中的关联字段和绑定关系均须唯一且有效")
		}
		fields[fieldKey], relations[relationKey] = true, true
		scope, err := normalizeCrossSpaceCandidateScope(binding.CandidateScope)
		if err != nil {
			return nil, err
		}
		binding.CandidateScope = scope
	}
	slices.SortFunc(bindings, func(a, b ProjectCrossSpaceFieldBinding) int {
		if a.TypeID != b.TypeID {
			return cmp.Compare(a.TypeID, b.TypeID)
		}
		return cmp.Compare(a.FieldID, b.FieldID)
	})
	return bindings, nil
}

func changedCrossSpaceSharedPath(scope, previous *CrossSpaceCandidateScope) *CrossSpaceCandidateSharedPath {
	if scope == nil || scope.SharedPath == nil || (previous != nil && previous.SharedPath != nil && *previous.SharedPath == *scope.SharedPath) {
		return nil
	}
	return scope.SharedPath
}

func lockCrossSpaceFieldBindingRelations(ctx context.Context, tx *sql.Tx, tenantID string, bindings []ProjectCrossSpaceFieldBinding,
	previous map[crossSpaceFieldBindingKey]*CrossSpaceCandidateScope) error {
	if len(bindings) == 0 {
		return nil
	}
	set := make(map[string]bool, len(bindings))
	for _, binding := range bindings {
		set[binding.RelationID] = true
		if path := changedCrossSpaceSharedPath(binding.CandidateScope, previous[binding.key()]); path != nil {
			set[path.SourceRelationID], set[path.TargetRelationID] = true, true
		}
	}
	ids, err := queryRows(ctx, tx, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	}, `SELECT id FROM cross_space_relations WHERE tenant_id = $1 AND state = 'active' AND id = ANY($2::text[])
		ORDER BY id COLLATE "C" FOR UPDATE`, tenantID, slices.Collect(maps.Keys(set)))
	if err != nil {
		return err
	}
	locked := indexBy(ids, func(id string) string { return id })
	for _, binding := range bindings {
		if _, ok := locked[binding.RelationID]; !ok {
			return invalid("invalid_cross_space_field_binding", "请选择当前字段可用且已获双边授权的跨空间关系")
		}
	}
	if len(ids) != len(set) {
		return invalidCrossSpaceSharedPath()
	}
	return nil
}

func persistCrossSpaceFieldBindings(ctx context.Context, tx *sql.Tx, actor Principal, projectID string, result ProjectCrossSpaceFieldBindings) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO project_cross_space_field_binding_revisions (tenant_id, project_id, revision)
		VALUES ($1, $2, $3) ON CONFLICT (tenant_id, project_id) DO UPDATE SET revision = excluded.revision`,
		actor.TenantID, projectID, result.Revision); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM project_cross_space_field_bindings WHERE tenant_id = $1 AND project_id = $2`, actor.TenantID, projectID); err != nil {
		return err
	}
	payload, err := json.Marshal(result.Bindings)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO project_cross_space_field_bindings (tenant_id, project_id, type_id, field_id, relation_id, candidate_scope)
		SELECT $1, $2, item->>'typeId', item->>'fieldId', item->>'relationId', item->'candidateScope'
		FROM jsonb_array_elements($3::jsonb) item`, actor.TenantID, projectID, string(payload)); err != nil {
		return err
	}
	return appendEvent(ctx, tx, actor, projectID, "project.cross_space_field_bindings_updated",
		eventResource{Type: "project_cross_space_field_bindings", ID: projectID, Revision: result.Revision},
		map[string]int64{"revision": result.Revision})
}
