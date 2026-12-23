// Package filtersql holds the PostgreSQL comparison for one leaf of a compiled
// record filter. Every query that accepts a RecordQueryFilter uses it, so an
// operator has one meaning in tables, views, panoramas, metrics and link pickers.
// none_of and not_contains also match missing values.
//
// Relation n has the columns field_id, field_kind, json_kind, operator, val and
// val_text of configengine.CompiledRecordFilterNode. The caller checks that the
// field is readable. A comparison can be NULL, so the caller must coalesce it.
package filtersql

// MatchR compares node n with the stored value of record alias r.
const MatchR = `CASE n.operator
	WHEN 'is_empty' THEN
		(r.attributes->n.field_id) IS NULL
		OR (r.attributes->n.field_id) = 'null'::jsonb
		OR (n.field_kind IN ('text','rich_text') AND (r.attributes->n.field_id) = '""'::jsonb)
		OR (n.json_kind = 'array' AND (r.attributes->n.field_id) = '[]'::jsonb)
	WHEN 'is_set' THEN
		jsonb_typeof(r.attributes->n.field_id) = n.json_kind
		AND (n.field_kind NOT IN ('text','rich_text') OR (r.attributes->n.field_id) <> '""'::jsonb)
		AND (n.json_kind <> 'array' OR (r.attributes->n.field_id) <> '[]'::jsonb)
	WHEN 'eq' THEN
		jsonb_typeof(r.attributes->n.field_id) = n.json_kind AND (r.attributes->n.field_id) = n.val
	WHEN 'ne' THEN
		jsonb_typeof(r.attributes->n.field_id) = n.json_kind
		AND (n.field_kind NOT IN ('text','rich_text') OR (r.attributes->n.field_id) <> '""'::jsonb)
		AND (n.json_kind <> 'array' OR (r.attributes->n.field_id) <> '[]'::jsonb)
		AND (r.attributes->n.field_id) <> n.val
	WHEN 'contains' THEN
		CASE WHEN n.json_kind = 'array' THEN
			jsonb_typeof(r.attributes->n.field_id) = n.json_kind AND ((r.attributes->n.field_id) ? n.val_text)
		ELSE
			jsonb_typeof(r.attributes->n.field_id) = n.json_kind AND strpos(lower(r.attributes->>n.field_id), lower(n.val_text)) > 0
		END
	WHEN 'lt' THEN
		jsonb_typeof(r.attributes->n.field_id) = n.json_kind AND CASE WHEN n.field_kind = 'date'
			THEN (r.attributes->>n.field_id) COLLATE "C" < (n.val_text COLLATE "C")
			ELSE (r.attributes->n.field_id) < n.val END
	WHEN 'lte' THEN
		jsonb_typeof(r.attributes->n.field_id) = n.json_kind AND CASE WHEN n.field_kind = 'date'
			THEN (r.attributes->>n.field_id) COLLATE "C" <= (n.val_text COLLATE "C")
			ELSE (r.attributes->n.field_id) <= n.val END
	WHEN 'gt' THEN
		jsonb_typeof(r.attributes->n.field_id) = n.json_kind AND CASE WHEN n.field_kind = 'date'
			THEN (r.attributes->>n.field_id) COLLATE "C" > (n.val_text COLLATE "C")
			ELSE (r.attributes->n.field_id) > n.val END
	WHEN 'gte' THEN
		jsonb_typeof(r.attributes->n.field_id) = n.json_kind AND CASE WHEN n.field_kind = 'date'
			THEN (r.attributes->>n.field_id) COLLATE "C" >= (n.val_text COLLATE "C")
			ELSE (r.attributes->n.field_id) >= n.val END
	WHEN 'any_of' THEN
		CASE WHEN n.json_kind = 'array' THEN
			jsonb_typeof((r.attributes->n.field_id)) = 'array' AND EXISTS (SELECT 1 FROM jsonb_array_elements_text(n.val) AS item(id) WHERE (r.attributes->n.field_id) ? item.id)
		ELSE
			jsonb_typeof((r.attributes->n.field_id)) = n.json_kind AND n.val ? (r.attributes->>n.field_id)
		END
	WHEN 'none_of' THEN
		NOT COALESCE(CASE WHEN n.json_kind = 'array' THEN
			jsonb_typeof((r.attributes->n.field_id)) = 'array' AND EXISTS (SELECT 1 FROM jsonb_array_elements_text(n.val) AS item(id) WHERE (r.attributes->n.field_id) ? item.id)
		ELSE
			jsonb_typeof((r.attributes->n.field_id)) = n.json_kind AND n.val ? (r.attributes->>n.field_id)
		END, false)
	WHEN 'all_of' THEN
		jsonb_typeof((r.attributes->n.field_id)) = 'array' AND (r.attributes->n.field_id) @> n.val
	WHEN 'not_contains' THEN
		NOT COALESCE(CASE WHEN n.json_kind = 'array' THEN
			jsonb_typeof((r.attributes->n.field_id)) = n.json_kind AND ((r.attributes->n.field_id) ? n.val_text)
		ELSE
			jsonb_typeof((r.attributes->n.field_id)) = n.json_kind AND strpos(lower(r.attributes->>n.field_id), lower(n.val_text)) > 0
		END, false)
	WHEN 'within' THEN
		jsonb_typeof((r.attributes->n.field_id)) = n.json_kind
		AND CASE WHEN n.field_kind = 'date_range' THEN (r.attributes->n.field_id)->>'endDate' ELSE (r.attributes->>n.field_id) END COLLATE "C" >= (n.val->>'startDate') COLLATE "C"
		AND CASE WHEN n.field_kind = 'date_range' THEN (r.attributes->n.field_id)->>'startDate' ELSE (r.attributes->>n.field_id) END COLLATE "C" <= (n.val->>'endDate') COLLATE "C"
	ELSE false END`

// MatchNR is MatchR for record alias nr.
const MatchNR = `CASE n.operator
	WHEN 'is_empty' THEN
		(nr.attributes->n.field_id) IS NULL
		OR (nr.attributes->n.field_id) = 'null'::jsonb
		OR (n.field_kind IN ('text','rich_text') AND (nr.attributes->n.field_id) = '""'::jsonb)
		OR (n.json_kind = 'array' AND (nr.attributes->n.field_id) = '[]'::jsonb)
	WHEN 'is_set' THEN
		jsonb_typeof(nr.attributes->n.field_id) = n.json_kind
		AND (n.field_kind NOT IN ('text','rich_text') OR (nr.attributes->n.field_id) <> '""'::jsonb)
		AND (n.json_kind <> 'array' OR (nr.attributes->n.field_id) <> '[]'::jsonb)
	WHEN 'eq' THEN
		jsonb_typeof(nr.attributes->n.field_id) = n.json_kind AND (nr.attributes->n.field_id) = n.val
	WHEN 'ne' THEN
		jsonb_typeof(nr.attributes->n.field_id) = n.json_kind
		AND (n.field_kind NOT IN ('text','rich_text') OR (nr.attributes->n.field_id) <> '""'::jsonb)
		AND (n.json_kind <> 'array' OR (nr.attributes->n.field_id) <> '[]'::jsonb)
		AND (nr.attributes->n.field_id) <> n.val
	WHEN 'contains' THEN
		CASE WHEN n.json_kind = 'array' THEN
			jsonb_typeof(nr.attributes->n.field_id) = n.json_kind AND ((nr.attributes->n.field_id) ? n.val_text)
		ELSE
			jsonb_typeof(nr.attributes->n.field_id) = n.json_kind AND strpos(lower(nr.attributes->>n.field_id), lower(n.val_text)) > 0
		END
	WHEN 'lt' THEN
		jsonb_typeof(nr.attributes->n.field_id) = n.json_kind AND CASE WHEN n.field_kind = 'date'
			THEN (nr.attributes->>n.field_id) COLLATE "C" < (n.val_text COLLATE "C")
			ELSE (nr.attributes->n.field_id) < n.val END
	WHEN 'lte' THEN
		jsonb_typeof(nr.attributes->n.field_id) = n.json_kind AND CASE WHEN n.field_kind = 'date'
			THEN (nr.attributes->>n.field_id) COLLATE "C" <= (n.val_text COLLATE "C")
			ELSE (nr.attributes->n.field_id) <= n.val END
	WHEN 'gt' THEN
		jsonb_typeof(nr.attributes->n.field_id) = n.json_kind AND CASE WHEN n.field_kind = 'date'
			THEN (nr.attributes->>n.field_id) COLLATE "C" > (n.val_text COLLATE "C")
			ELSE (nr.attributes->n.field_id) > n.val END
	WHEN 'gte' THEN
		jsonb_typeof(nr.attributes->n.field_id) = n.json_kind AND CASE WHEN n.field_kind = 'date'
			THEN (nr.attributes->>n.field_id) COLLATE "C" >= (n.val_text COLLATE "C")
			ELSE (nr.attributes->n.field_id) >= n.val END
	WHEN 'any_of' THEN
		CASE WHEN n.json_kind = 'array' THEN
			jsonb_typeof((nr.attributes->n.field_id)) = 'array' AND EXISTS (SELECT 1 FROM jsonb_array_elements_text(n.val) AS item(id) WHERE (nr.attributes->n.field_id) ? item.id)
		ELSE
			jsonb_typeof((nr.attributes->n.field_id)) = n.json_kind AND n.val ? (nr.attributes->>n.field_id)
		END
	WHEN 'none_of' THEN
		NOT COALESCE(CASE WHEN n.json_kind = 'array' THEN
			jsonb_typeof((nr.attributes->n.field_id)) = 'array' AND EXISTS (SELECT 1 FROM jsonb_array_elements_text(n.val) AS item(id) WHERE (nr.attributes->n.field_id) ? item.id)
		ELSE
			jsonb_typeof((nr.attributes->n.field_id)) = n.json_kind AND n.val ? (nr.attributes->>n.field_id)
		END, false)
	WHEN 'all_of' THEN
		jsonb_typeof((nr.attributes->n.field_id)) = 'array' AND (nr.attributes->n.field_id) @> n.val
	WHEN 'not_contains' THEN
		NOT COALESCE(CASE WHEN n.json_kind = 'array' THEN
			jsonb_typeof((nr.attributes->n.field_id)) = n.json_kind AND ((nr.attributes->n.field_id) ? n.val_text)
		ELSE
			jsonb_typeof((nr.attributes->n.field_id)) = n.json_kind AND strpos(lower(nr.attributes->>n.field_id), lower(n.val_text)) > 0
		END, false)
	WHEN 'within' THEN
		jsonb_typeof((nr.attributes->n.field_id)) = n.json_kind
		AND CASE WHEN n.field_kind = 'date_range' THEN (nr.attributes->n.field_id)->>'endDate' ELSE (nr.attributes->>n.field_id) END COLLATE "C" >= (n.val->>'startDate') COLLATE "C"
		AND CASE WHEN n.field_kind = 'date_range' THEN (nr.attributes->n.field_id)->>'startDate' ELSE (nr.attributes->>n.field_id) END COLLATE "C" <= (n.val->>'endDate') COLLATE "C"
	ELSE false END`

// MatchComputed reads formula nodes from computed.values and other nodes from
// record alias r.
const MatchComputed = `CASE n.operator
	WHEN 'is_empty' THEN
		(CASE WHEN n.formula THEN computed.values->n.field_id ELSE r.attributes->n.field_id END) IS NULL
		OR (CASE WHEN n.formula THEN computed.values->n.field_id ELSE r.attributes->n.field_id END) = 'null'::jsonb
		OR (n.field_kind IN ('text','rich_text') AND (CASE WHEN n.formula THEN computed.values->n.field_id ELSE r.attributes->n.field_id END) = '""'::jsonb)
		OR (n.json_kind = 'array' AND (CASE WHEN n.formula THEN computed.values->n.field_id ELSE r.attributes->n.field_id END) = '[]'::jsonb)
	WHEN 'is_set' THEN
		jsonb_typeof(CASE WHEN n.formula THEN computed.values->n.field_id ELSE r.attributes->n.field_id END) = n.json_kind
		AND (n.field_kind NOT IN ('text','rich_text') OR (CASE WHEN n.formula THEN computed.values->n.field_id ELSE r.attributes->n.field_id END) <> '""'::jsonb)
		AND (n.json_kind <> 'array' OR (CASE WHEN n.formula THEN computed.values->n.field_id ELSE r.attributes->n.field_id END) <> '[]'::jsonb)
	WHEN 'eq' THEN
		jsonb_typeof(CASE WHEN n.formula THEN computed.values->n.field_id ELSE r.attributes->n.field_id END) = n.json_kind
		AND (CASE WHEN n.formula THEN computed.values->n.field_id ELSE r.attributes->n.field_id END) = n.val
	WHEN 'ne' THEN
		jsonb_typeof(CASE WHEN n.formula THEN computed.values->n.field_id ELSE r.attributes->n.field_id END) = n.json_kind
		AND (n.field_kind NOT IN ('text','rich_text') OR (CASE WHEN n.formula THEN computed.values->n.field_id ELSE r.attributes->n.field_id END) <> '""'::jsonb)
		AND (n.json_kind <> 'array' OR (CASE WHEN n.formula THEN computed.values->n.field_id ELSE r.attributes->n.field_id END) <> '[]'::jsonb)
		AND (CASE WHEN n.formula THEN computed.values->n.field_id ELSE r.attributes->n.field_id END) <> n.val
	WHEN 'contains' THEN
		CASE WHEN n.json_kind = 'array' THEN
			jsonb_typeof(CASE WHEN n.formula THEN computed.values->n.field_id ELSE r.attributes->n.field_id END) = n.json_kind
			AND ((CASE WHEN n.formula THEN computed.values->n.field_id ELSE r.attributes->n.field_id END) ? n.val_text)
		ELSE
			jsonb_typeof(CASE WHEN n.formula THEN computed.values->n.field_id ELSE r.attributes->n.field_id END) = n.json_kind
			AND strpos(lower(CASE WHEN n.formula THEN computed.values->>n.field_id ELSE r.attributes->>n.field_id END), lower(n.val_text)) > 0
		END
	WHEN 'lt' THEN
		jsonb_typeof(CASE WHEN n.formula THEN computed.values->n.field_id ELSE r.attributes->n.field_id END) = n.json_kind
		AND CASE WHEN n.field_kind = 'date'
			THEN (CASE WHEN n.formula THEN computed.values->>n.field_id ELSE r.attributes->>n.field_id END) COLLATE "C" < (n.val_text COLLATE "C")
			ELSE (CASE WHEN n.formula THEN computed.values->n.field_id ELSE r.attributes->n.field_id END) < n.val END
	WHEN 'lte' THEN
		jsonb_typeof(CASE WHEN n.formula THEN computed.values->n.field_id ELSE r.attributes->n.field_id END) = n.json_kind
		AND CASE WHEN n.field_kind = 'date'
			THEN (CASE WHEN n.formula THEN computed.values->>n.field_id ELSE r.attributes->>n.field_id END) COLLATE "C" <= (n.val_text COLLATE "C")
			ELSE (CASE WHEN n.formula THEN computed.values->n.field_id ELSE r.attributes->n.field_id END) <= n.val END
	WHEN 'gt' THEN
		jsonb_typeof(CASE WHEN n.formula THEN computed.values->n.field_id ELSE r.attributes->n.field_id END) = n.json_kind
		AND CASE WHEN n.field_kind = 'date'
			THEN (CASE WHEN n.formula THEN computed.values->>n.field_id ELSE r.attributes->>n.field_id END) COLLATE "C" > (n.val_text COLLATE "C")
			ELSE (CASE WHEN n.formula THEN computed.values->n.field_id ELSE r.attributes->n.field_id END) > n.val END
	WHEN 'gte' THEN
		jsonb_typeof(CASE WHEN n.formula THEN computed.values->n.field_id ELSE r.attributes->n.field_id END) = n.json_kind
		AND CASE WHEN n.field_kind = 'date'
			THEN (CASE WHEN n.formula THEN computed.values->>n.field_id ELSE r.attributes->>n.field_id END) COLLATE "C" >= (n.val_text COLLATE "C")
			ELSE (CASE WHEN n.formula THEN computed.values->n.field_id ELSE r.attributes->n.field_id END) >= n.val END
	WHEN 'any_of' THEN
		CASE WHEN n.json_kind = 'array' THEN
			jsonb_typeof((CASE WHEN n.formula THEN computed.values->n.field_id ELSE r.attributes->n.field_id END)) = 'array' AND EXISTS (SELECT 1 FROM jsonb_array_elements_text(n.val) AS item(id) WHERE (CASE WHEN n.formula THEN computed.values->n.field_id ELSE r.attributes->n.field_id END) ? item.id)
		ELSE
			jsonb_typeof((CASE WHEN n.formula THEN computed.values->n.field_id ELSE r.attributes->n.field_id END)) = n.json_kind AND n.val ? (CASE WHEN n.formula THEN computed.values->>n.field_id ELSE r.attributes->>n.field_id END)
		END
	WHEN 'none_of' THEN
		NOT COALESCE(CASE WHEN n.json_kind = 'array' THEN
			jsonb_typeof((CASE WHEN n.formula THEN computed.values->n.field_id ELSE r.attributes->n.field_id END)) = 'array' AND EXISTS (SELECT 1 FROM jsonb_array_elements_text(n.val) AS item(id) WHERE (CASE WHEN n.formula THEN computed.values->n.field_id ELSE r.attributes->n.field_id END) ? item.id)
		ELSE
			jsonb_typeof((CASE WHEN n.formula THEN computed.values->n.field_id ELSE r.attributes->n.field_id END)) = n.json_kind AND n.val ? (CASE WHEN n.formula THEN computed.values->>n.field_id ELSE r.attributes->>n.field_id END)
		END, false)
	WHEN 'all_of' THEN
		jsonb_typeof((CASE WHEN n.formula THEN computed.values->n.field_id ELSE r.attributes->n.field_id END)) = 'array' AND (CASE WHEN n.formula THEN computed.values->n.field_id ELSE r.attributes->n.field_id END) @> n.val
	WHEN 'not_contains' THEN
		NOT COALESCE(CASE WHEN n.json_kind = 'array' THEN
			jsonb_typeof((CASE WHEN n.formula THEN computed.values->n.field_id ELSE r.attributes->n.field_id END)) = n.json_kind AND ((CASE WHEN n.formula THEN computed.values->n.field_id ELSE r.attributes->n.field_id END) ? n.val_text)
		ELSE
			jsonb_typeof((CASE WHEN n.formula THEN computed.values->n.field_id ELSE r.attributes->n.field_id END)) = n.json_kind AND strpos(lower(CASE WHEN n.formula THEN computed.values->>n.field_id ELSE r.attributes->>n.field_id END), lower(n.val_text)) > 0
		END, false)
	WHEN 'within' THEN
		jsonb_typeof((CASE WHEN n.formula THEN computed.values->n.field_id ELSE r.attributes->n.field_id END)) = n.json_kind
		AND CASE WHEN n.field_kind = 'date_range' THEN (CASE WHEN n.formula THEN computed.values->n.field_id ELSE r.attributes->n.field_id END)->>'endDate' ELSE (CASE WHEN n.formula THEN computed.values->>n.field_id ELSE r.attributes->>n.field_id END) END COLLATE "C" >= (n.val->>'startDate') COLLATE "C"
		AND CASE WHEN n.field_kind = 'date_range' THEN (CASE WHEN n.formula THEN computed.values->n.field_id ELSE r.attributes->n.field_id END)->>'startDate' ELSE (CASE WHEN n.formula THEN computed.values->>n.field_id ELSE r.attributes->>n.field_id END) END COLLATE "C" <= (n.val->>'endDate') COLLATE "C"
	ELSE false END`
