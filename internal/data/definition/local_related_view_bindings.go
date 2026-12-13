package definition

import (
	"context"
	"encoding/json"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
)

// Keep these identities private to each project revision. Templates and
// draft payloads carry logical operands only. Reuse the exact prior release
// (or the release being restored), never a search through project history.
func (scope configScope) localRelatedViewBindings(ctx context.Context, definition definitionbiz.ProjectDefinition, priorRevision int64) ([]byte, error) {
	type bindingsByForm map[string]map[string]viewsmodel.RelatedViewBindings
	var prior bindingsByForm
	result := bindingsByForm{}
	relations := indexBy(definition.Relations, func(r Relation) string { return r.ID })
	aggregates := indexBy(definition.AggregateFields, func(a ProjectAggregateField) string { return a.ID })
	fields := indexBy(definition.Fields, func(f ProjectField) string { return f.ID })
	for _, form := range definition.Forms {
		if form.DetailLayout == nil {
			continue
		}
		for _, tab := range form.DetailLayout.Tabs {
			for _, view := range tab.RelatedViews {
				if view.DefaultOperations == nil || view.DefaultOperations.Filter == nil {
					continue
				}
				resolved, err := configengine.ResolveProjectRelatedViewAggregateColumns(view, form.TypeID, relations, aggregates)
				if err != nil {
					return nil, err
				}
				options := localRelatedChoices(scope.project, resolved, relations, fields)
				if len(options) == 0 {
					continue
				}
				if prior == nil && priorRevision > 0 {
					var raw []byte
					if err := scope.tx.QueryRowContext(ctx, `SELECT related_view_bindings FROM project_config_revisions
						WHERE (tenant_id,project_id,revision)=($1,$2,$3)`, scope.args(priorRevision)...).Scan(&raw); err != nil {
						return nil, err
					}
					if err := json.Unmarshal(raw, &prior); err != nil {
						return nil, err
					}
				}
				captured := options.Capture(view.DefaultOperations.Filter, prior[form.ID][view.ID])
				if len(captured) == 0 {
					continue
				}
				if result[form.ID] == nil {
					result[form.ID] = map[string]viewsmodel.RelatedViewBindings{}
				}
				result[form.ID][view.ID] = captured
			}
		}
	}
	return json.Marshal(result)
}

func localRelatedChoices(projectID string, view ProjectDetailRelatedView, relations map[string]Relation, fields map[string]ProjectField) viewsmodel.RelatedViewBindings {
	types := map[string]string{}
	for _, source := range view.Sources {
		if source.CrossSpaceFieldID != "" {
			continue
		}
		target := source.TypeID
		if target == "" {
			_, target = configengine.RelatedViewEndpoint(source, relations[source.RelationID])
		}
		types[source.ID] = target
	}
	choices := viewsmodel.RelatedViewBindings{}
	for _, column := range view.Columns {
		if column.FieldKind != "select" && column.FieldKind != "multi_select" {
			continue
		}
		for _, mapping := range column.Mappings {
			typeID := types[mapping.SourceID]
			if typeID == "" {
				continue
			}
			if choices[mapping.SourceID] == nil {
				choices[mapping.SourceID] = map[string]viewsmodel.RelatedViewBinding{}
			}
			// Local choices use a stable project/type/field identity. Revision
			// is reserved for the explicit cross-space binding epoch.
			choice := viewsmodel.RelatedViewBinding{ProjectID: projectID, TypeID: typeID, FieldID: mapping.FieldID, Options: map[string][]string{}}
			for _, option := range fields[mapping.FieldID].Options {
				choice.Options[option.Label] = append(choice.Options[option.Label], option.ID)
			}
			choices[mapping.SourceID][column.ID] = choice
		}
	}
	return choices
}
