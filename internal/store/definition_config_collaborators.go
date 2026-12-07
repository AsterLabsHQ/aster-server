package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/definitionkit/configmodel"
	"ones.local/backend/internal/planningkit"
	"ones.local/backend/internal/viewskit"
)

func principalFromConfigActor(actor configmodel.Actor) (Principal, error) {
	principal := Principal{TenantID: actor.TenantID(), MemberID: actor.MemberID(), RequestID: actor.RequestID}
	if actor.Kind() == authz.Installation {
		var err error
		principal, err = PrincipalFromInstallationBearer(actor.Bearer)
		if err != nil {
			return Principal{}, err
		}
		principal.RequestID = actor.RequestID
	}
	return principal, nil
}

// PersistRecordNumberSeriesTx writes immutable work-item number series rows
// inside the caller's definition publication transaction until workitem extracts.
func PersistRecordNumberSeriesTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string, series []RecordNumberSeries) error {
	if len(series) == 0 {
		return nil
	}
	ids, prefixes := make([]string, 0, len(series)), make([]string, 0, len(series))
	for _, entry := range series {
		ids, prefixes = append(ids, entry.ID), append(prefixes, entry.Prefix)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO project_record_number_series (tenant_id, project_id, id, prefix, next_number)
		SELECT $1, $2, series.id, series.prefix, 1 FROM unnest($3::text[], $4::text[]) AS series(id, prefix)
		ON CONFLICT DO NOTHING`, tenantID, projectID, ids, prefixes); err != nil {
		return err
	}
	// Verify immutable associations, including series absent from the current configuration.
	var exact bool
	if err := tx.QueryRowContext(ctx, `SELECT count(*) = $5 FROM project_record_number_series stored
		JOIN unnest($3::text[], $4::text[]) AS series(id, prefix) USING (id, prefix)
		WHERE stored.tenant_id = $1 AND stored.project_id = $2`, tenantID, projectID, ids, prefixes, int64(len(series))).Scan(&exact); err != nil {
		return err
	}
	if !exact {
		return conflict("record_number_series_conflict", "编号系列的前缀不能修改，已使用的前缀不能分配给新系列")
	}
	return nil
}

// DefinitionTemplateSampleSeeder returns the work-item sample seeder bound to
// repo's notification and record-flow writers for project creation.
func DefinitionTemplateSampleSeeder(repo *Store) configmodel.TemplateSampleSeeder {
	return func(ctx context.Context, tx *sql.Tx, actor configmodel.Actor, projectID string, revision int64, templateID string) error {
		if repo != nil {
			ctx = repo.withNotificationWriter(ctx)
		}
		principal, err := principalFromConfigActor(actor)
		if err != nil {
			return err
		}
		return seedProjectTemplateSamples(ctx, tx, principal, projectID, revision, templateID)
	}
}

type definitionRoleDefaultCollaborator struct{}

// DefinitionRoleDefaultCollaborator validates and prunes work-item project role
// default bindings inside definition publication transactions.
func DefinitionRoleDefaultCollaborator() configmodel.ProjectRoleDefaultCollaborator {
	return definitionRoleDefaultCollaborator{}
}

func (definitionRoleDefaultCollaborator) KeyLimits(definition *ProjectDefinition) map[string]int {
	return projectRoleDefaultKeyLimits(definition)
}

func (definitionRoleDefaultCollaborator) CheckAdoption(ctx context.Context, tx *sql.Tx, tenantID, projectID string, limits map[string]int) error {
	bindings, err := loadProjectRoleDefaultBindings(ctx, tx, tenantID, projectID)
	if err != nil {
		return err
	}
	return checkProjectRoleDefaultAdoption(bindings, limits)
}

func (definitionRoleDefaultCollaborator) PruneBindings(ctx context.Context, tx *sql.Tx, tenantID, projectID string, limits map[string]int) error {
	return pruneProjectRoleDefaultBindings(ctx, tx, tenantID, projectID, limits)
}

type definitionWorkflowUpgradeExecutor struct {
	repo *Store
}

// DefinitionWorkflowUpgradeExecutor counts and executes per-batch work-item
// workflow migrations for definition's workflow-upgrade preview and worker.
func DefinitionWorkflowUpgradeExecutor(repo *Store) configmodel.WorkflowUpgradeBatchExecutor {
	return definitionWorkflowUpgradeExecutor{repo: repo}
}

func (e definitionWorkflowUpgradeExecutor) CountWorkflowUpgrades(ctx context.Context, tx *sql.Tx, actor configmodel.Actor,
	projectID, role string, definition ProjectDefinition, revision int64,
) (ProjectWorkflowUpgradeCounts, error) {
	if e.repo != nil {
		ctx = e.repo.withNotificationWriter(ctx)
	}
	principal, err := principalFromConfigActor(actor)
	if err != nil {
		return ProjectWorkflowUpgradeCounts{}, err
	}
	scope := configScope{tx: tx, tenant: principal.TenantID, project: projectID}
	return scope.countProjectWorkflowUpgrade(ctx, principal, definition, revision, role)
}

func (e definitionWorkflowUpgradeExecutor) RunWorkflowUpgradeBatch(ctx context.Context, tx *sql.Tx, actor configmodel.Actor,
	projectID, role string, revision, targetRevision int64, after, typeID string, definition ProjectDefinition,
) (configmodel.WorkflowUpgradeBatchResult, error) {
	if e.repo != nil {
		ctx = e.repo.withNotificationWriter(ctx)
	}
	principal, err := principalFromConfigActor(actor)
	if err != nil {
		return configmodel.WorkflowUpgradeBatchResult{}, err
	}
	scope := configScope{tx: tx, tenant: principal.TenantID, project: projectID}
	runtime := workflowUpgradeScope(scope, principal, definition, revision, role, true)
	candidates, err := listWorkflowUpgradeCandidates(ctx, runtime, targetRevision, after, typeID)
	if err != nil {
		return configmodel.WorkflowUpgradeBatchResult{}, err
	}
	result := configmodel.WorkflowUpgradeBatchResult{
		CandidateCount: len(candidates),
		BatchLimit:     maxRecordWorkflowMigrationBatch,
	}
	if len(candidates) == 0 {
		return result, nil
	}
	result.LastRecordID = candidates[len(candidates)-1].id
	selected, outcomes, err := assessWorkflowUpgradeCandidates(ctx, runtime, candidates)
	if err != nil {
		return configmodel.WorkflowUpgradeBatchResult{}, err
	}
	if len(selected) > 0 {
		entries, err := planAutomaticWorkflowUpgrade(ctx, runtime, selected)
		if err != nil {
			return configmodel.WorkflowUpgradeBatchResult{}, err
		}
		eligible := make([]recordWorkflowMigrationEntry, 0, len(entries))
		for _, entry := range entries {
			if entry.item.Action == "unchanged" && len(entry.item.Issues) == 0 {
				continue
			}
			item := RecordWorkflowMigrationOutcome{
				RecordID: entry.item.RecordID,
				Status:   "needs_confirmation",
				Issues:   sliceOrEmpty(entry.item.Issues),
			}
			if entry.canMigrate() {
				eligible = append(eligible, entry)
				item.Status = "upgraded"
			}
			outcomes = append(outcomes, item)
		}
		if len(eligible) != 0 {
			if _, err := runtime.apply(ctx, eligible); err != nil {
				return configmodel.WorkflowUpgradeBatchResult{}, err
			}
		}
	}
	result.Outcomes = outcomes
	return result, nil
}

type definitionConfigRuntime struct{}

// DefinitionConfigRuntime returns the read-only and pure validation,
// compilation, simulation, compatibility, diff, import-plan, and merge engine
// backing domain/definition until workitem and planning read models extract.
func DefinitionConfigRuntime() configmodel.ConfigRuntime {
	return definitionConfigRuntime{}
}

func templateContentsFromBundle(bundle configmodel.TemplateBundle) projectTemplateContents {
	return projectTemplateContents{
		config:     bundle.Config,
		definition: bundle.Definition,
		views:      bundle.Views,
	}
}

func templateBundleFromContents(contents projectTemplateContents) configmodel.TemplateBundle {
	return configmodel.TemplateBundle{
		Config:     contents.config,
		Definition: contents.definition,
		Views:      contents.views,
	}
}

func (definitionConfigRuntime) NormalizeProjectDefinition(definition *ProjectDefinition) error {
	return normalizeProjectDefinition(definition)
}

func (definitionConfigRuntime) NormalizeConfigWithCatalog(config ProjectConfig, definition *ProjectDefinition) (ProjectConfig, error) {
	return normalizeConfigWithCatalog(config, definition)
}

func (definitionConfigRuntime) NormalizeRecordNumberSeries(series []RecordNumberSeries, projectTypes map[string]Type) ([]RecordNumberSeries, error) {
	return normalizeRecordNumberSeries(series, projectTypes)
}

func (definitionConfigRuntime) NormalizeAutomationTemplates(templates []AutomationTemplate) error {
	return normalizeAutomationTemplates(templates)
}

func (definitionConfigRuntime) NormalizeTaskTemplateDraftEdits(templates []TaskTemplate) error {
	for i := range templates {
		pack := &templates[i]
		if err := validateTaskTemplateNodeDependencyShape(*pack); err != nil {
			return err
		}
		if err := normalizeTaskTemplateScheduleRules(pack); err != nil {
			return err
		}
		pack.Items = slices.Clone(pack.Items)
		for j := range pack.Items {
			if nodeID := pack.Items[j].OwnerNodeID; nodeID != "" && !configIdentifier.MatchString(nodeID) {
				return invalidTaskTemplateOwnerNode()
			}
			if err := normalizeTaskTemplateScheduleExclusions(&pack.Items[j]); err != nil {
				return err
			}
		}
		pack.NodeDependencies = normalizeTaskTemplateNodeDependencies(pack.NodeDependencies)
	}
	return nil
}

func (definitionConfigRuntime) MaterializeProjectDefinition(definition ProjectDefinition) ProjectConfig {
	return materializeProjectDefinition(definition)
}

func (definitionConfigRuntime) MaterializeTaskTemplateResources(templates []TaskTemplate, definition *ProjectDefinition, resolve bool) ([]TaskTemplate, error) {
	return materializeTaskTemplateResources(templates, definition, resolve)
}

func (definitionConfigRuntime) LoadTaskTemplates(ctx context.Context, tx *sql.Tx, tenantID, projectID string, revision int64) ([]TaskTemplate, error) {
	return loadTaskTemplates(ctx, tx, tenantID, projectID, revision)
}

func (definitionConfigRuntime) ValidateTaskTemplateCreateForms(definition ProjectDefinition, templates []TaskTemplate) error {
	return validateTaskTemplateCreateForms(definition, templates)
}

func (definitionConfigRuntime) ValidateAutomationTemplates(templates []AutomationTemplate, types []Type, definition *ProjectDefinition) error {
	return validateAutomationTemplates(templates, types, definition)
}

func (definitionConfigRuntime) CaptureProjectAutomationTemplates(ctx context.Context, tx *sql.Tx, tenantID, projectID string, config ProjectConfig, definition *ProjectDefinition) ([]AutomationTemplate, error) {
	return captureProjectAutomationTemplates(ctx, tx, tenantID, projectID, config, definition)
}

func (definitionConfigRuntime) ValidateProjectPublicationInScope(ctx context.Context, tx *sql.Tx, tenantID, spaceID string, definition ProjectDefinition) error {
	return validateProjectPublicationInScope(ctx, tx, tenantID, spaceID, definition)
}

func (definitionConfigRuntime) CollectProjectTemplatePublicationIssues(ctx context.Context, tx *sql.Tx, tenantID, spaceID string, definition ProjectDefinition, visit func(error, TemplatePublicationLocation)) error {
	return collectProjectTemplatePublicationIssues(ctx, tx, tenantID, spaceID, definition, visit)
}

func (definitionConfigRuntime) CollectProjectTemplateSectionIssues(ctx context.Context, tx *sql.Tx, tenantID, spaceID string, bundle configmodel.TemplateBundle, visit func(error, TemplatePublicationLocation)) error {
	return collectProjectTemplateSectionIssues(ctx, tx, tenantID, spaceID, templateContentsFromBundle(bundle), visit)
}

func (definitionConfigRuntime) CheckConfigCompatibility(ctx context.Context, tx *sql.Tx, tenantID, projectID string, previous, next ProjectConfig) error {
	return (configScope{tx: tx, tenant: tenantID, project: projectID}).checkCompatibility(ctx, previous, next)
}

func (definitionConfigRuntime) CheckModuleDefaultViews(ctx context.Context, tx *sql.Tx, tenantID, projectID string, previous, next ProjectConfig, prior, target *ProjectDefinition) error {
	return (configScope{tx: tx, tenant: tenantID, project: projectID}).checkModuleDefaultViews(ctx, previous, next, prior, target)
}

func (definitionConfigRuntime) CheckDefinitionViews(ctx context.Context, tx *sql.Tx, tenantID, projectID string, previous, next ProjectConfig, prior, target *ProjectDefinition) error {
	return (configScope{tx: tx, tenant: tenantID, project: projectID}).checkDefinitionViews(ctx, previous, next, prior, target)
}

func (definitionConfigRuntime) RequireProjectViewCriteriaPolicyChange(role string, prior, target *ProjectDefinition) error {
	return requireProjectViewCriteriaPolicyChange(role, prior, target)
}

func (definitionConfigRuntime) BuildRecordFlowSnapshot(definition ProjectDefinition, kind ProjectWorkItemType, workflowID string) ([]byte, error) {
	flow, err := buildRecordFlow(definition, kind, workflowID, defaultWorkflow())
	if err != nil {
		return nil, err
	}
	return json.Marshal(flow)
}

func (definitionConfigRuntime) SnapshotSharedViews(ctx context.Context, tx *sql.Tx, tenantID, projectID string, config ProjectConfig, definition *ProjectDefinition) ([]configmodel.TemplateViewSnapshot, error) {
	return snapshotSharedViews(ctx, tx, tenantID, projectID, config, definition)
}

func (definitionConfigRuntime) NormalizeTemplateViewSnapshots(views []configmodel.TemplateViewSnapshot) error {
	return normalizeTemplateViewSnapshots(views)
}

func (definitionConfigRuntime) NormalizeTemplateViewScope(input *ViewInput) error {
	return normalizeTemplateViewScope(input)
}

func (definitionConfigRuntime) NormalizeTemplateDraftSharedViews(views []configmodel.TemplateViewSnapshot) error {
	for i := range views {
		view := &views[i]
		if err := normalizeTemplateViewScope(&view.ViewInput); err != nil {
			return err
		}
		if err := templateViewBusinessLineFilter(view.BusinessLineFilter); err != nil {
			return err
		}
		var err error
		view.BusinessLineFilter, err = normalizeBusinessLineFilter(view.BusinessLineFilter)
		if err != nil {
			return err
		}
	}
	return nil
}

func (definitionConfigRuntime) ValidateTemplateCreationViews(config ProjectConfig, definition *ProjectDefinition, views []configmodel.TemplateViewSnapshot) error {
	catalog := viewCatalog{
		definition:       definition,
		types:            indexBy(config.Types, func(kind Type) string { return kind.ID }),
		workflowStatuses: viewWorkflowStatuses(definition),
	}
	for _, view := range views {
		validate := catalog.validateCriteriaAudience
		if view.Mode == projectViewModeTree {
			validate = catalog.validate
		}
		if err := validate(view.ViewInput); err != nil {
			return err
		}
	}
	return nil
}

func (definitionConfigRuntime) ValidateTemplatePublicationViews(config ProjectConfig, definition *ProjectDefinition, views []configmodel.TemplateViewSnapshot) error {
	catalog := viewCatalog{
		definition:       definition,
		types:            indexBy(config.Types, func(kind Type) string { return kind.ID }),
		workflowStatuses: viewWorkflowStatuses(definition),
	}
	byID := make(map[string]ViewInput, len(views))
	for i := range views {
		if err := validateProjectTemplateView(&views[i], catalog, byID); err != nil {
			return err
		}
	}
	for _, module := range config.Modules {
		if err := validateProjectTemplateDefaultView(module, byID); err != nil {
			return err
		}
	}
	return nil
}

func (definitionConfigRuntime) RedactTemplatePreview(includeRestricted bool, bundle configmodel.TemplateBundle) (ProjectConfig, *ProjectDefinition, []configmodel.TemplateViewSnapshot) {
	return templateContentsFromBundle(bundle).preview(includeRestricted)
}

func (definitionConfigRuntime) FilterTemplateReleaseMemberVisibility(ctx context.Context, tx *sql.Tx, actor configmodel.Actor, spaceID string, release *ProjectTemplateRelease) error {
	principal, err := principalFromConfigActor(actor)
	if err != nil {
		return err
	}
	return filterProjectTemplateReleaseMemberVisibility(release, ctx, tx, principal, spaceID)
}

func (definitionConfigRuntime) PrepareSharedViewSettings(definition *ProjectDefinition, previous *viewskit.SavedView, input ViewInput) (string, error) {
	var binding string
	var err error
	if previous != nil {
		binding, err = templateUpgradeTreeViewBinding(definition, *previous, input)
	} else {
		binding, err = bindProjectTreeView(definition, input)
	}
	if err != nil {
		return "", err
	}
	encoded, err := marshalProjectViewSettings(input, binding)
	if err != nil {
		return "", err
	}
	return string(encoded), nil
}

func (definitionConfigRuntime) ReadTemplateUpgradeProjectViews(ctx context.Context, tx *sql.Tx, tenantID, projectID string) ([]viewskit.SavedView, error) {
	return readTemplateUpgradeProjectViews(ctx, configScope{tx: tx, tenant: tenantID, project: projectID})
}

func (definitionConfigRuntime) CheckTemplateUpgradeViews(ctx context.Context, tx *sql.Tx, tenantID, projectID string,
	previousConfig, nextConfig ProjectConfig, prior, target *ProjectDefinition,
	previousViews []viewskit.SavedView, nextViews []configmodel.TemplateViewSnapshot,
) error {
	scope := configScope{tx: tx, tenant: tenantID, project: projectID}
	plan := projectDefinitionPublication{
		previous:             previousConfig,
		next:                 nextConfig,
		upgrade:              &projectTemplateUpgradeDraft{Contents: projectTemplateContents{views: nextViews}},
		upgradePreviousViews: previousViews,
	}
	return scope.checkTemplateUpgradeViews(ctx, plan, prior, target)
}

func (definitionConfigRuntime) PreviewCrossProjectDateRuleBindings(ctx context.Context, tx *sql.Tx, actor configmodel.Actor,
	definition *ProjectDefinition, bindings []ProjectCrossProjectDateRuleBinding, write bool,
) ([]ProjectCrossProjectDateRuleSlot, []planningkit.DateRuleBindingVersion, *ConfigurationIssue, error) {
	principal, err := principalFromConfigActor(actor)
	if err != nil {
		return nil, nil, nil, err
	}
	slots := projectCrossProjectDateRuleSlots(definition)
	if err := validateProjectCrossProjectDateRuleBindingSlots(bindings, slots); err != nil {
		return nil, nil, nil, err
	}
	versions, err := projectCrossProjectDateRuleBindingVersions(ctx, tx, principal, bindings, write)
	if isProjectCrossProjectDateRuleBindingUnavailable(err) {
		issue := projectCrossProjectDateRuleBindingUnavailable()
		return slots, nil, &ConfigurationIssue{Code: issue.Code, Message: issue.Message}, nil
	}
	return slots, versions, nil, err
}

func (definitionConfigRuntime) TemplateOffersSamples(templateID string) bool {
	return projectTemplateOffersSamples(templateID)
}

func (definitionConfigRuntime) TemplateSampleTypeIssues(templateID string, types []Type) []ConfigurationIssue {
	return projectTemplateSampleTypeIssues(templateID, types)
}

func (definitionConfigRuntime) SimulateProjectDefinition(ctx context.Context, tx *sql.Tx, tenantID, projectID, _ string,
	draft ProjectDefinitionDraft, input ProjectDefinitionSimulationInput,
) (ProjectDefinitionSimulationResult, error) {
	return (configScope{tx: tx, tenant: tenantID, project: projectID}).replayProjectDefinitionSimulation(ctx, draft, input)
}

func (definitionConfigRuntime) SimulateTemplateDraft(ctx context.Context, tx *sql.Tx, tenantID, spaceID string,
	bundle configmodel.TemplateBundle, input TemplateSimulationInput,
) (TemplateSimulationResult, error) {
	return replayDefinitionSimulation(ctx, tx, tenantID, spaceID, templateContentsFromBundle(bundle), input, definitionSimulationOptions{})
}

func (definitionConfigRuntime) ValidateTemplateSimulationInput(input TemplateSimulationInput) error {
	return validateDefinitionSimulationInput(input)
}

func (definitionConfigRuntime) DiffProjectDefinitions(previous, proposed ProjectDefinition) ([]ProjectDefinitionPublishChange, map[string]bool, map[string]bool) {
	return diffProjectDefinitions(previous, proposed)
}

func (definitionConfigRuntime) CompareProjectDefinitionHistory(previous, next ProjectDefinition) ([]ProjectDefinitionReleaseChange, error) {
	return compareProjectDefinitionHistory(previous, next)
}

func (definitionConfigRuntime) CheckWorkItemTypeReuseClaims(current, proposed ProjectDefinition, claims []configmodel.ReuseComponentMapping) error {
	currentByID := definitionComponentIndex(projectImportComponents(current))
	proposedByID := definitionComponentIndex(projectImportComponents(proposed))
	for _, claim := range claims {
		before, beforeExists := currentByID[claim.Local]
		after, afterExists := proposedByID[claim.Local]
		if !beforeExists || !afterExists || !sameDefinition(before.Definition, after.Definition) {
			return conflict("work_item_type_reuse_read_only", "复用的工作项类型和依赖定义为只读，解绑后才能编辑")
		}
	}
	return nil
}

func (definitionConfigRuntime) ExtractWorkItemTypeReuseClosure(definition ProjectDefinition, typeID string) (ProjectDefinition, error) {
	closure, err := workItemTypeReuseClosure(definition, typeID)
	if err != nil {
		return ProjectDefinition{}, err
	}
	var portable ProjectDefinition
	for _, component := range closure {
		appendProjectImportComponent(&portable, component)
	}
	return portable, nil
}

func (definitionConfigRuntime) PrepareWorkItemTypeReuseDefinition(ctx context.Context, tx *sql.Tx, tenantID, projectID string,
	current, source ProjectDefinition, sourceTypeID string, groupMappings map[string]string, existing []configmodel.ReuseComponentMapping,
) (ProjectDefinition, []configmodel.ReuseComponentMapping, string, bool, error) {
	var result ProjectDefinition
	scope := configScope{tx: tx, tenant: tenantID, project: projectID}
	mappings := make([]workItemTypeReuseComponent, len(existing))
	mappedBySource := make(map[ProjectTemplateImportReference]workItemTypeReuseComponent, len(existing))
	mappedByLocal := make(map[ProjectTemplateImportReference]workItemTypeReuseComponent, len(existing))
	for i, item := range existing {
		m := workItemTypeReuseComponent{source: item.Source, local: item.Local, key: item.Key, claimed: item.Claimed}
		mappings[i] = m
		mappedBySource[m.source], mappedByLocal[m.local] = m, m
	}
	currentComponents := projectImportComponents(current)
	currentByID := definitionComponentIndex(currentComponents)
	components := projectImportComponents(source)
	retained, err := scope.retainRetiredReviewComponents(ctx, sourceTypeID, currentByID, definitionComponentIndex(components), mappings)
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
		appendProjectImportComponent(&result, component)
	}
	// Reserve historical keys for dependencies that may be reintroduced.
	// A dependency retained as local configuration keeps its own key.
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
			id, err := newSystemID()
			if err != nil {
				return result, nil, "", false, err
			}
			mapping = workItemTypeReuseComponent{source: component.Ref, local: ProjectTemplateImportReference{Kind: component.Ref.Kind, ID: id}, key: component.Key}
			if component.Ref.Kind == projectDefinitionReviewElement {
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
		appendProjectImportComponent(&local, rewriteProjectImportComponent(component, ids, selected[i].Key, component.Name))
	}
	remapReuseDefinitionGroups(&local, groupMappings)
	if err := normalizeProjectDefinition(&local); err != nil {
		return result, nil, "", false, err
	}
	changed := mappingCount != len(selected)
	for _, component := range projectImportComponents(local) {
		previous := currentByID[component.Ref]
		changed = changed || !sameDefinition(previous.Definition, component.Definition)
		appendProjectImportComponent(&result, component)
	}
	if err := normalizeProjectDefinition(&result); err != nil {
		return result, nil, "", false, err
	}
	targetTypeID := ids[ProjectTemplateImportReference{Kind: projectDefinitionType, ID: sourceTypeID}]
	return result, selected, targetTypeID, changed, nil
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
		kind.VisibilityRules = cloneWorkItemVisibilityRules(kind.VisibilityRules)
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

func (definitionConfigRuntime) PlanProjectTemplateImport(source, target configmodel.TemplateBundle,
	selections []ProjectTemplateImportReference, renames []ProjectTemplateImportRename,
) (configmodel.TemplateBundle, []ProjectTemplateImportItem, error) {
	merged, items, err := planProjectTemplateImport(templateContentsFromBundle(source), templateContentsFromBundle(target), selections, renames)
	return templateBundleFromContents(merged), items, err
}

func (definitionConfigRuntime) ProjectTemplateImportSubset(merged configmodel.TemplateBundle, items []ProjectTemplateImportItem) configmodel.TemplateBundle {
	return templateBundleFromContents(projectTemplateImportSubset(templateContentsFromBundle(merged), items))
}

func (definitionConfigRuntime) MergeTemplateUpgradeContents(base, local, incoming configmodel.TemplateBundle,
	resolutions map[string]string, protected map[string]bool,
) (configmodel.TemplateBundle, []ProjectTemplateUpgradeChange, error) {
	merged, changes, err := mergeTemplateUpgradeContents(templateContentsFromBundle(base), templateContentsFromBundle(local), templateContentsFromBundle(incoming), resolutions, protected)
	return templateBundleFromContents(merged), changes, err
}

func (definitionConfigRuntime) CloneWorkItemVisibilityRules(rules []WorkItemVisibilityRule) []WorkItemVisibilityRule {
	return cloneWorkItemVisibilityRules(rules)
}
