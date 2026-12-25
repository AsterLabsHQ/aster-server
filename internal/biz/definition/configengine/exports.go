package configengine

import (
	"encoding/json"
	"slices"
	"time"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	formulaexpr "github.com/AsterLabsHQ/aster-server/internal/biz/formula"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

// Internal aliases aligning copied pure store modules with configengine's exported types.
type (
	templateViewSnapshot         = TemplateViewSnapshot
	viewCatalog                  = ViewCatalog
	recordNodeConclusionEvidence = RecordNodeConclusionEvidence
	recordFlowSnapshot           = RecordFlowSnapshot
	recordNodeState              = RecordNodeState
	formulaRollupRef             = formulaexpr.RollupRef
	RecordHistoryChange          = workitemmodel.RecordHistoryChange
	RecordNodeFlow               = workitemmodel.RecordNodeFlow
	CreateLinkInput              = workitemmodel.Link
)

type Principal struct {
	MemberID string
}

type CreateRecordInput struct {
	TypeID          string                     `json:"typeId"`
	Title           string                     `json:"title"`
	OwnerID         string                     `json:"ownerId,omitempty"`
	Values          map[string]json.RawMessage `json:"values,omitempty"`
	RoleAssignments map[string][]string        `json:"roleAssignments,omitempty"`
}

const (
	attachmentFieldKind           = AttachmentFieldKind
	compoundFieldKind             = workitemmodel.CompoundFieldKind
	formulaFieldKind              = FormulaFieldKind
	projectViewModeTree           = ProjectViewModeTree
	projectViewCriteriaAdmins     = ProjectViewCriteriaAdmins
	viewScopeCondition            = ViewScopeCondition
	nodeInactive                  = NodeInactive
	nodeWaiting                   = NodeWaiting
	nodeActive                    = NodeActive
	nodeCompleted                 = NodeCompleted
	nodeSkipped                   = NodeSkipped
	automaticNodeCompletion       = AutomaticNodeCompletion
	maxProjectDefinitionBytes     = MaxProjectDefinitionBytes
	maxProjectRoleDefaultBindings = MaxProjectRoleDefaultBindings
	maxProjectRoleDefaultMembers  = MaxProjectRoleDefaultMembers
	maxAutomationTemplates        = MaxAutomationTemplates
	maxProjectModules             = MaxProjectModules
	maxTaskTemplates              = MaxTaskTemplates
	maxProjectNodeFlowNodes       = MaxProjectNodeFlowNodes
	maxPlanDeliverableSlots       = MaxPlanDeliverableSlots
	workItemTypeDisabledCode      = WorkItemTypeDisabledCode
	taskDependencyFinishToFinish  = TaskDependencyFinishToFinish
	roleDefaultBusinessLineUnion  = RoleDefaultBusinessLineUnion

	ProjectDefinitionType              = projectDefinitionType
	ProjectDefinitionField             = projectDefinitionField
	ProjectDefinitionRole              = projectDefinitionRole
	ProjectDefinitionWorkflow          = projectDefinitionWorkflow
	ProjectDefinitionRelation          = projectDefinitionRelation
	ProjectDefinitionHierarchyTree     = projectDefinitionHierarchyTree
	ProjectDefinitionReviewElement     = projectDefinitionReviewElement
	ProjectTemplateComponentAutomation = projectTemplateComponentAutomation
	ProjectTemplateComponentSharedView = projectTemplateComponentSharedView
)

func defaultWorkflow() *Workflow { return DefaultWorkflow() }

func statusArchivesOnEnter(workflow *Workflow, statusID string) bool {
	if workflow == nil || statusID == workflow.InitialStatusID {
		return false
	}
	return slices.ContainsFunc(workflow.Statuses, func(status WorkflowStatus) bool {
		return status.ID == statusID && status.Category == "done" && status.ArchiveOnEnter
	})
}

func statusCategory(workflow *Workflow, statusID string) string {
	if workflow == nil {
		return ""
	}
	for _, status := range workflow.Statuses {
		if status.ID == statusID {
			return status.Category
		}
	}
	return ""
}

func validFieldJSON(raw []byte) bool { return validate.ValidFieldJSON(raw) }

func parseFieldDateRange(raw json.RawMessage) (validate.FieldDateRange, error) {
	return validate.ParseFieldDateRange(raw)
}

func parseFieldIDList(raw json.RawMessage) ([]string, error) {
	return workitemmodel.ParseFieldIDList(raw)
}

func validateFieldValue(field Field, raw json.RawMessage) (string, error) {
	return workitemmodel.ValidateFieldValue(field, raw)
}

func validateSnapshotFieldValue(field Field, value json.RawMessage) error {
	return workitemmodel.ValidateSnapshotFieldValue(field, value)
}

func recordDefaults(values map[string]json.RawMessage, config ProjectDefinition, kind ProjectWorkItemType) (map[string]json.RawMessage, error) {
	return workitemmodel.RecordDefaults(values, config, kind)
}

func filterReleaseItems[T any](items []T, keep func(T) bool) []T {
	return workitemmodel.FilterReleaseItems(items, keep)
}

func matchesGroupIDs(memberGroups, required []string) bool {
	return workitemmodel.MatchesGroupIDs(memberGroups, required)
}

func formulaReadabilityWithRollups(fields map[string]Field, canRead func(string) bool, canReadRollup func(formulaRollupRef) bool) func(string) bool {
	return formulaexpr.ReadabilityWithRollups(formulaFieldSpecs(fields), canRead, canReadRollup)
}

func cloneFieldFormulaWithReferences(definition *FormulaDefinition, rewriteField, rewriteRollup func(string) string) *FormulaDefinition {
	return formulaexpr.CloneWithReferences(definition, rewriteField, rewriteRollup)
}

func validateFormulaFieldsWithRollups(fields []Field, rollups map[string]ProjectRollup, typeID string, visit func(Field, error) bool) {
	formulaexpr.ValidateFieldsWithRollups(fields, rollups, typeID, visit)
}

func readOnlyFormula() error { return formulaexpr.ReadOnlyFormula() }

func cloneAutomationCollectionFilters(filters []AutomationCollectionFilter) []AutomationCollectionFilter {
	return automationmodel.CloneAutomationCollectionFilters(filters)
}

func configuredProjectType(config ProjectDefinition, typeID string) (ProjectWorkItemType, error) {
	return workitemmodel.ConfiguredProjectType(config, typeID)
}

func projectTypeFields(config ProjectDefinition, kind ProjectWorkItemType) map[string]Field {
	return workitemmodel.ProjectTypeFields(config, kind)
}

func projectWorkflowRoleDefinitions(config ProjectDefinition, kind ProjectWorkItemType) []ProjectRoleDefinition {
	return workitemmodel.ProjectWorkflowRoleDefinitions(config, kind)
}

func effectiveInactiveRecordRoleIDs(kind ProjectWorkItemType, overrides map[string]bool, routingKey string, values map[string]json.RawMessage) ([]string, error) {
	return workitemmodel.EffectiveInactiveRecordRoleIDs(kind, overrides, routingKey, values)
}

func validateInactiveRoleAssignments(assignments map[string][]string, inactive []string) error {
	return workitemmodel.ValidateInactiveRoleAssignments(assignments, inactive)
}

func normalizeRecordRoles(input map[string][]string) (map[string][]string, error) {
	return workitemmodel.NormalizeRecordRoles(input)
}

func applyRecordRoleDefaultsFromBindings(kind ProjectWorkItemType, explicit map[string][]string, record *Record, bindings map[string][]string, businessLineKey string, ancestorRoutingKeys ...string) error {
	return workitemmodel.ApplyRecordRoleDefaultsFromBindings(kind, explicit, record, bindings, businessLineKey, ancestorRoutingKeys...)
}

func buildRecordFlow(definition ProjectDefinition, kind ProjectWorkItemType, workflowID string, fallback *Workflow) (RecordFlowSnapshot, error) {
	return workitemmodel.BuildRecordFlow(definition, kind, workflowID, fallback)
}

func applyRecordFlowSnapshot(flow RecordFlowSnapshot, record *Record, workflowID string) {
	flow.Apply(record, workflowID)
}

func projectRecordNodeFlow(record Record, flow RecordFlowSnapshot, state RecordNodeState) RecordNodeFlow {
	return workitemmodel.ProjectRecordNodeFlow(record, flow, state)
}

func newRecordNodeState(flow ProjectNodeFlow) RecordNodeState {
	return workitemmodel.NewRecordNodeState(flow)
}

func compileRecordNodeGraph(flow ProjectNodeFlow) RecordNodeGraph {
	return workitemmodel.CompileRecordNodeGraph(flow)
}

func resolveNodeAssigneeDefaults(node ProjectWorkflowNode, record Record, businessLineKey string, bindings map[string][]string) ([]string, error) {
	return workitemmodel.ResolveNodeAssigneeDefaults(node, record, businessLineKey, bindings)
}

func containsNodeRole(roleIDs []string, roles map[string][]string, memberID string) bool {
	return workitemmodel.ContainsNodeRole(roleIDs, roles, memberID)
}

func authorizeRecordTransition(actor Principal, record Record, status string) (*RecordTransitionForm, error) {
	return workitemmodel.AuthorizeRecordTransition(actor.MemberID, record, status)
}

func applyRecordTransitionForm(values map[string]json.RawMessage, currentFields map[string]Field, input map[string]json.RawMessage, form *RecordTransitionForm, members map[string]struct{}) ([]RecordHistoryChange, error) {
	return workitemmodel.ApplyRecordTransitionForm(values, currentFields, input, form, members)
}

func recordTransitionBranchValues(values map[string]json.RawMessage, submissionOnly []RecordHistoryChange) map[string]json.RawMessage {
	return workitemmodel.RecordTransitionBranchValues(values, submissionOnly)
}

func normalizeRecordNodeAction(input RecordNodeActionInput) RecordNodeActionInput {
	return workitemmodel.NormalizeRecordNodeAction(input)
}

func validateRecordNodeActionBody(input RecordNodeActionInput) error {
	return workitemmodel.ValidateRecordNodeActionBody(input)
}

func recordNodeOwnerRequired(node ProjectWorkflowNode) error {
	return workitemmodel.RecordNodeOwnerRequired(node)
}

func recordNodeRoleUnassigned() error { return workitemmodel.RecordNodeRoleUnassigned() }

func recordNodeWorkTimeRequired() error { return workitemmodel.RecordNodeWorkTimeRequired() }

func nodeActionTime() time.Time { return workitemmodel.NodeActionTime() }

func checkRecordNodeConfirmation(attempt RecordNodeAttempt, node ProjectWorkflowNode, memberID string, eligible map[string]bool,
	input RecordNodeActionInput, overriding bool, now time.Time, evidence RecordNodeConclusionEvidence,
) (bool, bool, *RecordNodeConclusion, error) {
	return workitemmodel.CheckRecordNodeConfirmation(attempt, node, memberID, eligible, input, overriding, now, evidence)
}

func confirmRecordNodeAttempt(attempt *RecordNodeAttempt, memberID string, alreadyConfirmed, complete bool, input RecordNodeActionInput,
	conclusion *RecordNodeConclusion, outgoing []ProjectNodeEdge, values map[string]json.RawMessage, now time.Time,
) {
	workitemmodel.ConfirmRecordNodeAttempt(attempt, memberID, alreadyConfirmed, complete, input, conclusion, outgoing, values, now)
}

func finishRecordNodeAttempt(attempt *RecordNodeAttempt, outgoing []ProjectNodeEdge, values map[string]json.RawMessage, now time.Time) {
	workitemmodel.FinishRecordNodeAttempt(attempt, outgoing, values, now)
}

func validateProjectPlanDraftRoles(policy *ProjectPlanDraftPermissions, roles map[string]bool) error {
	return configmodel.ValidateProjectPlanDraftRoles(policy, roles)
}

func validateDefinedProjectPlanDraftRoles(policy *ProjectPlanDraftPermissions, roles map[string]ProjectRoleDefinition) error {
	return configmodel.ValidateDefinedProjectPlanDraftRoles(policy, roles)
}

func firstInvalidTaskTemplateInitialLink(template TaskTemplate, items map[string]TaskTemplateItem, relations map[string]Relation) (TaskTemplateItem, error) {
	return configmodel.FirstInvalidTaskTemplateInitialLink(template, items, relations)
}

func validateTaskTemplateOwnerNodes(template TaskTemplate, kind ProjectWorkItemType, workflows map[string]ProjectWorkflow) (TaskTemplateItem, error) {
	return configmodel.ValidateTaskTemplateOwnerNodes(template, kind, workflows)
}

func validateTaskTemplateNodeDependencies(template TaskTemplate, kind ProjectWorkItemType, workflows map[string]ProjectWorkflow) (TaskTemplateItem, error) {
	return configmodel.ValidateTaskTemplateNodeDependencies(template, kind, workflows)
}

func hasDisabledTaskTemplateTarget(template TaskTemplate, disabled map[string]bool) bool {
	return configmodel.HasDisabledTaskTemplateTarget(template, disabled)
}

func planDeliverableIncomplete() error { return planningmodel.PlanDeliverableIncomplete() }

func planDeliverableConclusionUnmet() error { return planningmodel.PlanDeliverableConclusionUnmet() }

func redactUnscopedFieldMetadata(fields []Field) []Field {
	if !slices.ContainsFunc(fields, func(field Field) bool {
		return field.Formula != nil || field.HelpText != "" || len(field.HelpLinks) != 0 || CompoundChildrenHaveHelp(field.Children)
	}) {
		return fields
	}
	fields = slices.Clone(fields)
	for i := range fields {
		fields[i].Formula = nil
		fields[i].HelpText = ""
		fields[i].HelpLinks = nil
		fields[i].Children = RedactCompoundChildHelp(fields[i].Children)
	}
	return fields
}

func redactRestrictedDefinitionData(definition *ProjectDefinition) {
	RedactProjectNodeResources(definition)
	definition.TaskResources = nil
	definition.ReviewElements = nil
	definition.AggregateFields = nil
	definition.Workflows = slices.Clone(definition.Workflows)
	for i := range definition.Workflows {
		workflow := &definition.Workflows[i]
		workflow.NodeFlow = workitemmodel.WithoutNodeDeliverableGeneration(workflow.NodeFlow)
	}
	definition.Forms = slices.Clone(definition.Forms)
	for i := range definition.Forms {
		definition.Forms[i].DetailLayout = nil
	}
	definition.Fields = slices.Clone(definition.Fields)
	for i := range definition.Fields {
		definition.Fields[i].Formula = nil
		definition.Fields[i].HelpText = ""
		definition.Fields[i].HelpLinks = nil
		definition.Fields[i].Children = RedactCompoundChildHelp(definition.Fields[i].Children)
	}
	definition.Types = slices.Clone(definition.Types)
	for i := range definition.Types {
		kind := &definition.Types[i]
		kind.VisibilityRules = nil
		kind.PlanDeliverables = workitemmodel.WithoutPlanDeliverableGeneration(kind.PlanDeliverables)
		if len(kind.ReadGroupIDs) != 0 {
			kind.WorkflowSelectionRules = nil
			kind.RoleDefaultRules = nil
			kind.RoleDefaultBusinessLineModes = nil
			kind.RoleAppearancePolicies = nil
			kind.CrossSpaceFields = nil
			kind.BusinessLineForm = nil
			kind.DetailMetricCharts = nil
		}
		kind.FieldBindings = slices.Clone(kind.FieldBindings)
		for j := range kind.FieldBindings {
			if kind.FieldBindings[j].HasReadRestrictions() {
				kind.FieldBindings[j].DefaultValue = nil
			}
		}
	}
}

func RewriteProjectImportReferences(ids []string, kind string, rewrite func(kind, id string) string) []string {
	if len(ids) == 0 {
		return nil
	}
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = rewrite(kind, id)
	}
	return out
}

// Exported top-level entrypoints consumed by the definition repository.
func NormalizeProjectDefinition(definition *ProjectDefinition) error {
	return normalizeProjectDefinition(definition)
}

func MaterializeProjectDefinition(definition ProjectDefinition) ProjectConfig {
	return materializeProjectDefinition(definition)
}

func materializeProjectDefinition(definition ProjectDefinition) ProjectConfig {
	fields := indexBy(definition.Fields, func(field ProjectField) string { return field.ID })
	workflows := indexBy(definition.Workflows, func(workflow ProjectWorkflow) string { return workflow.ID })
	config := ProjectConfig{Modules: []Module{}, Types: make([]Type, 0, len(definition.Types)), Relations: slices.Clone(definition.Relations)}
	for _, kind := range definition.Types {
		materialized := Type{ID: kind.ID, Key: kind.Key, Name: kind.Name, IsTask: kind.IsTask, Disabled: kind.Disabled, Visibility: kind.Visibility,
			ReadGroupIDs: slices.Clone(kind.ReadGroupIDs), ActionPolicy: kind.ActionPolicy,
			WorkTimeTracking:   kind.WorkTimeTracking,
			OverallSchedule:    CloneWorkItemOverallSchedule(kind.OverallSchedule),
			TerminationReasons: CloneTerminationReasons(kind.TerminationReasons),
			Sprint:             CloneSprintSettings(kind.Sprint),
			VisibilityRules:    CloneWorkItemVisibilityRules(kind.VisibilityRules),
			Fields:             make([]Field, 0, len(kind.FieldBindings)), Workflow: defaultWorkflow()}
		for _, binding := range kind.FieldBindings {
			materialized.Fields = append(materialized.Fields, binding.AsProjectField(fields[binding.FieldID]))
		}
		if kind.DefaultWorkflowID != "" {
			workflow := workflows[kind.DefaultWorkflowID]
			materialized.Workflow = &Workflow{InitialStatusID: workflow.InitialStatusID, Statuses: slices.Clone(workflow.Statuses),
				Transitions: make([]WorkflowTransition, 0, len(workflow.Transitions))}
			for _, edge := range workflow.Transitions {
				materialized.Workflow.Transitions = append(materialized.Workflow.Transitions, WorkflowTransition{From: edge.From, To: edge.To})
			}
		}
		config.Types = append(config.Types, materialized)
	}
	return config
}

func DiffProjectDefinitions(previous, proposed ProjectDefinition) ([]ProjectDefinitionPublishChange, map[string]bool, map[string]bool) {
	return diffProjectDefinitions(previous, proposed)
}

func CompareProjectDefinitionHistory(previous, next ProjectDefinition) ([]ProjectDefinitionReleaseChange, error) {
	changes, _, _ := diffProjectDefinitions(previous, next)
	result := make([]ProjectDefinitionReleaseChange, 0, len(changes))
	if len(changes) == 0 {
		return result, nil
	}
	oldCatalog := definitionComponentIndex(projectImportComponents(previous))
	newCatalog := definitionComponentIndex(projectImportComponents(next))
	for _, change := range changes {
		ref := ProjectTemplateImportReference{Kind: change.Kind, ID: change.ID}
		switch ref.Kind {
		case "node_resource":
			ref.Kind = projectDefinitionNodeResource
		case "task_resource":
			ref.Kind = projectDefinitionTaskResource
		case "review_element":
			ref.Kind = projectDefinitionReviewElement
		case "aggregate_field":
			ref.Kind = projectDefinitionAggregateField
		case "hierarchy_tree":
			ref.Kind = projectDefinitionHierarchyTree
		}
		item := ProjectDefinitionReleaseChange{ProjectDefinitionPublishChange: change}
		var err error
		if old, exists := oldCatalog[ref]; exists {
			item.Before, err = json.Marshal(old.Definition)
			if err != nil {
				return nil, err
			}
		}
		if updated, exists := newCatalog[ref]; exists {
			item.After, err = json.Marshal(updated.Definition)
			if err != nil {
				return nil, err
			}
		}
		result = append(result, item)
	}
	return result, nil
}

func BuildRecordFlowSnapshot(definition ProjectDefinition, kind ProjectWorkItemType, workflowID string) ([]byte, error) {
	flow, err := buildRecordFlow(definition, kind, workflowID, defaultWorkflow())
	if err != nil {
		return nil, err
	}
	return json.Marshal(flow)
}

func NormalizeTemplateViewSnapshots(views []TemplateViewSnapshot) error {
	return normalizeTemplateViewSnapshots(views)
}

func NormalizeTemplateViewScope(input *ViewInput) error {
	return normalizeTemplateViewScope(input)
}

func NormalizeTemplateDraftSharedViews(views []TemplateViewSnapshot) error {
	for i := range views {
		view := &views[i]
		if err := normalizeTemplateViewScope(&view.ViewInput); err != nil {
			return err
		}
		if err := templateViewBusinessLineFilter(view.BusinessLineFilter); err != nil {
			return err
		}
		var err error
		view.BusinessLineFilter, err = NormalizeBusinessLineFilter(view.BusinessLineFilter)
		if err != nil {
			return err
		}
	}
	return nil
}

func ValidateTemplateCreationViews(config ProjectConfig, definition *ProjectDefinition, views []TemplateViewSnapshot) error {
	catalog := ViewCatalog{
		Definition:       definition,
		Types:            indexBy(config.Types, func(kind Type) string { return kind.ID }),
		WorkflowStatuses: ViewWorkflowStatuses(definition),
	}
	for _, view := range views {
		validateFn := catalog.ValidateCriteriaAudience
		if view.Mode == ProjectViewModeTree {
			validateFn = catalog.Validate
		}
		if err := validateFn(view.ViewInput); err != nil {
			return err
		}
	}
	return nil
}

func ValidateTemplatePublicationViews(config ProjectConfig, definition *ProjectDefinition, views []TemplateViewSnapshot) error {
	catalog := ViewCatalog{
		Definition:       definition,
		Types:            indexBy(config.Types, func(kind Type) string { return kind.ID }),
		WorkflowStatuses: ViewWorkflowStatuses(definition),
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

func RedactTemplatePreview(includeRestricted bool, bundle TemplateBundle) (ProjectConfig, *ProjectDefinition, []TemplateViewSnapshot) {
	contents := projectTemplateContents{config: bundle.Config, definition: bundle.Definition, views: bundle.Views}
	return contents.preview(includeRestricted)
}

func TemplateOffersSamples(templateID string) bool {
	return projectTemplateOffersSamples(templateID)
}

func TemplateSampleTypeIssues(templateID string, types []Type) []ConfigurationIssue {
	return projectTemplateSampleTypeIssues(templateID, types)
}

func ValidateTemplateSimulationInput(input TemplateSimulationInput) error {
	return validateDefinitionSimulationInput(input)
}

func CheckWorkItemTypeReuseClaims(current, proposed ProjectDefinition, claims []ReuseComponentMapping) error {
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

func ExtractWorkItemTypeReuseClosure(definition ProjectDefinition, typeID string) (ProjectDefinition, error) {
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

func PlanProjectTemplateImport(source, target TemplateBundle,
	selections []ProjectTemplateImportReference, renames []ProjectTemplateImportRename,
) (TemplateBundle, []ProjectTemplateImportItem, error) {
	merged, items, err := planProjectTemplateImport(
		projectTemplateContents{config: source.Config, definition: source.Definition, views: source.Views},
		projectTemplateContents{config: target.Config, definition: target.Definition, views: target.Views},
		selections, renames)
	return TemplateBundle{Config: merged.config, Definition: merged.definition, Views: merged.views}, items, err
}

func ProjectTemplateImportSubset(merged TemplateBundle, items []ProjectTemplateImportItem) TemplateBundle {
	sub := projectTemplateImportSubset(projectTemplateContents{config: merged.Config, definition: merged.Definition, views: merged.Views}, items)
	return TemplateBundle{Config: sub.config, Definition: sub.definition, Views: sub.views}
}

func MergeTemplateUpgradeContents(base, local, incoming TemplateBundle,
	resolutions map[string]string, protected map[string]bool,
) (TemplateBundle, []ProjectTemplateUpgradeChange, error) {
	merged, changes, err := mergeTemplateUpgradeContents(
		projectTemplateContents{config: base.Config, definition: base.Definition, views: base.Views},
		projectTemplateContents{config: local.Config, definition: local.Definition, views: local.Views},
		projectTemplateContents{config: incoming.Config, definition: incoming.Definition, views: incoming.Views},
		resolutions, protected)
	return TemplateBundle{Config: merged.config, Definition: merged.definition, Views: merged.views}, changes, err
}

// Component helpers used by PrepareWorkItemTypeReuseDefinition.
type ImportComponent = projectImportComponent

func ProjectImportComponents(definition ProjectDefinition) []ImportComponent {
	return projectImportComponents(definition)
}

func DefinitionComponentIndex(components []ImportComponent) map[ProjectTemplateImportReference]ImportComponent {
	return definitionComponentIndex(components)
}

func AppendProjectImportComponent(target *ProjectDefinition, component ImportComponent) {
	appendProjectImportComponent(target, component)
}

func RewriteProjectImportComponent(component ImportComponent, ids map[ProjectTemplateImportReference]string, key, name string) ImportComponent {
	return rewriteProjectImportComponent(component, ids, key, name)
}

func FilterProjectTemplateReleaseGroupRestrictedTypes(preview *ProjectTemplateRelease, groups []string) {
	filterProjectTemplateReleaseGroupRestrictedTypes(preview, groups)
}

func CrossSpaceFlowAutomaticNode(node ProjectWorkflowNode) bool {
	return !node.AutoCompleteOnDeliverables && ValidProjectAutomaticNode(node)
}

func NormalizePresetScheduleLink(value *bool) *bool {
	return normalizePresetScheduleLink(value)
}

func VisitProjectPublicationIssues(config ProjectDefinition, visit ProjectPublicationIssueVisitor) {
	visitProjectPublicationIssues(config, visit)
}

func RewriteImportedTemplateAutomation(preset AutomationTemplate, id, name string, rewrite func(kind, id string) string) AutomationTemplate {
	return rewriteImportedTemplateAutomation(preset, id, name, rewrite)
}

func ValidateProjectTemplateView(view *TemplateViewSnapshot, catalog ViewCatalog, views map[string]ViewInput) error {
	return validateProjectTemplateView(view, catalog, views)
}

func ValidateTemplateViewPortability(input ViewInput, catalog ViewCatalog) error {
	return validateTemplateViewPortability(input, catalog)
}

func TemplateUpgradeTreeViewBinding(definition *ProjectDefinition, previous SavedView, input ViewInput) (string, error) {
	if input.Mode != ProjectViewModeTree {
		return "", nil
	}
	if previous.Mode == ProjectViewModeTree {
		if _, err := ResolveProjectTreeView(definition, previous); err == nil {
			return previous.TreeBinding, nil
		}
	}
	return BindProjectTreeView(definition, input)
}

// PinnedAttachmentFormReachable reports whether a pinned workflow can still reach
// any form in blocked from status/state.
func PinnedAttachmentFormReachable(flow RecordFlowSnapshot, status string, state RecordNodeState, blocked map[string]bool) bool {
	if flow.NodeFlow != nil {
		return pinnedNodeAttachmentFormReachable(*flow.NodeFlow, state, blocked)
	}
	seen := map[string]bool{status: true}
	queue := []string{status}
	for i := 0; i < len(queue); i++ {
		for _, transition := range flow.Transitions {
			if transition.From != queue[i] {
				continue
			}
			if blocked[transition.FormID] {
				return true
			}
			if !seen[transition.To] {
				seen[transition.To] = true
				queue = append(queue, transition.To)
			}
		}
	}
	return false
}

func pinnedNodeAttachmentFormReachable(flow ProjectNodeFlow, state RecordNodeState, blocked map[string]bool) bool {
	graph := compileRecordNodeGraph(flow)
	nodes := indexBy(flow.Nodes, func(node ProjectWorkflowNode) string { return node.ID })
	retained := state.CurrentAttempts()
	for {
		possible := make(map[string]bool, len(nodes))
		returnTargets := make(map[string]bool)
		for _, nodeID := range graph.Ordered {
			index, started := retained[nodeID]
			if started && state.Attempts[index].State != nodeActive ||
				!started && !possible[nodeID] && graph.NextState(state, retained, nodeID) != nodeActive {
				continue
			}
			node := nodes[nodeID]
			if blocked[node.FormID] {
				return true
			}
			for _, edge := range graph.Outgoing[nodeID] {
				possible[edge.To] = true
			}
			for _, target := range node.ReturnToNodeIDs {
				targetIndex, exists := retained[target]
				if !exists || state.Attempts[targetIndex].State != nodeCompleted {
					continue
				}
				if started && state.CanReturn(retained, nodeID, target) ||
					!started && pinnedNodeCanReachFuture(graph, state, retained, target, nodeID) {
					returnTargets[target] = true
				}
			}
		}
		if len(returnTargets) == 0 {
			return false
		}
		for target := range returnTargets {
			for nodeID := range graph.ReturnPath(target) {
				delete(retained, nodeID)
			}
		}
	}
}

func pinnedNodeCanReachFuture(graph RecordNodeGraph, state RecordNodeState, current map[string]int, target, futureNode string) bool {
	seen := map[string]bool{target: true}
	queue := []string{target}
	appendNode := func(id string) {
		if !seen[id] {
			seen[id] = true
			queue = append(queue, id)
		}
	}
	for i := 0; i < len(queue); i++ {
		id := queue[i]
		if id == futureNode {
			return true
		}
		if index, exists := current[id]; exists {
			attempt := state.Attempts[index]
			if attempt.State == nodeCompleted {
				for _, successor := range attempt.SelectedSuccessorIDs {
					appendNode(successor)
				}
				continue
			}
			if attempt.State == nodeSkipped {
				continue
			}
		}
		for _, edge := range graph.Outgoing[id] {
			appendNode(edge.To)
		}
	}
	return false
}
