package crossspace

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"maps"
	"reflect"
	"slices"

	crossspacebiz "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace"
	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

type (
	ProjectCrossSpaceFieldBinding       = crossspacemodel.ProjectCrossSpaceFieldBinding
	ProjectCrossSpaceField              = crossspacemodel.ProjectCrossSpaceField
	ProjectCrossSpaceFieldBindingOption = crossspacemodel.ProjectCrossSpaceFieldBindingOption
	CrossSpaceCandidateScope            = crossspacemodel.CrossSpaceCandidateScope
	CrossSpaceCandidateField            = crossspacemodel.CrossSpaceCandidateField
	CrossSpaceCandidateSharedPath       = crossspacemodel.CrossSpaceCandidateSharedPath
	CrossSpaceCandidateSharedPathOption = crossspacemodel.CrossSpaceCandidateSharedPathOption
)

type crossSpaceFieldBindingKey struct{ typeID, fieldID, relationID string }

func fieldBindingKey(binding ProjectCrossSpaceFieldBinding) crossSpaceFieldBindingKey {
	return crossSpaceFieldBindingKey{binding.TypeID, binding.FieldID, binding.RelationID}
}

func (s *Service) ProjectCrossSpaceFieldBindings(ctx context.Context, actor actor, projectID string) (crossspacebiz.ProjectCrossSpaceFieldBindings, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return crossspacebiz.ProjectCrossSpaceFieldBindings{}, err
	}
	defer tx.Rollback()
	configRevision, err := s.collaborators.Bindings.RequireConfigAdmin(ctx, tx, actor, projectID, false)
	if err != nil {
		return crossspacebiz.ProjectCrossSpaceFieldBindings{}, err
	}
	result, err := s.readProjectCrossSpaceFieldBindings(ctx, tx, actor, projectID, configRevision)
	if err != nil {
		return crossspacebiz.ProjectCrossSpaceFieldBindings{}, err
	}
	return result, tx.Commit()
}

func (s *Service) ReplaceProjectCrossSpaceFieldBindings(ctx context.Context, actor actor, projectID string, input crossspacebiz.ReplaceProjectCrossSpaceFieldBindingsInput) (crossspacebiz.ProjectCrossSpaceFieldBindings, error) {
	const maxBindings = 80 * crossspacemodel.MaxFieldsPerType
	if input.ExpectedRevision < 0 || input.Bindings == nil || len(input.Bindings) > maxBindings {
		return crossspacebiz.ProjectCrossSpaceFieldBindings{}, invalid("invalid_cross_space_field_bindings", "请提供有效的映射修订号和字段绑定列表")
	}
	if input.ExpectedConfigRevision != nil && *input.ExpectedConfigRevision < 1 {
		return crossspacebiz.ProjectCrossSpaceFieldBindings{}, invalid("invalid_revision", "请提供有效的项目配置修订号")
	}
	bindings, err := normalizeCrossSpaceFieldBindings(input.Bindings)
	if err != nil {
		return crossspacebiz.ProjectCrossSpaceFieldBindings{}, err
	}
	transaction, err := platformdb.BeginManaged(ctx, s.db, nil)
	if err != nil {
		return crossspacebiz.ProjectCrossSpaceFieldBindings{}, err
	}
	defer transaction.Rollback()
	tx := transaction.Tx
	if err := s.collaborators.Bindings.LockTenantDirectory(ctx, tx, actor.TenantID); err != nil {
		return crossspacebiz.ProjectCrossSpaceFieldBindings{}, err
	}
	configRevision, err := s.collaborators.Bindings.RequireConfigAdmin(ctx, tx, actor, projectID, true)
	if err != nil {
		return crossspacebiz.ProjectCrossSpaceFieldBindings{}, err
	}
	if input.ExpectedConfigRevision != nil && *input.ExpectedConfigRevision != configRevision {
		return crossspacebiz.ProjectCrossSpaceFieldBindings{}, conflict("stale_config_revision", "项目配置已更新，请刷新后再保存跨空间字段映射")
	}
	result, err := loadCrossSpaceFieldBindings(ctx, tx, actor.TenantID, projectID)
	if err != nil {
		return crossspacebiz.ProjectCrossSpaceFieldBindings{}, err
	}
	if result.Revision != input.ExpectedRevision {
		return crossspacebiz.ProjectCrossSpaceFieldBindings{}, conflict("stale_cross_space_field_bindings_revision", "跨空间字段映射已更新，请刷新后重试")
	}
	previous := make(map[crossSpaceFieldBindingKey]*CrossSpaceCandidateScope, len(result.Bindings))
	for _, binding := range result.Bindings {
		previous[fieldBindingKey(binding)] = binding.CandidateScope
	}
	if err := lockCrossSpaceFieldBindingRelations(ctx, tx, actor.TenantID, bindings, previous); err != nil {
		return crossspacebiz.ProjectCrossSpaceFieldBindings{}, err
	}
	// Read active options after the locks so a waiting save observes a
	// revocation that committed first.
	if err := s.populateCrossSpaceFieldBindingOptions(ctx, tx, actor, projectID, configRevision, &result); err != nil {
		return crossspacebiz.ProjectCrossSpaceFieldBindings{}, err
	}
	allowed := make(map[crossSpaceFieldBindingKey]ProjectCrossSpaceFieldBindingOption, len(result.Options))
	for _, option := range result.Options {
		allowed[fieldBindingKey(option.ProjectCrossSpaceFieldBinding)] = option
	}
	for i := range bindings {
		binding := &bindings[i]
		option, ok := allowed[fieldBindingKey(*binding)]
		if !ok {
			return crossspacebiz.ProjectCrossSpaceFieldBindings{}, invalid("invalid_cross_space_field_binding", "请选择当前字段可用且已获双边授权的跨空间关系")
		}
		if binding.CandidateScope == nil {
			// Pre-scope clients can save an unchanged binding without widening it.
			binding.CandidateScope = previous[fieldBindingKey(*binding)]
		} else if binding.CandidateScope.Empty() {
			binding.CandidateScope = nil
		}
		if path := changedCrossSpaceSharedPath(binding.CandidateScope, previous[fieldBindingKey(*binding)]); path != nil &&
			!slices.ContainsFunc(option.SharedPathOptions, func(option CrossSpaceCandidateSharedPathOption) bool {
				return option.CrossSpaceCandidateSharedPath == *path
			}) {
			return crossspacebiz.ProjectCrossSpaceFieldBindings{}, crossspacemodel.InvalidSharedPath()
		}
		if err := crossspacemodel.ValidateNewCandidateFields(binding.CandidateScope, previous[fieldBindingKey(*binding)], option.SourceCandidateFields, option.CandidateFields); err != nil {
			return crossspacebiz.ProjectCrossSpaceFieldBindings{}, err
		}
	}
	if err := s.collaborators.Bindings.ValidateBusinessLines(ctx, tx, actor.TenantID, projectID, bindings); err != nil {
		return crossspacebiz.ProjectCrossSpaceFieldBindings{}, err
	}
	if !slices.EqualFunc(result.Bindings, bindings, func(a, b ProjectCrossSpaceFieldBinding) bool {
		return fieldBindingKey(a) == fieldBindingKey(b) && reflect.DeepEqual(a.CandidateScope, b.CandidateScope)
	}) {
		result.Revision++
		result.Bindings = bindings
		if err := s.persistCrossSpaceFieldBindings(ctx, tx, actor, projectID, result); err != nil {
			return crossspacebiz.ProjectCrossSpaceFieldBindings{}, err
		}
	}
	return result, transaction.Commit()
}

func (s *Service) readProjectCrossSpaceFieldBindings(ctx context.Context, tx *sql.Tx, actor actor, projectID string, configRevision int64) (crossspacebiz.ProjectCrossSpaceFieldBindings, error) {
	result, err := loadCrossSpaceFieldBindings(ctx, tx, actor.TenantID, projectID)
	if err != nil {
		return crossspacebiz.ProjectCrossSpaceFieldBindings{}, err
	}
	err = s.populateCrossSpaceFieldBindingOptions(ctx, tx, actor, projectID, configRevision, &result)
	return result, err
}

func loadCrossSpaceFieldBindings(ctx context.Context, tx *sql.Tx, tenantID, projectID string) (crossspacebiz.ProjectCrossSpaceFieldBindings, error) {
	result := crossspacebiz.ProjectCrossSpaceFieldBindings{Fields: []ProjectCrossSpaceField{}, Options: []ProjectCrossSpaceFieldBindingOption{}}
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT revision FROM project_cross_space_field_binding_revisions
		WHERE tenant_id = $1 AND project_id = $2), 0)`, tenantID, projectID).Scan(&result.Revision); err != nil {
		return crossspacebiz.ProjectCrossSpaceFieldBindings{}, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT type_id, field_id, relation_id, candidate_scope FROM project_cross_space_field_bindings
		WHERE tenant_id = $1 AND project_id = $2 ORDER BY type_id COLLATE "C", field_id COLLATE "C"`, tenantID, projectID)
	if err != nil {
		return crossspacebiz.ProjectCrossSpaceFieldBindings{}, err
	}
	bindings, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (ProjectCrossSpaceFieldBinding, error) {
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
	})
	result.Bindings = bindings
	return result, err
}

func (s *Service) populateCrossSpaceFieldBindingOptions(ctx context.Context, tx *sql.Tx, actor actor, projectID string, configRevision int64, result *crossspacebiz.ProjectCrossSpaceFieldBindings) error {
	result.ConfigRevision = configRevision
	tenantID := actor.TenantID
	types, err := s.collaborators.Bindings.LoadFieldBindingTypes(ctx, tx, tenantID, projectID, configRevision)
	if err != nil {
		return err
	}
	result.Fields = projectCrossSpaceFields(types)
	if len(result.Fields) == 0 {
		return nil
	}
	var spaceID string
	if err := tx.QueryRowContext(ctx, `SELECT space_id FROM projects WHERE tenant_id = $1 AND id = $2`, tenantID, projectID).Scan(&spaceID); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT `+crossSpaceRelationColumns+` FROM cross_space_relations
		WHERE tenant_id = $1 AND state = 'active' AND (source_project_id = $2 OR target_project_id = $2)
		ORDER BY name, id`, tenantID, projectID)
	if err != nil {
		return err
	}
	relations, err := platformdb.ScanRows(rows, scanCrossSpaceRelation)
	if err != nil {
		return err
	}
	sharedPaths, err := loadCrossSpaceSharedPathCatalog(ctx, tx, tenantID, spaceID, relations)
	if err != nil {
		return err
	}
	byType := make(map[string][]crossspacebiz.CrossSpaceRelation)
	for _, relation := range relations {
		typeID := relation.Source.TypeID
		if relation.Target.ProjectID == projectID {
			typeID = relation.Target.TypeID
		}
		byType[typeID] = append(byType[typeID], relation)
	}
	type catalogKey struct{ spaceID, projectID, typeID string }
	catalogs := make(map[catalogKey][]CrossSpaceCandidateField)
	for _, kind := range types {
		for _, field := range kind.Fields {
			for _, relation := range byType[kind.ID] {
				option, ok := crossspacemodel.FieldBindingOption(projectID, kind.ID, kind.WorkflowIDs, field, relation)
				if !ok {
					continue
				}
				peer := relation.Target
				if peer.ProjectID == projectID {
					peer = relation.Source
				}
				key := catalogKey{peer.SpaceID, peer.ProjectID, peer.TypeID}
				catalog, loaded := catalogs[key]
				if !loaded {
					peer.WorkflowIDs = nil
					peerType, err := s.collaborators.Bindings.ReadPublicCandidateType(ctx, tx, actor, peer)
					if err != nil && !unavailableCrossSpaceCandidateDefinition(err) {
						return err
					}
					catalog = peerType.PublicCandidateFields
					catalogs[key] = catalog
				}
				option.CandidateFields = catalog
				option.SourceCandidateFields = kind.PublicCandidateFields
				if !kind.Disabled {
					option.SharedPathOptions, err = sharedPaths.relationOptions(ctx, tx, actor, spaceID, relation, s.collaborators.Bindings)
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

func projectCrossSpaceFields(types []crossspacemodel.FieldBindingType) []ProjectCrossSpaceField {
	fields := []ProjectCrossSpaceField{}
	for _, kind := range types {
		for _, field := range kind.Fields {
			fields = append(fields, ProjectCrossSpaceField{TypeID: kind.ID, FieldID: field.ID, TypeName: kind.Name, Name: field.Name})
		}
	}
	return fields
}

func normalizeCrossSpaceFieldBindings(input []ProjectCrossSpaceFieldBinding) ([]ProjectCrossSpaceFieldBinding, error) {
	fields := make(map[[2]string]bool, len(input))
	relations := make(map[[2]string]bool, len(input))
	bindings := slices.Clone(input)
	for i := range bindings {
		binding := &bindings[i]
		fieldKey := [2]string{binding.TypeID, binding.FieldID}
		relationKey := [2]string{binding.TypeID, binding.RelationID}
		if !crossspacemodel.ValidIdentifier(binding.TypeID) || !crossspacemodel.ValidIdentifier(binding.FieldID) ||
			!crossspacemodel.ValidIdentifier(binding.RelationID) || fields[fieldKey] || relations[relationKey] {
			return nil, invalid("invalid_cross_space_field_binding", "每个类型中的关联字段和绑定关系均须唯一且有效")
		}
		fields[fieldKey], relations[relationKey] = true, true
		scope, err := crossspacemodel.NormalizeCandidateScope(binding.CandidateScope)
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
		if path := changedCrossSpaceSharedPath(binding.CandidateScope, previous[fieldBindingKey(binding)]); path != nil {
			set[path.SourceRelationID], set[path.TargetRelationID] = true, true
		}
	}
	rows, err := tx.QueryContext(ctx, `SELECT id FROM cross_space_relations WHERE tenant_id = $1 AND state = 'active' AND id = ANY($2::text[])
		ORDER BY id COLLATE "C" FOR UPDATE`, tenantID, slices.Collect(maps.Keys(set)))
	if err != nil {
		return err
	}
	ids, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	})
	if err != nil {
		return err
	}
	locked := make(map[string]bool, len(ids))
	for _, id := range ids {
		locked[id] = true
	}
	for _, binding := range bindings {
		if _, ok := locked[binding.RelationID]; !ok {
			return invalid("invalid_cross_space_field_binding", "请选择当前字段可用且已获双边授权的跨空间关系")
		}
	}
	if len(ids) != len(set) {
		return crossspacemodel.InvalidSharedPath()
	}
	return nil
}

func (s *Service) persistCrossSpaceFieldBindings(ctx context.Context, tx *sql.Tx, actor actor, projectID string, result crossspacebiz.ProjectCrossSpaceFieldBindings) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO project_cross_space_field_binding_revisions (tenant_id, project_id, revision)
		VALUES ($1, $2, $3) ON CONFLICT (tenant_id, project_id) DO UPDATE SET revision = excluded.revision`,
		actor.TenantID, projectID, result.Revision); err != nil {
		return err
	}
	payload, err := json.Marshal(result.Bindings)
	if err != nil {
		return err
	}
	// Free both unique keys before swapping relations. Retained slots keep
	// their original peer definition even when their candidate scope changes.
	if _, err := tx.ExecContext(ctx, `DELETE FROM project_cross_space_field_bindings b
		WHERE (b.tenant_id,b.project_id)=($1,$2) AND NOT EXISTS (
			SELECT 1 FROM jsonb_array_elements($3::jsonb) item
			WHERE (b.type_id,b.field_id,b.relation_id)=(item->>'typeId',item->>'fieldId',item->>'relationId')
		)`, actor.TenantID, projectID, string(payload)); err != nil {
		return err
	}
	// Capture the peer revision in the insert snapshot. Locking the peer
	// project here would invert lock order on simultaneous opposite writes.
	written, err := tx.ExecContext(ctx, `INSERT INTO project_cross_space_field_bindings
		(tenant_id, project_id, type_id, field_id, relation_id, candidate_scope, peer_config_revision)
		SELECT $1, $2, item->>'typeId', item->>'fieldId', item->>'relationId', item->'candidateScope', peer.current_config_revision
		FROM jsonb_array_elements($3::jsonb) item
		JOIN cross_space_relations r ON (r.tenant_id,r.id)=($1,item->>'relationId')
		JOIN projects peer ON peer.tenant_id=r.tenant_id AND peer.id=CASE
			WHEN (r.source_project_id,r.source_type_id)=($2,item->>'typeId') THEN r.target_project_id
			WHEN (r.target_project_id,r.target_type_id)=($2,item->>'typeId') THEN r.source_project_id END
		WHERE peer.current_config_revision IS NOT NULL
		ON CONFLICT (tenant_id, project_id, type_id, field_id) DO UPDATE SET candidate_scope = excluded.candidate_scope`,
		actor.TenantID, projectID, string(payload))
	if err != nil {
		return err
	}
	count, err := written.RowsAffected()
	if err != nil {
		return err
	}
	if count != int64(len(result.Bindings)) {
		return invalid("invalid_cross_space_field_binding", "请选择当前字段可用且已获双边授权的跨空间关系")
	}
	return s.collaborators.Bindings.AppendBindingEvent(ctx, tx, actor, projectID, result.Revision)
}
