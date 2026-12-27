package workitem

import (
	"context"
	"database/sql"
	"encoding/json"
	"regexp"
	"slices"
	"time"
	"unicode/utf8"

	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

// recordSortKey is one resolved ordering key. Every kind compares either as a
// number or as text, so one static statement serves all of them.
type recordSortKey struct {
	Kind       string `json:"kind"`
	FieldID    string `json:"fieldId,omitempty"`
	TypeID     string `json:"typeId,omitempty"`
	Descending bool   `json:"descending,omitempty"`
}

// recordSortValue is the comparable value of one key. Both members stay empty
// for a missing value. A descending number is negated.
type recordSortValue struct {
	Number string `json:"n,omitempty"`
	Text   []byte `json:"t,omitempty"`
}

type recordSortRow struct {
	id        string
	createdAt time.Time
	values    []recordSortValue
}

const maxRecordSortKeys = 3

var recordSortNumber = regexp.MustCompile(`^-?[0-9]+(\.[0-9]+)?$`)

// resolveRecordSortKeys expects sorts that match the given fields.
func resolveRecordSortKeys(sorts []workitemquery.RecordFieldSort, fields map[string]configengine.RecordFilterField, typeIDs []string) []recordSortKey {
	keys := make([]recordSortKey, len(sorts))
	for i, sort := range sorts {
		keys[i] = recordSortKey{Kind: "record." + sort.Property, Descending: sort.Direction == "desc"}
		if sort.FieldID != "" {
			keys[i].Kind, keys[i].FieldID, keys[i].TypeID = fields[sort.FieldID].Kind, sort.FieldID, typeIDs[0]
		}
	}
	return keys
}

func validRecordSortValues(values []recordSortValue, keys []recordSortKey) bool {
	if len(values) != len(keys) || len(keys) > maxRecordSortKeys {
		return false
	}
	for i, value := range values {
		switch keys[i].Kind {
		case "record.number", "record.status", "record.created_at", "record.updated_at", "record.start_date", "record.due_date",
			"number", "percentage", "boolean", "select":
			if len(value.Text) != 0 || (value.Number != "" && !recordSortNumber.MatchString(value.Number)) {
				return false
			}
		default:
			if value.Number != "" || !utf8.Valid(value.Text) || slices.Contains(value.Text, 0) {
				return false
			}
		}
	}
	return true
}

// sortedPage selects one page of identifiers by the ordering keys, then reads
// the projected rows for these identifiers in the same snapshot.
func (plan projectRecordQuery) sortedPage(ctx context.Context, input workitemquery.RecordQueryInput, scope string, configRevision int64) (workitemquery.RecordQueryPage, error) {
	position, err := decodeRecordQueryCursor(input.Cursor, scope, configRevision, plan.viewRevision, plan.businessLineDirectoryRevision, plan.order, plan.sortKeys...)
	if err != nil {
		return workitemquery.RecordQueryPage{}, err
	}
	page := workitemquery.RecordQueryPage{Items: []workitemquery.RecordQueryItem{}, ConfigRevision: configRevision, ViewRevision: plan.viewRevision}
	if plan.spec.AlwaysFalse {
		return page, nil
	}
	matches, err := plan.queryMatches(ctx, &recordSortRange{after: position, limit: input.Limit + 1})
	if err != nil {
		return workitemquery.RecordQueryPage{}, err
	}
	ranked, err := scanSortedRecords(matches, len(plan.sortKeys))
	if err != nil {
		return workitemquery.RecordQueryPage{}, err
	}
	more := len(ranked) > input.Limit
	ranked = ranked[:min(len(ranked), input.Limit)]
	ids := make([]string, len(ranked))
	for i, row := range ranked {
		ids[i] = row.id
	}
	rows, err := readFormulaQueryRows(ctx, plan.access, ids, recordQueryFields(input, plan.view), true)
	if err != nil {
		return workitemquery.RecordQueryPage{}, err
	}
	for _, row := range rows {
		row.CanEdit = plan.access.canEdit
		page.Items = append(page.Items, row.RecordQueryItem)
	}
	if more {
		last := rows[len(rows)-1]
		last.sortValues = ranked[len(ranked)-1].values
		page.NextCursor, err = encodeRecordQueryCursor(scope, configRevision, plan.viewRevision, plan.businessLineDirectoryRevision, plan.order, last)
	}
	return page, err
}

// sortRecordIDs orders an already selected set of matching identifiers.
func (plan projectRecordQuery) sortRecordIDs(ctx context.Context, ids []string) ([]string, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	matches, err := plan.queryMatches(ctx, &recordSortRange{ids: ids, limit: len(ids)})
	if err != nil {
		return nil, err
	}
	ranked, err := scanSortedRecords(matches, len(plan.sortKeys))
	if err != nil {
		return nil, err
	}
	if len(ranked) != len(ids) {
		return nil, invisibleRecord()
	}
	sorted := make([]string, len(ranked))
	for i, row := range ranked {
		sorted[i] = row.id
	}
	return sorted, nil
}

// countRecords counts all matching records without a formula condition.
func (plan projectRecordQuery) countRecords(ctx context.Context) (int64, error) {
	if plan.spec.AlwaysFalse {
		return 0, nil
	}
	matches, err := plan.queryMatches(ctx, nil)
	if err != nil {
		return 0, err
	}
	totals, err := platformdb.ScanRows(matches, func(row platformdb.RowScanner) (int64, error) {
		var total int64
		err := row.Scan(&total)
		return total, err
	})
	if err != nil {
		return 0, err
	}
	return totals[0], nil
}

func scanSortedRecords(rows *sql.Rows, keys int) ([]recordSortRow, error) {
	return platformdb.ScanRows(rows, func(row platformdb.RowScanner) (recordSortRow, error) {
		var numbers, texts [maxRecordSortKeys]sql.NullString
		result := recordSortRow{values: make([]recordSortValue, keys)}
		if err := row.Scan(&result.id, &result.createdAt, &numbers[0], &texts[0], &numbers[1], &texts[1], &numbers[2], &texts[2]); err != nil {
			return recordSortRow{}, err
		}
		for i := range result.values {
			result.values[i] = recordSortValue{Number: numbers[i].String, Text: []byte(texts[i].String)}
		}
		return result, nil
	})
}

const (
	// A field that is missing here can never supply a value.
	sqlKeyColumns = `
		SELECT el.position AS idx, el.item->>'kind' AS kind, el.item->>'fieldId' AS field_id, el.item->>'typeId' AS type_id,
			COALESCE((el.item->>'descending')::boolean, false) AS descending, (el.item->>'weight')::int AS weight,
			(el.item->>'afterNumber')::numeric AS after_number, (el.item->>'afterText') COLLATE "C" AS after_text,
			(el.item->>'fieldId' IS NULL OR sort_field.id IS NOT NULL) AS known,
			COALESCE(sort_field.read_role_ids, '{}'::text[]) AS read_role_ids,
			COALESCE(sort_field.read_group_ids, '{}'::text[]) AS read_group_ids
		FROM jsonb_array_elements(`
	sqlKeyFields = `::jsonb) WITH ORDINALITY AS el(item, position)
		LEFT JOIN field_defs sort_field ON (sort_field.tenant_id, sort_field.project_id, sort_field.type_id, sort_field.id)
			= ($1, $2, el.item->>'typeId', el.item->>'fieldId')`
	sqlSortKeysCTE = `sort_keys AS MATERIALIZED (` + sqlKeyColumns + `$11` + sqlKeyFields + `), status_ranks AS MATERIALIZED (
		SELECT flow.config_revision, flow.type_id, flow.flow_key, state.item->>'id' AS status_id,
			min(CASE state.item->>'category' WHEN 'todo' THEN 0 WHEN 'in_progress' THEN 10000 ELSE 20000 END + state.position) AS rank
		FROM project_record_flows flow
		CROSS JOIN LATERAL jsonb_array_elements(flow.snapshot->'statuses') WITH ORDINALITY AS state(item, position)
		WHERE EXISTS (SELECT 1 FROM sort_keys WHERE kind = 'record.status')
		  AND (flow.tenant_id, flow.project_id) = ($1, $2)
		  AND (flow.config_revision, flow.type_id, flow.flow_key) IN (
			SELECT used.flow_config_revision, used.type_id, used.flow_key FROM records used WHERE (used.tenant_id, used.project_id) = ($1, $2))
		GROUP BY flow.config_revision, flow.type_id, flow.flow_key, state.item->>'id'
	)`

	sqlSortStatusJoin = `
		LEFT JOIN status_ranks ON (status_ranks.config_revision, status_ranks.type_id, status_ranks.flow_key, status_ranks.status_id)
			= (r.flow_config_revision, r.type_id, r.flow_key, r.status)`

	// A record is a member of one group for each of its values.
	sqlGroupMembers = ` LEFT JOIN LATERAL (
			SELECT r.status AS key, status_ranks.rank WHERE sort_key.kind = 'record.status'
			UNION ALL SELECT r.type_id, NULL::bigint WHERE sort_key.kind = 'record.type'
			UNION ALL SELECT assigned.member_id, NULL::bigint FROM record_assignees assigned WHERE sort_key.kind = 'record.assignee'
				AND (assigned.tenant_id, assigned.project_id, assigned.record_id) = (r.tenant_id, r.project_id, r.id)
			UNION ALL SELECT NULLIF(r.attributes->>sort_key.field_id, ''), NULL::bigint WHERE
				(sort_key.kind IN ('select', 'member') AND jsonb_typeof(r.attributes->sort_key.field_id) = 'string')
				OR (sort_key.kind = 'boolean' AND jsonb_typeof(r.attributes->sort_key.field_id) = 'boolean')
			UNION ALL SELECT DISTINCT item.value, NULL::bigint FROM jsonb_array_elements_text(
				CASE WHEN jsonb_typeof(r.attributes->sort_key.field_id) = 'array' THEN r.attributes->sort_key.field_id ELSE '[]'::jsonb END) AS item(value)
				WHERE sort_key.kind IN ('multi_select', 'multi_member', 'tags')
		) member ON sort_key.known AND (`

	// The groups of tags have no defined order, so the most used tags come first.
	sqlGroupSelect = `
		SELECT (SELECT count(DISTINCT id) FROM grouped), counted.readable, counted.key, counted.size
		FROM counted CROSS JOIN sort_keys sort_key
		LEFT JOIN field_options choice ON sort_key.kind IN ('select', 'multi_select')
			AND (choice.tenant_id, choice.project_id, choice.type_id, choice.field_id, choice.id) = ($1, $2, sort_key.type_id, sort_key.field_id, counted.key)
		LEFT JOIN entity_types kind ON sort_key.kind = 'record.type' AND (kind.tenant_id, kind.project_id, kind.id) = ($1, $2, counted.key)
		LEFT JOIN tenant_members member ON sort_key.kind IN ('record.assignee', 'member', 'multi_member') AND (member.tenant_id, member.id) = ($1, counted.key)
		LEFT JOIN users account ON account.id = member.user_id
		WHERE NOT counted.readable OR $15 = '' OR position(lower($15) IN lower(counted.key)) > 0
		ORDER BY counted.readable, counted.key IS NULL, COALESCE(counted.rank, choice.position, kind.position),
			lower(COALESCE(member.name, account.nickname, account.name)) COLLATE "C",
			CASE WHEN sort_key.kind = 'tags' THEN -counted.size END, counted.key COLLATE "C"
		LIMIT $14`

	// Count columns before expanding assignees. Each (record, member) is unique
	// and a record has one status, so cell counts can be summed by lane.
	sqlBoardGroups = `
	), board_columns AS (
		SELECT status, count(*) AS size, row_number() OVER (ORDER BY min(rank), status COLLATE "C") AS pos
		FROM board_items GROUP BY status
	), board_members AS (
		SELECT item.id, item.status, assigned.member_id AS lane
		FROM board_items item
		LEFT JOIN record_assignees assigned ON (assigned.tenant_id, assigned.project_id, assigned.record_id) = ($1, $2, item.id)
		WHERE item.lane_kind = 'record.assignee'
		UNION ALL
		SELECT id, status, option_id FROM board_items WHERE lane_kind = 'select'
	), board_cells AS MATERIALIZED (
		SELECT status, lane, count(*) AS size FROM board_members GROUP BY status, lane
	), board_lanes AS (
		SELECT counted.lane, counted.size, row_number() OVER (
			ORDER BY counted.lane IS NULL, choice.position,
				lower(COALESCE(member.name, account.nickname, account.name)) COLLATE "C", counted.lane COLLATE "C"
		) AS pos
		FROM (SELECT lane, sum(size)::bigint AS size FROM board_cells GROUP BY lane) counted
		JOIN sort_keys sort_key ON sort_key.idx = 2
		LEFT JOIN field_options choice ON sort_key.kind = 'select'
			AND (choice.tenant_id, choice.project_id, choice.type_id, choice.field_id, choice.id) = ($1, $2, sort_key.type_id, sort_key.field_id, counted.lane)
		LEFT JOIN tenant_members member ON sort_key.kind = 'record.assignee' AND (member.tenant_id, member.id) = ($1, counted.lane)
		LEFT JOIN users account ON account.id = member.user_id
		ORDER BY pos LIMIT ($14::int + 1)
	), board_counts AS (
		SELECT 'total' AS part, NULL::text AS status, NULL::text AS lane, count(*) AS size,
			CASE WHEN EXISTS (SELECT 1 FROM sort_keys WHERE idx = 2)
				THEN count(*) FILTER (WHERE lane_kind IS NULL) ELSE 0 END AS unreadable,
			0 AS column_pos, 0 AS lane_pos
		FROM board_items
		UNION ALL
		SELECT 'column', status, NULL, size, 0, pos, 0 FROM board_columns
		WHERE pos <= $14 + 1 OR status = ANY($15::text[])
		UNION ALL
		SELECT 'lane', NULL, lane, size, 0, 0, pos FROM board_lanes
		UNION ALL (
			SELECT 'cell', cell.status, cell.lane, cell.size, 0, col.pos, ln.pos
			FROM board_cells cell JOIN board_columns col ON col.status = cell.status
			JOIN board_lanes ln ON COALESCE(ln.lane, '') = COALESCE(cell.lane, '')
			WHERE col.pos <= $14 AND ln.pos <= $14
			ORDER BY col.pos, ln.pos LIMIT ($14 + 1)
		)
	)`

	sqlBoardCounts = ` SELECT part, status, lane, size, unreadable, NULL::jsonb AS ids, column_pos, lane_pos FROM board_counts`
	sqlBoardOrder  = ` ORDER BY part, column_pos, lane_pos`

	// The untrimmed membership drives both the summary and all requested pages.
	// A missing lane key denotes a whole column only when there is no lane axis.
	sqlBoardWindows = `, card_keys AS MATERIALIZED (` + sqlKeyColumns + `$17` + sqlKeyFields + `),
	requested AS (
		SELECT pos, item->>'statusId' AS status, item->>'laneKey' AS lane,
			COALESCE((item->>'offset')::int, 0) AS skip, (item->>'limit')::int AS take
		FROM jsonb_array_elements($16::jsonb) WITH ORDINALITY AS w(item, pos)
	), ranked AS (
		SELECT wanted.pos, r.id, row_number() OVER (PARTITION BY wanted.pos ORDER BY ranked_id.position, ` + sqlSortOrderBy + `) AS n
		FROM requested wanted
		JOIN (
			SELECT id, status, lane FROM board_members
			UNION ALL
			SELECT id, status, NULL FROM board_items WHERE NOT EXISTS (SELECT 1 FROM sort_keys WHERE idx = 2)
		) member ON member.status = wanted.status AND member.lane IS NOT DISTINCT FROM wanted.lane
		JOIN records r ON (r.tenant_id, r.project_id, r.id) = ($1, $2, member.id)
		LEFT JOIN unnest($13::uuid[]) WITH ORDINALITY AS ranked_id(id, position) ON ranked_id.id = r.id` +
		sqlSortStatusJoin + sqlSortValuesPrefix + `card_keys sort_key` + sqlSortValueJoin

	sqlBoardPages = `
	)` + sqlBoardCounts + `
	UNION ALL
	SELECT 'window', wanted.status, wanted.lane, count(ranked.id), 0,
		jsonb_agg(ranked.id ORDER BY ranked.n) FILTER (WHERE ranked.n > wanted.skip AND ranked.n <= wanted.skip + wanted.take),
		wanted.pos, 0
	FROM requested wanted LEFT JOIN ranked USING (pos)
	GROUP BY wanted.pos, wanted.status, wanted.lane, wanted.skip, wanted.take` + sqlBoardOrder

	// Text compares by its first 128 lowercase characters, which also bounds the cursor.
	sqlSortValueJoin = ` LEFT JOIN LATERAL (
			SELECT CASE sort_key.kind
				WHEN 'record.number' THEN r.record_number::numeric
				WHEN 'record.status' THEN status_ranks.rank::numeric
				WHEN 'record.created_at' THEN extract(epoch FROM r.created_at)
				WHEN 'record.updated_at' THEN extract(epoch FROM r.updated_at)
				WHEN 'record.start_date' THEN extract(epoch FROM r.planned_start_date)
				WHEN 'record.due_date' THEN extract(epoch FROM r.planned_due_date)
				WHEN 'number' THEN CASE WHEN jsonb_typeof(r.attributes->sort_key.field_id) = 'number' THEN (r.attributes->>sort_key.field_id)::numeric END
				WHEN 'percentage' THEN CASE WHEN jsonb_typeof(r.attributes->sort_key.field_id) = 'number' THEN (r.attributes->>sort_key.field_id)::numeric END
				WHEN 'boolean' THEN CASE r.attributes->sort_key.field_id WHEN 'true'::jsonb THEN 1::numeric WHEN 'false'::jsonb THEN 0::numeric END
				WHEN 'select' THEN (SELECT choice.position::numeric FROM field_options choice
					WHERE (choice.tenant_id, choice.project_id, choice.type_id, choice.field_id, choice.id)
						= (r.tenant_id, r.project_id, r.type_id, sort_key.field_id, r.attributes->>sort_key.field_id))
			END AS number,
			NULLIF(CASE sort_key.kind
				WHEN 'record.title' THEN left(lower(r.title), 128)
				WHEN 'record.whole_title' THEN lower(r.title)
				WHEN 'record.id' THEN r.id::text
				WHEN 'record.manual' THEN COALESCE(r.manual_rank, r.id::text)
				WHEN 'text' THEN left(lower(r.attributes->>sort_key.field_id), 128)
				WHEN 'url' THEN left(lower(r.attributes->>sort_key.field_id), 128)
				WHEN 'date' THEN left(r.attributes->>sort_key.field_id, 128)
				WHEN 'date_range' THEN left(concat_ws('/', r.attributes->sort_key.field_id->>'startDate', r.attributes->sort_key.field_id->>'endDate'), 128)
				WHEN 'member' THEN (SELECT left(lower(COALESCE(member.name, account.nickname, account.name)), 128)
					FROM tenant_members member LEFT JOIN users account ON account.id = member.user_id
					WHERE (member.tenant_id, member.id) = (r.tenant_id, r.attributes->>sort_key.field_id))
			END, '') COLLATE "C" AS text
		) value ON sort_key.known AND `

	// following is positive for rows after the cursor and zero when all keys
	// are equal. The weights make the first different key decide.
	sqlSortValuesPrefix = ` CROSS JOIN LATERAL (
		SELECT
			max(part.number) FILTER (WHERE part.idx = 1) AS number1,
			max(part.text) FILTER (WHERE part.idx = 1 AND NOT part.descending) AS up1,
			max(part.text) FILTER (WHERE part.idx = 1 AND part.descending) AS down1,
			max(part.number) FILTER (WHERE part.idx = 2) AS number2,
			max(part.text) FILTER (WHERE part.idx = 2 AND NOT part.descending) AS up2,
			max(part.text) FILTER (WHERE part.idx = 2 AND part.descending) AS down2,
			max(part.number) FILTER (WHERE part.idx = 3) AS number3,
			max(part.text) FILTER (WHERE part.idx = 3 AND NOT part.descending) AS up3,
			max(part.text) FILTER (WHERE part.idx = 3 AND part.descending) AS down3,
			sum(part.weight * CASE
				WHEN part.number IS NULL AND part.text IS NULL THEN CASE WHEN part.after_number IS NULL AND part.after_text IS NULL THEN 0 ELSE 1 END
				WHEN part.after_number IS NULL AND part.after_text IS NULL THEN -1
				WHEN part.number IS NOT NULL THEN sign(part.number - part.after_number)
				WHEN part.text = part.after_text THEN 0
				WHEN (part.text > part.after_text) <> part.descending THEN 1
				ELSE -1 END) AS following
		FROM (
			SELECT sort_key.idx, sort_key.weight, sort_key.descending, sort_key.after_number, sort_key.after_text,
				CASE WHEN sort_key.descending THEN -value.number ELSE value.number END AS number, value.text
			FROM `
	sqlSortValuesSelect = sqlSortValuesPrefix + `sort_keys sort_key`

	sqlSortValuesClose = `) part
	) keys`

	sqlSortOrderBy = `keys.number1, keys.up1, keys.down1 DESC NULLS LAST,
		keys.number2, keys.up2, keys.down2 DESC NULLS LAST,
		keys.number3, keys.up3, keys.down3 DESC NULLS LAST, r.created_at DESC, r.id DESC`
	sqlSortOrder = ` ORDER BY ` + sqlSortOrderBy
)

// recordSortRange selects the ordered identifiers to read. A nil ids means all
// matching records.
type recordSortRange struct {
	ids    []string
	after  recordQueryPosition
	offset int
	limit  int
	// locate asks for the position of one record instead of a page.
	locate string
	// groups counts the records of each value instead of reading a page.
	groups bool
	// Include counts for these statuses even outside the first columns.
	limitedStatuses []string
	windows         []workitemquery.RecordGroupWindow
	cardOrder       []recordSortKey
	// search keeps the groups whose key contains this text.
	search string
}

func (r recordSortRange) board(keys int) bool {
	return r.groups && (keys == 2 || len(r.limitedStatuses) != 0 || len(r.windows) != 0)
}

func (plan projectRecordQuery) encodeSortKeys(after recordQueryPosition) ([]byte, error) {
	type item struct {
		recordSortKey
		Weight      int     `json:"weight"`
		AfterNumber *string `json:"afterNumber,omitempty"`
		AfterText   *string `json:"afterText,omitempty"`
	}
	items := make([]item, len(plan.sortKeys))
	weight := 1
	for i := len(items) - 1; i >= 0; i-- {
		items[i] = item{recordSortKey: plan.sortKeys[i], Weight: weight}
		weight *= 3
		if after.ID == "" {
			continue
		}
		if value := after.Sort[i]; value.Number != "" {
			items[i].AfterNumber = &value.Number
		} else if len(value.Text) != 0 {
			text := string(value.Text)
			items[i].AfterText = &text
		}
	}
	return json.Marshal(items)
}

// queryMatches counts all matching records, or answers the given range in the
// order of the sort keys.
func (plan projectRecordQuery) queryMatches(ctx context.Context, sorted *recordSortRange) (*sql.Rows, error) {
	specJSON, err := json.Marshal(plan.spec)
	if err != nil {
		return nil, err
	}
	filterJSON := []byte("[]")
	switch {
	case plan.hasFlatAnd:
		filterJSON, err = json.Marshal(plan.flatAndLeaves)
	case plan.hasTreeFilter:
		filterJSON, err = json.Marshal(plan.filterNodes)
	}
	if err != nil {
		return nil, err
	}
	if _, err := plan.access.tx.ExecContext(ctx, `SET LOCAL jit = off`); err != nil {
		return nil, err
	}
	tenantID, projectID := plan.access.tenantID(), plan.access.projectID
	memberID, admin := plan.access.memberID(), plan.access.admin
	typeIDs, statusIDs := sliceOrEmpty(plan.typeIDs), sliceOrEmpty(plan.statusIDs)
	hasFilter := plan.hasFlatAnd || plan.hasTreeFilter

	visible := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Param(4), authzsql.Active)
	searchRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("search_field"), authzsql.Param(3), authzsql.Param(4))
	filterRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("filter_field"), authzsql.Param(3), authzsql.Param(4))
	sortRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("sort_key"), authzsql.Param(3), authzsql.Param(4))

	matched := ` WHERE r.tenant_id = $1 AND r.project_id = $2 AND ` + visible +
		` AND (cardinality($6::text[]) = 0 OR r.type_id = ANY($6::text[]))` +
		` AND (cardinality($7::text[]) = 0 OR r.status = ANY($7::text[]))` +
		` AND (` + sqlCriteriaSpecPrefix + searchRead + sqlCriteriaSpecSuffix + `)` +
		` AND (NOT $9::boolean OR CASE WHEN $10::boolean THEN NOT EXISTS (
			SELECT 1 FROM filter_nodes n WHERE NOT ((` + sqlFilterValueMatchR + `) AND ($4::boolean OR n.part = 'property' OR EXISTS (
				SELECT 1 FROM field_defs filter_field
				WHERE (filter_field.tenant_id, filter_field.project_id, filter_field.type_id, filter_field.id) = (r.tenant_id, r.project_id, r.type_id, n.field_id)
				  AND (` + filterRead + `))))
		) ELSE (` + sqlFilterNodesCTERef + sqlFilterLeafFieldPrefix + filterRead + sqlFilterLeafFieldSuffix + sqlFilterNodesRollupSuffix + `) END)`
	nodes := `WITH ` + sqlFilterNodesCTE + `$8::jsonb) AS el)`

	if sorted == nil {
		stmt := nodes + ` SELECT count(*) FROM records r` + matched
		return plan.access.tx.QueryContext(ctx, stmt,
			tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, string(filterJSON), hasFilter, plan.hasFlatAnd)
	}
	keysJSON, err := plan.encodeSortKeys(sorted.after)
	if err != nil {
		return nil, err
	}
	hasCursor := sorted.after.ID != ""
	afterID, afterCreatedAt := "00000000-0000-0000-0000-000000000000", time.Unix(0, 0).UTC()
	if hasCursor {
		afterID, afterCreatedAt = sorted.after.ID, *sorted.after.At
	}
	selected := matched + ` AND (NOT $12::boolean OR r.id = ANY($13::uuid[]))`
	if sorted.board(len(plan.sortKeys)) {
		// Keep the card in its column but never materialize an unreadable lane value.
		stmt := nodes + `, ` + sqlSortKeysCTE + `, board_items AS MATERIALIZED (
			SELECT r.id, r.status, status_ranks.rank, sort_key.kind AS lane_kind,
				CASE WHEN sort_key.kind = 'select' AND jsonb_typeof(r.attributes->sort_key.field_id) = 'string'
					THEN NULLIF(r.attributes->>sort_key.field_id, '') END AS option_id
			FROM records r LEFT JOIN sort_keys sort_key
				ON sort_key.idx = 2 AND sort_key.known AND (` + sortRead + `)` + sqlSortStatusJoin + selected + sqlBoardGroups
		args := []any{tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, string(filterJSON), hasFilter, plan.hasFlatAnd,
			string(keysJSON), sorted.ids != nil, sliceOrEmpty(sorted.ids), sorted.limit, sliceOrEmpty(sorted.limitedStatuses)}
		if len(sorted.windows) == 0 {
			return plan.access.tx.QueryContext(ctx, stmt+sqlBoardCounts+sqlBoardOrder, args...)
		}
		windows, err := json.Marshal(sorted.windows)
		if err != nil {
			return nil, err
		}
		plan.sortKeys = sorted.cardOrder
		order, err := plan.encodeSortKeys(recordQueryPosition{})
		if err != nil {
			return nil, err
		}
		return plan.access.tx.QueryContext(ctx, stmt+sqlBoardWindows+sortRead+sqlSortValuesClose+sqlBoardPages,
			append(args, string(windows), string(order))...)
	}
	if sorted.groups {
		stmt := nodes + `, ` + sqlSortKeysCTE + `, grouped AS MATERIALIZED (
			SELECT r.id, COALESCE(sort_key.known AND (` + sortRead + `), false) AS readable, member.key, member.rank
			FROM records r CROSS JOIN sort_keys sort_key` + sqlSortStatusJoin + sqlGroupMembers + sortRead + `)` + selected + `
		), counted AS (
			SELECT readable, key, count(*) AS size, min(rank) AS rank FROM grouped GROUP BY readable, key
			UNION ALL SELECT false, NULL, 0, NULL
		)` + sqlGroupSelect
		// Two rows count the unreadable records and one tells about more groups.
		return plan.access.tx.QueryContext(ctx, stmt,
			tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, string(filterJSON), hasFilter, plan.hasFlatAnd,
			string(keysJSON), sorted.ids != nil, sliceOrEmpty(sorted.ids), sorted.limit+3, sorted.search)
	}
	if sorted.locate != "" {
		stmt := nodes + `, ` + sqlSortKeysCTE + `
			SELECT found.position FROM (
				SELECT r.id, row_number() OVER (` + sqlSortOrder + `) - 1 AS position FROM records r` + sqlSortStatusJoin +
			sqlSortValuesSelect + sqlSortValueJoin + sortRead + sqlSortValuesClose + selected + `
			) found WHERE found.id = $14::uuid`
		return plan.access.tx.QueryContext(ctx, stmt,
			tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, string(filterJSON), hasFilter, plan.hasFlatAnd,
			string(keysJSON), sorted.ids != nil, sliceOrEmpty(sorted.ids), sorted.locate)
	}
	stmt := nodes + `, ` + sqlSortKeysCTE + `
		SELECT r.id, r.created_at, keys.number1::text, COALESCE(keys.up1, keys.down1),
			keys.number2::text, COALESCE(keys.up2, keys.down2), keys.number3::text, COALESCE(keys.up3, keys.down3)
		FROM records r` + sqlSortStatusJoin +
		sqlSortValuesSelect + sqlSortValueJoin + sortRead + sqlSortValuesClose + selected + `
		AND (NOT $14::boolean OR keys.following > 0 OR (keys.following = 0 AND (r.created_at, r.id) < ($15::timestamptz, $16::uuid)))` +
		sqlSortOrder + ` LIMIT $17 OFFSET $18`
	return plan.access.tx.QueryContext(ctx, stmt,
		tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, string(filterJSON), hasFilter, plan.hasFlatAnd,
		string(keysJSON), sorted.ids != nil, sliceOrEmpty(sorted.ids), hasCursor, afterCreatedAt, afterID, sorted.limit, sorted.offset)
}
