package store

import (
	"fmt"

	"ones.local/backend/internal/viewskit"
)

// PanoramaViewAccessRevision binds the editable ACL to its administrator and view.
type (
	PanoramaViewAccessRevision = viewskit.PanoramaViewAccessRevision
	PanoramaViewAccessInput    = viewskit.PanoramaViewAccessInput
)

func ValidPanoramaViewAccessRevision(revision PanoramaViewAccessRevision) bool {
	return viewskit.ValidPanoramaViewAccessRevision(revision)
}

func panoramaViewGrantJoinSQL(memberExpression string) string {
	return fmt.Sprintf(` LEFT JOIN LATERAL (
	SELECT candidate.role, candidate.is_direct
	FROM (
		SELECT grant_row.role, true AS is_direct FROM panorama_view_member_grants grant_row
		WHERE (grant_row.tenant_id,grant_row.view_id,grant_row.member_id) = (v.tenant_id,v.id,%[1]s)
		UNION ALL
		SELECT group_grant.role, false FROM panorama_view_group_grants group_grant
		JOIN tenant_permission_groups g ON (g.tenant_id,g.id) = (group_grant.tenant_id,group_grant.group_id)
		JOIN tenant_permission_group_effective_members roster
			ON (roster.tenant_id,roster.group_id,roster.member_id) = (g.tenant_id,g.id,%[1]s)
		WHERE (group_grant.tenant_id,group_grant.view_id) = (v.tenant_id,v.id)
		AND g.active AND permission_group_space_allows(g.tenant_id,g.space_id,NULL,v.space_id,%[1]s)
	) candidate ORDER BY (candidate.role = 'collaborator') DESC, candidate.is_direct DESC LIMIT 1
) view_grant ON v.visibility = 'shared'`, memberExpression)
}
