package store

import (
	"context"
	"encoding/json"
)

// definitionPublication records how a definition draft became a configuration revision.
type definitionPublication struct {
	draftRevision int64
	restoredFrom  int64
	confirmation  string
}

// persist writes configuration revision next, which runs on definition. A revision published from
// a definition draft carries its publication; one that only changes project content does not.
func (scope configScope) persist(ctx context.Context, previous, next ProjectConfig, definition ProjectDefinition, publication definitionPublication) error {
	for position, kind := range next.Types {
		if err := scope.saveType(ctx, kind, position); err != nil {
			return err
		}
		for fieldPosition, field := range kind.Fields {
			if err := scope.saveField(ctx, kind.ID, field, fieldPosition); err != nil {
				return err
			}
		}
	}
	if err := scope.persistModules(ctx, next.Modules); err != nil {
		return err
	}
	if err := scope.demoteRecordHierarchyRelations(ctx, previous.Relations, next.Relations); err != nil {
		return err
	}
	for _, relation := range next.Relations {
		if err := scope.saveRelation(ctx, relation); err != nil {
			return err
		}
	}
	retained := indexBy(next.Relations, func(relation Relation) string { return relation.ID })
	for _, relation := range previous.Relations {
		if _, exists := retained[relation.ID]; !exists {
			if err := scope.exec(ctx, `DELETE FROM relation_defs WHERE tenant_id = $1 AND project_id = $2 AND id = $3`, relation.ID); err != nil {
				return err
			}
		}
	}
	if err := scope.removeOldTypes(ctx, previous.Types, next.Types); err != nil {
		return err
	}
	if err := scope.persistRecordNumberSeries(ctx, next.RecordNumberSeries); err != nil {
		return err
	}
	snapshot, err := json.Marshal(next)
	if err != nil {
		return err
	}
	definition.Revision = 0
	encodedDefinition, err := json.Marshal(definition)
	if err != nil {
		return err
	}
	if len(encodedDefinition) > maxProjectDefinitionBytes {
		return invalid("project_definition_limit", "项目配置超出 1 MiB 上限")
	}
	if err := scope.exec(ctx, `INSERT INTO project_config_revisions (tenant_id, project_id, revision, snapshot, definition,
		definition_draft_revision, preview_confirmation_digest, restored_from_revision)
		VALUES ($1, $2, $3, $4, $5, NULLIF($6::bigint, 0), NULLIF($7, ''), NULLIF($8::bigint, 0))`,
		next.Revision, string(snapshot), string(encodedDefinition),
		publication.draftRevision, publication.confirmation, publication.restoredFrom); err != nil {
		return err
	}
	if next.Revision == 1 || publication.draftRevision > 0 {
		if err := scope.persistProjectDetailMetricChartIDs(ctx, definition); err != nil {
			return err
		}
		if err := scope.persistDefinitionRecordFlows(ctx, next.Revision, definition); err != nil {
			return err
		}
	}
	return scope.exec(ctx, `UPDATE projects SET current_config_revision = $3 WHERE tenant_id = $1 AND id = $2`, next.Revision)
}

func (scope configScope) persistRecordNumberSeries(ctx context.Context, series []RecordNumberSeries) error {
	if len(series) == 0 {
		return nil
	}
	ids, prefixes := make([]string, 0, len(series)), make([]string, 0, len(series))
	for _, entry := range series {
		ids, prefixes = append(ids, entry.ID), append(prefixes, entry.Prefix)
	}
	if err := scope.exec(ctx, `INSERT INTO project_record_number_series (tenant_id, project_id, id, prefix, next_number)
		SELECT $1, $2, series.id, series.prefix, 1 FROM unnest($3::text[], $4::text[]) AS series(id, prefix)
		ON CONFLICT DO NOTHING`, ids, prefixes); err != nil {
		return err
	}
	// Verify immutable associations, including series absent from the current configuration.
	var exact bool
	if err := scope.tx.QueryRowContext(ctx, `SELECT count(*) = $5 FROM project_record_number_series stored
		JOIN unnest($3::text[], $4::text[]) AS series(id, prefix) USING (id, prefix)
		WHERE stored.tenant_id = $1 AND stored.project_id = $2`, scope.args(ids, prefixes, int64(len(series)))...).Scan(&exact); err != nil {
		return err
	}
	if !exact {
		return conflict("record_number_series_conflict", "编号系列的前缀不能修改，已使用的前缀不能分配给新系列")
	}
	return nil
}

func (scope configScope) saveType(ctx context.Context, kind Type, position int) error {
	workflow, err := json.Marshal(kind.Workflow)
	if err != nil {
		return err
	}
	policy, err := json.Marshal(kind.ActionPolicy)
	if err != nil {
		return err
	}
	rules, err := json.Marshal(sliceOrEmpty(kind.VisibilityRules))
	if err != nil {
		return err
	}
	schedule, err := json.Marshal(kind.OverallSchedule)
	if err != nil {
		return err
	}
	return scope.exec(ctx, `INSERT INTO entity_types (tenant_id, project_id, id, key, name, is_task, position, workflow, visibility, action_policy, read_group_ids, visibility_rules, disabled, work_time_tracking, overall_schedule)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, COALESCE(NULLIF($9, ''), 'project'), NULLIF($10::jsonb, 'null'::jsonb), COALESCE($11::text[], '{}'), $12::jsonb, $13, $14, NULLIF($15::jsonb, 'null'::jsonb))
		ON CONFLICT (tenant_id, project_id, id) DO UPDATE
		SET name = excluded.name, is_task = excluded.is_task, position = excluded.position, workflow = excluded.workflow,
			visibility = excluded.visibility, action_policy = excluded.action_policy, read_group_ids = excluded.read_group_ids,
			visibility_rules = excluded.visibility_rules, disabled = excluded.disabled, work_time_tracking = excluded.work_time_tracking,
			overall_schedule = excluded.overall_schedule`,
		kind.ID, kind.Key, kind.Name, kind.IsTask, position, string(workflow), kind.Visibility, string(policy), kind.ReadGroupIDs, string(rules), kind.Disabled, kind.WorkTimeTracking, string(schedule))
}

func (scope configScope) saveField(ctx context.Context, typeID string, field Field, position int) error {
	children, err := json.Marshal(field.Children)
	if err != nil {
		return err
	}
	formula, err := json.Marshal(field.Formula)
	if err != nil {
		return err
	}
	helpLinks, err := json.Marshal(field.HelpLinks)
	if err != nil {
		return err
	}
	if err := scope.exec(ctx, `INSERT INTO field_defs (tenant_id, project_id, type_id, id, key, name, kind, position, required,
		read_role_ids, write_role_ids, read_group_ids, write_group_ids, compound_children, compound_layout, formula, help_text, help_links)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, COALESCE($10::text[], '{}'), COALESCE($11::text[], '{}'),
			COALESCE($12::text[], '{}'), COALESCE($13::text[], '{}'),
			CASE WHEN $7 = 'compound' THEN $14::jsonb END, NULLIF($15, ''), CASE WHEN $7 = 'formula' THEN $16::jsonb END,
			NULLIF($17, ''), NULLIF($18::jsonb, 'null'::jsonb))
		ON CONFLICT (tenant_id, project_id, type_id, id) DO UPDATE
		SET name = excluded.name, kind = excluded.kind, position = excluded.position, required = excluded.required,
			read_role_ids = excluded.read_role_ids, write_role_ids = excluded.write_role_ids,
			read_group_ids = excluded.read_group_ids, write_group_ids = excluded.write_group_ids,
			compound_children = excluded.compound_children, compound_layout = excluded.compound_layout, formula = excluded.formula,
			help_text = excluded.help_text, help_links = excluded.help_links`,
		typeID, field.ID, field.Key, field.Name, field.Kind, position, field.Required,
		field.ReadRoleIDs, field.WriteRoleIDs, field.ReadGroupIDs, field.WriteGroupIDs, string(children), field.CompoundLayout, string(formula), field.HelpText, string(helpLinks)); err != nil {
		return err
	}
	for optionPosition, option := range field.Options {
		if err := scope.exec(ctx, `INSERT INTO field_options (tenant_id, project_id, type_id, field_id, id, label, position)
			VALUES ($1, $2, $3, $4, $5, $6, $7)
			ON CONFLICT (tenant_id, project_id, type_id, field_id, id) DO UPDATE
			SET label = excluded.label, position = excluded.position`,
			typeID, field.ID, option.ID, option.Label, optionPosition); err != nil {
			return err
		}
	}
	return nil
}

func (scope configScope) saveRelation(ctx context.Context, relation Relation) error {
	return scope.exec(ctx, `INSERT INTO relation_defs
		(tenant_id, project_id, id, name, reverse_name, source_type_id, target_type_id, target_field_id, target_option_id, source_max, target_max, hierarchy)
		VALUES ($1, $2, $3, $4, $5, $6, $7, NULLIF($8, ''), NULLIF($9, ''), $10, $11, $12)
		ON CONFLICT (tenant_id, project_id, id) DO UPDATE SET name = excluded.name,
		reverse_name = excluded.reverse_name, source_type_id = excluded.source_type_id, target_type_id = excluded.target_type_id,
		target_field_id = excluded.target_field_id, target_option_id = excluded.target_option_id,
		source_max = excluded.source_max, target_max = excluded.target_max, hierarchy = excluded.hierarchy`,
		relation.ID, relation.Name, relation.ReverseName, relation.SourceTypeID, relation.TargetTypeID,
		relation.TargetFieldID, relation.TargetOptionID, relation.SourceMax, relation.TargetMax, relation.Hierarchy)
}

func (scope configScope) removeOldTypes(ctx context.Context, previous, next []Type) error {
	retained := indexBy(next, func(kind Type) string { return kind.ID })
	for _, kind := range previous {
		current, keep := retained[kind.ID]
		if err := scope.removeOldFields(ctx, kind.ID, kind.Fields, current.Fields); err != nil {
			return err
		}
		if keep {
			continue
		}
		if err := scope.exec(ctx, `DELETE FROM entity_types WHERE tenant_id = $1 AND project_id = $2 AND id = $3`, kind.ID); err != nil {
			return err
		}
	}
	return nil
}

func (scope configScope) removeOldFields(ctx context.Context, typeID string, previous, next []Field) error {
	retained := indexBy(next, func(field Field) string { return field.ID })
	for _, field := range previous {
		current, keep := retained[field.ID]
		options := indexBy(current.Options, func(option Option) string { return option.ID })
		for _, option := range field.Options {
			if _, exists := options[option.ID]; exists {
				continue
			}
			if err := scope.exec(ctx, `DELETE FROM field_options
				WHERE tenant_id = $1 AND project_id = $2 AND type_id = $3 AND field_id = $4 AND id = $5`,
				typeID, field.ID, option.ID); err != nil {
				return err
			}
		}
		if !keep {
			if err := scope.exec(ctx, `DELETE FROM field_defs
				WHERE tenant_id = $1 AND project_id = $2 AND type_id = $3 AND id = $4`, typeID, field.ID); err != nil {
				return err
			}
		}
	}
	return nil
}

func (scope configScope) exec(ctx context.Context, statement string, args ...any) error {
	_, err := scope.tx.ExecContext(ctx, statement, scope.args(args...)...)
	return err
}
