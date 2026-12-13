package workitem

import (
	"context"
	"encoding/json"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
)

// pinRelatedColumns resolves portable keys only against the peer configuration
// pinned by the field binding. A missing mapping stays empty. All subsequent
// projection and operation queries still require current row and field access.
func (view *configuredDetailLinkView) pinRelatedColumns(ctx context.Context, access recordAccess) error {
	slots := map[string]string{}
	var slotIDs, fieldKeys []string
	leaves := map[*crossspacemodel.CrossSpaceRelatedViewFilter]string{}
	var collect func(string, *crossspacemodel.CrossSpaceRelatedViewFilter)
	collect = func(slot string, filter *crossspacemodel.CrossSpaceRelatedViewFilter) {
		if filter == nil {
			return
		}
		for i := range filter.All {
			collect(slot, &filter.All[i])
		}
		for i := range filter.Any {
			collect(slot, &filter.Any[i])
		}
		if filter.FieldKey != "" {
			slotIDs = append(slotIDs, slot)
			fieldKeys = append(fieldKeys, filter.FieldKey)
			leaves[filter] = slot
		}
	}
	for _, source := range view.definition.Sources {
		slots[source.ID] = source.CrossSpaceFieldID
		collect(source.CrossSpaceFieldID, source.CrossSpaceFilter)
	}
	for _, column := range view.definition.Columns {
		for _, mapping := range column.Mappings {
			if mapping.FieldKey != "" {
				slotIDs = append(slotIDs, slots[mapping.SourceID])
				fieldKeys = append(fieldKeys, mapping.FieldKey)
			}
		}
	}
	if len(slotIDs) == 0 {
		return nil
	}
	rows, err := access.tx.QueryContext(ctx, `WITH peers AS (
		SELECT b.field_id AS slot, b.peer_config_revision AS revision,
			CASE WHEN r.source_project_id=$2 THEN r.target_project_id ELSE r.source_project_id END AS project_id,
			CASE WHEN r.source_project_id=$2 THEN r.target_type_id ELSE r.source_type_id END AS type_id
		FROM project_cross_space_field_bindings b
		JOIN cross_space_relations r ON (r.tenant_id,r.id)=(b.tenant_id,b.relation_id)
		WHERE (b.tenant_id,b.project_id,b.type_id)=($1,$2,$3) AND b.field_id=ANY($4::text[]) AND r.state='active'
	)
	SELECT p.slot, p.project_id, p.type_id, p.revision,
		f->>'key', f->>'id', f->>'kind', COALESCE(f->'options','[]'::jsonb),
		CASE WHEN $6 AND f->>'kind' IN ('select','multi_select') THEN (
			SELECT COALESCE(jsonb_agg(jsonb_build_object('id',opt.id,'label',opt.label) ORDER BY opt.id),'[]'::jsonb)
			FROM field_options opt WHERE (opt.tenant_id,opt.project_id,opt.type_id,opt.field_id)=($1,p.project_id,p.type_id,f->>'id')
		) ELSE '[]'::jsonb END
	FROM peers p
	JOIN project_config_revisions c ON (c.tenant_id,c.project_id,c.revision)=($1,p.project_id,p.revision)
	CROSS JOIN LATERAL jsonb_array_elements(c.snapshot->'types') t
	CROSS JOIN LATERAL jsonb_array_elements(t->'fields') f
	WHERE t->>'id'=p.type_id AND f->>'key'=ANY($5::text[])`,
		access.actor.TenantID(), access.projectID, view.anchorType.ID, slotIDs, fieldKeys, access.writing)
	if err != nil {
		return err
	}
	defer rows.Close()
	type pair struct {
		original, current viewsmodel.RelatedViewBinding
	}
	fields := map[[3]string]pair{}
	for rows.Next() {
		var slot, key, kind string
		var oldOptions, currentOptions []byte
		var binding viewsmodel.RelatedViewBinding
		if err := rows.Scan(&slot, &binding.ProjectID, &binding.TypeID, &binding.Revision, &key, &binding.FieldID, &kind, &oldOptions, &currentOptions); err != nil {
			return err
		}
		entry := pair{original: binding, current: binding}
		if entry.original.Options, err = relatedViewOptionIDs(oldOptions); err != nil {
			return err
		}
		if entry.current.Options, err = relatedViewOptionIDs(currentOptions); err != nil {
			return err
		}
		fields[[3]string{slot, key, kind}] = entry
	}
	if err := rows.Err(); err != nil {
		return err
	}
	// Source predicates also govern link candidates and attachment writes.
	// Keep every ID of a formerly ambiguous name and never reinterpret a new
	// option with the same label as a member of the original selection.
	for leaf, slot := range leaves {
		binding := fields[[3]string{slot, leaf.FieldKey, leaf.FieldKind}].original
		leaf.BoundFieldID = binding.FieldID
		if len(binding.Options) != 0 {
			leaf.BoundLabels = map[string]string{}
			for label, ids := range binding.Options {
				for _, id := range ids {
					leaf.BoundLabels[id] = label
				}
			}
		}
	}
	view.boundChoices = viewsmodel.RelatedViewBindings{}
	view.currentChoices = viewsmodel.RelatedViewBindings{}
	for _, column := range view.definition.Columns {
		for i := range column.Mappings {
			mapping := &column.Mappings[i]
			if mapping.FieldKey == "" {
				continue
			}
			source := mapping.SourceID
			entry, ok := fields[[3]string{slots[source], mapping.FieldKey, column.FieldKind}]
			mapping.FieldID, mapping.FieldKey = entry.original.FieldID, ""
			if !ok || (column.FieldKind != "select" && column.FieldKind != "multi_select") {
				continue
			}
			if view.boundChoices[source] == nil {
				view.boundChoices[source] = map[string]viewsmodel.RelatedViewBinding{}
				view.currentChoices[source] = map[string]viewsmodel.RelatedViewBinding{}
			}
			view.boundChoices[source][column.ID], view.currentChoices[source][column.ID] = entry.original, entry.current
		}
	}
	if defaults := view.definition.DefaultOperations; defaults != nil {
		defaults.Bindings = view.boundChoices.Capture(defaults.Filter, nil)
	}
	return nil
}

func relatedViewOptionIDs(raw []byte) (map[string][]string, error) {
	var options []configmodel.Option
	if err := json.Unmarshal(raw, &options); err != nil {
		return nil, err
	}
	ids := make(map[string][]string, len(options))
	for _, option := range options {
		ids[option.Label] = append(ids[option.Label], option.ID)
	}
	return ids, nil
}
