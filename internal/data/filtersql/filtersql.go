// Package filtersql holds the PostgreSQL comparison for one leaf of a compiled
// record filter. Every query that accepts a RecordQueryFilter uses it, so an
// operator has one meaning in tables, views, panoramas, metrics and link pickers.
// none_of and not_contains also match missing values.
//
// Relation n has the columns field_id, field_kind, json_kind, operator, val and
// val_text of configengine.CompiledRecordFilterNode. The caller checks that the
// field is readable. A comparison can be NULL, so the caller must coalesce it.
package filtersql

const (
	// The subquery reads the compared value once for all operators.
	compare = `(SELECT CASE n.operator
	WHEN 'is_empty' THEN
		stored.val IS NULL
		OR stored.val = 'null'::jsonb
		OR (n.field_kind IN ('text','rich_text') AND stored.val = '""'::jsonb)
		OR (n.json_kind = 'array' AND stored.val = '[]'::jsonb)
	WHEN 'is_set' THEN
		jsonb_typeof(stored.val) = n.json_kind
		AND (n.field_kind NOT IN ('text','rich_text') OR stored.val <> '""'::jsonb)
		AND (n.json_kind <> 'array' OR stored.val <> '[]'::jsonb)
	WHEN 'eq' THEN
		jsonb_typeof(stored.val) = n.json_kind
		AND CASE
			WHEN n.field_kind = 'select' AND jsonb_typeof(n.val) = 'array' THEN n.val ? (stored.val#>>'{}')
			ELSE stored.val = n.val
		END
	WHEN 'ne' THEN
		jsonb_typeof(stored.val) = n.json_kind
		AND (n.field_kind NOT IN ('text','rich_text') OR stored.val <> '""'::jsonb)
		AND (n.json_kind <> 'array' OR stored.val <> '[]'::jsonb)
		AND CASE
			WHEN n.field_kind = 'select' AND jsonb_typeof(n.val) = 'array' THEN NOT (n.val ? (stored.val#>>'{}'))
			ELSE stored.val <> n.val
		END
	WHEN 'contains' THEN
		CASE WHEN n.json_kind = 'array' THEN
			jsonb_typeof(stored.val) = n.json_kind AND (stored.val ? n.val_text)
		ELSE
			jsonb_typeof(stored.val) = n.json_kind AND strpos(lower(stored.val#>>'{}'), lower(n.val_text)) > 0
		END
	WHEN 'lt' THEN
		jsonb_typeof(stored.val) = n.json_kind AND CASE WHEN n.field_kind = 'date'
			THEN (stored.val#>>'{}') COLLATE "C" < (n.val_text COLLATE "C")
			ELSE stored.val < n.val END
	WHEN 'lte' THEN
		jsonb_typeof(stored.val) = n.json_kind AND CASE WHEN n.field_kind = 'date'
			THEN (stored.val#>>'{}') COLLATE "C" <= (n.val_text COLLATE "C")
			ELSE stored.val <= n.val END
	WHEN 'gt' THEN
		jsonb_typeof(stored.val) = n.json_kind AND CASE WHEN n.field_kind = 'date'
			THEN (stored.val#>>'{}') COLLATE "C" > (n.val_text COLLATE "C")
			ELSE stored.val > n.val END
	WHEN 'gte' THEN
		jsonb_typeof(stored.val) = n.json_kind AND CASE WHEN n.field_kind = 'date'
			THEN (stored.val#>>'{}') COLLATE "C" >= (n.val_text COLLATE "C")
			ELSE stored.val >= n.val END
	WHEN 'any_of' THEN
		CASE WHEN n.json_kind = 'array' THEN
			jsonb_typeof(stored.val) = 'array' AND EXISTS (SELECT 1 FROM jsonb_array_elements_text(n.val) AS item(id) WHERE stored.val ? item.id)
		ELSE
			jsonb_typeof(stored.val) = n.json_kind AND n.val ? (stored.val#>>'{}')
		END
	WHEN 'none_of' THEN
		NOT COALESCE(CASE WHEN n.json_kind = 'array' THEN
			jsonb_typeof(stored.val) = 'array' AND EXISTS (SELECT 1 FROM jsonb_array_elements_text(n.val) AS item(id) WHERE stored.val ? item.id)
		ELSE
			jsonb_typeof(stored.val) = n.json_kind AND n.val ? (stored.val#>>'{}')
		END, false)
	WHEN 'all_of' THEN
		jsonb_typeof(stored.val) = 'array' AND stored.val @> n.val
	WHEN 'not_contains' THEN
		NOT COALESCE(CASE WHEN n.json_kind = 'array' THEN
			jsonb_typeof(stored.val) = n.json_kind AND (stored.val ? n.val_text)
		ELSE
			jsonb_typeof(stored.val) = n.json_kind AND strpos(lower(stored.val#>>'{}'), lower(n.val_text)) > 0
		END, false)
	WHEN 'within' THEN
		jsonb_typeof(stored.val) = n.json_kind
		AND CASE WHEN n.field_kind = 'date_range' THEN stored.val->>'endDate' ELSE (stored.val#>>'{}') END COLLATE "C" >= (n.val->>'startDate') COLLATE "C"
		AND CASE WHEN n.field_kind = 'date_range' THEN stored.val->>'startDate' ELSE (stored.val#>>'{}') END COLLATE "C" <= (n.val->>'endDate') COLLATE "C"
	ELSE false END FROM (SELECT `
	stored = ` AS val OFFSET 0) stored)`
)

// MatchR compares node n with a custom field of record alias r.
const MatchR = compare + `r.attributes->n.field_id` + stored

// Queries of work items and views also compare built-in properties and one end
// of a date range. Relation n then has the columns part and zone, and part is
// empty for a whole custom field. Built-in properties are readable with the item.
const (
	propertyR = `CASE n.part
		WHEN 'start' THEN r.attributes->n.field_id->'startDate'
		WHEN 'end' THEN r.attributes->n.field_id->'endDate'
		ELSE CASE n.field_id
			WHEN 'record.title' THEN to_jsonb(r.title)
			WHEN 'record.number' THEN to_jsonb(r.record_number)
			WHEN 'record.type' THEN to_jsonb(r.type_id)
			WHEN 'record.status' THEN to_jsonb(r.status)
			WHEN 'record.state' THEN to_jsonb(CASE WHEN r.terminated_at IS NOT NULL THEN 'terminated' WHEN r.frozen_at IS NOT NULL THEN 'frozen' ELSE 'open' END)
			WHEN 'record.sprint' THEN (
				SELECT to_jsonb(sprint.id::text)
				FROM (
					SELECT l.source_id AS sprint_id
					FROM jsonb_array_elements_text(COALESCE((NULLIF(n.val_text, '')::jsonb)->'src', '[]'::jsonb)) AS rel(id)
					JOIN record_links l
						ON (l.tenant_id, l.project_id, l.target_id) = (r.tenant_id, r.project_id, r.id)
						AND l.relation_id COLLATE "C" = rel.id COLLATE "C"
					UNION ALL
					SELECT l.target_id AS sprint_id
					FROM jsonb_array_elements_text(COALESCE((NULLIF(n.val_text, '')::jsonb)->'tgt', '[]'::jsonb)) AS rel(id)
					JOIN record_links l
						ON (l.tenant_id, l.project_id, l.source_id) = (r.tenant_id, r.project_id, r.id)
						AND l.relation_id COLLATE "C" = rel.id COLLATE "C"
				) link
				JOIN records sprint ON (sprint.tenant_id, sprint.project_id, sprint.id) = (r.tenant_id, r.project_id, link.sprint_id)
				WHERE sprint.archived_at IS NULL AND sprint.deleted_at IS NULL
				LIMIT 1
			)
			WHEN 'record.assignee' THEN (SELECT COALESCE(jsonb_agg(assignee.member_id), '[]'::jsonb) FROM record_assignees assignee
				WHERE (assignee.tenant_id, assignee.project_id, assignee.record_id) = (r.tenant_id, r.project_id, r.id))
			WHEN 'record.created_at' THEN to_jsonb(to_char(r.created_at AT TIME ZONE n.zone, 'YYYY-MM-DD'))
			WHEN 'record.updated_at' THEN to_jsonb(to_char(r.updated_at AT TIME ZONE n.zone, 'YYYY-MM-DD'))
			WHEN 'record.start_date' THEN to_jsonb(to_char(r.planned_start_date, 'YYYY-MM-DD'))
			WHEN 'record.due_date' THEN to_jsonb(to_char(r.planned_due_date, 'YYYY-MM-DD'))
			WHEN 'record.estimate_minutes' THEN to_jsonb(r.estimate_minutes)
		END END`

	propertyNR = `CASE n.part
		WHEN 'start' THEN nr.attributes->n.field_id->'startDate'
		WHEN 'end' THEN nr.attributes->n.field_id->'endDate'
		ELSE CASE n.field_id
			WHEN 'record.title' THEN to_jsonb(nr.title)
			WHEN 'record.number' THEN to_jsonb(nr.record_number)
			WHEN 'record.type' THEN to_jsonb(nr.type_id)
			WHEN 'record.status' THEN to_jsonb(nr.status)
			WHEN 'record.state' THEN to_jsonb(CASE WHEN nr.terminated_at IS NOT NULL THEN 'terminated' WHEN nr.frozen_at IS NOT NULL THEN 'frozen' ELSE 'open' END)
			WHEN 'record.sprint' THEN (
				SELECT to_jsonb(sprint.id::text)
				FROM (
					SELECT l.source_id AS sprint_id
					FROM jsonb_array_elements_text(COALESCE((NULLIF(n.val_text, '')::jsonb)->'src', '[]'::jsonb)) AS rel(id)
					JOIN record_links l
						ON (l.tenant_id, l.project_id, l.target_id) = (nr.tenant_id, nr.project_id, nr.id)
						AND l.relation_id COLLATE "C" = rel.id COLLATE "C"
					UNION ALL
					SELECT l.target_id AS sprint_id
					FROM jsonb_array_elements_text(COALESCE((NULLIF(n.val_text, '')::jsonb)->'tgt', '[]'::jsonb)) AS rel(id)
					JOIN record_links l
						ON (l.tenant_id, l.project_id, l.source_id) = (nr.tenant_id, nr.project_id, nr.id)
						AND l.relation_id COLLATE "C" = rel.id COLLATE "C"
				) link
				JOIN records sprint ON (sprint.tenant_id, sprint.project_id, sprint.id) = (nr.tenant_id, nr.project_id, link.sprint_id)
				WHERE sprint.archived_at IS NULL AND sprint.deleted_at IS NULL
				LIMIT 1
			)
			WHEN 'record.assignee' THEN (SELECT COALESCE(jsonb_agg(assignee.member_id), '[]'::jsonb) FROM record_assignees assignee
				WHERE (assignee.tenant_id, assignee.project_id, assignee.record_id) = (nr.tenant_id, nr.project_id, nr.id))
			WHEN 'record.created_at' THEN to_jsonb(to_char(nr.created_at AT TIME ZONE n.zone, 'YYYY-MM-DD'))
			WHEN 'record.updated_at' THEN to_jsonb(to_char(nr.updated_at AT TIME ZONE n.zone, 'YYYY-MM-DD'))
			WHEN 'record.start_date' THEN to_jsonb(to_char(nr.planned_start_date, 'YYYY-MM-DD'))
			WHEN 'record.due_date' THEN to_jsonb(to_char(nr.planned_due_date, 'YYYY-MM-DD'))
			WHEN 'record.estimate_minutes' THEN to_jsonb(nr.estimate_minutes)
		END END`

	// MatchRecordR compares node n with record alias r.
	MatchRecordR = compare + `CASE WHEN n.part = '' THEN r.attributes->n.field_id ELSE ` + propertyR + ` END` + stored

	// MatchRecordNR is MatchRecordR for record alias nr.
	MatchRecordNR = compare + `CASE WHEN n.part = '' THEN nr.attributes->n.field_id ELSE ` + propertyNR + ` END` + stored

	// MatchComputed reads formula nodes from computed.values and other nodes from
	// record alias r.
	MatchComputed = compare + `CASE WHEN n.formula THEN computed.values->n.field_id WHEN n.part = '' THEN r.attributes->n.field_id ELSE ` + propertyR + ` END` + stored
)
