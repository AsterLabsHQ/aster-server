package definition

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"slices"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/authzread"
	"ones.local/backend/internal/automationkit"
	"ones.local/backend/internal/definitionkit/configengine"
	"ones.local/backend/internal/definitionkit/configmodel"
	"ones.local/backend/internal/planningkit"
	platformid "ones.local/backend/internal/platform/id"
	"ones.local/backend/internal/viewskit"
)

type definitionConfigRuntime struct {
	service *Service
}

func (r definitionConfigRuntime) NormalizeProjectDefinition(definition *ProjectDefinition) error {
	return configengine.NormalizeProjectDefinition(definition)
}

func (r definitionConfigRuntime) NormalizeConfigWithCatalog(config ProjectConfig, definition *ProjectDefinition) (ProjectConfig, error) {
	return configengine.NormalizeConfigWithCatalog(config, definition)
}

func (r definitionConfigRuntime) NormalizeRecordNumberSeries(series []RecordNumberSeries, projectTypes map[string]Type) ([]RecordNumberSeries, error) {
	return configengine.NormalizeRecordNumberSeries(series, projectTypes)
}

func (r definitionConfigRuntime) NormalizeAutomationTemplates(templates []AutomationTemplate) error {
	return configengine.NormalizeAutomationTemplates(templates)
}

func (r definitionConfigRuntime) NormalizeTaskTemplateDraftEdits(templates []TaskTemplate) error {
	return configengine.NormalizeTaskTemplateDraftEdits(templates)
}

func (r definitionConfigRuntime) MaterializeProjectDefinition(definition ProjectDefinition) ProjectConfig {
	return configengine.MaterializeProjectDefinition(definition)
}

func (r definitionConfigRuntime) MaterializeTaskTemplateResources(templates []TaskTemplate, definition *ProjectDefinition, resolve bool) ([]TaskTemplate, error) {
	return configengine.MaterializeTaskTemplateResources(templates, definition, resolve)
}

func (r definitionConfigRuntime) LoadTaskTemplates(ctx context.Context, tx *sql.Tx, tenantID, projectID string, revision int64) ([]TaskTemplate, error) {
	return loadTaskTemplatesTx(ctx, tx, tenantID, projectID, revision)
}

func (r definitionConfigRuntime) ValidateTaskTemplateCreateForms(definition ProjectDefinition, templates []TaskTemplate) error {
	return configengine.ValidateTaskTemplateCreateForms(definition, templates)
}

func (r definitionConfigRuntime) ValidateAutomationTemplates(templates []AutomationTemplate, types []Type, definition *ProjectDefinition) error {
	return configengine.ValidateAutomationTemplates(templates, types, definition)
}

func (r definitionConfigRuntime) CaptureProjectAutomationTemplates(ctx context.Context, tx *sql.Tx, tenantID, projectID string, config ProjectConfig, definition *ProjectDefinition) ([]AutomationTemplate, error) {
	return captureProjectAutomationTemplatesTx(ctx, tx, tenantID, projectID, config, definition)
}

func (r definitionConfigRuntime) ValidateProjectPublicationInScope(ctx context.Context, tx *sql.Tx, tenantID, spaceID string, definition ProjectDefinition) error {
	if err := configengine.ValidateProjectPublication(definition); err != nil {
		return err
	}
	return configengine.ValidateSpacePermissionGroupReferences(definition, spaceGroupLookupTx(ctx, tx, tenantID, spaceID))
}

func (r definitionConfigRuntime) CollectProjectTemplatePublicationIssues(ctx context.Context, tx *sql.Tx, tenantID, spaceID string, definition ProjectDefinition, visit func(error, TemplatePublicationLocation)) error {
	return configengine.CollectProjectTemplatePublicationIssues(definition, spaceGroupLookupTx(ctx, tx, tenantID, spaceID), visit)
}

func (r definitionConfigRuntime) CollectProjectTemplateSectionIssues(ctx context.Context, tx *sql.Tx, tenantID, spaceID string, bundle configmodel.TemplateBundle, visit func(error, TemplatePublicationLocation)) error {
	return configengine.CollectProjectTemplateSectionIssues(bundle, spaceGroupLookupTx(ctx, tx, tenantID, spaceID), visit)
}

func (r definitionConfigRuntime) CheckConfigCompatibility(ctx context.Context, tx *sql.Tx, tenantID, projectID string, previous, next ProjectConfig) error {
	return (runtimeConfigScope{tx: tx, tenant: tenantID, project: projectID}).checkCompatibility(ctx, previous, next)
}

func (r definitionConfigRuntime) CheckModuleDefaultViews(ctx context.Context, tx *sql.Tx, tenantID, projectID string, previous, next ProjectConfig, prior, target *ProjectDefinition) error {
	return (runtimeConfigScope{tx: tx, tenant: tenantID, project: projectID}).checkModuleDefaultViews(ctx, previous, next, prior, target)
}

func (r definitionConfigRuntime) CheckDefinitionViews(ctx context.Context, tx *sql.Tx, tenantID, projectID string, previous, next ProjectConfig, prior, target *ProjectDefinition) error {
	return (runtimeConfigScope{tx: tx, tenant: tenantID, project: projectID}).checkDefinitionViews(ctx, previous, next, prior, target)
}

func (r definitionConfigRuntime) RequireProjectViewCriteriaPolicyChange(role string, prior, target *ProjectDefinition) error {
	return configengine.RequireProjectViewCriteriaPolicyChange(role, prior, target)
}

func (r definitionConfigRuntime) BuildRecordFlowSnapshot(definition ProjectDefinition, kind ProjectWorkItemType, workflowID string) ([]byte, error) {
	return configengine.BuildRecordFlowSnapshot(definition, kind, workflowID)
}

func (r definitionConfigRuntime) SnapshotSharedViews(ctx context.Context, tx *sql.Tx, tenantID, projectID string, config ProjectConfig, definition *ProjectDefinition) ([]configmodel.TemplateViewSnapshot, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id, revision, settings FROM project_views
		WHERE tenant_id = $1 AND project_id = $2 AND visibility = 'shared' AND access_mode = 'project' AND deleted_at IS NULL
		ORDER BY settings->>'name', id`, tenantID, projectID)
	views, err := querySpaceRows(rows, err, func(row scanner) (viewskit.SavedView, error) {
		return scanSavedViewRow(row, false)
	})
	if err != nil {
		return nil, err
	}
	return configengine.FilterPortableSharedViews(views, config, definition), nil
}

func (r definitionConfigRuntime) NormalizeTemplateViewSnapshots(views []configmodel.TemplateViewSnapshot) error {
	return configengine.NormalizeTemplateViewSnapshots(views)
}

func (r definitionConfigRuntime) NormalizeTemplateViewScope(input *ViewInput) error {
	return configengine.NormalizeTemplateViewScope(input)
}

func (r definitionConfigRuntime) NormalizeTemplateDraftSharedViews(views []configmodel.TemplateViewSnapshot) error {
	return configengine.NormalizeTemplateDraftSharedViews(views)
}

func (r definitionConfigRuntime) ValidateTemplateCreationViews(config ProjectConfig, definition *ProjectDefinition, views []configmodel.TemplateViewSnapshot) error {
	return configengine.ValidateTemplateCreationViews(config, definition, views)
}

func (r definitionConfigRuntime) ValidateTemplatePublicationViews(config ProjectConfig, definition *ProjectDefinition, views []configmodel.TemplateViewSnapshot) error {
	return configengine.ValidateTemplatePublicationViews(config, definition, views)
}

func (r definitionConfigRuntime) RedactTemplatePreview(includeRestricted bool, bundle configmodel.TemplateBundle) (ProjectConfig, *ProjectDefinition, []configmodel.TemplateViewSnapshot) {
	return configengine.RedactTemplatePreview(includeRestricted, bundle)
}

func (r definitionConfigRuntime) FilterTemplateReleaseMemberVisibility(ctx context.Context, tx *sql.Tx, actor configmodel.Actor, spaceID string, release *ProjectTemplateRelease) error {
	var groups []string
	if actor.Kind() != authz.Installation {
		var err error
		groups, err = authzread.ActivePermissionGroupIDs(ctx, tx, actor.Subject, "", spaceID)
		if err != nil {
			return err
		}
	}
	configengine.FilterProjectTemplateReleaseGroupRestrictedTypes(release, groups)
	release.Configuration.Modules = configengine.FilterModulesByGroups(release.Configuration.Modules, groups)
	return nil
}

func (r definitionConfigRuntime) PrepareSharedViewSettings(definition *ProjectDefinition, previous *viewskit.SavedView, input ViewInput) (string, error) {
	var binding string
	var err error
	if previous != nil {
		binding, err = configengine.TemplateUpgradeTreeViewBinding(definition, *previous, input)
	} else {
		binding, err = configengine.BindProjectTreeView(definition, input)
	}
	if err != nil {
		return "", err
	}
	encoded, err := configengine.MarshalProjectViewSettings(input, binding)
	if err != nil {
		return "", err
	}
	return string(encoded), nil
}

func (r definitionConfigRuntime) ReadTemplateUpgradeProjectViews(ctx context.Context, tx *sql.Tx, tenantID, projectID string) ([]viewskit.SavedView, error) {
	return readTemplateUpgradeProjectViewsTx(ctx, runtimeConfigScope{tx: tx, tenant: tenantID, project: projectID})
}

func (r definitionConfigRuntime) CheckTemplateUpgradeViews(ctx context.Context, tx *sql.Tx, tenantID, projectID string,
	previousConfig, nextConfig ProjectConfig, prior, target *ProjectDefinition,
	previousViews []viewskit.SavedView, nextViews []configmodel.TemplateViewSnapshot,
) error {
	return (runtimeConfigScope{tx: tx, tenant: tenantID, project: projectID}).checkTemplateUpgradeViews(
		ctx, previousConfig, nextConfig, prior, target, previousViews, nextViews)
}

func (r definitionConfigRuntime) PreviewCrossProjectDateRuleBindings(ctx context.Context, tx *sql.Tx, actor configmodel.Actor,
	definition *ProjectDefinition, bindings []ProjectCrossProjectDateRuleBinding, write bool,
) ([]ProjectCrossProjectDateRuleSlot, []planningkit.DateRuleBindingVersion, *ConfigurationIssue, error) {
	slots := configengine.ProjectCrossProjectDateRuleSlots(definition)
	if err := planningkit.ValidateCrossProjectDateRuleBindingSlots(bindings, slots); err != nil {
		return nil, nil, nil, err
	}
	if len(bindings) == 0 {
		return slots, []planningkit.DateRuleBindingVersion{}, nil, nil
	}
	if r.service == nil || r.service.planningWriter == nil {
		return nil, nil, nil, errors.New("definition service has no planning writer")
	}
	planActor := planningActor(actor)
	versions := make([]planningkit.DateRuleBindingVersion, 0, len(bindings))
	seen := make(map[planningkit.CrossProjectPlanEndpoint]planningkit.DateRuleBindingVersion, len(bindings))
	for _, binding := range bindings {
		ref := binding.CrossProjectPlanEndpoint
		version, cached := seen[ref]
		if !cached {
			var err error
			version, err = r.service.planningWriter.VerifyEndpoint(ctx, tx, planActor, ref, write)
			if planningkit.IsProjectCrossProjectDateRuleBindingUnavailable(err) {
				issue := planningkit.ProjectCrossProjectDateRuleBindingUnavailable()
				return slots, nil, &ConfigurationIssue{Code: issue.Code, Message: issue.Message}, nil
			}
			if err != nil {
				return nil, nil, nil, err
			}
			seen[ref] = version
		}
		versions = append(versions, version)
	}
	return slots, versions, nil, nil
}

func (r definitionConfigRuntime) TemplateOffersSamples(templateID string) bool {
	return configengine.TemplateOffersSamples(templateID)
}

func (r definitionConfigRuntime) TemplateSampleTypeIssues(templateID string, types []Type) []ConfigurationIssue {
	return configengine.TemplateSampleTypeIssues(templateID, types)
}

func (r definitionConfigRuntime) SimulateProjectDefinition(ctx context.Context, tx *sql.Tx, tenantID, projectID, _ string,
	draft ProjectDefinitionDraft, input ProjectDefinitionSimulationInput,
) (ProjectDefinitionSimulationResult, error) {
	var spaceID string
	if err := tx.QueryRowContext(ctx, `SELECT space_id FROM projects WHERE (tenant_id, id) = ($1, $2)`,
		tenantID, projectID).Scan(&spaceID); err != nil {
		return ProjectDefinitionSimulationResult{}, err
	}
	templates, err := loadTaskTemplatesTx(ctx, tx, tenantID, projectID, draft.BaseProjectRevision)
	if err != nil {
		return ProjectDefinitionSimulationResult{}, err
	}
	config := configengine.MaterializeProjectDefinition(draft.Configuration)
	config.TaskTemplates, err = configengine.MaterializeTaskTemplateResources(templates, &draft.Configuration, true)
	if err != nil {
		return ProjectDefinitionSimulationResult{}, err
	}
	defaults, err := loadProjectRoleDefaultBindingsForSimulationTx(ctx, tx, tenantID, projectID)
	if err != nil {
		return ProjectDefinitionSimulationResult{}, err
	}
	liveBindings := make(map[string][]string, len(defaults.Bindings))
	for _, binding := range defaults.Bindings {
		liveBindings[binding.Key] = binding.MemberIDs
	}
	roleBindings := maps.Clone(liveBindings)
	maps.Copy(roleBindings, input.RoleDefaultBindings)
	nodeBindings := maps.Clone(liveBindings)
	maps.Copy(nodeBindings, input.NodeAssigneeBindings)
	sample := input.TemplateSimulationInput
	sample.NodeAssigneeBindings = nodeBindings
	result, err := configengine.ReplayDefinitionSimulation(
		configmodel.TemplateBundle{Config: config, Definition: draft.Configuration},
		sample,
		configengine.SimulationOptions{
			RoleDefaultBindings: roleBindings,
			ResolveBusinessLine: resolveSpaceBusinessLineForSimulation(ctx, tx, tenantID, spaceID),
		},
	)
	if err != nil {
		return ProjectDefinitionSimulationResult{}, err
	}
	if result.NodeFlow != nil {
		result.NodeFlow.RecordID = "project-definition-simulation"
	}
	return ProjectDefinitionSimulationResult{
		TemplateSimulationResult: result,
		ProjectID:                projectID,
		BaseProjectRevision:      draft.BaseProjectRevision,
		RoleDefaultsRevision:     defaults.Revision,
		RestoredFromRevision:     draft.RestoredFromRevision,
	}, nil
}

func (r definitionConfigRuntime) SimulateTemplateDraft(ctx context.Context, tx *sql.Tx, tenantID, spaceID string,
	bundle configmodel.TemplateBundle, input TemplateSimulationInput,
) (TemplateSimulationResult, error) {
	return configengine.ReplayDefinitionSimulation(bundle, input, configengine.SimulationOptions{
		ResolveBusinessLine: resolveSpaceBusinessLineForSimulation(ctx, tx, tenantID, spaceID),
	})
}

func (r definitionConfigRuntime) ValidateTemplateSimulationInput(input TemplateSimulationInput) error {
	return configengine.ValidateTemplateSimulationInput(input)
}

func (r definitionConfigRuntime) DiffProjectDefinitions(previous, proposed ProjectDefinition) ([]ProjectDefinitionPublishChange, map[string]bool, map[string]bool) {
	return configengine.DiffProjectDefinitions(previous, proposed)
}

func (r definitionConfigRuntime) CompareProjectDefinitionHistory(previous, next ProjectDefinition) ([]ProjectDefinitionReleaseChange, error) {
	return configengine.CompareProjectDefinitionHistory(previous, next)
}

func (r definitionConfigRuntime) CheckWorkItemTypeReuseClaims(current, proposed ProjectDefinition, claims []configmodel.ReuseComponentMapping) error {
	return configengine.CheckWorkItemTypeReuseClaims(current, proposed, claims)
}

func (r definitionConfigRuntime) ExtractWorkItemTypeReuseClosure(definition ProjectDefinition, typeID string) (ProjectDefinition, error) {
	return configengine.ExtractWorkItemTypeReuseClosure(definition, typeID)
}

func (r definitionConfigRuntime) PrepareWorkItemTypeReuseDefinition(ctx context.Context, tx *sql.Tx, tenantID, projectID string,
	current, source ProjectDefinition, sourceTypeID string, groupMappings map[string]string, existing []configmodel.ReuseComponentMapping,
) (ProjectDefinition, []configmodel.ReuseComponentMapping, string, bool, error) {
	var result ProjectDefinition
	scope := runtimeConfigScope{tx: tx, tenant: tenantID, project: projectID}
	mappings := make([]reuseComponentState, len(existing))
	mappedBySource := make(map[ProjectTemplateImportReference]reuseComponentState, len(existing))
	mappedByLocal := make(map[ProjectTemplateImportReference]reuseComponentState, len(existing))
	for i, item := range existing {
		m := reuseComponentState{source: item.Source, local: item.Local, key: item.Key, claimed: item.Claimed}
		mappings[i] = m
		mappedBySource[m.source], mappedByLocal[m.local] = m, m
	}
	currentComponents := configengine.ProjectImportComponents(current)
	currentByID := configengine.DefinitionComponentIndex(currentComponents)
	components := configengine.ProjectImportComponents(source)
	retained, err := scope.retainRetiredReviewComponents(ctx, sourceTypeID, currentByID, configengine.DefinitionComponentIndex(components), mappings)
	if err != nil {
		return result, nil, "", false, err
	}
	occupiedKeys := make(map[ProjectTemplateImportReference]bool, len(currentComponents)+len(mappings))
	mappingCount := 0
	for _, component := range currentComponents {
		if mapping := mappedByLocal[component.Ref]; mapping.claimed {
			mappingCount++
			if !retained[component.Ref] {
				continue
			}
		}
		occupiedKeys[ProjectTemplateImportReference{Kind: component.Ref.Kind, ID: component.Key}] = true
		configengine.AppendProjectImportComponent(&result, component)
	}
	for _, mapping := range mappings {
		if mapping.key != "" {
			occupiedKeys[ProjectTemplateImportReference{Kind: mapping.local.Kind, ID: mapping.key}] = true
		}
	}
	selected := make([]configmodel.ReuseComponentMapping, 0, len(components))
	ids := make(map[ProjectTemplateImportReference]string, len(components))
	for _, component := range components {
		mapping, exists := mappedBySource[component.Ref]
		_, localExists := currentByID[mapping.local]
		if !exists || (!mapping.claimed && localExists) {
			id, err := platformid.NewString()
			if err != nil {
				return result, nil, "", false, err
			}
			mapping = reuseComponentState{source: component.Ref, local: ProjectTemplateImportReference{Kind: component.Ref.Kind, ID: id}, key: component.Key}
			if component.Ref.Kind == configengine.ProjectDefinitionReviewElement {
				mapping.key = "reuse-" + id
				mapping.local.ID = mapping.key
			} else if component.Key != "" {
				key := ProjectTemplateImportReference{Kind: component.Ref.Kind, ID: component.Key}
				if occupiedKeys[key] {
					key.ID = "reuse-" + id
					mapping.key = key.ID
				}
				occupiedKeys[key] = true
			}
		}
		mapping.claimed = true
		selected = append(selected, configmodel.ReuseComponentMapping{
			Source:  mapping.source,
			Local:   mapping.local,
			Key:     mapping.key,
			Claimed: true,
		})
		ids[component.Ref] = mapping.local.ID
	}
	var local ProjectDefinition
	for i, component := range components {
		configengine.AppendProjectImportComponent(&local, configengine.RewriteProjectImportComponent(component, ids, selected[i].Key, component.Name))
	}
	remapReuseDefinitionGroups(&local, groupMappings)
	if err := configengine.NormalizeProjectDefinition(&local); err != nil {
		return result, nil, "", false, err
	}
	changed := mappingCount != len(selected)
	for _, component := range configengine.ProjectImportComponents(local) {
		previous := currentByID[component.Ref]
		changed = changed || !sameDefinition(previous.Definition, component.Definition)
		configengine.AppendProjectImportComponent(&result, component)
	}
	if err := configengine.NormalizeProjectDefinition(&result); err != nil {
		return result, nil, "", false, err
	}
	targetTypeID := ids[ProjectTemplateImportReference{Kind: configengine.ProjectDefinitionType, ID: sourceTypeID}]
	return result, selected, targetTypeID, changed, nil
}

func (r definitionConfigRuntime) PlanProjectTemplateImport(source, target configmodel.TemplateBundle,
	selections []ProjectTemplateImportReference, renames []ProjectTemplateImportRename,
) (configmodel.TemplateBundle, []ProjectTemplateImportItem, error) {
	return configengine.PlanProjectTemplateImport(source, target, selections, renames)
}

func (r definitionConfigRuntime) ProjectTemplateImportSubset(merged configmodel.TemplateBundle, items []ProjectTemplateImportItem) configmodel.TemplateBundle {
	return configengine.ProjectTemplateImportSubset(merged, items)
}

func (r definitionConfigRuntime) MergeTemplateUpgradeContents(base, local, incoming configmodel.TemplateBundle,
	resolutions map[string]string, protected map[string]bool,
) (configmodel.TemplateBundle, []ProjectTemplateUpgradeChange, error) {
	return configengine.MergeTemplateUpgradeContents(base, local, incoming, resolutions, protected)
}

func (r definitionConfigRuntime) CloneWorkItemVisibilityRules(rules []WorkItemVisibilityRule) []WorkItemVisibilityRule {
	return configengine.CloneWorkItemVisibilityRules(rules)
}

func remapReuseDefinitionGroups(definition *ProjectDefinition, mappings map[string]string) {
	if len(mappings) == 0 {
		return
	}
	definition.Types = slices.Clone(definition.Types)
	remap := func(ids []string) []string {
		result := make([]string, len(ids))
		for i, id := range ids {
			result[i] = id
			if target, replaced := mappings[id]; replaced {
				result[i] = target
			}
		}
		slices.Sort(result)
		return slices.Compact(result)
	}
	for i := range definition.Types {
		kind := &definition.Types[i]
		if len(kind.ReadGroupIDs) > 0 {
			kind.ReadGroupIDs = remap(kind.ReadGroupIDs)
		}
		kind.VisibilityRules = configengine.CloneWorkItemVisibilityRules(kind.VisibilityRules)
		for j := range kind.VisibilityRules {
			if len(kind.VisibilityRules[j].GroupIDs) > 0 {
				kind.VisibilityRules[j].GroupIDs = remap(kind.VisibilityRules[j].GroupIDs)
			}
		}
		kind.FieldBindings = slices.Clone(kind.FieldBindings)
		for j := range kind.FieldBindings {
			binding := &kind.FieldBindings[j]
			if len(binding.ReadGroupIDs) > 0 {
				binding.ReadGroupIDs = remap(binding.ReadGroupIDs)
			}
			if len(binding.WriteGroupIDs) > 0 {
				binding.WriteGroupIDs = remap(binding.WriteGroupIDs)
			}
		}
		if kind.ActionPolicy != nil {
			policy := *kind.ActionPolicy
			kind.ActionPolicy = &policy
			for _, rule := range policy.RuleSlots() {
				if *rule != nil && len((*rule).GroupIDs) > 0 {
					copied := **rule
					copied.GroupIDs = remap(copied.GroupIDs)
					*rule = &copied
				}
			}
		}
	}
}

func spaceGroupLookupTx(ctx context.Context, tx *sql.Tx, tenantID, spaceID string) configengine.SpaceGroupLookup {
	return func(ids []string) (map[string]bool, error) {
		if len(ids) == 0 {
			return map[string]bool{}, nil
		}
		rows, err := tx.QueryContext(ctx, `SELECT id FROM tenant_permission_groups WHERE tenant_id = $1 AND id = ANY($2::text[])
			AND (space_id IS NULL OR space_id = $3)`, tenantID, ids, spaceID)
		found, err := querySpaceRows(rows, err, func(row scanner) (string, error) {
			var id string
			err := row.Scan(&id)
			return id, err
		})
		if err != nil {
			return nil, err
		}
		existing := make(map[string]bool, len(found))
		for _, id := range found {
			existing[id] = true
		}
		return existing, nil
	}
}

func loadTaskTemplatesTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string, revision int64) ([]TaskTemplate, error) {
	if revision <= 0 {
		return []TaskTemplate{}, nil
	}
	var raw []byte
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(snapshot->'taskTemplates', '[]'::jsonb) FROM project_config_revisions
		WHERE (tenant_id, project_id, revision) = ($1, $2, $3)`, tenantID, projectID, revision).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return []TaskTemplate{}, nil
	}
	if err != nil {
		return nil, err
	}
	var templates []TaskTemplate
	if err := json.Unmarshal(raw, &templates); err != nil {
		return nil, err
	}
	if templates == nil {
		templates = []TaskTemplate{}
	}
	return templates, nil
}

func captureProjectAutomationTemplatesTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string, config ProjectConfig, definition *ProjectDefinition) ([]AutomationTemplate, error) {
	rows, err := tx.QueryContext(ctx, `SELECT h.id, r.name, r.trigger, r.conditions, r.action
		FROM automation_rules h
		JOIN automation_rule_revisions r ON (r.tenant_id, r.project_id, r.rule_id, r.revision) = (h.tenant_id, h.project_id, h.id, h.current_revision)
		WHERE h.tenant_id = $1 AND h.project_id = $2 AND NOT EXISTS (
			SELECT 1 FROM automation_template_activations a
			WHERE (a.tenant_id, a.project_id, a.rule_id) = (h.tenant_id, h.project_id, h.id)
		) ORDER BY h.id`, tenantID, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	presets := config.AutomationTemplates
	seen := indexBy(presets, func(preset AutomationTemplate) string { return preset.ID })
	types := indexBy(config.Types, func(kind Type) string { return kind.ID })
	for rows.Next() {
		var id, name string
		var rawTrigger, rawConditions, rawAction []byte
		if err := rows.Scan(&id, &name, &rawTrigger, &rawConditions, &rawAction); err != nil {
			return nil, err
		}
		var trigger automationkit.AutomationTrigger
		var conditions []automationkit.AutomationCondition
		var action automationkit.AutomationAction
		if err := json.Unmarshal(rawTrigger, &trigger); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(rawConditions, &conditions); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(rawAction, &action); err != nil {
			return nil, err
		}
		if _, exists := seen[id]; exists || action.Kind == configengine.AutomationSendChannelMessage || action.Kind == configengine.AutomationSendMetricDigest {
			continue
		}
		if configengine.ValidateAutomationReferences(types, definition, trigger, conditions, action) != nil {
			continue
		}
		presets = append(presets, AutomationTemplate{ID: id, Name: name, Trigger: trigger, Conditions: conditions, Action: action})
		if len(presets) > configengine.MaxAutomationTemplates {
			break
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := configengine.NormalizeAutomationTemplates(presets); err != nil {
		return nil, err
	}
	return presets, nil
}

func resolveSpaceBusinessLineForSimulation(ctx context.Context, tx *sql.Tx, tenantID, spaceID string) configengine.BusinessLineResolver {
	return func(policy *ProjectBusinessLineForm, values map[string]json.RawMessage, lineID string, skipDefault bool) (configengine.BusinessLineSelection, error) {
		if policy != nil && policy.CreateMode == configengine.ProjectBusinessLineCreateHidden && (lineID != "" || skipDefault) {
			return configengine.BusinessLineSelection{}, &Error{Status: 403, Code: "business_line_create_field_hidden", Message: "当前创建表单由项目配置业务线"}
		}
		if skipDefault && (lineID != "" || policy == nil || policy.DefaultRoutingKey == "") {
			return configengine.BusinessLineSelection{}, invalid("invalid_business_line_default_choice", "仅在使用可见的业务线默认值时可以选择不采用默认值")
		}
		useDefault := lineID == "" && !skipDefault && policy != nil && policy.DefaultRoutingKey != ""
		if lineID == "" && !useDefault {
			return configengine.BusinessLineSelection{}, configengine.RequireCreateBusinessLine(policy, values)
		}
		directory, err := readBusinessLineDirectory(ctx, tx, tenantID, spaceID, false)
		if err != nil {
			return configengine.BusinessLineSelection{}, err
		}
		if lineID != "" {
			if directory.Revision == 0 {
				return configengine.BusinessLineSelection{}, configengine.UnavailableBusinessLine()
			}
			for _, item := range directory.Items {
				if item.ID == lineID && item.Active {
					return configengine.BusinessLineSelection{
						ID:                  item.ID,
						RoutingKey:          item.RoutingKey,
						AncestorRoutingKeys: configengine.BusinessLineAncestorRoutingKeys(directory.Items, item),
					}, nil
				}
			}
			return configengine.BusinessLineSelection{}, configengine.UnavailableBusinessLine()
		}
		if directory.Revision == 0 {
			return configengine.BusinessLineSelection{}, configengine.CreateBusinessLineDefaultError(configengine.BusinessLineDefaultUnavailable)
		}
		match, issue := configengine.DefaultBusinessLine(directory.Items, policy.DefaultRoutingKey)
		if issue != "" {
			return configengine.BusinessLineSelection{}, configengine.CreateBusinessLineDefaultError(issue)
		}
		return configengine.BusinessLineSelection{
			ID:                  match.ID,
			RoutingKey:          match.RoutingKey,
			AncestorRoutingKeys: configengine.BusinessLineAncestorRoutingKeys(directory.Items, match),
		}, nil
	}
}

type simulationRoleDefaultBinding struct {
	Key       string
	MemberIDs []string
}

type simulationRoleDefaultBindings struct {
	Revision int64
	Bindings []simulationRoleDefaultBinding
}

func loadProjectRoleDefaultBindingsForSimulationTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string) (simulationRoleDefaultBindings, error) {
	var revision int64
	err := tx.QueryRowContext(ctx, `SELECT revision FROM project_role_default_binding_revisions
		WHERE (tenant_id, project_id) = ($1, $2)`, tenantID, projectID).Scan(&revision)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return simulationRoleDefaultBindings{}, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT binding_key, member_id FROM project_role_default_binding_members
		WHERE (tenant_id, project_id) = ($1, $2) ORDER BY binding_key, position, member_id`, tenantID, projectID)
	type bindingRow struct{ key, memberID string }
	items, err := querySpaceRows(rows, err, func(row scanner) (bindingRow, error) {
		var r bindingRow
		err := row.Scan(&r.key, &r.memberID)
		return r, err
	})
	if err != nil {
		return simulationRoleDefaultBindings{}, err
	}
	bindings := make([]simulationRoleDefaultBinding, 0)
	byKey := make(map[string]int)
	for _, item := range items {
		idx, ok := byKey[item.key]
		if !ok {
			idx = len(bindings)
			byKey[item.key] = idx
			bindings = append(bindings, simulationRoleDefaultBinding{Key: item.key})
		}
		bindings[idx].MemberIDs = append(bindings[idx].MemberIDs, item.memberID)
	}
	return simulationRoleDefaultBindings{Revision: revision, Bindings: bindings}, nil
}
