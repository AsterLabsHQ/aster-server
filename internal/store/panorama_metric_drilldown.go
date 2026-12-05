package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"ones.local/backend/internal/authzsql"
)

type PanoramaMetricDrilldownInput = metricDrilldownInput[PanoramaReadRevision]
type ProjectViewMetricDrilldownInput = metricDrilldownInput[ProjectViewReadRevision]

type metricDrilldownInput[V metricViewRevision] struct {
	Query         *PanoramaMetricQueryInput `json:"query,omitempty"`
	Keys          []*string                 `json:"keys"`
	MeasureID     string                    `json:"measureId"`
	ViewRevision  V                         `json:"viewRevision"`
	ChartRevision int64                     `json:"chartRevision,omitempty"`
	Limit         int                       `json:"limit,omitempty"`
	Cursor        string                    `json:"cursor,omitempty"`
}

type PanoramaMetricDrilldownItem struct {
	PanoramaViewItem
	Contribution  string                    `json:"contribution,omitempty"`
	Contributions map[string]string         `json:"contributions,omitempty"`
	Object        *PanoramaMetricObjectItem `json:"object,omitempty"`
}

type PanoramaMetricDrilldownPage = metricDrilldownPage[PanoramaReadRevision]
type ProjectViewMetricDrilldownPage = metricDrilldownPage[ProjectViewReadRevision]

type metricDrilldownPage[V metricViewRevision] struct {
	Items              []PanoramaMetricDrilldownItem `json:"items"`
	ViewRevision       V                             `json:"viewRevision"`
	ChartRevision      int64                         `json:"chartRevision,omitempty"`
	NextCursor         string                        `json:"nextCursor,omitempty"`
	PermissionFiltered bool                          `json:"permissionFiltered,omitempty"`
}

func (s *Store) DrilldownPanoramaMetrics(ctx context.Context, actor Principal, viewID string,
	input PanoramaMetricDrilldownInput,
) (PanoramaMetricDrilldownPage, error) {
	return s.drilldownPanoramaMetrics(ctx, actor, viewID, "", input)
}

func (s *Store) DrilldownPanoramaMetricChart(ctx context.Context, actor Principal, viewID, chartID string,
	input PanoramaMetricDrilldownInput,
) (PanoramaMetricDrilldownPage, error) {
	if !ValidMetricChartID(chartID) {
		return PanoramaMetricDrilldownPage{}, invalidPanoramaMetricDrilldown("请提供有效的全景图表标识")
	}
	return s.drilldownPanoramaMetrics(ctx, actor, viewID, chartID, input)
}

func (s *Store) drilldownPanoramaMetrics(ctx context.Context, actor Principal, viewID, chartID string,
	input PanoramaMetricDrilldownInput,
) (PanoramaMetricDrilldownPage, error) {
	if actor.IsApplication() && chartID == "" {
		return PanoramaMetricDrilldownPage{}, applicationOperationForbidden()
	}
	if err := normalizePanoramaMetricDrilldown(&input, viewID, chartID != ""); err != nil {
		return PanoramaMetricDrilldownPage{}, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return PanoramaMetricDrilldownPage{}, err
	}
	defer tx.Rollback()
	view, err := findPanoramaMetricReadView(ctx, tx, actor, viewID)
	if err != nil {
		return PanoramaMetricDrilldownPage{}, err
	}
	if chartID != "" {
		chart, err := findMetricChart(ctx, tx, actor.TenantID, panoramaMetricChartOwner(view.ID), chartID)
		if err != nil {
			return PanoramaMetricDrilldownPage{}, err
		}
		view, err = panoramaSavedMetricReadScope(ctx, tx, actor, view, chart)
		if err != nil {
			return PanoramaMetricDrilldownPage{}, err
		}
		if input.ChartRevision != chart.Revision {
			return PanoramaMetricDrilldownPage{}, staleMetricChartRevision()
		}
		if chart.UpdateMode == metricChartSnapshotMode {
			return PanoramaMetricDrilldownPage{}, metricChartSnapshotDrilldownUnsupported()
		}
		input.Query = chart.Query
	}
	plan, err := preparePanoramaMetrics(ctx, tx, s.regionalHolidays, actor, view, *input.Query, true)
	if err != nil {
		if chartID != "" {
			err = panoramaMetricChartQueryError(err)
		}
		return PanoramaMetricDrilldownPage{}, err
	}
	revision, calendar, err := panoramaMetricReadRevision(ctx, tx, actor, view, chartID, input.ChartRevision, plan)
	if err != nil {
		return PanoramaMetricDrilldownPage{}, err
	}
	if input.ViewRevision != revision {
		return PanoramaMetricDrilldownPage{}, stalePanoramaViewRevision()
	}
	page, err := queryMetricDrilldown(ctx, tx, actor, view.ID, view.Sort, chartID, string(revision), calendar, plan, input)
	if err != nil {
		if chartID != "" {
			err = panoramaMetricChartQueryError(err)
		}
		return PanoramaMetricDrilldownPage{}, err
	}
	return page, tx.Commit()
}

func normalizePanoramaMetricDrilldown(input *PanoramaMetricDrilldownInput, viewID string, saved bool) error {
	return normalizeMetricDrilldown(input, viewID, saved, ValidPanoramaReadRevision(input.ViewRevision))
}

func normalizeProjectViewMetricDrilldown(input *ProjectViewMetricDrilldownInput, viewID string, saved bool) error {
	return normalizeMetricDrilldown(input, viewID, saved, ValidProjectViewReadRevision(input.ViewRevision))
}

func normalizeNumericMetricDrilldown(input *metricDrilldownInput[int64], id string, saved bool) error {
	return normalizeMetricDrilldown(input, id, saved, input.ViewRevision > 0)
}

func normalizeMetricDrilldown[V metricViewRevision](input *metricDrilldownInput[V], viewID string, saved, validRevision bool) error {
	if !configIdentifier.MatchString(viewID) || !validRevision || !configIdentifier.MatchString(input.MeasureID) {
		return invalidPanoramaMetricDrilldown("请选择有效的全景视图、视图版本和指标")
	}
	if saved && (input.Query != nil || input.ChartRevision < 1) || !saved && (input.Query == nil || input.ChartRevision != 0) {
		return invalidPanoramaMetricDrilldown("已保存图表须提供图表版本，即席查询须提供查询配置")
	}
	if input.Keys == nil || len(input.Keys) > maxPanoramaMetricDimensions {
		return invalidPanoramaMetricDrilldown("请提供与每个分组维度对应的键，无分组时使用空数组")
	}
	for _, key := range input.Keys {
		if key != nil && (len(*key) == 0 || len(*key) > maxPanoramaMetricScalarBytes ||
			!utf8.ValidString(*key) || strings.ContainsRune(*key, 0)) {
			return invalidPanoramaMetricDrilldown("分组键无效或超过 4096 字节")
		}
	}
	if input.Limit == 0 {
		input.Limit = 50
	}
	if input.Limit < 1 || input.Limit > 100 {
		return invalidPanoramaMetricDrilldown("每页须查询 1 至 100 条工作项")
	}
	return nil
}

func invalidPanoramaMetricDrilldown(message string) error {
	return invalid("invalid_panorama_metric_drilldown", message)
}

func normalizePanoramaMetricBucketKeys(plan panoramaMetricPlan, keys []*string) ([]*string, error) {
	dimensions := metricDimensions(plan.input)
	if len(keys) != len(dimensions) {
		return nil, invalidPanoramaMetricDrilldown("分组键的数量须与全部分组维度一致")
	}
	result := make([]*string, len(keys))
	for i, key := range keys {
		if key == nil {
			continue
		}
		value := *key
		_, kind := panoramaMetricDimensionExpression(dimensions[i], plan.columns)
		valid := true
		switch {
		case dimensions[i].Kind == "project":
			valid = configIdentifier.MatchString(value)
		case kind == "date":
			valid = validScheduleDate(value)
		case kind == "boolean":
			valid = value == "true" || value == "false"
		case kind == "number" || kind == "percentage":
			value, valid = normalizePanoramaMetricNumericKey(value)
		}
		if !valid {
			return nil, invalidPanoramaMetricDrilldown("分组键与所属维度的类型不匹配")
		}
		result[i] = &value
	}
	return result, nil
}

func normalizePanoramaMetricNumericKey(value string) (string, bool) {
	var number json.Number
	if err := json.Unmarshal([]byte(value), &number); err != nil || number.String() != value ||
		value == "" || (value[0] != '-' && (value[0] < '0' || value[0] > '9')) {
		return "", false
	}
	normalized, err := normalizeRecordFilterNumber(value)
	return string(normalized), err == nil
}

type numericMetricDrilldownHost struct {
	ID, Sort string
	Revision int64
}

func metricDrilldownSourceState[V metricViewRevision](ctx context.Context, tx *sql.Tx, actor Principal,
	revision V, sort string, plan panoramaMetricPlan,
) (string, TenantWorkCalendar, error) {
	type sourceRevision struct {
		ProjectID, TypeID string
		Revision          int64
	}
	revisions := make([]sourceRevision, 0, len(plan.sources))
	for _, source := range plan.sources {
		if !plan.boardPanoramaSource {
			revisions = append(revisions, sourceRevision{source.source.ProjectID, source.source.TypeID, source.configRevision})
		}
	}
	slices.SortFunc(revisions, func(a, b sourceRevision) int {
		if compared := strings.Compare(a.ProjectID, b.ProjectID); compared != 0 {
			return compared
		}
		return strings.Compare(a.TypeID, b.TypeID)
	})
	raw, err := json.Marshal([]any{revision, sort, revisions})
	if err != nil {
		return "", TenantWorkCalendar{}, err
	}
	state := recordQueryChecksum(raw)
	if plan.teamMembers != nil {
		state = recordQueryChecksum([]byte(state + ":team_roster:" + plan.teamRosterFingerprint))
	}
	if plan.sourceState != "" {
		state = recordQueryChecksum([]byte(state + ":source:" + plan.sourceState))
	}
	var calendar TenantWorkCalendar
	if plan.input.DateRange != nil {
		calendar, err = loadTenantWorkCalendarWithHolidays(ctx, tx, plan.holidays, actor.TenantID)
		if err != nil {
			return "", TenantWorkCalendar{}, err
		}
		state = recordQueryChecksum([]byte(state + ":" + strconv.FormatInt(calendar.Revision, 10)))
	}
	return state, calendar, nil
}

func queryNumericMetricDrilldown(ctx context.Context, tx *sql.Tx, actor Principal, view numericMetricDrilldownHost, chartID string,
	plan panoramaMetricPlan, input metricDrilldownInput[int64],
) (metricDrilldownPage[int64], error) {
	state, calendar, err := metricDrilldownSourceState(ctx, tx, actor, view.Revision, view.Sort, plan)
	if err != nil {
		return metricDrilldownPage[int64]{}, err
	}
	return queryMetricDrilldown(ctx, tx, actor, view.ID, view.Sort, chartID, state, calendar, plan, input)
}

func queryMetricDrilldown[V metricViewRevision](ctx context.Context, tx *sql.Tx, actor Principal, viewID, sort, chartID, state string,
	calendar TenantWorkCalendar, plan panoramaMetricPlan, input metricDrilldownInput[V],
) (metricDrilldownPage[V], error) {
	measureIndex := slices.IndexFunc(plan.input.Measures, func(measure PanoramaMetricMeasure) bool { return measure.ID == input.MeasureID })
	if measureIndex < 0 {
		return metricDrilldownPage[V]{}, invalidPanoramaMetricDrilldown("指标不存在于此查询")
	}
	keys, err := normalizePanoramaMetricBucketKeys(plan, input.Keys)
	if err != nil {
		return metricDrilldownPage[V]{}, err
	}
	scopeParts := []any{"metric_drilldown", actor.TenantID, actor.MemberID, actor.AppID, actor.InstallationID,
		viewID, chartID, input.ChartRevision, plan.input, keys, input.MeasureID}
	if plan.boardScope != nil {
		scopeParts = append(scopeParts, "metric_board", actor.AppID, actor.InstallationID, plan.boardScope)
	} else if plan.detailMetricScope != nil {
		scopeParts = append(scopeParts, metricChartDetailOwner, actor.AppID, actor.InstallationID,
			plan.detailMetricScope.ProjectID, plan.detailMetricScope.TypeID)
	} else if plan.sourceState != "" {
		scopeParts = append(scopeParts, "project_view", actor.AppID, actor.InstallationID)
	} else if actor.IsApplication() {
		scopeParts = append(scopeParts, "application", actor.AppID, actor.InstallationID)
	}
	scopeJSON, err := json.Marshal(scopeParts)
	if err != nil {
		return metricDrilldownPage[V]{}, err
	}
	scope := recordQueryChecksum(scopeJSON)
	position, err := decodePanoramaOperationCursor(input.Cursor, scope, state, plan.input.Object == "")
	if err != nil {
		return metricDrilldownPage[V]{}, err
	}
	page := metricDrilldownPage[V]{Items: []PanoramaMetricDrilldownItem{}, ViewRevision: input.ViewRevision,
		ChartRevision: input.ChartRevision, PermissionFiltered: plan.permissionFiltered}
	measure := plan.input.Measures[measureIndex]
	baseMeasures := panoramaMetricBaseMeasures(plan.input.Measures, measure)
	if len(plan.sources) == 0 || len(baseMeasures) == 0 {
		return page, nil
	}
	formula := measure.Operation == panoramaMetricFormulaOperation
	if plan.input.Object != "" {
		return drilldownMetricObjects(plan, ctx, tx, actor, calendar, page, keys, baseMeasures, formula, position, input.Limit, scope, state)
	}
	order := recordQueryOrderFor(sort, SavedView{})
	candidates, err := plan.queryDrilldownRows(ctx, tx, order, keys, baseMeasures, formula, position, input.Limit)
	if err != nil {
		return metricDrilldownPage[V]{}, err
	}
	if len(candidates) > input.Limit {
		candidates = candidates[:input.Limit]
		last := candidates[len(candidates)-1]
		page.NextCursor, err = encodePanoramaOperationCursor(scope, state, last, plan.sources[last.source].source.ProjectID)
		if err != nil {
			return metricDrilldownPage[V]{}, err
		}
	}
	page.Items = make([]PanoramaMetricDrilldownItem, len(candidates))
	for i, row := range candidates {
		if err := page.Items[i].setContribution(row.sortValue, formula); err != nil {
			return metricDrilldownPage[V]{}, err
		}
	}
	displaySources := plan.sources
	if plan.panoramaDisplaySources != nil {
		displaySources = plan.panoramaDisplaySources
	}
	if err := populatePanoramaQueryCells(ctx, tx, displaySources, candidates); err != nil {
		return metricDrilldownPage[V]{}, err
	}
	if err := populatePanoramaQueryStatuses(ctx, tx, actor.TenantID, plan.sources, candidates); err != nil {
		return metricDrilldownPage[V]{}, err
	}
	items, err := projectPanoramaWorkItemSnapshots(ctx, tx, actor, plan.sources, candidates)
	if err != nil {
		return metricDrilldownPage[V]{}, err
	}
	for i, row := range candidates {
		source := plan.sources[row.source]
		item := source.metricDrilldownViewItem()
		item.TypeName, item.StatusName, item.StatusCategory = source.typeName, row.statusName, row.statusCategory
		item.Record, item.DisplayValues = items[i], row.displayValues
		page.Items[i].PanoramaViewItem = item
	}
	return page, nil
}

func (source panoramaQuerySource) metricDrilldownViewItem() PanoramaViewItem {
	if source.access.actor.IsApplication() {
		return PanoramaViewItem{ProjectID: source.source.ProjectID}
	}
	return PanoramaViewItem{Project: &source.project, SpaceName: source.spaceName}
}

func (item *PanoramaMetricDrilldownItem) setContribution(projected *string, formula bool) error {
	tooLong := func() error {
		return invalid("panorama_metric_contribution_limit", "单条工作项的指标数值超过 4096 字节，请调整指标或缩小查询范围")
	}
	if projected == nil || *projected == "" {
		return tooLong()
	}
	if !formula {
		item.Contribution = *projected
		return nil
	}
	if err := json.Unmarshal([]byte(*projected), &item.Contributions); err != nil {
		return err
	}
	for _, contribution := range item.Contributions {
		if contribution == "" {
			return tooLong()
		}
	}
	return nil
}

func (plan panoramaMetricPlan) queryDrilldownRows(ctx context.Context, tx *sql.Tx, order recordQueryOrder, keys []*string,
	measures []PanoramaMetricMeasure, formula bool, position panoramaViewCursor, limit int,
) ([]panoramaQueryRow, error) {
	var anchor panoramaQueryRow
	if position.ID != "" {
		var err error
		anchor, err = plan.lookupRecordDrilldownAnchor(ctx, tx, order, keys, measures, formula, position)
		if err != nil {
			return nil, err
		}
	}
	candidates, contribution, args, err := plan.recordDrilldownCandidates(ctx, order, keys, measures, formula)
	if err != nil {
		return nil, err
	}
	query := &recordQueryStatement{args: args}
	predicate := ""
	if position.ID != "" {
		predicate = "WHERE " + panoramaAfterAnchor(query, order, PanoramaViewOperations{}, panoramaOperationColumn{},
			panoramaOperationColumn{}, anchor, position.ProjectID)
	}
	orderBy := panoramaOperationOrder(order, PanoramaViewOperations{})
	// The common panorama scanner's auxiliary sort slot carries the bounded
	// scalar or canonical JSONB map. The anchor checksum binds it without exposing it.
	statement := candidates + `, selected AS MATERIALIZED (
		SELECT * FROM candidates ` + predicate + ` ORDER BY ` + orderBy + ` LIMIT ` + query.bind(limit+1) + `
	)
	SELECT r.id, r.type_id, r.title, r.status, r.revision, r.created_at, r.title_key, '{}'::jsonb, '[]'::jsonb,
		COALESCE((SELECT jsonb_agg(assignee.member_id ORDER BY assignee.member_id) FROM record_assignees assignee
			WHERE (assignee.tenant_id, assignee.project_id, assignee.record_id) = (r.tenant_id, r.project_id, r.id)), '[]'::jsonb),
		COALESCE(r.business_line_id, ''), r.source_index, NULL::text, ` + contribution + `
	FROM selected r ORDER BY ` + orderBy
	if err := disableWideUnionParallelism(ctx, tx, len(plan.sources)); err != nil {
		return nil, err
	}
	return queryRows(ctx, tx, scanPanoramaOperationRow, statement, query.args...)
}

func (plan panoramaMetricPlan) lookupRecordDrilldownAnchor(ctx context.Context, tx *sql.Tx, order recordQueryOrder, keys []*string,
	measures []PanoramaMetricMeasure, formula bool, position panoramaViewCursor,
) (panoramaQueryRow, error) {
	stale := conflict("stale_query_cursor", "分页位置已变更，请从首屏重新加载")
	project := slices.IndexFunc(plan.sources, func(source panoramaQuerySource) bool { return source.source.ProjectID == position.ProjectID })
	if project < 0 {
		return panoramaQueryRow{}, stale
	}
	access := plan.sources[project].access
	var typeID string
	err := tx.QueryRowContext(ctx, `SELECT r.type_id FROM records r
		WHERE (r.tenant_id,r.project_id,r.id) = ($1,$2,$3) AND r.archived_at IS NULL AND `+
		authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(4), authzsql.Param(5), authzsql.NotDeleted), access.actor.TenantID, access.projectID, position.ID, access.memberID(), access.admin).Scan(&typeID)
	if errors.Is(err, sql.ErrNoRows) {
		return panoramaQueryRow{}, stale
	}
	if err != nil {
		return panoramaQueryRow{}, err
	}
	source := slices.IndexFunc(plan.sources, func(source panoramaQuerySource) bool {
		return source.source.ProjectID == position.ProjectID && source.source.TypeID == typeID
	})
	if source < 0 {
		return panoramaQueryRow{}, stale
	}
	// Reapply the same view, bucket and measure predicates to the anchor's
	// authorized source without planning the entire panorama again.
	plan.sources = plan.sources[source : source+1]
	candidates, contribution, args, err := plan.recordDrilldownCandidates(ctx, order, keys, measures, formula)
	if err != nil {
		return panoramaQueryRow{}, err
	}
	return lookupPanoramaOperationAnchor(ctx, tx, candidates, args, position, "NULL::text", contribution)
}

func (plan panoramaMetricPlan) recordDrilldownCandidates(ctx context.Context, order recordQueryOrder, keys []*string,
	measures []PanoramaMetricMeasure, formula bool,
) (string, string, []any, error) {
	parts, args, err := plan.drilldownCandidateParts(ctx, order, keys, measures)
	if err != nil {
		return "", "", nil, err
	}
	query := &recordQueryStatement{args: args}
	eligible, contribution := panoramaMetricDrilldownProjection(measures, formula, query.bind)
	candidates := "WITH projected AS NOT MATERIALIZED (" + strings.Join(parts, " UNION ALL ") +
		"), candidates AS NOT MATERIALIZED (SELECT * FROM projected WHERE " + eligible + ")"
	return candidates, contribution, query.args, nil
}

func panoramaMetricDrilldownProjection(measures []PanoramaMetricMeasure, formula bool, bind func(any) string) (string, string) {
	checks := make([]string, 0, len(measures))
	object := make([]string, 0, 2*len(measures))
	var contribution string
	for i, measure := range measures {
		column := panoramaMetricContributionColumn(i)
		checks = append(checks, column+" IS NOT NULL")
		bounded := boundedPanoramaMetricContribution(column, measure.Operation)
		if formula {
			object = append(object, bind(measure.ID)+"::text", bounded)
		} else {
			contribution = bounded
		}
	}
	if formula {
		contribution = "jsonb_strip_nulls(jsonb_build_object(" + strings.Join(object, ", ") + "))::text"
	}
	return strings.Join(checks, " OR "), contribution
}

func panoramaMetricContributionColumn(index int) string {
	return "contribution_" + strconv.Itoa(index)
}

func boundedPanoramaMetricContribution(column, operation string) string {
	// Empty text marks a participating value that is too large for the response.
	// NULL keeps a nonparticipating base leaf out of the formula's contribution map.
	if operation != "count" {
		column = panoramaScalarText(column, "number")
	}
	return "CASE WHEN octet_length(" + column + ") > " + strconv.Itoa(maxPanoramaMetricScalarBytes) + " THEN '' ELSE " + column + " END"
}

func (plan panoramaMetricPlan) drilldownCandidateParts(ctx context.Context, order recordQueryOrder, keys []*string,
	measures []PanoramaMetricMeasure,
) ([]string, []any, error) {
	parts := make([]string, 0, len(plan.sources))
	query := &recordQueryStatement{}
	contributions, err := plan.drilldownContributionColumns(measures, query.bind)
	if err != nil {
		return nil, nil, err
	}
	var bucketPredicates strings.Builder
	for i, dimension := range metricDimensions(plan.input) {
		expression, kind := panoramaMetricDimensionExpression(dimension, plan.columns)
		operand := "NULL"
		if keys[i] != nil {
			operand = (panoramaOperationColumn{kind: kind}).operand(query.bind, *keys[i])
		}
		bucketPredicates.WriteString(" AND " + expression + " IS NOT DISTINCT FROM " + operand)
	}
	projection := strings.Join(contributions, ", ")
	bucket := bucketPredicates.String()
	titleKey := "''::text"
	if order.title {
		titleKey = order.key
	}
	for index, source := range plan.sources {
		relation, params, err := panoramaMappedCandidates(ctx, source, RecordQueryInput{Search: plan.input.Search},
			plan.input.Filter, plan.columnIDs, plan.columns, len(query.args))
		if err != nil {
			return nil, nil, err
		}
		parts = append(parts, `SELECT r.tenant_id, r.project_id, r.id, r.type_id, r.title, r.status, r.revision, r.created_at,
			r.business_line_id, `+titleKey+` AS title_key, `+order.key+` AS base_key, `+strconv.Itoa(index)+` AS source_index,
			`+projection+" "+relation+bucket)
		query.args = append(query.args, params...)
	}
	return parts, query.args, nil
}

func (plan panoramaMetricPlan) drilldownContributionColumns(measures []PanoramaMetricMeasure, bind func(any) string) ([]string, error) {
	contributions := make([]string, 0, len(measures))
	for i, measure := range measures {
		value := "'1'::text"
		if measure.Operation != "count" {
			value = "mapped." + plan.columns[measure.ColumnID].alias
		}
		predicate, err := panoramaMetricFilter(measure.Filter, plan.columns, bind)
		if err != nil {
			return nil, err
		}
		if predicate != "" {
			value = "CASE WHEN (" + predicate + ") THEN " + value + " END"
		}
		contributions = append(contributions, value+" AS "+panoramaMetricContributionColumn(i))
	}
	return contributions, nil
}
