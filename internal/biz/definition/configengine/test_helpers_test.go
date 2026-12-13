package configengine

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

type (
	RecordNodeVote     = configmodel.RecordNodeVote
	ViewAccessGrant    = viewsmodel.ViewAccessGrant
	ViewAccessSettings = viewsmodel.ViewAccessSettings
)

const (
	NodeConclusionSourceSingle      = workitemmodel.NodeConclusionSourceSingle
	NodeConclusionSourceRule        = workitemmodel.NodeConclusionSourceRule
	NodeConclusionSourceIndependent = workitemmodel.NodeConclusionSourceIndependent
	NodeConclusionSourceOverride    = workitemmodel.NodeConclusionSourceOverride
	recordNodeOverrideAction        = workitemmodel.RecordNodeOverrideAction

	maxProjectCrossProjectDateRulePeers   = MaxProjectCrossProjectDateRulePeers
	maxProjectCrossProjectDateRulePresets = MaxProjectCrossProjectDateRulePresets
	maxRecordHierarchyDepth               = MaxRecordHierarchyDepth
	maxRollupRelations                    = MaxRollupRelations
	maxTaskTemplateItems                  = MaxTaskTemplateItems

	planDeliverableConclusionUnmetCode       = planningmodel.PlanDeliverableConclusionUnmetCode
	invalidProjectCrossProjectDateRulePreset = "invalid_project_cross_project_date_rule_preset"
	projectCrossProjectDateRuleLocalToPeer   = ProjectCrossProjectDateRuleLocalToPeer
	projectCrossProjectDateRulePeerToLocal   = ProjectCrossProjectDateRulePeerToLocal
	recordLinkInbound                        = RecordLinkInbound
	recordLinkOutbound                       = RecordLinkOutbound
	roleAppearanceConditional                = RoleAppearanceConditional
	rollupChildrenHop                        = RollupChildrenHop
	rollupCount                              = RollupCount
	rollupDescendantsHop                     = RollupDescendantsHop
	rollupForward                            = RollupForward
	rollupReverse                            = RollupReverse
	rollupSum                                = RollupSum
	taskDependencyFinishToStart              = TaskDependencyFinishToStart
	taskTemplateNodeBeforeTask               = configmodel.TaskTemplateNodeBeforeTask
	taskTemplateTaskBeforeNode               = configmodel.TaskTemplateTaskBeforeNode
	viewScopeFixed                           = ViewScopeFixed
)

func mustPlan(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func formulaTestErrCode(err error) string {
	var domain *Error
	if errors.As(err, &domain) {
		return domain.Code
	}
	return ""
}

func requireWorkflowSelectionValidationCode(t *testing.T, err error, code string) {
	t.Helper()
	var domain *Error
	if code == "" {
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		return
	}
	if !errors.As(err, &domain) || domain.Code != code {
		t.Fatalf("got err %v, want code %q", err, code)
	}
}

func decodeWorkflow(raw []byte) (*Workflow, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return DefaultWorkflow(), nil
	}
	var result Workflow
	return &result, json.Unmarshal(raw, &result)
}

func decodeProjectTemplateSnapshot(raw []byte) (projectTemplateContents, error) {
	var snapshot projectTemplateSnapshot
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		return projectTemplateContents{}, err
	}
	if err := normalizeTemplateViewSnapshots(snapshot.SharedViews); err != nil {
		return projectTemplateContents{}, err
	}
	return projectTemplateContentsFor(snapshot.Definition, snapshot.Modules, snapshot.TaskTemplates,
		snapshot.AutomationTemplates, snapshot.RecordNumberSeries, snapshot.SharedViews), nil
}

func collectProjectTemplateSectionIssues(_ context.Context, _ any, _, _ string, contents projectTemplateContents, add func(error, TemplatePublicationLocation)) error {
	return CollectProjectTemplateSectionIssues(TemplateBundle{
		Config:     contents.config,
		Definition: contents.definition,
		Views:      contents.views,
	}, nil, add)
}

func compareProjectDefinitionHistory(previous, next ProjectDefinition) ([]ProjectDefinitionReleaseChange, error) {
	return CompareProjectDefinitionHistory(previous, next)
}

func checkPlanDeliverableConclusionWorkflow(workflow ProjectWorkflow, entry ProjectPlanDeliverableGeneration) error {
	return CheckPlanDeliverableConclusionWorkflow(workflow, entry)
}

func cloneCrossSpaceRelatedViewFilter(filter *CrossSpaceRelatedViewFilter) *CrossSpaceRelatedViewFilter {
	return crossspacemodel.CloneRelatedViewFilter(filter)
}

func cloneProjectDetailLayout(layout *ProjectDetailLayout) *ProjectDetailLayout {
	return CloneProjectDetailLayout(layout)
}

func decideRecordNodeConclusion(node ProjectWorkflowNode, attempt RecordNodeAttempt, eligible map[string]bool, memberID string,
	input RecordNodeActionInput, overriding bool, now time.Time, evidence recordNodeConclusionEvidence,
) (*RecordNodeConclusion, error) {
	return workitemmodel.DecideRecordNodeConclusion(node, attempt, eligible, memberID, input, overriding, now, evidence)
}

func evaluateProjectNodeConclusion(conclusion ProjectNodeConclusion, personal []string, evidence recordNodeConclusionEvidence) string {
	return workitemmodel.EvaluateProjectNodeConclusion(conclusion, personal, evidence)
}

func previewRecordNodeConclusion(node ProjectWorkflowNode, attempt RecordNodeAttempt, eligible map[string]bool, memberID string,
	votesComplete bool, evidence recordNodeConclusionEvidence,
) (completing []string, overallRequired bool) {
	config := node.Conclusion
	if config == nil || !votesComplete {
		return nil, false
	}
	others := 0
	for _, vote := range attempt.Votes {
		if vote.RevokedAt == nil && eligible[vote.MemberID] && vote.MemberID != memberID {
			others++
		}
	}
	if node.Completion == "all" && others > 0 && config.Overall == NodeConclusionOverallIndependent {
		for _, option := range config.Options {
			completing = append(completing, option.ID)
		}
		return completing, true
	}
	for _, option := range config.Options {
		conclusion, err := decideRecordNodeConclusion(node, attempt, eligible, memberID,
			RecordNodeActionInput{ConclusionID: option.ID}, false, time.Time{}, evidence)
		if err == nil && (!config.RequirePass || conclusion.Outcome != NodeConclusionFailed) {
			completing = append(completing, option.ID)
		}
	}
	return completing, false
}

func effectiveNodeScheduleMode(node ProjectWorkflowNode) string {
	return EffectiveNodeScheduleMode(node)
}

func expandProjectReviewElementPlan(plan, resourcePlan *ProjectPlanDeliverables, elements map[string]ProjectReviewElementDefinition) (*ProjectPlanDeliverables, error) {
	return ExpandProjectReviewElementPlan(plan, resourcePlan, elements)
}

func expandProjectReviewElements(config ProjectDefinition) (ProjectDefinition, error) {
	return ExpandProjectReviewElements(config)
}

func fieldValueReferencesMembers(field Field, value json.RawMessage) bool {
	return FieldValueReferencesMembers(field, value)
}

func materializeTaskTemplateResources(templates []TaskTemplate, definition *ProjectDefinition, resolve bool) ([]TaskTemplate, error) {
	return MaterializeTaskTemplateResources(templates, definition, resolve)
}

func normalizeCompoundField(field *Field) error {
	return NormalizeCompoundField(field)
}

func normalizeConfigWithCatalog(config ProjectConfig, definition *ProjectDefinition) (ProjectConfig, error) {
	return NormalizeConfigWithCatalog(config, definition)
}

func normalizeFields(kind *Type) error {
	return NormalizeFields(kind)
}

func normalizePlanDeliverableGenerationInputs(entry *ProjectPlanDeliverableGeneration) error {
	return NormalizePlanDeliverableGenerationInputs(entry)
}

func normalizeProjectCrossSpaceFields(fields []ProjectCrossSpaceFieldDefinition) error {
	return NormalizeProjectCrossSpaceFields(fields)
}

func normalizeProjectNodeConclusion(conclusion *ProjectNodeConclusion, completion string) error {
	return NormalizeProjectNodeConclusion(conclusion, completion)
}

func normalizeProjectNodeEdgeConclusions(edge *ProjectNodeEdge) error {
	return NormalizeProjectNodeEdgeConclusions(edge)
}

func normalizeProjectNodeFlowDraft(flow *ProjectNodeFlow) error {
	return NormalizeProjectNodeFlowDraft(flow)
}

func normalizeProjectNodeReviewIssues(issues *ProjectNodeReviewIssues) error {
	return NormalizeProjectNodeReviewIssues(issues)
}

func normalizeProjectPlanDeliverables(config **ProjectPlanDeliverables) error {
	return NormalizeProjectPlanDeliverables(config)
}

func normalizeProjectPlanDraftPermissions(flow *ProjectNodeFlow) error {
	return configmodel.NormalizeProjectPlanDraftPermissions(flow)
}

func normalizeProjectRelatedView(view *ProjectDetailRelatedView, seen map[string]bool) error {
	return NormalizeProjectRelatedView(view, seen)
}

func normalizeProjectReviewElements(elements []ProjectReviewElementDefinition) error {
	return NormalizeProjectReviewElements(elements)
}

func normalizeProjectRollups(rollups []ProjectRollup) error {
	return NormalizeProjectRollups(rollups)
}

func normalizeRoleDefaultRules(rules []RoleDefaultRule) error {
	return NormalizeRoleDefaultRules(rules)
}

func normalizeTaskTemplateItem(item *TaskTemplateItem, types map[string]Type, items map[string]TaskTemplateItem) error {
	return NormalizeTaskTemplateItem(item, types, items)
}

func normalizeTaskTemplates(templates []TaskTemplate, types map[string]Type, relations map[string]Relation) error {
	return NormalizeTaskTemplates(templates, types, relations)
}

func normalizeTaskTemplateScheduleExclusions(item *TaskTemplateItem) error {
	return NormalizeTaskTemplateScheduleExclusions(item)
}

func normalizeTaskTemplateScheduleRules(template *TaskTemplate) error {
	return configmodel.NormalizeTaskTemplateScheduleRules(template)
}

func normalizeWorkflow(workflow *Workflow) error {
	return NormalizeWorkflow(workflow)
}

func normalizeWorkItemVisibilityRules(rules []WorkItemVisibilityRule, boundFields map[string]Field) error {
	return NormalizeWorkItemVisibilityRules(rules, boundFields)
}

func planDeliverableConclusionAccepts(requirement, outcome string) bool {
	return PlanDeliverableConclusionAccepts(requirement, outcome)
}

func projectAggregateFieldsByID(fields []ProjectAggregateField) map[string]ProjectAggregateField {
	return ProjectAggregateFieldsByID(fields)
}

func projectBusinessLineFormRequired(policy *ProjectBusinessLineForm, values map[string]json.RawMessage) bool {
	return ProjectBusinessLineFormRequired(policy, values)
}

func projectFormConditionMatches(condition *ProjectFormCondition, values map[string]json.RawMessage) bool {
	return workitemmodel.ProjectFormConditionMatches(condition, values)
}

func remapProjectDefinitionGroups(definition *ProjectDefinition, mappings map[string]string) {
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
		kind.VisibilityRules = CloneWorkItemVisibilityRules(kind.VisibilityRules)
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

func resolveProjectNodeResources(config *ProjectDefinition) {
	ResolveProjectNodeResources(config)
}

func resolveProjectRelatedViewAggregateColumns(view ProjectDetailRelatedView, anchorTypeID string,
	relations map[string]Relation, aggregateFields map[string]ProjectAggregateField,
) (ProjectDetailRelatedView, error) {
	return ResolveProjectRelatedViewAggregateColumns(view, anchorTypeID, relations, aggregateFields)
}

func rewriteProjectPlanDeliverables(config *ProjectPlanDeliverables, rewrite func(kind, id string) string) *ProjectPlanDeliverables {
	return RewriteProjectPlanDeliverables(config, rewrite)
}

func rollupTerminalTypes(rollup ProjectRollup, types map[string]ProjectWorkItemType, relations map[string]Relation) (map[string]bool, error) {
	return RollupTerminalTypes(rollup, types, relations)
}

func validateProjectNodeBinding(node ProjectWorkflowNode, typeID string, roles map[string]bool, forms map[string]ProjectForm) error {
	return ValidateProjectNodeBinding(node, typeID, roles, forms)
}

func validateProjectNodeConclusionElements(node ProjectWorkflowNode) error {
	return ValidateProjectNodeConclusionElements(node)
}

func validateProjectNodeEdgeConclusions(edge ProjectNodeEdge, source ProjectWorkflowNode) error {
	return ValidateProjectNodeEdgeConclusions(edge, source)
}

func validateProjectNodeFlowGraph(workflow ProjectWorkflow, location TemplatePublicationLocation) (TemplatePublicationLocation, error) {
	return ValidateProjectNodeFlowGraph(workflow, location)
}

func validateProjectNodeReferences(node ProjectWorkflowNode, roles map[string]ProjectRoleDefinition, forms map[string]ProjectForm) error {
	return ValidateProjectNodeReferences(node, roles, forms)
}

func validateProjectOverallSchedule(kind Type, definition *ProjectDefinition) error {
	return ValidateProjectOverallSchedule(kind, definition)
}

func validateProjectPlanDeliverables(config *ProjectPlanDeliverables, typeID string, bindings map[string]bool,
	fields map[string]ProjectField, relations map[string]Relation,
) error {
	return ValidateProjectPlanDeliverables(config, typeID, bindings, fields, relations)
}

func validateProjectRelatedView(view ProjectDetailRelatedView, anchor ProjectWorkItemType, types map[string]ProjectWorkItemType,
	relations map[string]Relation, bound map[string]map[string]bool, fields map[string]ProjectField,
) error {
	return ValidateProjectRelatedView(view, anchor, types, relations, bound, fields)
}

func validateProjectRollup(rollup ProjectRollup, types map[string]ProjectWorkItemType, fields map[string]ProjectField,
	bindings map[string]map[string]bool, relations map[string]Relation,
) error {
	return ValidateProjectRollup(rollup, types, fields, bindings, relations)
}

func validateTaskTemplateCreateForms(config ProjectDefinition, templates []TaskTemplate) error {
	return ValidateTaskTemplateCreateForms(config, templates)
}

func validateTaskTemplateDependencies(items map[string]TaskTemplateItem) error {
	return ValidateTaskTemplateDependencies(items)
}

func (contents *projectTemplateContents) validate() error {
	definition := &contents.definition
	templates, err := MaterializeTaskTemplateResources(contents.config.TaskTemplates, definition, true)
	if err != nil {
		return err
	}
	contents.config.TaskTemplates = templates
	config, err := NormalizeConfigWithCatalog(contents.config, definition)
	if err != nil {
		return err
	}
	contents.config = config
	if err := ValidateTaskTemplateCreateForms(contents.definition, config.TaskTemplates); err != nil {
		return err
	}
	return ValidateTemplatePublicationViews(config, definition, contents.views)
}

func (contents *projectTemplateContents) validateAutomationPresets() error {
	return ValidateAutomationTemplates(contents.config.AutomationTemplates, contents.config.Types, &contents.definition)
}

func (contents *projectTemplateContents) applyDraftEdits(input SaveProjectTemplateDraftInput) error {
	if input.Definition != nil {
		definition := *input.Definition
		definition.Revision = 0
		if err := normalizeProjectDefinition(&definition); err != nil {
			return err
		}
		serialized, err := json.Marshal(definition)
		if err != nil {
			return err
		}
		if len(serialized) > maxProjectDefinitionBytes {
			return invalid("project_definition_limit", "模板定义草稿超出 1 MiB 上限")
		}
		*contents = projectTemplateContentsFor(definition, contents.config.Modules, contents.config.TaskTemplates,
			contents.config.AutomationTemplates, contents.config.RecordNumberSeries, contents.views)
	}
	if input.Modules != nil {
		contents.config.Modules = slices.Clone(*input.Modules)
	}
	if input.TaskTemplates != nil {
		contents.config.TaskTemplates = slices.Clone(*input.TaskTemplates)
		if err := NormalizeTaskTemplateDraftEdits(contents.config.TaskTemplates); err != nil {
			return err
		}
	}
	if input.SharedViews != nil {
		if len(*input.SharedViews) > 160 {
			return invalid("invalid_template_shared_views", "模板最多可编辑 160 个共享视图")
		}
		contents.views = slices.Clone(*input.SharedViews)
		if err := NormalizeTemplateDraftSharedViews(contents.views); err != nil {
			return err
		}
	}
	if input.AutomationTemplates != nil {
		contents.config.AutomationTemplates = slices.Clone(*input.AutomationTemplates)
		if err := NormalizeAutomationTemplates(contents.config.AutomationTemplates); err != nil {
			return err
		}
	}
	if input.RecordNumberSeries != nil {
		var err error
		contents.config.RecordNumberSeries, err = NormalizeRecordNumberSeries(*input.RecordNumberSeries, nil)
		if err != nil {
			return err
		}
	}
	var err error
	contents.config.TaskTemplates, err = MaterializeTaskTemplateResources(contents.config.TaskTemplates, &contents.definition, false)
	return err
}

func validateTaskTemplateNodeDependencyShape(template TaskTemplate) error {
	return configmodel.ValidateTaskTemplateNodeDependencyShape(template)
}

func visitProjectPlanDeliverableGenerationIssues(config ProjectDefinition, types map[string]ProjectWorkItemType,
	workflows map[string]ProjectWorkflow, visit ProjectPublicationIssueVisitor,
) bool {
	return VisitProjectPlanDeliverableGenerationIssues(config, types, workflows, visit)
}
