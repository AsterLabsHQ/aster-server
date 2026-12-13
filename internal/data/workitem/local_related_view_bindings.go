package workitem

import (
	"context"
	"encoding/json"
	"maps"

	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
)

// This runs after the authorized anchor's detail form and source have been
// selected. Only the configured defaults receive the private binding. Ad hoc
// requests and record overrides continue to use their own operations.
func (view *configuredDetailLinkView) pinLocalRelatedDefaults(ctx context.Context, access recordAccess) error {
	defaults := view.definition.DefaultOperations
	if defaults == nil || defaults.Filter == nil {
		return nil
	}
	for _, column := range view.definition.Columns {
		if column.FieldKind != "select" && column.FieldKind != "multi_select" {
			continue
		}
		for _, source := range view.definition.Sources {
			if source.CrossSpaceFieldID != "" {
				continue
			}
			var raw []byte
			err := access.tx.QueryRowContext(ctx, `SELECT COALESCE(related_view_bindings->$4::text->$5::text,'{}'::jsonb)
				FROM project_config_revisions WHERE (tenant_id,project_id,revision)=($1,$2,$3)`,
				access.actor.TenantID(), access.projectID, view.config.Revision, view.formID, view.definition.ID).Scan(&raw)
			if err != nil {
				return err
			}
			var local viewsmodel.RelatedViewBindings
			if err := json.Unmarshal(raw, &local); err != nil {
				return err
			}
			if defaults.Bindings == nil {
				defaults.Bindings = local
			} else {
				maps.Copy(defaults.Bindings, local)
			}
			return nil
		}
	}
	return nil
}
