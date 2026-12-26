package definition

import (
	"context"
	"database/sql"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzread"
)

// AuthorizeDetailMetricSnapshotTx locks project configuration authority for
// refreshing a chart published in a work-item detail form.
func AuthorizeDetailMetricSnapshotTx(ctx context.Context, tx *sql.Tx, subject authz.Subject, projectID string) error {
	_, _, err := manageProjectConfiguration(ctx, tx, definitionbiz.Actor{Subject: subject}, projectID, true)
	return err
}

// ReadProjectViewCatalogTx loads the definition and current view catalog in
// the caller's transaction. Historical criteria match statuses used by items.
func ReadProjectViewCatalogTx(ctx context.Context, tx *sql.Tx, actor viewsmodel.Actor, projectID, role string, views []viewsmodel.SavedView) (configengine.ViewCatalog, error) {
	tenantID := actor.TenantID()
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
	reader := &viewHistoryReader{memberID: actor.MemberID(), admin: role == "admin"}
	if !reader.admin && definition != nil && slices.ContainsFunc(views, func(view viewsmodel.SavedView) bool {
		return view.TypeID == "" && view.Board.HasLimits()
	}) {
		groups, err := authzread.ActivePermissionGroupIDs(ctx, tx, actor.Subject, projectID, "")
		if err != nil {
			return configengine.ViewCatalog{}, err
		}
		reader.boardTypes = make(map[string]bool, len(definition.Types))
		for _, kind := range definition.Types {
			reader.boardTypes[kind.ID] = len(kind.ReadGroupIDs) == 0 || slices.ContainsFunc(kind.ReadGroupIDs, func(id string) bool { return slices.Contains(groups, id) })
		}
	}
	return readViewCatalogAtRelease(ctx, tx, tenantID, projectID, views, kinds, definition, reader)
}
