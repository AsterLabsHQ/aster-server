package store

import (
	"context"
	"slices"

	"ones.local/backend/internal/crossspacekit"
)

type crossSpaceFieldAdoption struct {
	PreviousRevision int64
	Retained         []ProjectCrossSpaceFieldBinding
	Removed          bool
}

// planCrossSpaceFieldAdoption keeps the project's cross-space field bindings that the new
// definition still supports and drops those whose field it removed.
func (scope configScope) planCrossSpaceFieldAdoption(ctx context.Context, target ProjectDefinition) (*crossSpaceFieldAdoption, error) {
	current, err := loadCrossSpaceFieldBindings(ctx, scope.tx, scope.tenant, scope.project)
	if err != nil || len(current.Bindings) == 0 {
		return nil, err
	}
	plan := &crossSpaceFieldAdoption{PreviousRevision: current.Revision, Retained: []ProjectCrossSpaceFieldBinding{}}
	types := indexBy(target.Types, func(kind ProjectWorkItemType) string { return kind.ID })
	for _, binding := range current.Bindings {
		kind := types[binding.TypeID]
		i := slices.IndexFunc(kind.CrossSpaceFields, func(field ProjectCrossSpaceFieldDefinition) bool { return field.ID == binding.FieldID })
		if i < 0 {
			plan.Removed = true
			continue
		}
		field := kind.CrossSpaceFields[i]
		relation, err := loadCrossSpaceRelation(ctx, scope.tx, scope.tenant, binding.RelationID, false)
		if err != nil {
			return nil, err
		}
		if _, ok := crossSpaceFieldBindingOption(scope.project, kind, field, relation); !ok {
			return nil, conflict("cross_space_field_binding_incompatible", "目标版本中的跨空间字段「"+field.Name+"」与当前映射不兼容，请先调整映射")
		}
		plan.Retained = append(plan.Retained, binding)
	}
	return plan, nil
}

func (scope configScope) persistCrossSpaceFieldAdoption(ctx context.Context, actor Principal, plan *crossSpaceFieldAdoption) error {
	if plan == nil || !plan.Removed {
		return nil
	}
	write := crossspacekit.HooksFrom(ctx).Writer.ReplaceFieldBindings
	if write == nil {
		return errMissingCrossSpaceWriter
	}
	return write(ctx, scope.tx, crossSpaceActor(actor), scope.project, ProjectCrossSpaceFieldBindings{
		Revision: plan.PreviousRevision + 1, Bindings: plan.Retained,
	})
}
