package metrics

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	metricsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/metrics"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/filtersql"
	querypanorama "github.com/AsterLabsHQ/aster-server/internal/data/query/panorama"
)

const (
	sqlDisableJIT = `SET LOCAL jit = off`

	// Native RecordQueryFilter evaluation against r.attributes (mirrored from panorama/views).
	sqlNativeFilterPrefix = `(WITH nodes AS (
		SELECT
			(el->>'idx')::int AS idx,
			(el->>'parent')::int AS parent,
			(el->>'depth')::int AS depth,
			el->>'op' AS op,
			el->>'fieldId' AS field_id,
			el->>'fieldKind' AS field_kind,
			el->>'jsonKind' AS json_kind,
			el->>'operator' AS operator,
			el->'value' AS val,
			COALESCE(el->>'valueText', '') AS val_text,
			COALESCE(el->>'part', '') AS part,
			COALESCE(el->>'zone', '') AS zone
		FROM jsonb_array_elements(`

	sqlNativeFilterLeafMid = `) AS el
	), leaf AS (
		SELECT n.idx, n.parent, n.depth, n.op,
			CASE n.op
			WHEN 'true' THEN true
			WHEN 'false' THEN false
			WHEN 'leaf' THEN COALESCE((
				(n.part = 'property' OR EXISTS (
					SELECT 1 FROM field_defs filter_field
					WHERE (filter_field.tenant_id, filter_field.project_id, filter_field.type_id, filter_field.id)
						= (r.tenant_id, r.project_id, r.type_id, n.field_id)
					  AND (`

	sqlNativeFilterLeafEnd = `)
				)) AND ` + filtersql.MatchRecordR + `
			), false)
			ELSE NULL::boolean END AS ok
		FROM nodes n
	)` + sqlRollupTreeSuffix

	sqlRollupTreeSuffix = `, d3 AS (
		SELECT l.idx, l.parent, l.depth, l.op,
			CASE l.op
			WHEN 'all' THEN COALESCE(bool_and(c.ok), true)
			WHEN 'any' THEN COALESCE(bool_or(c.ok), false)
			ELSE bool_and(l.ok) END AS ok
		FROM leaf l
		LEFT JOIN leaf c ON c.parent = l.idx
		WHERE l.depth = 3
		GROUP BY l.idx, l.parent, l.depth, l.op
	), d2 AS (
		SELECT l.idx, l.parent, l.depth, l.op,
			CASE l.op
			WHEN 'all' THEN COALESCE(bool_and(c.ok), true)
			WHEN 'any' THEN COALESCE(bool_or(c.ok), false)
			ELSE bool_and(l.ok) END AS ok
		FROM leaf l
		LEFT JOIN d3 c ON c.parent = l.idx
		WHERE l.depth = 2
		GROUP BY l.idx, l.parent, l.depth, l.op
	)
	SELECT COALESCE((
		SELECT CASE l.op
			WHEN 'all' THEN COALESCE(bool_and(c.ok), true)
			WHEN 'any' THEN COALESCE(bool_or(c.ok), false)
			ELSE bool_and(l.ok) END
		FROM leaf l
		LEFT JOIN d2 c ON c.parent = l.idx
		WHERE l.idx = 0
		GROUP BY l.idx, l.op
	), true))`

	// Mapped-column operation filter evaluation on records using (filterExpr, fieldsExpr, optsExpr).
	sqlRecordOpFilterPrefix = `(WITH op_nodes AS (
		SELECT
			(el->>'idx')::int AS idx,
			(el->>'parent')::int AS parent,
			(el->>'depth')::int AS depth,
			el->>'op' AS op,
			el->>'columnId' AS col_id,
			el->>'colKind' AS col_kind,
			el->>'sqlKind' AS sql_kind,
			el->>'operator' AS operator,
			COALESCE(el->>'valText', '') AS val_text
		FROM jsonb_array_elements(COALESCE(`

	sqlRecordOpFilterMid1 = `, '[]'::jsonb)) AS el
	), resolved AS (
		SELECT n.idx, n.parent, n.depth, n.op, n.col_kind, n.sql_kind, n.operator,
			CASE WHEN n.col_kind = 'select' THEN 'true' ELSE n.val_text END AS val_text,
			CASE WHEN fid IS NULL THEN NULL::text
			WHEN n.col_kind = 'select' THEN
				CASE WHEN jsonb_typeof(r.attributes->fid) = 'string'
					THEN ((COALESCE(`

	sqlRecordOpFilterMid2 = `, '{}'::jsonb)->n.col_id)->NULLIF(r.attributes->>fid, '') ? n.val_text)::text END
			WHEN n.sql_kind = 'text' THEN
				CASE WHEN jsonb_typeof(r.attributes->fid) = 'string'
					THEN NULLIF(r.attributes->>fid, '') END
			END COLLATE "C" AS v_text,
			CASE WHEN fid IS NOT NULL AND n.sql_kind = 'numeric' AND jsonb_typeof(r.attributes->fid) = 'number'
				THEN (r.attributes->>fid)::numeric END AS v_num,
			CASE WHEN fid IS NOT NULL AND n.sql_kind = 'boolean' AND jsonb_typeof(r.attributes->fid) = 'boolean'
				THEN (r.attributes->>fid)::boolean END AS v_bool
		FROM op_nodes n
		CROSS JOIN LATERAL (SELECT (COALESCE(`

	sqlRecordOpFilterEnd = `, '{}'::jsonb)->>n.col_id) AS fid) mapped_fid
	), leaf AS MATERIALIZED (
		SELECT n.idx, n.parent, n.depth, n.op,
			CASE n.op
			WHEN 'leaf' THEN COALESCE(
				CASE n.operator
				WHEN 'is_empty' THEN (n.v_text IS NULL AND n.v_num IS NULL AND n.v_bool IS NULL)
				WHEN 'is_set' THEN (n.v_text IS NOT NULL OR n.v_num IS NOT NULL OR n.v_bool IS NOT NULL)
				WHEN 'contains' THEN strpos(lower(n.v_text COLLATE "default"), lower(n.val_text)) > 0
				WHEN 'eq' THEN CASE n.sql_kind
					WHEN 'text' THEN n.v_text = (n.val_text COLLATE "C")
					WHEN 'numeric' THEN n.v_num = n.val_text::numeric
					ELSE n.v_bool = n.val_text::boolean END
				WHEN 'ne' THEN CASE n.sql_kind
					WHEN 'text' THEN n.v_text <> (n.val_text COLLATE "C")
					WHEN 'numeric' THEN n.v_num <> n.val_text::numeric
					ELSE n.v_bool <> n.val_text::boolean END
				WHEN 'lt' THEN CASE n.sql_kind
					WHEN 'text' THEN n.v_text < (n.val_text COLLATE "C")
					WHEN 'numeric' THEN n.v_num < n.val_text::numeric
					ELSE n.v_bool < n.val_text::boolean END
				WHEN 'lte' THEN CASE n.sql_kind
					WHEN 'text' THEN n.v_text <= (n.val_text COLLATE "C")
					WHEN 'numeric' THEN n.v_num <= n.val_text::numeric
					ELSE n.v_bool <= n.val_text::boolean END
				WHEN 'gt' THEN CASE n.sql_kind
					WHEN 'text' THEN n.v_text > (n.val_text COLLATE "C")
					WHEN 'numeric' THEN n.v_num > n.val_text::numeric
					ELSE n.v_bool > n.val_text::boolean END
				WHEN 'gte' THEN CASE n.sql_kind
					WHEN 'text' THEN n.v_text >= (n.val_text COLLATE "C")
					WHEN 'numeric' THEN n.v_num >= n.val_text::numeric
					ELSE n.v_bool >= n.val_text::boolean END
				ELSE false END,
			false)
			ELSE NULL::boolean END AS ok
		FROM resolved n
	)` + sqlRollupTreeSuffix

	// Object filter evaluation against jsonb_to_recordset row alias "r".
	sqlObjectOpFilterPrefix = `(WITH op_nodes AS (
		SELECT
			(el->>'idx')::int AS idx,
			(el->>'parent')::int AS parent,
			(el->>'depth')::int AS depth,
			el->>'op' AS op,
			el->>'columnId' AS col_id,
			el->>'sqlKind' AS sql_kind,
			el->>'operator' AS operator,
			COALESCE(el->>'valText', '') AS val_text
		FROM jsonb_array_elements(COALESCE(`

	sqlObjectOpFilterEnd = `, '[]'::jsonb)) AS el
	), resolved AS (
		SELECT n.idx, n.parent, n.depth, n.op, n.sql_kind, n.operator, n.val_text,
			CASE n.col_id
			WHEN 'name' THEN NULLIF(r.name, '')
			WHEN 'status' THEN NULLIF(r.status, '')
			WHEN 'memberId' THEN NULLIF(r.member_id, '')
			END COLLATE "C" AS v_text,
			CASE n.col_id
			WHEN 'estimatedMinutes' THEN r.estimate_minutes::numeric
			WHEN 'allocatedMinutes' THEN r.allocated_minutes::numeric
			WHEN 'actualMinutes' THEN r.actual_minutes::numeric
			WHEN 'entryCount' THEN r.entry_count::numeric
			END AS v_num
		FROM op_nodes n
	), leaf AS MATERIALIZED (
		SELECT n.idx, n.parent, n.depth, n.op,
			CASE n.op
			WHEN 'leaf' THEN COALESCE(
				CASE n.operator
				WHEN 'is_empty' THEN (n.v_text IS NULL AND n.v_num IS NULL)
				WHEN 'is_set' THEN (n.v_text IS NOT NULL OR n.v_num IS NOT NULL)
				WHEN 'contains' THEN strpos(lower(n.v_text COLLATE "default"), lower(n.val_text)) > 0
				WHEN 'eq' THEN CASE WHEN n.sql_kind = 'numeric' THEN n.v_num = n.val_text::numeric ELSE n.v_text = (n.val_text COLLATE "C") END
				WHEN 'ne' THEN CASE WHEN n.sql_kind = 'numeric' THEN n.v_num <> n.val_text::numeric ELSE n.v_text <> (n.val_text COLLATE "C") END
				WHEN 'lt' THEN CASE WHEN n.sql_kind = 'numeric' THEN n.v_num < n.val_text::numeric ELSE n.v_text < (n.val_text COLLATE "C") END
				WHEN 'lte' THEN CASE WHEN n.sql_kind = 'numeric' THEN n.v_num <= n.val_text::numeric ELSE n.v_text <= (n.val_text COLLATE "C") END
				WHEN 'gt' THEN CASE WHEN n.sql_kind = 'numeric' THEN n.v_num > n.val_text::numeric ELSE n.v_text > (n.val_text COLLATE "C") END
				WHEN 'gte' THEN CASE WHEN n.sql_kind = 'numeric' THEN n.v_num >= n.val_text::numeric ELSE n.v_text >= (n.val_text COLLATE "C") END
				ELSE false END,
			false)
			ELSE NULL::boolean END AS ok
		FROM resolved n
	)` + sqlRollupTreeSuffix
)

const (
	sqlBucketSelectCols = `SELECT
		CASE WHEN k0_long THEN NULL ELSE k0_raw END,
		CASE WHEN k1_long THEN NULL ELSE k1_raw END,
		CASE WHEN k2_long THEN NULL ELSE k2_raw END,
		CASE WHEN k3_long THEN NULL ELSE k3_raw END,
		(k0_long OR k1_long OR k2_long OR k3_long),
		row_count,
		c0, c1, c2, c3, c4, c5, c6, c7`

	sqlBucketGroupedFromPrefix = ` FROM (
		SELECT
			d0_text, d0_num, d0_bool,
			d1_text, d1_num, d1_bool,
			d2_text, d2_num, d2_bool,
			d3_text, d3_num, d3_bool,
			COALESCE(d0_text, trim_scale(d0_num)::text, d0_bool::text) AS k0_raw,
			COALESCE(d1_text, trim_scale(d1_num)::text, d1_bool::text) AS k1_raw,
			COALESCE(d2_text, trim_scale(d2_num)::text, d2_bool::text) AS k2_raw,
			COALESCE(d3_text, trim_scale(d3_num)::text, d3_bool::text) AS k3_raw,
			COALESCE(octet_length(COALESCE(d0_text, trim_scale(d0_num)::text, d0_bool::text)) > 4096, false) AS k0_long,
			COALESCE(octet_length(COALESCE(d1_text, trim_scale(d1_num)::text, d1_bool::text)) > 4096, false) AS k1_long,
			COALESCE(octet_length(COALESCE(d2_text, trim_scale(d2_num)::text, d2_bool::text)) > 4096, false) AS k2_long,
			COALESCE(octet_length(COALESCE(d3_text, trim_scale(d3_num)::text, d3_bool::text)) > 4096, false) AS k3_long,
			count(*) AS row_count,`

	sqlBucketGroupedTail = ` FROM candidates
		GROUP BY
			d0_text, d0_num, d0_bool,
			d1_text, d1_num, d1_bool,
			d2_text, d2_num, d2_bool,
			d3_text, d3_num, d3_bool
		ORDER BY
			d0_text ASC NULLS LAST, d0_num ASC NULLS LAST, d0_bool ASC NULLS LAST,
			d1_text ASC NULLS LAST, d1_num ASC NULLS LAST, d1_bool ASC NULLS LAST,
			d2_text ASC NULLS LAST, d2_num ASC NULLS LAST, d2_bool ASC NULLS LAST,
			d3_text ASC NULLS LAST, d3_num ASC NULLS LAST, d3_bool ASC NULLS LAST
		LIMIT 201
	) grouped`

	// Dimension slot projection from src.d_i_* against record alias r.
	sqlRecordDimProjection = `
		CASE WHEN src.d0_mode = 'project' THEN r.project_id
		     WHEN src.d0_mode = 'select' THEN CASE WHEN jsonb_typeof(r.attributes->src.d0_fid) = 'string' THEN (src.d0_opts->>NULLIF(r.attributes->>src.d0_fid, '')) END
		     WHEN src.d0_mode = 'text' THEN CASE WHEN jsonb_typeof(r.attributes->src.d0_fid) = 'string' THEN NULLIF(r.attributes->>src.d0_fid, '') END
		     WHEN src.d0_mode = 'date_field' THEN CASE WHEN jsonb_typeof(r.attributes->src.d0_fid) = 'string'
		          AND (r.attributes->>src.d0_fid) COLLATE "C" ~ '^[0-9]{4}-[0-9]{2}-[0-9]{2}$'
		          AND pg_catalog.pg_input_is_valid(r.attributes->>src.d0_fid, 'date')
		          THEN to_char(date_trunc(src.d0_gran, (r.attributes->>src.d0_fid)::date::timestamp)::date, 'YYYY-MM-DD') END
		     WHEN src.d0_mode = 'prop_created_at' THEN to_char(date_trunc(src.d0_gran, r.created_at AT TIME ZONE src.time_zone)::date, 'YYYY-MM-DD')
		     WHEN src.d0_mode = 'prop_updated_at' THEN CASE WHEN r.updated_at IS NOT NULL THEN to_char(date_trunc(src.d0_gran, r.updated_at AT TIME ZONE src.time_zone)::date, 'YYYY-MM-DD') END
		     WHEN src.d0_mode = 'prop_start_date' THEN CASE WHEN r.planned_start_date IS NOT NULL THEN to_char(date_trunc(src.d0_gran, r.planned_start_date::timestamp)::date, 'YYYY-MM-DD') END
		     WHEN src.d0_mode = 'prop_due_date' THEN CASE WHEN r.planned_due_date IS NOT NULL THEN to_char(date_trunc(src.d0_gran, r.planned_due_date::timestamp)::date, 'YYYY-MM-DD') END
		END COLLATE "C" AS d0_text,
		CASE WHEN src.d0_mode = 'numeric' AND jsonb_typeof(r.attributes->src.d0_fid) = 'number' THEN (r.attributes->>src.d0_fid)::numeric END AS d0_num,
		CASE WHEN src.d0_mode = 'boolean' AND jsonb_typeof(r.attributes->src.d0_fid) = 'boolean' THEN (r.attributes->>src.d0_fid)::boolean END AS d0_bool,
		CASE WHEN src.d1_mode = 'project' THEN r.project_id
		     WHEN src.d1_mode = 'select' THEN CASE WHEN jsonb_typeof(r.attributes->src.d1_fid) = 'string' THEN (src.d1_opts->>NULLIF(r.attributes->>src.d1_fid, '')) END
		     WHEN src.d1_mode = 'text' THEN CASE WHEN jsonb_typeof(r.attributes->src.d1_fid) = 'string' THEN NULLIF(r.attributes->>src.d1_fid, '') END
		     WHEN src.d1_mode = 'date_field' THEN CASE WHEN jsonb_typeof(r.attributes->src.d1_fid) = 'string'
		          AND (r.attributes->>src.d1_fid) COLLATE "C" ~ '^[0-9]{4}-[0-9]{2}-[0-9]{2}$'
		          AND pg_catalog.pg_input_is_valid(r.attributes->>src.d1_fid, 'date')
		          THEN to_char(date_trunc(src.d1_gran, (r.attributes->>src.d1_fid)::date::timestamp)::date, 'YYYY-MM-DD') END
		     WHEN src.d1_mode = 'prop_created_at' THEN to_char(date_trunc(src.d1_gran, r.created_at AT TIME ZONE src.time_zone)::date, 'YYYY-MM-DD')
		     WHEN src.d1_mode = 'prop_updated_at' THEN CASE WHEN r.updated_at IS NOT NULL THEN to_char(date_trunc(src.d1_gran, r.updated_at AT TIME ZONE src.time_zone)::date, 'YYYY-MM-DD') END
		     WHEN src.d1_mode = 'prop_start_date' THEN CASE WHEN r.planned_start_date IS NOT NULL THEN to_char(date_trunc(src.d1_gran, r.planned_start_date::timestamp)::date, 'YYYY-MM-DD') END
		     WHEN src.d1_mode = 'prop_due_date' THEN CASE WHEN r.planned_due_date IS NOT NULL THEN to_char(date_trunc(src.d1_gran, r.planned_due_date::timestamp)::date, 'YYYY-MM-DD') END
		END COLLATE "C" AS d1_text,
		CASE WHEN src.d1_mode = 'numeric' AND jsonb_typeof(r.attributes->src.d1_fid) = 'number' THEN (r.attributes->>src.d1_fid)::numeric END AS d1_num,
		CASE WHEN src.d1_mode = 'boolean' AND jsonb_typeof(r.attributes->src.d1_fid) = 'boolean' THEN (r.attributes->>src.d1_fid)::boolean END AS d1_bool,
		CASE WHEN src.d2_mode = 'project' THEN r.project_id
		     WHEN src.d2_mode = 'select' THEN CASE WHEN jsonb_typeof(r.attributes->src.d2_fid) = 'string' THEN (src.d2_opts->>NULLIF(r.attributes->>src.d2_fid, '')) END
		     WHEN src.d2_mode = 'text' THEN CASE WHEN jsonb_typeof(r.attributes->src.d2_fid) = 'string' THEN NULLIF(r.attributes->>src.d2_fid, '') END
		     WHEN src.d2_mode = 'date_field' THEN CASE WHEN jsonb_typeof(r.attributes->src.d2_fid) = 'string'
		          AND (r.attributes->>src.d2_fid) COLLATE "C" ~ '^[0-9]{4}-[0-9]{2}-[0-9]{2}$'
		          AND pg_catalog.pg_input_is_valid(r.attributes->>src.d2_fid, 'date')
		          THEN to_char(date_trunc(src.d2_gran, (r.attributes->>src.d2_fid)::date::timestamp)::date, 'YYYY-MM-DD') END
		     WHEN src.d2_mode = 'prop_created_at' THEN to_char(date_trunc(src.d2_gran, r.created_at AT TIME ZONE src.time_zone)::date, 'YYYY-MM-DD')
		     WHEN src.d2_mode = 'prop_updated_at' THEN CASE WHEN r.updated_at IS NOT NULL THEN to_char(date_trunc(src.d2_gran, r.updated_at AT TIME ZONE src.time_zone)::date, 'YYYY-MM-DD') END
		     WHEN src.d2_mode = 'prop_start_date' THEN CASE WHEN r.planned_start_date IS NOT NULL THEN to_char(date_trunc(src.d2_gran, r.planned_start_date::timestamp)::date, 'YYYY-MM-DD') END
		     WHEN src.d2_mode = 'prop_due_date' THEN CASE WHEN r.planned_due_date IS NOT NULL THEN to_char(date_trunc(src.d2_gran, r.planned_due_date::timestamp)::date, 'YYYY-MM-DD') END
		END COLLATE "C" AS d2_text,
		CASE WHEN src.d2_mode = 'numeric' AND jsonb_typeof(r.attributes->src.d2_fid) = 'number' THEN (r.attributes->>src.d2_fid)::numeric END AS d2_num,
		CASE WHEN src.d2_mode = 'boolean' AND jsonb_typeof(r.attributes->src.d2_fid) = 'boolean' THEN (r.attributes->>src.d2_fid)::boolean END AS d2_bool,
		CASE WHEN src.d3_mode = 'project' THEN r.project_id
		     WHEN src.d3_mode = 'select' THEN CASE WHEN jsonb_typeof(r.attributes->src.d3_fid) = 'string' THEN (src.d3_opts->>NULLIF(r.attributes->>src.d3_fid, '')) END
		     WHEN src.d3_mode = 'text' THEN CASE WHEN jsonb_typeof(r.attributes->src.d3_fid) = 'string' THEN NULLIF(r.attributes->>src.d3_fid, '') END
		     WHEN src.d3_mode = 'date_field' THEN CASE WHEN jsonb_typeof(r.attributes->src.d3_fid) = 'string'
		          AND (r.attributes->>src.d3_fid) COLLATE "C" ~ '^[0-9]{4}-[0-9]{2}-[0-9]{2}$'
		          AND pg_catalog.pg_input_is_valid(r.attributes->>src.d3_fid, 'date')
		          THEN to_char(date_trunc(src.d3_gran, (r.attributes->>src.d3_fid)::date::timestamp)::date, 'YYYY-MM-DD') END
		     WHEN src.d3_mode = 'prop_created_at' THEN to_char(date_trunc(src.d3_gran, r.created_at AT TIME ZONE src.time_zone)::date, 'YYYY-MM-DD')
		     WHEN src.d3_mode = 'prop_updated_at' THEN CASE WHEN r.updated_at IS NOT NULL THEN to_char(date_trunc(src.d3_gran, r.updated_at AT TIME ZONE src.time_zone)::date, 'YYYY-MM-DD') END
		     WHEN src.d3_mode = 'prop_start_date' THEN CASE WHEN r.planned_start_date IS NOT NULL THEN to_char(date_trunc(src.d3_gran, r.planned_start_date::timestamp)::date, 'YYYY-MM-DD') END
		     WHEN src.d3_mode = 'prop_due_date' THEN CASE WHEN r.planned_due_date IS NOT NULL THEN to_char(date_trunc(src.d3_gran, r.planned_due_date::timestamp)::date, 'YYYY-MM-DD') END
		END COLLATE "C" AS d3_text,
		CASE WHEN src.d3_mode = 'numeric' AND jsonb_typeof(r.attributes->src.d3_fid) = 'number' THEN (r.attributes->>src.d3_fid)::numeric END AS d3_num,
		CASE WHEN src.d3_mode = 'boolean' AND jsonb_typeof(r.attributes->src.d3_fid) = 'boolean' THEN (r.attributes->>src.d3_fid)::boolean END AS d3_bool`

	sqlRecordMeasureValues = `
		CASE WHEN src.m0_fid <> '' AND jsonb_typeof(r.attributes->src.m0_fid) = 'number' THEN (r.attributes->>src.m0_fid)::numeric END AS mv0,
		CASE WHEN src.m1_fid <> '' AND jsonb_typeof(r.attributes->src.m1_fid) = 'number' THEN (r.attributes->>src.m1_fid)::numeric END AS mv1,
		CASE WHEN src.m2_fid <> '' AND jsonb_typeof(r.attributes->src.m2_fid) = 'number' THEN (r.attributes->>src.m2_fid)::numeric END AS mv2,
		CASE WHEN src.m3_fid <> '' AND jsonb_typeof(r.attributes->src.m3_fid) = 'number' THEN (r.attributes->>src.m3_fid)::numeric END AS mv3,
		CASE WHEN src.m4_fid <> '' AND jsonb_typeof(r.attributes->src.m4_fid) = 'number' THEN (r.attributes->>src.m4_fid)::numeric END AS mv4,
		CASE WHEN src.m5_fid <> '' AND jsonb_typeof(r.attributes->src.m5_fid) = 'number' THEN (r.attributes->>src.m5_fid)::numeric END AS mv5,
		CASE WHEN src.m6_fid <> '' AND jsonb_typeof(r.attributes->src.m6_fid) = 'number' THEN (r.attributes->>src.m6_fid)::numeric END AS mv6,
		CASE WHEN src.m7_fid <> '' AND jsonb_typeof(r.attributes->src.m7_fid) = 'number' THEN (r.attributes->>src.m7_fid)::numeric END AS mv7`

	sqlObjectDimProjection = `
		CASE q.d0_mode WHEN 'project' THEN r.project_id WHEN 'name' THEN NULLIF(r.name, '') WHEN 'status' THEN NULLIF(r.status, '') WHEN 'memberId' THEN NULLIF(r.member_id, '') END COLLATE "C" AS d0_text,
		CASE q.d0_mode WHEN 'estimatedMinutes' THEN r.estimate_minutes::numeric WHEN 'allocatedMinutes' THEN r.allocated_minutes::numeric WHEN 'actualMinutes' THEN r.actual_minutes::numeric WHEN 'entryCount' THEN r.entry_count::numeric END AS d0_num,
		NULL::boolean AS d0_bool,
		NULL::date AS d0_date,
		CASE q.d1_mode WHEN 'project' THEN r.project_id WHEN 'name' THEN NULLIF(r.name, '') WHEN 'status' THEN NULLIF(r.status, '') WHEN 'memberId' THEN NULLIF(r.member_id, '') END COLLATE "C" AS d1_text,
		CASE q.d1_mode WHEN 'estimatedMinutes' THEN r.estimate_minutes::numeric WHEN 'allocatedMinutes' THEN r.allocated_minutes::numeric WHEN 'actualMinutes' THEN r.actual_minutes::numeric WHEN 'entryCount' THEN r.entry_count::numeric END AS d1_num,
		NULL::boolean AS d1_bool,
		NULL::date AS d1_date,
		CASE q.d2_mode WHEN 'project' THEN r.project_id WHEN 'name' THEN NULLIF(r.name, '') WHEN 'status' THEN NULLIF(r.status, '') WHEN 'memberId' THEN NULLIF(r.member_id, '') END COLLATE "C" AS d2_text,
		CASE q.d2_mode WHEN 'estimatedMinutes' THEN r.estimate_minutes::numeric WHEN 'allocatedMinutes' THEN r.allocated_minutes::numeric WHEN 'actualMinutes' THEN r.actual_minutes::numeric WHEN 'entryCount' THEN r.entry_count::numeric END AS d2_num,
		NULL::boolean AS d2_bool,
		NULL::date AS d2_date,
		CASE q.d3_mode WHEN 'project' THEN r.project_id WHEN 'name' THEN NULLIF(r.name, '') WHEN 'status' THEN NULLIF(r.status, '') WHEN 'memberId' THEN NULLIF(r.member_id, '') END COLLATE "C" AS d3_text,
		CASE q.d3_mode WHEN 'estimatedMinutes' THEN r.estimate_minutes::numeric WHEN 'allocatedMinutes' THEN r.allocated_minutes::numeric WHEN 'actualMinutes' THEN r.actual_minutes::numeric WHEN 'entryCount' THEN r.entry_count::numeric END AS d3_num,
		NULL::boolean AS d3_bool,
		NULL::date AS d3_date`

	sqlObjectMeasureValues = `
		CASE q.m0_col WHEN 'estimatedMinutes' THEN r.estimate_minutes::numeric WHEN 'allocatedMinutes' THEN r.allocated_minutes::numeric WHEN 'actualMinutes' THEN r.actual_minutes::numeric WHEN 'entryCount' THEN r.entry_count::numeric END AS mv0,
		CASE q.m1_col WHEN 'estimatedMinutes' THEN r.estimate_minutes::numeric WHEN 'allocatedMinutes' THEN r.allocated_minutes::numeric WHEN 'actualMinutes' THEN r.actual_minutes::numeric WHEN 'entryCount' THEN r.entry_count::numeric END AS mv1,
		CASE q.m2_col WHEN 'estimatedMinutes' THEN r.estimate_minutes::numeric WHEN 'allocatedMinutes' THEN r.allocated_minutes::numeric WHEN 'actualMinutes' THEN r.actual_minutes::numeric WHEN 'entryCount' THEN r.entry_count::numeric END AS mv2,
		CASE q.m3_col WHEN 'estimatedMinutes' THEN r.estimate_minutes::numeric WHEN 'allocatedMinutes' THEN r.allocated_minutes::numeric WHEN 'actualMinutes' THEN r.actual_minutes::numeric WHEN 'entryCount' THEN r.entry_count::numeric END AS mv3,
		CASE q.m4_col WHEN 'estimatedMinutes' THEN r.estimate_minutes::numeric WHEN 'allocatedMinutes' THEN r.allocated_minutes::numeric WHEN 'actualMinutes' THEN r.actual_minutes::numeric WHEN 'entryCount' THEN r.actual_minutes::numeric END AS mv4,
		CASE q.m5_col WHEN 'estimatedMinutes' THEN r.estimate_minutes::numeric WHEN 'allocatedMinutes' THEN r.allocated_minutes::numeric WHEN 'actualMinutes' THEN r.actual_minutes::numeric WHEN 'entryCount' THEN r.entry_count::numeric END AS mv5,
		CASE q.m6_col WHEN 'estimatedMinutes' THEN r.estimate_minutes::numeric WHEN 'allocatedMinutes' THEN r.allocated_minutes::numeric WHEN 'actualMinutes' THEN r.actual_minutes::numeric WHEN 'entryCount' THEN r.entry_count::numeric END AS mv6,
		CASE q.m7_col WHEN 'estimatedMinutes' THEN r.estimate_minutes::numeric WHEN 'allocatedMinutes' THEN r.allocated_minutes::numeric WHEN 'actualMinutes' THEN r.actual_minutes::numeric WHEN 'entryCount' THEN r.entry_count::numeric END AS mv7`
)

type metricRecordSourceJSON struct {
	SourceIndex int                              `json:"source_index"`
	ProjectID   string                           `json:"project_id"`
	TypeID      string                           `json:"type_id"`
	PublicOnly  bool                             `json:"public_only"`
	Unrest      bool                             `json:"unrestricted"`
	Admin       bool                             `json:"admin"`
	TimeZone    string                           `json:"time_zone,omitempty"`
	FixedPanoID string                           `json:"fixed_pano_id,omitempty"`
	SrcFilter   json.RawMessage                  `json:"src_filter,omitempty"`
	Parent      querypanorama.MetricParentFilter `json:"parent"`
	ColFields   map[string]string                `json:"col_fields,omitempty"`
	ColOpts     map[string]map[string][]string   `json:"col_opts,omitempty"`

	D0Mode string            `json:"d0_mode,omitempty"`
	D0FID  string            `json:"d0_fid,omitempty"`
	D0Gran string            `json:"d0_gran,omitempty"`
	D0Opts map[string]string `json:"d0_opts,omitempty"`
	D1Mode string            `json:"d1_mode,omitempty"`
	D1FID  string            `json:"d1_fid,omitempty"`
	D1Gran string            `json:"d1_gran,omitempty"`
	D1Opts map[string]string `json:"d1_opts,omitempty"`
	D2Mode string            `json:"d2_mode,omitempty"`
	D2FID  string            `json:"d2_fid,omitempty"`
	D2Gran string            `json:"d2_gran,omitempty"`
	D2Opts map[string]string `json:"d2_opts,omitempty"`
	D3Mode string            `json:"d3_mode,omitempty"`
	D3FID  string            `json:"d3_fid,omitempty"`
	D3Gran string            `json:"d3_gran,omitempty"`
	D3Opts map[string]string `json:"d3_opts,omitempty"`

	M0FID string `json:"m0_fid,omitempty"`
	M1FID string `json:"m1_fid,omitempty"`
	M2FID string `json:"m2_fid,omitempty"`
	M3FID string `json:"m3_fid,omitempty"`
	M4FID string `json:"m4_fid,omitempty"`
	M5FID string `json:"m5_fid,omitempty"`
	M6FID string `json:"m6_fid,omitempty"`
	M7FID string `json:"m7_fid,omitempty"`
}

type metricRecordQuerySpecJSON struct {
	Search           string          `json:"search,omitempty"`
	DetailKind       string          `json:"detail_kind,omitempty"`
	DetailAnchorID   string          `json:"detail_anchor_id,omitempty"`
	DetailRelationID string          `json:"detail_relation_id,omitempty"`
	DetailDirection  string          `json:"detail_direction,omitempty"`
	DetailNodeID     string          `json:"detail_node_id,omitempty"`
	MetricFilter     json.RawMessage `json:"metric_filter,omitempty"`
	MOps             []string        `json:"m_ops"`
	MF0              json.RawMessage `json:"mf0,omitempty"`
	MF1              json.RawMessage `json:"mf1,omitempty"`
	MF2              json.RawMessage `json:"mf2,omitempty"`
	MF3              json.RawMessage `json:"mf3,omitempty"`
	MF4              json.RawMessage `json:"mf4,omitempty"`
	MF5              json.RawMessage `json:"mf5,omitempty"`
	MF6              json.RawMessage `json:"mf6,omitempty"`
	MF7              json.RawMessage `json:"mf7,omitempty"`
}

type metricObjectQuerySpecJSON struct {
	D0Mode       string          `json:"d0_mode,omitempty"`
	D1Mode       string          `json:"d1_mode,omitempty"`
	D2Mode       string          `json:"d2_mode,omitempty"`
	D3Mode       string          `json:"d3_mode,omitempty"`
	M0Col        string          `json:"m0_col,omitempty"`
	M1Col        string          `json:"m1_col,omitempty"`
	M2Col        string          `json:"m2_col,omitempty"`
	M3Col        string          `json:"m3_col,omitempty"`
	M4Col        string          `json:"m4_col,omitempty"`
	M5Col        string          `json:"m5_col,omitempty"`
	M6Col        string          `json:"m6_col,omitempty"`
	M7Col        string          `json:"m7_col,omitempty"`
	MetricFilter json.RawMessage `json:"metric_filter,omitempty"`
	MOps         []string        `json:"m_ops"`
	MF0          json.RawMessage `json:"mf0,omitempty"`
	MF1          json.RawMessage `json:"mf1,omitempty"`
	MF2          json.RawMessage `json:"mf2,omitempty"`
	MF3          json.RawMessage `json:"mf3,omitempty"`
	MF4          json.RawMessage `json:"mf4,omitempty"`
	MF5          json.RawMessage `json:"mf5,omitempty"`
	MF6          json.RawMessage `json:"mf6,omitempty"`
	MF7          json.RawMessage `json:"mf7,omitempty"`
}

func dimSlotForSource(source querypanorama.MetricSource, dim metricsquery.PanoramaMetricDimension, kinds map[string]string) (mode, fid, gran string, opts map[string]string) {
	switch dim.Kind {
	case "project":
		return "project", "", "", nil
	case "property":
		gran = dim.Granularity
		if gran == "" {
			gran = "day"
		}
		return "prop_" + dim.Property, "", gran, nil
	}
	fieldID, fieldKind, selectOpts := source.ColumnFieldSpec(dim.ColumnID)
	if fieldID == "" {
		return "", "", "", nil
	}
	colKind := kinds[dim.ColumnID]
	switch colKind {
	case "number", "percentage":
		return "numeric", fieldID, "", nil
	case "boolean":
		return "boolean", fieldID, "", nil
	case "date":
		if dim.Granularity != "" {
			return "date_field", fieldID, dim.Granularity, nil
		}
		return "text", fieldID, "", nil
	case "select":
		if fieldKind == "select" {
			if len(selectOpts) == 0 {
				return "", "", "", nil
			}
			return "select", fieldID, "", selectOpts
		}
		return "text", fieldID, "", nil
	default:
		return "text", fieldID, "", nil
	}
}

func buildRecordSourceSpecs(plan metricPlan) ([]metricRecordSourceJSON, bool, error) {
	dims := metricDimensions(plan.input)
	simple := plan.input.Search == "" && plan.input.Filter == nil && plan.detailScope == nil &&
		!slices.ContainsFunc(plan.baseMeasures, func(m PanoramaMetricMeasure) bool { return m.Filter != nil })

	specs := make([]metricRecordSourceJSON, 0, len(plan.sources))
	for idx, src := range plan.sources {
		pf := src.ParentFilter
		if pf.BoardRejected || (pf.HasFormulaFilter && len(pf.FormulaRecordIDs) == 0) {
			simple = false
			continue
		}
		srcFilter, err := src.CompileSourceFilter()
		if err != nil {
			return nil, false, err
		}
		if srcFilter != nil || src.FixedViewID() != "" ||
			pf.FixedProjectViewID != "" || pf.ViewNativeFilter != nil || pf.HasFormulaFilter ||
			pf.StatusID != "" || pf.AssigneeID != "" || pf.ExtraSearch != "" ||
			pf.HasBusinessLine || pf.MappedOpFilter != nil ||
			pf.BoardCreatedFrom != nil || pf.BoardCreatedBefore != nil || len(pf.BoardAssigneeMemberID) != 0 {
			simple = false
		}
		colFields, colOpts := sourceColumnMaps(src, plan.columnIDs, plan.input.Bindings)
		item := metricRecordSourceJSON{
			SourceIndex: idx,
			ProjectID:   src.ProjectID(),
			TypeID:      src.TypeID(),
			Unrest:      src.Admin() || src.TypeUnrestricted(),
			PublicOnly:  plan.publicOnly,
			Admin:       src.Admin(),
			TimeZone:    plan.timeZone,
			FixedPanoID: src.FixedViewID(),
			SrcFilter:   srcFilter,
			Parent:      pf,
			ColFields:   colFields,
			ColOpts:     colOpts,
		}
		for dIdx, dim := range dims {
			m, fid, gran, opts := dimSlotForSource(src, dim, plan.kinds)
			switch dIdx {
			case 0:
				item.D0Mode, item.D0FID, item.D0Gran, item.D0Opts = m, fid, gran, opts
			case 1:
				item.D1Mode, item.D1FID, item.D1Gran, item.D1Opts = m, fid, gran, opts
			case 2:
				item.D2Mode, item.D2FID, item.D2Gran, item.D2Opts = m, fid, gran, opts
			case 3:
				item.D3Mode, item.D3FID, item.D3Gran, item.D3Opts = m, fid, gran, opts
			}
		}
		for mIdx, measure := range plan.baseMeasures {
			if measure.ColumnID == "" {
				continue
			}
			fid, _, _ := src.ColumnFieldSpec(measure.ColumnID)
			switch mIdx {
			case 0:
				item.M0FID = fid
			case 1:
				item.M1FID = fid
			case 2:
				item.M2FID = fid
			case 3:
				item.M3FID = fid
			case 4:
				item.M4FID = fid
			case 5:
				item.M5FID = fid
			case 6:
				item.M6FID = fid
			case 7:
				item.M7FID = fid
			}
		}
		specs = append(specs, item)
	}
	return specs, simple, nil
}

func buildMeasureOpsAndFilters(plan metricPlan) ([]string, [8]json.RawMessage, error) {
	ops := make([]string, 8)
	var filters [8]json.RawMessage
	for i, m := range plan.baseMeasures {
		ops[i] = m.Operation
		if m.Filter != nil {
			raw, err := querypanorama.CompileOperationFilter(*m.Filter, plan.kinds)
			if err != nil {
				return nil, filters, err
			}
			filters[i] = raw
		}
	}
	return ops, filters, nil
}

func queryPreparedMetrics[V metricsquery.MetricViewRevision](
	ctx context.Context,
	tx *sql.Tx,
	caller queryCaller,
	viewRevision V,
	plan metricPlan,
) (metricsquery.MetricResult[V], error) {
	result := metricsquery.MetricResult[V]{
		ViewRevision:       viewRevision,
		Buckets:            []metricsquery.PanoramaMetricBucket{},
		PermissionFiltered: plan.permissionFiltered,
	}
	dims := metricDimensions(plan.input)
	if plan.input.Object == "" && len(plan.sources) == 0 {
		if len(dims) == 0 {
			zero := "0"
			bucket := metricsquery.PanoramaMetricBucket{Values: make(map[string]*string, len(plan.input.Measures))}
			for _, measure := range plan.baseMeasures {
				bucket.Values[measure.ID] = &zero
			}
			if err := evaluatePanoramaMetricFormulas(bucket.Values, plan.formulas); err != nil {
				return metricsquery.MetricResult[V]{}, err
			}
			result.Buckets = append(result.Buckets, bucket)
		}
		return result, nil
	}

	if len(plan.sources) >= 8 {
		if _, err := tx.ExecContext(ctx, sqlDisableJIT); err != nil {
			return metricsquery.MetricResult[V]{}, err
		}
	}

	var rows *sql.Rows
	var err error
	if plan.input.Object != "" {
		var cal querypanorama.WorkCalendar
		if plan.input.DateRange != nil {
			cal, err = querypanorama.LoadWorkCalendarTx(ctx, tx, caller.tenantID(), caller.regionalHolidays)
			if err != nil {
				return metricsquery.MetricResult[V]{}, err
			}
		}
		_, usesActual := plan.kinds[panoramaMetricActualMinutes]
		objects, err := querypanorama.ExpandMetricObjectsTx(
			ctx, tx, caller.Subject, plan.sources, plan.input.Object, plan.input.Search,
			plan.input.IncludeDirectSubtasks, plan.teamMembers, cal, plan.input.DateRange,
			plan.input.ActualDateRange, usesActual && !plan.publicOnly,
		)
		if err != nil {
			return metricsquery.MetricResult[V]{}, err
		}
		if plan.publicCapture != nil {
			plan.publicCapture.objects = objects
		}
		rows, err = queryObjectBucketsRowsTx(ctx, tx, plan, objects, false)
		if err != nil {
			return metricsquery.MetricResult[V]{}, err
		}
	} else {
		specs, simple, err := buildRecordSourceSpecs(plan)
		if err != nil {
			return metricsquery.MetricResult[V]{}, err
		}
		if len(specs) == 0 {
			if len(dims) == 0 {
				zero := "0"
				bucket := metricsquery.PanoramaMetricBucket{Values: make(map[string]*string, len(plan.input.Measures))}
				for _, measure := range plan.baseMeasures {
					bucket.Values[measure.ID] = &zero
				}
				if err := evaluatePanoramaMetricFormulas(bucket.Values, plan.formulas); err != nil {
					return metricsquery.MetricResult[V]{}, err
				}
				result.Buckets = append(result.Buckets, bucket)
			}
			return result, nil
		}
		if simple {
			rows, err = querySimpleRecordBucketsRowsTx(ctx, tx, caller, plan, specs)
		} else {
			rows, err = queryGeneralRecordBucketsRowsTx(ctx, tx, caller, plan, specs, false)
		}
		if err != nil {
			return metricsquery.MetricResult[V]{}, err
		}
	}

	buckets, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (metricsquery.PanoramaMetricBucket, error) {
		return plan.scanBucketRow(row)
	})
	if err != nil {
		return metricsquery.MetricResult[V]{}, err
	}
	if len(buckets) > maxPanoramaMetricBuckets {
		return metricsquery.MetricResult[V]{}, errs.Invalid("panorama_metric_bucket_limit", "全景指标的分组超过 200 项，请缩小查询范围")
	}
	result.Buckets = buckets
	return result, nil
}

func (plan metricPlan) scanBucketRow(row platformdb.RowScanner) (metricsquery.PanoramaMetricBucket, error) {
	var k0, k1, k2, k3 *string
	var tooLong bool
	var rowCount int64
	var c0, c1, c2, c3, c4, c5, c6, c7 *string
	if err := row.Scan(&k0, &k1, &k2, &k3, &tooLong, &rowCount, &c0, &c1, &c2, &c3, &c4, &c5, &c6, &c7); err != nil {
		return metricsquery.PanoramaMetricBucket{}, err
	}
	if tooLong {
		return metricsquery.PanoramaMetricBucket{}, errs.Invalid("panorama_metric_key_limit", "全景指标的分组值超过 4096 字节，请缩小范围或更换分组列")
	}
	allKeys := [4]*string{k0, k1, k2, k3}
	dimCount := len(metricDimensions(plan.input))
	var bucket metricsquery.PanoramaMetricBucket
	bucket.RowCount = rowCount
	if plan.input.Dimensions != nil {
		bucket.Keys = make([]*string, dimCount)
		copy(bucket.Keys, allKeys[:dimCount])
	} else if dimCount > 0 {
		bucket.Key = allKeys[0]
	}
	allCells := [8]*string{c0, c1, c2, c3, c4, c5, c6, c7}
	bucket.Values = make(map[string]*string, len(plan.input.Measures))
	for i, measure := range plan.baseMeasures {
		cell := allCells[i]
		if cell != nil && len(*cell) > maxPanoramaMetricScalarBytes {
			return metricsquery.PanoramaMetricBucket{}, panoramaMetricValueLimit()
		}
		bucket.Values[measure.ID] = cell
	}
	if err := evaluatePanoramaMetricFormulas(bucket.Values, plan.formulas); err != nil {
		return metricsquery.PanoramaMetricBucket{}, err
	}
	return bucket, nil
}

func querySimpleRecordBucketsRowsTx(
	ctx context.Context,
	tx *sql.Tx,
	caller queryCaller,
	plan metricPlan,
	specs []metricRecordSourceJSON,
) (*sql.Rows, error) {
	mOps, _, err := buildMeasureOpsAndFilters(plan)
	if err != nil {
		return nil, err
	}
	rawSpecs, err := json.Marshal(specs)
	if err != nil {
		return nil, err
	}
	lifecycle := authzsql.RecordLifecycle(authzsql.Table("r"), authzsql.Active)
	rowVisible := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(2), authzsql.Ref("false"), authzsql.Active)

	candidatesCTE := `WITH candidates AS NOT MATERIALIZED (
		SELECT ` + sqlRecordDimProjection + `, ` + sqlRecordMeasureValues + `,
			true AS mc0, true AS mc1, true AS mc2, true AS mc3,
			true AS mc4, true AS mc5, true AS mc6, true AS mc7
		FROM jsonb_to_recordset($3::jsonb) AS src(
			project_id text, type_id text, unrestricted boolean, public_only boolean,
			time_zone text,
			d0_mode text, d0_fid text, d0_gran text, d0_opts jsonb,
			d1_mode text, d1_fid text, d1_gran text, d1_opts jsonb,
			d2_mode text, d2_fid text, d2_gran text, d2_opts jsonb,
			d3_mode text, d3_fid text, d3_gran text, d3_opts jsonb,
			m0_fid text, m1_fid text, m2_fid text, m3_fid text,
			m4_fid text, m5_fid text, m6_fid text, m7_fid text
		)
		JOIN records r ON r.tenant_id = $1 AND r.project_id = src.project_id AND r.type_id = src.type_id
		WHERE ` + lifecycle + ` AND ((src.public_only AND ` + authzsql.PublicRowVisible(authzsql.Table("r"), authzsql.Active) + `)
			OR (NOT src.public_only AND (src.unrestricted OR ` + rowVisible + `)))
	) `
	if len(metricDimensions(plan.input)) == 0 {
		grandQuery := candidatesCTE + `SELECT
			NULL::text, NULL::text, NULL::text, NULL::text,
			false,
			count(*),
			CASE ($4::text[])[1] WHEN 'count' THEN (count(*) FILTER (WHERE mc0))::text WHEN 'sum' THEN trim_scale(sum(mv0) FILTER (WHERE mc0))::text WHEN 'avg' THEN trim_scale(avg(mv0) FILTER (WHERE mc0))::text WHEN 'min' THEN trim_scale(min(mv0) FILTER (WHERE mc0))::text WHEN 'max' THEN trim_scale(max(mv0) FILTER (WHERE mc0))::text END,
			CASE ($4::text[])[2] WHEN 'count' THEN (count(*) FILTER (WHERE mc1))::text WHEN 'sum' THEN trim_scale(sum(mv1) FILTER (WHERE mc1))::text WHEN 'avg' THEN trim_scale(avg(mv1) FILTER (WHERE mc1))::text WHEN 'min' THEN trim_scale(min(mv1) FILTER (WHERE mc1))::text WHEN 'max' THEN trim_scale(max(mv1) FILTER (WHERE mc1))::text END,
			CASE ($4::text[])[3] WHEN 'count' THEN (count(*) FILTER (WHERE mc2))::text WHEN 'sum' THEN trim_scale(sum(mv2) FILTER (WHERE mc2))::text WHEN 'avg' THEN trim_scale(avg(mv2) FILTER (WHERE mc2))::text WHEN 'min' THEN trim_scale(min(mv2) FILTER (WHERE mc2))::text WHEN 'max' THEN trim_scale(max(mv2) FILTER (WHERE mc2))::text END,
			CASE ($4::text[])[4] WHEN 'count' THEN (count(*) FILTER (WHERE mc3))::text WHEN 'sum' THEN trim_scale(sum(mv3) FILTER (WHERE mc3))::text WHEN 'avg' THEN trim_scale(avg(mv3) FILTER (WHERE mc3))::text WHEN 'min' THEN trim_scale(min(mv3) FILTER (WHERE mc3))::text WHEN 'max' THEN trim_scale(max(mv3) FILTER (WHERE mc3))::text END,
			CASE ($4::text[])[5] WHEN 'count' THEN (count(*) FILTER (WHERE mc4))::text WHEN 'sum' THEN trim_scale(sum(mv4) FILTER (WHERE mc4))::text WHEN 'avg' THEN trim_scale(avg(mv4) FILTER (WHERE mc4))::text WHEN 'min' THEN trim_scale(min(mv4) FILTER (WHERE mc4))::text WHEN 'max' THEN trim_scale(max(mv4) FILTER (WHERE mc4))::text END,
			CASE ($4::text[])[6] WHEN 'count' THEN (count(*) FILTER (WHERE mc5))::text WHEN 'sum' THEN trim_scale(sum(mv5) FILTER (WHERE mc5))::text WHEN 'avg' THEN trim_scale(avg(mv5) FILTER (WHERE mc5))::text WHEN 'min' THEN trim_scale(min(mv5) FILTER (WHERE mc5))::text WHEN 'max' THEN trim_scale(max(mv5) FILTER (WHERE mc5))::text END,
			CASE ($4::text[])[7] WHEN 'count' THEN (count(*) FILTER (WHERE mc6))::text WHEN 'sum' THEN trim_scale(sum(mv6) FILTER (WHERE mc6))::text WHEN 'avg' THEN trim_scale(avg(mv6) FILTER (WHERE mc6))::text WHEN 'min' THEN trim_scale(min(mv6) FILTER (WHERE mc6))::text WHEN 'max' THEN trim_scale(max(mv6) FILTER (WHERE mc6))::text END,
			CASE ($4::text[])[8] WHEN 'count' THEN (count(*) FILTER (WHERE mc7))::text WHEN 'sum' THEN trim_scale(sum(mv7) FILTER (WHERE mc7))::text WHEN 'avg' THEN trim_scale(avg(mv7) FILTER (WHERE mc7))::text WHEN 'min' THEN trim_scale(min(mv7) FILTER (WHERE mc7))::text WHEN 'max' THEN trim_scale(max(mv7) FILTER (WHERE mc7))::text END
		FROM candidates`
		return tx.QueryContext(ctx, grandQuery, caller.tenantID(), caller.memberID(), string(rawSpecs), mOps)
	}
	groupedQuery := candidatesCTE + sqlBucketSelectCols + sqlBucketGroupedFromPrefix + `
			CASE ($4::text[])[1] WHEN 'count' THEN (count(*) FILTER (WHERE mc0))::text WHEN 'sum' THEN trim_scale(sum(mv0) FILTER (WHERE mc0))::text WHEN 'avg' THEN trim_scale(avg(mv0) FILTER (WHERE mc0))::text WHEN 'min' THEN trim_scale(min(mv0) FILTER (WHERE mc0))::text WHEN 'max' THEN trim_scale(max(mv0) FILTER (WHERE mc0))::text END AS c0,
			CASE ($4::text[])[2] WHEN 'count' THEN (count(*) FILTER (WHERE mc1))::text WHEN 'sum' THEN trim_scale(sum(mv1) FILTER (WHERE mc1))::text WHEN 'avg' THEN trim_scale(avg(mv1) FILTER (WHERE mc1))::text WHEN 'min' THEN trim_scale(min(mv1) FILTER (WHERE mc1))::text WHEN 'max' THEN trim_scale(max(mv1) FILTER (WHERE mc1))::text END AS c1,
			CASE ($4::text[])[3] WHEN 'count' THEN (count(*) FILTER (WHERE mc2))::text WHEN 'sum' THEN trim_scale(sum(mv2) FILTER (WHERE mc2))::text WHEN 'avg' THEN trim_scale(avg(mv2) FILTER (WHERE mc2))::text WHEN 'min' THEN trim_scale(min(mv2) FILTER (WHERE mc2))::text WHEN 'max' THEN trim_scale(max(mv2) FILTER (WHERE mc2))::text END AS c2,
			CASE ($4::text[])[4] WHEN 'count' THEN (count(*) FILTER (WHERE mc3))::text WHEN 'sum' THEN trim_scale(sum(mv3) FILTER (WHERE mc3))::text WHEN 'avg' THEN trim_scale(avg(mv3) FILTER (WHERE mc3))::text WHEN 'min' THEN trim_scale(min(mv3) FILTER (WHERE mc3))::text WHEN 'max' THEN trim_scale(max(mv3) FILTER (WHERE mc3))::text END AS c3,
			CASE ($4::text[])[5] WHEN 'count' THEN (count(*) FILTER (WHERE mc4))::text WHEN 'sum' THEN trim_scale(sum(mv4) FILTER (WHERE mc4))::text WHEN 'avg' THEN trim_scale(avg(mv4) FILTER (WHERE mc4))::text WHEN 'min' THEN trim_scale(min(mv4) FILTER (WHERE mc4))::text WHEN 'max' THEN trim_scale(max(mv4) FILTER (WHERE mc4))::text END AS c4,
			CASE ($4::text[])[6] WHEN 'count' THEN (count(*) FILTER (WHERE mc5))::text WHEN 'sum' THEN trim_scale(sum(mv5) FILTER (WHERE mc5))::text WHEN 'avg' THEN trim_scale(avg(mv5) FILTER (WHERE mc5))::text WHEN 'min' THEN trim_scale(min(mv5) FILTER (WHERE mc5))::text WHEN 'max' THEN trim_scale(max(mv5) FILTER (WHERE mc5))::text END AS c5,
			CASE ($4::text[])[7] WHEN 'count' THEN (count(*) FILTER (WHERE mc6))::text WHEN 'sum' THEN trim_scale(sum(mv6) FILTER (WHERE mc6))::text WHEN 'avg' THEN trim_scale(avg(mv6) FILTER (WHERE mc6))::text WHEN 'min' THEN trim_scale(min(mv6) FILTER (WHERE mc6))::text WHEN 'max' THEN trim_scale(max(mv6) FILTER (WHERE mc6))::text END AS c6,
			CASE ($4::text[])[8] WHEN 'count' THEN (count(*) FILTER (WHERE mc7))::text WHEN 'sum' THEN trim_scale(sum(mv7) FILTER (WHERE mc7))::text WHEN 'avg' THEN trim_scale(avg(mv7) FILTER (WHERE mc7))::text WHEN 'min' THEN trim_scale(min(mv7) FILTER (WHERE mc7))::text WHEN 'max' THEN trim_scale(max(mv7) FILTER (WHERE mc7))::text END AS c7` +
		sqlBucketGroupedTail
	return tx.QueryContext(ctx, groupedQuery, caller.tenantID(), caller.memberID(), string(rawSpecs), mOps)
}

func buildRecordQuerySpecJSON(plan metricPlan) (metricRecordQuerySpecJSON, error) {
	mOps, mFilters, err := buildMeasureOpsAndFilters(plan)
	if err != nil {
		return metricRecordQuerySpecJSON{}, err
	}
	spec := metricRecordQuerySpecJSON{
		Search: plan.input.Search,
		MOps:   mOps,
		MF0:    mFilters[0], MF1: mFilters[1], MF2: mFilters[2], MF3: mFilters[3],
		MF4: mFilters[4], MF5: mFilters[5], MF6: mFilters[6], MF7: mFilters[7],
	}
	if plan.input.Filter != nil {
		raw, err := querypanorama.CompileOperationFilter(*plan.input.Filter, plan.kinds)
		if err != nil {
			return metricRecordQuerySpecJSON{}, err
		}
		spec.MetricFilter = raw
	}
	if plan.detailScope != nil {
		spec.DetailKind = plan.detailScope.Source.Kind
		spec.DetailAnchorID = plan.detailScope.RecordID
		spec.DetailRelationID = plan.detailScope.Source.RelationID
		spec.DetailDirection = plan.detailScope.Source.Direction
		spec.DetailNodeID = plan.detailScope.Source.NodeID
	}
	return spec, nil
}

func queryGeneralRecordBucketsRowsTx(
	ctx context.Context,
	tx *sql.Tx,
	caller queryCaller,
	plan metricPlan,
	specs []metricRecordSourceJSON,
	evidence bool,
) (*sql.Rows, error) {
	qSpec, err := buildRecordQuerySpecJSON(plan)
	if err != nil {
		return nil, err
	}
	rawSpecs, err := json.Marshal(specs)
	if err != nil {
		return nil, err
	}
	rawQ, err := json.Marshal(qSpec)
	if err != nil {
		return nil, err
	}

	lifecycle := authzsql.RecordLifecycle(authzsql.Table("r"), authzsql.Active)
	rowVisible := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(2), authzsql.Ref("false"), authzsql.Active)
	linkRowVisible := `((src.public_only AND ` + authzsql.PublicRowVisible(authzsql.Table("r"), authzsql.NotDeleted) + `) OR (NOT src.public_only AND ` + authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(2), authzsql.Ref("src.admin"), authzsql.NotDeleted) + `))`
	taskRowVisible := `((src.public_only AND ` + authzsql.PublicRowVisible(authzsql.Table("task"), authzsql.NotDeleted) + `) OR (NOT src.public_only AND ` + authzsql.RowVisible(authzsql.Table("task"), authzsql.Param(2), authzsql.Ref("src.admin"), authzsql.NotDeleted) + `))`
	fieldReadable := `((src.public_only AND project_public_field_allows(filter_field.read_role_ids,filter_field.read_group_ids)) OR (NOT src.public_only AND ` + authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("filter_field"), authzsql.Param(2), authzsql.Ref("src.admin")) + `))`
	searchReadable := `((src.public_only AND project_public_field_allows(search_field.read_role_ids,search_field.read_group_ids)) OR (NOT src.public_only AND ` + authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("search_field"), authzsql.Param(2), authzsql.Ref("src.admin")) + `))`
	fwdSelectorReadable := `((src.public_only AND project_public_field_allows(selector.read_role_ids,selector.read_group_ids)) OR (NOT src.public_only AND ` + authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("selector"), authzsql.Param(2), authzsql.Ref("src.admin")) + `))`
	revSelectorReadable := `((src.public_only AND project_public_field_allows(selector.read_role_ids,selector.read_group_ids)) OR (NOT src.public_only AND ` + authzsql.FieldReadable(authzsql.Table("anchor"), authzsql.Table("selector"), authzsql.Param(2), authzsql.Ref("src.admin")) + `))`

	candidatesCTE := `WITH candidates AS NOT MATERIALIZED (
		SELECT r.project_id,r.type_id,r.id AS record_id,src.source_index,
			` + sqlRecordDimProjection + `, ` + sqlRecordMeasureValues + `,
			(q.mf0 IS NULL OR ` + sqlRecordOpFilterPrefix + `q.mf0` + sqlRecordOpFilterMid1 + `src.col_opts` + sqlRecordOpFilterMid2 + `src.col_fields` + sqlRecordOpFilterEnd + `) AS mc0,
			(q.mf1 IS NULL OR ` + sqlRecordOpFilterPrefix + `q.mf1` + sqlRecordOpFilterMid1 + `src.col_opts` + sqlRecordOpFilterMid2 + `src.col_fields` + sqlRecordOpFilterEnd + `) AS mc1,
			(q.mf2 IS NULL OR ` + sqlRecordOpFilterPrefix + `q.mf2` + sqlRecordOpFilterMid1 + `src.col_opts` + sqlRecordOpFilterMid2 + `src.col_fields` + sqlRecordOpFilterEnd + `) AS mc2,
			(q.mf3 IS NULL OR ` + sqlRecordOpFilterPrefix + `q.mf3` + sqlRecordOpFilterMid1 + `src.col_opts` + sqlRecordOpFilterMid2 + `src.col_fields` + sqlRecordOpFilterEnd + `) AS mc3,
			(q.mf4 IS NULL OR ` + sqlRecordOpFilterPrefix + `q.mf4` + sqlRecordOpFilterMid1 + `src.col_opts` + sqlRecordOpFilterMid2 + `src.col_fields` + sqlRecordOpFilterEnd + `) AS mc4,
			(q.mf5 IS NULL OR ` + sqlRecordOpFilterPrefix + `q.mf5` + sqlRecordOpFilterMid1 + `src.col_opts` + sqlRecordOpFilterMid2 + `src.col_fields` + sqlRecordOpFilterEnd + `) AS mc5,
			(q.mf6 IS NULL OR ` + sqlRecordOpFilterPrefix + `q.mf6` + sqlRecordOpFilterMid1 + `src.col_opts` + sqlRecordOpFilterMid2 + `src.col_fields` + sqlRecordOpFilterEnd + `) AS mc6,
			(q.mf7 IS NULL OR ` + sqlRecordOpFilterPrefix + `q.mf7` + sqlRecordOpFilterMid1 + `src.col_opts` + sqlRecordOpFilterMid2 + `src.col_fields` + sqlRecordOpFilterEnd + `) AS mc7
		FROM jsonb_to_record($4::jsonb) AS q(
			search text,
			detail_kind text,
			detail_anchor_id uuid,
			detail_relation_id text,
			detail_direction text,
			detail_node_id text,
			metric_filter jsonb,
			m_ops text[],
			mf0 jsonb, mf1 jsonb, mf2 jsonb, mf3 jsonb,
			mf4 jsonb, mf5 jsonb, mf6 jsonb, mf7 jsonb
		)
		CROSS JOIN jsonb_to_recordset($3::jsonb) AS src(
			source_index integer,
			project_id text, type_id text, unrestricted boolean, public_only boolean, admin boolean,
			time_zone text,
			fixed_pano_id text, src_filter jsonb, parent jsonb,
			col_fields jsonb, col_opts jsonb,
			d0_mode text, d0_fid text, d0_gran text, d0_opts jsonb,
			d1_mode text, d1_fid text, d1_gran text, d1_opts jsonb,
			d2_mode text, d2_fid text, d2_gran text, d2_opts jsonb,
			d3_mode text, d3_fid text, d3_gran text, d3_opts jsonb,
			m0_fid text, m1_fid text, m2_fid text, m3_fid text,
			m4_fid text, m5_fid text, m6_fid text, m7_fid text
		)
		CROSS JOIN LATERAL jsonb_to_record(COALESCE(src.parent, '{}'::jsonb)) AS p(
			fixed_project_view_id text,
			view_native_filter jsonb,
			has_formula_filter boolean,
			formula_record_ids uuid[],
			status_id text,
			status_is_category boolean,
			assignee_id text,
			extra_search text,
			has_business_line boolean,
			business_line_ids text[],
			include_unassigned_bl boolean,
			mapped_op_filter jsonb,
			mapped_op_col_fields jsonb,
			mapped_op_col_opts jsonb,
			board_created_from timestamptz,
			board_created_before timestamptz,
			board_assignee_member_ids text[]
		)
		JOIN records r ON r.tenant_id = $1 AND r.project_id = src.project_id AND r.type_id = src.type_id
		WHERE ` + lifecycle + `
		AND ((src.public_only AND ` + authzsql.PublicRowVisible(authzsql.Table("r"), authzsql.Active) + `)
			OR (NOT src.public_only AND (src.unrestricted OR ` + rowVisible + `)))
		AND (COALESCE(src.fixed_pano_id, '') = '' OR EXISTS (SELECT 1 FROM panorama_view_records pinned
			WHERE (pinned.tenant_id, pinned.view_id, pinned.project_id, pinned.record_id) = (r.tenant_id, src.fixed_pano_id, r.project_id, r.id)))
		AND (COALESCE(p.fixed_project_view_id, '') = '' OR EXISTS (SELECT 1 FROM project_view_records pv
			WHERE (pv.tenant_id, pv.project_id, pv.view_id, pv.record_id) = (r.tenant_id, r.project_id, p.fixed_project_view_id, r.id)))
		AND (NOT COALESCE(p.has_formula_filter, false) OR r.id = ANY(COALESCE(p.formula_record_ids, '{}'::uuid[])))
		AND (NOT COALESCE(p.has_formula_filter, false) OR true)
		AND (COALESCE(p.has_formula_filter, false) OR (
			(COALESCE(p.status_id, '') = '' OR CASE WHEN COALESCE(p.status_is_category, false) THEN EXISTS (
				SELECT 1 FROM project_record_flows flow
				CROSS JOIN LATERAL jsonb_array_elements(flow.snapshot->'statuses') AS status_definition
				WHERE (flow.tenant_id, flow.project_id, flow.config_revision, flow.type_id, flow.flow_key)
					= (r.tenant_id, r.project_id, r.flow_config_revision, r.type_id, r.flow_key)
				  AND status_definition->>'id' = r.status
				  AND status_definition->>'category' = p.status_id
			) ELSE r.status = p.status_id END)
			AND (COALESCE(p.assignee_id, '') = '' OR EXISTS (SELECT 1 FROM record_assignees va
				WHERE (va.tenant_id, va.project_id, va.record_id, va.member_id) = (r.tenant_id, r.project_id, r.id, p.assignee_id)))
			AND (NOT COALESCE(p.has_business_line, false) OR (
				r.business_line_id = ANY(COALESCE(p.business_line_ids, '{}'::text[]))
				OR (COALESCE(p.include_unassigned_bl, false) AND r.business_line_id IS NULL)
			))
			AND (COALESCE(q.search, '') = '' OR strpos(lower(r.title), lower(q.search)) > 0)
			AND (COALESCE(p.extra_search, '') = '' OR (
				strpos(lower(r.title), lower(p.extra_search)) > 0
				OR EXISTS (SELECT 1 FROM field_defs search_field
					LEFT JOIN field_options search_option ON (search_option.tenant_id, search_option.project_id, search_option.type_id,
						search_option.field_id, search_option.id) = (search_field.tenant_id, search_field.project_id, search_field.type_id,
						search_field.id, r.attributes->>search_field.id)
					WHERE (search_field.tenant_id, search_field.project_id, search_field.type_id) = (r.tenant_id, r.project_id, r.type_id)
					  AND (` + searchReadable + `)
					  AND CASE search_field.kind
					  WHEN 'attachment' THEN false
					  WHEN 'formula' THEN false
					  WHEN 'tags' THEN EXISTS (SELECT 1 FROM jsonb_array_elements(
						CASE WHEN jsonb_typeof(r.attributes->search_field.id) = 'array' THEN r.attributes->search_field.id ELSE '[]'::jsonb END
					  ) AS tag(label) WHERE jsonb_typeof(tag.label) = 'string' AND strpos(lower(tag.label #>> '{}'), lower(p.extra_search)) > 0)
					  WHEN 'rich_text' THEN jsonb_typeof(r.attributes->search_field.id) = 'string'
						AND strpos(lower(r.attributes->>search_field.id), lower(p.extra_search)) > 0
					  ELSE strpos(lower(CASE WHEN search_field.kind = 'multi_select' AND jsonb_typeof(r.attributes->search_field.id) = 'array'
						THEN COALESCE((SELECT string_agg(COALESCE(choice.label, selected.option_id), ', ' ORDER BY selected.position)
							FROM jsonb_array_elements_text(r.attributes->search_field.id) WITH ORDINALITY selected(option_id, position)
							LEFT JOIN field_options choice ON (choice.tenant_id, choice.project_id, choice.type_id, choice.field_id, choice.id)
								= (search_field.tenant_id, search_field.project_id, search_field.type_id, search_field.id, selected.option_id)), '—')
						ELSE CASE COALESCE(r.attributes->search_field.id, 'null'::jsonb)
							WHEN 'null'::jsonb THEN '—' WHEN '""'::jsonb THEN '—' WHEN 'true'::jsonb THEN '是' WHEN 'false'::jsonb THEN '否'
							ELSE COALESCE(search_option.label, r.attributes->>search_field.id) END END), lower(p.extra_search)) > 0 END)
			))
			AND (src.src_filter IS NULL OR ` + sqlNativeFilterPrefix + `src.src_filter` + sqlNativeFilterLeafMid + fieldReadable + sqlNativeFilterLeafEnd + `)
			AND (p.view_native_filter IS NULL OR ` + sqlNativeFilterPrefix + `p.view_native_filter` + sqlNativeFilterLeafMid + fieldReadable + sqlNativeFilterLeafEnd + `)
			AND (p.mapped_op_filter IS NULL OR ` + sqlRecordOpFilterPrefix + `p.mapped_op_filter` + sqlRecordOpFilterMid1 + `p.mapped_op_col_opts` + sqlRecordOpFilterMid2 + `p.mapped_op_col_fields` + sqlRecordOpFilterEnd + `)
		))
		AND (p.board_created_from IS NULL OR r.created_at >= p.board_created_from)
		AND (p.board_created_before IS NULL OR r.created_at < p.board_created_before)
		AND (COALESCE(cardinality(p.board_assignee_member_ids), 0) = 0 OR EXISTS (SELECT 1 FROM record_assignees ba
			WHERE (ba.tenant_id, ba.project_id, ba.record_id) = (r.tenant_id, r.project_id, r.id)
			AND ba.member_id = ANY(p.board_assignee_member_ids)))
		AND (COALESCE(q.detail_kind, '') = ''
			OR (q.detail_kind = 'hierarchy_children' AND EXISTS (
				SELECT 1 FROM record_links child
				WHERE (child.tenant_id, child.project_id, child.source_id, child.target_id) = (r.tenant_id, r.project_id, q.detail_anchor_id, r.id)
				  AND child.hierarchy
			))
			OR (q.detail_kind = 'relation' AND q.detail_direction = 'forward' AND r.id IN (
				SELECT r.id FROM record_links l
				JOIN relation_defs definition ON (definition.tenant_id, definition.project_id, definition.id) = (l.tenant_id, l.project_id, l.relation_id)
				JOIN records anchor ON (anchor.tenant_id, anchor.project_id, anchor.type_id, anchor.id) = (l.tenant_id, l.project_id, l.source_type_id, l.source_id)
				JOIN records r ON (r.tenant_id, r.project_id, r.type_id, r.id) = (l.tenant_id, l.project_id, l.target_type_id, l.target_id)
				WHERE l.tenant_id = $1 AND l.project_id = src.project_id AND l.source_id = q.detail_anchor_id
				  AND anchor.archived_at IS NULL AND r.archived_at IS NULL
				  AND ` + linkRowVisible + `
				  AND (definition.target_field_id IS NULL OR src.admin OR EXISTS (
					SELECT 1 FROM field_defs selector
					WHERE (selector.tenant_id, selector.project_id, selector.type_id, selector.id) = (r.tenant_id, r.project_id, r.type_id, definition.target_field_id)
					  AND ` + fwdSelectorReadable + `
				  ))
				  AND l.relation_id COLLATE "C" = q.detail_relation_id
			))
			OR (q.detail_kind = 'relation' AND q.detail_direction = 'reverse' AND r.id IN (
				SELECT r.id FROM record_links l
				JOIN relation_defs definition ON (definition.tenant_id, definition.project_id, definition.id) = (l.tenant_id, l.project_id, l.relation_id)
				JOIN records r ON (r.tenant_id, r.project_id, r.type_id, r.id) = (l.tenant_id, l.project_id, l.source_type_id, l.source_id)
				JOIN records anchor ON (anchor.tenant_id, anchor.project_id, anchor.type_id, anchor.id) = (l.tenant_id, l.project_id, l.target_type_id, l.target_id)
				WHERE l.tenant_id = $1 AND l.project_id = src.project_id AND l.target_id = q.detail_anchor_id
				  AND anchor.archived_at IS NULL AND r.archived_at IS NULL
				  AND ` + linkRowVisible + `
				  AND (definition.target_field_id IS NULL OR src.admin OR EXISTS (
					SELECT 1 FROM field_defs selector
					WHERE (selector.tenant_id, selector.project_id, selector.type_id, selector.id) = (anchor.tenant_id, anchor.project_id, anchor.type_id, definition.target_field_id)
					  AND ` + revSelectorReadable + `
				  ))
				  AND l.relation_id COLLATE "C" = q.detail_relation_id
			))
			OR (q.detail_kind = 'node_subtasks' AND r.id IN (
				SELECT task.id FROM records owner_r
				JOIN record_node_task_bindings binding ON (binding.tenant_id,binding.project_id,binding.owner_id,binding.owner_flow_revision,binding.owner_flow_key,binding.owner_workflow_epoch)
					= (owner_r.tenant_id,owner_r.project_id,owner_r.id,owner_r.flow_config_revision,owner_r.flow_key,COALESCE((SELECT migration.record_revision FROM record_workflow_migrations migration WHERE (migration.tenant_id,migration.project_id,migration.record_id)=(owner_r.tenant_id,owner_r.project_id,owner_r.id) ORDER BY migration.record_revision DESC LIMIT 1),0))
				JOIN records task ON (task.tenant_id,task.project_id,task.id) = (binding.tenant_id,binding.project_id,binding.task_id)
				WHERE (owner_r.tenant_id,owner_r.project_id,owner_r.id,binding.owner_node_id) = ($1, src.project_id, q.detail_anchor_id, q.detail_node_id)
				  AND task.archived_at IS NULL AND ` + taskRowVisible + `
			))
		)
		AND (q.metric_filter IS NULL OR ` + sqlRecordOpFilterPrefix + `q.metric_filter` + sqlRecordOpFilterMid1 + `src.col_opts` + sqlRecordOpFilterMid2 + `src.col_fields` + sqlRecordOpFilterEnd + `)
	) `

	if evidence {
		return tx.QueryContext(ctx, candidatesCTE+`SELECT DISTINCT project_id,type_id,record_id,
			''::text,''::text,source_index FROM candidates LIMIT $5`,
			caller.tenantID(), caller.memberID(), string(rawSpecs), string(rawQ), maxMetricSnapshotRecords+1)
	}
	if len(metricDimensions(plan.input)) == 0 {
		grandQuery := candidatesCTE + `SELECT
			NULL::text, NULL::text, NULL::text, NULL::text,
			false,
			count(*),
			CASE ($5::text[])[1] WHEN 'count' THEN (count(*) FILTER (WHERE mc0))::text WHEN 'sum' THEN trim_scale(sum(mv0) FILTER (WHERE mc0))::text WHEN 'avg' THEN trim_scale(avg(mv0) FILTER (WHERE mc0))::text WHEN 'min' THEN trim_scale(min(mv0) FILTER (WHERE mc0))::text WHEN 'max' THEN trim_scale(max(mv0) FILTER (WHERE mc0))::text END,
			CASE ($5::text[])[2] WHEN 'count' THEN (count(*) FILTER (WHERE mc1))::text WHEN 'sum' THEN trim_scale(sum(mv1) FILTER (WHERE mc1))::text WHEN 'avg' THEN trim_scale(avg(mv1) FILTER (WHERE mc1))::text WHEN 'min' THEN trim_scale(min(mv1) FILTER (WHERE mc1))::text WHEN 'max' THEN trim_scale(max(mv1) FILTER (WHERE mc1))::text END,
			CASE ($5::text[])[3] WHEN 'count' THEN (count(*) FILTER (WHERE mc2))::text WHEN 'sum' THEN trim_scale(sum(mv2) FILTER (WHERE mc2))::text WHEN 'avg' THEN trim_scale(avg(mv2) FILTER (WHERE mc2))::text WHEN 'min' THEN trim_scale(min(mv2) FILTER (WHERE mc2))::text WHEN 'max' THEN trim_scale(max(mv2) FILTER (WHERE mc2))::text END,
			CASE ($5::text[])[4] WHEN 'count' THEN (count(*) FILTER (WHERE mc3))::text WHEN 'sum' THEN trim_scale(sum(mv3) FILTER (WHERE mc3))::text WHEN 'avg' THEN trim_scale(avg(mv3) FILTER (WHERE mc3))::text WHEN 'min' THEN trim_scale(min(mv3) FILTER (WHERE mc3))::text WHEN 'max' THEN trim_scale(max(mv3) FILTER (WHERE mc3))::text END,
			CASE ($5::text[])[5] WHEN 'count' THEN (count(*) FILTER (WHERE mc4))::text WHEN 'sum' THEN trim_scale(sum(mv4) FILTER (WHERE mc4))::text WHEN 'avg' THEN trim_scale(avg(mv4) FILTER (WHERE mc4))::text WHEN 'min' THEN trim_scale(min(mv4) FILTER (WHERE mc4))::text WHEN 'max' THEN trim_scale(max(mv4) FILTER (WHERE mc4))::text END,
			CASE ($5::text[])[6] WHEN 'count' THEN (count(*) FILTER (WHERE mc5))::text WHEN 'sum' THEN trim_scale(sum(mv5) FILTER (WHERE mc5))::text WHEN 'avg' THEN trim_scale(avg(mv5) FILTER (WHERE mc5))::text WHEN 'min' THEN trim_scale(min(mv5) FILTER (WHERE mc5))::text WHEN 'max' THEN trim_scale(max(mv5) FILTER (WHERE mc5))::text END,
			CASE ($5::text[])[7] WHEN 'count' THEN (count(*) FILTER (WHERE mc6))::text WHEN 'sum' THEN trim_scale(sum(mv6) FILTER (WHERE mc6))::text WHEN 'avg' THEN trim_scale(avg(mv6) FILTER (WHERE mc6))::text WHEN 'min' THEN trim_scale(min(mv6) FILTER (WHERE mc6))::text WHEN 'max' THEN trim_scale(max(mv6) FILTER (WHERE mc6))::text END,
			CASE ($5::text[])[8] WHEN 'count' THEN (count(*) FILTER (WHERE mc7))::text WHEN 'sum' THEN trim_scale(sum(mv7) FILTER (WHERE mc7))::text WHEN 'avg' THEN trim_scale(avg(mv7) FILTER (WHERE mc7))::text WHEN 'min' THEN trim_scale(min(mv7) FILTER (WHERE mc7))::text WHEN 'max' THEN trim_scale(max(mv7) FILTER (WHERE mc7))::text END
		FROM candidates`
		return tx.QueryContext(ctx, grandQuery, caller.tenantID(), caller.memberID(), string(rawSpecs), string(rawQ), qSpec.MOps)
	}
	groupedQuery := candidatesCTE + sqlBucketSelectCols + sqlBucketGroupedFromPrefix + `
			CASE ($5::text[])[1] WHEN 'count' THEN (count(*) FILTER (WHERE mc0))::text WHEN 'sum' THEN trim_scale(sum(mv0) FILTER (WHERE mc0))::text WHEN 'avg' THEN trim_scale(avg(mv0) FILTER (WHERE mc0))::text WHEN 'min' THEN trim_scale(min(mv0) FILTER (WHERE mc0))::text WHEN 'max' THEN trim_scale(max(mv0) FILTER (WHERE mc0))::text END AS c0,
			CASE ($5::text[])[2] WHEN 'count' THEN (count(*) FILTER (WHERE mc1))::text WHEN 'sum' THEN trim_scale(sum(mv1) FILTER (WHERE mc1))::text WHEN 'avg' THEN trim_scale(avg(mv1) FILTER (WHERE mc1))::text WHEN 'min' THEN trim_scale(min(mv1) FILTER (WHERE mc1))::text WHEN 'max' THEN trim_scale(max(mv1) FILTER (WHERE mc1))::text END AS c1,
			CASE ($5::text[])[3] WHEN 'count' THEN (count(*) FILTER (WHERE mc2))::text WHEN 'sum' THEN trim_scale(sum(mv2) FILTER (WHERE mc2))::text WHEN 'avg' THEN trim_scale(avg(mv2) FILTER (WHERE mc2))::text WHEN 'min' THEN trim_scale(min(mv2) FILTER (WHERE mc2))::text WHEN 'max' THEN trim_scale(max(mv2) FILTER (WHERE mc2))::text END AS c2,
			CASE ($5::text[])[4] WHEN 'count' THEN (count(*) FILTER (WHERE mc3))::text WHEN 'sum' THEN trim_scale(sum(mv3) FILTER (WHERE mc3))::text WHEN 'avg' THEN trim_scale(avg(mv3) FILTER (WHERE mc3))::text WHEN 'min' THEN trim_scale(min(mv3) FILTER (WHERE mc3))::text WHEN 'max' THEN trim_scale(max(mv3) FILTER (WHERE mc3))::text END AS c3,
			CASE ($5::text[])[5] WHEN 'count' THEN (count(*) FILTER (WHERE mc4))::text WHEN 'sum' THEN trim_scale(sum(mv4) FILTER (WHERE mc4))::text WHEN 'avg' THEN trim_scale(avg(mv4) FILTER (WHERE mc4))::text WHEN 'min' THEN trim_scale(min(mv4) FILTER (WHERE mc4))::text WHEN 'max' THEN trim_scale(max(mv4) FILTER (WHERE mc4))::text END AS c4,
			CASE ($5::text[])[6] WHEN 'count' THEN (count(*) FILTER (WHERE mc5))::text WHEN 'sum' THEN trim_scale(sum(mv5) FILTER (WHERE mc5))::text WHEN 'avg' THEN trim_scale(avg(mv5) FILTER (WHERE mc5))::text WHEN 'min' THEN trim_scale(min(mv5) FILTER (WHERE mc5))::text WHEN 'max' THEN trim_scale(max(mv5) FILTER (WHERE mc5))::text END AS c5,
			CASE ($5::text[])[7] WHEN 'count' THEN (count(*) FILTER (WHERE mc6))::text WHEN 'sum' THEN trim_scale(sum(mv6) FILTER (WHERE mc6))::text WHEN 'avg' THEN trim_scale(avg(mv6) FILTER (WHERE mc6))::text WHEN 'min' THEN trim_scale(min(mv6) FILTER (WHERE mc6))::text WHEN 'max' THEN trim_scale(max(mv6) FILTER (WHERE mc6))::text END AS c6,
			CASE ($5::text[])[8] WHEN 'count' THEN (count(*) FILTER (WHERE mc7))::text WHEN 'sum' THEN trim_scale(sum(mv7) FILTER (WHERE mc7))::text WHEN 'avg' THEN trim_scale(avg(mv7) FILTER (WHERE mc7))::text WHEN 'min' THEN trim_scale(min(mv7) FILTER (WHERE mc7))::text WHEN 'max' THEN trim_scale(max(mv7) FILTER (WHERE mc7))::text END AS c7` +
		sqlBucketGroupedTail
	return tx.QueryContext(ctx, groupedQuery, caller.tenantID(), caller.memberID(), string(rawSpecs), string(rawQ), qSpec.MOps)
}

func objectDimMode(dim metricsquery.PanoramaMetricDimension) string {
	if dim.Kind == "project" {
		return "project"
	}
	return dim.ColumnID
}

func queryObjectBucketsRowsTx(
	ctx context.Context,
	tx *sql.Tx,
	plan metricPlan,
	objects []querypanorama.MetricObjectRow,
	evidence bool,
) (*sql.Rows, error) {
	if objects == nil {
		objects = []querypanorama.MetricObjectRow{}
	}
	rawObjects, err := json.Marshal(objects)
	if err != nil {
		return nil, err
	}
	mOps, mFilters, err := buildMeasureOpsAndFilters(plan)
	if err != nil {
		return nil, err
	}
	qSpec := metricObjectQuerySpecJSON{
		MOps: mOps,
		MF0:  mFilters[0], MF1: mFilters[1], MF2: mFilters[2], MF3: mFilters[3],
		MF4: mFilters[4], MF5: mFilters[5], MF6: mFilters[6], MF7: mFilters[7],
	}
	for i, dim := range metricDimensions(plan.input) {
		mode := objectDimMode(dim)
		switch i {
		case 0:
			qSpec.D0Mode = mode
		case 1:
			qSpec.D1Mode = mode
		case 2:
			qSpec.D2Mode = mode
		case 3:
			qSpec.D3Mode = mode
		}
	}
	for i, m := range plan.baseMeasures {
		switch i {
		case 0:
			qSpec.M0Col = m.ColumnID
		case 1:
			qSpec.M1Col = m.ColumnID
		case 2:
			qSpec.M2Col = m.ColumnID
		case 3:
			qSpec.M3Col = m.ColumnID
		case 4:
			qSpec.M4Col = m.ColumnID
		case 5:
			qSpec.M5Col = m.ColumnID
		case 6:
			qSpec.M6Col = m.ColumnID
		case 7:
			qSpec.M7Col = m.ColumnID
		}
	}
	if plan.input.Filter != nil {
		raw, err := querypanorama.CompileOperationFilter(*plan.input.Filter, plan.kinds)
		if err != nil {
			return nil, err
		}
		qSpec.MetricFilter = raw
	}
	rawQ, err := json.Marshal(qSpec)
	if err != nil {
		return nil, err
	}

	const candidatesCTE = `WITH q_spec AS MATERIALIZED (
		SELECT * FROM jsonb_to_record($2::jsonb) AS q(
			d0_mode text, d1_mode text, d2_mode text, d3_mode text,
			m0_col text, m1_col text, m2_col text, m3_col text,
			m4_col text, m5_col text, m6_col text, m7_col text,
			metric_filter jsonb,
			m_ops text[],
			mf0 jsonb, mf1 jsonb, mf2 jsonb, mf3 jsonb,
			mf4 jsonb, mf5 jsonb, mf6 jsonb, mf7 jsonb
		)
	), candidates AS NOT MATERIALIZED (
		SELECT r.project_id,r.record_type_id,r.record_id,r.parent_record_id,r.node_id,r.source_index,
			` + sqlObjectDimProjection + `, ` + sqlObjectMeasureValues + `,
			(q.mf0 IS NULL OR ` + sqlObjectOpFilterPrefix + `q.mf0` + sqlObjectOpFilterEnd + `) AS mc0,
			(q.mf1 IS NULL OR ` + sqlObjectOpFilterPrefix + `q.mf1` + sqlObjectOpFilterEnd + `) AS mc1,
			(q.mf2 IS NULL OR ` + sqlObjectOpFilterPrefix + `q.mf2` + sqlObjectOpFilterEnd + `) AS mc2,
			(q.mf3 IS NULL OR ` + sqlObjectOpFilterPrefix + `q.mf3` + sqlObjectOpFilterEnd + `) AS mc3,
			(q.mf4 IS NULL OR ` + sqlObjectOpFilterPrefix + `q.mf4` + sqlObjectOpFilterEnd + `) AS mc4,
			(q.mf5 IS NULL OR ` + sqlObjectOpFilterPrefix + `q.mf5` + sqlObjectOpFilterEnd + `) AS mc5,
			(q.mf6 IS NULL OR ` + sqlObjectOpFilterPrefix + `q.mf6` + sqlObjectOpFilterEnd + `) AS mc6,
			(q.mf7 IS NULL OR ` + sqlObjectOpFilterPrefix + `q.mf7` + sqlObjectOpFilterEnd + `) AS mc7
		FROM q_spec q
		CROSS JOIN jsonb_to_recordset($1::jsonb) AS r(
			project_id text, record_id uuid, parent_record_id text, node_id text,
			name text, status text, estimate_minutes bigint, allocated_minutes text, actual_minutes bigint,
			member_id text, entry_count bigint, source_index integer,
			record_type_id text, record_type_name text, record_title text, record_status text,
			record_revision bigint, record_created_at timestamptz
		)
		WHERE (q.metric_filter IS NULL OR ` + sqlObjectOpFilterPrefix + `q.metric_filter` + sqlObjectOpFilterEnd + `)
	) `

	if evidence {
		return tx.QueryContext(ctx, candidatesCTE+`SELECT DISTINCT project_id,record_type_id,record_id,
			COALESCE(parent_record_id,''),COALESCE(node_id,''),source_index FROM candidates LIMIT $3`,
			string(rawObjects), string(rawQ), maxMetricSnapshotRecords+1)
	}
	if len(metricDimensions(plan.input)) == 0 {
		grandQuery := candidatesCTE + `SELECT
			NULL::text, NULL::text, NULL::text, NULL::text,
			false,
			count(*),
			CASE ($3::text[])[1] WHEN 'count' THEN (count(*) FILTER (WHERE mc0))::text WHEN 'sum' THEN trim_scale(sum(mv0) FILTER (WHERE mc0))::text WHEN 'avg' THEN trim_scale(avg(mv0) FILTER (WHERE mc0))::text WHEN 'min' THEN trim_scale(min(mv0) FILTER (WHERE mc0))::text WHEN 'max' THEN trim_scale(max(mv0) FILTER (WHERE mc0))::text END,
			CASE ($3::text[])[2] WHEN 'count' THEN (count(*) FILTER (WHERE mc1))::text WHEN 'sum' THEN trim_scale(sum(mv1) FILTER (WHERE mc1))::text WHEN 'avg' THEN trim_scale(avg(mv1) FILTER (WHERE mc1))::text WHEN 'min' THEN trim_scale(min(mv1) FILTER (WHERE mc1))::text WHEN 'max' THEN trim_scale(max(mv1) FILTER (WHERE mc1))::text END,
			CASE ($3::text[])[3] WHEN 'count' THEN (count(*) FILTER (WHERE mc2))::text WHEN 'sum' THEN trim_scale(sum(mv2) FILTER (WHERE mc2))::text WHEN 'avg' THEN trim_scale(avg(mv2) FILTER (WHERE mc2))::text WHEN 'min' THEN trim_scale(min(mv2) FILTER (WHERE mc2))::text WHEN 'max' THEN trim_scale(max(mv2) FILTER (WHERE mc2))::text END,
			CASE ($3::text[])[4] WHEN 'count' THEN (count(*) FILTER (WHERE mc3))::text WHEN 'sum' THEN trim_scale(sum(mv3) FILTER (WHERE mc3))::text WHEN 'avg' THEN trim_scale(avg(mv3) FILTER (WHERE mc3))::text WHEN 'min' THEN trim_scale(min(mv3) FILTER (WHERE mc3))::text WHEN 'max' THEN trim_scale(max(mv3) FILTER (WHERE mc3))::text END,
			CASE ($3::text[])[5] WHEN 'count' THEN (count(*) FILTER (WHERE mc4))::text WHEN 'sum' THEN trim_scale(sum(mv4) FILTER (WHERE mc4))::text WHEN 'avg' THEN trim_scale(avg(mv4) FILTER (WHERE mc4))::text WHEN 'min' THEN trim_scale(min(mv4) FILTER (WHERE mc4))::text WHEN 'max' THEN trim_scale(max(mv4) FILTER (WHERE mc4))::text END,
			CASE ($3::text[])[6] WHEN 'count' THEN (count(*) FILTER (WHERE mc5))::text WHEN 'sum' THEN trim_scale(sum(mv5) FILTER (WHERE mc5))::text WHEN 'avg' THEN trim_scale(avg(mv5) FILTER (WHERE mc5))::text WHEN 'min' THEN trim_scale(min(mv5) FILTER (WHERE mc5))::text WHEN 'max' THEN trim_scale(max(mv5) FILTER (WHERE mc5))::text END,
			CASE ($3::text[])[7] WHEN 'count' THEN (count(*) FILTER (WHERE mc6))::text WHEN 'sum' THEN trim_scale(sum(mv6) FILTER (WHERE mc6))::text WHEN 'avg' THEN trim_scale(avg(mv6) FILTER (WHERE mc6))::text WHEN 'min' THEN trim_scale(min(mv6) FILTER (WHERE mc6))::text WHEN 'max' THEN trim_scale(max(mv6) FILTER (WHERE mc6))::text END,
			CASE ($3::text[])[8] WHEN 'count' THEN (count(*) FILTER (WHERE mc7))::text WHEN 'sum' THEN trim_scale(sum(mv7) FILTER (WHERE mc7))::text WHEN 'avg' THEN trim_scale(avg(mv7) FILTER (WHERE mc7))::text WHEN 'min' THEN trim_scale(min(mv7) FILTER (WHERE mc7))::text WHEN 'max' THEN trim_scale(max(mv7) FILTER (WHERE mc7))::text END
		FROM candidates`
		return tx.QueryContext(ctx, grandQuery, string(rawObjects), string(rawQ), mOps)
	}
	groupedQuery := candidatesCTE + sqlBucketSelectCols + sqlBucketGroupedFromPrefix + `
			CASE ($3::text[])[1] WHEN 'count' THEN (count(*) FILTER (WHERE mc0))::text WHEN 'sum' THEN trim_scale(sum(mv0) FILTER (WHERE mc0))::text WHEN 'avg' THEN trim_scale(avg(mv0) FILTER (WHERE mc0))::text WHEN 'min' THEN trim_scale(min(mv0) FILTER (WHERE mc0))::text WHEN 'max' THEN trim_scale(max(mv0) FILTER (WHERE mc0))::text END AS c0,
			CASE ($3::text[])[2] WHEN 'count' THEN (count(*) FILTER (WHERE mc1))::text WHEN 'sum' THEN trim_scale(sum(mv1) FILTER (WHERE mc1))::text WHEN 'avg' THEN trim_scale(avg(mv1) FILTER (WHERE mc1))::text WHEN 'min' THEN trim_scale(min(mv1) FILTER (WHERE mc1))::text WHEN 'max' THEN trim_scale(max(mv1) FILTER (WHERE mc1))::text END AS c1,
			CASE ($3::text[])[3] WHEN 'count' THEN (count(*) FILTER (WHERE mc2))::text WHEN 'sum' THEN trim_scale(sum(mv2) FILTER (WHERE mc2))::text WHEN 'avg' THEN trim_scale(avg(mv2) FILTER (WHERE mc2))::text WHEN 'min' THEN trim_scale(min(mv2) FILTER (WHERE mc2))::text WHEN 'max' THEN trim_scale(max(mv2) FILTER (WHERE mc2))::text END AS c2,
			CASE ($3::text[])[4] WHEN 'count' THEN (count(*) FILTER (WHERE mc3))::text WHEN 'sum' THEN trim_scale(sum(mv3) FILTER (WHERE mc3))::text WHEN 'avg' THEN trim_scale(avg(mv3) FILTER (WHERE mc3))::text WHEN 'min' THEN trim_scale(min(mv3) FILTER (WHERE mc3))::text WHEN 'max' THEN trim_scale(max(mv3) FILTER (WHERE mc3))::text END AS c3,
			CASE ($3::text[])[5] WHEN 'count' THEN (count(*) FILTER (WHERE mc4))::text WHEN 'sum' THEN trim_scale(sum(mv4) FILTER (WHERE mc4))::text WHEN 'avg' THEN trim_scale(avg(mv4) FILTER (WHERE mc4))::text WHEN 'min' THEN trim_scale(min(mv4) FILTER (WHERE mc4))::text WHEN 'max' THEN trim_scale(max(mv4) FILTER (WHERE mc4))::text END AS c4,
			CASE ($3::text[])[6] WHEN 'count' THEN (count(*) FILTER (WHERE mc5))::text WHEN 'sum' THEN trim_scale(sum(mv5) FILTER (WHERE mc5))::text WHEN 'avg' THEN trim_scale(avg(mv5) FILTER (WHERE mc5))::text WHEN 'min' THEN trim_scale(min(mv5) FILTER (WHERE mc5))::text WHEN 'max' THEN trim_scale(max(mv5) FILTER (WHERE mc5))::text END AS c5,
			CASE ($3::text[])[7] WHEN 'count' THEN (count(*) FILTER (WHERE mc6))::text WHEN 'sum' THEN trim_scale(sum(mv6) FILTER (WHERE mc6))::text WHEN 'avg' THEN trim_scale(avg(mv6) FILTER (WHERE mc6))::text WHEN 'min' THEN trim_scale(min(mv6) FILTER (WHERE mc6))::text WHEN 'max' THEN trim_scale(max(mv6) FILTER (WHERE mc6))::text END AS c6,
			CASE ($3::text[])[8] WHEN 'count' THEN (count(*) FILTER (WHERE mc7))::text WHEN 'sum' THEN trim_scale(sum(mv7) FILTER (WHERE mc7))::text WHEN 'avg' THEN trim_scale(avg(mv7) FILTER (WHERE mc7))::text WHEN 'min' THEN trim_scale(min(mv7) FILTER (WHERE mc7))::text WHEN 'max' THEN trim_scale(max(mv7) FILTER (WHERE mc7))::text END AS c7` +
		sqlBucketGroupedTail
	return tx.QueryContext(ctx, groupedQuery, string(rawObjects), string(rawQ), mOps)
}
