package views

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"strings"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	viewsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/views"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

// MetricViewOwner carries an authorized saved project view and its caller-scoped
// read revision for metric chart queries and drilldowns.
type MetricViewOwner struct {
	View           viewsquery.SavedView
	ConfigRevision int64
	Admin          bool
	ProjectEditor  bool
	ReadRevision   viewsquery.ProjectViewReadRevision
}

// MetricViewCriteria holds the resolved view-level predicates and source state
// for a project view metric query or drilldown.
type MetricViewCriteria struct {
	BusinessLineDirectoryRevision *int64
	HasBusinessLine               bool
	BusinessLineIDs               []string
	IncludeUnassignedBL           bool
	HasNativeFilter               bool
	NativeFilterJSON              string
	HasFormulaFilter              bool
	FormulaRecordIDs              []string
	FormulaRecordsChecksum        string
}

// FindProjectViewMetricOwnerTx resolves and authorizes a saved project view for
// read-only metric chart queries, drilldowns, and snapshot checks inside tx.
func FindProjectViewMetricOwnerTx(
	ctx context.Context,
	tx *sql.Tx,
	caller viewsquery.Caller,
	projectID, viewID string,
) (MetricViewOwner, error) {
	if tx == nil {
		return MetricViewOwner{}, platformdb.ErrNilTransaction
	}
	if caller.Subject.Kind() == 0 && caller.InstallationTokenDigest != ([32]byte{}) {
		return MetricViewOwner{}, invalidApplicationToken()
	}
	var (
		access         readAccess
		configRevision int64
		view           viewsquery.SavedView
		err            error
	)
	if caller.Subject.Kind() == authz.Installation {
		scope, authErr := projectAuthContext(tx, caller.Subject, projectID, "work_item.read")
		if authErr != nil {
			return MetricViewOwner{}, authErr
		}
		configRevision, err = applicationProjectRevision(ctx, scope.Transaction(), caller, scope.ProjectID(), scope.Permission().InstallationScope)
		if err != nil {
			return MetricViewOwner{}, err
		}
		access = newReadAccess(scope.Transaction(), caller, scope.ProjectID())
		view, err = findProjectTreeView(ctx, access, viewID)
		if err != nil {
			return MetricViewOwner{}, err
		}
	} else {
		access, configRevision, err = authorizeTreeResourceRead(ctx, tx, caller, projectID, "project_view.read")
		if err != nil {
			return MetricViewOwner{}, err
		}
		view, err = findProjectTreeView(ctx, access, viewID)
		if err != nil {
			return MetricViewOwner{}, err
		}
		role := "viewer"
		if access.admin {
			role = "admin"
		} else if access.projectEditor {
			role = "editor"
		}
		applyProjectViewCapabilities(&view, role)
	}
	readRev, err := projectViewReadRevision(ctx, access, view)
	if err != nil {
		return MetricViewOwner{}, err
	}
	return MetricViewOwner{
		View:           view,
		ConfigRevision: configRevision,
		Admin:          access.admin,
		ProjectEditor:  access.projectEditor,
		ReadRevision:   readRev,
	}, nil
}

// ProjectViewReadRevisionForSourceTx computes the caller-scoped read revision for
// view (returning empty when view.ID is empty) using already-resolved project access.
func ProjectViewReadRevisionForSourceTx(
	ctx context.Context,
	tx *sql.Tx,
	caller viewsquery.Caller,
	projectID string,
	admin, projectEditor bool,
	view viewsquery.SavedView,
) (viewsquery.ProjectViewReadRevision, error) {
	if view.ID == "" {
		return "", nil
	}
	access := newReadAccess(tx, caller, projectID)
	access.admin = admin
	access.projectEditor = projectEditor
	return projectViewReadRevision(ctx, access, view)
}

const sqlMetricChartOpFilterEval = `(WITH op_nodes AS (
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
		FROM jsonb_array_elements($6::jsonb) AS el
	), resolved AS (
		SELECT n.idx, n.parent, n.depth, n.op, n.col_kind, n.sql_kind, n.operator,
			CASE WHEN n.col_kind = 'select' THEN 'true' ELSE n.val_text END AS val_text,
			CASE WHEN fid IS NULL THEN NULL::text
			WHEN n.col_kind = 'select' THEN
				CASE WHEN jsonb_typeof(r.attributes->fid) = 'string'
					THEN (($8::jsonb->n.col_id)->NULLIF(r.attributes->>fid, '') ? n.val_text)::text END
			WHEN n.sql_kind = 'text' THEN
				CASE WHEN jsonb_typeof(r.attributes->fid) = 'string'
					THEN NULLIF(r.attributes->>fid, '') END
			END COLLATE "C" AS v_text,
			CASE WHEN fid IS NOT NULL AND n.sql_kind = 'numeric' AND jsonb_typeof(r.attributes->fid) = 'number'
				THEN (r.attributes->>fid)::numeric END AS v_num,
			CASE WHEN fid IS NOT NULL AND n.sql_kind = 'boolean' AND jsonb_typeof(r.attributes->fid) = 'boolean'
				THEN (r.attributes->>fid)::boolean END AS v_bool
		FROM op_nodes n
		CROSS JOIN LATERAL (SELECT ($7::jsonb->>n.col_id) AS fid) mapped_fid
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
	)` + sqlFilterNodesRollupSuffix

// PrepareProjectViewMetricCriteriaTx resolves business-line, native-field, and
// formula-field predicates for a project view metric source inside tx.
func PrepareProjectViewMetricCriteriaTx(
	ctx context.Context,
	tx *sql.Tx,
	caller viewsquery.Caller,
	projectID, sourceTypeID string,
	admin, projectEditor, publicMetricRead bool,
	rollupCapture func(id string, traversedIDs []string, withheld, overflow, evidenceOverflow bool) error,
	view viewsquery.SavedView,
	inputSearch string,
	chartOpFilterJSON any,
	chartOpColFieldsJSON, chartOpColOptsJSON string,
	execute bool,
) (MetricViewCriteria, error) {
	access := newReadAccess(tx, caller, projectID)
	access.admin = admin
	access.projectEditor = projectEditor
	access.publicMetricRead = publicMetricRead
	access.rollupCapture = rollupCapture

	var out MetricViewCriteria
	spec := scheduleListSpec{
		TypeID:      view.TypeID,
		StatusID:    view.StatusID,
		AssigneeID:  view.AssigneeID,
		InputSearch: inputSearch,
	}
	if view.TypeID != "" && sourceTypeID != "" && view.TypeID != sourceTypeID {
		out.HasFormulaFilter = true
		out.FormulaRecordIDs = []string{}
		return out, nil
	}
	if view.Scope == viewScopeFixed {
		spec.FixedViewID = view.ID
	}
	if view.Search != "" && view.Search != inputSearch {
		spec.Searches = []string{view.Search}
	}
	if view.BusinessLineFilter != nil {
		var directory viewsquery.BusinessLineDirectory
		if view.BusinessLineFilter.UsesDirectory() {
			var err error
			directory, err = readBusinessLineDirectory(ctx, tx, caller.Subject.TenantID(), projectID)
			if err != nil {
				return MetricViewCriteria{}, err
			}
			rev := directory.Revision
			out.BusinessLineDirectoryRevision = &rev
		}
		out.HasBusinessLine = true
		out.BusinessLineIDs = sliceOrEmpty(view.BusinessLineFilter.MatchingLineIDs(directory))
		out.IncludeUnassignedBL = view.BusinessLineFilter.IncludeUnassigned
		spec.HasBusinessLine = true
		spec.BusinessLineIDs = out.BusinessLineIDs
		spec.IncludeUnassignedBL = out.IncludeUnassignedBL
	}

	if view.Filter == nil {
		return out, nil
	}
	if view.TypeID == "" {
		return MetricViewCriteria{}, errs.Invalid("record_filter_requires_type", "按字段筛选时必须选择一个工作项类型")
	}
	fieldIDs := configengine.CollectRecordFilterFields(*view.Filter, nil)
	fields, err := loadRecordFilterFields(ctx, access, view.TypeID, fieldIDs)
	if err != nil {
		return MetricViewCriteria{}, err
	}
	view.Filter, err = ResolveRecordFilterTx(ctx, tx, caller, projectID, view.Filter, fields)
	if err != nil {
		return MetricViewCriteria{}, err
	}
	formulaIDs := slices.DeleteFunc(slices.Clone(fieldIDs), func(id string) bool { return !fields[id].Formula })
	if len(formulaIDs) == 0 {
		nodes, err := configengine.CompileRecordFilter(*view.Filter, fields, configengine.RecordFilterNative)
		if err != nil {
			return MetricViewCriteria{}, err
		}
		raw, err := json.Marshal(nodes)
		if err != nil {
			return MetricViewCriteria{}, err
		}
		out.HasNativeFilter = true
		out.NativeFilterJSON = string(raw)
		return out, nil
	}

	candidateNodes, err := configengine.CompileRecordFilter(*view.Filter, fields, configengine.RecordFilterCandidate)
	if err != nil {
		return MetricViewCriteria{}, err
	}
	computedNodes, err := configengine.CompileRecordFilter(*view.Filter, fields, configengine.RecordFilterComputed)
	if err != nil {
		return MetricViewCriteria{}, err
	}
	if !execute {
		return out, nil
	}
	spec.HasFilter = true
	spec.FilterNodes = candidateNodes

	specJSON, err := json.Marshal(spec)
	if err != nil {
		return MetricViewCriteria{}, err
	}
	tenantID := caller.Subject.TenantID()
	var candidateIDs []string
	if publicMetricRead {
		publicRow := authzsql.PublicRowVisible(authzsql.Table("r"), authzsql.Active)
		searchReadR := `project_public_field_allows(search_field.read_role_ids, search_field.read_group_ids)`
		filterReadR := `project_public_field_allows(filter_field.read_role_ids, filter_field.read_group_ids)`
		whereExpr := sqlScheduleListWherePrefix +
			sqlSearchRPrefix + `($5::jsonb)` + sqlSearchRMid + searchReadR + sqlSearchRSuffix +
			sqlScheduleListWhereMid +
			sqlFilterNodesCTEPrefix + `COALESCE($5::jsonb->'filterNodes', '[]'::jsonb)` +
			sqlFilterLeafRPrefix + filterReadR + sqlFilterLeafRBody + sqlFilterNodesRollupSuffix +
			sqlScheduleListWhereSuffix +
			` AND ($3::text IS NOT NULL AND $4::boolean IS NOT NULL)` +
			` AND ($10::text = '' OR r.type_id = $10::text)` +
			` AND ($6::jsonb IS NULL OR ` + sqlMetricChartOpFilterEval + `)`
		rows, queryErr := tx.QueryContext(ctx, `SELECT r.id FROM records r
			WHERE r.tenant_id = $1 AND r.project_id = $2 AND `+publicRow+` AND `+whereExpr+`
			ORDER BY r.id LIMIT $9`,
			tenantID, projectID, "", false, string(specJSON),
			chartOpFilterJSON, chartOpColFieldsJSON, chartOpColOptsJSON, maxFormulaQueryCandidates+1, sourceTypeID)
		if queryErr != nil {
			return MetricViewCriteria{}, queryErr
		}
		candidateIDs, err = platformdb.ScanRows(rows, scanString)
	} else {
		visibleR := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Param(4), authzsql.Active)
		searchReadR := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("search_field"), authzsql.Param(3), authzsql.Param(4))
		filterReadR := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("filter_field"), authzsql.Param(3), authzsql.Param(4))
		whereExpr := sqlScheduleListWherePrefix +
			sqlSearchRPrefix + `($5::jsonb)` + sqlSearchRMid + searchReadR + sqlSearchRSuffix +
			sqlScheduleListWhereMid +
			sqlFilterNodesCTEPrefix + `COALESCE($5::jsonb->'filterNodes', '[]'::jsonb)` +
			sqlFilterLeafRPrefix + filterReadR + sqlFilterLeafRBody + sqlFilterNodesRollupSuffix +
			sqlScheduleListWhereSuffix +
			` AND ($10::text = '' OR r.type_id = $10::text)` +
			` AND ($6::jsonb IS NULL OR ` + sqlMetricChartOpFilterEval + `)`
		rows, queryErr := tx.QueryContext(ctx, `SELECT r.id FROM records r
			WHERE r.tenant_id = $1 AND r.project_id = $2 AND `+visibleR+` AND `+whereExpr+`
			ORDER BY r.id LIMIT $9`,
			tenantID, projectID, access.memberID(), access.admin, string(specJSON),
			chartOpFilterJSON, chartOpColFieldsJSON, chartOpColOptsJSON, maxFormulaQueryCandidates+1, sourceTypeID)
		if queryErr != nil {
			return MetricViewCriteria{}, queryErr
		}
		candidateIDs, err = platformdb.ScanRows(rows, scanString)
	}
	if err != nil {
		return MetricViewCriteria{}, err
	}
	if len(candidateIDs) > maxFormulaQueryCandidates {
		return MetricViewCriteria{}, formulaQueryLimit()
	}

	var ranked []string
	if len(candidateIDs) > 0 {
		fplan := &formulaLayerPlan{
			filter:      view.Filter,
			fields:      fields,
			ids:         formulaIDs,
			typeID:      view.TypeID,
			computed:    computedNodes,
			hasComputed: true,
		}
		tplan := &treePlan{
			access:         access,
			viewID:         view.ID,
			configRevision: 0,
		}
		operands, err := tplan.formulaOperands(ctx, fplan, candidateIDs)
		if err != nil {
			return MetricViewCriteria{}, err
		}
		ranked, err = tplan.formulaRankedRecordIDsSQL(ctx, fplan, operands, recordQueryOrder{sort: recordQueryCreatedDesc})
		if err != nil {
			return MetricViewCriteria{}, err
		}
	}
	ranked = sliceOrEmpty(ranked)
	out.HasFormulaFilter = true
	out.FormulaRecordIDs = ranked
	out.FormulaRecordsChecksum = recordQueryChecksum([]byte(strings.Join(ranked, "\n")))
	return out, nil
}
