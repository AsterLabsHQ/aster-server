package definition

import (
	"context"
	"database/sql"
	"slices"

	"ones.local/backend/internal/contracts/viewscontract"
	"ones.local/backend/internal/kernel/authz"
	"ones.local/backend/internal/kernel/configengine"
)

// AuthorizeDetailMetricSnapshotTx locks project configuration authority for
// refreshing a chart published in a work-item detail form.
func AuthorizeDetailMetricSnapshotTx(ctx context.Context, tx *sql.Tx, subject authz.Subject, projectID string) error {
	_, _, err := manageProjectConfiguration(ctx, tx, Actor{Subject: subject}, projectID, true)
	return err
}

// ReadProjectViewCatalogTx loads the definition and current view catalog in
// the caller's transaction. Historical criteria match statuses used by items.
func ReadProjectViewCatalogTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string, views []viewscontract.SavedView) (configengine.ViewCatalog, error) {
	var kinds map[string]Type
	if slices.ContainsFunc(views, func(view viewscontract.SavedView) bool { return view.TypeID != "" }) {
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
	var definition *ProjectDefinition
	if revision > 0 {
		loaded, err := loadProjectDefinition(ctx, tx, tenantID, projectID, revision)
		if err != nil {
			return configengine.ViewCatalog{}, err
		}
		definition = &loaded
	}
	return readViewCatalogAtRelease(ctx, tx, tenantID, projectID, views, kinds, definition, true)
}
