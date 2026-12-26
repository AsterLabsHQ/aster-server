package definition

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	planningtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/planning"
	searchtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/search"
	viewstx "github.com/AsterLabsHQ/aster-server/internal/data/tx/views"
)

const (
	maxProjectDefinitionBytes     = 1 << 20
	maxTemplatePublicationIssues  = 50
	maxProjectRoleDefaultBindings = 200
	maxProjectRoleDefaultMembers  = 50
)

var (
	errMissingViewsWriter              = errors.New("definition service has no views writer")
	errMissingSearchWriter             = errors.New("definition service has no search writer")
	errMissingPlanningWriter           = errors.New("definition service has no planning writer")
	errMissingRecordNumberSeriesWriter = errors.New("definition service has no record number series writer")
	errMissingRecordPresetPruner       = errors.New("definition service has no record preset pruner")
	errMissingRoleDefaults             = errors.New("definition service has no role defaults collaborator")
	errMissingWorkflowUpgrades         = errors.New("definition service has no workflow upgrade executor")
	errMissingTemplateSampleSeeder     = errors.New("definition service has no template sample seeder")
	errMissingCrossSpaceWriter         = errors.New("definition service has no cross-space writer")
)

func (s *Service) requireViewsWriter() (viewstx.Writer, error) {
	if s.viewsWriter == nil {
		return nil, errMissingViewsWriter
	}
	return s.viewsWriter, nil
}

func (s *Service) requireSearchWriter() (searchtx.Writer, error) {
	if s.searchWriter == nil {
		return nil, errMissingSearchWriter
	}
	return s.searchWriter, nil
}

func (s *Service) requirePlanningWriter() (planningtx.DateRuleBindingsWriter, error) {
	if s.planningWriter == nil {
		return nil, errMissingPlanningWriter
	}
	return s.planningWriter, nil
}

func (s *Service) requireRecordNumberSeriesWriter() (RecordNumberSeriesWriter, error) {
	if s.recordNumberSeriesWriter == nil {
		return nil, errMissingRecordNumberSeriesWriter
	}
	return s.recordNumberSeriesWriter, nil
}

func (s *Service) requireRecordPresetPruner() (RecordPresetPruner, error) {
	if s.recordPresetPruner == nil {
		return nil, errMissingRecordPresetPruner
	}
	return s.recordPresetPruner, nil
}

func (s *Service) requireRoleDefaults() (ProjectRoleDefaultCollaborator, error) {
	if s.roleDefaults == nil {
		return nil, errMissingRoleDefaults
	}
	return s.roleDefaults, nil
}

func (s *Service) requireWorkflowUpgrades() (WorkflowUpgradeBatchExecutor, error) {
	if s.workflowUpgrades == nil {
		return nil, errMissingWorkflowUpgrades
	}
	return s.workflowUpgrades, nil
}

func (s *Service) requireTemplateSampleSeeder() (TemplateSampleSeeder, error) {
	if s.templateSampleSeeder == nil {
		return nil, errMissingTemplateSampleSeeder
	}
	return s.templateSampleSeeder, nil
}

type configScope struct {
	service      *Service
	tx           *sql.Tx
	tenant       string
	project      string
	reuseWriteID string
}

func (scope configScope) args(rest ...any) []any {
	return append([]any{scope.tenant, scope.project}, rest...)
}

// definitionPublication records how a definition draft became a configuration revision.
type definitionPublication struct {
	draftRevision int64
	restoredFrom  int64
	confirmation  string
}

// persist writes configuration revision next, which runs on definition. A revision published from
// a definition draft carries its publication; one that only changes project content does not.
func (scope configScope) persist(ctx context.Context, previous, next definitionbiz.ProjectConfig, definition definitionbiz.ProjectDefinition, publication definitionPublication) error {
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
			if _, err := scope.tx.ExecContext(ctx, `DELETE FROM relation_defs WHERE tenant_id = $1 AND project_id = $2 AND id = $3`, scope.args(relation.ID)...); err != nil {
				return err
			}
		}
	}
	if err := scope.removeOldTypes(ctx, previous.Types, next.Types); err != nil {
		return err
	}
	if len(next.RecordNumberSeries) > 0 {
		writer, err := scope.service.requireRecordNumberSeriesWriter()
		if err != nil {
			return err
		}
		if err := writer(ctx, scope.tx, scope.tenant, scope.project, next.RecordNumberSeries); err != nil {
			return err
		}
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
	bindingRevision := previous.Revision
	if publication.restoredFrom > 0 {
		bindingRevision = publication.restoredFrom
	}
	related, err := scope.localRelatedViewBindings(ctx, definition, bindingRevision)
	if err != nil {
		return err
	}
	if _, err := scope.tx.ExecContext(ctx, `INSERT INTO project_config_revisions (tenant_id, project_id, revision, snapshot, definition,
		definition_draft_revision, preview_confirmation_digest, restored_from_revision, related_view_bindings)
		VALUES ($1, $2, $3, $4, $5, NULLIF($6::bigint, 0), NULLIF($7, ''), NULLIF($8::bigint, 0), $9)`,
		scope.args(next.Revision, string(snapshot), string(encodedDefinition),
			publication.draftRevision, publication.confirmation, publication.restoredFrom, string(related))...); err != nil {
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
	_, err = scope.tx.ExecContext(ctx, `UPDATE projects SET current_config_revision = $3 WHERE tenant_id = $1 AND id = $2`, scope.args(next.Revision)...)
	return err
}

// The project lock and definition publication transaction serialize allocation.
// Unused keys stay reserved as long as the owning type exists.
func (scope configScope) persistProjectDetailMetricChartIDs(ctx context.Context, definition definitionbiz.ProjectDefinition) error {
	var entries []viewsmodel.DetailMetricChartIDEntry
	fields := indexBy(definition.Fields, func(field ProjectField) string { return field.ID })
	for _, kind := range definition.Types {
		for _, chart := range kind.DetailMetricCharts {
			id, err := platformid.NewString()
			if err != nil {
				return err
			}
			entry := viewsmodel.DetailMetricChartIDEntry{
				TypeID: kind.ID, ChartKey: chart.Key, ID: id,
				ColumnIDs:    configengine.PanoramaMetricColumnIDs(chart.Query),
				FilterLabels: viewsmodel.MetricFilterLabels(chart.Query),
				Bindings:     viewsmodel.ColumnBindings{},
			}
			if len(entry.ColumnIDs) > 0 {
				// Published field-based charts have exactly one source type.
				targets, err := configengine.ProjectDetailMetricSourceTypeIDs(definition, kind, chart.Source)
				if err != nil {
					return err
				}
				if len(targets) != 1 {
					return invalid("invalid_project_detail_metric_field", "使用字段的详情图表须选择一个确定的来源工作项类型")
				}
				for _, column := range entry.ColumnIDs {
					field := fields[column]
					options := make(map[string]string, len(field.Options))
					for _, option := range field.Options {
						options[option.ID] = option.Label
					}
					entry.Bindings.Set(scope.project, targets[0], column, viewsmodel.BindColumn(field.ID, field.Kind, options, entry.FilterLabels[column]))
				}
			}
			entries = append(entries, entry)
		}
	}
	if len(entries) == 0 {
		return nil
	}
	writer, err := scope.service.requireViewsWriter()
	if err != nil {
		return err
	}
	return writer.PersistProjectDetailMetricChartIDs(ctx, scope.tx, scope.tenant, scope.project, entries)
}

// Materialize each available flow when the definition is published. Read paths can compare
// the exact pinned snapshots without parsing configuration or depending on revision numbers alone.
func (scope configScope) persistDefinitionRecordFlows(ctx context.Context, revision int64, definition definitionbiz.ProjectDefinition) error {
	type definitionFlow struct {
		TypeID   string          `json:"type_id"`
		FlowKey  string          `json:"flow_key"`
		Snapshot json.RawMessage `json:"snapshot"`
		// The snapshot has no colors, so that a new color is not a new version.
		StatusColors map[string]string `json:"status_colors"`
	}
	colors := make(map[string]map[string]string, len(definition.Workflows))
	for _, workflow := range definition.Workflows {
		colors[workflow.ID] = make(map[string]string, len(workflow.Statuses))
		for _, status := range workflow.Statuses {
			colors[workflow.ID][status.ID] = status.Color
		}
	}
	var flows []definitionFlow
	for _, kind := range definition.Types {
		workflowIDs := kind.WorkflowIDs
		if len(workflowIDs) == 0 {
			workflowIDs = []string{""}
		}
		for _, id := range workflowIDs {
			flow, err := configengine.BuildRecordFlowSnapshot(definition, kind, id)
			if err != nil {
				return err
			}
			flows = append(flows, definitionFlow{TypeID: kind.ID, FlowKey: id, Snapshot: flow, StatusColors: colors[id]})
		}
	}
	if len(flows) == 0 {
		return nil
	}
	encoded, err := json.Marshal(flows)
	if err != nil {
		return err
	}
	_, err = scope.tx.ExecContext(ctx, `INSERT INTO project_record_flows (tenant_id, project_id, config_revision, type_id, flow_key, snapshot, status_colors)
		SELECT $1, $2, $3, type_id, flow_key, snapshot, NULLIF(status_colors, 'null'::jsonb)
		FROM jsonb_to_recordset($4::jsonb) AS available(type_id text, flow_key text, snapshot jsonb, status_colors jsonb)`, scope.args(revision, string(encoded))...)
	return err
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
	_, err = scope.tx.ExecContext(ctx, `INSERT INTO entity_types (tenant_id, project_id, id, key, name, is_task, position, workflow, visibility, action_policy, read_group_ids, visibility_rules, disabled, work_time_tracking, overall_schedule)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, COALESCE(NULLIF($9, ''), 'project'), NULLIF($10::jsonb, 'null'::jsonb), COALESCE($11::text[], '{}'), $12::jsonb, $13, $14, NULLIF($15::jsonb, 'null'::jsonb))
		ON CONFLICT (tenant_id, project_id, id) DO UPDATE
		SET name = excluded.name, is_task = excluded.is_task, position = excluded.position, workflow = excluded.workflow,
			visibility = excluded.visibility, action_policy = excluded.action_policy, read_group_ids = excluded.read_group_ids,
			visibility_rules = excluded.visibility_rules, disabled = excluded.disabled, work_time_tracking = excluded.work_time_tracking,
			overall_schedule = excluded.overall_schedule`,
		scope.args(kind.ID, kind.Key, kind.Name, kind.IsTask, position, string(workflow), kind.Visibility, string(policy), kind.ReadGroupIDs, string(rules), kind.Disabled, kind.WorkTimeTracking, string(schedule))...)
	return err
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
	numberFormat, err := json.Marshal(field.NumberFormat)
	if err != nil {
		return err
	}
	if _, err := scope.tx.ExecContext(ctx, `INSERT INTO field_defs (tenant_id, project_id, type_id, id, key, name, kind, position, required,
		read_role_ids, write_role_ids, read_group_ids, write_group_ids, compound_children, compound_layout, formula, help_text, help_links, number_format)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, COALESCE($10::text[], '{}'), COALESCE($11::text[], '{}'),
			COALESCE($12::text[], '{}'), COALESCE($13::text[], '{}'),
			CASE WHEN $7 = 'compound' THEN $14::jsonb END, NULLIF($15, ''), CASE WHEN $7 = 'formula' THEN $16::jsonb END,
			NULLIF($17, ''), NULLIF($18::jsonb, 'null'::jsonb), CASE WHEN $7 IN ('number', 'formula') THEN NULLIF($19::jsonb, 'null'::jsonb) END)
		ON CONFLICT (tenant_id, project_id, type_id, id) DO UPDATE
		SET name = excluded.name, kind = excluded.kind, position = excluded.position, required = excluded.required,
			read_role_ids = excluded.read_role_ids, write_role_ids = excluded.write_role_ids,
			read_group_ids = excluded.read_group_ids, write_group_ids = excluded.write_group_ids,
			compound_children = excluded.compound_children, compound_layout = excluded.compound_layout, formula = excluded.formula,
			help_text = excluded.help_text, help_links = excluded.help_links, number_format = excluded.number_format`,
		scope.args(typeID, field.ID, field.Key, field.Name, field.Kind, position, field.Required,
			field.ReadRoleIDs, field.WriteRoleIDs, field.ReadGroupIDs, field.WriteGroupIDs, string(children), field.CompoundLayout, string(formula), field.HelpText, string(helpLinks), string(numberFormat))...); err != nil {
		return err
	}
	for optionPosition, option := range field.Options {
		if _, err := scope.tx.ExecContext(ctx, `INSERT INTO field_options (tenant_id, project_id, type_id, field_id, id, label, position, color, disabled, parent_id)
			VALUES ($1, $2, $3, $4, $5, $6, $7, NULLIF($8, ''), $9, NULLIF($10, ''))
			ON CONFLICT (tenant_id, project_id, type_id, field_id, id) DO UPDATE
			SET label = excluded.label, position = excluded.position, color = excluded.color,
				disabled = excluded.disabled, parent_id = excluded.parent_id`,
			scope.args(typeID, field.ID, option.ID, option.Label, optionPosition, option.Color, option.Disabled, option.ParentID)...); err != nil {
			return err
		}
	}
	return nil
}

func (scope configScope) persistModules(ctx context.Context, modules []Module) error {
	if groups := moduleVisibilityGroupIDs(modules); len(groups) > 0 {
		var spaceID string
		if err := scope.tx.QueryRowContext(ctx, `SELECT space_id FROM projects WHERE tenant_id = $1 AND id = $2`, scope.args()...).Scan(&spaceID); err != nil {
			return err
		}
		valid, err := validatePermissionGroupReferences(ctx, scope.tx, scope.tenant, spaceID, groups)
		if err != nil {
			return err
		}
		if !valid {
			return invalid("invalid_module_visibility", "模块可见权限组须为当前租户的全局组或当前空间的自定义组")
		}
	}
	ids := make([]string, 0, len(modules))
	for position, module := range modules {
		ids = append(ids, module.ID)
		if _, err := scope.tx.ExecContext(ctx, `INSERT INTO module_defs (tenant_id, project_id, id, type_id, name, position, icon, hidden, default_view_id, visible_group_ids)
			VALUES ($1, $2, $3, $4, $5, $6, NULLIF($7, ''), $8, NULLIF($9, ''), COALESCE($10::text[], '{}'::text[]))
			ON CONFLICT (tenant_id, project_id, id) DO UPDATE SET type_id = excluded.type_id, name = excluded.name,
			position = excluded.position, icon = excluded.icon, hidden = excluded.hidden, default_view_id = excluded.default_view_id,
			visible_group_ids = excluded.visible_group_ids`,
			scope.args(module.ID, module.TypeID, module.Name, position, module.Icon, module.Hidden, module.DefaultViewID, module.VisibleGroupIDs)...); err != nil {
			return err
		}
	}
	_, err := scope.tx.ExecContext(ctx, `DELETE FROM module_defs WHERE tenant_id = $1 AND project_id = $2 AND NOT (id = ANY($3::text[]))`, scope.args(ids)...)
	return err
}

func (scope configScope) demoteRecordHierarchyRelations(ctx context.Context, previous, next []Relation) error {
	retained := indexBy(next, func(relation Relation) string { return relation.ID })
	var demoted []string
	for _, relation := range previous {
		if relation.Hierarchy && !retained[relation.ID].Hierarchy {
			demoted = append(demoted, relation.ID)
		}
	}
	if len(demoted) == 0 {
		return nil
	}
	// A demoted edge must release its single-parent slot before a promoted
	// relation claims it, regardless of the order of definitions in the draft.
	_, err := scope.tx.ExecContext(ctx, `UPDATE relation_defs SET hierarchy=false
		WHERE (tenant_id, project_id)=($1,$2) AND id=ANY($3::text[])`, scope.args(demoted)...)
	return err
}

func (scope configScope) saveRelation(ctx context.Context, relation Relation) error {
	_, err := scope.tx.ExecContext(ctx, `INSERT INTO relation_defs
		(tenant_id, project_id, id, name, reverse_name, source_type_id, target_type_id, target_field_id, target_option_id, source_max, target_max, hierarchy)
		VALUES ($1, $2, $3, $4, $5, $6, $7, NULLIF($8, ''), NULLIF($9, ''), $10, $11, $12)
		ON CONFLICT (tenant_id, project_id, id) DO UPDATE SET name = excluded.name,
		reverse_name = excluded.reverse_name, source_type_id = excluded.source_type_id, target_type_id = excluded.target_type_id,
		target_field_id = excluded.target_field_id, target_option_id = excluded.target_option_id,
		source_max = excluded.source_max, target_max = excluded.target_max, hierarchy = excluded.hierarchy`,
		scope.args(relation.ID, relation.Name, relation.ReverseName, relation.SourceTypeID, relation.TargetTypeID,
			relation.TargetFieldID, relation.TargetOptionID, relation.SourceMax, relation.TargetMax, relation.Hierarchy)...)
	return err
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
		// Reusing the type ID must not revive presets from a previous definition.
		prune, err := scope.service.requireRecordPresetPruner()
		if err != nil {
			return err
		}
		if err := prune(ctx, scope.tx, scope.tenant, scope.project, kind.ID); err != nil {
			return err
		}
		if _, err := scope.tx.ExecContext(ctx, `DELETE FROM entity_types WHERE tenant_id = $1 AND project_id = $2 AND id = $3`, scope.args(kind.ID)...); err != nil {
			return err
		}
	}
	return nil
}

func (scope configScope) removeOldFields(ctx context.Context, typeID string, previous, next []Field) error {
	retained := indexBy(next, func(field Field) string { return field.ID })
	for _, field := range previous {
		current, keep := retained[field.ID]
		options := indexBy(current.Options, func(option OptionValue) string { return option.ID })
		for _, option := range field.Options {
			if _, exists := options[option.ID]; exists {
				continue
			}
			if _, err := scope.tx.ExecContext(ctx, `DELETE FROM field_options
				WHERE tenant_id = $1 AND project_id = $2 AND type_id = $3 AND field_id = $4 AND id = $5`,
				scope.args(typeID, field.ID, option.ID)...); err != nil {
				return err
			}
		}
		if !keep {
			if _, err := scope.tx.ExecContext(ctx, `DELETE FROM field_defs
				WHERE tenant_id = $1 AND project_id = $2 AND type_id = $3 AND id = $4`, scope.args(typeID, field.ID)...); err != nil {
				return err
			}
		}
	}
	return nil
}

const projectTypeColumns = `t.id, t.key, t.name, t.is_task, t.disabled, t.work_time_tracking, t.workflow, COALESCE(NULLIF(t.visibility, 'project'), ''),
		t.action_policy, to_jsonb(t.read_group_ids), t.visibility_rules, t.overall_schedule, COALESCE((
		SELECT jsonb_agg(jsonb_build_object('id', f.id, 'key', f.key, 'name', f.name, 'kind', f.kind,
			'required', f.required, 'helpText', f.help_text, 'helpLinks', f.help_links,
			'children', f.compound_children, 'compoundLayout', f.compound_layout, 'formula', f.formula, 'numberFormat', f.number_format,
			'readRoleIds', NULLIF(f.read_role_ids, '{}'::text[]),
			'writeRoleIds', NULLIF(f.write_role_ids, '{}'::text[]), 'readGroupIds', NULLIF(f.read_group_ids, '{}'::text[]),
			'writeGroupIds', NULLIF(f.write_group_ids, '{}'::text[]), 'options', COALESCE((SELECT jsonb_agg(jsonb_build_object('id', o.id, 'label', o.label, 'color', o.color, 'disabled', o.disabled, 'parentId', o.parent_id)
				ORDER BY o.position, o.id) FROM field_options o WHERE
				(o.tenant_id, o.project_id, o.type_id, o.field_id) = (f.tenant_id, f.project_id, f.type_id, f.id)
			), '[]'::jsonb)) ORDER BY f.position, f.id)
		FROM field_defs f WHERE (f.tenant_id, f.project_id, f.type_id) = (t.tenant_id, t.project_id, t.id)
	), '[]'::jsonb)`

const projectTypesQuery = `SELECT ` + projectTypeColumns + ` FROM entity_types t WHERE t.tenant_id = $1 AND t.project_id = $2`

func loadProjectTypes(ctx context.Context, tx *sql.Tx, tenantID, projectID string) ([]Type, error) {
	rows, err := tx.QueryContext(ctx, projectTypesQuery+` ORDER BY position, id`, tenantID, projectID)
	return querySpaceRows(rows, err, scanType)
}

func scanType(row scanner) (Type, error) {
	var result Type
	var fields, workflow, policy, readGroups, visibilityRules, overallSchedule []byte
	err := row.Scan(&result.ID, &result.Key, &result.Name, &result.IsTask, &result.Disabled, &result.WorkTimeTracking,
		&workflow, &result.Visibility, &policy, &readGroups, &visibilityRules, &overallSchedule, &fields)
	if err == nil {
		err = json.Unmarshal(fields, &result.Fields)
	}
	if err == nil {
		result.Workflow, err = decodeWorkflow(workflow)
	}
	if err == nil && len(policy) != 0 {
		err = json.Unmarshal(policy, &result.ActionPolicy)
	}
	if err == nil && len(overallSchedule) != 0 {
		err = json.Unmarshal(overallSchedule, &result.OverallSchedule)
	}
	if err == nil {
		err = json.Unmarshal(readGroups, &result.ReadGroupIDs)
		if len(result.ReadGroupIDs) == 0 {
			result.ReadGroupIDs = nil
		}
	}
	if err == nil {
		err = json.Unmarshal(visibilityRules, &result.VisibilityRules)
		if len(result.VisibilityRules) == 0 {
			result.VisibilityRules = nil
		}
	}
	return result, err
}

func loadProjectModules(ctx context.Context, tx *sql.Tx, tenantID, projectID string) ([]Module, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id, type_id, name, COALESCE(icon, ''), hidden, COALESCE(default_view_id, ''), to_jsonb(visible_group_ids) FROM module_defs
		WHERE tenant_id = $1 AND project_id = $2 ORDER BY position, id`, tenantID, projectID)
	return querySpaceRows(rows, err, func(row scanner) (Module, error) {
		var module Module
		var groups []byte
		if err := row.Scan(&module.ID, &module.TypeID, &module.Name, &module.Icon, &module.Hidden, &module.DefaultViewID, &groups); err != nil {
			return Module{}, err
		}
		if err := json.Unmarshal(groups, &module.VisibleGroupIDs); err != nil {
			return Module{}, err
		}
		if len(module.VisibleGroupIDs) == 0 {
			module.VisibleGroupIDs = nil
		}
		return module, nil
	})
}

const relationColumns = `id, name, reverse_name, source_type_id, target_type_id,
	COALESCE(target_field_id, ''), COALESCE(target_option_id, ''), source_max, target_max, hierarchy`

func scanRelation(row scanner) (Relation, error) {
	var item Relation
	err := row.Scan(&item.ID, &item.Name, &item.ReverseName, &item.SourceTypeID, &item.TargetTypeID,
		&item.TargetFieldID, &item.TargetOptionID, &item.SourceMax, &item.TargetMax, &item.Hierarchy)
	return item, err
}

func moduleVisibilityGroupIDs(modules []Module) []string {
	var groups []string
	for _, module := range modules {
		groups = append(groups, module.VisibleGroupIDs...)
	}
	slices.Sort(groups)
	return slices.Compact(groups)
}

func validatePermissionGroupReferences(ctx context.Context, tx *sql.Tx, tenantID, spaceID string, ids []string) (bool, error) {
	if len(ids) == 0 {
		return true, nil
	}
	unique := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		unique[id] = struct{}{}
	}
	var existing int
	err := tx.QueryRowContext(ctx, `SELECT count(*) FROM tenant_permission_groups
		WHERE tenant_id = $1 AND id = ANY($2::text[]) AND (space_id IS NULL OR space_id = $3)`,
		tenantID, slices.Collect(maps.Keys(unique)), spaceID).Scan(&existing)
	return existing == len(unique), err
}

func defaultWorkflow() *Workflow {
	return &Workflow{
		InitialStatusID: "todo",
		Statuses: []WorkflowStatus{
			{ID: "todo", Name: "待开始", Category: "todo"},
			{ID: "in_progress", Name: "进行中", Category: "in_progress"},
			{ID: "done", Name: "已完成", Category: "done"},
		},
		Transitions: []WorkflowTransition{
			{From: "todo", To: "in_progress"},
			{From: "in_progress", To: "todo"},
			{From: "in_progress", To: "done"},
			{From: "done", To: "in_progress"},
		},
	}
}

func decodeWorkflow(raw []byte) (*Workflow, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return defaultWorkflow(), nil
	}
	var result Workflow
	return &result, json.Unmarshal(raw, &result)
}

func indexBy[T any](items []T, id func(T) string) map[string]T {
	return validate.IndexBy(items, id)
}

func sameDefinition[T any](a, b T) bool {
	left, leftErr := json.Marshal(a)
	right, rightErr := json.Marshal(b)
	return leftErr == nil && rightErr == nil && bytes.Equal(left, right)
}

func validDefinitionIDs(ids []string, limit int) bool {
	return validate.ValidDefinitionIDs(ids, limit)
}

func templatePublicationProblem(err error) (*Error, bool) {
	var issue *Error
	ok := errors.As(err, &issue) && (issue.Status == http.StatusBadRequest || issue.Status == http.StatusConflict)
	return issue, ok
}

func cloneTemplateUpgradeMap(source map[string]string) map[string]string {
	if len(source) == 0 {
		return map[string]string{}
	}
	return maps.Clone(source)
}
