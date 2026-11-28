package store

import (
	"context"
	"slices"
)

type crossSpaceFieldAdoption struct {
	PreviousRevision int64
	Retained         []ProjectCrossSpaceFieldBinding
	Removed          bool
}

func (scope projectReleaseScope) planCrossSpaceFieldAdoption(ctx context.Context, target *SpaceRelease) (*crossSpaceFieldAdoption, error) {
	current, err := loadCrossSpaceFieldBindings(ctx, scope.tx, scope.tenant, scope.project)
	if err != nil || len(current.Bindings) == 0 {
		return nil, err
	}
	plan := &crossSpaceFieldAdoption{PreviousRevision: current.Revision, Retained: []ProjectCrossSpaceFieldBinding{}}
	types := indexBy(target.Configuration.Types, func(kind SpaceType) string { return kind.ID })
	for _, binding := range current.Bindings {
		kind := types[binding.TypeID]
		i := slices.IndexFunc(kind.CrossSpaceFields, func(field SpaceCrossSpaceField) bool { return field.ID == binding.FieldID })
		if i < 0 {
			plan.Removed = true
			continue
		}
		field := kind.CrossSpaceFields[i]
		relation, err := loadCrossSpaceRelation(ctx, scope.tx, scope.tenant, binding.RelationID, false)
		if err != nil {
			return nil, err
		}
		if _, ok := crossSpaceFieldBindingOption(scope.spaceID, target, kind, field, relation); !ok {
			return nil, conflict("cross_space_field_binding_incompatible", "目标版本中的跨空间字段「"+field.Name+"」与当前映射不兼容，请先调整映射")
		}
		plan.Retained = append(plan.Retained, binding)
	}
	return plan, nil
}

func (scope projectReleaseScope) persistCrossSpaceFieldAdoption(ctx context.Context, actor Principal, plan *crossSpaceFieldAdoption) error {
	if plan == nil || !plan.Removed {
		return nil
	}
	return persistCrossSpaceFieldBindings(ctx, scope.tx, actor, scope.project, ProjectCrossSpaceFieldBindings{
		Revision: plan.PreviousRevision + 1, Bindings: plan.Retained,
	})
}
