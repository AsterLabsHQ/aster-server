package definition

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzread"
)

func validateProjectPublicationInScope(ctx context.Context, tx *sql.Tx, tenantID, spaceID string, definition definitionbiz.ProjectDefinition) error {
	if err := configengine.ValidateProjectPublication(definition); err != nil {
		return err
	}
	return configengine.ValidateSpacePermissionGroupReferences(definition, spaceGroupLookupTx(ctx, tx, tenantID, spaceID))
}

func snapshotSharedViews(ctx context.Context, tx *sql.Tx, tenantID, projectID string, config definitionbiz.ProjectConfig, definition *definitionbiz.ProjectDefinition) ([]configmodel.TemplateViewSnapshot, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id, revision, settings FROM project_views
		WHERE tenant_id = $1 AND project_id = $2 AND visibility = 'shared' AND access_mode = 'project' AND deleted_at IS NULL
		ORDER BY settings->>'name', id`, tenantID, projectID)
	views, err := querySpaceRows(rows, err, func(row scanner) (viewsmodel.SavedView, error) {
		return scanSavedViewRow(row, false)
	})
	if err != nil {
		return nil, err
	}
	return configengine.FilterPortableSharedViews(views, config, definition), nil
}

func filterTemplateReleaseMemberVisibility(ctx context.Context, tx *sql.Tx, actor configmodel.Actor, spaceID string, release *definitionbiz.ProjectTemplateRelease) error {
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

func prepareSharedViewSettings(definition *definitionbiz.ProjectDefinition, previous *viewsmodel.SavedView, input ViewInput) (string, error) {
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

func (s *Service) previewCrossProjectDateRuleBindings(ctx context.Context, tx *sql.Tx, actor configmodel.Actor,
	definition *definitionbiz.ProjectDefinition, bindings []ProjectCrossProjectDateRuleBinding, write bool,
) ([]ProjectCrossProjectDateRuleSlot, []planningmodel.DateRuleBindingVersion, *ConfigurationIssue, error) {
	slots := configengine.ProjectCrossProjectDateRuleSlots(definition)
	if err := planningmodel.ValidateCrossProjectDateRuleBindingSlots(bindings, slots); err != nil {
		return nil, nil, nil, err
	}
	if len(bindings) == 0 {
		return slots, []planningmodel.DateRuleBindingVersion{}, nil, nil
	}
	planningWriter, err := s.requirePlanningWriter()
	if err != nil {
		return nil, nil, nil, err
	}
	planActor := planningActor(actor)
	versions := make([]planningmodel.DateRuleBindingVersion, 0, len(bindings))
	seen := make(map[planningmodel.CrossProjectPlanEndpoint]planningmodel.DateRuleBindingVersion, len(bindings))
	for _, binding := range bindings {
		ref := binding.CrossProjectPlanEndpoint
		version, cached := seen[ref]
		if !cached {
			var err error
			version, err = planningWriter.VerifyEndpoint(ctx, tx, planActor, ref, write)
			if planningmodel.IsProjectCrossProjectDateRuleBindingUnavailable(err) {
				issue := planningmodel.ProjectCrossProjectDateRuleBindingUnavailable()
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

func simulateProjectDefinition(ctx context.Context, tx *sql.Tx, tenantID, projectID string,
	draft definitionbiz.ProjectDefinitionDraft, input definitionbiz.ProjectDefinitionSimulationInput,
) (definitionbiz.ProjectDefinitionSimulationResult, error) {
	var spaceID string
	if err := tx.QueryRowContext(ctx, `SELECT space_id FROM projects WHERE (tenant_id, id) = ($1, $2)`,
		tenantID, projectID).Scan(&spaceID); err != nil {
		return definitionbiz.ProjectDefinitionSimulationResult{}, err
	}
	templates, err := loadTaskTemplatesTx(ctx, tx, tenantID, projectID, draft.BaseProjectRevision)
	if err != nil {
		return definitionbiz.ProjectDefinitionSimulationResult{}, err
	}
	config := configengine.MaterializeProjectDefinition(draft.Configuration)
	config.TaskTemplates, err = configengine.MaterializeTaskTemplateResources(templates, &draft.Configuration, true)
	if err != nil {
		return definitionbiz.ProjectDefinitionSimulationResult{}, err
	}
	defaults, err := loadProjectRoleDefaultBindingsForSimulationTx(ctx, tx, tenantID, projectID)
	if err != nil {
		return definitionbiz.ProjectDefinitionSimulationResult{}, err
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
		return definitionbiz.ProjectDefinitionSimulationResult{}, err
	}
	if result.NodeFlow != nil {
		result.NodeFlow.RecordID = "project-definition-simulation"
	}
	return definitionbiz.ProjectDefinitionSimulationResult{
		TemplateSimulationResult: result,
		ProjectID:                projectID,
		BaseProjectRevision:      draft.BaseProjectRevision,
		RoleDefaultsRevision:     defaults.Revision,
		RestoredFromRevision:     draft.RestoredFromRevision,
	}, nil
}

func simulateTemplateDraft(ctx context.Context, tx *sql.Tx, tenantID, spaceID string,
	bundle configmodel.TemplateBundle, input definitionbiz.TemplateSimulationInput,
) (definitionbiz.TemplateSimulationResult, error) {
	return configengine.ReplayDefinitionSimulation(bundle, input, configengine.SimulationOptions{
		ResolveBusinessLine: resolveSpaceBusinessLineForSimulation(ctx, tx, tenantID, spaceID),
	})
}

func prepareWorkItemTypeReuseDefinition(ctx context.Context, tx *sql.Tx, tenantID, projectID string,
	current, source definitionbiz.ProjectDefinition, sourceTypeID string, groupMappings map[string]string, existing []configmodel.ReuseComponentMapping,
) (definitionbiz.ProjectDefinition, []configmodel.ReuseComponentMapping, string, bool, error) {
	var result definitionbiz.ProjectDefinition
	scope := configScope{tx: tx, tenant: tenantID, project: projectID}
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
	var local definitionbiz.ProjectDefinition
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

func remapReuseDefinitionGroups(definition *definitionbiz.ProjectDefinition, mappings map[string]string) {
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

func captureProjectAutomationTemplatesTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string, config definitionbiz.ProjectConfig, definition *definitionbiz.ProjectDefinition) ([]AutomationTemplate, error) {
	rows, err := tx.QueryContext(ctx, `SELECT h.id, r.name, r.trigger, r.condition_match, r.conditions, r.action, r.actions
		FROM automation_rules h
		JOIN automation_rule_revisions r ON (r.tenant_id, r.project_id, r.rule_id, r.revision) = (h.tenant_id, h.project_id, h.id, h.current_revision)
		WHERE h.tenant_id = $1 AND h.project_id = $2 AND h.deleted_at IS NULL AND NOT EXISTS (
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
		var id, name, conditionMatch string
		var rawTrigger, rawConditions, rawAction, rawActions []byte
		if err := rows.Scan(&id, &name, &rawTrigger, &conditionMatch, &rawConditions, &rawAction, &rawActions); err != nil {
			return nil, err
		}
		var trigger automationmodel.AutomationTrigger
		var conditions []automationmodel.AutomationCondition
		var actions []automationmodel.AutomationAction
		if err := json.Unmarshal(rawTrigger, &trigger); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(rawConditions, &conditions); err != nil {
			return nil, err
		}
		if len(rawActions) > 0 {
			if err := json.Unmarshal(rawActions, &actions); err != nil {
				return nil, err
			}
		} else {
			var action automationmodel.AutomationAction
			if err := json.Unmarshal(rawAction, &action); err != nil {
				return nil, err
			}
			actions = []automationmodel.AutomationAction{action}
		}
		nonPortable := slices.ContainsFunc(actions, func(action automationmodel.AutomationAction) bool {
			return action.Kind == configengine.AutomationSendChannelMessage || action.Kind == configengine.AutomationSendMetricDigest
		})
		if _, exists := seen[id]; exists || nonPortable {
			continue
		}
		if configengine.ValidateAutomationRuleReferences(types, definition, trigger, conditionMatch, conditions, actions) != nil {
			continue
		}
		preset := AutomationTemplate{ID: id, Name: name, Trigger: trigger, ConditionMatch: conditionMatch, Conditions: conditions, Actions: actions}
		preset.SyncActions()
		presets = append(presets, preset)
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
	rows, err := tx.QueryContext(ctx, `SELECT b.binding_key, b.member_id
		FROM project_role_default_binding_members b
		JOIN tenant_members m ON (m.tenant_id, m.id) = (b.tenant_id, b.member_id)
		WHERE (b.tenant_id, b.project_id) = ($1, $2) AND m.disabled_at IS NULL
		ORDER BY b.binding_key COLLATE "C", b.member_id COLLATE "C"`, tenantID, projectID)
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
