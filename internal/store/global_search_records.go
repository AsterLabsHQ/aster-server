package store

import (
	"context"
	"database/sql"
	"slices"

	"ones.local/backend/internal/authzsql"
)

// The ID list is resolved from the same authorization CTE and transaction
// snapshot as the main query. Binding it to document selection lets PostgreSQL
// estimate the scoped match before it joins and filters individual work items.
func (q *globalSearchSQL) workItemProjectIDs(ctx context.Context, tx *sql.Tx, scopes string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, "/* search project ids */ WITH "+scopes+" SELECT id FROM search_projects", q.args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

type searchPlannerSettings struct {
	planCacheMode string
	jit           string
}

// Custom plans account for each query pattern and authorized project set.
// Work-item visibility has many predicates, so LLVM compilation can cost more
// than evaluating them. Capture the original settings for other categories.
func tuneWorkItemSearchPlanner(ctx context.Context, tx *sql.Tx) (searchPlannerSettings, error) {
	var previous searchPlannerSettings
	var customPlan, jitOff string
	err := tx.QueryRowContext(ctx, `WITH previous AS MATERIALIZED (
		SELECT current_setting('plan_cache_mode') AS plan_cache_mode, current_setting('jit') AS jit
	)
	SELECT previous.plan_cache_mode, previous.jit,
		set_config('plan_cache_mode','force_custom_plan',true), set_config('jit','off',true)
	FROM previous`).Scan(&previous.planCacheMode, &previous.jit, &customPlan, &jitOff)
	return previous, err
}

func (settings searchPlannerSettings) restore(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `SELECT set_config('plan_cache_mode',$1,true), set_config('jit',$2,true)`,
		settings.planCacheMode, settings.jit)
	return err
}

func (q *globalSearchSQL) workItemRows() string {
	// The remaining timestamp contribution is evaluated once per visible item.
	const headerTime = "GREATEST(r.created_at,r.record_header_changed_at)"
	filters := q.dateFilter("r.created_at", "")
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

	fragmentReadable := "hit.fragment_kind='title'"
	if !q.titleOnly && slices.Contains(q.input.MatchScopes, "description") {
		fragmentReadable += ` OR (hit.fragment_kind='description' AND EXISTS (
		SELECT 1 FROM field_defs field
		WHERE (field.tenant_id,field.project_id,field.type_id,field.id)=(r.tenant_id,r.project_id,r.type_id,hit.fragment_id)
			AND field.kind IN ` + recordSearchTextFieldKinds + ` AND jsonb_typeof(r.attributes->field.id)='string'
			AND ` + authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("field"), authzsql.Ref(q.member), authzsql.Ref("hit.admin")) + `
	))`
	}
	// The work item comment endpoint permits members only.
	if !q.application && !q.titleOnly && slices.Contains(q.input.MatchScopes, "comment") {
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
	// Resolve the small project scope before joining and filtering record rows.
	// Otherwise a dense match can be materialized and rescanned for each project.
	return `WITH scoped_work_item_hits AS MATERIALIZED (
		SELECT hit.*,scope.space_id,scope.admin
		FROM matched_search_fragments hit
		JOIN search_projects scope ON (scope.tenant_id,scope.id)=(hit.tenant_id,hit.project_id)
		WHERE hit.object_kind='work_item'
	)
	SELECT hit.object_kind,hit.object_id,r.project_id,hit.space_id,''::text,''::text,
		r.title,r.type_id,r.status,COALESCE(matching_status.category,''),r.archived_at IS NOT NULL,
		r.created_at,` + headerTime + `,hit.fragment_kind,hit.fragment_id,hit.score,hit.direct,r.project_id
	FROM scoped_work_item_hits hit
	JOIN records r ON (r.tenant_id,r.project_id,r.id)=(hit.tenant_id,hit.project_id,
		CASE WHEN pg_input_is_valid(hit.object_id,'uuid') THEN hit.object_id::uuid END)
		AND r.deleted_at IS NULL
	LEFT JOIN entity_types visible_type ON (visible_type.tenant_id,visible_type.project_id,visible_type.id)
		=(r.tenant_id,r.project_id,r.type_id)
	JOIN project_record_flows flow ON (flow.tenant_id,flow.project_id,flow.config_revision,flow.type_id,flow.flow_key)
		=(r.tenant_id,r.project_id,r.flow_config_revision,r.type_id,r.flow_key)
	LEFT JOIN LATERAL (
		SELECT status.item->>'category' AS category
		FROM jsonb_array_elements(flow.snapshot->'statuses') AS status(item)
		WHERE status.item->>'id'=r.status
		LIMIT 1
	) matching_status ON true
	WHERE (hit.admin OR (visible_type.id IS NOT NULL AND ` + authzsql.TypeVisible(authzsql.Table("r"), authzsql.Table("visible_type"), authzsql.Ref(q.member)) + `))` +
		" AND (" + fragmentReadable + ")" + filters
}

// Search and recent items both reuse the current read policy for the field
// coordinates of an already authorized work item. The query calls this after
// deduplicating fragment matches; recent items already have a unique key.
func (q *globalSearchSQL) workItemSearchTimestamp(item string) (expression, join string) {
	expression = "GREATEST(" + item + ".updated_at, visible_field_time.changed_at)"
	join = ` LEFT JOIN LATERAL (
		SELECT max(clock.changed_at) AS changed_at
		FROM (SELECT ` + q.tenant + `::text AS tenant_id, ` + item + `.project_id,
			CASE WHEN ` + item + `.object_kind='work_item' THEN ` + item + `.object_id::uuid END AS id) coordinate
		JOIN search_projects scope ON (scope.tenant_id,scope.id)=(coordinate.tenant_id,coordinate.project_id)
		JOIN record_field_clocks clock ON (clock.tenant_id,clock.project_id,clock.record_id)=
			(coordinate.tenant_id,coordinate.project_id,coordinate.id)
		JOIN field_defs field ON (field.tenant_id,field.project_id,field.type_id,field.id)=
			(clock.tenant_id,clock.project_id,` + item + `.type_id,clock.field_id)
		WHERE clock.changed_at> ` + item + `.updated_at
		AND ` + authzsql.FieldReadable(authzsql.Table("coordinate"), authzsql.Table("field"), authzsql.Ref(q.member), authzsql.Ref("scope.admin")) + `
	) visible_field_time ON true`
	return expression, join
}
