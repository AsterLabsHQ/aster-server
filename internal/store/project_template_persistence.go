package store

import (
	"context"
	"database/sql"
)

func filterProjectTemplateReleaseMemberVisibility(preview *ProjectTemplateRelease, ctx context.Context, tx *sql.Tx, actor Principal, spaceID string) error {
	scope := permissionGroupScope{spaceID: spaceID}
	groups, err := activePermissionGroupIDs(ctx, tx, actor, scope)
	if err != nil {
		return err
	}
	filterProjectTemplateReleaseGroupRestrictedTypes(preview, groups)
	preview.Configuration.Modules, err = filterModuleVisibility(ctx, tx, actor, scope, preview.Configuration.Modules)
	return err
}
