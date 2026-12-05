package store

import (
	"context"
	"database/sql"

	"ones.local/backend/internal/authzsql"
)

type RecordHierarchyParent struct {
	ID         string `json:"id"`
	Title      string `json:"title"`
	RelationID string `json:"relationId"`
}

type recordHierarchySummary struct {
	parent     *RecordHierarchyParent
	childCount int64
}

type recordHierarchyScope struct {
	projectID string
	recordID  string
	admin     bool
}

func (access recordAccess) hierarchyScope(recordID string) recordHierarchyScope {
	return recordHierarchyScope{projectID: access.projectID, recordID: recordID, admin: access.admin}
}

// The caller has already checked visibility of the requested records. A
// related work item still needs its own visibility check for this reader.
func loadRecordHierarchySummaries(ctx context.Context, tx *sql.Tx, actor Principal, scopes []recordHierarchyScope) ([]recordHierarchySummary, error) {
	if len(scopes) == 0 {
		return nil, nil
	}
	projects, ids, admins := make([]string, len(scopes)), make([]string, len(scopes)), make([]bool, len(scopes))
	for i, scope := range scopes {
		projects[i], ids[i], admins[i] = scope.projectID, scope.recordID, scope.admin
	}
	memberID := actor.MemberID
	if actor.IsApplication() {
		memberID = ""
	}
	return queryRows(ctx, tx, func(row scanner) (recordHierarchySummary, error) {
		var parent RecordHierarchyParent
		var summary recordHierarchySummary
		err := row.Scan(&parent.ID, &parent.Title, &parent.RelationID, &summary.childCount)
		if parent.ID != "" {
			summary.parent = &parent
		}
		return summary, err
	}, `SELECT COALESCE(parent.id::text, ''),
		COALESCE(parent.title, ''), COALESCE(parent.relation_id, ''), children.count
		FROM unnest($2::text[], $3::uuid[], $4::boolean[]) WITH ORDINALITY AS requested(project_id, id, admin, position)
		LEFT JOIN LATERAL (
			SELECT r.id, r.title, link.relation_id
			FROM LATERAL (
				SELECT inbound.tenant_id,inbound.project_id,inbound.target_id,inbound.source_id,inbound.relation_id
				FROM record_links inbound WHERE inbound.hierarchy
					AND (inbound.tenant_id,inbound.project_id,inbound.target_id)>=($1,requested.project_id,requested.id)
				ORDER BY inbound.tenant_id,inbound.project_id,inbound.target_id LIMIT 1
			) link
			JOIN `+recordTreeRecordSeek("link.tenant_id", "link.project_id", "link.source_id")+`
				ON (r.tenant_id, r.project_id, r.id) = (link.tenant_id, link.project_id, link.source_id)
			WHERE (link.tenant_id, link.project_id, link.target_id) = ($1, requested.project_id, requested.id)
				AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(5), authzsql.Ref("requested.admin"), authzsql.Active)+`
		) parent ON true
		CROSS JOIN LATERAL (
			SELECT count(*) FROM record_links link
			JOIN `+recordTreeRecordSeek("link.tenant_id", "link.project_id", "link.target_id")+`
				ON (r.tenant_id, r.project_id, r.id) = (link.tenant_id, link.project_id, link.target_id)
			WHERE (link.tenant_id, link.project_id, link.source_id) = ($1, requested.project_id, requested.id)
				AND link.hierarchy AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(5), authzsql.Ref("requested.admin"), authzsql.Active)+`
		) children
		ORDER BY requested.position`, actor.TenantID, projects, ids, admins, memberID)
}
