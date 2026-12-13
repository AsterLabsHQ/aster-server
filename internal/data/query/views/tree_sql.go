package views

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	viewsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/views"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

type treeLevelSpec struct {
	Level               int                                     `json:"level"`
	TypeID              string                                  `json:"typeId"`
	EdgeKind            string                                  `json:"edgeKind,omitempty"`
	RelationID          string                                  `json:"relationId,omitempty"`
	FixedViewID         string                                  `json:"fixedViewId,omitempty"`
	StatusID            string                                  `json:"statusId,omitempty"`
	AssigneeID          string                                  `json:"assigneeId,omitempty"`
	Searches            []string                                `json:"searches,omitempty"`
	HasBusinessLine     bool                                    `json:"hasBusinessLine,omitempty"`
	BusinessLineIDs     []string                                `json:"businessLineIds,omitempty"`
	IncludeUnassignedBL bool                                    `json:"includeUnassignedBl,omitempty"`
	HasFilter           bool                                    `json:"hasFilter,omitempty"`
	FilterNodes         []configengine.CompiledRecordFilterNode `json:"filterNodes,omitempty"`
	HasFormulaMatches   bool                                    `json:"hasFormulaMatches,omitempty"`
	FormulaMatchIDs     []string                                `json:"formulaMatchIds,omitempty"`
}

type repeatedRootRule struct {
	Kind         string `json:"kind"`
	RelationID   string `json:"relationId,omitempty"`
	ParentTypeID string `json:"parentTypeId"`
}

// Reusable static SQL fragments (constants only, composed directly in each query
// function so archguard can verify every statement statically).
const (
	sqlRecordSeekHierarchy = `record_links edge JOIN LATERAL (
		SELECT candidate.* FROM records candidate
		WHERE (candidate.tenant_id,candidate.project_id,candidate.id) >= (edge.tenant_id,edge.project_id,edge.target_id)
		ORDER BY candidate.tenant_id,candidate.project_id,candidate.id LIMIT 1
	) r ON (r.tenant_id,r.project_id,r.id)=(edge.tenant_id,edge.project_id,edge.target_id)`

	sqlRecordSeekTask = `tasks edge JOIN LATERAL (
		SELECT candidate.* FROM records candidate
		WHERE (candidate.tenant_id,candidate.project_id,candidate.id) >= (edge.tenant_id,edge.project_id,edge.id)
		ORDER BY candidate.tenant_id,candidate.project_id,candidate.id LIMIT 1
	) r ON (r.tenant_id,r.project_id,r.id)=(edge.tenant_id,edge.project_id,edge.id)`

	sqlRecordDisplayCode = `COALESCE((
		SELECT series.prefix || '-' || r.record_number::text
		FROM project_record_number_series series
		WHERE (series.tenant_id, series.project_id, series.id) = (r.tenant_id, r.project_id, r.number_series_id)
	), '')`

	sqlWorkflowDefinitionCTE = `, workflow_definition AS MATERIALIZED (
		SELECT project.tenant_id, project.id, COALESCE((
			SELECT revision FROM project_config_revisions
			WHERE (tenant_id, project_id) = ($1, $2)
			  AND revision <= project.current_config_revision
			  AND (revision = 1 OR definition_draft_revision IS NOT NULL)
			ORDER BY revision DESC LIMIT 1
		), 0) AS revision
		FROM projects project WHERE (project.tenant_id, project.id) = ($1, $2)
	)`

	sqlHasNewWorkflowVersion = `EXISTS (
		SELECT 1 FROM workflow_definition workflow_project
		JOIN project_record_flows workflow_pinned ON
			(workflow_pinned.tenant_id, workflow_pinned.project_id, workflow_pinned.config_revision, workflow_pinned.type_id, workflow_pinned.flow_key) =
			(r.tenant_id, r.project_id, r.flow_config_revision, r.type_id, r.flow_key)
		LEFT JOIN project_record_flows workflow_available ON
			(workflow_available.tenant_id, workflow_available.project_id, workflow_available.config_revision, workflow_available.type_id, workflow_available.flow_key) =
			(r.tenant_id, r.project_id, workflow_project.revision, r.type_id, r.flow_key)
		WHERE (workflow_project.tenant_id, workflow_project.id) = (r.tenant_id, r.project_id)
			AND workflow_available.snapshot IS DISTINCT FROM workflow_pinned.snapshot
	)`

	sqlRecordAssigneesAgg = `COALESCE((
		SELECT jsonb_agg(assignee.member_id ORDER BY assignee.member_id)
		FROM record_assignees assignee
		WHERE (assignee.tenant_id, assignee.project_id, assignee.record_id) = (r.tenant_id, r.project_id, r.id)
	), '[]'::jsonb)`

	// Filter node evaluation CTE fragments for table alias "r" (native attributes)
	// and table alias "nr" (recursive branch attributes).
	sqlFilterNodesCTEPrefix = `(WITH nodes AS (
		SELECT
			(el->>'idx')::int AS idx,
			(el->>'parent')::int AS parent,
			(el->>'depth')::int AS depth,
			el->>'op' AS op,
			COALESCE((el->>'formula')::boolean, false) AS formula,
			el->>'fieldId' AS field_id,
			el->>'fieldKind' AS field_kind,
			el->>'jsonKind' AS json_kind,
			el->>'operator' AS operator,
			el->'value' AS val,
			COALESCE(el->>'valueText', '') AS val_text
		FROM jsonb_array_elements(`

	sqlFilterLeafRPrefix = `) AS el
	), leaf AS (
		SELECT n.idx, n.parent, n.depth, n.op,
			CASE n.op
			WHEN 'true' THEN true
			WHEN 'false' THEN false
			WHEN 'leaf' THEN COALESCE((
				EXISTS (
					SELECT 1 FROM field_defs filter_field
					WHERE (filter_field.tenant_id, filter_field.project_id, filter_field.type_id, filter_field.id)
						= (r.tenant_id, r.project_id, r.type_id, n.field_id)
					  AND (`

	sqlFilterLeafRBody = `)
				) AND CASE n.operator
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
				ELSE false END
			), false)
			ELSE NULL::boolean END AS ok
		FROM nodes n
	)`

	sqlFilterLeafNRPrefix = `) AS el
	), leaf AS (
		SELECT n.idx, n.parent, n.depth, n.op,
			CASE n.op
			WHEN 'true' THEN true
			WHEN 'false' THEN false
			WHEN 'leaf' THEN COALESCE((
				EXISTS (
					SELECT 1 FROM field_defs filter_field
					WHERE (filter_field.tenant_id, filter_field.project_id, filter_field.type_id, filter_field.id)
						= (nr.tenant_id, nr.project_id, nr.type_id, n.field_id)
					  AND (`

	sqlFilterLeafNRBody = `)
				) AND CASE n.operator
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
				ELSE false END
			), false)
			ELSE NULL::boolean END AS ok
		FROM nodes n
	)`

	// Computed filter leaf (switches between computed.values for formula leaves and r.attributes for native leaves).
	sqlFilterLeafComputedPrefix = `) AS el
	), leaf AS (
		SELECT n.idx, n.parent, n.depth, n.op,
			CASE n.op
			WHEN 'true' THEN true
			WHEN 'false' THEN false
			WHEN 'leaf' THEN COALESCE((
				(CASE WHEN n.formula THEN (computed.values ? n.field_id) ELSE EXISTS (
					SELECT 1 FROM field_defs filter_field
					WHERE (filter_field.tenant_id, filter_field.project_id, filter_field.type_id, filter_field.id)
						= (r.tenant_id, r.project_id, r.type_id, n.field_id)
					  AND (`

	sqlFilterLeafComputedBody = `)
				) END) AND CASE n.operator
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
				ELSE false END
			), false)
			ELSE NULL::boolean END AS ok
		FROM nodes n
	)`

	sqlFilterNodesRollupSuffix = `, d3 AS (
		SELECT l.idx, l.parent, l.depth, l.op,
			CASE l.op
			WHEN 'all' THEN COALESCE((SELECT bool_and(c.ok) FROM leaf c WHERE c.parent = l.idx), true)
			WHEN 'any' THEN COALESCE((SELECT bool_or(c.ok) FROM leaf c WHERE c.parent = l.idx), false)
			ELSE l.ok END AS ok
		FROM leaf l WHERE l.depth = 3
	), d2 AS (
		SELECT l.idx, l.parent, l.depth, l.op,
			CASE l.op
			WHEN 'all' THEN COALESCE((SELECT bool_and(c.ok) FROM d3 c WHERE c.parent = l.idx), true)
			WHEN 'any' THEN COALESCE((SELECT bool_or(c.ok) FROM d3 c WHERE c.parent = l.idx), false)
			ELSE l.ok END AS ok
		FROM leaf l WHERE l.depth = 2
	)
	SELECT COALESCE(
		CASE l.op
		WHEN 'all' THEN (SELECT bool_and(c.ok) FROM d2 c WHERE c.parent = l.idx)
		WHEN 'any' THEN (SELECT bool_or(c.ok) FROM d2 c WHERE c.parent = l.idx)
		ELSE l.ok END,
		false)
	FROM leaf l WHERE l.idx = 0)`

	// View search fragments for alias "r" and alias "nr".
	sqlSearchRPrefix = `NOT EXISTS (
		SELECT 1 FROM jsonb_array_elements_text(COALESCE(`
	sqlSearchRMid = `->'searches', '[]'::jsonb)) AS sq(term)
		WHERE NOT (strpos(lower(r.title), lower(sq.term)) > 0 OR EXISTS (
			SELECT 1 FROM field_defs search_field
			LEFT JOIN field_options search_option ON (search_option.tenant_id, search_option.project_id, search_option.type_id,
				search_option.field_id, search_option.id) = (search_field.tenant_id, search_field.project_id, search_field.type_id,
				search_field.id, r.attributes->>search_field.id)
			WHERE (search_field.tenant_id, search_field.project_id, search_field.type_id) = (r.tenant_id, r.project_id, r.type_id)
			  AND (`
	sqlSearchRSuffix = `)
			  AND CASE search_field.kind
			  WHEN 'attachment' THEN false
			  WHEN 'formula' THEN false
			  WHEN 'tags' THEN EXISTS (SELECT 1 FROM jsonb_array_elements(
				CASE WHEN jsonb_typeof(r.attributes->search_field.id) = 'array' THEN r.attributes->search_field.id ELSE '[]'::jsonb END
			  ) AS tag(label) WHERE jsonb_typeof(tag.label) = 'string' AND strpos(lower(tag.label #>> '{}'), lower(sq.term)) > 0)
			  WHEN 'rich_text' THEN jsonb_typeof(r.attributes->search_field.id) = 'string'
				AND strpos(lower(r.attributes->>search_field.id), lower(sq.term)) > 0
			  ELSE strpos(lower(CASE WHEN search_field.kind = 'multi_select' AND jsonb_typeof(r.attributes->search_field.id) = 'array'
				THEN COALESCE((SELECT string_agg(COALESCE(choice.label, selected.option_id), ', ' ORDER BY selected.position)
					FROM jsonb_array_elements_text(r.attributes->search_field.id) WITH ORDINALITY selected(option_id, position)
					LEFT JOIN field_options choice ON (choice.tenant_id, choice.project_id, choice.type_id, choice.field_id, choice.id)
						= (search_field.tenant_id, search_field.project_id, search_field.type_id, search_field.id, selected.option_id)), '—')
				ELSE CASE COALESCE(r.attributes->search_field.id, 'null'::jsonb)
					WHEN 'null'::jsonb THEN '—' WHEN '""'::jsonb THEN '—' WHEN 'true'::jsonb THEN '是' WHEN 'false'::jsonb THEN '否'
					ELSE COALESCE(search_option.label, r.attributes->>search_field.id) END END), lower(sq.term)) > 0 END
		))
	)`

	sqlSearchNRPrefix = `NOT EXISTS (
		SELECT 1 FROM jsonb_array_elements_text(COALESCE(lvl_spec.spec->'searches', '[]'::jsonb)) AS sq(term)
		WHERE NOT (strpos(lower(nr.title), lower(sq.term)) > 0 OR EXISTS (
			SELECT 1 FROM field_defs search_field
			LEFT JOIN field_options search_option ON (search_option.tenant_id, search_option.project_id, search_option.type_id,
				search_option.field_id, search_option.id) = (search_field.tenant_id, search_field.project_id, search_field.type_id,
				search_field.id, nr.attributes->>search_field.id)
			WHERE (search_field.tenant_id, search_field.project_id, search_field.type_id) = (nr.tenant_id, nr.project_id, nr.type_id)
			  AND (`
	sqlSearchNRSuffix = `)
			  AND CASE search_field.kind
			  WHEN 'attachment' THEN false
			  WHEN 'formula' THEN false
			  WHEN 'tags' THEN EXISTS (SELECT 1 FROM jsonb_array_elements(
				CASE WHEN jsonb_typeof(nr.attributes->search_field.id) = 'array' THEN nr.attributes->search_field.id ELSE '[]'::jsonb END
			  ) AS tag(label) WHERE jsonb_typeof(tag.label) = 'string' AND strpos(lower(tag.label #>> '{}'), lower(sq.term)) > 0)
			  WHEN 'rich_text' THEN jsonb_typeof(nr.attributes->search_field.id) = 'string'
				AND strpos(lower(nr.attributes->>search_field.id), lower(sq.term)) > 0
			  ELSE strpos(lower(CASE WHEN search_field.kind = 'multi_select' AND jsonb_typeof(nr.attributes->search_field.id) = 'array'
				THEN COALESCE((SELECT string_agg(COALESCE(choice.label, selected.option_id), ', ' ORDER BY selected.position)
					FROM jsonb_array_elements_text(nr.attributes->search_field.id) WITH ORDINALITY selected(option_id, position)
					LEFT JOIN field_options choice ON (choice.tenant_id, choice.project_id, choice.type_id, choice.field_id, choice.id)
						= (search_field.tenant_id, search_field.project_id, search_field.type_id, search_field.id, selected.option_id)), '—')
				ELSE CASE COALESCE(nr.attributes->search_field.id, 'null'::jsonb)
					WHEN 'null'::jsonb THEN '—' WHEN '""'::jsonb THEN '—' WHEN 'true'::jsonb THEN '是' WHEN 'false'::jsonb THEN '否'
					ELSE COALESCE(search_option.label, nr.attributes->>search_field.id) END END), lower(sq.term)) > 0 END
		))
	)`

	// Spec scalar criteria on alias "r" (spec JSONB expression is ($5::jsonb -> $6::int)).
	sqlMatchesRPrefix = `CASE WHEN COALESCE((($5::jsonb -> $6::int)->>'hasFormulaMatches')::boolean, false) THEN
		r.id = ANY(ARRAY(SELECT jsonb_array_elements_text(COALESCE(($5::jsonb -> $6::int)->'formulaMatchIds', '[]'::jsonb)))::uuid[])
	ELSE (
		(COALESCE(($5::jsonb -> $6::int)->>'fixedViewId', '') = '' OR EXISTS (
			SELECT 1 FROM project_view_records pinned
			WHERE (pinned.tenant_id, pinned.project_id, pinned.view_id, pinned.record_id)
				= (r.tenant_id, r.project_id, ($5::jsonb -> $6::int)->>'fixedViewId', r.id)
		))
		AND (COALESCE(($5::jsonb -> $6::int)->>'statusId', '') = '' OR r.status = (($5::jsonb -> $6::int)->>'statusId'))
		AND (COALESCE(($5::jsonb -> $6::int)->>'assigneeId', '') = '' OR EXISTS (
			SELECT 1 FROM record_assignees filter_assignee
			WHERE (filter_assignee.tenant_id, filter_assignee.project_id, filter_assignee.record_id, filter_assignee.member_id)
				= (r.tenant_id, r.project_id, r.id, ($5::jsonb -> $6::int)->>'assigneeId')
		))
		AND (NOT COALESCE((($5::jsonb -> $6::int)->>'hasBusinessLine')::boolean, false)
			OR (COALESCE((($5::jsonb -> $6::int)->>'includeUnassignedBl')::boolean, false) AND r.business_line_id IS NULL)
			OR (r.business_line_id IS NOT NULL AND COALESCE(($5::jsonb -> $6::int)->'businessLineIds', '[]'::jsonb) ? r.business_line_id))
		AND `

	sqlMatchesRMid = `
		AND (NOT COALESCE((($5::jsonb -> $6::int)->>'hasFilter')::boolean, false) OR `

	sqlMatchesRSuffix = `)
	) END`

	// Spec scalar criteria on alias "nr" inside recursive branch CTE (spec is lvl_spec.spec).
	sqlMatchesNRPrefix = `CASE WHEN COALESCE((lvl_spec.spec->>'hasFormulaMatches')::boolean, false) THEN
		nr.id = ANY(ARRAY(SELECT jsonb_array_elements_text(COALESCE(lvl_spec.spec->'formulaMatchIds', '[]'::jsonb)))::uuid[])
	ELSE (
		(COALESCE(lvl_spec.spec->>'fixedViewId', '') = '' OR EXISTS (
			SELECT 1 FROM project_view_records pinned
			WHERE (pinned.tenant_id, pinned.project_id, pinned.view_id, pinned.record_id)
				= (nr.tenant_id, nr.project_id, lvl_spec.spec->>'fixedViewId', nr.id)
		))
		AND (COALESCE(lvl_spec.spec->>'statusId', '') = '' OR nr.status = (lvl_spec.spec->>'statusId'))
		AND (COALESCE(lvl_spec.spec->>'assigneeId', '') = '' OR EXISTS (
			SELECT 1 FROM record_assignees filter_assignee
			WHERE (filter_assignee.tenant_id, filter_assignee.project_id, filter_assignee.record_id, filter_assignee.member_id)
				= (nr.tenant_id, nr.project_id, nr.id, lvl_spec.spec->>'assigneeId')
		))
		AND (NOT COALESCE((lvl_spec.spec->>'hasBusinessLine')::boolean, false)
			OR (COALESCE((lvl_spec.spec->>'includeUnassignedBl')::boolean, false) AND nr.business_line_id IS NULL)
			OR (nr.business_line_id IS NOT NULL AND COALESCE(lvl_spec.spec->'businessLineIds', '[]'::jsonb) ? nr.business_line_id))
		AND `

	sqlMatchesNRMid = `
		AND (NOT COALESCE((lvl_spec.spec->>'hasFilter')::boolean, false) OR `

	sqlMatchesNRSuffix = `)
	) END`

	// Recursive branch CTE fragments testing whether outer record "r" at level $6
	// has a visible matching descendant (or leaf when $8 hideEmpty is true).
	sqlBranchBasePrefix = `EXISTS (
		WITH RECURSIVE branch(lvl, rec_id, matched) AS (
			SELECT $6::int + 1, nr.id,
				CASE WHEN $8::boolean AND ($6::int + 1) < $7::int THEN false
				ELSE COALESCE(`

	sqlBranchBaseMid = `, false) END
			FROM jsonb_array_elements($5::jsonb) WITH ORDINALITY AS lvl_spec(spec, ord)
			LEFT JOIN record_links rl
				ON (lvl_spec.spec->>'edgeKind') = 'hierarchy'
				AND (rl.tenant_id, rl.project_id, rl.source_id) = (r.tenant_id, r.project_id, r.id)
				AND rl.hierarchy
				AND rl.relation_id COLLATE "C" = (lvl_spec.spec->>'relationId')
			LEFT JOIN tasks tk
				ON (lvl_spec.spec->>'edgeKind') = 'task'
				AND (tk.tenant_id, tk.project_id, tk.owner_id) = (r.tenant_id, r.project_id, r.id)
			JOIN records nr
				ON (nr.tenant_id, nr.project_id, nr.id) = (r.tenant_id, r.project_id, COALESCE(rl.target_id, tk.id))
				AND nr.type_id = (lvl_spec.spec->>'typeId')
				AND (`

	sqlBranchRecPrefix = `)
			WHERE lvl_spec.ord = $6::int + 2
			UNION ALL
			SELECT b.lvl + 1, nr.id,
				CASE WHEN $8::boolean AND (lvl_spec.ord - 1) < $7::int THEN false
				ELSE COALESCE(`

	sqlBranchRecMid = `, false) END
			FROM branch b
			JOIN jsonb_array_elements($5::jsonb) WITH ORDINALITY AS lvl_spec(spec, ord)
				ON lvl_spec.ord = b.lvl + 2
			LEFT JOIN record_links rl
				ON (lvl_spec.spec->>'edgeKind') = 'hierarchy'
				AND (rl.tenant_id, rl.project_id, rl.source_id) = ($1, $2, b.rec_id)
				AND rl.hierarchy
				AND rl.relation_id COLLATE "C" = (lvl_spec.spec->>'relationId')
			LEFT JOIN tasks tk
				ON (lvl_spec.spec->>'edgeKind') = 'task'
				AND (tk.tenant_id, tk.project_id, tk.owner_id) = ($1, $2, b.rec_id)
			JOIN records nr
				ON (nr.tenant_id, nr.project_id, nr.id) = ($1, $2, COALESCE(rl.target_id, tk.id))
				AND nr.type_id = (lvl_spec.spec->>'typeId')
				AND (`

	sqlBranchSuffix = `)
			WHERE b.lvl < $7::int
			  AND ($8::boolean OR NOT b.matched)
			  AND COALESCE(rl.target_id, tk.id) IS NOT NULL
		)
		SELECT 1 FROM branch
		WHERE CASE WHEN $8::boolean THEN lvl = $7::int AND matched ELSE matched END
		LIMIT 1
	)`

	// Scope root exclusion for repeated root types (rules JSONB in $9).
	sqlScopeRootsPrefix = `NOT EXISTS (
		SELECT 1 FROM jsonb_array_elements($9::jsonb) AS rule(item)
		WHERE (
			(rule.item->>'kind') = 'hierarchy' AND EXISTS (
				SELECT 1 FROM LATERAL (
					SELECT candidate.* FROM record_links candidate
					WHERE (candidate.tenant_id,candidate.project_id,candidate.target_id) >= (r.tenant_id,r.project_id,r.id)
					  AND candidate.hierarchy
					ORDER BY candidate.tenant_id,candidate.project_id,candidate.target_id LIMIT 1
				) incoming
				WHERE (incoming.tenant_id,incoming.project_id,incoming.target_id)=(r.tenant_id,r.project_id,r.id)
				  AND incoming.hierarchy AND incoming.relation_id COLLATE "C" = (rule.item->>'relationId')
				  AND EXISTS (
					SELECT 1 FROM LATERAL (
						SELECT candidate.* FROM records candidate
						WHERE (candidate.tenant_id,candidate.project_id,candidate.id) >= (incoming.tenant_id,incoming.project_id,incoming.source_id)
						ORDER BY candidate.tenant_id,candidate.project_id,candidate.id LIMIT 1
					) pr
					WHERE (pr.tenant_id,pr.project_id,pr.id)=(incoming.tenant_id,incoming.project_id,incoming.source_id)
					  AND pr.type_id = (rule.item->>'parentTypeId')
					  AND `

	sqlScopeRootsMid = `
				  )
			)
		) OR (
			(rule.item->>'kind') = 'task' AND EXISTS (
				SELECT 1 FROM LATERAL (
					SELECT candidate.* FROM tasks candidate
					WHERE (candidate.tenant_id,candidate.project_id,candidate.id) >= (r.tenant_id,r.project_id,r.id)
					ORDER BY candidate.tenant_id,candidate.project_id,candidate.id LIMIT 1
				) incoming
				WHERE (incoming.tenant_id,incoming.project_id,incoming.id)=(r.tenant_id,r.project_id,r.id)
				  AND EXISTS (
					SELECT 1 FROM LATERAL (
						SELECT candidate.* FROM records candidate
						WHERE (candidate.tenant_id,candidate.project_id,candidate.id) >= (incoming.tenant_id,incoming.project_id,incoming.owner_id)
						ORDER BY candidate.tenant_id,candidate.project_id,candidate.id LIMIT 1
					) pr
					WHERE (pr.tenant_id,pr.project_id,pr.id)=(incoming.tenant_id,incoming.project_id,incoming.owner_id)
					  AND pr.type_id = (rule.item->>'parentTypeId')
					  AND `

	sqlScopeRootsSuffix = `
				  )
			)
		)
	)`
)

func scanTreePick(row platformdb.RowScanner) (treePick, error) {
	var pick treePick
	err := row.Scan(&pick.id, &pick.parentID, &pick.createdAt, &pick.titleKey, &pick.matches)
	pick.createdAt = pick.createdAt.UTC()
	return pick, err
}

func scanTreeSummary(row platformdb.RowScanner) (treeSummary, error) {
	var summary treeSummary
	err := row.Scan(&summary.parentID, &summary.matched, &summary.kept)
	return summary, err
}

func (plan *treePlan) marshalLevelsJSON() (string, error) {
	raw, err := json.Marshal(plan.specs)
	return string(raw), err
}

func (plan *treePlan) marshalRootRulesJSON() (string, error) {
	raw, err := json.Marshal(sliceOrEmpty(plan.rootRules))
	return string(raw), err
}

func (plan *treePlan) canUseFastPath(level int) bool {
	if plan.hideEmpty || plan.hasMatchesCriteria(level) {
		return false
	}
	if level == 0 && (plan.repeatedRoot || plan.anchorID != "") {
		return false
	}
	return true
}

func (plan *treePlan) picks(ctx context.Context, level int, parents []string, limit int, position recordQueryPosition) ([]treePick, error) {
	if plan.canUseFastPath(level) {
		if level == 0 {
			return plan.picksFastRoot(ctx, limit, position)
		}
		return plan.picksFastChild(ctx, level, parents, limit, position)
	}
	if level == 0 {
		return plan.picksFilteredRoot(ctx, limit, position)
	}
	return plan.picksFilteredChild(ctx, level, parents, limit, position)
}

func (plan *treePlan) picksFastRoot(ctx context.Context, limit int, position recordQueryPosition) ([]treePick, error) {
	order := plan.layers[0].order
	tenantID, projectID, typeID := plan.access.caller.Subject.TenantID(), plan.access.projectID, plan.layers[0].definition.TypeID
	if plan.access.admin {
		return plan.picksFastRootAdmin(ctx, tenantID, projectID, typeID, order, limit, position)
	}
	return plan.picksFastRootMember(ctx, tenantID, projectID, plan.access.memberID(), typeID, order, limit, position)
}

func (plan *treePlan) picksFastRootAdmin(ctx context.Context, tenantID, projectID, typeID string, order recordQueryOrder, limit int, position recordQueryPosition) ([]treePick, error) {
	lifecycle := authzsql.RecordLifecycle(authzsql.Table("r"), authzsql.Active)
	base := `SELECT r.id, ''::text, r.created_at, lower(r.title), true FROM records r WHERE r.tenant_id = $1 AND r.project_id = $2 AND ` + lifecycle + ` AND r.type_id = $3`
	var (
		rows *sql.Rows
		err  error
	)
	if position.ID == "" {
		switch order.sort {
		case recordQueryCreatedAsc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` ORDER BY r.created_at ASC, r.id ASC LIMIT $4`, tenantID, projectID, typeID, limit)
		case recordQueryTitleAsc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` ORDER BY lower(r.title) COLLATE "C" ASC, r.id ASC LIMIT $4`, tenantID, projectID, typeID, limit)
		case recordQueryTitleDesc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` ORDER BY lower(r.title) COLLATE "C" DESC, r.id DESC LIMIT $4`, tenantID, projectID, typeID, limit)
		default:
			rows, err = plan.access.tx.QueryContext(ctx, base+` ORDER BY r.created_at DESC, r.id DESC LIMIT $4`, tenantID, projectID, typeID, limit)
		}
	} else {
		switch order.sort {
		case recordQueryCreatedAsc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` AND (r.created_at, r.id) > ($4::timestamptz, $5::uuid) ORDER BY r.created_at ASC, r.id ASC LIMIT $6`, tenantID, projectID, typeID, *position.At, position.ID, limit)
		case recordQueryTitleAsc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` AND (lower(r.title) COLLATE "C", r.id) > ($4::text COLLATE "C", $5::uuid) ORDER BY lower(r.title) COLLATE "C" ASC, r.id ASC LIMIT $6`, tenantID, projectID, typeID, *position.Title, position.ID, limit)
		case recordQueryTitleDesc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` AND (lower(r.title) COLLATE "C", r.id) < ($4::text COLLATE "C", $5::uuid) ORDER BY lower(r.title) COLLATE "C" DESC, r.id DESC LIMIT $6`, tenantID, projectID, typeID, *position.Title, position.ID, limit)
		default:
			rows, err = plan.access.tx.QueryContext(ctx, base+` AND (r.created_at, r.id) < ($4::timestamptz, $5::uuid) ORDER BY r.created_at DESC, r.id DESC LIMIT $6`, tenantID, projectID, typeID, *position.At, position.ID, limit)
		}
	}
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, scanTreePick)
}

func (plan *treePlan) picksFastRootMember(ctx context.Context, tenantID, projectID, memberID, typeID string, order recordQueryOrder, limit int, position recordQueryPosition) ([]treePick, error) {
	visible := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Ref("false"), authzsql.Active)
	base := `SELECT r.id, ''::text, r.created_at, lower(r.title), true FROM records r WHERE r.tenant_id = $1 AND r.project_id = $2 AND ` + visible + ` AND r.type_id = $4`
	var (
		rows *sql.Rows
		err  error
	)
	if position.ID == "" {
		switch order.sort {
		case recordQueryCreatedAsc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` ORDER BY r.created_at ASC, r.id ASC LIMIT $5`, tenantID, projectID, memberID, typeID, limit)
		case recordQueryTitleAsc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` ORDER BY lower(r.title) COLLATE "C" ASC, r.id ASC LIMIT $5`, tenantID, projectID, memberID, typeID, limit)
		case recordQueryTitleDesc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` ORDER BY lower(r.title) COLLATE "C" DESC, r.id DESC LIMIT $5`, tenantID, projectID, memberID, typeID, limit)
		default:
			rows, err = plan.access.tx.QueryContext(ctx, base+` ORDER BY r.created_at DESC, r.id DESC LIMIT $5`, tenantID, projectID, memberID, typeID, limit)
		}
	} else {
		switch order.sort {
		case recordQueryCreatedAsc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` AND (r.created_at, r.id) > ($5::timestamptz, $6::uuid) ORDER BY r.created_at ASC, r.id ASC LIMIT $7`, tenantID, projectID, memberID, typeID, *position.At, position.ID, limit)
		case recordQueryTitleAsc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` AND (lower(r.title) COLLATE "C", r.id) > ($5::text COLLATE "C", $6::uuid) ORDER BY lower(r.title) COLLATE "C" ASC, r.id ASC LIMIT $7`, tenantID, projectID, memberID, typeID, *position.Title, position.ID, limit)
		case recordQueryTitleDesc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` AND (lower(r.title) COLLATE "C", r.id) < ($5::text COLLATE "C", $6::uuid) ORDER BY lower(r.title) COLLATE "C" DESC, r.id DESC LIMIT $7`, tenantID, projectID, memberID, typeID, *position.Title, position.ID, limit)
		default:
			rows, err = plan.access.tx.QueryContext(ctx, base+` AND (r.created_at, r.id) < ($5::timestamptz, $6::uuid) ORDER BY r.created_at DESC, r.id DESC LIMIT $7`, tenantID, projectID, memberID, typeID, *position.At, position.ID, limit)
		}
	}
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, scanTreePick)
}

func (plan *treePlan) picksFastChild(ctx context.Context, level int, parents []string, limit int, position recordQueryPosition) ([]treePick, error) {
	layer := plan.layers[level]
	tenantID, projectID, typeID := plan.access.caller.Subject.TenantID(), plan.access.projectID, layer.definition.TypeID
	if layer.definition.Kind == projectHierarchyTreeLevelTask {
		if plan.access.admin {
			return plan.picksFastChildTaskAdmin(ctx, tenantID, projectID, typeID, parents, layer.order, limit, position)
		}
		return plan.picksFastChildTaskMember(ctx, tenantID, projectID, plan.access.memberID(), typeID, parents, layer.order, limit, position)
	}
	if plan.access.admin {
		return plan.picksFastChildHierarchyAdmin(ctx, tenantID, projectID, typeID, parents, layer.definition.RelationID, layer.order, limit, position)
	}
	return plan.picksFastChildHierarchyMember(ctx, tenantID, projectID, plan.access.memberID(), typeID, parents, layer.definition.RelationID, layer.order, limit, position)
}

func (plan *treePlan) picksFastChildHierarchyAdmin(ctx context.Context, tenantID, projectID, typeID string, parents []string, relationID string, order recordQueryOrder, limit int, position recordQueryPosition) ([]treePick, error) {
	lifecycle := authzsql.RecordLifecycle(authzsql.Table("r"), authzsql.Active)
	base := `SELECT r.id, edge.source_id, r.created_at, lower(r.title), true FROM ` + sqlRecordSeekHierarchy +
		` WHERE r.tenant_id = $1 AND r.project_id = $2 AND ` + lifecycle + ` AND r.type_id = $3
		  AND (edge.tenant_id,edge.project_id)=($1,$2) AND edge.source_id = ANY($4::uuid[]) AND edge.hierarchy AND edge.relation_id COLLATE "C" = $5`
	var (
		rows *sql.Rows
		err  error
	)
	if position.ID == "" {
		switch order.sort {
		case recordQueryCreatedAsc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` ORDER BY array_position($4::uuid[], edge.source_id), r.created_at ASC, r.id ASC LIMIT $6`, tenantID, projectID, typeID, parents, relationID, limit)
		case recordQueryTitleAsc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` ORDER BY array_position($4::uuid[], edge.source_id), lower(r.title) COLLATE "C" ASC, r.id ASC LIMIT $6`, tenantID, projectID, typeID, parents, relationID, limit)
		case recordQueryTitleDesc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` ORDER BY array_position($4::uuid[], edge.source_id), lower(r.title) COLLATE "C" DESC, r.id DESC LIMIT $6`, tenantID, projectID, typeID, parents, relationID, limit)
		default:
			rows, err = plan.access.tx.QueryContext(ctx, base+` ORDER BY array_position($4::uuid[], edge.source_id), r.created_at DESC, r.id DESC LIMIT $6`, tenantID, projectID, typeID, parents, relationID, limit)
		}
	} else {
		switch order.sort {
		case recordQueryCreatedAsc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` AND (r.created_at, r.id) > ($6::timestamptz, $7::uuid) ORDER BY array_position($4::uuid[], edge.source_id), r.created_at ASC, r.id ASC LIMIT $8`, tenantID, projectID, typeID, parents, relationID, *position.At, position.ID, limit)
		case recordQueryTitleAsc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` AND (lower(r.title) COLLATE "C", r.id) > ($6::text COLLATE "C", $7::uuid) ORDER BY array_position($4::uuid[], edge.source_id), lower(r.title) COLLATE "C" ASC, r.id ASC LIMIT $8`, tenantID, projectID, typeID, parents, relationID, *position.Title, position.ID, limit)
		case recordQueryTitleDesc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` AND (lower(r.title) COLLATE "C", r.id) < ($6::text COLLATE "C", $7::uuid) ORDER BY array_position($4::uuid[], edge.source_id), lower(r.title) COLLATE "C" DESC, r.id DESC LIMIT $8`, tenantID, projectID, typeID, parents, relationID, *position.Title, position.ID, limit)
		default:
			rows, err = plan.access.tx.QueryContext(ctx, base+` AND (r.created_at, r.id) < ($6::timestamptz, $7::uuid) ORDER BY array_position($4::uuid[], edge.source_id), r.created_at DESC, r.id DESC LIMIT $8`, tenantID, projectID, typeID, parents, relationID, *position.At, position.ID, limit)
		}
	}
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, scanTreePick)
}

func (plan *treePlan) picksFastChildHierarchyMember(ctx context.Context, tenantID, projectID, memberID, typeID string, parents []string, relationID string, order recordQueryOrder, limit int, position recordQueryPosition) ([]treePick, error) {
	visible := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Ref("false"), authzsql.Active)
	base := `SELECT r.id, edge.source_id, r.created_at, lower(r.title), true FROM ` + sqlRecordSeekHierarchy +
		` WHERE r.tenant_id = $1 AND r.project_id = $2 AND ` + visible + ` AND r.type_id = $4
		  AND (edge.tenant_id,edge.project_id)=($1,$2) AND edge.source_id = ANY($5::uuid[]) AND edge.hierarchy AND edge.relation_id COLLATE "C" = $6`
	var (
		rows *sql.Rows
		err  error
	)
	if position.ID == "" {
		switch order.sort {
		case recordQueryCreatedAsc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` ORDER BY array_position($5::uuid[], edge.source_id), r.created_at ASC, r.id ASC LIMIT $7`, tenantID, projectID, memberID, typeID, parents, relationID, limit)
		case recordQueryTitleAsc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` ORDER BY array_position($5::uuid[], edge.source_id), lower(r.title) COLLATE "C" ASC, r.id ASC LIMIT $7`, tenantID, projectID, memberID, typeID, parents, relationID, limit)
		case recordQueryTitleDesc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` ORDER BY array_position($5::uuid[], edge.source_id), lower(r.title) COLLATE "C" DESC, r.id DESC LIMIT $7`, tenantID, projectID, memberID, typeID, parents, relationID, limit)
		default:
			rows, err = plan.access.tx.QueryContext(ctx, base+` ORDER BY array_position($5::uuid[], edge.source_id), r.created_at DESC, r.id DESC LIMIT $7`, tenantID, projectID, memberID, typeID, parents, relationID, limit)
		}
	} else {
		switch order.sort {
		case recordQueryCreatedAsc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` AND (r.created_at, r.id) > ($7::timestamptz, $8::uuid) ORDER BY array_position($5::uuid[], edge.source_id), r.created_at ASC, r.id ASC LIMIT $9`, tenantID, projectID, memberID, typeID, parents, relationID, *position.At, position.ID, limit)
		case recordQueryTitleAsc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` AND (lower(r.title) COLLATE "C", r.id) > ($7::text COLLATE "C", $8::uuid) ORDER BY array_position($5::uuid[], edge.source_id), lower(r.title) COLLATE "C" ASC, r.id ASC LIMIT $9`, tenantID, projectID, memberID, typeID, parents, relationID, *position.Title, position.ID, limit)
		case recordQueryTitleDesc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` AND (lower(r.title) COLLATE "C", r.id) < ($7::text COLLATE "C", $8::uuid) ORDER BY array_position($5::uuid[], edge.source_id), lower(r.title) COLLATE "C" DESC, r.id DESC LIMIT $9`, tenantID, projectID, memberID, typeID, parents, relationID, *position.Title, position.ID, limit)
		default:
			rows, err = plan.access.tx.QueryContext(ctx, base+` AND (r.created_at, r.id) < ($7::timestamptz, $8::uuid) ORDER BY array_position($5::uuid[], edge.source_id), r.created_at DESC, r.id DESC LIMIT $9`, tenantID, projectID, memberID, typeID, parents, relationID, *position.At, position.ID, limit)
		}
	}
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, scanTreePick)
}

func (plan *treePlan) picksFastChildTaskAdmin(ctx context.Context, tenantID, projectID, typeID string, parents []string, order recordQueryOrder, limit int, position recordQueryPosition) ([]treePick, error) {
	lifecycle := authzsql.RecordLifecycle(authzsql.Table("r"), authzsql.Active)
	base := `SELECT r.id, edge.owner_id, r.created_at, lower(r.title), true FROM ` + sqlRecordSeekTask +
		` WHERE r.tenant_id = $1 AND r.project_id = $2 AND ` + lifecycle + ` AND r.type_id = $3
		  AND (edge.tenant_id,edge.project_id)=($1,$2) AND edge.owner_id = ANY($4::uuid[])`
	var (
		rows *sql.Rows
		err  error
	)
	if position.ID == "" {
		switch order.sort {
		case recordQueryCreatedAsc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` ORDER BY array_position($4::uuid[], edge.owner_id), r.created_at ASC, r.id ASC LIMIT $5`, tenantID, projectID, typeID, parents, limit)
		case recordQueryTitleAsc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` ORDER BY array_position($4::uuid[], edge.owner_id), lower(r.title) COLLATE "C" ASC, r.id ASC LIMIT $5`, tenantID, projectID, typeID, parents, limit)
		case recordQueryTitleDesc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` ORDER BY array_position($4::uuid[], edge.owner_id), lower(r.title) COLLATE "C" DESC, r.id DESC LIMIT $5`, tenantID, projectID, typeID, parents, limit)
		default:
			rows, err = plan.access.tx.QueryContext(ctx, base+` ORDER BY array_position($4::uuid[], edge.owner_id), r.created_at DESC, r.id DESC LIMIT $5`, tenantID, projectID, typeID, parents, limit)
		}
	} else {
		switch order.sort {
		case recordQueryCreatedAsc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` AND (r.created_at, r.id) > ($5::timestamptz, $6::uuid) ORDER BY array_position($4::uuid[], edge.owner_id), r.created_at ASC, r.id ASC LIMIT $7`, tenantID, projectID, typeID, parents, *position.At, position.ID, limit)
		case recordQueryTitleAsc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` AND (lower(r.title) COLLATE "C", r.id) > ($5::text COLLATE "C", $6::uuid) ORDER BY array_position($4::uuid[], edge.owner_id), lower(r.title) COLLATE "C" ASC, r.id ASC LIMIT $7`, tenantID, projectID, typeID, parents, *position.Title, position.ID, limit)
		case recordQueryTitleDesc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` AND (lower(r.title) COLLATE "C", r.id) < ($5::text COLLATE "C", $6::uuid) ORDER BY array_position($4::uuid[], edge.owner_id), lower(r.title) COLLATE "C" DESC, r.id DESC LIMIT $7`, tenantID, projectID, typeID, parents, *position.Title, position.ID, limit)
		default:
			rows, err = plan.access.tx.QueryContext(ctx, base+` AND (r.created_at, r.id) < ($5::timestamptz, $6::uuid) ORDER BY array_position($4::uuid[], edge.owner_id), r.created_at DESC, r.id DESC LIMIT $7`, tenantID, projectID, typeID, parents, *position.At, position.ID, limit)
		}
	}
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, scanTreePick)
}

func (plan *treePlan) picksFastChildTaskMember(ctx context.Context, tenantID, projectID, memberID, typeID string, parents []string, order recordQueryOrder, limit int, position recordQueryPosition) ([]treePick, error) {
	visible := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Ref("false"), authzsql.Active)
	base := `SELECT r.id, edge.owner_id, r.created_at, lower(r.title), true FROM ` + sqlRecordSeekTask +
		` WHERE r.tenant_id = $1 AND r.project_id = $2 AND ` + visible + ` AND r.type_id = $4
		  AND (edge.tenant_id,edge.project_id)=($1,$2) AND edge.owner_id = ANY($5::uuid[])`
	var (
		rows *sql.Rows
		err  error
	)
	if position.ID == "" {
		switch order.sort {
		case recordQueryCreatedAsc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` ORDER BY array_position($5::uuid[], edge.owner_id), r.created_at ASC, r.id ASC LIMIT $6`, tenantID, projectID, memberID, typeID, parents, limit)
		case recordQueryTitleAsc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` ORDER BY array_position($5::uuid[], edge.owner_id), lower(r.title) COLLATE "C" ASC, r.id ASC LIMIT $6`, tenantID, projectID, memberID, typeID, parents, limit)
		case recordQueryTitleDesc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` ORDER BY array_position($5::uuid[], edge.owner_id), lower(r.title) COLLATE "C" DESC, r.id DESC LIMIT $6`, tenantID, projectID, memberID, typeID, parents, limit)
		default:
			rows, err = plan.access.tx.QueryContext(ctx, base+` ORDER BY array_position($5::uuid[], edge.owner_id), r.created_at DESC, r.id DESC LIMIT $6`, tenantID, projectID, memberID, typeID, parents, limit)
		}
	} else {
		switch order.sort {
		case recordQueryCreatedAsc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` AND (r.created_at, r.id) > ($6::timestamptz, $7::uuid) ORDER BY array_position($5::uuid[], edge.owner_id), r.created_at ASC, r.id ASC LIMIT $8`, tenantID, projectID, memberID, typeID, parents, *position.At, position.ID, limit)
		case recordQueryTitleAsc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` AND (lower(r.title) COLLATE "C", r.id) > ($6::text COLLATE "C", $7::uuid) ORDER BY array_position($5::uuid[], edge.owner_id), lower(r.title) COLLATE "C" ASC, r.id ASC LIMIT $8`, tenantID, projectID, memberID, typeID, parents, *position.Title, position.ID, limit)
		case recordQueryTitleDesc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` AND (lower(r.title) COLLATE "C", r.id) < ($6::text COLLATE "C", $7::uuid) ORDER BY array_position($5::uuid[], edge.owner_id), lower(r.title) COLLATE "C" DESC, r.id DESC LIMIT $8`, tenantID, projectID, memberID, typeID, parents, *position.Title, position.ID, limit)
		default:
			rows, err = plan.access.tx.QueryContext(ctx, base+` AND (r.created_at, r.id) < ($6::timestamptz, $7::uuid) ORDER BY array_position($5::uuid[], edge.owner_id), r.created_at DESC, r.id DESC LIMIT $8`, tenantID, projectID, memberID, typeID, parents, *position.At, position.ID, limit)
		}
	}
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, scanTreePick)
}

func (plan *treePlan) picksFilteredRoot(ctx context.Context, limit int, position recordQueryPosition) ([]treePick, error) {
	levelsJSON, err := plan.marshalLevelsJSON()
	if err != nil {
		return nil, err
	}
	rootRulesJSON, err := plan.marshalRootRulesJSON()
	if err != nil {
		return nil, err
	}
	visibleR := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Param(4), authzsql.Active)
	visibleNR := authzsql.RowVisible(authzsql.Table("nr"), authzsql.Param(3), authzsql.Param(4), authzsql.Active)
	visiblePR := authzsql.RowVisible(authzsql.Table("pr"), authzsql.Param(3), authzsql.Param(4), authzsql.Active)
	searchReadR := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("search_field"), authzsql.Param(3), authzsql.Param(4))
	filterReadR := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("filter_field"), authzsql.Param(3), authzsql.Param(4))
	searchReadNR := authzsql.FieldReadable(authzsql.Table("nr"), authzsql.Table("search_field"), authzsql.Param(3), authzsql.Param(4))
	filterReadNR := authzsql.FieldReadable(authzsql.Table("nr"), authzsql.Table("filter_field"), authzsql.Param(3), authzsql.Param(4))

	matchesR := sqlMatchesRPrefix +
		sqlSearchRPrefix + `($5::jsonb -> $6::int)` + sqlSearchRMid + searchReadR + sqlSearchRSuffix +
		sqlMatchesRMid +
		sqlFilterNodesCTEPrefix + `COALESCE(($5::jsonb -> $6::int)->'filterNodes', '[]'::jsonb)` +
		sqlFilterLeafRPrefix + filterReadR + sqlFilterLeafRBody + sqlFilterNodesRollupSuffix +
		sqlMatchesRSuffix

	matchesNR := sqlMatchesNRPrefix +
		sqlSearchNRPrefix + searchReadNR + sqlSearchNRSuffix +
		sqlMatchesNRMid +
		sqlFilterNodesCTEPrefix + `COALESCE(lvl_spec.spec->'filterNodes', '[]'::jsonb)` +
		sqlFilterLeafNRPrefix + filterReadNR + sqlFilterLeafNRBody + sqlFilterNodesRollupSuffix +
		sqlMatchesNRSuffix

	branchExists := sqlBranchBasePrefix + matchesNR + sqlBranchBaseMid + visibleNR +
		sqlBranchRecPrefix + matchesNR + sqlBranchRecMid + visibleNR + sqlBranchSuffix

	scopeRoots := sqlScopeRootsPrefix + visiblePR + sqlScopeRootsMid + visiblePR + sqlScopeRootsSuffix

	base := `SELECT r.id, ''::text, r.created_at, lower(r.title), mat.is_match
		FROM records r
		CROSS JOIN LATERAL (SELECT COALESCE(` + matchesR + `, false) AS is_match) mat
		WHERE r.tenant_id = $1 AND r.project_id = $2 AND ` + visibleR + `
		  AND r.type_id = (($5::jsonb -> $6::int)->>'typeId')
		  AND ` + scopeRoots + `
		  AND (NOT $10::boolean OR mat.is_match)
		  AND (NULLIF($11, '')::uuid IS NULL OR r.id = NULLIF($11, '')::uuid)
		  AND (CASE WHEN $6::int = $7::int THEN mat.is_match WHEN $8::boolean THEN ` + branchExists + ` ELSE (mat.is_match OR ` + branchExists + `) END)`

	tenantID, projectID, memberID, admin := plan.access.caller.Subject.TenantID(), plan.access.projectID, plan.access.memberID(), plan.access.admin
	maxLevel := len(plan.layers) - 1
	order := plan.layers[0].order
	var rows *sql.Rows
	if position.ID == "" {
		switch order.sort {
		case recordQueryCreatedAsc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` ORDER BY r.created_at ASC, r.id ASC LIMIT $12`,
				tenantID, projectID, memberID, admin, levelsJSON, 0, maxLevel, plan.hideEmpty, rootRulesJSON, plan.repeatedRoot, plan.anchorID, limit)
		case recordQueryTitleAsc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` ORDER BY lower(r.title) COLLATE "C" ASC, r.id ASC LIMIT $12`,
				tenantID, projectID, memberID, admin, levelsJSON, 0, maxLevel, plan.hideEmpty, rootRulesJSON, plan.repeatedRoot, plan.anchorID, limit)
		case recordQueryTitleDesc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` ORDER BY lower(r.title) COLLATE "C" DESC, r.id DESC LIMIT $12`,
				tenantID, projectID, memberID, admin, levelsJSON, 0, maxLevel, plan.hideEmpty, rootRulesJSON, plan.repeatedRoot, plan.anchorID, limit)
		default:
			rows, err = plan.access.tx.QueryContext(ctx, base+` ORDER BY r.created_at DESC, r.id DESC LIMIT $12`,
				tenantID, projectID, memberID, admin, levelsJSON, 0, maxLevel, plan.hideEmpty, rootRulesJSON, plan.repeatedRoot, plan.anchorID, limit)
		}
	} else {
		switch order.sort {
		case recordQueryCreatedAsc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` AND (r.created_at, r.id) > ($12::timestamptz, $13::uuid) ORDER BY r.created_at ASC, r.id ASC LIMIT $14`,
				tenantID, projectID, memberID, admin, levelsJSON, 0, maxLevel, plan.hideEmpty, rootRulesJSON, plan.repeatedRoot, plan.anchorID, *position.At, position.ID, limit)
		case recordQueryTitleAsc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` AND (lower(r.title) COLLATE "C", r.id) > ($12::text COLLATE "C", $13::uuid) ORDER BY lower(r.title) COLLATE "C" ASC, r.id ASC LIMIT $14`,
				tenantID, projectID, memberID, admin, levelsJSON, 0, maxLevel, plan.hideEmpty, rootRulesJSON, plan.repeatedRoot, plan.anchorID, *position.Title, position.ID, limit)
		case recordQueryTitleDesc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` AND (lower(r.title) COLLATE "C", r.id) < ($12::text COLLATE "C", $13::uuid) ORDER BY lower(r.title) COLLATE "C" DESC, r.id DESC LIMIT $14`,
				tenantID, projectID, memberID, admin, levelsJSON, 0, maxLevel, plan.hideEmpty, rootRulesJSON, plan.repeatedRoot, plan.anchorID, *position.Title, position.ID, limit)
		default:
			rows, err = plan.access.tx.QueryContext(ctx, base+` AND (r.created_at, r.id) < ($12::timestamptz, $13::uuid) ORDER BY r.created_at DESC, r.id DESC LIMIT $14`,
				tenantID, projectID, memberID, admin, levelsJSON, 0, maxLevel, plan.hideEmpty, rootRulesJSON, plan.repeatedRoot, plan.anchorID, *position.At, position.ID, limit)
		}
	}
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, scanTreePick)
}

func (plan *treePlan) picksFilteredChild(ctx context.Context, level int, parents []string, limit int, position recordQueryPosition) ([]treePick, error) {
	levelsJSON, err := plan.marshalLevelsJSON()
	if err != nil {
		return nil, err
	}
	layer := plan.layers[level]
	if layer.definition.Kind == projectHierarchyTreeLevelTask {
		return plan.picksFilteredChildTask(ctx, level, levelsJSON, parents, layer.order, limit, position)
	}
	return plan.picksFilteredChildHierarchy(ctx, level, levelsJSON, parents, layer.definition.RelationID, layer.order, limit, position)
}

func (plan *treePlan) picksFilteredChildHierarchy(ctx context.Context, level int, levelsJSON string, parents []string, relationID string, order recordQueryOrder, limit int, position recordQueryPosition) ([]treePick, error) {
	visibleR := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Param(4), authzsql.Active)
	visibleNR := authzsql.RowVisible(authzsql.Table("nr"), authzsql.Param(3), authzsql.Param(4), authzsql.Active)
	searchReadR := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("search_field"), authzsql.Param(3), authzsql.Param(4))
	filterReadR := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("filter_field"), authzsql.Param(3), authzsql.Param(4))
	searchReadNR := authzsql.FieldReadable(authzsql.Table("nr"), authzsql.Table("search_field"), authzsql.Param(3), authzsql.Param(4))
	filterReadNR := authzsql.FieldReadable(authzsql.Table("nr"), authzsql.Table("filter_field"), authzsql.Param(3), authzsql.Param(4))

	matchesR := sqlMatchesRPrefix +
		sqlSearchRPrefix + `($5::jsonb -> $6::int)` + sqlSearchRMid + searchReadR + sqlSearchRSuffix +
		sqlMatchesRMid +
		sqlFilterNodesCTEPrefix + `COALESCE(($5::jsonb -> $6::int)->'filterNodes', '[]'::jsonb)` +
		sqlFilterLeafRPrefix + filterReadR + sqlFilterLeafRBody + sqlFilterNodesRollupSuffix +
		sqlMatchesRSuffix

	matchesNR := sqlMatchesNRPrefix +
		sqlSearchNRPrefix + searchReadNR + sqlSearchNRSuffix +
		sqlMatchesNRMid +
		sqlFilterNodesCTEPrefix + `COALESCE(lvl_spec.spec->'filterNodes', '[]'::jsonb)` +
		sqlFilterLeafNRPrefix + filterReadNR + sqlFilterLeafNRBody + sqlFilterNodesRollupSuffix +
		sqlMatchesNRSuffix

	branchExists := sqlBranchBasePrefix + matchesNR + sqlBranchBaseMid + visibleNR +
		sqlBranchRecPrefix + matchesNR + sqlBranchRecMid + visibleNR + sqlBranchSuffix

	base := `SELECT r.id, edge.source_id, r.created_at, lower(r.title), mat.is_match
		FROM ` + sqlRecordSeekHierarchy + `
		CROSS JOIN LATERAL (SELECT COALESCE(` + matchesR + `, false) AS is_match) mat
		WHERE r.tenant_id = $1 AND r.project_id = $2 AND ` + visibleR + `
		  AND r.type_id = (($5::jsonb -> $6::int)->>'typeId')
		  AND (edge.tenant_id,edge.project_id)=($1,$2) AND edge.source_id = ANY($9::uuid[]) AND edge.hierarchy AND edge.relation_id COLLATE "C" = $10
		  AND (CASE WHEN $6::int = $7::int THEN mat.is_match WHEN $8::boolean THEN ` + branchExists + ` ELSE (mat.is_match OR ` + branchExists + `) END)`

	tenantID, projectID, memberID, admin := plan.access.caller.Subject.TenantID(), plan.access.projectID, plan.access.memberID(), plan.access.admin
	maxLevel := len(plan.layers) - 1
	var (
		rows *sql.Rows
		err  error
	)
	if position.ID == "" {
		switch order.sort {
		case recordQueryCreatedAsc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` ORDER BY array_position($9::uuid[], edge.source_id), r.created_at ASC, r.id ASC LIMIT $11`,
				tenantID, projectID, memberID, admin, levelsJSON, level, maxLevel, plan.hideEmpty, parents, relationID, limit)
		case recordQueryTitleAsc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` ORDER BY array_position($9::uuid[], edge.source_id), lower(r.title) COLLATE "C" ASC, r.id ASC LIMIT $11`,
				tenantID, projectID, memberID, admin, levelsJSON, level, maxLevel, plan.hideEmpty, parents, relationID, limit)
		case recordQueryTitleDesc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` ORDER BY array_position($9::uuid[], edge.source_id), lower(r.title) COLLATE "C" DESC, r.id DESC LIMIT $11`,
				tenantID, projectID, memberID, admin, levelsJSON, level, maxLevel, plan.hideEmpty, parents, relationID, limit)
		default:
			rows, err = plan.access.tx.QueryContext(ctx, base+` ORDER BY array_position($9::uuid[], edge.source_id), r.created_at DESC, r.id DESC LIMIT $11`,
				tenantID, projectID, memberID, admin, levelsJSON, level, maxLevel, plan.hideEmpty, parents, relationID, limit)
		}
	} else {
		switch order.sort {
		case recordQueryCreatedAsc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` AND (r.created_at, r.id) > ($11::timestamptz, $12::uuid) ORDER BY array_position($9::uuid[], edge.source_id), r.created_at ASC, r.id ASC LIMIT $13`,
				tenantID, projectID, memberID, admin, levelsJSON, level, maxLevel, plan.hideEmpty, parents, relationID, *position.At, position.ID, limit)
		case recordQueryTitleAsc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` AND (lower(r.title) COLLATE "C", r.id) > ($11::text COLLATE "C", $12::uuid) ORDER BY array_position($9::uuid[], edge.source_id), lower(r.title) COLLATE "C" ASC, r.id ASC LIMIT $13`,
				tenantID, projectID, memberID, admin, levelsJSON, level, maxLevel, plan.hideEmpty, parents, relationID, *position.Title, position.ID, limit)
		case recordQueryTitleDesc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` AND (lower(r.title) COLLATE "C", r.id) < ($11::text COLLATE "C", $12::uuid) ORDER BY array_position($9::uuid[], edge.source_id), lower(r.title) COLLATE "C" DESC, r.id DESC LIMIT $13`,
				tenantID, projectID, memberID, admin, levelsJSON, level, maxLevel, plan.hideEmpty, parents, relationID, *position.Title, position.ID, limit)
		default:
			rows, err = plan.access.tx.QueryContext(ctx, base+` AND (r.created_at, r.id) < ($11::timestamptz, $12::uuid) ORDER BY array_position($9::uuid[], edge.source_id), r.created_at DESC, r.id DESC LIMIT $13`,
				tenantID, projectID, memberID, admin, levelsJSON, level, maxLevel, plan.hideEmpty, parents, relationID, *position.At, position.ID, limit)
		}
	}
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, scanTreePick)
}

func (plan *treePlan) picksFilteredChildTask(ctx context.Context, level int, levelsJSON string, parents []string, order recordQueryOrder, limit int, position recordQueryPosition) ([]treePick, error) {
	visibleR := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Param(4), authzsql.Active)
	visibleNR := authzsql.RowVisible(authzsql.Table("nr"), authzsql.Param(3), authzsql.Param(4), authzsql.Active)
	searchReadR := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("search_field"), authzsql.Param(3), authzsql.Param(4))
	filterReadR := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("filter_field"), authzsql.Param(3), authzsql.Param(4))
	searchReadNR := authzsql.FieldReadable(authzsql.Table("nr"), authzsql.Table("search_field"), authzsql.Param(3), authzsql.Param(4))
	filterReadNR := authzsql.FieldReadable(authzsql.Table("nr"), authzsql.Table("filter_field"), authzsql.Param(3), authzsql.Param(4))

	matchesR := sqlMatchesRPrefix +
		sqlSearchRPrefix + `($5::jsonb -> $6::int)` + sqlSearchRMid + searchReadR + sqlSearchRSuffix +
		sqlMatchesRMid +
		sqlFilterNodesCTEPrefix + `COALESCE(($5::jsonb -> $6::int)->'filterNodes', '[]'::jsonb)` +
		sqlFilterLeafRPrefix + filterReadR + sqlFilterLeafRBody + sqlFilterNodesRollupSuffix +
		sqlMatchesRSuffix

	matchesNR := sqlMatchesNRPrefix +
		sqlSearchNRPrefix + searchReadNR + sqlSearchNRSuffix +
		sqlMatchesNRMid +
		sqlFilterNodesCTEPrefix + `COALESCE(lvl_spec.spec->'filterNodes', '[]'::jsonb)` +
		sqlFilterLeafNRPrefix + filterReadNR + sqlFilterLeafNRBody + sqlFilterNodesRollupSuffix +
		sqlMatchesNRSuffix

	branchExists := sqlBranchBasePrefix + matchesNR + sqlBranchBaseMid + visibleNR +
		sqlBranchRecPrefix + matchesNR + sqlBranchRecMid + visibleNR + sqlBranchSuffix

	base := `SELECT r.id, edge.owner_id, r.created_at, lower(r.title), mat.is_match
		FROM ` + sqlRecordSeekTask + `
		CROSS JOIN LATERAL (SELECT COALESCE(` + matchesR + `, false) AS is_match) mat
		WHERE r.tenant_id = $1 AND r.project_id = $2 AND ` + visibleR + `
		  AND r.type_id = (($5::jsonb -> $6::int)->>'typeId')
		  AND (edge.tenant_id,edge.project_id)=($1,$2) AND edge.owner_id = ANY($9::uuid[])
		  AND (CASE WHEN $6::int = $7::int THEN mat.is_match WHEN $8::boolean THEN ` + branchExists + ` ELSE (mat.is_match OR ` + branchExists + `) END)`

	tenantID, projectID, memberID, admin := plan.access.caller.Subject.TenantID(), plan.access.projectID, plan.access.memberID(), plan.access.admin
	maxLevel := len(plan.layers) - 1
	var (
		rows *sql.Rows
		err  error
	)
	if position.ID == "" {
		switch order.sort {
		case recordQueryCreatedAsc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` ORDER BY array_position($9::uuid[], edge.owner_id), r.created_at ASC, r.id ASC LIMIT $10`,
				tenantID, projectID, memberID, admin, levelsJSON, level, maxLevel, plan.hideEmpty, parents, limit)
		case recordQueryTitleAsc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` ORDER BY array_position($9::uuid[], edge.owner_id), lower(r.title) COLLATE "C" ASC, r.id ASC LIMIT $10`,
				tenantID, projectID, memberID, admin, levelsJSON, level, maxLevel, plan.hideEmpty, parents, limit)
		case recordQueryTitleDesc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` ORDER BY array_position($9::uuid[], edge.owner_id), lower(r.title) COLLATE "C" DESC, r.id DESC LIMIT $10`,
				tenantID, projectID, memberID, admin, levelsJSON, level, maxLevel, plan.hideEmpty, parents, limit)
		default:
			rows, err = plan.access.tx.QueryContext(ctx, base+` ORDER BY array_position($9::uuid[], edge.owner_id), r.created_at DESC, r.id DESC LIMIT $10`,
				tenantID, projectID, memberID, admin, levelsJSON, level, maxLevel, plan.hideEmpty, parents, limit)
		}
	} else {
		switch order.sort {
		case recordQueryCreatedAsc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` AND (r.created_at, r.id) > ($10::timestamptz, $11::uuid) ORDER BY array_position($9::uuid[], edge.owner_id), r.created_at ASC, r.id ASC LIMIT $12`,
				tenantID, projectID, memberID, admin, levelsJSON, level, maxLevel, plan.hideEmpty, parents, *position.At, position.ID, limit)
		case recordQueryTitleAsc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` AND (lower(r.title) COLLATE "C", r.id) > ($10::text COLLATE "C", $11::uuid) ORDER BY array_position($9::uuid[], edge.owner_id), lower(r.title) COLLATE "C" ASC, r.id ASC LIMIT $12`,
				tenantID, projectID, memberID, admin, levelsJSON, level, maxLevel, plan.hideEmpty, parents, *position.Title, position.ID, limit)
		case recordQueryTitleDesc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` AND (lower(r.title) COLLATE "C", r.id) < ($10::text COLLATE "C", $11::uuid) ORDER BY array_position($9::uuid[], edge.owner_id), lower(r.title) COLLATE "C" DESC, r.id DESC LIMIT $12`,
				tenantID, projectID, memberID, admin, levelsJSON, level, maxLevel, plan.hideEmpty, parents, *position.Title, position.ID, limit)
		default:
			rows, err = plan.access.tx.QueryContext(ctx, base+` AND (r.created_at, r.id) < ($10::timestamptz, $11::uuid) ORDER BY array_position($9::uuid[], edge.owner_id), r.created_at DESC, r.id DESC LIMIT $12`,
				tenantID, projectID, memberID, admin, levelsJSON, level, maxLevel, plan.hideEmpty, parents, *position.At, position.ID, limit)
		}
	}
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, scanTreePick)
}

func (plan *treePlan) summaries(ctx context.Context, level int, parents []string) ([]treeSummary, error) {
	if plan.canUseFastPath(level) {
		return plan.summariesFastChild(ctx, level, parents)
	}
	return plan.summariesFilteredChild(ctx, level, parents)
}

func (plan *treePlan) summariesFastChild(ctx context.Context, level int, parents []string) ([]treeSummary, error) {
	layer := plan.layers[level]
	tenantID, projectID, typeID := plan.access.caller.Subject.TenantID(), plan.access.projectID, layer.definition.TypeID
	var (
		rows *sql.Rows
		err  error
	)
	if layer.definition.Kind == projectHierarchyTreeLevelTask {
		if plan.access.admin {
			lifecycle := authzsql.RecordLifecycle(authzsql.Table("r"), authzsql.Active)
			rows, err = plan.access.tx.QueryContext(ctx, `SELECT edge.owner_id, count(*), count(*) FROM `+sqlRecordSeekTask+
				` WHERE r.tenant_id = $1 AND r.project_id = $2 AND `+lifecycle+` AND r.type_id = $3
				  AND (edge.tenant_id,edge.project_id)=($1,$2) AND edge.owner_id = ANY($4::uuid[]) GROUP BY edge.owner_id`,
				tenantID, projectID, typeID, parents)
		} else {
			visible := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Ref("false"), authzsql.Active)
			rows, err = plan.access.tx.QueryContext(ctx, `SELECT edge.owner_id, count(*), count(*) FROM `+sqlRecordSeekTask+
				` WHERE r.tenant_id = $1 AND r.project_id = $2 AND `+visible+` AND r.type_id = $4
				  AND (edge.tenant_id,edge.project_id)=($1,$2) AND edge.owner_id = ANY($5::uuid[]) GROUP BY edge.owner_id`,
				tenantID, projectID, plan.access.memberID(), typeID, parents)
		}
	} else {
		if plan.access.admin {
			lifecycle := authzsql.RecordLifecycle(authzsql.Table("r"), authzsql.Active)
			rows, err = plan.access.tx.QueryContext(ctx, `SELECT edge.source_id, count(*), count(*) FROM `+sqlRecordSeekHierarchy+
				` WHERE r.tenant_id = $1 AND r.project_id = $2 AND `+lifecycle+` AND r.type_id = $3
				  AND (edge.tenant_id,edge.project_id)=($1,$2) AND edge.source_id = ANY($4::uuid[]) AND edge.hierarchy AND edge.relation_id COLLATE "C" = $5
				GROUP BY edge.source_id`,
				tenantID, projectID, typeID, parents, layer.definition.RelationID)
		} else {
			visible := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Ref("false"), authzsql.Active)
			rows, err = plan.access.tx.QueryContext(ctx, `SELECT edge.source_id, count(*), count(*) FROM `+sqlRecordSeekHierarchy+
				` WHERE r.tenant_id = $1 AND r.project_id = $2 AND `+visible+` AND r.type_id = $4
				  AND (edge.tenant_id,edge.project_id)=($1,$2) AND edge.source_id = ANY($5::uuid[]) AND edge.hierarchy AND edge.relation_id COLLATE "C" = $6
				GROUP BY edge.source_id`,
				tenantID, projectID, plan.access.memberID(), typeID, parents, layer.definition.RelationID)
		}
	}
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, scanTreeSummary)
}

func (plan *treePlan) summariesFilteredChild(ctx context.Context, level int, parents []string) ([]treeSummary, error) {
	levelsJSON, err := plan.marshalLevelsJSON()
	if err != nil {
		return nil, err
	}
	visibleR := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Param(4), authzsql.Active)
	visibleNR := authzsql.RowVisible(authzsql.Table("nr"), authzsql.Param(3), authzsql.Param(4), authzsql.Active)
	searchReadR := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("search_field"), authzsql.Param(3), authzsql.Param(4))
	filterReadR := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("filter_field"), authzsql.Param(3), authzsql.Param(4))
	searchReadNR := authzsql.FieldReadable(authzsql.Table("nr"), authzsql.Table("search_field"), authzsql.Param(3), authzsql.Param(4))
	filterReadNR := authzsql.FieldReadable(authzsql.Table("nr"), authzsql.Table("filter_field"), authzsql.Param(3), authzsql.Param(4))

	matchesR := sqlMatchesRPrefix +
		sqlSearchRPrefix + `($5::jsonb -> $6::int)` + sqlSearchRMid + searchReadR + sqlSearchRSuffix +
		sqlMatchesRMid +
		sqlFilterNodesCTEPrefix + `COALESCE(($5::jsonb -> $6::int)->'filterNodes', '[]'::jsonb)` +
		sqlFilterLeafRPrefix + filterReadR + sqlFilterLeafRBody + sqlFilterNodesRollupSuffix +
		sqlMatchesRSuffix

	matchesNR := sqlMatchesNRPrefix +
		sqlSearchNRPrefix + searchReadNR + sqlSearchNRSuffix +
		sqlMatchesNRMid +
		sqlFilterNodesCTEPrefix + `COALESCE(lvl_spec.spec->'filterNodes', '[]'::jsonb)` +
		sqlFilterLeafNRPrefix + filterReadNR + sqlFilterLeafNRBody + sqlFilterNodesRollupSuffix +
		sqlMatchesNRSuffix

	branchExists := sqlBranchBasePrefix + matchesNR + sqlBranchBaseMid + visibleNR +
		sqlBranchRecPrefix + matchesNR + sqlBranchRecMid + visibleNR + sqlBranchSuffix

	tenantID, projectID, memberID, admin := plan.access.caller.Subject.TenantID(), plan.access.projectID, plan.access.memberID(), plan.access.admin
	maxLevel := len(plan.layers) - 1
	layer := plan.layers[level]
	var rows *sql.Rows
	if layer.definition.Kind == projectHierarchyTreeLevelTask {
		query := `SELECT edge.owner_id, count(*) FILTER (WHERE mat.is_match), count(*) FILTER (WHERE kp.is_kept)
			FROM ` + sqlRecordSeekTask + `
			CROSS JOIN LATERAL (SELECT COALESCE(` + matchesR + `, false) AS is_match) mat
			CROSS JOIN LATERAL (SELECT CASE WHEN $6::int = $7::int THEN mat.is_match WHEN $8::boolean THEN ` + branchExists + ` ELSE (mat.is_match OR ` + branchExists + `) END AS is_kept) kp
			WHERE r.tenant_id = $1 AND r.project_id = $2 AND ` + visibleR + `
			  AND r.type_id = (($5::jsonb -> $6::int)->>'typeId')
			  AND (edge.tenant_id,edge.project_id)=($1,$2) AND edge.owner_id = ANY($9::uuid[])
			GROUP BY edge.owner_id`
		rows, err = plan.access.tx.QueryContext(ctx, query, tenantID, projectID, memberID, admin, levelsJSON, level, maxLevel, plan.hideEmpty, parents)
	} else {
		query := `SELECT edge.source_id, count(*) FILTER (WHERE mat.is_match), count(*) FILTER (WHERE kp.is_kept)
			FROM ` + sqlRecordSeekHierarchy + `
			CROSS JOIN LATERAL (SELECT COALESCE(` + matchesR + `, false) AS is_match) mat
			CROSS JOIN LATERAL (SELECT CASE WHEN $6::int = $7::int THEN mat.is_match WHEN $8::boolean THEN ` + branchExists + ` ELSE (mat.is_match OR ` + branchExists + `) END AS is_kept) kp
			WHERE r.tenant_id = $1 AND r.project_id = $2 AND ` + visibleR + `
			  AND r.type_id = (($5::jsonb -> $6::int)->>'typeId')
			  AND (edge.tenant_id,edge.project_id)=($1,$2) AND edge.source_id = ANY($9::uuid[]) AND edge.hierarchy AND edge.relation_id COLLATE "C" = $10
			GROUP BY edge.source_id`
		rows, err = plan.access.tx.QueryContext(ctx, query, tenantID, projectID, memberID, admin, levelsJSON, level, maxLevel, plan.hideEmpty, parents, layer.definition.RelationID)
	}
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, scanTreeSummary)
}

func (plan *treePlan) rootOf(ctx context.Context, id string, level int) (string, error) {
	if err := plan.requireScopedTreeRecordUnfiltered(ctx, id, level); err != nil {
		return "", err
	}
	tenantID, projectID, memberID, admin := plan.access.caller.Subject.TenantID(), plan.access.projectID, plan.access.memberID(), plan.access.admin
	visible := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Param(4), authzsql.Active)
	for level > 0 {
		layer := plan.layers[level]
		parentTypeID := plan.layers[level-1].definition.TypeID
		var err error
		if layer.definition.Kind == projectHierarchyTreeLevelTask {
			err = plan.access.tx.QueryRowContext(ctx, `SELECT r.id FROM tasks edge
				JOIN records r ON (r.tenant_id,r.project_id,r.id)=(edge.tenant_id,edge.project_id,edge.owner_id)
				WHERE edge.id = $5::uuid AND r.tenant_id = $1 AND r.project_id = $2 AND `+visible+` AND r.type_id = $6`,
				tenantID, projectID, memberID, admin, id, parentTypeID).Scan(&id)
		} else {
			err = plan.access.tx.QueryRowContext(ctx, `SELECT r.id FROM record_links edge
				JOIN records r ON (r.tenant_id,r.project_id,r.id)=(edge.tenant_id,edge.project_id,edge.source_id)
				WHERE edge.target_id = $5::uuid AND edge.hierarchy AND edge.relation_id COLLATE "C" = $6
				  AND r.tenant_id = $1 AND r.project_id = $2 AND `+visible+` AND r.type_id = $7`,
				tenantID, projectID, memberID, admin, id, layer.definition.RelationID, parentTypeID).Scan(&id)
		}
		if errors.Is(err, sql.ErrNoRows) {
			return "", invisibleRecord()
		}
		if err != nil {
			return "", err
		}
		level--
	}
	return id, plan.requireScopedTreeRecordUnfiltered(ctx, id, 0)
}

func (plan *treePlan) requireScopedTreeRecordUnfiltered(ctx context.Context, id string, level int) error {
	if level == 0 && plan.anchorID != "" && id != plan.anchorID {
		return invisibleRecord()
	}
	tenantID, projectID, memberID, admin := plan.access.caller.Subject.TenantID(), plan.access.projectID, plan.access.memberID(), plan.access.admin
	typeID := plan.layers[level].definition.TypeID
	var visible bool
	var err error
	if level == 0 && plan.repeatedRoot {
		rootRulesJSON, marshalErr := plan.marshalRootRulesJSON()
		if marshalErr != nil {
			return marshalErr
		}
		visibleR := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Param(4), authzsql.Active)
		visiblePR := authzsql.RowVisible(authzsql.Table("pr"), authzsql.Param(3), authzsql.Param(4), authzsql.Active)
		scopeRoots := sqlScopeRootsPrefix + visiblePR + sqlScopeRootsMid + visiblePR + sqlScopeRootsSuffix
		err = plan.access.tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM records r
			WHERE r.tenant_id = $1 AND r.project_id = $2 AND `+visibleR+`
			  AND r.type_id = $5 AND r.id = $6::uuid AND $7::boolean AND $8::boolean AND `+scopeRoots+`)`,
			tenantID, projectID, memberID, admin, typeID, id, true, true, rootRulesJSON).Scan(&visible)
	} else if admin {
		lifecycle := authzsql.RecordLifecycle(authzsql.Table("r"), authzsql.Active)
		err = plan.access.tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM records r
			WHERE r.tenant_id = $1 AND r.project_id = $2 AND `+lifecycle+` AND r.type_id = $3 AND r.id = $4::uuid)`,
			tenantID, projectID, typeID, id).Scan(&visible)
	} else {
		rowVis := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Ref("false"), authzsql.Active)
		err = plan.access.tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM records r
			WHERE r.tenant_id = $1 AND r.project_id = $2 AND `+rowVis+` AND r.type_id = $4 AND r.id = $5::uuid)`,
			tenantID, projectID, memberID, typeID, id).Scan(&visible)
	}
	if err != nil {
		return err
	}
	if !visible {
		return invisibleRecord()
	}
	return nil
}

func (plan *treePlan) requireExpandedParent(ctx context.Context, id string, level int, rootID string) error {
	if level > 0 && plan.repeatedRoot {
		if err := plan.requireRecordMatchesLevel(ctx, rootID, 0); err != nil {
			return err
		}
	}
	if plan.canUseFastPath(level) {
		return plan.requireScopedTreeRecordUnfiltered(ctx, id, level)
	}
	return plan.requireScopedTreeRecordFiltered(ctx, id, level)
}

func (plan *treePlan) requireRecordMatchesLevel(ctx context.Context, id string, level int) error {
	levelsJSON, err := plan.marshalLevelsJSON()
	if err != nil {
		return err
	}
	visibleR := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Param(4), authzsql.Active)
	searchReadR := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("search_field"), authzsql.Param(3), authzsql.Param(4))
	filterReadR := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("filter_field"), authzsql.Param(3), authzsql.Param(4))
	matchesR := sqlMatchesRPrefix +
		sqlSearchRPrefix + `($5::jsonb -> $6::int)` + sqlSearchRMid + searchReadR + sqlSearchRSuffix +
		sqlMatchesRMid +
		sqlFilterNodesCTEPrefix + `COALESCE(($5::jsonb -> $6::int)->'filterNodes', '[]'::jsonb)` +
		sqlFilterLeafRPrefix + filterReadR + sqlFilterLeafRBody + sqlFilterNodesRollupSuffix +
		sqlMatchesRSuffix

	var ok bool
	err = plan.access.tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM records r
		WHERE r.tenant_id = $1 AND r.project_id = $2 AND `+visibleR+`
		  AND r.type_id = (($5::jsonb -> $6::int)->>'typeId')
		  AND r.id = $7::uuid AND COALESCE(`+matchesR+`, false))`,
		plan.access.caller.Subject.TenantID(), plan.access.projectID, plan.access.memberID(), plan.access.admin, levelsJSON, level, id).Scan(&ok)
	if err != nil {
		return err
	}
	if !ok {
		return invisibleRecord()
	}
	return nil
}

func (plan *treePlan) requireScopedTreeRecordFiltered(ctx context.Context, id string, level int) error {
	levelsJSON, err := plan.marshalLevelsJSON()
	if err != nil {
		return err
	}
	rootRulesJSON := "[]"
	if level == 0 && plan.repeatedRoot {
		rootRulesJSON, err = plan.marshalRootRulesJSON()
		if err != nil {
			return err
		}
	}
	visibleR := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Param(4), authzsql.Active)
	visibleNR := authzsql.RowVisible(authzsql.Table("nr"), authzsql.Param(3), authzsql.Param(4), authzsql.Active)
	visiblePR := authzsql.RowVisible(authzsql.Table("pr"), authzsql.Param(3), authzsql.Param(4), authzsql.Active)
	searchReadR := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("search_field"), authzsql.Param(3), authzsql.Param(4))
	filterReadR := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("filter_field"), authzsql.Param(3), authzsql.Param(4))
	searchReadNR := authzsql.FieldReadable(authzsql.Table("nr"), authzsql.Table("search_field"), authzsql.Param(3), authzsql.Param(4))
	filterReadNR := authzsql.FieldReadable(authzsql.Table("nr"), authzsql.Table("filter_field"), authzsql.Param(3), authzsql.Param(4))

	matchesR := sqlMatchesRPrefix +
		sqlSearchRPrefix + `($5::jsonb -> $6::int)` + sqlSearchRMid + searchReadR + sqlSearchRSuffix +
		sqlMatchesRMid +
		sqlFilterNodesCTEPrefix + `COALESCE(($5::jsonb -> $6::int)->'filterNodes', '[]'::jsonb)` +
		sqlFilterLeafRPrefix + filterReadR + sqlFilterLeafRBody + sqlFilterNodesRollupSuffix +
		sqlMatchesRSuffix

	matchesNR := sqlMatchesNRPrefix +
		sqlSearchNRPrefix + searchReadNR + sqlSearchNRSuffix +
		sqlMatchesNRMid +
		sqlFilterNodesCTEPrefix + `COALESCE(lvl_spec.spec->'filterNodes', '[]'::jsonb)` +
		sqlFilterLeafNRPrefix + filterReadNR + sqlFilterLeafNRBody + sqlFilterNodesRollupSuffix +
		sqlMatchesNRSuffix

	branchExists := sqlBranchBasePrefix + matchesNR + sqlBranchBaseMid + visibleNR +
		sqlBranchRecPrefix + matchesNR + sqlBranchRecMid + visibleNR + sqlBranchSuffix

	scopeRoots := sqlScopeRootsPrefix + visiblePR + sqlScopeRootsMid + visiblePR + sqlScopeRootsSuffix

	ownRequired := level == 0 && plan.repeatedRoot
	var visible bool
	query := `SELECT EXISTS(
		SELECT 1 FROM records r
		CROSS JOIN LATERAL (SELECT COALESCE(` + matchesR + `, false) AS is_match) mat
		WHERE r.tenant_id = $1 AND r.project_id = $2 AND ` + visibleR + `
		  AND r.type_id = (($5::jsonb -> $6::int)->>'typeId')
		  AND r.id = $11::uuid
		  AND ` + scopeRoots + `
		  AND (NOT $10::boolean OR mat.is_match)
		  AND (CASE WHEN $6::int = $7::int THEN mat.is_match WHEN $8::boolean THEN ` + branchExists + ` ELSE (mat.is_match OR ` + branchExists + `) END)
	)`
	err = plan.access.tx.QueryRowContext(ctx, query,
		plan.access.caller.Subject.TenantID(), plan.access.projectID, plan.access.memberID(), plan.access.admin,
		levelsJSON, level, len(plan.layers)-1, plan.hideEmpty, rootRulesJSON, ownRequired, id).Scan(&visible)
	if err != nil {
		return err
	}
	if !visible {
		return invisibleRecord()
	}
	return nil
}

func (plan *treePlan) formulaCandidateIDs(ctx context.Context, level int, parents []string) ([]string, error) {
	tenantID, projectID, memberID, admin := plan.access.caller.Subject.TenantID(), plan.access.projectID, plan.access.memberID(), plan.access.admin
	layer := plan.layers[level]
	limit := maxFormulaQueryCandidates + 1
	var (
		rows *sql.Rows
		err  error
	)
	if level == 0 {
		rootRulesJSON, marshalErr := plan.marshalRootRulesJSON()
		if marshalErr != nil {
			return nil, marshalErr
		}
		visibleR := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Param(4), authzsql.Active)
		visiblePR := authzsql.RowVisible(authzsql.Table("pr"), authzsql.Param(3), authzsql.Param(4), authzsql.Active)
		scopeRoots := sqlScopeRootsPrefix + visiblePR + sqlScopeRootsMid + visiblePR + sqlScopeRootsSuffix
		rows, err = plan.access.tx.QueryContext(ctx, `SELECT r.id FROM records r
			WHERE r.tenant_id = $1 AND r.project_id = $2 AND `+visibleR+`
			  AND r.type_id = $5 AND $6::boolean AND $7::boolean AND $8::boolean AND `+scopeRoots+` LIMIT $10`,
			tenantID, projectID, memberID, admin, layer.definition.TypeID, true, true, true, rootRulesJSON, limit)
	} else if layer.definition.Kind == projectHierarchyTreeLevelTask {
		visibleR := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Param(4), authzsql.Active)
		rows, err = plan.access.tx.QueryContext(ctx, `SELECT r.id FROM `+sqlRecordSeekTask+`
			WHERE r.tenant_id = $1 AND r.project_id = $2 AND `+visibleR+`
			  AND r.type_id = $5 AND (edge.tenant_id,edge.project_id)=($1,$2) AND edge.owner_id = ANY($6::uuid[]) LIMIT $7`,
			tenantID, projectID, memberID, admin, layer.definition.TypeID, parents, limit)
	} else {
		visibleR := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Param(4), authzsql.Active)
		rows, err = plan.access.tx.QueryContext(ctx, `SELECT r.id FROM `+sqlRecordSeekHierarchy+`
			WHERE r.tenant_id = $1 AND r.project_id = $2 AND `+visibleR+`
			  AND r.type_id = $5 AND (edge.tenant_id,edge.project_id)=($1,$2) AND edge.source_id = ANY($6::uuid[])
			  AND edge.hierarchy AND edge.relation_id COLLATE "C" = $7 LIMIT $8`,
			tenantID, projectID, memberID, admin, layer.definition.TypeID, parents, layer.definition.RelationID, limit)
	}
	if err != nil {
		return nil, err
	}
	ids, err := platformdb.ScanRows(rows, scanString)
	if err == nil && len(ids) > maxFormulaQueryCandidates {
		return nil, formulaQueryLimit()
	}
	return ids, err
}

func (plan *treePlan) formulaCandidateRecordIDsSQL(ctx context.Context, candidateSpec treeLevelSpec, candidateIDs []string) ([]string, error) {
	specsJSON, err := json.Marshal([]treeLevelSpec{candidateSpec})
	if err != nil {
		return nil, err
	}
	visibleR := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Param(4), authzsql.Active)
	searchReadR := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("search_field"), authzsql.Param(3), authzsql.Param(4))
	filterReadR := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("filter_field"), authzsql.Param(3), authzsql.Param(4))
	matchesR := sqlMatchesRPrefix +
		sqlSearchRPrefix + `($5::jsonb -> $6::int)` + sqlSearchRMid + searchReadR + sqlSearchRSuffix +
		sqlMatchesRMid +
		sqlFilterNodesCTEPrefix + `COALESCE(($5::jsonb -> $6::int)->'filterNodes', '[]'::jsonb)` +
		sqlFilterLeafRPrefix + filterReadR + sqlFilterLeafRBody + sqlFilterNodesRollupSuffix +
		sqlMatchesRSuffix

	rows, err := plan.access.tx.QueryContext(ctx, `SELECT r.id FROM records r
		WHERE r.tenant_id = $1 AND r.project_id = $2 AND `+visibleR+`
		  AND r.type_id = (($5::jsonb -> $6::int)->>'typeId')
		  AND r.id = ANY($7::uuid[])
		  AND COALESCE(`+matchesR+`, false)
		ORDER BY r.id LIMIT $8`,
		plan.access.caller.Subject.TenantID(), plan.access.projectID, plan.access.memberID(), plan.access.admin,
		string(specsJSON), 0, candidateIDs, maxFormulaQueryCandidates+1)
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, scanString)
}

func (plan *treePlan) formulaRankedRecordIDsSQL(ctx context.Context, fplan *formulaLayerPlan, operands string, order recordQueryOrder) ([]string, error) {
	computedJSON, err := json.Marshal(sliceOrEmpty(fplan.computed))
	if err != nil {
		return nil, err
	}
	visibleR := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Param(4), authzsql.Active)
	filterReadR := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("filter_field"), authzsql.Param(3), authzsql.Param(4))
	computedFilter := sqlFilterNodesCTEPrefix + `$7::jsonb` +
		sqlFilterLeafComputedPrefix + filterReadR + sqlFilterLeafComputedBody + sqlFilterNodesRollupSuffix

	base := `SELECT r.id FROM records r
		JOIN jsonb_to_recordset($5::jsonb) AS computed(id uuid, "values" jsonb) ON r.id = computed.id
		WHERE r.tenant_id = $1 AND r.project_id = $2 AND ` + visibleR + `
		  AND (NOT $6::boolean OR ` + computedFilter + `)`

	tenantID, projectID, memberID, admin := plan.access.caller.Subject.TenantID(), plan.access.projectID, plan.access.memberID(), plan.access.admin
	var rows *sql.Rows
	if sort := fplan.sort; sort != nil {
		kind := fplan.fields[sort.FieldID].Kind
		switch {
		case kind == "number" && sort.Direction == "desc":
			rows, err = plan.access.tx.QueryContext(ctx, base+` ORDER BY (computed.values->>$8::text)::numeric DESC NULLS LAST, r.id ASC`,
				tenantID, projectID, memberID, admin, operands, fplan.hasComputed, string(computedJSON), sort.FieldID)
		case kind == "number":
			rows, err = plan.access.tx.QueryContext(ctx, base+` ORDER BY (computed.values->>$8::text)::numeric ASC NULLS LAST, r.id ASC`,
				tenantID, projectID, memberID, admin, operands, fplan.hasComputed, string(computedJSON), sort.FieldID)
		case kind == "boolean" && sort.Direction == "desc":
			rows, err = plan.access.tx.QueryContext(ctx, base+` ORDER BY (computed.values->>$8::text)::boolean DESC NULLS LAST, r.id ASC`,
				tenantID, projectID, memberID, admin, operands, fplan.hasComputed, string(computedJSON), sort.FieldID)
		case kind == "boolean":
			rows, err = plan.access.tx.QueryContext(ctx, base+` ORDER BY (computed.values->>$8::text)::boolean ASC NULLS LAST, r.id ASC`,
				tenantID, projectID, memberID, admin, operands, fplan.hasComputed, string(computedJSON), sort.FieldID)
		case sort.Direction == "desc":
			rows, err = plan.access.tx.QueryContext(ctx, base+` ORDER BY (computed.values->>$8::text) COLLATE "C" DESC NULLS LAST, r.id ASC`,
				tenantID, projectID, memberID, admin, operands, fplan.hasComputed, string(computedJSON), sort.FieldID)
		default:
			rows, err = plan.access.tx.QueryContext(ctx, base+` ORDER BY (computed.values->>$8::text) COLLATE "C" ASC NULLS LAST, r.id ASC`,
				tenantID, projectID, memberID, admin, operands, fplan.hasComputed, string(computedJSON), sort.FieldID)
		}
	} else {
		switch order.sort {
		case recordQueryCreatedAsc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` ORDER BY r.created_at ASC, r.id ASC`,
				tenantID, projectID, memberID, admin, operands, fplan.hasComputed, string(computedJSON))
		case recordQueryTitleAsc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` ORDER BY lower(r.title) COLLATE "C" ASC, r.id ASC`,
				tenantID, projectID, memberID, admin, operands, fplan.hasComputed, string(computedJSON))
		case recordQueryTitleDesc:
			rows, err = plan.access.tx.QueryContext(ctx, base+` ORDER BY lower(r.title) COLLATE "C" DESC, r.id DESC`,
				tenantID, projectID, memberID, admin, operands, fplan.hasComputed, string(computedJSON))
		default:
			rows, err = plan.access.tx.QueryContext(ctx, base+` ORDER BY r.created_at DESC, r.id DESC`,
				tenantID, projectID, memberID, admin, operands, fplan.hasComputed, string(computedJSON))
		}
	}
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, scanString)
}

func (plan *treePlan) prepareFormulaProjection(ctx context.Context, requested *[]string) (map[string][]fieldDef, []string, error) {
	if requested != nil && len(*requested) == 0 {
		return nil, nil, nil
	}
	kinds, err := plan.access.formulaFields(ctx)
	if err != nil {
		return nil, nil, err
	}
	eligible := make(map[string][]fieldDef)
	var typeIDs []string
	for id, fields := range kinds {
		if requested == nil || slices.ContainsFunc(fields, func(field fieldDef) bool {
			return field.Kind == formulaFieldKind && slices.Contains(*requested, field.ID)
		}) {
			eligible[id] = fields
			typeIDs = append(typeIDs, id)
		}
	}
	slices.Sort(typeIDs)
	return eligible, typeIDs, nil
}

func (plan *treePlan) readProjectedRows(ctx context.Context, ids []string, requested *[]string, overrideDeps *[]string, includeProjectMetadata bool) ([]projectedRecordRow, map[string][]fieldDef, error) {
	if len(ids) == 0 {
		return nil, nil, nil
	}
	eligible, formulaTypeIDs, err := plan.prepareFormulaProjection(ctx, requested)
	if err != nil {
		return nil, nil, err
	}
	valueFields := requested
	valueFormulaTypeIDs := formulaTypeIDs
	if overrideDeps != nil {
		valueFields = overrideDeps
		valueFormulaTypeIDs = nil
	}
	var rows *sql.Rows
	if includeProjectMetadata {
		rows, err = plan.queryProjectedRowsWithMetadata(ctx, ids, valueFields, valueFormulaTypeIDs, formulaTypeIDs)
	} else {
		rows, err = plan.queryProjectedRowsNoMetadata(ctx, ids, valueFields, formulaTypeIDs)
	}
	if err != nil {
		return nil, nil, err
	}
	scanned, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (projectedRecordRow, error) {
		return scanProjectedRecordRow(row, includeProjectMetadata)
	})
	return scanned, eligible, err
}

func (plan *treePlan) queryProjectedRowsWithMetadata(ctx context.Context, ids []string, valueFields *[]string, valueFormulaTypeIDs, formulaTypeIDs []string) (*sql.Rows, error) {
	tenantID, projectID := plan.access.caller.Subject.TenantID(), plan.access.projectID
	hasFormulas := len(formulaTypeIDs) != 0
	if plan.access.admin {
		lifecycle := authzsql.RecordLifecycle(authzsql.Table("r"), authzsql.Active)
		cte := `WITH selected AS MATERIALIZED (
			SELECT r.tenant_id, r.project_id, r.id, r.type_id, r.title, r.status, r.attributes, r.created_at, r.business_line_id,
				r.number_series_id, r.record_number, r.flow_key, r.flow_config_revision
			FROM records r WHERE r.tenant_id = $1 AND r.project_id = $2 AND ` + lifecycle + ` AND r.id = ANY($3::uuid[])
			ORDER BY r.created_at DESC, r.id DESC
		)` + sqlWorkflowDefinitionCTE
		tail := `, ` + sqlRecordAssigneesAgg + `, COALESCE(r.business_line_id, ''), ` + sqlRecordDisplayCode + `, ` + sqlHasNewWorkflowVersion + ` FROM selected r ORDER BY r.created_at DESC, r.id DESC`
		if valueFields != nil && len(*valueFields) == 0 && !hasFormulas {
			return plan.access.tx.QueryContext(ctx, cte+` SELECT r.id, r.type_id, r.title, r.status, r.created_at, '', '{}'::jsonb, '[]'::jsonb`+tail,
				tenantID, projectID, ids)
		}
		if !hasFormulas {
			if valueFields == nil {
				return plan.access.tx.QueryContext(ctx, cte+` SELECT r.id, r.type_id, r.title, r.status, r.created_at, '',
					COALESCE((SELECT jsonb_object_agg(field.id, r.attributes->field.id) FROM field_defs field
						WHERE (field.tenant_id, field.project_id, field.type_id) = (r.tenant_id, r.project_id, r.type_id)
						  AND field.kind <> 'formula' AND r.attributes ? field.id), '{}'::jsonb), '[]'::jsonb`+tail,
					tenantID, projectID, ids)
			}
			return plan.access.tx.QueryContext(ctx, cte+` SELECT r.id, r.type_id, r.title, r.status, r.created_at, '',
				COALESCE((SELECT jsonb_object_agg(field.id, r.attributes->field.id) FROM field_defs field
					WHERE (field.tenant_id, field.project_id, field.type_id) = (r.tenant_id, r.project_id, r.type_id)
					  AND field.kind <> 'formula' AND r.attributes ? field.id AND field.id = ANY($4::text[])), '{}'::jsonb), '[]'::jsonb`+tail,
				tenantID, projectID, ids, *valueFields)
		}
		readable := `CASE WHEN r.type_id = ANY($4::text[]) THEN COALESCE((SELECT jsonb_agg(field.id)
			FROM field_defs field WHERE (field.tenant_id, field.project_id, field.type_id) = (r.tenant_id, r.project_id, r.type_id)), '[]'::jsonb) ELSE '[]'::jsonb END`
		if valueFields == nil {
			return plan.access.tx.QueryContext(ctx, cte+` SELECT r.id, r.type_id, r.title, r.status, r.created_at, '',
				COALESCE((SELECT jsonb_object_agg(field.id, r.attributes->field.id) FROM field_defs field
					WHERE (field.tenant_id, field.project_id, field.type_id) = (r.tenant_id, r.project_id, r.type_id)
					  AND field.kind <> 'formula' AND r.attributes ? field.id), '{}'::jsonb), `+readable+tail,
				tenantID, projectID, ids, formulaTypeIDs)
		}
		return plan.access.tx.QueryContext(ctx, cte+` SELECT r.id, r.type_id, r.title, r.status, r.created_at, '',
			COALESCE((SELECT jsonb_object_agg(field.id, r.attributes->field.id) FROM field_defs field
				WHERE (field.tenant_id, field.project_id, field.type_id) = (r.tenant_id, r.project_id, r.type_id)
				  AND field.kind <> 'formula' AND r.attributes ? field.id AND (field.id = ANY($5::text[]) OR r.type_id = ANY($6::text[]))), '{}'::jsonb), `+readable+tail,
			tenantID, projectID, ids, formulaTypeIDs, *valueFields, sliceOrEmpty(valueFormulaTypeIDs))
	}

	memberID := plan.access.memberID()
	visible := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Ref("false"), authzsql.Active)
	fieldRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("field"), authzsql.Param(3), authzsql.Ref("false"))
	cte := `WITH selected AS MATERIALIZED (
		SELECT r.tenant_id, r.project_id, r.id, r.type_id, r.title, r.status, r.attributes, r.created_at, r.business_line_id,
			r.number_series_id, r.record_number, r.flow_key, r.flow_config_revision
		FROM records r WHERE r.tenant_id = $1 AND r.project_id = $2 AND ` + visible + ` AND r.id = ANY($4::uuid[])
		ORDER BY r.created_at DESC, r.id DESC
	)` + sqlWorkflowDefinitionCTE
	tail := `, ` + sqlRecordAssigneesAgg + `, COALESCE(r.business_line_id, ''), ` + sqlRecordDisplayCode + `, ` + sqlHasNewWorkflowVersion + ` FROM selected r ORDER BY r.created_at DESC, r.id DESC`
	if valueFields != nil && len(*valueFields) == 0 && !hasFormulas {
		return plan.access.tx.QueryContext(ctx, cte+` SELECT r.id, r.type_id, r.title, r.status, r.created_at, '', '{}'::jsonb, '[]'::jsonb`+tail,
			tenantID, projectID, memberID, ids)
	}
	if !hasFormulas {
		if valueFields == nil {
			return plan.access.tx.QueryContext(ctx, cte+` SELECT r.id, r.type_id, r.title, r.status, r.created_at, '',
				COALESCE((SELECT jsonb_object_agg(field.id, r.attributes->field.id) FROM field_defs field
					WHERE (field.tenant_id, field.project_id, field.type_id) = (r.tenant_id, r.project_id, r.type_id)
					  AND field.kind <> 'formula' AND r.attributes ? field.id AND `+fieldRead+`), '{}'::jsonb), '[]'::jsonb`+tail,
				tenantID, projectID, memberID, ids)
		}
		return plan.access.tx.QueryContext(ctx, cte+` SELECT r.id, r.type_id, r.title, r.status, r.created_at, '',
			COALESCE((SELECT jsonb_object_agg(field.id, r.attributes->field.id) FROM field_defs field
				WHERE (field.tenant_id, field.project_id, field.type_id) = (r.tenant_id, r.project_id, r.type_id)
				  AND field.kind <> 'formula' AND r.attributes ? field.id AND `+fieldRead+` AND field.id = ANY($5::text[])), '{}'::jsonb), '[]'::jsonb`+tail,
			tenantID, projectID, memberID, ids, *valueFields)
	}
	readable := `CASE WHEN r.type_id = ANY($5::text[]) THEN COALESCE((SELECT jsonb_agg(field.id)
		FROM field_defs field WHERE (field.tenant_id, field.project_id, field.type_id) = (r.tenant_id, r.project_id, r.type_id)
		  AND ` + fieldRead + `), '[]'::jsonb) ELSE '[]'::jsonb END`
	if valueFields == nil {
		return plan.access.tx.QueryContext(ctx, cte+` SELECT r.id, r.type_id, r.title, r.status, r.created_at, '',
			COALESCE((SELECT jsonb_object_agg(field.id, r.attributes->field.id) FROM field_defs field
				WHERE (field.tenant_id, field.project_id, field.type_id) = (r.tenant_id, r.project_id, r.type_id)
				  AND field.kind <> 'formula' AND r.attributes ? field.id AND `+fieldRead+`), '{}'::jsonb), `+readable+tail,
			tenantID, projectID, memberID, ids, formulaTypeIDs)
	}
	return plan.access.tx.QueryContext(ctx, cte+` SELECT r.id, r.type_id, r.title, r.status, r.created_at, '',
		COALESCE((SELECT jsonb_object_agg(field.id, r.attributes->field.id) FROM field_defs field
			WHERE (field.tenant_id, field.project_id, field.type_id) = (r.tenant_id, r.project_id, r.type_id)
			  AND field.kind <> 'formula' AND r.attributes ? field.id AND `+fieldRead+` AND (field.id = ANY($6::text[]) OR r.type_id = ANY($7::text[]))), '{}'::jsonb), `+readable+tail,
		tenantID, projectID, memberID, ids, formulaTypeIDs, *valueFields, sliceOrEmpty(valueFormulaTypeIDs))
}

func (plan *treePlan) queryProjectedRowsNoMetadata(ctx context.Context, ids []string, depFields *[]string, formulaTypeIDs []string) (*sql.Rows, error) {
	tenantID, projectID, memberID, admin := plan.access.caller.Subject.TenantID(), plan.access.projectID, plan.access.memberID(), plan.access.admin
	visible := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Param(4), authzsql.Active)
	fieldRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("field"), authzsql.Param(3), authzsql.Param(4))
	cte := `WITH selected AS MATERIALIZED (
		SELECT r.tenant_id, r.project_id, r.id, r.type_id, r.title, r.status, r.attributes, r.created_at, r.business_line_id
		FROM records r WHERE r.tenant_id = $1 AND r.project_id = $2 AND ` + visible + ` AND r.id = ANY($5::uuid[])
		ORDER BY r.created_at DESC, r.id DESC
	)`
	readable := `CASE WHEN r.type_id = ANY($6::text[]) THEN COALESCE((SELECT jsonb_agg(field.id)
		FROM field_defs field WHERE (field.tenant_id, field.project_id, field.type_id) = (r.tenant_id, r.project_id, r.type_id)
		  AND ` + fieldRead + `), '[]'::jsonb) ELSE '[]'::jsonb END`
	tail := `, ` + sqlRecordAssigneesAgg + `, COALESCE(r.business_line_id, '') FROM selected r ORDER BY r.created_at DESC, r.id DESC`
	if depFields != nil && len(*depFields) == 0 {
		return plan.access.tx.QueryContext(ctx, cte+` SELECT r.id, r.type_id, r.title, r.status, r.created_at, '', '{}'::jsonb, `+readable+tail,
			tenantID, projectID, memberID, admin, ids, sliceOrEmpty(formulaTypeIDs))
	}
	if depFields == nil {
		return plan.access.tx.QueryContext(ctx, cte+` SELECT r.id, r.type_id, r.title, r.status, r.created_at, '',
			COALESCE((SELECT jsonb_object_agg(field.id, r.attributes->field.id) FROM field_defs field
				WHERE (field.tenant_id, field.project_id, field.type_id) = (r.tenant_id, r.project_id, r.type_id)
				  AND field.kind <> 'formula' AND r.attributes ? field.id AND `+fieldRead+`), '{}'::jsonb), `+readable+tail,
			tenantID, projectID, memberID, admin, ids, sliceOrEmpty(formulaTypeIDs))
	}
	return plan.access.tx.QueryContext(ctx, cte+` SELECT r.id, r.type_id, r.title, r.status, r.created_at, '',
		COALESCE((SELECT jsonb_object_agg(field.id, r.attributes->field.id) FROM field_defs field
			WHERE (field.tenant_id, field.project_id, field.type_id) = (r.tenant_id, r.project_id, r.type_id)
			  AND field.kind <> 'formula' AND r.attributes ? field.id AND `+fieldRead+` AND field.id = ANY($7::text[])), '{}'::jsonb), `+readable+tail,
		tenantID, projectID, memberID, admin, ids, sliceOrEmpty(formulaTypeIDs), *depFields)
}

func scanProjectedRecordRow(row platformdb.RowScanner, includeProjectMetadata bool) (projectedRecordRow, error) {
	var result projectedRecordRow
	var values, readable, assignees []byte
	targets := []any{
		&result.ID, &result.TypeID, &result.Title, &result.Status,
		&result.CreatedAt, &result.titleKey, &values, &readable, &assignees, &result.BusinessLineID,
	}
	if includeProjectMetadata {
		targets = append(targets, &result.DisplayCode, &result.HasNewWorkflowVersion)
	}
	if err := row.Scan(targets...); err != nil {
		return projectedRecordRow{}, err
	}
	if err := json.Unmarshal(values, &result.Values); err != nil {
		return projectedRecordRow{}, err
	}
	if result.Values == nil {
		result.Values = map[string]json.RawMessage{}
	}
	if err := json.Unmarshal(readable, &result.formulaReadable); err != nil {
		return projectedRecordRow{}, err
	}
	if err := json.Unmarshal(assignees, &result.AssigneeIDs); err != nil {
		return projectedRecordRow{}, err
	}
	if result.AssigneeIDs == nil {
		result.AssigneeIDs = []string{}
	}
	result.CreatedAt = result.CreatedAt.UTC()
	return result, nil
}

type workItemRevisionFacts struct {
	recordID           string
	headerGeneration   int64
	fields             json.RawMessage
	assigneeGeneration int64
	roles              json.RawMessage
}

func (facts workItemRevisionFacts) revision(access readAccess) (viewsquery.WorkItemRevision, error) {
	subject := access.caller.Subject
	appID, installationID := "", ""
	if subject.Kind() == authz.Installation {
		appID = subject.ApplicationID()
		installationID = subject.InstallationID()
	}
	encoded, err := json.Marshal(struct {
		Domain, TenantID, ProjectID, RecordID, MemberID, AppID, InstallationID string
		HeaderGeneration                                                       int64
		AssigneeGeneration                                                     int64
		Fields, Roles                                                          json.RawMessage
	}{
		Domain:             "work-item-mutation-v1",
		TenantID:           subject.TenantID(),
		ProjectID:          access.projectID,
		RecordID:           facts.recordID,
		MemberID:           access.memberID(),
		AppID:              appID,
		InstallationID:     installationID,
		HeaderGeneration:   facts.headerGeneration,
		AssigneeGeneration: facts.assigneeGeneration,
		Fields:             facts.fields,
		Roles:              facts.roles,
	})
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(encoded)
	return viewsquery.WorkItemRevision(hex.EncodeToString(digest[:])), nil
}

func (access readAccess) loadWorkItemRevisions(ctx context.Context, ids []string) (map[string]viewsquery.WorkItemRevision, error) {
	revisions := make(map[string]viewsquery.WorkItemRevision, len(ids))
	if len(ids) == 0 {
		return revisions, nil
	}
	fieldRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("field"), authzsql.Param(4), authzsql.Param(5))
	rowVis := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(4), authzsql.Param(5), authzsql.Active)
	query := `SELECT r.id, r.record_header_generation,
		COALESCE((SELECT jsonb_agg(jsonb_build_array(field.id, COALESCE(clock.generation,0)) ORDER BY field.id COLLATE "C")
			FROM field_defs field
			LEFT JOIN record_field_clocks clock ON (clock.tenant_id,clock.project_id,clock.record_id,clock.field_id)
				=(r.tenant_id,r.project_id,r.id,field.id)
			WHERE (field.tenant_id,field.project_id,field.type_id)=(r.tenant_id,r.project_id,r.type_id)
				AND field.kind<>'formula' AND ` + fieldRead + `), '[]'::jsonb),
		CASE WHEN $4::text<>'' THEN COALESCE(assignee_clock.generation,0) ELSE 0 END,
		CASE WHEN $4::text<>'' THEN COALESCE((
			SELECT jsonb_agg(jsonb_build_array(role.item->>'id',COALESCE(role_clock.generation,0)) ORDER BY (role.item->>'id') COLLATE "C")
			FROM jsonb_array_elements(COALESCE(NULLIF(pinned.snapshot->'roles','null'::jsonb),'[]'::jsonb)) AS role(item)
			LEFT JOIN record_assignment_clocks role_clock ON (role_clock.tenant_id,role_clock.project_id,role_clock.record_id,role_clock.role_id)
				=(r.tenant_id,r.project_id,r.id,role.item->>'id')
			WHERE NOT (COALESCE(r.inactive_role_ids,'[]'::jsonb) ? (role.item->>'id'))
		), '[]'::jsonb) ELSE '[]'::jsonb END
		FROM unnest($3::uuid[]) AS target(id)
		JOIN records r ON (r.tenant_id,r.project_id,r.id)=($1,$2,target.id)
		JOIN project_record_flows pinned ON (pinned.tenant_id,pinned.project_id,pinned.config_revision,pinned.type_id,pinned.flow_key)
			=(r.tenant_id,r.project_id,r.flow_config_revision,r.type_id,r.flow_key)
		LEFT JOIN record_assignment_clocks assignee_clock ON (assignee_clock.tenant_id,assignee_clock.project_id,assignee_clock.record_id,assignee_clock.role_id)
			=(r.tenant_id,r.project_id,r.id,'')
		WHERE ` + rowVis
	rows, err := access.tx.QueryContext(ctx, query, access.caller.Subject.TenantID(), access.projectID, ids, access.memberID(), access.admin)
	if err != nil {
		return nil, err
	}
	scanned, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (workItemRevisionFacts, error) {
		var facts workItemRevisionFacts
		err := row.Scan(&facts.recordID, &facts.headerGeneration, &facts.fields, &facts.assigneeGeneration, &facts.roles)
		return facts, err
	})
	if err != nil {
		return nil, err
	}
	for _, facts := range scanned {
		rev, err := facts.revision(access)
		if err != nil {
			return nil, err
		}
		revisions[facts.recordID] = rev
	}
	return revisions, nil
}
