package definition

import (
	"slices"

	"ones.local/backend/internal/definitionkit/configengine"
)

// Group mappings apply once, when a project copies a definition from a template of another
// space: the copied definition and modules refer to the target space's groups from then on.
func remapProjectDefinitionGroups(definition *ProjectDefinition, mappings map[string]string) {
	if len(mappings) == 0 {
		return
	}
	for _, groups := range definitionGroupReferences(definition) {
		if len(*groups) > 0 {
			*groups = remappedGroupIDs(*groups, mappings)
		}
	}
}

func remapTemplateModuleGroups(modules []Module, mappings map[string]string) {
	if len(mappings) == 0 {
		return
	}
	for i := range modules {
		if len(modules[i].VisibleGroupIDs) > 0 {
			modules[i].VisibleGroupIDs = remappedGroupIDs(modules[i].VisibleGroupIDs, mappings)
		}
	}
}

// definitionGroupReferences copies every group reference list of the definition's types so the
// caller can rewrite them without touching a shared original.
func definitionGroupReferences(definition *ProjectDefinition) []*[]string {
	definition.Types = slices.Clone(definition.Types)
	var references []*[]string
	for i := range definition.Types {
		kind := &definition.Types[i]
		references = append(references, &kind.ReadGroupIDs)
		kind.VisibilityRules = configengine.CloneWorkItemVisibilityRules(kind.VisibilityRules)
		for j := range kind.VisibilityRules {
			references = append(references, &kind.VisibilityRules[j].GroupIDs)
		}
		if kind.MediaFieldPolicy != nil {
			p := *kind.MediaFieldPolicy
			kind.MediaFieldPolicy = &p
			references = append(references, &p.ReadGroupIDs, &p.WriteGroupIDs)
		}
		kind.FieldBindings = slices.Clone(kind.FieldBindings)
		for j := range kind.FieldBindings {
			binding := &kind.FieldBindings[j]
			references = append(references, &binding.ReadGroupIDs, &binding.WriteGroupIDs)
		}
		if kind.ActionPolicy != nil {
			policy := *kind.ActionPolicy
			kind.ActionPolicy = &policy
			for _, rule := range policy.RuleSlots() {
				if *rule != nil {
					copied := **rule
					*rule = &copied
					references = append(references, &copied.GroupIDs)
				}
			}
		}
	}
	return references
}

func remappedGroupIDs(ids []string, mappings map[string]string) []string {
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
