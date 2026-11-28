package store

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

type recordQueryOrder struct {
	key        string
	direction  string
	comparison string
	title      bool
	tieKey     string
}

func recordQueryOrderFor(sort string, view SavedView) recordQueryOrder {
	if sort == "" {
		sort = recordQueryTitleAsc
		if view.Descending {
			sort = recordQueryTitleDesc
		}
	}
	order := recordQueryOrder{key: "r.created_at", direction: "ASC", comparison: ">"}
	if sort == recordQueryTitleAsc || sort == recordQueryTitleDesc {
		order.key = `lower(r.title) COLLATE "C"`
		order.title = true
	}
	if sort == recordQueryCreatedDesc || sort == recordQueryTitleDesc {
		order.direction = "DESC"
		order.comparison = "<"
	}
	return order
}

type recordQueryStatement struct {
	args                          []any
	argOffset                     int
	tenantParam                   string
	projectParam                  string
	memberParam                   string
	adminParam                    string
	predicates                    []string
	formulaTypeIDs                []string
	formulaProjectionDependencies *[]string
	formulaPlan                   *recordFormulaQueryPlan
	allowFormulaCriteria          bool
	businessLineDirectoryRevision *int64
	includeDisplayCode            bool
}

func newRecordQueryStatement(access recordAccess) *recordQueryStatement {
	return newRecordQueryStatementAt(access, 0)
}

func newRecordQueryStatementAt(access recordAccess, offset int) *recordQueryStatement {
	query := &recordQueryStatement{argOffset: offset}
	query.tenantParam, query.projectParam = query.bind(access.actor.TenantID), query.bind(access.projectID)
	query.memberParam, query.adminParam = query.bind(access.memberID()), query.bind(access.admin)
	query.predicates = []string{
		"r.tenant_id = " + query.tenantParam, "r.project_id = " + query.projectParam, "r.archived_at IS NULL",
		recordVisibilitySQL("r", query.memberParam, query.adminParam),
	}
	return query
}

func (query *recordQueryStatement) bind(value any) string {
	query.args = append(query.args, value)
	return "$" + strconv.Itoa(query.argOffset+len(query.args))
}

func (query *recordQueryStatement) fieldReadableSQL(fieldAlias string) string {
	return recordFieldReadableSQL("r", fieldAlias, query.memberParam, query.adminParam)
}

func (query *recordQueryStatement) addCriteria(ctx context.Context, access recordAccess, input RecordQueryInput, view SavedView) error {
	if view.Scope == viewScopeFixed {
		query.predicates = append(query.predicates, `EXISTS (SELECT 1 FROM project_view_records pinned
			WHERE (pinned.tenant_id, pinned.project_id, pinned.view_id, pinned.record_id) =
			(r.tenant_id, r.project_id, `+query.bind(view.ID)+`, r.id))`)
	}
	types := input.TypeIDs
	if view.TypeID != "" {
		if len(types) != 0 && !slices.Contains(types, view.TypeID) {
			query.predicates = append(query.predicates, "false")
		}
		types = []string{view.TypeID}
	}
	switch len(types) {
	case 0:
	case 1:
		query.predicates = append(query.predicates, "r.type_id = "+query.bind(types[0]))
	default:
		query.predicates = append(query.predicates, "r.type_id = ANY("+query.bind(types)+"::text[])")
	}
	if len(input.StatusIDs) != 0 {
		query.predicates = append(query.predicates, "r.status = ANY("+query.bind(input.StatusIDs)+"::text[])")
	}
	if view.StatusID != "" {
		if view.TypeID == "" {
			query.predicates = append(query.predicates, query.statusCategory(view.StatusID))
		} else {
			query.predicates = append(query.predicates, "r.status = "+query.bind(view.StatusID))
		}
	}
	if input.Search != "" {
		query.addSearch(input.Search)
	}
	if input.DisplayCode != "" {
		prefix, number, _ := parseRecordDisplayCode(input.DisplayCode)
		query.predicates = append(query.predicates,
			`r.number_series_id = (SELECT series.id FROM project_record_number_series series
				WHERE (series.tenant_id, series.project_id, series.prefix) = (`+query.tenantParam+`, `+query.projectParam+`, `+query.bind(prefix)+`))`,
			"r.record_number = "+query.bind(number))
	}
	if view.Search != "" && view.Search != input.Search {
		query.addViewSearch(view.Search)
	}
	if input.AssigneeID != "" {
		query.addAssignee(input.AssigneeID)
	}
	if input.BusinessLineID != "" {
		query.predicates = append(query.predicates, "r.business_line_id = "+query.bind(input.BusinessLineID))
	}
	if err := query.addBusinessLineCriteria(ctx, access, input.BusinessLineFilter, view.BusinessLineFilter); err != nil {
		return err
	}
	if view.AssigneeID != "" && view.AssigneeID != input.AssigneeID {
		query.addAssignee(view.AssigneeID)
	}
	filter := combinedRecordQueryFilter(view.Filter, input.Filter)
	if query.allowFormulaCriteria {
		return query.addFieldCriteria(ctx, access, filter, effectiveRecordFormulaSort(input, view), types)
	}
	predicate, err := buildRecordQueryFilter(ctx, access, filter, types, query)
	if predicate != "" {
		query.predicates = append(query.predicates, predicate)
	}
	return err
}

func combinedRecordQueryFilter(saved, requested *RecordQueryFilter) *RecordQueryFilter {
	if saved == nil {
		return requested
	}
	if requested == nil {
		return saved
	}
	return &RecordQueryFilter{All: []RecordQueryFilter{*saved, *requested}}
}

func effectiveRecordFormulaSort(input RecordQueryInput, view SavedView) *RecordFormulaSort {
	if input.Sort != "" || input.FormulaSort != nil {
		return input.FormulaSort
	}
	return view.FormulaSort
}

func (query *recordQueryStatement) addSearch(value string) {
	query.predicates = append(query.predicates, "strpos(lower(r.title), lower("+query.bind(value)+"::text)) > 0")
}

func (query *recordQueryStatement) addViewSearch(value string) {
	needle := "lower(" + query.bind(value) + "::text)"
	query.predicates = append(query.predicates, `(strpos(lower(r.title), `+needle+`) > 0 OR EXISTS (
		SELECT 1 FROM field_defs search_field
		LEFT JOIN field_options search_option ON (search_option.tenant_id, search_option.project_id, search_option.type_id,
			search_option.field_id, search_option.id) = (search_field.tenant_id, search_field.project_id, search_field.type_id,
			search_field.id, r.attributes->>search_field.id)
		WHERE (search_field.tenant_id, search_field.project_id, search_field.type_id) = (r.tenant_id, r.project_id, r.type_id)
		AND `+query.fieldReadableSQL("search_field")+`
		AND CASE search_field.kind
		WHEN 'attachment' THEN false
		WHEN 'formula' THEN false
		WHEN 'tags' THEN EXISTS (SELECT 1 FROM jsonb_array_elements(
			CASE WHEN jsonb_typeof(r.attributes->search_field.id) = 'array' THEN r.attributes->search_field.id ELSE '[]'::jsonb END
		) AS tag(label) WHERE jsonb_typeof(tag.label) = 'string' AND strpos(lower(tag.label #>> '{}'), `+needle+`) > 0)
		WHEN 'rich_text' THEN jsonb_typeof(r.attributes->search_field.id) = 'string'
			AND strpos(lower(r.attributes->>search_field.id), `+needle+`) > 0
		ELSE strpos(lower(CASE WHEN search_field.kind = 'multi_select' AND jsonb_typeof(r.attributes->search_field.id) = 'array'
			THEN COALESCE((SELECT string_agg(COALESCE(choice.label, selected.option_id), ', ' ORDER BY selected.position)
				FROM jsonb_array_elements_text(r.attributes->search_field.id) WITH ORDINALITY selected(option_id, position)
				LEFT JOIN field_options choice ON (choice.tenant_id, choice.project_id, choice.type_id, choice.field_id, choice.id)
					= (search_field.tenant_id, search_field.project_id, search_field.type_id, search_field.id, selected.option_id)), '—')
			ELSE CASE COALESCE(r.attributes->search_field.id, 'null'::jsonb)
				WHEN 'null'::jsonb THEN '—' WHEN '""'::jsonb THEN '—' WHEN 'true'::jsonb THEN '是' WHEN 'false'::jsonb THEN '否'
				ELSE COALESCE(search_option.label, r.attributes->>search_field.id) END END), `+needle+`) > 0 END))`)
}

func (query *recordQueryStatement) addAssignee(memberID string) {
	query.predicates = append(query.predicates, `EXISTS (SELECT 1 FROM record_assignees filter_assignee
		WHERE (filter_assignee.tenant_id, filter_assignee.project_id, filter_assignee.record_id, filter_assignee.member_id)
			= (r.tenant_id, r.project_id, r.id, `+query.bind(memberID)+`))`)
}

func (query *recordQueryStatement) statusCategory(category string) string {
	// A record keeps the workflow with which it was created. The project may have
	// since published another workflow or reused a status ID in a different category.
	defaults, _ := json.Marshal(defaultWorkflow().Statuses)
	return `EXISTS (SELECT 1 FROM project_config_revisions config
		LEFT JOIN project_record_flows flow ON (flow.tenant_id, flow.project_id, flow.config_revision, flow.type_id, flow.flow_key)
			= (r.tenant_id, r.project_id, r.flow_config_revision, r.type_id, r.flow_key)
		CROSS JOIN LATERAL jsonb_array_elements(` + pinnedRecordStatusesSQL(query.bind(string(defaults))) + `) AS status_definition
		WHERE (config.tenant_id, config.project_id, config.revision) = (r.tenant_id, r.project_id, r.config_revision)
			AND status_definition->>'id' = r.status AND status_definition->>'category' = ` + query.bind(category) + `)`
}

// The aliases belong to queries joined to the record's pinned config and flow.
func pinnedRecordStatusesSQL(defaults string) string {
	return `COALESCE(flow.snapshot->'statuses', (
		SELECT snapshot_kind.definition->'workflow'->'statuses'
		FROM jsonb_array_elements(config.snapshot->'types') AS snapshot_kind(definition)
		WHERE snapshot_kind.definition->>'id' = r.type_id), ` + defaults + `::jsonb)`
}

// The field alias is internal SQL; both field filters and projection use this
// condition so filtering on a restricted field cannot disclose its value or presence.
func recordQueryFieldReadableSQL(fieldAlias string) string {
	return recordFieldReadableSQL("r", fieldAlias, "$3", "$4")
}

func recordFieldReadableSQL(recordAlias, fieldAlias, memberExpression, adminExpression string) string {
	groupGrant := activePermissionGroupSQL(recordAlias+".tenant_id", recordAlias+".project_id", memberExpression, fieldAlias+".read_group_ids")
	return fmt.Sprintf(`((%[4]s)::boolean OR (cardinality(%[2]s.read_role_ids) = 0 AND cardinality(%[2]s.read_group_ids) = 0)
		OR %[5]s OR (NULLIF((%[3]s)::text, '') IS NOT NULL AND EXISTS (
		SELECT 1 FROM record_role_assignments field_grant
		WHERE (field_grant.tenant_id, field_grant.project_id, field_grant.record_id, field_grant.member_id)
			= (%[1]s.tenant_id, %[1]s.project_id, %[1]s.id, (%[3]s)::text)
			AND field_grant.role_id = ANY(%[2]s.read_role_ids))))`, recordAlias, fieldAlias, memberExpression, adminExpression, groupGrant)
}

func recordQueryFields(input RecordQueryInput, view SavedView) *[]string {
	if input.FieldIDs != nil || view.Columns == nil {
		return input.FieldIDs
	}
	fields := slices.DeleteFunc(slices.Clone(*view.Columns), func(id string) bool {
		switch id {
		case "__status", "__assignees", "__schedule", "__type":
			return true
		default:
			return false
		}
	})
	return &fields
}

func (query *recordQueryStatement) projectedValues(fields *[]string, formulaType string) string {
	if query.formulaProjectionDependencies != nil {
		fields, formulaType = query.formulaProjectionDependencies, ""
	}
	if fields != nil && len(*fields) == 0 {
		return `'{}'::jsonb`
	}
	constraint := ""
	if fields != nil {
		ids := "field.id = ANY(" + query.bind(*fields) + "::text[])"
		if formulaType != "" {
			ids += " OR " + formulaType
		}
		constraint = " AND (" + ids + ")"
	}
	// The query is based on the current field catalog. Retired values remain available
	// through the detail API and its historical ACL, outside this compact projection.
	return `COALESCE((SELECT jsonb_object_agg(field.id, r.attributes->field.id)
		FROM field_defs field WHERE (field.tenant_id, field.project_id, field.type_id) = (r.tenant_id, r.project_id, r.type_id)
		AND field.kind <> 'formula' AND r.attributes ? field.id AND ` + query.fieldReadableSQL("field") + constraint + `), '{}'::jsonb)`
}

func (query *recordQueryStatement) statement(input RecordQueryInput, view SavedView, order recordQueryOrder, position recordQueryPosition) string {
	tieKey := order.tieKey
	if tieKey == "" {
		tieKey = "r.id"
	}
	if position.ID != "" {
		key := query.bindPositionKey(position, order)
		query.predicates = append(query.predicates, "("+order.key+", "+tieKey+") "+order.comparison+" ("+key+", "+query.bind(position.ID)+"::uuid)")
	}
	limit := query.bind(input.Limit + 1)
	formulaType := ""
	readable := "'[]'::jsonb"
	if len(query.formulaTypeIDs) != 0 {
		formulaType = "r.type_id = ANY(" + query.bind(query.formulaTypeIDs) + "::text[])"
		readable = `CASE WHEN ` + formulaType + ` THEN COALESCE((SELECT jsonb_agg(field.id)
			FROM field_defs field WHERE (field.tenant_id, field.project_id, field.type_id) = (r.tenant_id, r.project_id, r.type_id)
			AND ` + query.fieldReadableSQL("field") + `), '[]'::jsonb) ELSE '[]'::jsonb END`
	}
	values := query.projectedValues(recordQueryFields(input, view), formulaType)
	titleKey := "''"
	if order.title {
		titleKey = order.key
	}
	orderBy := order.key + " " + order.direction + ", " + tieKey + " " + order.direction
	numberingColumns, displayCode := "", ""
	if query.includeDisplayCode {
		numberingColumns = ", r.number_series_id, r.record_number"
		displayCode = ", " + recordDisplayCodeSQL
	}
	return `WITH selected AS MATERIALIZED (
		SELECT r.tenant_id, r.project_id, r.id, r.type_id, r.title, r.status, r.revision, r.attributes, r.created_at, r.business_line_id` + numberingColumns + `
		FROM records r WHERE ` + strings.Join(query.predicates, " AND ") + ` ORDER BY ` + orderBy + ` LIMIT ` + limit + `
	)
	SELECT r.id, r.type_id, r.title, r.status, r.revision, r.created_at, ` + titleKey + `, ` + values + `, ` + readable + `,
		COALESCE((SELECT jsonb_agg(assignee.member_id ORDER BY assignee.member_id) FROM record_assignees assignee
			WHERE (assignee.tenant_id, assignee.project_id, assignee.record_id) = (r.tenant_id, r.project_id, r.id)), '[]'::jsonb),
		COALESCE(r.business_line_id, '')` + displayCode + `
	FROM selected r ORDER BY ` + orderBy
}

func (query *recordQueryStatement) bindPositionKey(position recordQueryPosition, order recordQueryOrder) string {
	if order.title {
		return query.bind(*position.Title) + `::text COLLATE "C"`
	}
	return query.bind(*position.At) + "::timestamptz"
}

type recordQueryRow struct {
	RecordQueryItem
	titleKey        string
	formulaReadable []string
}

func scanRecordQueryRow(row scanner) (recordQueryRow, error) {
	return scanRecordQueryProjection(row, false)
}

func scanProjectRecordQueryRow(row scanner) (recordQueryRow, error) {
	return scanRecordQueryProjection(row, true)
}

func scanRecordQueryProjection(row scanner, includeDisplayCode bool) (recordQueryRow, error) {
	var result recordQueryRow
	var values, readable, assignees []byte
	targets := []any{&result.ID, &result.TypeID, &result.Title, &result.Status, &result.Revision,
		&result.CreatedAt, &result.titleKey, &values, &readable, &assignees, &result.BusinessLineID}
	if includeDisplayCode {
		targets = append(targets, &result.DisplayCode)
	}
	if err := row.Scan(targets...); err != nil {
		return recordQueryRow{}, err
	}
	if err := json.Unmarshal(values, &result.Values); err != nil {
		return recordQueryRow{}, err
	}
	if err := json.Unmarshal(readable, &result.formulaReadable); err != nil {
		return recordQueryRow{}, err
	}
	if err := json.Unmarshal(assignees, &result.AssigneeIDs); err != nil {
		return recordQueryRow{}, err
	}
	result.CreatedAt = result.CreatedAt.UTC()
	return result, nil
}
