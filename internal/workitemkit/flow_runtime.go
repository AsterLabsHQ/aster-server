package workitemkit

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"ones.local/backend/internal/definitionkit/configmodel"
	"ones.local/backend/internal/platform/errs"
)

const (
	MaxProjectRoleDefaultBindings = 200
	MaxProjectRoleDefaultMembers  = 50

	roleAppearanceManual          = "manual"
	roleAppearanceConditional     = "conditional"
	roleDefaultBusinessLineUnion  = "union"
	maxPlanDeliverableSlotsInFlow = 30
)

// RecordFlowSnapshot pins a work item's compiled workflow, forms, roles, and node graph.
type RecordFlowSnapshot struct {
	InitialStatusID string                                       `json:"initialStatusId"`
	Statuses        []configmodel.WorkflowStatus                 `json:"statuses"`
	Transitions     []configmodel.ProjectWorkflowTransition      `json:"transitions"`
	Forms           map[string]*configmodel.RecordTransitionForm `json:"forms,omitempty"`
	Roles           []configmodel.ProjectRoleDefinition          `json:"roles,omitempty"`
	NodeFlow        *configmodel.ProjectNodeFlow                 `json:"nodeFlow,omitempty"`
}

// Apply binds the pinned snapshot fields onto record.
func (flow RecordFlowSnapshot) Apply(record *Record, workflowID string) {
	record.WorkflowID = workflowID
	record.RoleDefinitions = ActiveRecordRoles(flow.Roles, record.InactiveRoleIDs())
	record.HasNodeFlow = flow.NodeFlow != nil
	record.Workflow = &configmodel.Workflow{
		InitialStatusID: flow.InitialStatusID, Statuses: flow.Statuses,
		Transitions: make([]configmodel.WorkflowTransition, 0, len(flow.Transitions)),
	}
	record.FlowTransitions = make([]configmodel.RecordFlowTransition, 0, len(flow.Transitions))
	for _, edge := range flow.Transitions {
		record.Workflow.Transitions = append(record.Workflow.Transitions, configmodel.WorkflowTransition{From: edge.From, To: edge.To})
		record.FlowTransitions = append(record.FlowTransitions, configmodel.RecordFlowTransition{
			From: edge.From, To: edge.To, RoleIDs: edge.RoleIDs, Form: flow.Forms[edge.FormID],
		})
	}
}

// ProjectWorkflowRoleDefinitions lists the role definitions bound to kind in order.
func ProjectWorkflowRoleDefinitions(config configmodel.ProjectDefinition, kind configmodel.ProjectWorkItemType) []configmodel.ProjectRoleDefinition {
	roles := make(map[string]configmodel.ProjectRoleDefinition, len(config.Roles))
	for _, role := range config.Roles {
		roles[role.ID] = role
	}
	definitions := make([]configmodel.ProjectRoleDefinition, 0, len(kind.RoleIDs))
	for _, id := range kind.RoleIDs {
		definitions = append(definitions, roles[id])
	}
	return definitions
}

// WithoutNodeResourceLinks strips authoring resource IDs from a compiled node flow.
func WithoutNodeResourceLinks(flow *configmodel.ProjectNodeFlow) *configmodel.ProjectNodeFlow {
	if flow == nil || !slices.ContainsFunc(flow.Nodes, func(node configmodel.ProjectWorkflowNode) bool { return node.ResourceID != "" }) {
		return flow
	}
	result := *flow
	result.Nodes = slices.Clone(flow.Nodes)
	for i := range result.Nodes {
		result.Nodes[i].ResourceID = ""
	}
	return &result
}

// WithoutPlanDeliverableGeneration strips generated deliverable templates from read-side projections.
func WithoutPlanDeliverableGeneration(plan *configmodel.ProjectPlanDeliverables) *configmodel.ProjectPlanDeliverables {
	if plan == nil || len(plan.Generate) == 0 {
		return plan
	}
	if len(plan.FieldIDs) == 0 && len(plan.Relations) == 0 {
		return nil
	}
	projected := *plan
	projected.Generate = nil
	return &projected
}

// WithoutNodeDeliverableGeneration strips generated deliverable templates from all nodes in a flow.
func WithoutNodeDeliverableGeneration(flow *configmodel.ProjectNodeFlow) *configmodel.ProjectNodeFlow {
	if flow == nil || !slices.ContainsFunc(flow.Nodes, func(node configmodel.ProjectWorkflowNode) bool {
		return node.PlanDeliverables != nil && len(node.PlanDeliverables.Generate) > 0
	}) {
		return flow
	}
	projected := *flow
	projected.Nodes = slices.Clone(flow.Nodes)
	for i := range projected.Nodes {
		node := &projected.Nodes[i]
		node.PlanDeliverables = WithoutPlanDeliverableGeneration(node.PlanDeliverables)
	}
	return &projected
}

// ExpandRecordWorkflowReviewElements expands shared review elements referenced by workflow nodes.
func ExpandRecordWorkflowReviewElements(config configmodel.ProjectDefinition, workflow configmodel.ProjectWorkflow) (configmodel.ProjectWorkflow, error) {
	if workflow.NodeFlow == nil {
		return workflow, nil
	}
	resources := make(map[string]configmodel.ProjectNodeResource, len(config.NodeResources))
	for _, resource := range config.NodeResources {
		resources[resource.ID] = resource
	}
	elements := make(map[string]configmodel.ProjectReviewElementDefinition, len(config.ReviewElements))
	for _, element := range config.ReviewElements {
		elements[element.Key] = element
	}
	flow := *workflow.NodeFlow
	flow.Nodes = slices.Clone(flow.Nodes)
	changed := false
	for i := range flow.Nodes {
		node := &flow.Nodes[i]
		resourcePlan := resources[node.ResourceID].PlanDeliverables
		if resourcePlan == nil && (node.PlanDeliverables == nil || !slices.ContainsFunc(node.PlanDeliverables.Generate, func(entry configmodel.ProjectPlanDeliverableGeneration) bool {
			return entry.ElementKey != ""
		})) {
			continue
		}
		var result configmodel.ProjectPlanDeliverables
		if node.PlanDeliverables != nil {
			result = *node.PlanDeliverables
			result.Generate = nil
		}
		if resourcePlan != nil {
			result.Generate = slices.Clone(resourcePlan.Generate)
		}
		if node.PlanDeliverables != nil {
			result.Generate = append(result.Generate, node.PlanDeliverables.Generate...)
		}
		if len(result.FieldIDs)+len(result.Relations)+len(result.Generate) > maxPlanDeliverableSlotsInFlow {
			return configmodel.ProjectWorkflow{}, errs.Invalid("invalid_project_plan_deliverables", "任务或节点的交付物配置无效")
		}
		ids := make(map[string]bool, len(result.Generate))
		keys := make(map[string]bool, len(result.Generate))
		for j, authored := range result.Generate {
			if ids[authored.ID] {
				return configmodel.ProjectWorkflow{}, errs.Invalid("invalid_project_plan_deliverable_generation", "同一流程节点或资源上的生成交付物须使用唯一标识")
			}
			ids[authored.ID] = true
			if authored.ElementKey == "" {
				continue
			}
			if keys[authored.ElementKey] {
				return configmodel.ProjectWorkflow{}, errs.Invalid("duplicate_review_element_reference", "同一流程节点或资源不能多次引用同一个共享评审要素")
			}
			keys[authored.ElementKey] = true
			element, ok := elements[authored.ElementKey]
			if !ok {
				return configmodel.ProjectWorkflow{}, errs.Invalid("review_element_referenced", "配置引用了已删除或尚未定义的评审要素："+authored.ElementKey)
			}
			entry := element.Generation(authored.ID)
			if overrides := authored.Overrides; overrides != nil {
				if overrides.Conditions != nil {
					entry.Conditions = *overrides.Conditions
				}
				if overrides.RequireCompletion != nil {
					entry.RequireCompletion = *overrides.RequireCompletion
				}
			}
			if len(entry.Values) == 0 {
				entry.Values = nil
			}
			if len(entry.Conditions) == 0 {
				entry.Conditions = nil
			} else {
				entry.Conditions = slices.Clone(entry.Conditions)
			}
			result.Generate[j] = entry
		}
		node.PlanDeliverables = &result
		changed = true
	}
	if !changed {
		return workflow, nil
	}
	workflow.NodeFlow = &flow
	return workflow, nil
}

// BuildRecordFlow compiles the pinned snapshot for kind and workflowID (or fallback).
func BuildRecordFlow(config configmodel.ProjectDefinition, kind configmodel.ProjectWorkItemType, workflowID string, fallback *configmodel.Workflow) (RecordFlowSnapshot, error) {
	flow := RecordFlowSnapshot{Roles: ProjectWorkflowRoleDefinitions(config, kind)}
	if workflowID == "" {
		flow.InitialStatusID, flow.Statuses = fallback.InitialStatusID, fallback.Statuses
		for _, edge := range fallback.Transitions {
			flow.Transitions = append(flow.Transitions, configmodel.ProjectWorkflowTransition{From: edge.From, To: edge.To})
		}
		return flow, nil
	}
	index := slices.IndexFunc(config.Workflows, func(workflow configmodel.ProjectWorkflow) bool { return workflow.ID == workflowID })
	if index < 0 || !slices.Contains(kind.WorkflowIDs, workflowID) {
		return RecordFlowSnapshot{}, errs.Invalid("invalid_workflow", "请选择当前工作项类型已配置的流程")
	}
	workflow, err := ExpandRecordWorkflowReviewElements(config, config.Workflows[index])
	if err != nil {
		return RecordFlowSnapshot{}, err
	}
	flow.InitialStatusID, flow.Statuses, flow.Transitions = workflow.InitialStatusID, workflow.Statuses, workflow.Transitions
	flow.NodeFlow = WithoutNodeResourceLinks(workflow.NodeFlow)
	forms := make(map[string]configmodel.ProjectForm, len(config.Forms))
	for _, form := range config.Forms {
		forms[form.ID] = form
	}
	fields := make(map[string]configmodel.ProjectField, len(config.Fields))
	for _, field := range config.Fields {
		fields[field.ID] = field
	}
	bindings := make(map[string]configmodel.ProjectFieldBinding, len(kind.FieldBindings))
	for _, binding := range kind.FieldBindings {
		bindings[binding.FieldID] = binding
	}
	flow.Forms = map[string]*configmodel.RecordTransitionForm{}
	addForm := func(id string) {
		if id == "" || flow.Forms[id] != nil {
			return
		}
		definition := forms[id]
		form := &configmodel.RecordTransitionForm{ID: definition.ID, Name: definition.Name, Fields: make([]configmodel.Field, 0, len(definition.Fields))}
		for _, field := range definition.Fields {
			configured := bindings[field.FieldID].AsProjectField(fields[field.FieldID])
			configured.Required = field.Required
			form.Fields = append(form.Fields, configured)
		}
		flow.Forms[id] = form
	}
	for _, edge := range workflow.Transitions {
		addForm(edge.FormID)
	}
	if flow.NodeFlow != nil {
		for _, node := range flow.NodeFlow.Nodes {
			addForm(node.FormID)
		}
	}
	return flow, nil
}

// NormalizeRecordRoles validates and deduplicates role assignments.
func NormalizeRecordRoles(input map[string][]string) (map[string][]string, error) {
	if input == nil {
		return nil, nil
	}
	assignments := make(map[string][]string, len(input))
	if len(input) > 80 {
		return nil, errs.Invalid("invalid_role_assignments", "每条工作项最多可分配 80 种流程角色")
	}
	for roleID, members := range input {
		if !fieldConfigIdentifier.MatchString(roleID) || members == nil {
			return nil, errs.Invalid("invalid_role_assignments", "流程角色标识或人员列表无效")
		}
		for _, member := range members {
			if !fieldConfigIdentifier.MatchString(member) {
				return nil, errs.Invalid("invalid_role_assignments", "流程角色人员标识无效")
			}
		}
		ids, err := NormalizeAssignees(members)
		if err != nil {
			return nil, err
		}
		assignments[roleID] = ids
	}
	return assignments, nil
}

// ChangedRecordRoles returns sorted role IDs whose member slices differ.
func ChangedRecordRoles(before, after map[string][]string) []string {
	var ids []string
	for id, members := range before {
		if !slices.Equal(members, after[id]) {
			ids = append(ids, id)
		}
	}
	for id := range after {
		if _, exists := before[id]; !exists {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids
}

// AuthorizeRecordTransition validates that memberID may transition record to status.
func AuthorizeRecordTransition(memberID string, record Record, status string) (*configmodel.RecordTransitionForm, error) {
	if !slices.ContainsFunc(record.Workflow.Transitions, func(edge configmodel.WorkflowTransition) bool {
		return edge.From == record.Status && edge.To == status
	}) {
		return nil, errs.Conflict("invalid_transition", "当前状态无法直接流转至所选状态")
	}
	for _, edge := range record.FlowTransitions {
		if edge.From != record.Status || edge.To != status {
			continue
		}
		if len(edge.RoleIDs) > 0 && !slices.ContainsFunc(edge.RoleIDs, func(id string) bool {
			return slices.Contains(record.RoleAssignments[id], memberID)
		}) {
			return nil, errs.Forbidden("transition_role_required", "当前成员需分配到允许执行此流转的角色")
		}
		return edge.Form, nil
	}
	return nil, nil
}

// WorkflowStatusCategory returns the category of status id within statuses.
func WorkflowStatusCategory(statuses []configmodel.WorkflowStatus, id string) string {
	for _, status := range statuses {
		if status.ID == id {
			return status.Category
		}
	}
	return ""
}

// StatusCategory returns the workflow status category for id.
func StatusCategory(workflow *configmodel.Workflow, id string) string {
	if workflow == nil {
		return ""
	}
	return WorkflowStatusCategory(workflow.Statuses, id)
}

// StatusArchivesOnEnter reports whether entering statusID automatically archives the record.
func StatusArchivesOnEnter(workflow *configmodel.Workflow, statusID string) bool {
	if workflow == nil {
		return false
	}
	for _, status := range workflow.Statuses {
		if status.ID == statusID {
			return status.ArchiveOnEnter
		}
	}
	return false
}

// EnteredRecordDone reports whether after transitioned into a done status from a non-done status.
func EnteredRecordDone(before, after Record) bool {
	return StatusCategory(before.Workflow, before.Status) != "done" && StatusCategory(after.Workflow, after.Status) == "done"
}

// ProjectFormConditionMatches evaluates one form/rule equality condition against values.
func ProjectFormConditionMatches(condition *configmodel.ProjectFormCondition, values map[string]json.RawMessage) bool {
	if condition == nil {
		return true
	}
	raw, exists := values[condition.FieldID]
	if !exists || len(raw) == 0 {
		return false
	}
	var actual, expected any
	if json.Unmarshal(raw, &actual) != nil || json.Unmarshal(condition.Equals, &expected) != nil {
		return false
	}
	return actual == expected
}

// RecordCreationRuleMatches checks business-line routing key and all field equality conditions.
func RecordCreationRuleMatches(conditions []configmodel.ProjectFormCondition, requiredBusinessLineKey, selectedBusinessLineKey string, values map[string]json.RawMessage) bool {
	return (requiredBusinessLineKey == "" || requiredBusinessLineKey == selectedBusinessLineKey) &&
		!slices.ContainsFunc(conditions, func(condition configmodel.ProjectFormCondition) bool {
			return !ProjectFormConditionMatches(&condition, values)
		})
}

// InvalidRecordRoleAppearanceOverride returns the standard 400 error for disallowed role appearance overrides.
func InvalidRecordRoleAppearanceOverride() error {
	return errs.Invalid("invalid_role_appearance_override", "只能手动调整当前工作项类型允许增删的角色")
}

// CanOverrideRecordRoleAppearance reports whether policy allows manual overrides.
func CanOverrideRecordRoleAppearance(policy configmodel.RoleAppearancePolicy) bool {
	return policy.Mode == roleAppearanceManual || policy.AllowOverride
}

// RoleAppearsByDefault reports whether a role appears by default given businessLineKey and values.
func RoleAppearsByDefault(policy configmodel.RoleAppearancePolicy, businessLineKey string, values map[string]json.RawMessage) bool {
	switch policy.Mode {
	case roleAppearanceManual:
		return false
	case roleAppearanceConditional:
		return slices.ContainsFunc(policy.Groups, func(group configmodel.RoleAppearanceGroup) bool {
			return RecordCreationRuleMatches(group.Conditions, group.BusinessLineKey, businessLineKey, values)
		})
	default:
		return true
	}
}

// EffectiveInactiveRecordRoleIDs computes the inactive role IDs for kind under overrides and defaults.
func EffectiveInactiveRecordRoleIDs(kind configmodel.ProjectWorkItemType, overrides map[string]bool, businessLineKey string, values map[string]json.RawMessage) ([]string, error) {
	if len(overrides) > 80 {
		return nil, InvalidRecordRoleAppearanceOverride()
	}
	for roleID := range overrides {
		policy, configured := kind.RoleAppearancePolicies[roleID]
		if !configured || !slices.Contains(kind.RoleIDs, roleID) || !CanOverrideRecordRoleAppearance(policy) {
			return nil, InvalidRecordRoleAppearanceOverride()
		}
	}
	var inactive []string
	for _, id := range kind.RoleIDs {
		if active, supplied := overrides[id]; supplied {
			if !active {
				inactive = append(inactive, id)
			}
		} else if !RoleAppearsByDefault(kind.RoleAppearancePolicies[id], businessLineKey, values) {
			inactive = append(inactive, id)
		}
	}
	return inactive, nil
}

// ValidateInactiveRoleAssignments rejects assignments to inactive roles.
func ValidateInactiveRoleAssignments(assignments map[string][]string, inactive []string) error {
	for _, id := range inactive {
		if len(assignments[id]) > 0 {
			return errs.Invalid("inactive_record_role", "请先启用角色，再为其分配人员")
		}
	}
	return nil
}

// ActiveRecordRoles returns roles minus inactive, or nil if none remain.
func ActiveRecordRoles(roles []configmodel.ProjectRoleDefinition, inactive []string) []configmodel.ProjectRoleDefinition {
	if len(inactive) > 0 {
		roles = slices.DeleteFunc(slices.Clone(roles), func(role configmodel.ProjectRoleDefinition) bool {
			return slices.Contains(inactive, role.ID)
		})
	}
	if len(roles) == 0 {
		return nil
	}
	return roles
}

// RecordInactiveRoleIDsColumn encodes inactive role IDs for the nullable JSONB column.
func RecordInactiveRoleIDsColumn(ids []string) (any, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	encoded, err := json.Marshal(ids)
	return string(encoded), err
}

// ValidateExpectedRoleDefaultsRevision validates an optional non-negative role-defaults revision.
func ValidateExpectedRoleDefaultsRevision(expected *int64) error {
	if expected != nil && *expected < 0 {
		return errs.Invalid("invalid_revision", "预期人员映射修订号须为非负整数")
	}
	return nil
}

// ApplyRecordRoleDefaultsFromBindings populates missing role assignments from project role-default rules.
func ApplyRecordRoleDefaultsFromBindings(kind configmodel.ProjectWorkItemType, explicit map[string][]string, record *Record, bindings map[string][]string,
	businessLineKey string, ancestorRoutingKeys ...string,
) error {
	roles := make(map[string]configmodel.ProjectRoleDefinition, len(record.RoleDefinitions))
	for _, role := range record.RoleDefinitions {
		roles[role.ID] = role
	}
	lineDistance := make(map[string]int, len(ancestorRoutingKeys)+1)
	lineDistance[businessLineKey] = 0
	for i, key := range ancestorRoutingKeys {
		if _, seen := lineDistance[key]; !seen {
			lineDistance[key] = i + 1
		}
	}
	fallbackDistance := len(ancestorRoutingKeys) + 1
	type matchedRoleDefault struct {
		distance int
		people   []string
	}
	matches := make(map[string]matchedRoleDefault, len(roles))
	for _, rule := range kind.RoleDefaultRules {
		_, supplied := explicit[rule.RoleID]
		if _, known := roles[rule.RoleID]; !known || supplied || (rule.WorkflowID != "" && rule.WorkflowID != record.WorkflowID) {
			continue
		}
		mode := kind.RoleDefaultBusinessLineModes[rule.RoleID]
		distance := 0
		if mode == "" {
			if rule.BusinessLineKey != "" && rule.BusinessLineKey != businessLineKey {
				continue
			}
		} else if rule.BusinessLineKey == "" {
			distance = fallbackDistance
		} else {
			var eligible bool
			distance, eligible = lineDistance[rule.BusinessLineKey]
			if !eligible {
				continue
			}
		}
		if !RecordCreationRuleMatches(rule.Conditions, "", "", record.Values) {
			continue
		}
		people := bindings[rule.BindingKey]
		if previous, matched := matches[rule.RoleID]; matched {
			if mode == roleDefaultBusinessLineUnion && distance != fallbackDistance && previous.distance != fallbackDistance {
				previous.people = append(previous.people, people...)
				matches[rule.RoleID] = previous
				continue
			}
			if distance >= previous.distance {
				continue
			}
		}
		if mode == roleDefaultBusinessLineUnion {
			people = slices.Clone(people)
		}
		matches[rule.RoleID] = matchedRoleDefault{distance, people}
	}
	for _, role := range record.RoleDefinitions {
		people := matches[role.ID].people
		if len(people) == 0 || (!role.Multiple && len(people) > 1) {
			continue
		}
		if kind.RoleDefaultBusinessLineModes[role.ID] == roleDefaultBusinessLineUnion {
			slices.Sort(people)
			people = slices.Compact(people)
			if len(people) > MaxProjectRoleDefaultMembers {
				return errs.Invalid("role_default_union_too_large", "合并后的角色默认人员不能超过 50 人")
			}
		}
		if record.RoleAssignments == nil {
			record.RoleAssignments = make(map[string][]string)
		}
		record.RoleAssignments[role.ID] = people
	}
	return nil
}

// FilterReleaseItems returns a new slice containing items where visible returns true.
func FilterReleaseItems[T any](items []T, visible func(T) bool) []T {
	filtered := make([]T, 0, len(items))
	for _, item := range items {
		if visible(item) {
			filtered = append(filtered, item)
		}
	}
	return filtered
}

// MatchesGroupIDs reports whether active intersects required.
func MatchesGroupIDs(active, required []string) bool {
	return slices.ContainsFunc(required, func(id string) bool { return slices.Contains(active, id) })
}

// DirectedInitialLink orients an initial link according to direction ("reverse" swaps endpoints).
func DirectedInitialLink(relationID, direction, recordID, peerID string) Link {
	if direction == "reverse" {
		recordID, peerID = peerID, recordID
	}
	return Link{RelationID: relationID, SourceID: recordID, TargetID: peerID}
}

// RecordContentChanges builds structured field/title diff entries between before and after.
func RecordContentChanges(before, after Record, fieldIDs []string) []RecordHistoryChange {
	changes := make([]RecordHistoryChange, 0, len(fieldIDs)+1)
	if before.Title != after.Title {
		var previous json.RawMessage
		if before.ID != "" {
			previous, _ = json.Marshal(before.Title)
		}
		current, _ := json.Marshal(after.Title)
		changes = append(changes, RecordHistoryChange{Field: "title", Before: previous, After: current})
	}
	for _, id := range fieldIDs {
		changes = append(changes, RecordHistoryChange{Field: "value", FieldID: id, Before: before.Values[id], After: after.Values[id]})
	}
	return changes
}

// SafeRecordCSVText neutralizes spreadsheet formula injection prefixes.
func SafeRecordCSVText(value string) string {
	trimmed := strings.TrimLeftFunc(value, func(char rune) bool {
		return unicode.Is(unicode.Cf, char) || unicode.IsSpace(char) && char != '\t' && char != '\r' && char != '\n'
	})
	first, _ := utf8.DecodeRuneInString(trimmed)
	switch first {
	case '=', '+', '-', '@', '＝', '＋', '－', '＠', '\t', '\r', '\n':
		return "'" + value
	default:
		return value
	}
}

// RecordHasNewWorkflowVersionSQL checks whether record r has a newer published workflow snapshot.
const RecordHasNewWorkflowVersionSQL = `EXISTS (
	SELECT 1 FROM projects workflow_project
	JOIN project_record_flows workflow_pinned ON
		(workflow_pinned.tenant_id, workflow_pinned.project_id, workflow_pinned.config_revision, workflow_pinned.type_id, workflow_pinned.flow_key) =
		(r.tenant_id, r.project_id, r.flow_config_revision, r.type_id, r.flow_key)
	LEFT JOIN project_record_flows workflow_available ON
		(workflow_available.tenant_id, workflow_available.project_id, workflow_available.config_revision, workflow_available.type_id, workflow_available.flow_key) =
		(r.tenant_id, r.project_id, COALESCE((SELECT revision FROM project_config_revisions
			WHERE (tenant_id, project_id) = (r.tenant_id, r.project_id)
			AND revision <= workflow_project.current_config_revision AND (revision = 1 OR definition_draft_revision IS NOT NULL)
			ORDER BY revision DESC LIMIT 1), 0), r.type_id, r.flow_key)
	WHERE (workflow_project.tenant_id, workflow_project.id) = (r.tenant_id, r.project_id)
		AND workflow_available.snapshot IS DISTINCT FROM workflow_pinned.snapshot
)`

// RecordHasNewWorkflowVersionAtSQL builds the SQL EXISTS predicate checking whether record r has a newer workflow snapshot.
func RecordHasNewWorkflowVersionAtSQL(projectSource, definitionRevision string) string {
	return `EXISTS (
	SELECT 1 FROM ` + projectSource + ` workflow_project
	JOIN project_record_flows workflow_pinned ON
		(workflow_pinned.tenant_id, workflow_pinned.project_id, workflow_pinned.config_revision, workflow_pinned.type_id, workflow_pinned.flow_key) =
		(r.tenant_id, r.project_id, r.flow_config_revision, r.type_id, r.flow_key)
	LEFT JOIN project_record_flows workflow_available ON
		(workflow_available.tenant_id, workflow_available.project_id, workflow_available.config_revision, workflow_available.type_id, workflow_available.flow_key) =
		(r.tenant_id, r.project_id, ` + definitionRevision + `, r.type_id, r.flow_key)
	WHERE (workflow_project.tenant_id, workflow_project.id) = (r.tenant_id, r.project_id)
		AND workflow_available.snapshot IS DISTINCT FROM workflow_pinned.snapshot
)`
}

// RelatedViewSourceWorkflowSQL builds the SQL predicate matching workflow IDs for a related view source.
func RelatedViewSourceWorkflowSQL(alias, parameter string) string {
	return `(cardinality(` + parameter + `::text[]) = 0 OR ` + alias + `.flow_key = ANY(` + parameter + `::text[]))`
}

// SameDefinition compares two JSON-serializable config values by canonical marshaling.
func SameDefinition(left, right any) bool {
	a, errA := json.Marshal(left)
	b, errB := json.Marshal(right)
	return errA == nil && errB == nil && bytes.Equal(a, b)
}
