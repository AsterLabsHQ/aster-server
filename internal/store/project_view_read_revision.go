package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"ones.local/backend/internal/authzsql"
)

// ProjectViewReadRevision describes a caller's current readable saved view.
type ProjectViewReadRevision string

func ValidProjectViewReadRevision(revision ProjectViewReadRevision) bool {
	return ValidProjectViewSettingsRevision(ProjectViewSettingsRevision(revision))
}

// Derive the read revision without replacing the actual query criteria with
// their display projection. The query still validates every saved predicate.
func projectViewReadRevision(ctx context.Context, access recordAccess, view SavedView) (ProjectViewReadRevision, error) {
	if view.ID == "" {
		return "", nil
	}
	role := "viewer"
	if access.admin {
		role = "admin"
	}
	visible := view
	if err := projectViewMetadata(ctx, access, role, &visible); err != nil {
		return "", err
	}
	var members json.RawMessage
	if view.Scope == viewScopeFixed {
		var err error
		members, err = projectViewVisibleFixedMembers(ctx, access, view, authzsql.Active, false)
		if err != nil {
			return "", err
		}
	}
	raw, err := json.Marshal(struct {
		Settings ProjectViewSettingsRevision
		Members  json.RawMessage
	}{visible.SettingsRevision, members})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(append([]byte("project-view-read:v1\x00"), raw...))
	return ProjectViewReadRevision(hex.EncodeToString(sum[:])), nil
}

func projectViewVisibleFixedMembers(ctx context.Context, access recordAccess, view SavedView, lifecycle authzsql.Lifecycle,
	bindEdgeIdentity bool,
) (json.RawMessage, error) {
	var members json.RawMessage
	// Query cursors bind membership content. Removal also needs the identity
	// of each current edge so a re-added member does not inherit its old proof.
	err := access.tx.QueryRowContext(ctx, `SELECT COALESCE(jsonb_agg(
		CASE WHEN $7::boolean THEN jsonb_build_array(r.id,member.binding_stamp) ELSE to_jsonb(r.id) END
		ORDER BY r.id),'[]'::jsonb)
		FROM project_view_records member JOIN records r
			ON (r.tenant_id,r.project_id,r.id)=(member.tenant_id,member.project_id,member.record_id)
		WHERE (member.tenant_id,member.project_id,member.view_id)=($1,$2,$3)
			AND r.type_id=$4 AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(5), authzsql.Param(6), lifecycle),
		access.actor.TenantID, access.projectID, view.ID, view.TypeID, access.memberID(), access.admin, bindEdgeIdentity).Scan(&members)
	return members, err
}
