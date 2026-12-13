package definition

import (
	"context"
	"maps"
	"slices"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
)

func projectDefinitionImpact(ctx context.Context, scope configScope, previous, proposed definitionbiz.ProjectDefinition) (
	[]ProjectDefinitionPublishChange, []ProjectDefinitionPublishTypeImpact, error,
) {
	changes, affectedTypes, affectedTaskResources := configengine.DiffProjectDefinitions(previous, proposed)
	if len(affectedTaskResources) > 0 {
		var revision int64
		if err := scope.tx.QueryRowContext(ctx, `SELECT current_config_revision FROM projects WHERE (tenant_id, id) = ($1, $2)`,
			scope.args()...).Scan(&revision); err != nil {
			return nil, nil, err
		}
		templates, err := loadTaskTemplatesTx(ctx, scope.tx, scope.tenant, scope.project, revision)
		if err != nil {
			return nil, nil, err
		}
		for _, definition := range templates {
			if slices.ContainsFunc(definition.Items, func(item TaskTemplateItem) bool { return affectedTaskResources[item.ResourceID] }) {
				affectedTypes[definition.ParentTypeID] = true
			}
		}
	}
	if len(affectedTypes) == 0 {
		return changes, []ProjectDefinitionPublishTypeImpact{}, nil
	}

	// Counts describe active and archived work items of each affected type. They
	// do not identify work items whose values or pinned workflow will change.
	rows, err := scope.tx.QueryContext(ctx, `SELECT affected.type_id, count(r.id) FILTER (WHERE r.archived_at IS NULL),
		count(r.id) FILTER (WHERE r.archived_at IS NOT NULL)
		FROM unnest($3::text[]) AS affected(type_id)
		LEFT JOIN records r ON (r.tenant_id, r.project_id, r.type_id) = ($1, $2, affected.type_id) AND r.deleted_at IS NULL
		GROUP BY affected.type_id ORDER BY affected.type_id COLLATE "C"`, scope.args(slices.Sorted(maps.Keys(affectedTypes)))...)
	impacts, err := querySpaceRows(rows, err, func(row scanner) (ProjectDefinitionPublishTypeImpact, error) {
		var item ProjectDefinitionPublishTypeImpact
		err := row.Scan(&item.TypeID, &item.ActiveRecordCount, &item.ArchivedRecordCount)
		return item, err
	})
	if err != nil {
		return nil, nil, err
	}
	return changes, impacts, nil
}
