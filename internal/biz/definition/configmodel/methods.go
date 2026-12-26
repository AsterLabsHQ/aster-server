package configmodel

import (
	"slices"
	"strings"
)

// MaxOptionDepth is the maximum nesting depth of cascading field options.
const MaxOptionDepth = 5

// CloneNumberFormat returns a deep copy of format, or nil when format is nil.
func CloneNumberFormat(format *NumberFormat) *NumberFormat {
	if format == nil {
		return nil
	}
	copied := *format
	if format.Decimals != nil {
		decimals := *format.Decimals
		copied.Decimals = &decimals
	}
	return &copied
}

// OptionEffectivelyDisabled returns the set of option IDs that are disabled directly
// or through any disabled ancestor.
func OptionEffectivelyDisabled(options []Option) map[string]bool {
	if len(options) == 0 {
		return nil
	}
	byID := make(map[string]Option, len(options))
	hasDisabled := false
	for _, opt := range options {
		byID[opt.ID] = opt
		if opt.Disabled {
			hasDisabled = true
		}
	}
	if !hasDisabled {
		return nil
	}
	disabled := make(map[string]bool)
	for _, opt := range options {
		cur := opt
		for depth := 0; depth <= MaxOptionDepth+1; depth++ {
			if cur.Disabled {
				disabled[opt.ID] = true
				break
			}
			if cur.ParentID == "" {
				break
			}
			parent, ok := byID[cur.ParentID]
			if !ok {
				break
			}
			cur = parent
		}
	}
	return disabled
}

// OptionHasChildren returns the set of option IDs that are referenced as a parent
// by at least one option (enabled or disabled) in the same field.
func OptionHasChildren(options []Option) map[string]bool {
	var parents map[string]bool
	for _, opt := range options {
		if opt.ParentID == "" {
			continue
		}
		if parents == nil {
			parents = make(map[string]bool)
		}
		parents[opt.ParentID] = true
	}
	return parents
}

// OptionParentMap returns optionID -> parentID for options that have a parent.
func OptionParentMap(options []Option) map[string]string {
	var parents map[string]string
	for _, opt := range options {
		if opt.ParentID == "" {
			continue
		}
		if parents == nil {
			parents = make(map[string]string)
		}
		parents[opt.ID] = opt.ParentID
	}
	return parents
}

// OptionPaths returns optionID -> "Root / ... / Label" for every option that has a parent.
// Options without a parent are omitted so flat fields pay no allocation.
func OptionPaths(options []Option) map[string]string {
	if !slices.ContainsFunc(options, func(opt Option) bool { return opt.ParentID != "" }) {
		return nil
	}
	byID := make(map[string]Option, len(options))
	for _, opt := range options {
		byID[opt.ID] = opt
	}
	paths := make(map[string]string)
	for _, opt := range options {
		if opt.ParentID == "" {
			continue
		}
		parts := []string{opt.Label}
		cur := opt
		seen := map[string]bool{opt.ID: true}
		for cur.ParentID != "" && len(parts) <= MaxOptionDepth {
			if seen[cur.ParentID] {
				break
			}
			parent, ok := byID[cur.ParentID]
			if !ok {
				break
			}
			seen[parent.ID] = true
			parts = append(parts, parent.Label)
			cur = parent
		}
		slices.Reverse(parts)
		paths[opt.ID] = strings.Join(parts, " / ")
	}
	return paths
}

// ExpandOptionIDsFromParents expands selected option IDs to include every descendant
// reachable via parents (optionID -> parentID), preserving deterministic display order.
// The boolean reports whether any descendant was added.
func ExpandOptionIDsFromParents(options []string, parents map[string]string, selected []string) ([]string, bool) {
	if len(parents) == 0 || len(selected) == 0 {
		return selected, false
	}
	children := make(map[string][]string)
	for _, id := range options {
		if parentID := parents[id]; parentID != "" {
			children[parentID] = append(children[parentID], id)
		}
	}
	if len(children) == 0 {
		return selected, false
	}
	seen := make(map[string]bool, len(selected))
	initial := make(map[string]bool, len(selected))
	for _, id := range selected {
		initial[id] = true
	}
	expanded := make([]string, 0, len(selected))
	added := false
	var appendSubtree func(id string, depth int)
	appendSubtree = func(id string, depth int) {
		if seen[id] || depth > MaxOptionDepth+1 {
			return
		}
		seen[id] = true
		if !initial[id] {
			added = true
		}
		expanded = append(expanded, id)
		for _, childID := range children[id] {
			appendSubtree(childID, depth+1)
		}
	}
	for _, id := range selected {
		appendSubtree(id, 1)
	}
	return expanded, added
}

// AsField projects a compound child definition onto a standalone Field value.
func (child CompoundFieldChild) AsField() Field {
	return Field{
		ID:           child.ID,
		Name:         child.Name,
		HelpText:     child.HelpText,
		HelpLinks:    child.HelpLinks,
		Kind:         child.Kind,
		Required:     child.Required,
		Options:      child.Options,
		NumberFormat: CloneNumberFormat(child.NumberFormat),
	}
}

// HasReadRestrictions reports whether field restricts read access by role or group.
func (field Field) HasReadRestrictions() bool {
	return len(field.ReadRoleIDs) > 0 || len(field.ReadGroupIDs) > 0
}

// HasWriteRestrictions reports whether field restricts write access by role or group.
func (field Field) HasWriteRestrictions() bool {
	return len(field.WriteRoleIDs) > 0 || len(field.WriteGroupIDs) > 0
}

// HasReadRestrictions reports whether binding restricts read access by role or group.
func (binding ProjectFieldBinding) HasReadRestrictions() bool {
	return len(binding.ReadRoleIDs) > 0 || len(binding.ReadGroupIDs) > 0
}

// AsProjectField projects a definition field onto a runtime Field.
func (field ProjectField) AsProjectField(required bool) Field {
	return Field{
		ID:             field.ID,
		Key:            field.Key,
		Name:           field.Name,
		HelpText:       field.HelpText,
		HelpLinks:      field.HelpLinks,
		Kind:           field.Kind,
		Required:       required,
		Options:        field.Options,
		Children:       field.Children,
		CompoundLayout: field.CompoundLayout,
		Formula:        field.Formula,
		NumberFormat:   CloneNumberFormat(field.NumberFormat),
	}
}

// AsProjectField projects a bound field onto a runtime Field.
func (binding ProjectFieldBinding) AsProjectField(definition ProjectField) Field {
	field := definition.AsProjectField(binding.Required)
	field.ReadRoleIDs, field.WriteRoleIDs = binding.ReadRoleIDs, binding.WriteRoleIDs
	field.ReadGroupIDs, field.WriteGroupIDs = binding.ReadGroupIDs, binding.WriteGroupIDs
	return field
}

// InitializeLists ensures required top-level definition slices are non-nil.
func (config *ProjectDefinition) InitializeLists() {
	if config.Types == nil {
		config.Types = []ProjectWorkItemType{}
	}
	if config.Fields == nil {
		config.Fields = []ProjectField{}
	}
	if config.Roles == nil {
		config.Roles = []ProjectRoleDefinition{}
	}
	if config.Relations == nil {
		config.Relations = []Relation{}
	}
	if config.Workflows == nil {
		config.Workflows = []ProjectWorkflow{}
	}
	if config.Forms == nil {
		config.Forms = []ProjectForm{}
	}
}

// Rules returns all configured non-nil action rules on policy.
func (policy *WorkItemActionPolicy) Rules() []*WorkItemActionRule {
	slots := policy.RuleSlots()
	rules := make([]*WorkItemActionRule, 0, len(slots))
	for _, slot := range slots {
		if *slot != nil {
			rules = append(rules, *slot)
		}
	}
	return rules
}

// RuleSlots returns pointers to all action rule fields on policy.
func (policy *WorkItemActionPolicy) RuleSlots() []**WorkItemActionRule {
	return []**WorkItemActionRule{
		&policy.Create,
		&policy.Update,
		&policy.BatchUpdate,
		&policy.Export,
		&policy.Transition,
		&policy.Archive,
		&policy.Restore,
		&policy.Delete,
		&policy.Recover,
		&policy.TeamWorkTime,
		&policy.TeamWorkload,
	}
}

// Generation expands a shared review element definition into a deliverable generation rule.
func (element ProjectReviewElementDefinition) Generation(id string) ProjectPlanDeliverableGeneration {
	return ProjectPlanDeliverableGeneration{
		ID:                id,
		ElementKey:        element.Key,
		TargetTypeID:      element.TargetTypeID,
		WorkflowID:        element.WorkflowID,
		Title:             element.Title,
		RequireCompletion: element.RequireCompletion,
		Values:            element.Values,
		Conditions:        element.Conditions,
		ConclusionNodeID:  element.ConclusionNodeID,
		RequireConclusion: element.RequireConclusion,
		Trimmable:         element.Trimmable,
	}
}

// ScheduleLinksPredecessor reports whether item links its predecessor in scheduling.
func (item TaskTemplateItem) ScheduleLinksPredecessor(id string) bool {
	return !slices.Contains(item.ScheduleExcludedPredecessorIDs, id)
}

// MatchesParentWorkflow reports whether template applies to workflowID.
func (template TaskTemplate) MatchesParentWorkflow(workflowID string) bool {
	return template.ParentWorkflowID == "" || template.ParentWorkflowID == workflowID
}

// TargetsParentNode reports whether template has any task-before-node dependency.
func (template TaskTemplate) TargetsParentNode() bool {
	return slices.ContainsFunc(template.NodeDependencies, func(edge TaskTemplateNodeDependency) bool {
		return edge.Direction == "task_before_node"
	})
}

// ChangesParentPlan reports whether applying template modifies the parent's schedule graph.
func (template TaskTemplate) ChangesParentPlan() bool {
	return len(template.NodeDependencies) != 0 || len(template.ScheduleRules) != 0
}

// HoldsParentNodeStart reports whether template blocks startNodeID with a finish-to-start edge.
func (template TaskTemplate) HoldsParentNodeStart(startNodeID string) bool {
	return slices.ContainsFunc(template.NodeDependencies, func(edge TaskTemplateNodeDependency) bool {
		return edge.Direction == "task_before_node" && edge.NodeID == startNodeID && edge.Kind == "finish_to_start"
	})
}

// GraphID returns the schedule graph vertex key for endpoint.
func (endpoint TaskTemplateScheduleEndpoint) GraphID() string {
	if endpoint.TaskItemID != "" {
		return "task:" + endpoint.TaskItemID
	}
	return "node:" + endpoint.NodeID
}

// ConfirmedMembers returns the member IDs whose votes on attempt have not been revoked.
func (attempt RecordNodeAttempt) ConfirmedMembers() []string {
	confirmed := make([]string, 0, len(attempt.Votes))
	for _, vote := range attempt.Votes {
		if vote.RevokedAt == nil {
			confirmed = append(confirmed, vote.MemberID)
		}
	}
	return confirmed
}

// HasElementRules reports whether conclusion evaluates rules sourced from review elements.
func (conclusion *ProjectNodeConclusion) HasElementRules() bool {
	return conclusion != nil && slices.ContainsFunc(conclusion.Rules, func(rule ProjectNodeConclusionRule) bool {
		return rule.Source == "elements"
	})
}

// Option looks up a conclusion option by ID.
func (conclusion ProjectNodeConclusion) Option(id string) (ProjectNodeConclusionOption, bool) {
	index := slices.IndexFunc(conclusion.Options, func(option ProjectNodeConclusionOption) bool { return option.ID == id })
	if index < 0 {
		return ProjectNodeConclusionOption{}, false
	}
	return conclusion.Options[index], true
}

// Matches evaluates whether rule's comparison threshold holds.
func (rule ProjectNodeConclusionRule) Matches(matched, resolved, eligible int) bool {
	switch rule.Comparison {
	case "veto":
		return matched > 0
	case "unanimous":
		return matched == resolved && resolved == eligible
	case "more_than", "at_least":
		share, threshold := matched*100, *rule.Percent*resolved
		return share > threshold || (rule.Comparison == "at_least" && share == threshold && matched > 0)
	default:
		return false
	}
}
