package definition

import (
	"context"
	"database/sql"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
)

// AuthorizeDetailMetricSnapshotTx locks project configuration authority for
// refreshing a chart published in a work-item detail form.
func AuthorizeDetailMetricSnapshotTx(ctx context.Context, tx *sql.Tx, subject authz.Subject, projectID string) error {
	_, _, err := manageProjectConfiguration(ctx, tx, definitionbiz.Actor{Subject: subject}, projectID, true)
	return err
}

// ReadProjectViewCatalogTx loads the definition and current view catalog in
// the caller's transaction. Historical criteria match statuses used by items.
func ReadProjectViewCatalogTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string, views []viewsmodel.SavedView) (configengine.ViewCatalog, error) {
	var kinds map[string]Type
	if slices.ContainsFunc(views, func(view viewsmodel.SavedView) bool { return view.TypeID != "" }) {
		types, err := loadProjectTypes(ctx, tx, tenantID, projectID)
		if err != nil {
			return configengine.ViewCatalog{}, err
		}
		kinds = indexBy(types, func(kind Type) string { return kind.ID })
	}
	var revision int64
	if err := tx.QueryRowContext(ctx, `SELECT current_config_revision FROM projects WHERE tenant_id=$1 AND id=$2`, tenantID, projectID).Scan(&revision); err != nil {
		return configengine.ViewCatalog{}, err
	}
	var definition *definitionbiz.ProjectDefinition
	if revision > 0 {
		loaded, err := loadProjectDefinition(ctx, tx, tenantID, projectID, revision)
		if err != nil {
			return configengine.ViewCatalog{}, err
		}
		definition = &loaded
	}
	return readViewCatalogAtRelease(ctx, tx, tenantID, projectID, views, kinds, definition, true)
}
