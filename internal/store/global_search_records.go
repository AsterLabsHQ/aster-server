package store

func (q *globalSearchSQL) workItemRows() string {
	const updatedAt = "COALESCE(r.updated_at,r.created_at)"
	filters := q.dateFilter("r.created_at", updatedAt)
	if len(q.input.TypeIDs) > 0 {
		filters += " AND r.type_id=ANY(" + q.bind(q.input.TypeIDs) + "::text[])"
	}
	if len(q.input.CreatorIDs) > 0 {
		filters += " AND r.created_by_member_id=ANY(" + q.bind(q.input.CreatorIDs) + "::text[])"
	}
	if len(q.input.ParticipantIDs) > 0 {
		filters += ` AND EXISTS (
			SELECT 1 FROM unnest(` + q.bind(q.input.ParticipantIDs) + `::text[]) AS participant(member_id)
			WHERE project_record_is_participant(r.tenant_id,r.project_id,r.id,r.created_by_member_id,participant.member_id)
		)`
	}
	if !q.input.IncludeArchived || q.application {
		filters += " AND r.archived_at IS NULL"
	}
	if !q.input.IncludeCompleted {
		filters += " AND matching_status.category IS DISTINCT FROM 'done'"
	}

	fragmentReadable := `hit.fragment_kind='title' OR (hit.fragment_kind='description' AND EXISTS (
		SELECT 1 FROM field_defs field
		WHERE (field.tenant_id,field.project_id,field.type_id,field.id)=(r.tenant_id,r.project_id,r.type_id,hit.fragment_id)
			AND field.kind IN ` + recordSearchTextFieldKinds + ` AND jsonb_typeof(r.attributes->field.id)='string'
			AND ` + recordFieldReadableSQL("r", "field", q.member, "scope.admin") + `
	))`
	// The work item comment endpoint permits members only.
	if !q.application {
		fragmentReadable += ` OR (hit.fragment_kind='comment' AND EXISTS (
			SELECT 1 FROM record_comments comment
			WHERE (comment.tenant_id,comment.project_id,comment.record_id)=(r.tenant_id,r.project_id,r.id)
				AND comment.id=CASE WHEN hit.fragment_kind='comment' AND pg_input_is_valid(hit.fragment_id,'uuid')
					THEN hit.fragment_id::uuid END
				AND comment.deleted_at IS NULL
		))`
	}

	// Match the work item's pinned status taxonomy. Current definitions can
	// reuse a status ID in a different category.
	return `SELECT hit.object_kind,hit.object_id,r.project_id,scope.space_id,''::text,''::text,
		r.title,r.type_id,r.status,COALESCE(matching_status.category,''),r.archived_at IS NOT NULL,
		r.created_at,` + updatedAt + `,hit.fragment_kind,hit.fragment_id,hit.score,hit.direct,r.project_id
	FROM matched_search_fragments hit
	JOIN search_projects scope ON (scope.tenant_id,scope.id)=(hit.tenant_id,hit.project_id)
	JOIN records r ON (r.tenant_id,r.project_id)=(hit.tenant_id,hit.project_id)
		AND r.id=CASE WHEN hit.object_kind='work_item' AND pg_input_is_valid(hit.object_id,'uuid')
			THEN hit.object_id::uuid END
	JOIN project_record_flows flow ON (flow.tenant_id,flow.project_id,flow.config_revision,flow.type_id,flow.flow_key)
		=(r.tenant_id,r.project_id,r.flow_config_revision,r.type_id,r.flow_key)
	LEFT JOIN LATERAL (
		SELECT status.item->>'category' AS category
		FROM jsonb_array_elements(flow.snapshot->'statuses') AS status(item)
		WHERE status.item->>'id'=r.status
		LIMIT 1
	) matching_status ON true
	WHERE hit.object_kind='work_item' AND ` + recordVisibilitySQL("r", q.member, "scope.admin") +
		" AND (" + fragmentReadable + ")" + filters
}
