package store

import (
	"context"
	"database/sql"
	"slices"

	"ones.local/backend/internal/authz"

	"ones.local/backend/internal/authzsql"
)

type panoramaSourceCatalogEntry struct {
	source    PanoramaViewSource
	access    recordAccess
	kind      Type
	revision  int64
	project   Project
	spaceName string
}

// Load authorized current type definitions together in source order. A caller
// editing a definition still holds the existing ordered project/group locks.
func loadPanoramaSourceCatalog(ctx context.Context, tx *sql.Tx, actor Principal, sources []PanoramaViewSource,
	includeProject bool,
) ([]panoramaSourceCatalogEntry, error) {
	if actor.IsApplication() {
		return nil, applicationOperationForbidden()
	}
	return loadAuthorizedPanoramaSourceCatalog(ctx, tx, actor, "panorama_view.read", sources, includeProject)
}

func loadPanoramaSourceCatalogForPrincipal(ctx context.Context, tx *sql.Tx, actor Principal, sources []PanoramaViewSource,
	includeProject bool,
) ([]panoramaSourceCatalogEntry, error) {
	return loadAuthorizedPanoramaSourceCatalog(ctx, tx, actor, "metric_chart.read_sources", sources, includeProject)
}

func loadAuthorizedPanoramaSourceCatalog(ctx context.Context, tx *sql.Tx, actor Principal, permissionID string,
	sources []PanoramaViewSource, includeProject bool,
) ([]panoramaSourceCatalogEntry, error) {
	if len(sources) == 0 {
		return nil, nil
	}
	authorization, err := metricTenantLookup(tx, actor, permissionID)
	if err != nil {
		return nil, err
	}
	projectIDs, typeIDs := make([]string, 0, len(sources)), make([]string, 0, len(sources))
	for _, source := range sources {
		projectIDs, typeIDs = append(projectIDs, source.ProjectID), append(typeIDs, source.TypeID)
	}
	args := []any{authorization.TenantID(), authorization.Subject().MemberID(), projectIDs, typeIDs, includeProject}
	role, grant, visibility := "grant_row.role", `
		JOIN project_members grant_row ON (grant_row.tenant_id,grant_row.project_id,grant_row.member_id)=(p.tenant_id,p.id,$2)`,
		tenantMemberActiveSQL+` AND (grant_row.role='admin' OR cardinality(t.read_group_ids)=0 OR `+
			authzsql.ActivePermissionGroup(authzsql.Ref("t.tenant_id"), authzsql.Ref("t.project_id"), authzsql.Param(2), authzsql.GroupIDsColumn(authzsql.Table("t")))+`)`
	if authorization.Subject().Kind() == authz.Installation {
		installationScope := authorization.Permission().InstallationScope
		if err := appInstallationAccess(ctx, authorization.Transaction(), actor, installationScope, false); err != nil {
			return nil, err
		}
		if read := metricDigestChartReadFrom(ctx); read != nil {
			for _, projectID := range projectIDs {
				if err := read.requireProject(authorization.Transaction(), actor, projectID, installationScope, false); err != nil {
					return nil, err
				}
			}
		}
		role, grant, visibility = `'application'::text`, `
			JOIN application_project_grants grant_row ON (grant_row.tenant_id,grant_row.project_id,grant_row.installation_id)=
			(p.tenant_id,p.id,$6)`, `cardinality(t.read_group_ids)=0`
		args = append(args, authorization.Subject().InstallationID())
	}
	accessByProject := make(map[string]recordAccess)
	entries, err := queryRows(ctx, authorization.Transaction(), func(row scanner) (panoramaSourceCatalogEntry, error) {
		var entry panoramaSourceCatalogEntry
		var project projectRow
		var position int
		var role string
		kind, err := scanTypeWithPrefix(row, append(project.targets(), &position, &entry.revision, &role, &entry.spaceName)...)
		if err != nil {
			return entry, err
		}
		entry.source, entry.kind, entry.project = sources[position-1], kind, project.value()
		access, found := accessByProject[entry.project.ID]
		if !found {
			access = newRecordAccess(authorization.Transaction(), actor, entry.project.ID)
			access.admin, access.projectEditor = role == "admin", role == "editor"
			accessByProject[entry.project.ID] = access
		}
		entry.access = access
		return entry, nil
	}, `SELECT `+projectRowColumns+`, requested.position, p.current_config_revision, `+role+`,
		CASE WHEN $5::boolean AND EXISTS (
			SELECT 1 FROM space_effective_members member
			WHERE (member.tenant_id,member.space_id,member.member_id) = (p.tenant_id,p.space_id,$2)
		) THEN space.name ELSE '' END, `+projectTypeColumns+`
		FROM unnest($3::text[],$4::text[]) WITH ORDINALITY requested(project_id,type_id,position)
		JOIN active_projects p ON (p.tenant_id,p.id) = ($1,requested.project_id)`+grant+`
		JOIN spaces space ON (space.tenant_id,space.id) = (p.tenant_id,p.space_id)
		JOIN entity_types t ON (t.tenant_id,t.project_id,t.id) = (p.tenant_id,p.id,requested.type_id)
		WHERE p.current_config_revision IS NOT NULL AND `+visibility+`
		ORDER BY requested.position`, args...)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(entries, func(entry panoramaSourceCatalogEntry) bool {
		return !validPanoramaFilter(entry.source.Filter, entry.kind.Fields)
	}), nil
}
