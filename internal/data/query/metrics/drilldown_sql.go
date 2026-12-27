package metrics

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	metricsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/metrics"
	panoramaquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/panorama"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	querypanorama "github.com/AsterLabsHQ/aster-server/internal/data/query/panorama"
)

const (
	metricBasicCursorVersion  = 3
	metricAnchorCursorVersion = 4
)

type metricDrilldownCursor struct {
	Version   int        `json:"v"`
	Scope     string     `json:"scope"`
	State     string     `json:"state"`
	ProjectID string     `json:"projectId"`
	ID        string     `json:"id"`
	At        *time.Time `json:"at,omitempty"`
	Title     *string    `json:"title,omitempty"`
	Anchor    string     `json:"anchor,omitempty"`
}

func encodeMetricCursor(position metricDrilldownCursor) (string, error) {
	raw, err := json.Marshal(position)
	return base64.RawURLEncoding.EncodeToString(raw), err
}

func decodeMetricOperationCursor(raw, scope, state string, recordAnchor bool) (metricDrilldownCursor, error) {
	if raw == "" {
		return metricDrilldownCursor{}, nil
	}
	invalidCursor := errs.Invalid("invalid_cursor", "全景视图分页标识无效或不属于此查询")
	if len(raw) > 4096 {
		return metricDrilldownCursor{}, invalidCursor
	}
	decoded, err := base64.RawURLEncoding.Strict().DecodeString(raw)
	if err != nil || !utf8.Valid(decoded) {
		return metricDrilldownCursor{}, invalidCursor
	}
	var cursor metricDrilldownCursor
	if err := json.Unmarshal(decoded, &cursor); err != nil ||
		(cursor.Version != metricBasicCursorVersion && cursor.Version != metricAnchorCursorVersion) ||
		cursor.Scope != scope || !configIdentifier.MatchString(cursor.ProjectID) || !configIdentifier.MatchString(cursor.ID) {
		return metricDrilldownCursor{}, invalidCursor
	}
	if cursor.State != state {
		return metricDrilldownCursor{}, errs.Conflict("stale_query_cursor", "视图或可访问的数据源已更新，请从首屏重新加载")
	}
	if cursor.Version != metricAnchorCursorVersion {
		return metricDrilldownCursor{}, invalidCursor
	}
	if (recordAnchor && !metricsquery.ValidWorkItemID(cursor.ID)) || cursor.At != nil || cursor.Title != nil || len(cursor.Anchor) != len(recordQueryChecksum(nil)) {
		return metricDrilldownCursor{}, invalidCursor
	}
	return cursor, nil
}

func recordDrilldownAnchorChecksum(createdAt time.Time, titleKey string, sortValue *string) string {
	var groupValue *string
	raw, _ := json.Marshal([]any{createdAt.UTC(), titleKey, groupValue, sortValue})
	return recordQueryChecksum(raw)
}

func invalidPanoramaMetricDrilldown(message string) error {
	return errs.Invalid("invalid_panorama_metric_drilldown", message)
}

func normalizePanoramaMetricDrilldown(input *metricsquery.PanoramaMetricDrilldownInput, viewID string, saved bool) error {
	return normalizeMetricDrilldown(input, viewID, saved, metricsquery.ValidPanoramaReadRevision(input.ViewRevision))
}

func normalizeProjectViewMetricDrilldown(input *metricsquery.ProjectViewMetricDrilldownInput, viewID string, saved bool) error {
	return normalizeMetricDrilldown(input, viewID, saved, metricsquery.ValidProjectViewReadRevision(input.ViewRevision))
}

func normalizeNumericMetricDrilldown(input *metricsquery.MetricDrilldownInput[int64], id string, saved bool) error {
	return normalizeMetricDrilldown(input, id, saved, input.ViewRevision > 0)
}

func normalizeMetricDrilldown[V metricsquery.MetricViewRevision](input *metricsquery.MetricDrilldownInput[V], viewID string, saved, validRevision bool) error {
	if !configIdentifier.MatchString(viewID) || !validRevision || !configIdentifier.MatchString(input.MeasureID) {
		return invalidPanoramaMetricDrilldown("请选择有效的全景视图、视图版本和指标")
	}
	if (saved && (input.Query != nil || input.ChartRevision < 1)) || (!saved && (input.Query == nil || input.ChartRevision != 0)) {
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

func normalizePanoramaMetricBucketKeys(plan metricPlan, keys []*string) ([]*string, error) {
	dimensions := plan.input.Dimensions
	if len(keys) != len(dimensions) {
		return nil, invalidPanoramaMetricDrilldown("分组键的数量须与全部分组维度一致")
	}
	result := make([]*string, len(keys))
	for i, key := range keys {
		if key == nil {
			continue
		}
		value := *key
		kind := "text"
		if dimensions[i].Kind == "column" {
			kind = plan.kinds[dimensions[i].ColumnID]
		}
		valid := true
		switch {
		case dimensions[i].Kind == "project":
			valid = configIdentifier.MatchString(value)
		case dimensions[i].Kind == "property":
			_, _, valid = dateBucketRange(value, dimensions[i].Granularity)
		case kind == "date":
			if dimensions[i].Granularity != "" {
				_, _, valid = dateBucketRange(value, dimensions[i].Granularity)
			} else {
				valid = validScheduleDate(value)
			}
		case kind == "boolean":
			valid = value == "true" || value == "false"
		case kind == "number" || kind == "percentage":
			value, valid = normalizePanoramaMetricNumericKey(value)
		}
		if !valid {
			return nil, invalidPanoramaMetricDrilldown("分组键与所属维度的类型不匹配")
		}
		vCopy := value
		result[i] = &vCopy
	}
	return result, nil
}

type numericMetricDrilldownHost struct {
	ID, Sort string
	Revision int64
}

func queryNumericMetricDrilldown(
	ctx context.Context,
	tx *sql.Tx,
	caller queryCaller,
	host numericMetricDrilldownHost,
	chartID string,
	plan metricPlan,
	input metricsquery.MetricDrilldownInput[int64],
) (metricsquery.MetricDrilldownPage[int64], error) {
	state, calendar, err := metricDrilldownSourceState(ctx, tx, caller, host.Revision, host.Sort, plan)
	if err != nil {
		return metricsquery.MetricDrilldownPage[int64]{}, err
	}
	return queryMetricDrilldown(ctx, tx, caller, host.ID, host.Sort, chartID, state, calendar, plan, input)
}

func queryMetricDrilldown[V metricsquery.MetricViewRevision](
	ctx context.Context,
	tx *sql.Tx,
	caller queryCaller,
	viewID, sort, chartID, state string,
	calendar querypanorama.WorkCalendar,
	plan metricPlan,
	input metricsquery.MetricDrilldownInput[V],
) (metricsquery.MetricDrilldownPage[V], error) {
	measureIndex := slices.IndexFunc(plan.input.Measures, func(m PanoramaMetricMeasure) bool { return m.ID == input.MeasureID })
	if measureIndex < 0 {
		return metricsquery.MetricDrilldownPage[V]{}, invalidPanoramaMetricDrilldown("指标不存在于此查询")
	}
	keys, err := normalizePanoramaMetricBucketKeys(plan, input.Keys)
	if err != nil {
		return metricsquery.MetricDrilldownPage[V]{}, err
	}
	scopeParts := []any{
		"metric_drilldown", caller.tenantID(), caller.memberID(), caller.appID(), caller.installationID(),
		viewID, chartID, input.ChartRevision, plan.input, keys, input.MeasureID,
	}
	if plan.boardScope != nil {
		scopeParts = append(scopeParts, "metric_board", caller.appID(), caller.installationID(), plan.boardScope)
	} else if plan.detailScope != nil {
		scopeParts = append(scopeParts, metricChartDetailOwner, caller.appID(), caller.installationID(),
			plan.detailScope.ProjectID, plan.detailScope.TypeID)
	} else if plan.sourceState != "" {
		scopeParts = append(scopeParts, "project_view", caller.appID(), caller.installationID())
	} else if caller.isApplication() {
		scopeParts = append(scopeParts, "application", caller.appID(), caller.installationID())
	}
	scopeJSON, err := json.Marshal(scopeParts)
	if err != nil {
		return metricsquery.MetricDrilldownPage[V]{}, err
	}
	scope := recordQueryChecksum(scopeJSON)
	position, err := decodeMetricOperationCursor(input.Cursor, scope, state, plan.input.Object == panoramaMetricObjectWorkItem)
	if err != nil {
		return metricsquery.MetricDrilldownPage[V]{}, err
	}
	page := metricsquery.MetricDrilldownPage[V]{
		Items:              []metricsquery.PanoramaMetricDrilldownItem{},
		ViewRevision:       input.ViewRevision,
		ChartRevision:      input.ChartRevision,
		PermissionFiltered: plan.permissionFiltered,
	}
	measure := plan.input.Measures[measureIndex]
	baseMeasures := panoramaMetricBaseMeasures(plan.input.Measures, measure)
	if len(plan.sources) == 0 || len(baseMeasures) == 0 {
		return page, nil
	}
	formula := measure.Operation == panoramaMetricFormulaOperation
	if plan.input.Object != panoramaMetricObjectWorkItem {
		return drilldownMetricObjects(ctx, tx, caller, calendar, plan, page, keys, baseMeasures, formula, position, input.Limit, scope, state)
	}

	effectiveSort := sort
	if effectiveSort == "" {
		effectiveSort = recordQueryTitleAsc
	}
	candidates, err := plan.queryRecordDrilldownRows(ctx, tx, caller, effectiveSort, keys, baseMeasures, formula, position, input.Limit)
	if err != nil {
		return metricsquery.MetricDrilldownPage[V]{}, err
	}
	if len(candidates) > input.Limit {
		candidates = candidates[:input.Limit]
		last := candidates[len(candidates)-1]
		projectID := plan.sources[last.SourceIndex].ProjectID()
		page.NextCursor, err = encodeMetricCursor(metricDrilldownCursor{
			Version:   metricAnchorCursorVersion,
			Scope:     scope,
			State:     state,
			ProjectID: projectID,
			ID:        last.Item.ID,
			Anchor:    recordDrilldownAnchorChecksum(last.Item.CreatedAt, last.TitleKey, last.SortValue),
		})
		if err != nil {
			return metricsquery.MetricDrilldownPage[V]{}, err
		}
	}
	page.Items = make([]metricsquery.PanoramaMetricDrilldownItem, len(candidates))
	for i, c := range candidates {
		if err := page.Items[i].SetContribution(c.SortValue, formula); err != nil {
			return metricsquery.MetricDrilldownPage[V]{}, err
		}
	}
	hydrated, err := querypanorama.HydrateDrilldownRowsTx(ctx, tx, caller.Subject, plan.sources, plan.displaySources, candidates)
	if err != nil {
		return metricsquery.MetricDrilldownPage[V]{}, err
	}
	for i := range hydrated {
		page.Items[i].PanoramaViewItem = hydrated[i]
	}
	return page, nil
}

type bucketKeyMatchSpec struct {
	Active bool   `json:"active,omitempty"`
	IsNull bool   `json:"is_null,omitempty"`
	Kind   string `json:"kind,omitempty"` // "text", "numeric", "boolean", "date_range"
	Val    string `json:"val,omitempty"`
	Start  string `json:"start,omitempty"`
	End    string `json:"end,omitempty"`
}

type recordDrilldownSpecJSON struct {
	Search           string             `json:"search,omitempty"`
	DetailKind       string             `json:"detail_kind,omitempty"`
	DetailAnchorID   string             `json:"detail_anchor_id,omitempty"`
	DetailRelationID string             `json:"detail_relation_id,omitempty"`
	DetailDirection  string             `json:"detail_direction,omitempty"`
	DetailNodeID     string             `json:"detail_node_id,omitempty"`
	MetricFilter     json.RawMessage    `json:"metric_filter,omitempty"`
	Formula          bool               `json:"formula,omitempty"`
	MOps             []string           `json:"m_ops"`
	MIDs             []string           `json:"m_ids"`
	MF0              json.RawMessage    `json:"mf0,omitempty"`
	MF1              json.RawMessage    `json:"mf1,omitempty"`
	MF2              json.RawMessage    `json:"mf2,omitempty"`
	MF3              json.RawMessage    `json:"mf3,omitempty"`
	MF4              json.RawMessage    `json:"mf4,omitempty"`
	MF5              json.RawMessage    `json:"mf5,omitempty"`
	MF6              json.RawMessage    `json:"mf6,omitempty"`
	MF7              json.RawMessage    `json:"mf7,omitempty"`
	B0               bucketKeyMatchSpec `json:"b0"`
	B1               bucketKeyMatchSpec `json:"b1"`
	B2               bucketKeyMatchSpec `json:"b2"`
	B3               bucketKeyMatchSpec `json:"b3"`
}

func buildBucketKeySpecs(plan metricPlan, keys []*string) [4]bucketKeyMatchSpec {
	var specs [4]bucketKeyMatchSpec
	dims := plan.input.Dimensions
	for i, dim := range dims {
		sqlKind := "text"
		switch dim.Kind {
		case "project":
		case "property":
			sqlKind = "date_range"
		default:
			switch plan.kinds[dim.ColumnID] {
			case "number", "percentage":
				sqlKind = "numeric"
			case "boolean":
				sqlKind = "boolean"
			case "date":
				if dim.Granularity != "" {
					sqlKind = "date_range"
				}
			}
		}
		if keys[i] == nil {
			specs[i] = bucketKeyMatchSpec{Active: true, IsNull: true, Kind: sqlKind}
			continue
		}
		if sqlKind == "date_range" {
			start, end, _ := dateBucketRange(*keys[i], dim.Granularity)
			specs[i] = bucketKeyMatchSpec{Active: true, Kind: sqlKind, Start: start, End: end}
			continue
		}
		specs[i] = bucketKeyMatchSpec{Active: true, IsNull: false, Kind: sqlKind, Val: *keys[i]}
	}
	return specs
}

func buildRecordDrilldownPayload(
	plan metricPlan,
	sources []querypanorama.MetricSource,
	sourceIndexOffset int,
	keys []*string,
	measures []PanoramaMetricMeasure,
	formula bool,
) ([]byte, []byte, error) {
	subPlan := plan
	subPlan.sources = sources
	subPlan.baseMeasures = measures
	specs, _, err := buildRecordSourceSpecs(subPlan)
	if err != nil {
		return nil, nil, err
	}
	for i := range specs {
		specs[i].SourceIndex += sourceIndexOffset
	}
	rawSpecs, err := json.Marshal(specs)
	if err != nil {
		return nil, nil, err
	}

	mOps, mFilters, err := buildMeasureOpsAndFilters(subPlan)
	if err != nil {
		return nil, nil, err
	}
	mIDs := make([]string, 8)
	for i, m := range measures {
		mIDs[i] = m.ID
	}
	bSpecs := buildBucketKeySpecs(plan, keys)
	qSpec := recordDrilldownSpecJSON{
		Search:  plan.input.Search,
		Formula: formula,
		MOps:    mOps,
		MIDs:    mIDs,
		MF0:     mFilters[0], MF1: mFilters[1], MF2: mFilters[2], MF3: mFilters[3],
		MF4: mFilters[4], MF5: mFilters[5], MF6: mFilters[6], MF7: mFilters[7],
		B0: bSpecs[0], B1: bSpecs[1], B2: bSpecs[2], B3: bSpecs[3],
	}
	if plan.input.Filter != nil {
		raw, err := querypanorama.CompileOperationFilter(*plan.input.Filter, plan.kinds)
		if err != nil {
			return nil, nil, err
		}
		qSpec.MetricFilter = raw
	}
	if plan.detailScope != nil {
		qSpec.DetailKind = plan.detailScope.Source.Kind
		qSpec.DetailAnchorID = plan.detailScope.RecordID
		qSpec.DetailRelationID = plan.detailScope.Source.RelationID
		qSpec.DetailDirection = plan.detailScope.Source.Direction
		qSpec.DetailNodeID = plan.detailScope.Source.NodeID
	}
	rawQ, err := json.Marshal(qSpec)
	if err != nil {
		return nil, nil, err
	}
	return rawSpecs, rawQ, nil
}

const (
	sqlDrilldownContributionProjection = `
		CASE WHEN raw_c0 IS NOT NULL THEN CASE WHEN octet_length(raw_c0) > 4096 THEN '' ELSE raw_c0 END END AS bc0,
		CASE WHEN raw_c1 IS NOT NULL THEN CASE WHEN octet_length(raw_c1) > 4096 THEN '' ELSE raw_c1 END END AS bc1,
		CASE WHEN raw_c2 IS NOT NULL THEN CASE WHEN octet_length(raw_c2) > 4096 THEN '' ELSE raw_c2 END END AS bc2,
		CASE WHEN raw_c3 IS NOT NULL THEN CASE WHEN octet_length(raw_c3) > 4096 THEN '' ELSE raw_c3 END END AS bc3,
		CASE WHEN raw_c4 IS NOT NULL THEN CASE WHEN octet_length(raw_c4) > 4096 THEN '' ELSE raw_c4 END END AS bc4,
		CASE WHEN raw_c5 IS NOT NULL THEN CASE WHEN octet_length(raw_c5) > 4096 THEN '' ELSE raw_c5 END END AS bc5,
		CASE WHEN raw_c6 IS NOT NULL THEN CASE WHEN octet_length(raw_c6) > 4096 THEN '' ELSE raw_c6 END END AS bc6,
		CASE WHEN raw_c7 IS NOT NULL THEN CASE WHEN octet_length(raw_c7) > 4096 THEN '' ELSE raw_c7 END END AS bc7`

	sqlDrilldownContributionString = `CASE WHEN formula THEN
		jsonb_strip_nulls(jsonb_build_object(
			COALESCE(NULLIF(m_ids[1],''), '__u0'), bc0,
			COALESCE(NULLIF(m_ids[2],''), '__u1'), bc1,
			COALESCE(NULLIF(m_ids[3],''), '__u2'), bc2,
			COALESCE(NULLIF(m_ids[4],''), '__u3'), bc3,
			COALESCE(NULLIF(m_ids[5],''), '__u4'), bc4,
			COALESCE(NULLIF(m_ids[6],''), '__u5'), bc5,
			COALESCE(NULLIF(m_ids[7],''), '__u6'), bc6,
			COALESCE(NULLIF(m_ids[8],''), '__u7'), bc7
		))::text
	ELSE bc0 END`

	// Drilldown projects civil dates without truncating so the WHERE clause filters by the bucket's range.
	sqlRecordDrilldownDimProjection = `
		CASE WHEN src.d0_mode = 'project' THEN r.project_id
		     WHEN src.d0_mode = 'select' THEN CASE WHEN jsonb_typeof(r.attributes->src.d0_fid) = 'string' THEN (src.d0_opts->>NULLIF(r.attributes->>src.d0_fid, '')) END
		     WHEN src.d0_mode = 'text' THEN CASE WHEN jsonb_typeof(r.attributes->src.d0_fid) = 'string' THEN NULLIF(r.attributes->>src.d0_fid, '') END
		END COLLATE "C" AS d0_text,
		CASE WHEN src.d0_mode = 'numeric' AND jsonb_typeof(r.attributes->src.d0_fid) = 'number' THEN (r.attributes->>src.d0_fid)::numeric END AS d0_num,
		CASE WHEN src.d0_mode = 'boolean' AND jsonb_typeof(r.attributes->src.d0_fid) = 'boolean' THEN (r.attributes->>src.d0_fid)::boolean END AS d0_bool,
		CASE WHEN src.d0_mode = 'date_field' AND jsonb_typeof(r.attributes->src.d0_fid) = 'string'
		          AND (r.attributes->>src.d0_fid) COLLATE "C" ~ '^[0-9]{4}-[0-9]{2}-[0-9]{2}$'
		          AND pg_catalog.pg_input_is_valid(r.attributes->>src.d0_fid, 'date')
		     THEN (r.attributes->>src.d0_fid)::date
		     WHEN src.d0_mode = 'prop_created_at' THEN (r.created_at AT TIME ZONE src.time_zone)::date
		     WHEN src.d0_mode = 'prop_updated_at' THEN (r.updated_at AT TIME ZONE src.time_zone)::date
		     WHEN src.d0_mode = 'prop_start_date' THEN r.planned_start_date
		     WHEN src.d0_mode = 'prop_due_date' THEN r.planned_due_date
		END AS d0_date,
		CASE WHEN src.d1_mode = 'project' THEN r.project_id
		     WHEN src.d1_mode = 'select' THEN CASE WHEN jsonb_typeof(r.attributes->src.d1_fid) = 'string' THEN (src.d1_opts->>NULLIF(r.attributes->>src.d1_fid, '')) END
		     WHEN src.d1_mode = 'text' THEN CASE WHEN jsonb_typeof(r.attributes->src.d1_fid) = 'string' THEN NULLIF(r.attributes->>src.d1_fid, '') END
		END COLLATE "C" AS d1_text,
		CASE WHEN src.d1_mode = 'numeric' AND jsonb_typeof(r.attributes->src.d1_fid) = 'number' THEN (r.attributes->>src.d1_fid)::numeric END AS d1_num,
		CASE WHEN src.d1_mode = 'boolean' AND jsonb_typeof(r.attributes->src.d1_fid) = 'boolean' THEN (r.attributes->>src.d1_fid)::boolean END AS d1_bool,
		CASE WHEN src.d1_mode = 'date_field' AND jsonb_typeof(r.attributes->src.d1_fid) = 'string'
		          AND (r.attributes->>src.d1_fid) COLLATE "C" ~ '^[0-9]{4}-[0-9]{2}-[0-9]{2}$'
		          AND pg_catalog.pg_input_is_valid(r.attributes->>src.d1_fid, 'date')
		     THEN (r.attributes->>src.d1_fid)::date
		     WHEN src.d1_mode = 'prop_created_at' THEN (r.created_at AT TIME ZONE src.time_zone)::date
		     WHEN src.d1_mode = 'prop_updated_at' THEN (r.updated_at AT TIME ZONE src.time_zone)::date
		     WHEN src.d1_mode = 'prop_start_date' THEN r.planned_start_date
		     WHEN src.d1_mode = 'prop_due_date' THEN r.planned_due_date
		END AS d1_date,
		CASE WHEN src.d2_mode = 'project' THEN r.project_id
		     WHEN src.d2_mode = 'select' THEN CASE WHEN jsonb_typeof(r.attributes->src.d2_fid) = 'string' THEN (src.d2_opts->>NULLIF(r.attributes->>src.d2_fid, '')) END
		     WHEN src.d2_mode = 'text' THEN CASE WHEN jsonb_typeof(r.attributes->src.d2_fid) = 'string' THEN NULLIF(r.attributes->>src.d2_fid, '') END
		END COLLATE "C" AS d2_text,
		CASE WHEN src.d2_mode = 'numeric' AND jsonb_typeof(r.attributes->src.d2_fid) = 'number' THEN (r.attributes->>src.d2_fid)::numeric END AS d2_num,
		CASE WHEN src.d2_mode = 'boolean' AND jsonb_typeof(r.attributes->src.d2_fid) = 'boolean' THEN (r.attributes->>src.d2_fid)::boolean END AS d2_bool,
		CASE WHEN src.d2_mode = 'date_field' AND jsonb_typeof(r.attributes->src.d2_fid) = 'string'
		          AND (r.attributes->>src.d2_fid) COLLATE "C" ~ '^[0-9]{4}-[0-9]{2}-[0-9]{2}$'
		          AND pg_catalog.pg_input_is_valid(r.attributes->>src.d2_fid, 'date')
		     THEN (r.attributes->>src.d2_fid)::date
		     WHEN src.d2_mode = 'prop_created_at' THEN (r.created_at AT TIME ZONE src.time_zone)::date
		     WHEN src.d2_mode = 'prop_updated_at' THEN (r.updated_at AT TIME ZONE src.time_zone)::date
		     WHEN src.d2_mode = 'prop_start_date' THEN r.planned_start_date
		     WHEN src.d2_mode = 'prop_due_date' THEN r.planned_due_date
		END AS d2_date,
		CASE WHEN src.d3_mode = 'project' THEN r.project_id
		     WHEN src.d3_mode = 'select' THEN CASE WHEN jsonb_typeof(r.attributes->src.d3_fid) = 'string' THEN (src.d3_opts->>NULLIF(r.attributes->>src.d3_fid, '')) END
		     WHEN src.d3_mode = 'text' THEN CASE WHEN jsonb_typeof(r.attributes->src.d3_fid) = 'string' THEN NULLIF(r.attributes->>src.d3_fid, '') END
		END COLLATE "C" AS d3_text,
		CASE WHEN src.d3_mode = 'numeric' AND jsonb_typeof(r.attributes->src.d3_fid) = 'number' THEN (r.attributes->>src.d3_fid)::numeric END AS d3_num,
		CASE WHEN src.d3_mode = 'boolean' AND jsonb_typeof(r.attributes->src.d3_fid) = 'boolean' THEN (r.attributes->>src.d3_fid)::boolean END AS d3_bool,
		CASE WHEN src.d3_mode = 'date_field' AND jsonb_typeof(r.attributes->src.d3_fid) = 'string'
		          AND (r.attributes->>src.d3_fid) COLLATE "C" ~ '^[0-9]{4}-[0-9]{2}-[0-9]{2}$'
		          AND pg_catalog.pg_input_is_valid(r.attributes->>src.d3_fid, 'date')
		     THEN (r.attributes->>src.d3_fid)::date
		     WHEN src.d3_mode = 'prop_created_at' THEN (r.created_at AT TIME ZONE src.time_zone)::date
		     WHEN src.d3_mode = 'prop_updated_at' THEN (r.updated_at AT TIME ZONE src.time_zone)::date
		     WHEN src.d3_mode = 'prop_start_date' THEN r.planned_start_date
		     WHEN src.d3_mode = 'prop_due_date' THEN r.planned_due_date
		END AS d3_date`

	sqlBucketKeyMatchWhere = `
		AND (NOT COALESCE((q.b0->>'active')::boolean, false) OR CASE
			WHEN COALESCE((q.b0->>'is_null')::boolean, false) THEN (d0_text IS NULL AND d0_num IS NULL AND d0_bool IS NULL AND d0_date IS NULL)
			WHEN q.b0->>'kind' = 'numeric' THEN d0_num = (q.b0->>'val')::numeric
			WHEN q.b0->>'kind' = 'boolean' THEN d0_bool = (q.b0->>'val')::boolean
			WHEN q.b0->>'kind' = 'date_range' THEN (d0_date >= (q.b0->>'start')::date AND d0_date <= (q.b0->>'end')::date)
			ELSE d0_text = ((q.b0->>'val') COLLATE "C") END)
		AND (NOT COALESCE((q.b1->>'active')::boolean, false) OR CASE
			WHEN COALESCE((q.b1->>'is_null')::boolean, false) THEN (d1_text IS NULL AND d1_num IS NULL AND d1_bool IS NULL AND d1_date IS NULL)
			WHEN q.b1->>'kind' = 'numeric' THEN d1_num = (q.b1->>'val')::numeric
			WHEN q.b1->>'kind' = 'boolean' THEN d1_bool = (q.b1->>'val')::boolean
			WHEN q.b1->>'kind' = 'date_range' THEN (d1_date >= (q.b1->>'start')::date AND d1_date <= (q.b1->>'end')::date)
			ELSE d1_text = ((q.b1->>'val') COLLATE "C") END)
		AND (NOT COALESCE((q.b2->>'active')::boolean, false) OR CASE
			WHEN COALESCE((q.b2->>'is_null')::boolean, false) THEN (d2_text IS NULL AND d2_num IS NULL AND d2_bool IS NULL AND d2_date IS NULL)
			WHEN q.b2->>'kind' = 'numeric' THEN d2_num = (q.b2->>'val')::numeric
			WHEN q.b2->>'kind' = 'boolean' THEN d2_bool = (q.b2->>'val')::boolean
			WHEN q.b2->>'kind' = 'date_range' THEN (d2_date >= (q.b2->>'start')::date AND d2_date <= (q.b2->>'end')::date)
			ELSE d2_text = ((q.b2->>'val') COLLATE "C") END)
		AND (NOT COALESCE((q.b3->>'active')::boolean, false) OR CASE
			WHEN COALESCE((q.b3->>'is_null')::boolean, false) THEN (d3_text IS NULL AND d3_num IS NULL AND d3_bool IS NULL AND d3_date IS NULL)
			WHEN q.b3->>'kind' = 'numeric' THEN d3_num = (q.b3->>'val')::numeric
			WHEN q.b3->>'kind' = 'boolean' THEN d3_bool = (q.b3->>'val')::boolean
			WHEN q.b3->>'kind' = 'date_range' THEN (d3_date >= (q.b3->>'start')::date AND d3_date <= (q.b3->>'end')::date)
			ELSE d3_text = ((q.b3->>'val') COLLATE "C") END)`
)

const (
	sqlDrilldownCTEHead = `WITH projected AS NOT MATERIALIZED (
		SELECT q.tenant_id, q.project_id, q.id, q.type_id, q.title, q.status, q.revision, q.created_at,
			q.business_line_id, q.title_key, q.source_index, q.formula, q.m_ids,
			` + sqlDrilldownContributionProjection + `
		FROM (
			SELECT
				r.tenant_id, r.project_id, r.id, r.type_id, r.title, r.status, r.revision, r.created_at,
				r.business_line_id, CASE WHEN $6::boolean THEN (lower(r.title) COLLATE "C") ELSE ''::text END AS title_key,
				src.source_index, q.formula, q.m_ids, q.b0, q.b1, q.b2, q.b3,
				` + sqlRecordDrilldownDimProjection + `,
				CASE WHEN q.m_ops[1] <> '' AND (q.mf0 IS NULL OR ` + sqlRecordOpFilterPrefix + `q.mf0` + sqlRecordOpFilterMid1 + `src.col_opts` + sqlRecordOpFilterMid2 + `src.col_fields` + sqlRecordOpFilterEnd + `) THEN
					CASE WHEN q.m_ops[1] = 'count' THEN '1' WHEN src.m0_fid <> '' AND jsonb_typeof(r.attributes->src.m0_fid) = 'number' THEN trim_scale((r.attributes->>src.m0_fid)::numeric)::text END END AS raw_c0,
				CASE WHEN q.m_ops[2] <> '' AND (q.mf1 IS NULL OR ` + sqlRecordOpFilterPrefix + `q.mf1` + sqlRecordOpFilterMid1 + `src.col_opts` + sqlRecordOpFilterMid2 + `src.col_fields` + sqlRecordOpFilterEnd + `) THEN
					CASE WHEN q.m_ops[2] = 'count' THEN '1' WHEN src.m1_fid <> '' AND jsonb_typeof(r.attributes->src.m1_fid) = 'number' THEN trim_scale((r.attributes->>src.m1_fid)::numeric)::text END END AS raw_c1,
				CASE WHEN q.m_ops[3] <> '' AND (q.mf2 IS NULL OR ` + sqlRecordOpFilterPrefix + `q.mf2` + sqlRecordOpFilterMid1 + `src.col_opts` + sqlRecordOpFilterMid2 + `src.col_fields` + sqlRecordOpFilterEnd + `) THEN
					CASE WHEN q.m_ops[3] = 'count' THEN '1' WHEN src.m2_fid <> '' AND jsonb_typeof(r.attributes->src.m2_fid) = 'number' THEN trim_scale((r.attributes->>src.m2_fid)::numeric)::text END END AS raw_c2,
				CASE WHEN q.m_ops[4] <> '' AND (q.mf3 IS NULL OR ` + sqlRecordOpFilterPrefix + `q.mf3` + sqlRecordOpFilterMid1 + `src.col_opts` + sqlRecordOpFilterMid2 + `src.col_fields` + sqlRecordOpFilterEnd + `) THEN
					CASE WHEN q.m_ops[4] = 'count' THEN '1' WHEN src.m3_fid <> '' AND jsonb_typeof(r.attributes->src.m3_fid) = 'number' THEN trim_scale((r.attributes->>src.m3_fid)::numeric)::text END END AS raw_c3,
				CASE WHEN q.m_ops[5] <> '' AND (q.mf4 IS NULL OR ` + sqlRecordOpFilterPrefix + `q.mf4` + sqlRecordOpFilterMid1 + `src.col_opts` + sqlRecordOpFilterMid2 + `src.col_fields` + sqlRecordOpFilterEnd + `) THEN
					CASE WHEN q.m_ops[5] = 'count' THEN '1' WHEN src.m4_fid <> '' AND jsonb_typeof(r.attributes->src.m4_fid) = 'number' THEN trim_scale((r.attributes->>src.m4_fid)::numeric)::text END END AS raw_c4,
				CASE WHEN q.m_ops[6] <> '' AND (q.mf5 IS NULL OR ` + sqlRecordOpFilterPrefix + `q.mf5` + sqlRecordOpFilterMid1 + `src.col_opts` + sqlRecordOpFilterMid2 + `src.col_fields` + sqlRecordOpFilterEnd + `) THEN
					CASE WHEN q.m_ops[6] = 'count' THEN '1' WHEN src.m5_fid <> '' AND jsonb_typeof(r.attributes->src.m5_fid) = 'number' THEN trim_scale((r.attributes->>src.m5_fid)::numeric)::text END END AS raw_c5,
				CASE WHEN q.m_ops[7] <> '' AND (q.mf6 IS NULL OR ` + sqlRecordOpFilterPrefix + `q.mf6` + sqlRecordOpFilterMid1 + `src.col_opts` + sqlRecordOpFilterMid2 + `src.col_fields` + sqlRecordOpFilterEnd + `) THEN
					CASE WHEN q.m_ops[7] = 'count' THEN '1' WHEN src.m6_fid <> '' AND jsonb_typeof(r.attributes->src.m6_fid) = 'number' THEN trim_scale((r.attributes->>src.m6_fid)::numeric)::text END END AS raw_c6,
				CASE WHEN q.m_ops[8] <> '' AND (q.mf7 IS NULL OR ` + sqlRecordOpFilterPrefix + `q.mf7` + sqlRecordOpFilterMid1 + `src.col_opts` + sqlRecordOpFilterMid2 + `src.col_fields` + sqlRecordOpFilterEnd + `) THEN
					CASE WHEN q.m_ops[8] = 'count' THEN '1' WHEN src.m7_fid <> '' AND jsonb_typeof(r.attributes->src.m7_fid) = 'number' THEN trim_scale((r.attributes->>src.m7_fid)::numeric)::text END END AS raw_c7
			FROM jsonb_to_record($4::jsonb) AS q(
				search text,
				detail_kind text,
				detail_anchor_id uuid,
				detail_relation_id text,
				detail_direction text,
				detail_node_id text,
				metric_filter jsonb,
				formula boolean,
				m_ops text[],
				m_ids text[],
				mf0 jsonb, mf1 jsonb, mf2 jsonb, mf3 jsonb,
				mf4 jsonb, mf5 jsonb, mf6 jsonb, mf7 jsonb,
				b0 jsonb, b1 jsonb, b2 jsonb, b3 jsonb
			)
			CROSS JOIN jsonb_to_recordset($3::jsonb) AS src(
			source_index integer, project_id text, type_id text, unrestricted boolean, admin boolean,
			time_zone text,
			fixed_pano_id text, src_filter jsonb, parent jsonb,
			col_fields jsonb, col_opts jsonb,
			d0_mode text, d0_fid text, d0_opts jsonb,
			d1_mode text, d1_fid text, d1_opts jsonb,
			d2_mode text, d2_fid text, d2_opts jsonb,
			d3_mode text, d3_fid text, d3_opts jsonb,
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
			AND ($5::uuid IS NULL OR r.id = $5::uuid)
		WHERE `

	sqlDrilldownFixedAndFormula = `
		AND (COALESCE(src.fixed_pano_id, '') = '' OR EXISTS (SELECT 1 FROM panorama_view_records pinned
			WHERE (pinned.tenant_id, pinned.view_id, pinned.project_id, pinned.record_id) = (r.tenant_id, src.fixed_pano_id, r.project_id, r.id)))
		AND (COALESCE(p.fixed_project_view_id, '') = '' OR EXISTS (SELECT 1 FROM project_view_records pv
			WHERE (pv.tenant_id, pv.project_id, pv.view_id, pv.record_id) = (r.tenant_id, r.project_id, p.fixed_project_view_id, r.id)))
		AND (NOT COALESCE(p.has_formula_filter, false) OR r.id = ANY(COALESCE(p.formula_record_ids, '{}'::uuid[])))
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
					  AND (`

	sqlDrilldownAfterSearchReadable = `)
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
			))`

	sqlDrilldownBoardAndDetailPrefix = `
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
				  AND `

	sqlDrilldownFwdToRevRelation = `
				  AND l.relation_id COLLATE "C" = q.detail_relation_id
			))
			OR (q.detail_kind = 'relation' AND q.detail_direction = 'reverse' AND r.id IN (
				SELECT r.id FROM record_links l
				JOIN relation_defs definition ON (definition.tenant_id, definition.project_id, definition.id) = (l.tenant_id, l.project_id, l.relation_id)
				JOIN records r ON (r.tenant_id, r.project_id, r.type_id, r.id) = (l.tenant_id, l.project_id, l.source_type_id, l.source_id)
				JOIN records anchor ON (anchor.tenant_id, anchor.project_id, anchor.type_id, anchor.id) = (l.tenant_id, l.project_id, l.target_type_id, l.target_id)
				WHERE l.tenant_id = $1 AND l.project_id = src.project_id AND l.target_id = q.detail_anchor_id
				  AND anchor.archived_at IS NULL AND r.archived_at IS NULL
				  AND `

	sqlDrilldownRevToSubtasks = `
				  AND l.relation_id COLLATE "C" = q.detail_relation_id
			))
			OR (q.detail_kind = 'node_subtasks' AND r.id IN (
				SELECT task.id FROM records owner_r
				JOIN record_node_task_bindings binding ON (binding.tenant_id,binding.project_id,binding.owner_id,binding.owner_flow_revision,binding.owner_flow_key,binding.owner_workflow_epoch)
					= (owner_r.tenant_id,owner_r.project_id,owner_r.id,owner_r.flow_config_revision,owner_r.flow_key,COALESCE((SELECT migration.record_revision FROM record_workflow_migrations migration WHERE (migration.tenant_id,migration.project_id,migration.record_id)=(owner_r.tenant_id,owner_r.project_id,owner_r.id) ORDER BY migration.record_revision DESC LIMIT 1),0))
				JOIN records task ON (task.tenant_id,task.project_id,task.id) = (binding.tenant_id,binding.project_id,binding.task_id)
				WHERE (owner_r.tenant_id,owner_r.project_id,owner_r.id,binding.owner_node_id) = ($1, src.project_id, q.detail_anchor_id, q.detail_node_id)
				  AND task.archived_at IS NULL AND `

	sqlDrilldownCTETail = `
			))
		)
		AND (q.metric_filter IS NULL OR ` + sqlRecordOpFilterPrefix + `q.metric_filter` + sqlRecordOpFilterMid1 + `src.col_opts` + sqlRecordOpFilterMid2 + `src.col_fields` + sqlRecordOpFilterEnd + `)
		) q
		WHERE true ` + sqlBucketKeyMatchWhere + `
	), candidates AS NOT MATERIALIZED (
		SELECT tenant_id, project_id, id, type_id, title, status, revision, created_at,
			business_line_id, title_key, source_index,
			` + sqlDrilldownContributionString + ` AS contribution
		FROM projected
		WHERE (bc0 IS NOT NULL OR bc1 IS NOT NULL OR bc2 IS NOT NULL OR bc3 IS NOT NULL
			OR bc4 IS NOT NULL OR bc5 IS NOT NULL OR bc6 IS NOT NULL OR bc7 IS NOT NULL)
	) `

	sqlDrilldownOuterSelectPrefix = `SELECT r.id, r.type_id, r.title, r.status, r.revision, r.created_at, r.title_key,
		COALESCE((SELECT jsonb_agg(assignee.member_id ORDER BY assignee.member_id) FROM record_assignees assignee
			WHERE (assignee.tenant_id, assignee.project_id, assignee.record_id) = (r.tenant_id, r.project_id, r.id)), '[]'::jsonb),
		COALESCE(r.business_line_id, ''), r.source_index, r.contribution
	FROM selected r `
)

func (plan metricPlan) lookupRecordDrilldownAnchor(
	ctx context.Context,
	tx *sql.Tx,
	caller queryCaller,
	useTitle bool,
	keys []*string,
	measures []PanoramaMetricMeasure,
	formula bool,
	position metricDrilldownCursor,
) (time.Time, string, *string, error) {
	stale := func() error {
		return errs.Conflict("stale_query_cursor", "分页位置已变更，请从首屏重新加载")
	}
	projIdx := slices.IndexFunc(plan.sources, func(s querypanorama.MetricSource) bool { return s.ProjectID() == position.ProjectID })
	if projIdx < 0 {
		return time.Time{}, "", nil, stale()
	}
	srcAccess := plan.sources[projIdx]
	rowVis := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(4), authzsql.Param(5), authzsql.NotDeleted)
	var typeID string
	err := tx.QueryRowContext(ctx,
		`SELECT r.type_id FROM records r WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3) AND r.archived_at IS NULL AND `+rowVis,
		caller.tenantID(), position.ProjectID, position.ID, caller.memberID(), srcAccess.Admin(),
	).Scan(&typeID)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, "", nil, stale()
	}
	if err != nil {
		return time.Time{}, "", nil, err
	}
	srcIdx := slices.IndexFunc(plan.sources, func(s querypanorama.MetricSource) bool {
		return s.ProjectID() == position.ProjectID && s.TypeID() == typeID
	})
	if srcIdx < 0 {
		return time.Time{}, "", nil, stale()
	}
	rawSpecs, rawQ, err := buildRecordDrilldownPayload(plan, plan.sources[srcIdx:srcIdx+1], srcIdx, keys, measures, formula)
	if err != nil {
		return time.Time{}, "", nil, err
	}
	if string(rawSpecs) == "[]" {
		return time.Time{}, "", nil, stale()
	}

	lifecycle := authzsql.RecordLifecycle(authzsql.Table("r"), authzsql.Active)
	rowVisible := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(2), authzsql.Ref("false"), authzsql.Active)
	linkRowVisible := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(2), authzsql.Ref("src.admin"), authzsql.NotDeleted)
	taskRowVisible := authzsql.RowVisible(authzsql.Table("task"), authzsql.Param(2), authzsql.Ref("src.admin"), authzsql.NotDeleted)
	fieldReadable := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("filter_field"), authzsql.Param(2), authzsql.Ref("src.admin"))
	searchReadable := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("search_field"), authzsql.Param(2), authzsql.Ref("src.admin"))
	fwdSelectorReadable := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("selector"), authzsql.Param(2), authzsql.Ref("src.admin"))
	revSelectorReadable := authzsql.FieldReadable(authzsql.Table("anchor"), authzsql.Table("selector"), authzsql.Param(2), authzsql.Ref("src.admin"))

	cte := sqlDrilldownCTEHead + lifecycle + ` AND (src.unrestricted OR ` + rowVisible + `)` +
		sqlDrilldownFixedAndFormula + searchReadable + sqlDrilldownAfterSearchReadable +
		` AND (src.src_filter IS NULL OR ` + sqlNativeFilterPrefix + `src.src_filter` + sqlNativeFilterLeafMid + fieldReadable + sqlNativeFilterLeafEnd + `)` +
		` AND (p.view_native_filter IS NULL OR ` + sqlNativeFilterPrefix + `p.view_native_filter` + sqlNativeFilterLeafMid + fieldReadable + sqlNativeFilterLeafEnd + `)` +
		sqlDrilldownBoardAndDetailPrefix + linkRowVisible +
		` AND (definition.target_field_id IS NULL OR src.admin OR EXISTS (SELECT 1 FROM field_defs selector WHERE (selector.tenant_id, selector.project_id, selector.type_id, selector.id) = (r.tenant_id, r.project_id, r.type_id, definition.target_field_id) AND ` + fwdSelectorReadable + `))` +
		sqlDrilldownFwdToRevRelation + linkRowVisible +
		` AND (definition.target_field_id IS NULL OR src.admin OR EXISTS (SELECT 1 FROM field_defs selector WHERE (selector.tenant_id, selector.project_id, selector.type_id, selector.id) = (anchor.tenant_id, anchor.project_id, anchor.type_id, definition.target_field_id) AND ` + revSelectorReadable + `))` +
		sqlDrilldownRevToSubtasks + taskRowVisible + sqlDrilldownCTETail

	query := cte + `SELECT created_at, title_key, contribution FROM candidates LIMIT 1`
	var createdAt time.Time
	var titleKey string
	var contribution *string
	err = tx.QueryRowContext(ctx, query, caller.tenantID(), caller.memberID(), string(rawSpecs), string(rawQ), position.ID, useTitle).
		Scan(&createdAt, &titleKey, &contribution)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, "", nil, stale()
	}
	if err != nil {
		return time.Time{}, "", nil, err
	}
	createdAt = createdAt.UTC()
	if recordDrilldownAnchorChecksum(createdAt, titleKey, contribution) != position.Anchor {
		return time.Time{}, "", nil, stale()
	}
	return createdAt, titleKey, contribution, nil
}

func (plan metricPlan) queryRecordDrilldownRows(
	ctx context.Context,
	tx *sql.Tx,
	caller queryCaller,
	sort string,
	keys []*string,
	measures []PanoramaMetricMeasure,
	formula bool,
	position metricDrilldownCursor,
	limit int,
) ([]querypanorama.MetricDrilldownCandidate, error) {
	useTitle := sort == recordQueryTitleAsc || sort == recordQueryTitleDesc
	var anchorAt any
	var anchorTitle any
	var anchorProj any
	var anchorID any
	if position.ID != "" {
		at, tKey, _, err := plan.lookupRecordDrilldownAnchor(ctx, tx, caller, useTitle, keys, measures, formula, position)
		if err != nil {
			return nil, err
		}
		anchorAt = at
		anchorTitle = tKey
		anchorProj = position.ProjectID
		anchorID = position.ID
	}

	rawSpecs, rawQ, err := buildRecordDrilldownPayload(plan, plan.sources, 0, keys, measures, formula)
	if err != nil {
		return nil, err
	}
	if string(rawSpecs) == "[]" {
		return nil, nil
	}
	if len(plan.sources) >= 8 {
		if _, err := tx.ExecContext(ctx, sqlDisableJIT); err != nil {
			return nil, err
		}
	}

	lifecycle := authzsql.RecordLifecycle(authzsql.Table("r"), authzsql.Active)
	rowVisible := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(2), authzsql.Ref("false"), authzsql.Active)
	linkRowVisible := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(2), authzsql.Ref("src.admin"), authzsql.NotDeleted)
	taskRowVisible := authzsql.RowVisible(authzsql.Table("task"), authzsql.Param(2), authzsql.Ref("src.admin"), authzsql.NotDeleted)
	fieldReadable := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("filter_field"), authzsql.Param(2), authzsql.Ref("src.admin"))
	searchReadable := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("search_field"), authzsql.Param(2), authzsql.Ref("src.admin"))
	fwdSelectorReadable := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("selector"), authzsql.Param(2), authzsql.Ref("src.admin"))
	revSelectorReadable := authzsql.FieldReadable(authzsql.Table("anchor"), authzsql.Table("selector"), authzsql.Param(2), authzsql.Ref("src.admin"))

	cte := sqlDrilldownCTEHead + lifecycle + ` AND (src.unrestricted OR ` + rowVisible + `)` +
		sqlDrilldownFixedAndFormula + searchReadable + sqlDrilldownAfterSearchReadable +
		` AND (src.src_filter IS NULL OR ` + sqlNativeFilterPrefix + `src.src_filter` + sqlNativeFilterLeafMid + fieldReadable + sqlNativeFilterLeafEnd + `)` +
		` AND (p.view_native_filter IS NULL OR ` + sqlNativeFilterPrefix + `p.view_native_filter` + sqlNativeFilterLeafMid + fieldReadable + sqlNativeFilterLeafEnd + `)` +
		sqlDrilldownBoardAndDetailPrefix + linkRowVisible +
		` AND (definition.target_field_id IS NULL OR src.admin OR EXISTS (SELECT 1 FROM field_defs selector WHERE (selector.tenant_id, selector.project_id, selector.type_id, selector.id) = (r.tenant_id, r.project_id, r.type_id, definition.target_field_id) AND ` + fwdSelectorReadable + `))` +
		sqlDrilldownFwdToRevRelation + linkRowVisible +
		` AND (definition.target_field_id IS NULL OR src.admin OR EXISTS (SELECT 1 FROM field_defs selector WHERE (selector.tenant_id, selector.project_id, selector.type_id, selector.id) = (anchor.tenant_id, anchor.project_id, anchor.type_id, definition.target_field_id) AND ` + revSelectorReadable + `))` +
		sqlDrilldownRevToSubtasks + taskRowVisible + sqlDrilldownCTETail

	var dbRows *sql.Rows
	switch sort {
	case recordQueryCreatedDesc:
		query := cte + `, selected AS MATERIALIZED (
			SELECT * FROM candidates
			WHERE ($7::uuid IS NULL OR created_at < $8::timestamptz OR (created_at = $8::timestamptz AND (project_id COLLATE "C", id) < ($9::text COLLATE "C", $7::uuid)))
			ORDER BY created_at DESC, project_id COLLATE "C" DESC, id DESC LIMIT $10
		) ` + sqlDrilldownOuterSelectPrefix + `ORDER BY r.created_at DESC, r.project_id COLLATE "C" DESC, r.id DESC`
		dbRows, err = tx.QueryContext(ctx, query, caller.tenantID(), caller.memberID(), string(rawSpecs), string(rawQ), nil, useTitle, anchorID, anchorAt, anchorProj, limit+1)
	case recordQueryCreatedAsc:
		query := cte + `, selected AS MATERIALIZED (
			SELECT * FROM candidates
			WHERE ($7::uuid IS NULL OR created_at > $8::timestamptz OR (created_at = $8::timestamptz AND (project_id COLLATE "C", id) > ($9::text COLLATE "C", $7::uuid)))
			ORDER BY created_at ASC, project_id COLLATE "C" ASC, id ASC LIMIT $10
		) ` + sqlDrilldownOuterSelectPrefix + `ORDER BY r.created_at ASC, r.project_id COLLATE "C" ASC, r.id ASC`
		dbRows, err = tx.QueryContext(ctx, query, caller.tenantID(), caller.memberID(), string(rawSpecs), string(rawQ), nil, useTitle, anchorID, anchorAt, anchorProj, limit+1)
	case recordQueryTitleDesc:
		query := cte + `, selected AS MATERIALIZED (
			SELECT * FROM candidates
			WHERE ($7::uuid IS NULL OR (title_key COLLATE "C") < ($8::text COLLATE "C") OR ((title_key COLLATE "C") = ($8::text COLLATE "C") AND (project_id COLLATE "C", id) < ($9::text COLLATE "C", $7::uuid)))
			ORDER BY title_key COLLATE "C" DESC, project_id COLLATE "C" DESC, id DESC LIMIT $10
		) ` + sqlDrilldownOuterSelectPrefix + `ORDER BY r.title_key COLLATE "C" DESC, r.project_id COLLATE "C" DESC, r.id DESC`
		dbRows, err = tx.QueryContext(ctx, query, caller.tenantID(), caller.memberID(), string(rawSpecs), string(rawQ), nil, useTitle, anchorID, anchorTitle, anchorProj, limit+1)
	default: // recordQueryTitleAsc
		query := cte + `, selected AS MATERIALIZED (
			SELECT * FROM candidates
			WHERE ($7::uuid IS NULL OR (title_key COLLATE "C") > ($8::text COLLATE "C") OR ((title_key COLLATE "C") = ($8::text COLLATE "C") AND (project_id COLLATE "C", id) > ($9::text COLLATE "C", $7::uuid)))
			ORDER BY title_key COLLATE "C" ASC, project_id COLLATE "C" ASC, id ASC LIMIT $10
		) ` + sqlDrilldownOuterSelectPrefix + `ORDER BY r.title_key COLLATE "C" ASC, r.project_id COLLATE "C" ASC, r.id ASC`
		dbRows, err = tx.QueryContext(ctx, query, caller.tenantID(), caller.memberID(), string(rawSpecs), string(rawQ), nil, useTitle, anchorID, anchorTitle, anchorProj, limit+1)
	}
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(dbRows, func(row platformdb.RowScanner) (querypanorama.MetricDrilldownCandidate, error) {
		var c querypanorama.MetricDrilldownCandidate
		var assignees []byte
		if err := row.Scan(
			&c.Item.ID, &c.Item.TypeID, &c.Item.Title, &c.Item.Status, &c.Item.Revision,
			&c.Item.CreatedAt, &c.TitleKey, &assignees, &c.Item.BusinessLineID, &c.SourceIndex, &c.SortValue,
		); err != nil {
			return querypanorama.MetricDrilldownCandidate{}, err
		}
		c.Item.Values = map[string]json.RawMessage{}
		if err := json.Unmarshal(assignees, &c.Item.AssigneeIDs); err != nil {
			return querypanorama.MetricDrilldownCandidate{}, err
		}
		c.Item.CreatedAt = c.Item.CreatedAt.UTC()
		return c, nil
	})
}

// Object drilldown execution & anchor cursor verification.
type panoramaMetricObjectKey struct {
	ProjectID string
	RecordID  string
	NodeID    string
	MemberID  string `json:",omitempty"`
}

type panoramaMetricObjectMatch struct {
	key           panoramaMetricObjectKey
	contributions *string
}

func (match panoramaMetricObjectMatch) id() string {
	encoded, _ := json.Marshal(match.key)
	return recordQueryChecksum(encoded)
}

func (match panoramaMetricObjectMatch) anchor(object querypanorama.MetricObjectRow, input metricsquery.PanoramaMetricQueryInput) string {
	if input.DateRange == nil && !panoramaMetricUsesMemberSchedule(input.Object) {
		object.PlannedStartDate, object.PlannedDueDate, object.AllocatedMinutes = "", "", nil
	}
	parts := []any{object, match.contributions}
	if object.PersonalPlanScope != "" {
		parts = append(parts, object.PersonalPlanScope)
	}
	if panoramaMetricIsNodeWorkload(input.Object) && input.DateRange != nil {
		known := make([]querypanorama.MetricSchedule, 0, len(object.PersonalWorkloadSchedules))
		for _, sched := range object.PersonalWorkloadSchedules {
			if sched.EstimateMinutes != nil {
				known = append(known, sched)
			}
		}
		slices.SortFunc(known, querypanorama.CompareMetricSchedule)
		parts = append(parts, known)
	}
	encoded, _ := json.Marshal(parts)
	return recordQueryChecksum(encoded)
}

type objectDrilldownSpecJSON struct {
	D0Mode       string             `json:"d0_mode,omitempty"`
	D1Mode       string             `json:"d1_mode,omitempty"`
	D2Mode       string             `json:"d2_mode,omitempty"`
	D3Mode       string             `json:"d3_mode,omitempty"`
	M0Col        string             `json:"m0_col,omitempty"`
	M1Col        string             `json:"m1_col,omitempty"`
	M2Col        string             `json:"m2_col,omitempty"`
	M3Col        string             `json:"m3_col,omitempty"`
	M4Col        string             `json:"m4_col,omitempty"`
	M5Col        string             `json:"m5_col,omitempty"`
	M6Col        string             `json:"m6_col,omitempty"`
	M7Col        string             `json:"m7_col,omitempty"`
	MetricFilter json.RawMessage    `json:"metric_filter,omitempty"`
	Formula      bool               `json:"formula,omitempty"`
	MOps         []string           `json:"m_ops"`
	MIDs         []string           `json:"m_ids"`
	MF0          json.RawMessage    `json:"mf0,omitempty"`
	MF1          json.RawMessage    `json:"mf1,omitempty"`
	MF2          json.RawMessage    `json:"mf2,omitempty"`
	MF3          json.RawMessage    `json:"mf3,omitempty"`
	MF4          json.RawMessage    `json:"mf4,omitempty"`
	MF5          json.RawMessage    `json:"mf5,omitempty"`
	MF6          json.RawMessage    `json:"mf6,omitempty"`
	MF7          json.RawMessage    `json:"mf7,omitempty"`
	B0           bucketKeyMatchSpec `json:"b0"`
	B1           bucketKeyMatchSpec `json:"b1"`
	B2           bucketKeyMatchSpec `json:"b2"`
	B3           bucketKeyMatchSpec `json:"b3"`
}

func drilldownMetricObjects[V metricsquery.MetricViewRevision](
	ctx context.Context,
	tx *sql.Tx,
	caller queryCaller,
	calendar querypanorama.WorkCalendar,
	plan metricPlan,
	page metricsquery.MetricDrilldownPage[V],
	keys []*string,
	measures []PanoramaMetricMeasure,
	formula bool,
	position metricDrilldownCursor,
	limit int,
	scope, state string,
) (metricsquery.MetricDrilldownPage[V], error) {
	_, usesActual := plan.kinds[panoramaMetricActualMinutes]
	objects, err := querypanorama.ExpandMetricObjectsTx(
		ctx, tx, caller.Subject, plan.sources, plan.input.Object, plan.input.Search,
		plan.input.IncludeDirectSubtasks, plan.teamMembers, calendar, plan.input.DateRange,
		plan.input.ActualDateRange, usesActual,
	)
	if err != nil {
		return metricsquery.MetricDrilldownPage[V]{}, err
	}
	byKey := make(map[panoramaMetricObjectKey]querypanorama.MetricObjectRow, len(objects))
	for _, obj := range objects {
		k := panoramaMetricObjectKey{ProjectID: obj.ProjectID, RecordID: obj.RecordID, NodeID: obj.NodeID, MemberID: obj.MemberID}
		byKey[k] = obj
	}
	visibleRosterObjects := ""
	if plan.teamMembers != nil {
		rosterKeys := make([]string, 0, len(byKey))
		for k := range byKey {
			rosterKeys = append(rosterKeys, strings.Join([]string{k.ProjectID, k.RecordID, k.NodeID, k.MemberID}, "\x00"))
		}
		slices.Sort(rosterKeys)
		encoded, err := json.Marshal(rosterKeys)
		if err != nil {
			return metricsquery.MetricDrilldownPage[V]{}, err
		}
		visibleRosterObjects = recordQueryChecksum(encoded)
	}
	anchor := func(match panoramaMetricObjectMatch) string {
		return recordQueryChecksum([]byte(visibleRosterObjects + ":" + match.anchor(byKey[match.key], plan.input)))
	}
	matches, err := selectDrilldownObjectsTx(ctx, tx, plan, objects, keys, measures, formula)
	if err != nil {
		return metricsquery.MetricDrilldownPage[V]{}, err
	}
	stale := func() error {
		return errs.Conflict("stale_query_cursor", "分页位置已变更，请从首屏重新加载")
	}
	if position.ID != "" {
		found := false
		for i, match := range matches {
			if match.key.ProjectID != position.ProjectID || match.id() != position.ID {
				continue
			}
			if anchor(match) != position.Anchor {
				return metricsquery.MetricDrilldownPage[V]{}, stale()
			}
			matches, found = matches[i+1:], true
			break
		}
		if !found {
			return metricsquery.MetricDrilldownPage[V]{}, stale()
		}
	}
	if len(matches) > limit {
		matches = matches[:limit]
		last := matches[len(matches)-1]
		page.NextCursor, err = encodeMetricCursor(metricDrilldownCursor{
			Version:   metricAnchorCursorVersion,
			Scope:     scope,
			State:     state,
			ProjectID: last.key.ProjectID,
			ID:        last.id(),
			Anchor:    anchor(last),
		})
		if err != nil {
			return metricsquery.MetricDrilldownPage[V]{}, err
		}
	}
	targets := make([]querypanorama.WorkItemRevisionTargetSpec, len(matches))
	for i, match := range matches {
		obj, exists := byKey[match.key]
		if !exists {
			return metricsquery.MetricDrilldownPage[V]{}, errors.New("unknown authorized panorama metric object")
		}
		src := plan.sources[obj.SourceIndex]
		targets[i] = querypanorama.WorkItemRevisionTargetSpec{
			ProjectID: src.ProjectID(),
			RecordID:  obj.RecordID,
			Admin:     src.Admin(),
		}
	}
	revisions, err := querypanorama.LoadWorkItemRevisionsTx(ctx, tx, caller.Subject, targets)
	if err != nil {
		return metricsquery.MetricDrilldownPage[V]{}, err
	}
	for i, match := range matches {
		rev := revisions[[2]string{targets[i].ProjectID, targets[i].RecordID}]
		if rev == "" {
			return metricsquery.MetricDrilldownPage[V]{}, errs.Concealed("record_not_found", "工作项不存在或无法访问")
		}
		item := plan.projectDrilldownObject(caller, byKey[match.key], rev)
		if err := item.SetContribution(match.contributions, formula); err != nil {
			return metricsquery.MetricDrilldownPage[V]{}, err
		}
		page.Items = append(page.Items, item)
	}
	return page, nil
}

func selectDrilldownObjectsTx(
	ctx context.Context,
	tx *sql.Tx,
	plan metricPlan,
	objects []querypanorama.MetricObjectRow,
	keys []*string,
	measures []PanoramaMetricMeasure,
	formula bool,
) ([]panoramaMetricObjectMatch, error) {
	if len(objects) == 0 {
		return nil, nil
	}
	rawObjects, err := json.Marshal(objects)
	if err != nil {
		return nil, err
	}
	subPlan := plan
	subPlan.baseMeasures = measures
	mOps, mFilters, err := buildMeasureOpsAndFilters(subPlan)
	if err != nil {
		return nil, err
	}
	mIDs := make([]string, 8)
	for i, m := range measures {
		mIDs[i] = m.ID
	}
	bSpecs := buildBucketKeySpecs(plan, keys)
	qSpec := objectDrilldownSpecJSON{
		Formula: formula,
		MOps:    mOps,
		MIDs:    mIDs,
		MF0:     mFilters[0], MF1: mFilters[1], MF2: mFilters[2], MF3: mFilters[3],
		MF4: mFilters[4], MF5: mFilters[5], MF6: mFilters[6], MF7: mFilters[7],
		B0: bSpecs[0], B1: bSpecs[1], B2: bSpecs[2], B3: bSpecs[3],
	}
	for i, dim := range plan.input.Dimensions {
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
	for i, m := range measures {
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

	query := `WITH q_spec AS MATERIALIZED (
		SELECT * FROM jsonb_to_record($2::jsonb) AS q(
			d0_mode text, d1_mode text, d2_mode text, d3_mode text,
			m0_col text, m1_col text, m2_col text, m3_col text,
			m4_col text, m5_col text, m6_col text, m7_col text,
			metric_filter jsonb,
			formula boolean,
			m_ops text[],
			m_ids text[],
			mf0 jsonb, mf1 jsonb, mf2 jsonb, mf3 jsonb,
			mf4 jsonb, mf5 jsonb, mf6 jsonb, mf7 jsonb,
			b0 jsonb, b1 jsonb, b2 jsonb, b3 jsonb
		)
	), raw_rows AS NOT MATERIALIZED (
		SELECT
			r.project_id, r.record_id, r.node_id, COALESCE(r.member_id, '') AS member_id,
			q.formula, q.m_ids, q.b0, q.b1, q.b2, q.b3,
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
	), with_raw_contrib AS NOT MATERIALIZED (
		SELECT q.project_id, q.record_id, q.node_id, q.member_id, q.formula, q.m_ids,
			CASE WHEN ($3::text[])[1] <> '' AND q.mc0 THEN CASE WHEN ($3::text[])[1] = 'count' THEN '1' ELSE trim_scale(q.mv0)::text END END AS raw_c0,
			CASE WHEN ($3::text[])[2] <> '' AND q.mc1 THEN CASE WHEN ($3::text[])[2] = 'count' THEN '1' ELSE trim_scale(q.mv1)::text END END AS raw_c1,
			CASE WHEN ($3::text[])[3] <> '' AND q.mc2 THEN CASE WHEN ($3::text[])[3] = 'count' THEN '1' ELSE trim_scale(q.mv2)::text END END AS raw_c2,
			CASE WHEN ($3::text[])[4] <> '' AND q.mc3 THEN CASE WHEN ($3::text[])[4] = 'count' THEN '1' ELSE trim_scale(q.mv3)::text END END AS raw_c3,
			CASE WHEN ($3::text[])[5] <> '' AND q.mc4 THEN CASE WHEN ($3::text[])[5] = 'count' THEN '1' ELSE trim_scale(q.mv4)::text END END AS raw_c4,
			CASE WHEN ($3::text[])[6] <> '' AND q.mc5 THEN CASE WHEN ($3::text[])[6] = 'count' THEN '1' ELSE trim_scale(q.mv5)::text END END AS raw_c5,
			CASE WHEN ($3::text[])[7] <> '' AND q.mc6 THEN CASE WHEN ($3::text[])[7] = 'count' THEN '1' ELSE trim_scale(q.mv6)::text END END AS raw_c6,
			CASE WHEN ($3::text[])[8] <> '' AND q.mc7 THEN CASE WHEN ($3::text[])[8] = 'count' THEN '1' ELSE trim_scale(q.mv7)::text END END AS raw_c7
		FROM raw_rows q
		WHERE true ` + sqlBucketKeyMatchWhere + `
	), projected AS NOT MATERIALIZED (
		SELECT project_id, record_id, node_id, member_id, formula, m_ids,
			` + sqlDrilldownContributionProjection + `
		FROM with_raw_contrib
	)
	SELECT project_id, record_id, node_id, member_id, ` + sqlDrilldownContributionString + `
	FROM projected
	WHERE (bc0 IS NOT NULL OR bc1 IS NOT NULL OR bc2 IS NOT NULL OR bc3 IS NOT NULL
		OR bc4 IS NOT NULL OR bc5 IS NOT NULL OR bc6 IS NOT NULL OR bc7 IS NOT NULL)
	ORDER BY project_id COLLATE "C", record_id, node_id COLLATE "C", member_id COLLATE "C"`

	dbRows, err := tx.QueryContext(ctx, query, string(rawObjects), string(rawQ), mOps)
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(dbRows, func(row platformdb.RowScanner) (panoramaMetricObjectMatch, error) {
		var m panoramaMetricObjectMatch
		err := row.Scan(&m.key.ProjectID, &m.key.RecordID, &m.key.NodeID, &m.key.MemberID, &m.contributions)
		return m, err
	})
}

func (plan metricPlan) projectDrilldownObject(caller queryCaller, object querypanorama.MetricObjectRow, revision metricsquery.WorkItemRevision) metricsquery.PanoramaMetricDrilldownItem {
	src := plan.sources[object.SourceIndex]
	id := object.NodeID
	if plan.input.Object == panoramaMetricObjectSubtask || plan.input.Object == panoramaMetricObjectSubtaskContributor || panoramaMetricIsWorkItemWorkload(plan.input.Object) {
		id = object.RecordID
	}
	var item metricsquery.PanoramaViewItem
	if caller.isApplication() {
		item.ProjectID = src.ProjectID()
	} else {
		proj := src.Project()
		item.Project = &proj
		item.SpaceName = src.SpaceName()
	}
	item.TypeName = object.RecordTypeName
	item.Record = panoramaquery.WorkItemQuerySnapshot{
		Revision: revision,
		RecordQueryItem: panoramaquery.RecordQueryItem{
			ID:          object.RecordID,
			TypeID:      object.RecordTypeID,
			Title:       object.RecordTitle,
			Status:      object.RecordStatus,
			CreatedAt:   object.RecordCreatedAt,
			Values:      map[string]json.RawMessage{},
			AssigneeIDs: []string{},
		},
	}
	return metricsquery.PanoramaMetricDrilldownItem{
		PanoramaViewItem: item,
		Object: &metricsquery.PanoramaMetricObjectItem{
			Kind:             plan.input.Object,
			ID:               id,
			ParentRecordID:   object.ParentRecordID,
			Name:             object.Name,
			Status:           object.Status,
			EstimatedMinutes: object.EstimateMinutes,
			PlannedStartDate: object.PlannedStartDate,
			PlannedDueDate:   object.PlannedDueDate,
			AllocatedMinutes: object.AllocatedMinutes,
			ActualMinutes:    object.ActualMinutes,
			MemberID:         object.MemberID,
			EntryCount:       object.EntryCount,
		},
	}
}
