package store

import "slices"

const (
	projectViewCriteriaReaders = "view_readers"
	projectViewCriteriaAdmins  = "project_administrators"
)

func normalizeProjectViewCriteriaAudience(input *ViewInput) error {
	if input.Visibility == "shared" && input.CriteriaAudience == "" {
		input.CriteriaAudience = projectViewCriteriaReaders
	}
	if validProjectViewCriteriaAudience(*input) {
		return nil
	}
	return invalid("invalid_project_view_criteria_audience", "请选择有效的共享视图查询范围")
}

func validProjectViewCriteriaAudience(input ViewInput) bool {
	switch input.Visibility {
	case "private":
		return input.CriteriaAudience == ""
	case "shared":
		return input.CriteriaAudience == projectViewCriteriaReaders || input.CriteriaAudience == projectViewCriteriaAdmins
	default:
		return false
	}
}

func projectViewMayQuery(view SavedView, directAdmin bool) bool {
	switch view.Visibility {
	case "private":
		return view.CriteriaAudience == ""
	case "shared":
		return view.CriteriaAudience == projectViewCriteriaReaders ||
			(view.CriteriaAudience == projectViewCriteriaAdmins && directAdmin)
	default:
		return false
	}
}

// View lookup still checks the live view ACL. Eligibility to execute the
// stored definition depends only on its declared audience and caller role.
func requireProjectViewQueryAudience(view SavedView, directAdmin bool) error {
	if projectViewMayQuery(view, directAdmin) {
		return nil
	}
	return &Error{Status: 403, Code: "project_view_query_forbidden", Message: "当前成员无权执行此视图的查询"}
}

func projectViewExplicitCriteria(input ViewInput) []string {
	var ids []string
	if input.Filter != nil {
		ids = collectRecordFilterFields(*input.Filter, ids)
	}
	if input.FormulaSort != nil {
		ids = append(ids, input.FormulaSort.FieldID)
	}
	if input.GroupFieldID != "" {
		ids = append(ids, input.GroupFieldID)
	}
	return ids
}

func (catalog viewCatalog) validateCriteriaAudience(input ViewInput) error {
	if input.Visibility != "shared" {
		return nil
	}
	if !validProjectViewCriteriaAudience(input) {
		return invalid("invalid_project_view_criteria_audience", "请选择有效的共享视图查询范围")
	}
	ids := projectViewExplicitCriteria(input)
	if input.CriteriaAudience != projectViewCriteriaReaders || len(ids) == 0 {
		return nil
	}
	readable := catalog.sharedCriteriaReadability(input.TypeID)
	if slices.ContainsFunc(ids, func(id string) bool { return !readable(id) }) {
		return invalid("project_view_criteria_audience_conflict", "共享视图查询使用的字段及依赖必须对视图读者可读")
	}
	return nil
}

func (catalog viewCatalog) sharedCriteriaReadability(typeID string) func(string) bool {
	fields := indexBy(catalog.types[typeID].Fields, func(field Field) string { return field.ID })
	rollups := catalog.sharedCriteriaRollups(typeID)
	return formulaReadabilityWithRollups(fields, func(id string) bool {
		return !fields[id].HasReadRestrictions()
	}, func(ref formulaRollupRef) bool { return rollups[ref.ID] })
}

// Configuration-only administrators can keep or extend reader eligibility.
// Removing eligibility may conflict with views they cannot see; only a
// current direct project administrator may perform that class of change.
func requireProjectViewCriteriaPolicyChange(projectRole string, prior, target *ProjectDefinition) error {
	if projectRole == "admin" {
		return nil
	}
	previous := viewCatalog{definition: prior, types: indexBy(materializeProjectDefinition(*prior).Types, func(kind Type) string { return kind.ID })}
	next := viewCatalog{definition: target, types: indexBy(materializeProjectDefinition(*target).Types, func(kind Type) string { return kind.ID })}
	for typeID, kind := range previous.types {
		wasReadable, nowReadable := previous.sharedCriteriaReadability(typeID), next.sharedCriteriaReadability(typeID)
		if slices.ContainsFunc(kind.Fields, func(field Field) bool { return wasReadable(field.ID) && !nowReadable(field.ID) }) {
			return &Error{Status: 403, Code: "project_admin_required", Message: "缩小共享查询字段的可用范围需要项目管理员权限"}
		}
	}
	return nil
}

// A same-project relation rollup can participate only when every traversed
// type has a uniform audience and all relation selectors and sums are public.
// Ownership hops may depend on protected node assignment metadata.
func (catalog viewCatalog) sharedCriteriaRollups(sourceTypeID string) map[string]bool {
	if catalog.definition == nil || len(catalog.definition.Rollups) == 0 {
		return nil
	}
	types := make(map[string]ProjectWorkItemType, len(catalog.definition.Types))
	for _, kind := range catalog.definition.Types {
		if resolved, found := catalog.types[kind.ID]; found && entityTypeUnrestricted(resolved) {
			types[kind.ID] = kind
		}
	}
	relations := indexBy(catalog.definition.Relations, func(relation Relation) string { return relation.ID })
	readable := make(map[string]bool)
	for _, rollup := range catalog.definition.Rollups {
		if rollup.SourceTypeID != sourceTypeID {
			continue
		}
		terminals, err := rollupTerminalTypes(rollup, types, relations)
		if err != nil || slices.ContainsFunc(rollup.Path, func(hop ProjectRollupHop) bool {
			if hop.Kind == rollupDescendantsHop {
				// Hierarchy relations cannot define a field selector.
				return false
			}
			relation := relations[hop.RelationID]
			return hop.Kind == rollupChildrenHop || !catalog.publicCriteriaField(relation.TargetTypeID, relation.TargetFieldID)
		}) {
			continue
		}
		readable[rollup.ID] = true
		for terminal := range terminals {
			if !catalog.publicCriteriaField(terminal, rollup.FieldID) {
				readable[rollup.ID] = false
				break
			}
		}
	}
	return readable
}

func (catalog viewCatalog) publicCriteriaField(typeID, fieldID string) bool {
	if fieldID == "" {
		return true
	}
	return slices.ContainsFunc(catalog.types[typeID].Fields, func(field Field) bool {
		return field.ID == fieldID && !field.HasReadRestrictions()
	})
}
