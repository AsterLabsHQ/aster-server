package panorama

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	panoramaquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/panorama"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

const (
	metricObjectNode               = "node"
	metricObjectSubtask            = "subtask"
	metricObjectNodePersonalPlan   = "node_personal_plan"
	metricObjectNodeContributor    = "node_contributor"
	metricObjectSubtaskContributor = "subtask_contributor"

	applicationPanoramaMetricVisibilitySQL = `v.deleted_at IS NULL AND v.visibility='shared' AND v.access_mode='space'`

	workTimeEntryRecordMatchSQL = `(e.tenant_id,e.project_id,e.record_id) = (r.tenant_id,r.project_id,r.id)`

	sqlParentOpFilterEval = `(WITH op_nodes AS (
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
		FROM jsonb_array_elements(COALESCE(p.mapped_op_filter, '[]'::jsonb)) AS el
	), resolved AS (
		SELECT n.idx, n.parent, n.depth, n.op, n.col_kind, n.sql_kind, n.operator,
			CASE WHEN n.col_kind = 'select' THEN 'true' ELSE n.val_text END AS val_text,
			CASE WHEN fid IS NULL THEN NULL::text
			WHEN n.col_kind = 'select' THEN
				CASE WHEN jsonb_typeof(r.attributes->fid) = 'string'
					THEN ((COALESCE(p.mapped_op_col_opts, '{}'::jsonb)->n.col_id)->NULLIF(r.attributes->>fid, '') ? n.val_text)::text END
			WHEN n.sql_kind = 'text' THEN
				CASE WHEN jsonb_typeof(r.attributes->fid) = 'string'
					THEN NULLIF(r.attributes->>fid, '') END
			END COLLATE "C" AS v_text,
			CASE WHEN fid IS NOT NULL AND n.sql_kind = 'numeric' AND jsonb_typeof(r.attributes->fid) = 'number'
				THEN (r.attributes->>fid)::numeric END AS v_num,
			CASE WHEN fid IS NOT NULL AND n.sql_kind = 'boolean' AND jsonb_typeof(r.attributes->fid) = 'boolean'
				THEN (r.attributes->>fid)::boolean END AS v_bool
		FROM op_nodes n
		CROSS JOIN LATERAL (SELECT (COALESCE(p.mapped_op_col_fields, '{}'::jsonb)->>n.col_id) AS fid) mapped_fid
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
)

// Caller carries an authenticated member or installation identity and optional live token digest.
type Caller struct {
	Subject                 authz.Subject
	InstallationTokenDigest [32]byte
}

// WorkCalendar wraps a tenant's work calendar revision and working-day rules.
type WorkCalendar struct {
	raw tenantWorkCalendar
}

// Revision returns the tenant work calendar revision (0 when default).
func (c WorkCalendar) Revision() int64 {
	return c.raw.Revision
}

// LoadWorkCalendarTx loads the current tenant work calendar and holiday lookup inside tx.
func LoadWorkCalendarTx(ctx context.Context, tx *sql.Tx, tenantID string, readers ...RegionalHolidayReader) (WorkCalendar, error) {
	cal, err := loadTenantWorkCalendar(ctx, tx, tenantID, readers...)
	if err != nil {
		return WorkCalendar{}, err
	}
	return WorkCalendar{raw: cal}, nil
}

// ResolvePlanningTeamMembersTx resolves active planning team rosters and their HMAC fingerprint.
func ResolvePlanningTeamMembersTx(
	ctx context.Context,
	tx *sql.Tx,
	subject authz.Subject,
	homeSpaceID string,
	projectIDs, teamIDs []string,
) (map[string]map[string]bool, string, error) {
	return resolvePanoramaPlanningTeamMembers(ctx, tx, subject, homeSpaceID, projectIDs, teamIDs)
}

// MetricPanoramaView represents a loaded panorama view host for metric queries and saved charts.
type MetricPanoramaView struct {
	ID                string
	SpaceID           string
	Visibility        string
	Scope             string
	Name              string
	Sort              string
	Sources           []ViewSource
	Columns           []ViewColumn
	DefaultOperations *ViewOperations
	ColumnKinds       map[string]string
}

func (v MetricPanoramaView) toStored() storedPanoramaView {
	return storedPanoramaView{
		ID:                v.ID,
		SpaceID:           v.SpaceID,
		Visibility:        v.Visibility,
		Scope:             v.Scope,
		Name:              v.Name,
		Sort:              v.Sort,
		Sources:           v.Sources,
		Columns:           v.Columns,
		DefaultOperations: v.DefaultOperations,
		ColumnKinds:       v.ColumnKinds,
	}
}

func metricPanoramaViewFromStored(v storedPanoramaView) MetricPanoramaView {
	return MetricPanoramaView{
		ID:                v.ID,
		SpaceID:           v.SpaceID,
		Visibility:        v.Visibility,
		Scope:             v.Scope,
		Name:              v.Name,
		Sort:              v.Sort,
		Sources:           v.Sources,
		Columns:           v.Columns,
		DefaultOperations: v.DefaultOperations,
		ColumnKinds:       v.ColumnKinds,
	}
}

// MetricParentFilter carries additional view/board record predicates for metric parent queries.
type MetricParentFilter struct {
	FixedProjectViewID    string     `json:"fixed_project_view_id,omitempty"`
	ViewNativeFilter      any        `json:"view_native_filter,omitempty"`
	HasFormulaFilter      bool       `json:"has_formula_filter,omitempty"`
	FormulaRecordIDs      []string   `json:"formula_record_ids,omitempty"`
	StatusID              string     `json:"status_id,omitempty"`
	StatusIsCategory      bool       `json:"status_is_category,omitempty"`
	AssigneeID            string     `json:"assignee_id,omitempty"`
	ExtraSearch           string     `json:"extra_search,omitempty"`
	HasBusinessLine       bool       `json:"has_business_line,omitempty"`
	BusinessLineIDs       []string   `json:"business_line_ids,omitempty"`
	IncludeUnassignedBL   bool       `json:"include_unassigned_bl,omitempty"`
	MappedOpFilter        any        `json:"mapped_op_filter,omitempty"`
	MappedOpColFields     any        `json:"mapped_op_col_fields,omitempty"`
	MappedOpColOpts       any        `json:"mapped_op_col_opts,omitempty"`
	BoardRejected         bool       `json:"board_rejected,omitempty"`
	BoardCreatedFrom      *time.Time `json:"board_created_from,omitempty"`
	BoardCreatedBefore    *time.Time `json:"board_created_before,omitempty"`
	BoardAssigneeMemberID []string   `json:"board_assignee_member_ids,omitempty"`
}

// MetricSource wraps an authorized query source for metric planning, aggregation, and drilldown.
type MetricSource struct {
	raw          panoramaQuerySource
	ParentFilter MetricParentFilter
}

func (s MetricSource) ProjectID() string { return s.raw.source.ProjectID }

func (s MetricSource) TypeID() string { return s.raw.source.TypeID }

func (s MetricSource) TypeName() string { return s.raw.typeName }

func (s MetricSource) SpaceName() string { return s.raw.spaceName }

func (s MetricSource) Project() panoramaquery.Project { return s.raw.project }

func (s MetricSource) ConfigRevision() int64 { return s.raw.configRevision }

func (s MetricSource) Admin() bool { return s.raw.access.admin }

func (s MetricSource) Editor() bool { return s.raw.access.projectEditor }

func (s MetricSource) TypeUnrestricted() bool { return s.raw.typeUnrestricted }

func (s MetricSource) FixedViewID() string { return s.raw.fixedViewID }

// PublicMetricProjection retains the authorized chart source while dropping
// all member-specific visibility from object projection.
func (s MetricSource) PublicMetricProjection() MetricSource {
	s.raw.access.admin = false
	s.raw.access.projectEditor = false
	s.raw.access.publicMetricOnly = true
	return s
}

func (s MetricSource) MetricFieldDependencies(columns []string) []string {
	var fields []string
	if s.raw.source.Filter != nil {
		fields = configengine.CollectRecordFilterFields(*s.raw.source.Filter, fields)
	}
	for _, column := range columns {
		id, _, _ := s.ColumnFieldSpec(column)
		if id != "" {
			fields = append(fields, id)
		}
	}
	return fields
}

// CompileSourceFilter compiles the source's native RecordQueryFilter into a JSONB-ready array or nil.
func (s MetricSource) CompileSourceFilter() (json.RawMessage, error) {
	if s.raw.source.Filter == nil {
		return nil, nil
	}
	nodes, err := compileSourceFilter(*s.raw.source.Filter, s.raw.catalogFields)
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(nodes)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(raw), nil
}

// ColumnOptionParents returns optionID -> parentID for cascading options on columnID.
func (s MetricSource) ColumnOptionParents(columnID string) map[string]string {
	for _, col := range s.raw.mappings {
		if col.id != columnID {
			continue
		}
		if col.field.Kind != "select" || len(col.field.Options) == 0 {
			return nil
		}
		var parents map[string]string
		for _, opt := range col.field.Options {
			if opt.ParentID != "" {
				if parents == nil {
					parents = make(map[string]string)
				}
				parents[opt.ID] = opt.ParentID
			}
		}
		return parents
	}
	return nil
}

// ColumnFieldSpec returns the mapped field ID, field kind, and select option labels (nil if non-select)
// for columnID on this source.
func (s MetricSource) ColumnFieldSpec(columnID string) (fieldID, fieldKind string, selectOptions map[string]string) {
	for _, col := range s.raw.mappings {
		if col.id != columnID {
			continue
		}
		fieldID = col.field.ID
		fieldKind = col.field.Kind
		if col.field.Kind == "select" && len(col.field.Options) > 0 {
			selectOptions = make(map[string]string, len(col.field.Options))
			for _, opt := range col.field.Options {
				selectOptions[opt.ID] = opt.Label
			}
		}
		return fieldID, fieldKind, selectOptions
	}
	return "", "", nil
}

// MetricSchedule represents one schedule interval for workload anchor hashing.
type MetricSchedule struct {
	StartDate       string `json:"startDate,omitempty"`
	DueDate         string `json:"dueDate,omitempty"`
	EstimateMinutes *int   `json:"estimateMinutes,omitempty"`
}

// CompareMetricSchedule orders two MetricSchedules deterministically.
func CompareMetricSchedule(a, b MetricSchedule) int {
	if dates := cmp.Or(cmp.Compare(a.StartDate, b.StartDate), cmp.Compare(a.DueDate, b.DueDate)); dates != 0 {
		return dates
	}
	if a.EstimateMinutes == nil {
		if b.EstimateMinutes == nil {
			return 0
		}
		return -1
	}
	if b.EstimateMinutes == nil {
		return 1
	}
	return cmp.Compare(*a.EstimateMinutes, *b.EstimateMinutes)
}

// MetricObjectRow matches the JSON wire layout expected by jsonb_to_recordset and object drilldown anchors.
type MetricObjectRow struct {
	ProjectID                 string           `json:"project_id"`
	RecordID                  string           `json:"record_id"`
	ParentRecordID            string           `json:"parent_record_id"`
	NodeID                    string           `json:"node_id"`
	Name                      string           `json:"name"`
	Status                    string           `json:"status"`
	EstimateMinutes           *int             `json:"estimate_minutes"`
	PlannedStartDate          string           `json:"planned_start_date,omitempty"`
	PlannedDueDate            string           `json:"planned_due_date,omitempty"`
	AllocatedMinutes          *string          `json:"allocated_minutes,omitempty"`
	ActualMinutes             *int64           `json:"actual_minutes,omitempty"`
	MemberID                  string           `json:"member_id,omitempty"`
	EntryCount                *int64           `json:"entry_count,omitempty"`
	SourceIndex               int              `json:"source_index"`
	RecordTypeID              string           `json:"record_type_id"`
	RecordTypeName            string           `json:"record_type_name"`
	RecordTitle               string           `json:"record_title"`
	RecordStatus              string           `json:"record_status"`
	RecordCreatedAt           time.Time        `json:"record_created_at"`
	PersonalPlanScope         string           `json:"-"`
	PersonalWorkloadSchedules []MetricSchedule `json:"-"`
}

func invalidApplicationTokenErr() error {
	return errs.Unauthorized("invalid_token", "应用访问令牌无效或已过期")
}

// VerifyInstallationTokenTx checks a live installation access token and required scope inside tx.
func VerifyInstallationTokenTx(ctx context.Context, tx *sql.Tx, caller Caller, requiredScope string) error {
	subject := caller.Subject
	if subject.Kind() != authz.Installation || subject.TenantID() == "" || subject.ApplicationID() == "" ||
		subject.InstallationID() == "" || caller.InstallationTokenDigest == ([32]byte{}) {
		return invalidApplicationTokenErr()
	}
	var rawScopes []byte
	err := tx.QueryRowContext(ctx, `SELECT array_to_json(t.scopes)
		FROM application_access_tokens t
		JOIN application_installations i ON (i.tenant_id, i.id) = (t.tenant_id, t.installation_id)
		JOIN applications a ON a.id = i.application_id
		WHERE t.digest = $1 AND t.expires_at > clock_timestamp() AND i.revoked_at IS NULL
		AND t.credential_revision = i.credential_revision AND t.scopes <@ i.authorized_scopes AND t.scopes <@ a.scopes
		AND i.tenant_id = $2 AND i.id = $3 AND i.application_id = $4`,
		caller.InstallationTokenDigest[:], subject.TenantID(), subject.InstallationID(), subject.ApplicationID()).Scan(&rawScopes)
	if errors.Is(err, sql.ErrNoRows) {
		return invalidApplicationTokenErr()
	}
	if err != nil {
		return err
	}
	var scopes []string
	if err := json.Unmarshal(rawScopes, &scopes); err != nil {
		return err
	}
	if requiredScope != "" && !slices.Contains(scopes, requiredScope) {
		return errs.Forbidden("insufficient_scope", "应用访问令牌未获得此权限")
	}
	return nil
}

// FindPanoramaMetricViewTx loads a panorama view for ad-hoc member queries (adHoc=true)
// or saved chart reads (adHoc=false, allowing space-shared views for authorized installations).
func FindPanoramaMetricViewTx(ctx context.Context, tx *sql.Tx, caller Caller, viewID string, adHoc bool) (MetricPanoramaView, error) {
	if caller.Subject.Kind() == 0 && caller.InstallationTokenDigest != ([32]byte{}) {
		return MetricPanoramaView{}, invalidApplicationTokenErr()
	}
	if adHoc || caller.Subject.Kind() != authz.Installation {
		stored, err := findPanoramaView(ctx, tx, caller.Subject, viewID)
		if err != nil {
			return MetricPanoramaView{}, err
		}
		return metricPanoramaViewFromStored(stored), nil
	}
	scope, err := authz.NewTenantContext(tx, caller.Subject, caller.Subject.TenantID(), "metric_chart.read_panorama_host")
	if errors.Is(err, authz.ErrSubjectNotAllowed) {
		return MetricPanoramaView{}, applicationOperationForbidden()
	}
	if errors.Is(err, authz.ErrInvalidContext) {
		return MetricPanoramaView{}, invalidApplicationTokenErr()
	}
	if err != nil {
		return MetricPanoramaView{}, err
	}
	if err := VerifyInstallationTokenTx(ctx, scope.Transaction(), caller, scope.Permission().InstallationScope); err != nil {
		return MetricPanoramaView{}, err
	}
	query := `SELECT v.id, v.space_id, v.visibility, v.settings
		FROM panorama_views v
		JOIN active_spaces s ON (s.tenant_id, s.id) = (v.tenant_id, v.space_id)
		WHERE (v.tenant_id, v.id) = ($1, $2) AND ` + applicationPanoramaMetricVisibilitySQL
	stored, found, err := platformdb.ScanOptional(
		scope.Transaction().QueryRowContext(ctx, query, scope.TenantID(), viewID),
		scanPanoramaView,
	)
	if err != nil {
		return MetricPanoramaView{}, err
	}
	if !found {
		return MetricPanoramaView{}, panoramaViewMissing()
	}
	return metricPanoramaViewFromStored(stored), nil
}

func loadMetricCatalogEntriesTx(
	ctx context.Context,
	tx *sql.Tx,
	caller Caller,
	permissionID string,
	sources []ViewSource,
	includeProject bool,
) ([]panoramaSourceCatalogEntry, error) {
	if len(sources) == 0 {
		return nil, nil
	}
	if caller.Subject.Kind() == 0 && caller.InstallationTokenDigest != ([32]byte{}) {
		return nil, invalidApplicationTokenErr()
	}
	scope, err := authz.NewTenantContext(tx, caller.Subject, caller.Subject.TenantID(), permissionID)
	if errors.Is(err, authz.ErrSubjectNotAllowed) {
		return nil, applicationOperationForbidden()
	}
	if errors.Is(err, authz.ErrInvalidContext) {
		if caller.Subject.Kind() == authz.Installation {
			return nil, invalidApplicationTokenErr()
		}
		return nil, panoramaViewMissing()
	}
	if err != nil {
		return nil, err
	}
	projectIDs := make([]string, 0, len(sources))
	typeIDs := make([]string, 0, len(sources))
	for _, s := range sources {
		projectIDs = append(projectIDs, s.ProjectID)
		typeIDs = append(typeIDs, s.TypeID)
	}
	var rows *sql.Rows
	if scope.Subject().Kind() == authz.Installation {
		if err := VerifyInstallationTokenTx(ctx, scope.Transaction(), caller, scope.Permission().InstallationScope); err != nil {
			return nil, err
		}
		query := `SELECT ` + projectRowColumns + `, requested.position, p.current_config_revision, 'application'::text,
			CASE WHEN $5::boolean AND EXISTS (
				SELECT 1 FROM space_effective_members member
				WHERE (member.tenant_id,member.space_id,member.member_id) = (p.tenant_id,p.space_id,$2)
			) THEN space.name ELSE '' END, ` + projectTypeColumns + `
			FROM unnest($3::text[],$4::text[]) WITH ORDINALITY requested(project_id,type_id,position)
			JOIN active_projects p ON (p.tenant_id,p.id) = ($1,requested.project_id)
			JOIN application_project_grants grant_row ON (grant_row.tenant_id,grant_row.project_id,grant_row.installation_id) = (p.tenant_id,p.id,$6)
			JOIN spaces space ON (space.tenant_id,space.id) = (p.tenant_id,p.space_id)
			JOIN entity_types t ON (t.tenant_id,t.project_id,t.id) = (p.tenant_id,p.id,requested.type_id)
			WHERE p.current_config_revision IS NOT NULL AND cardinality(t.read_group_ids)=0
			ORDER BY requested.position`
		rows, err = scope.Transaction().QueryContext(ctx, query,
			scope.TenantID(), "", projectIDs, typeIDs, includeProject, scope.Subject().InstallationID())
	} else {
		groupGrant := authzsql.ActivePermissionGroup(
			authzsql.Ref("t.tenant_id"),
			authzsql.Ref("t.project_id"),
			authzsql.Param(2),
			authzsql.GroupIDsColumn(authzsql.Table("t")),
		)
		query := `SELECT ` + projectRowColumns + `, requested.position, p.current_config_revision, grant_row.role,
			CASE WHEN $5::boolean AND EXISTS (
				SELECT 1 FROM space_effective_members member
				WHERE (member.tenant_id,member.space_id,member.member_id) = (p.tenant_id,p.space_id,$2)
			) THEN space.name ELSE '' END, ` + projectTypeColumns + `
			FROM unnest($3::text[],$4::text[]) WITH ORDINALITY requested(project_id,type_id,position)
			JOIN active_projects p ON (p.tenant_id,p.id) = ($1,requested.project_id)
			JOIN project_members grant_row ON (grant_row.tenant_id,grant_row.project_id,grant_row.member_id)=(p.tenant_id,p.id,$2)
			JOIN spaces space ON (space.tenant_id,space.id) = (p.tenant_id,p.space_id)
			JOIN entity_types t ON (t.tenant_id,t.project_id,t.id) = (p.tenant_id,p.id,requested.type_id)
			WHERE p.current_config_revision IS NOT NULL AND ` + tenantMemberActiveSQL + `
			AND (grant_row.role='admin' OR cardinality(t.read_group_ids)=0 OR ` + groupGrant + `)
			ORDER BY requested.position`
		rows, err = scope.Transaction().QueryContext(ctx, query,
			scope.TenantID(), scope.Subject().MemberID(), projectIDs, typeIDs, includeProject)
	}
	if err != nil {
		return nil, err
	}
	accessByProject := make(map[string]readAccess)
	entries, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (panoramaSourceCatalogEntry, error) {
		var entry panoramaSourceCatalogEntry
		var project projectRow
		var position int
		var role string
		kind, err := scanEntityTypeWithPrefix(row, append(project.targets(), &position, &entry.revision, &role, &entry.spaceName)...)
		if err != nil {
			return entry, err
		}
		entry.source, entry.kind, entry.project = sources[position-1], kind, project.value()
		access, found := accessByProject[entry.project.ID]
		if !found {
			access = newReadAccess(scope.Transaction(), caller.Subject, entry.project.ID)
			access.admin = role == "admin"
			access.projectEditor = role == "editor"
			accessByProject[entry.project.ID] = access
		}
		entry.access = access
		return entry, nil
	})
	if err != nil {
		return nil, err
	}
	return entries, nil
}

func wrapMetricSources(raw []panoramaQuerySource) []MetricSource {
	out := make([]MetricSource, len(raw))
	for i := range raw {
		out[i] = MetricSource{raw: raw[i]}
	}
	return out
}

func unwrapMetricSources(sources []MetricSource) []panoramaQuerySource {
	out := make([]panoramaQuerySource, len(sources))
	for i := range sources {
		out[i] = sources[i].raw
	}
	return out
}

// LoadPanoramaMetricSourcesTx loads panorama sources and read projection stamps for a view.
// When filterSpaceID is non-empty, catalog entries outside that space are filtered out (used by space-scoped metric boards).
func LoadPanoramaMetricSourcesTx(
	ctx context.Context,
	tx *sql.Tx,
	caller Caller,
	view MetricPanoramaView,
	permissionID string,
	filterSpaceID string,
	requireComplete bool,
	missingCode string,
	includeProject bool,
) (displaySources []MetricSource, stamps []ReadSourceStamp, operationSources []MetricSource, operationKinds map[string]string, err error) {
	catalog, err := loadMetricCatalogEntriesTx(ctx, tx, caller, permissionID, view.Sources, includeProject)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	if filterSpaceID != "" {
		catalog = slices.DeleteFunc(catalog, func(entry panoramaSourceCatalogEntry) bool {
			return entry.project.SpaceID != filterSpaceID
		})
	}
	catalog, stale := usableSourceCatalog(catalog)
	if stale {
		return nil, nil, nil, nil, errs.Conflict("metric_chart_unavailable", "图表来源筛选已失效，请重新绑定")
	}
	if requireComplete && !catalogCoversPublished(view.Sources, catalog) {
		if missingCode == "panorama_view_not_found" {
			return nil, nil, nil, nil, panoramaViewMissing()
		}
		return nil, nil, nil, nil, errs.Conflict("metric_chart_unavailable", "图表的数据源不存在、不可访问或超出看板范围")
	}
	stored := view.toStored()
	rawSources := panoramaQuerySourcesFromCatalog(stored, catalog, includeProject)
	stamps, projectedRaw, operationKinds, err := panoramaRecordReadProjection(ctx, tx, caller.Subject, stored, rawSources)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	return wrapMetricSources(rawSources), stamps, wrapMetricSources(projectedRaw), operationKinds, nil
}

func catalogCoversPublished(published []ViewSource, catalog []panoramaSourceCatalogEntry) bool {
	visible := make(map[[2]string]bool, len(catalog))
	for _, entry := range catalog {
		visible[[2]string{entry.source.ProjectID, entry.source.TypeID}] = true
	}
	return !slices.ContainsFunc(published, func(s ViewSource) bool {
		return !visible[[2]string{s.ProjectID, s.TypeID}]
	})
}

// LoadCrossProjectMetricSourcesTx loads and validates cross-project metric board sources and mapped column kinds.
func LoadCrossProjectMetricSourcesTx(
	ctx context.Context,
	tx *sql.Tx,
	caller Caller,
	boardProjectID, boardSpaceID string,
	sources []ViewSource,
	columns []ViewColumn,
) ([]MetricSource, map[string]string, error) {
	unavailable := func() error {
		return errs.Conflict("metric_chart_unavailable", "图表的数据源不存在、不可访问或超出看板范围")
	}
	catalog, err := loadMetricCatalogEntriesTx(ctx, tx, caller, "metric_chart.read_sources", sources, true)
	if err != nil {
		return nil, nil, err
	}
	catalog, _ = usableSourceCatalog(catalog)
	if len(catalog) != len(sources) || (boardProjectID == "" && slices.ContainsFunc(catalog, func(entry panoramaSourceCatalogEntry) bool {
		return entry.project.SpaceID != boardSpaceID
	})) {
		return nil, nil, unavailable()
	}
	bySource := make(map[[2]string]panoramaSourceCatalogEntry, len(catalog))
	for _, entry := range catalog {
		bySource[[2]string{entry.source.ProjectID, entry.source.TypeID}] = entry
	}
	kinds := make(map[string]string, len(columns))
	for _, column := range columns {
		for _, mapping := range column.Mappings {
			entry := bySource[[2]string{mapping.ProjectID, mapping.TypeID}]
			idx := slices.IndexFunc(entry.kind.Fields, func(f fieldDef) bool { return f.ID == mapping.FieldID })
			if idx < 0 {
				return nil, nil, unavailable()
			}
			field := entry.kind.Fields[idx]
			allowed, err := allowsSourceFieldRead(ctx, entry.access, field)
			if err != nil {
				return nil, nil, err
			}
			kind := panoramaFieldKind(field)
			switch kind {
			case "text", "number", "percentage", "date", "boolean", "select":
			default:
				return nil, nil, unavailable()
			}
			if prev := kinds[column.ID]; !allowed || (prev != "" && prev != kind) {
				return nil, nil, unavailable()
			}
			kinds[column.ID] = kind
		}
	}
	stored := storedPanoramaView{Sources: sources, Columns: columns, ColumnKinds: kinds}
	rawSources := panoramaQuerySourcesFromCatalog(stored, catalog, true)
	return wrapMetricSources(rawSources), kinds, nil
}

func allowsSourceFieldRead(ctx context.Context, access readAccess, field fieldDef) (bool, error) {
	if access.admin || !field.hasReadRestrictions() {
		return true, nil
	}
	return access.matchesGroups(ctx, field.ReadGroupIDs)
}

// LoadProjectMetricSourcesTx loads single-project metric sources for project views, project boards, and detail charts.
// A nil allowedTypeIDs slice selects all readable types in the project; an empty non-nil slice selects none.
func LoadProjectMetricSourcesTx(
	ctx context.Context,
	tx *sql.Tx,
	caller Caller,
	project panoramaquery.Project,
	spaceName string,
	admin, editor bool,
	allowedTypeIDs []string,
	configRevision int64,
	requestedColumnIDs []string,
	isObjectQuery bool,
) ([]MetricSource, map[string]string, error) {
	access := newReadAccess(tx, caller.Subject, project.ID)
	access.admin = admin
	access.projectEditor = editor

	groupGrant := authzsql.ActivePermissionGroup(
		authzsql.Ref("t.tenant_id"),
		authzsql.Ref("t.project_id"),
		authzsql.Param(5),
		authzsql.GroupIDsColumn(authzsql.Table("t")),
	)
	query := `SELECT ` + projectTypeColumns + ` FROM entity_types t
		WHERE t.tenant_id = $1 AND t.project_id = $2
		AND ($3::text[] IS NULL OR t.id = ANY($3::text[]))
		AND ($4::boolean OR cardinality(t.read_group_ids) = 0 OR ` + groupGrant + `)
		ORDER BY t.position, t.id`
	rows, err := tx.QueryContext(ctx, query, access.tenantID(), project.ID, allowedTypeIDs, access.admin, access.memberID())
	if err != nil {
		return nil, nil, err
	}
	types, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (entityTypeDef, error) {
		return scanEntityTypeWithPrefix(row)
	})
	if err != nil {
		return nil, nil, err
	}
	rawSources := make([]panoramaQuerySource, 0, len(types))
	kinds := make(map[string]string)
	unavailable := make(map[string]bool)
	for _, kind := range types {
		src := panoramaQuerySource{
			source:              ViewSource{ProjectID: project.ID, TypeID: kind.ID},
			access:              access,
			project:             project,
			spaceName:           spaceName,
			typeName:            kind.Name,
			configRevision:      configRevision,
			isTask:              kind.IsTask,
			typeUnrestricted:    entityTypeUnrestricted(kind),
			overallSchedule:     kind.OverallSchedule,
			teamWorkloadEnabled: kind.ActionPolicy != nil && kind.ActionPolicy.TeamWorkload != nil,
			catalogFields:       kind.Fields,
		}
		if !isObjectQuery {
			for _, field := range kind.Fields {
				if !slices.Contains(requestedColumnIDs, field.ID) {
					continue
				}
				allowed, err := allowsSourceFieldRead(ctx, access, field)
				if err != nil {
					return nil, nil, err
				}
				fieldKind := panoramaFieldKind(field)
				if prev := kinds[field.ID]; !allowed || (prev != "" && prev != fieldKind) {
					unavailable[field.ID] = true
					continue
				}
				kinds[field.ID] = fieldKind
				src.mappings = append(src.mappings, panoramaQueryColumn{id: field.ID, field: field})
			}
		}
		rawSources = append(rawSources, src)
	}
	if !isObjectQuery {
		for id := range unavailable {
			delete(kinds, id)
		}
	}
	return wrapMetricSources(rawSources), kinds, nil
}

// VisibleFixedMembersTx returns the visible fixed-view members across sources.
func VisibleFixedMembersTx(ctx context.Context, tx *sql.Tx, subject authz.Subject, sources []MetricSource) ([]ViewRecordRef, error) {
	return panoramaVisibleFixedMembers(ctx, tx, subject, unwrapMetricSources(sources))
}

// RecordReadRevision computes the panorama record read revision hash used by metric board panorama sources.
func RecordReadRevision(
	scope string,
	view MetricPanoramaView,
	stamps []ReadSourceStamp,
	operations ViewOperations,
	kinds map[string]string,
	fixedMembers []ViewRecordRef,
) (panoramaquery.ReadRevision, error) {
	return panoramaRecordReadRevision(scope, view.toStored(), stamps, operations, kinds, fixedMembers)
}

// CompileOperationFilter validates and compiles a mapped-column RecordQueryFilter into a JSONB array.
func CompileOperationFilter(filter panoramaquery.RecordQueryFilter, kinds map[string]string) ([]byte, error) {
	nodes, err := compilePanoramaOperationFilter(filter, kinds)
	if err != nil {
		return nil, err
	}
	return json.Marshal(nodes)
}

// ValidDefaultOperations reports whether operations are valid against kinds.
func ValidDefaultOperations(operations ViewOperations, kinds map[string]string) bool {
	return validPanoramaDefaultOperations(operations, kinds)
}

// NormalizeRecordQueryFilter validates and canonicalizes a RecordQueryFilter tree.
func NormalizeRecordQueryFilter(input *panoramaquery.RecordQueryFilter) (*panoramaquery.RecordQueryFilter, error) {
	return configengine.NormalizeBasicRecordQueryFilter(input)
}

// ValidateTaskOwnerNodeTx verifies that nodeID is an accessible manual node on recordID's current workflow.
func ValidateTaskOwnerNodeTx(
	ctx context.Context,
	tx *sql.Tx,
	subject authz.Subject,
	projectID string,
	admin, editor bool,
	recordID, nodeID string,
) error {
	if !configIdentifier.MatchString(nodeID) {
		return errs.Invalid("invalid_task_owner_node", "请选择有效的所属节点")
	}
	notFound := func() error {
		return errs.Concealed("record_node_task_not_found", "当前流程节点不存在或无法访问")
	}
	flow, err := recordNodeFlow(ctx, tx, subject.TenantID(), projectID, recordID)
	if err != nil {
		return err
	}
	if flow == nil || flow.NodeFlow == nil {
		return notFound()
	}
	idx := slices.IndexFunc(flow.NodeFlow.Nodes, func(n workflowNode) bool {
		return n.ID == nodeID && n.Completion != panoramaquery.AutomaticNodeCompletion
	})
	if idx < 0 {
		return notFound()
	}
	node := flow.NodeFlow.Nodes[idx]
	if !node.Restricted || admin {
		return nil
	}
	if subject.Kind() == authz.Installation {
		return notFound()
	}
	access := newReadAccess(tx, subject, projectID)
	access.admin = admin
	access.projectEditor = editor
	record, err := loadNodeRecord(ctx, tx, subject.TenantID(), projectID, recordID)
	if err != nil {
		return err
	}
	var explicit []string
	if effectiveNodeAssigneeMode(node) != panoramaquery.NodeAssigneeModeRoleLinked {
		sets, err := loadRecordNodeAssigneeSets(ctx, tx, subject.TenantID(), projectID, recordID)
		if err != nil {
			return err
		}
		explicit = sets[nodeID]
	}
	var callerEditor []string
	if admin || editor {
		callerEditor = []string{access.memberID()}
	}
	owner := recordNodeAssigneesFromEditors(record.roleAssignments, node, explicit, callerEditor)[access.memberID()]
	readable, err := canReadRecordManualNode(ctx, access, record, node, owner)
	if err != nil {
		return err
	}
	if !readable {
		return notFound()
	}
	return nil
}

// ExpandMetricObjectsTx loads, allocates, and enriches authorized child/schedule/contributor metric objects.
func ExpandMetricObjectsTx(
	ctx context.Context,
	tx *sql.Tx,
	subject authz.Subject,
	sources []MetricSource,
	object, search string,
	includeDirectSubtasks bool,
	teamMembers map[string]map[string]bool,
	calendar WorkCalendar,
	dateRange *panoramaquery.MetricDateRange,
	actualDateRange *panoramaquery.MetricDateRange,
	usesActualMinutes bool,
) ([]MetricObjectRow, error) {
	byContributor := object == metricObjectNodeContributor || object == metricObjectSubtaskContributor
	baseObject := object
	switch object {
	case metricObjectNodeContributor:
		baseObject = metricObjectNode
	case metricObjectSubtaskContributor:
		baseObject = metricObjectSubtask
	}
	usesMemberSchedule := baseObject == metricObjectNodePersonalPlan ||
		baseObject == workloadObjectNodePersonal ||
		baseObject == workloadObjectNodeTeam ||
		baseObject == workloadObjectWorkItemPersonal ||
		baseObject == workloadObjectWorkItemTeam
	if usesMemberSchedule && subject.Kind() == authz.Installation {
		return nil, applicationOperationForbidden()
	}

	rawSources := unwrapMetricSources(sources)
	teamScope := panoramaWorkloadTeamScope(teamMembers)
	parentsBySource := make([][]panoramaMetricObjectRow, len(sources))
	parentCount := 0
	workItemWorkload := baseObject == workloadObjectWorkItemPersonal || baseObject == workloadObjectWorkItemTeam
	teamWorkload := baseObject == workloadObjectNodeTeam || baseObject == workloadObjectWorkItemTeam
	expandSubtasks := workItemWorkload && includeDirectSubtasks

	for index, src := range sources {
		raw := rawSources[index]
		if members := teamScope.forProject(raw.access.projectID); members != nil && len(members) == 0 {
			continue
		}
		if teamWorkload && !raw.teamWorkloadEnabled && !expandSubtasks {
			continue
		}
		if workItemWorkload && !raw.isTask && raw.overallSchedule == nil && !expandSubtasks {
			continue
		}
		parents, err := queryMetricObjectParents(ctx, tx, src, index, search, panoramaquery.MaxPanoramaMetricObjectParents-parentCount)
		if err != nil {
			return nil, err
		}
		parentCount += len(parents)
		if parentCount > panoramaquery.MaxPanoramaMetricObjectParents {
			return nil, errs.Invalid("panorama_metric_object_limit", "全景指标的上级工作项超过 500 条，请缩小查询范围")
		}
		parentsBySource[index] = parents
	}

	var internalRows []panoramaMetricObjectRow
	actualEligible := make([]bool, 0)
	if workItemWorkload {
		var err error
		internalRows, err = loadPanoramaRecordWorkloads(ctx, tx, subject, rawSources, parentsBySource, teamWorkload, expandSubtasks, teamScope, false)
		if err != nil {
			return nil, err
		}
		actualEligible = make([]bool, len(internalRows))
	} else {
		if baseObject == workloadObjectNodeTeam {
			if err := filterPanoramaNodeTeamWorkloadParents(ctx, tx, rawSources, parentsBySource); err != nil {
				return nil, err
			}
		}
		for index, parents := range parentsBySource {
			if len(parents) == 0 {
				continue
			}
			raw := rawSources[index]
			if baseObject == metricObjectSubtask {
				tasks, err := queryMetricSubtasks(ctx, tx, raw, index, parents, panoramaquery.MaxPanoramaMetricObjects-len(internalRows))
				if err != nil {
					return nil, err
				}
				if len(internalRows)+len(tasks) > panoramaquery.MaxPanoramaMetricObjects {
					return nil, panoramaMetricObjectsLimit()
				}
				for range tasks {
					actualEligible = append(actualEligible, true)
				}
				internalRows = append(internalRows, tasks...)
				continue
			}
			for _, parent := range parents {
				remaining := panoramaquery.MaxPanoramaMetricObjects - len(internalRows)
				var nodes []panoramaMetricObjectRow
				var eligible []bool
				var err error
				switch baseObject {
				case metricObjectNode:
					nodes, eligible, err = projectMetricNodes(ctx, raw.access, parent, remaining)
				case metricObjectNodePersonalPlan:
					nodes, err = projectPanoramaNodePlansMode(ctx, raw.access, parent, remaining, false, false, nil)
					eligible = make([]bool, len(nodes))
				case workloadObjectNodePersonal:
					nodes, err = projectPanoramaNodePlansMode(ctx, raw.access, parent, remaining, true, false, raw.workloadNodeIDs)
					eligible = make([]bool, len(nodes))
				case workloadObjectNodeTeam:
					nodes, err = projectPanoramaMetricTeamWorkload(ctx, raw.access, parent, teamScope.forProject(raw.access.projectID),
						remaining, false, raw.workloadNodeIDs)
					eligible = make([]bool, len(nodes))
				}
				if err != nil {
					return nil, err
				}
				internalRows = append(internalRows, nodes...)
				actualEligible = append(actualEligible, eligible...)
			}
		}
	}

	if !byContributor {
		if err := allocatePanoramaMetricObjects(ctx, calendar.raw, internalRows, dateRange); err != nil {
			return nil, err
		}
	}

	out := make([]MetricObjectRow, len(internalRows))
	for i, r := range internalRows {
		var schedules []MetricSchedule
		if r.personalWorkloadSchedules != nil {
			schedules = make([]MetricSchedule, len(r.personalWorkloadSchedules))
			for j, part := range r.personalWorkloadSchedules {
				schedules[j] = MetricSchedule{
					StartDate:       part.StartDate,
					DueDate:         part.DueDate,
					EstimateMinutes: part.EstimateMinutes,
				}
			}
		}
		out[i] = MetricObjectRow{
			ProjectID:                 r.projectID,
			RecordID:                  r.recordID,
			ParentRecordID:            r.parentRecordID,
			NodeID:                    r.nodeID,
			Name:                      r.name,
			Status:                    r.status,
			EstimateMinutes:           r.estimateMinutes,
			PlannedStartDate:          r.plannedStartDate,
			PlannedDueDate:            r.plannedDueDate,
			AllocatedMinutes:          r.allocatedMinutes,
			MemberID:                  r.memberID,
			SourceIndex:               r.sourceIndex,
			RecordTypeID:              r.recordTypeID,
			RecordTypeName:            r.recordTypeName,
			RecordTitle:               r.recordTitle,
			RecordStatus:              r.recordStatus,
			RecordCreatedAt:           r.recordCreatedAt,
			PersonalPlanScope:         r.personalPlanScope,
			PersonalWorkloadSchedules: schedules,
		}
	}

	if usesActualMinutes || byContributor {
		return loadMetricActualTime(ctx, tx, subject, rawSources, out, actualEligible, actualDateRange, byContributor)
	}
	return out, nil
}

func queryMetricObjectParents(
	ctx context.Context,
	tx *sql.Tx,
	src MetricSource,
	sourceIndex int,
	search string,
	remaining int,
) ([]panoramaMetricObjectRow, error) {
	raw := src.raw
	if src.ParentFilter.BoardRejected {
		return nil, nil
	}
	if src.ParentFilter.HasFormulaFilter && len(src.ParentFilter.FormulaRecordIDs) == 0 {
		return nil, nil
	}
	sourceFilterJSON, err := compileSourceFilterJSON(raw.source.Filter, raw.catalogFields)
	if err != nil {
		return nil, err
	}
	parentJSON, err := json.Marshal(src.ParentFilter)
	if err != nil {
		return nil, err
	}
	lifecycle := authzsql.RecordLifecycle(authzsql.Table("r"), authzsql.Active)
	rowVisible := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(4), authzsql.Ref("false"), authzsql.Active)
	fieldReadable := `(($12::boolean AND project_public_field_allows(filter_field.read_role_ids,filter_field.read_group_ids)) OR (NOT $12::boolean AND ` + authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("filter_field"), authzsql.Param(4), authzsql.Param(5)) + `))`
	searchReadable := `(($12::boolean AND project_public_field_allows(search_field.read_role_ids,search_field.read_group_ids)) OR (NOT $12::boolean AND ` + authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("search_field"), authzsql.Param(4), authzsql.Param(5)) + `))`
	unrestricted := raw.access.admin || raw.typeUnrestricted

	query := `SELECT r.id, r.title, r.status, r.created_at
		FROM jsonb_to_record($10::jsonb) AS p(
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
		JOIN records r ON r.tenant_id = $1 AND r.project_id = $2 AND r.type_id = $3
		WHERE ` + lifecycle + `
		AND (($12::boolean AND ` + authzsql.PublicRowVisible(authzsql.Table("r"), authzsql.Active) + `)
			OR (NOT $12::boolean AND ($6::boolean OR ` + rowVisible + `)))
		AND ($7::text = '' OR EXISTS (SELECT 1 FROM panorama_view_records pinned
			WHERE (pinned.tenant_id, pinned.view_id, pinned.project_id, pinned.record_id) = (r.tenant_id, $7::text, r.project_id, r.id)))
		AND (COALESCE(p.fixed_project_view_id, '') = '' OR EXISTS (SELECT 1 FROM project_view_records pv
			WHERE (pv.tenant_id, pv.project_id, pv.view_id, pv.record_id) = (r.tenant_id, r.project_id, p.fixed_project_view_id, r.id)))
		AND (NOT COALESCE(p.has_formula_filter, false) OR r.id = ANY(COALESCE(p.formula_record_ids, '{}'::uuid[])))
		AND (COALESCE(p.status_id, '') = '' OR CASE WHEN COALESCE(p.status_is_category, false) THEN EXISTS (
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
		AND (p.board_created_from IS NULL OR r.created_at >= p.board_created_from)
		AND (p.board_created_before IS NULL OR r.created_at < p.board_created_before)
		AND (COALESCE(cardinality(p.board_assignee_member_ids), 0) = 0 OR EXISTS (SELECT 1 FROM record_assignees ba
			WHERE (ba.tenant_id, ba.project_id, ba.record_id) = (r.tenant_id, r.project_id, r.id)
			AND ba.member_id = ANY(p.board_assignee_member_ids)))
		AND ($8::text = '' OR strpos(lower(r.title), lower($8::text)) > 0)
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
		AND ($9::jsonb IS NULL OR ` + sqlFilterNodesCTEPrefix + `$9::jsonb` + sqlFilterLeafRPrefix + fieldReadable + sqlFilterLeafRBody + sqlFilterNodesRollupSuffix + `)
		AND (p.view_native_filter IS NULL OR ` + sqlFilterNodesCTEPrefix + `p.view_native_filter` + sqlFilterLeafRPrefix + fieldReadable + sqlFilterLeafRBody + sqlFilterNodesRollupSuffix + `)
		AND (p.mapped_op_filter IS NULL OR ` + sqlParentOpFilterEval + `)
		LIMIT $11`
	rows, err := tx.QueryContext(ctx, query,
		raw.access.tenantID(), raw.source.ProjectID, raw.source.TypeID,
		raw.access.memberID(), raw.access.admin, unrestricted,
		raw.fixedViewID, search, sourceFilterJSON, string(parentJSON), remaining+1, raw.access.publicMetricOnly)
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, func(row platformdb.RowScanner) (panoramaMetricObjectRow, error) {
		parent := panoramaMetricObjectRow{
			projectID:      raw.source.ProjectID,
			sourceIndex:    sourceIndex,
			recordTypeID:   raw.source.TypeID,
			recordTypeName: raw.typeName,
		}
		err := row.Scan(&parent.recordID, &parent.recordTitle, &parent.recordStatus, &parent.recordCreatedAt)
		parent.parentRecordID = parent.recordID
		parent.recordCreatedAt = parent.recordCreatedAt.UTC()
		return parent, err
	})
}

func projectMetricNodes(
	ctx context.Context,
	access readAccess,
	parent panoramaMetricObjectRow,
	remaining int,
) ([]panoramaMetricObjectRow, []bool, error) {
	tx, tenantID, projectID := access.tx, access.tenantID(), access.projectID
	flow, err := recordNodeFlow(ctx, tx, tenantID, projectID, parent.recordID)
	if err != nil || flow == nil || flow.NodeFlow == nil {
		return nil, nil, err
	}
	statuses, err := loadPanoramaNodePlanStatuses(ctx, access, nodeRecord{id: parent.recordID, status: parent.recordStatus}, *flow)
	if err != nil {
		return nil, nil, err
	}
	hasRestricted := slices.ContainsFunc(flow.NodeFlow.Nodes, func(n workflowNode) bool { return n.Restricted })
	var record nodeRecord
	var sets map[string][]string
	var linkedEditors, manualEditors []string
	var managesRestricted bool
	if !access.publicMetricOnly && !access.admin && hasRestricted && access.subject.Kind() != authz.Installation {
		record, err = loadNodeRecord(ctx, tx, tenantID, projectID, parent.recordID)
		if err != nil {
			return nil, nil, err
		}
		if record.archivedAt == nil {
			delegation, err := resolveBusinessLineNodeGrant(ctx, access, record)
			if err != nil {
				return nil, nil, err
			}
			managesRestricted = delegation == panoramaquery.BusinessLineNodeSuperAdmin
		}
		if !managesRestricted {
			if slices.ContainsFunc(flow.NodeFlow.Nodes, func(n workflowNode) bool {
				return n.Restricted && n.Completion != panoramaquery.AutomaticNodeCompletion && effectiveNodeAssigneeMode(n) != panoramaquery.NodeAssigneeModeRoleLinked
			}) {
				sets, err = loadRecordNodeAssigneeSets(ctx, tx, tenantID, projectID, parent.recordID)
				if err != nil {
					return nil, nil, err
				}
			}
			var roleMembers []string
			for _, m := range record.roleAssignments {
				roleMembers = append(roleMembers, m...)
			}
			if len(roleMembers) > 0 && slices.ContainsFunc(flow.NodeFlow.Nodes, func(n workflowNode) bool {
				return n.Restricted && n.Completion != panoramaquery.AutomaticNodeCompletion && effectiveNodeAssigneeMode(n) == panoramaquery.NodeAssigneeModeRoleLinked
			}) {
				linkedEditors, err = recordNodeProjectEditors(ctx, tx, tenantID, projectID, roleMembers)
				if err != nil {
					return nil, nil, err
				}
			}
			if sets != nil || slices.ContainsFunc(flow.NodeFlow.Nodes, func(n workflowNode) bool {
				return n.Restricted && n.Completion != panoramaquery.AutomaticNodeCompletion && effectiveNodeAssigneeMode(n) != panoramaquery.NodeAssigneeModeRoleLinked
			}) {
				selected := slices.Clone(roleMembers)
				for _, m := range sets {
					selected = append(selected, m...)
				}
				manualEditors, err = recordNodeAssignableEditors(ctx, tx, tenantID, projectID, parent.recordID, selected)
				if err != nil {
					return nil, nil, err
				}
			}
		}
	}
	var rows []panoramaMetricObjectRow
	var eligible []bool
	for _, node := range flow.NodeFlow.Nodes {
		if node.Restricted {
			if access.publicMetricOnly || node.Completion == panoramaquery.AutomaticNodeCompletion || access.subject.Kind() == authz.Installation {
				continue
			}
			if !access.admin && !managesRestricted {
				if record.archivedAt != nil {
					continue
				}
				editors := manualEditors
				if effectiveNodeAssigneeMode(node) == panoramaquery.NodeAssigneeModeRoleLinked {
					editors = linkedEditors
				}
				assigned := recordNodeAssigneesFromEditors(record.roleAssignments, node, sets[node.ID], editors)[access.memberID()]
				if !assigned {
					continue
				}
			}
		}
		if len(rows) >= remaining {
			return nil, nil, panoramaMetricObjectsLimit()
		}
		row := parent
		row.nodeID, row.name, row.status = node.ID, node.Name, statuses[node.ID]
		rows = append(rows, row)
		eligible = append(eligible, node.Completion != panoramaquery.AutomaticNodeCompletion && !node.Milestone)
	}
	if len(rows) == 0 {
		return nil, nil, nil
	}
	schedules, err := loadRecordPlanNodeSchedules(ctx, tx, tenantID, projectID, parent.recordID)
	if err != nil {
		return nil, nil, err
	}
	byNode := indexBy(schedules, func(s recordPlanNodeSchedule) string { return s.NodeID })
	for i := range rows {
		sched := byNode[rows[i].nodeID].Schedule
		rows[i].plannedStartDate, rows[i].plannedDueDate, rows[i].estimateMinutes = sched.columns()
	}
	return rows, eligible, nil
}

func queryMetricSubtasks(
	ctx context.Context,
	tx *sql.Tx,
	source panoramaQuerySource,
	sourceIndex int,
	parents []panoramaMetricObjectRow,
	remaining int,
) ([]panoramaMetricObjectRow, error) {
	parentIDs := make([]string, 0, len(parents))
	for _, p := range parents {
		parentIDs = append(parentIDs, p.recordID)
	}
	rowVisible := authzsql.RowVisible(authzsql.Table("child"), authzsql.Param(4), authzsql.Param(5), authzsql.NotDeleted)
	query := `SELECT child.id, parent.id, child.type_id, COALESCE(kind.name,''), child.title, child.status,
		child.created_at, child.estimate_minutes,
		COALESCE(to_char(child.planned_start_date, 'YYYY-MM-DD'), ''), COALESCE(to_char(child.planned_due_date, 'YYYY-MM-DD'), '')
		FROM unnest($3::uuid[]) AS picked(id)
		JOIN records parent ON (parent.tenant_id,parent.project_id,parent.id)=($1,$2,picked.id)
		JOIN tasks task ON (task.tenant_id,task.project_id,task.owner_id)=(parent.tenant_id,parent.project_id,parent.id)
		JOIN records child ON (child.tenant_id,child.project_id,child.id)=(task.tenant_id,task.project_id,task.id)
		LEFT JOIN entity_types kind ON (kind.tenant_id,kind.project_id,kind.id)=(child.tenant_id,child.project_id,child.type_id)
		WHERE child.archived_at IS NULL AND (($7::boolean AND ` + authzsql.PublicRowVisible(authzsql.Table("child"), authzsql.Active) + `)
			OR (NOT $7::boolean AND ` + rowVisible + `)) LIMIT $6`
	rows, err := tx.QueryContext(ctx, query,
		source.access.tenantID(), source.source.ProjectID, parentIDs,
		source.access.memberID(), source.access.admin, remaining+1, source.access.publicMetricOnly)
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, func(row platformdb.RowScanner) (panoramaMetricObjectRow, error) {
		task := panoramaMetricObjectRow{projectID: source.source.ProjectID, sourceIndex: sourceIndex}
		err := row.Scan(&task.recordID, &task.parentRecordID, &task.recordTypeID, &task.recordTypeName,
			&task.name, &task.status, &task.recordCreatedAt, &task.estimateMinutes, &task.plannedStartDate, &task.plannedDueDate)
		task.recordTitle, task.recordStatus, task.recordCreatedAt = task.name, task.status, task.recordCreatedAt.UTC()
		return task, err
	})
}

type metricActualTimeProject struct {
	access     readAccess
	rowsByItem map[string][]int
}

type metricActualTimeRule struct {
	id              string
	creatorMemberID string
	rule            *actionRule
	assignee        bool
	roleIDs         []string
}

type metricActualTimeTotal struct {
	ordinal  int
	memberID string
	minutes  int64
	entries  int64
}

func loadMetricActualTime(
	ctx context.Context,
	tx *sql.Tx,
	subject authz.Subject,
	sources []panoramaQuerySource,
	rows []MetricObjectRow,
	eligible []bool,
	dateRange *panoramaquery.MetricDateRange,
	byContributor bool,
) ([]MetricObjectRow, error) {
	if subject.Kind() == authz.Installation {
		return nil, applicationOperationForbidden()
	}
	projects := make(map[string]*metricActualTimeProject)
	for i := range rows {
		rows[i].ActualMinutes = nil
		if !eligible[i] {
			continue
		}
		if rows[i].SourceIndex < 0 || rows[i].SourceIndex >= len(sources) || sources[rows[i].SourceIndex].source.ProjectID != rows[i].ProjectID {
			return nil, errors.New("panorama metric object has no authorized project source")
		}
		proj := projects[rows[i].ProjectID]
		if proj == nil {
			proj = &metricActualTimeProject{access: sources[rows[i].SourceIndex].access, rowsByItem: make(map[string][]int)}
			projects[rows[i].ProjectID] = proj
		}
		proj.rowsByItem[rows[i].RecordID] = append(proj.rowsByItem[rows[i].RecordID], i)
	}
	var startDate, endDate string
	if dateRange != nil {
		startDate, endDate = dateRange.StartDate, dateRange.EndDate
	}
	contributors := []MetricObjectRow{}
	for _, projectID := range slices.Sorted(maps.Keys(projects)) {
		proj := projects[projectID]
		allowed, err := proj.allowedRows(ctx)
		if err != nil {
			return nil, err
		}
		if len(allowed) == 0 {
			continue
		}
		remaining := panoramaquery.MaxPanoramaMetricObjects - len(contributors)
		totals, err := queryMetricActualTimeTotals(ctx, tx, subject.TenantID(), projectID, rows, allowed, startDate, endDate, byContributor, remaining)
		if err != nil {
			return nil, err
		}
		if byContributor && len(totals) > remaining {
			return nil, errs.Invalid("panorama_metric_contributor_limit", "全景指标的贡献人对象超过 5000 条，请缩小查询范围")
		}
		for _, total := range totals {
			if total.ordinal < 1 || total.ordinal > len(allowed) {
				return nil, errors.New("panorama metric totals do not match the authorized objects")
			}
			row := &rows[allowed[total.ordinal-1]]
			if !byContributor {
				minutes := total.minutes
				row.ActualMinutes = &minutes
				continue
			}
			contributor := *row
			minutes, entries := total.minutes, total.entries
			contributor.MemberID = total.memberID
			contributor.EntryCount = &entries
			contributor.ActualMinutes = &minutes
			contributor.EstimateMinutes, contributor.AllocatedMinutes = nil, nil
			contributor.PlannedStartDate, contributor.PlannedDueDate = "", ""
			contributors = append(contributors, contributor)
		}
	}
	if byContributor {
		return contributors, nil
	}
	return rows, nil
}

func (proj metricActualTimeProject) allowedRows(ctx context.Context) ([]int, error) {
	access := proj.access
	query := `SELECT r.id, COALESCE(r.created_by_member_id,''), kind.action_policy->'teamWorkTime',
		EXISTS (SELECT 1 FROM record_assignees a
			WHERE (a.tenant_id,a.project_id,a.record_id,a.member_id)=(r.tenant_id,r.project_id,r.id,$4)), ` + actorRecordActionRolesSQL + `
		FROM records r JOIN entity_types kind ON (kind.tenant_id,kind.project_id,kind.id)=(r.tenant_id,r.project_id,r.type_id)
		WHERE (r.tenant_id,r.project_id)=($1,$2) AND r.id=ANY($3::uuid[]) AND r.archived_at IS NULL
		AND jsonb_typeof(kind.action_policy->'teamWorkTime')='object'`
	dbRows, err := access.tx.QueryContext(ctx, query,
		access.tenantID(), access.projectID, slices.Sorted(maps.Keys(proj.rowsByItem)), access.memberID())
	if err != nil {
		return nil, err
	}
	rules, err := platformdb.ScanRows(dbRows, func(row platformdb.RowScanner) (metricActualTimeRule, error) {
		var item metricActualTimeRule
		var policy, roles []byte
		if err := row.Scan(&item.id, &item.creatorMemberID, &policy, &item.assignee, &roles); err != nil {
			return item, err
		}
		if err := json.Unmarshal(policy, &item.rule); err != nil {
			return item, err
		}
		return item, json.Unmarshal(roles, &item.roleIDs)
	})
	if err != nil {
		return nil, err
	}
	var allowed []int
	for _, item := range rules {
		check := panoramaRecordWorkloadSchedule{
			id:              item.id,
			teamRule:        item.rule,
			creatorMemberID: item.creatorMemberID,
			callerAssignee:  item.assignee,
			callerRoleIDs:   item.roleIDs,
		}
		permitted, err := check.allowsTeamWorkload(ctx, access)
		if err != nil {
			return nil, err
		}
		if permitted {
			allowed = append(allowed, proj.rowsByItem[item.id]...)
		}
	}
	return allowed, nil
}

func queryMetricActualTimeTotals(
	ctx context.Context,
	tx *sql.Tx,
	tenantID, projectID string,
	rows []MetricObjectRow,
	allowed []int,
	startDate, endDate string,
	byContributor bool,
	remaining int,
) ([]metricActualTimeTotal, error) {
	recordIDs := make([]string, 0, len(allowed))
	nodeIDs := make([]string, 0, len(allowed))
	for _, idx := range allowed {
		recordIDs = append(recordIDs, rows[idx].RecordID)
		nodeIDs = append(nodeIDs, rows[idx].NodeID)
	}
	const ctePrefix = `WITH picked AS MATERIALIZED (
		SELECT * FROM unnest($3::uuid[],$4::text[]) WITH ORDINALITY AS object(record_id,node_id,ordinal)
	), current_pins AS MATERIALIZED (
		SELECT r.tenant_id,r.project_id,r.id,r.type_id,r.flow_config_revision,r.flow_key,
			CASE WHEN selected.has_node THEN ` + recordWorkflowEpochForRecordSQL + ` END AS workflow_epoch
		FROM records r JOIN (SELECT record_id,bool_or(node_id <> '') AS has_node FROM picked GROUP BY record_id) selected
			ON selected.record_id=r.id
		WHERE (r.tenant_id,r.project_id)=($1,$2) AND r.archived_at IS NULL
	) `
	const joinMatch = `work_time_entries e ON ` + workTimeEntryRecordMatchSQL + ` AND e.node_id=picked.node_id AND e.voided_at IS NULL
		AND (picked.node_id='' OR (e.workflow_config_revision,e.workflow_type_id,e.workflow_id,e.workflow_epoch)=
			(r.flow_config_revision,r.type_id,r.flow_key,r.workflow_epoch))
		AND e.work_date >= COALESCE(NULLIF($5,'')::date,'-infinity'::date)
		AND e.work_date <= COALESCE(NULLIF($6,'')::date,'infinity'::date)`

	var dbRows *sql.Rows
	var err error
	if byContributor {
		query := ctePrefix + `SELECT picked.ordinal,e.member_id,sum(e.minutes),count(*)
			FROM picked JOIN current_pins r ON r.id=picked.record_id
			JOIN ` + joinMatch + ` GROUP BY picked.ordinal,e.member_id LIMIT $7`
		dbRows, err = tx.QueryContext(ctx, query, tenantID, projectID, recordIDs, nodeIDs, startDate, endDate, remaining+1)
	} else {
		query := ctePrefix + `SELECT picked.ordinal,''::text,COALESCE(sum(e.minutes),0),0::bigint
			FROM picked JOIN current_pins r ON r.id=picked.record_id
			LEFT JOIN ` + joinMatch + ` GROUP BY picked.ordinal`
		dbRows, err = tx.QueryContext(ctx, query, tenantID, projectID, recordIDs, nodeIDs, startDate, endDate)
	}
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(dbRows, func(row platformdb.RowScanner) (metricActualTimeTotal, error) {
		var v metricActualTimeTotal
		err := row.Scan(&v.ordinal, &v.memberID, &v.minutes, &v.entries)
		return v, err
	})
}

// MetricDrilldownCandidate carries one scanned record drilldown candidate row for hydration.
type MetricDrilldownCandidate struct {
	SourceIndex int
	Item        panoramaquery.RecordQueryItem
	TitleKey    string
	SortValue   *string
}

// HydrateDrilldownRowsTx populates field cells (including formulas & rollups), workflow status
// names/categories, and caller-scoped WorkItemRevision snapshots for a page of drilldown candidates.
func HydrateDrilldownRowsTx(
	ctx context.Context,
	tx *sql.Tx,
	subject authz.Subject,
	sources []MetricSource,
	displaySources []MetricSource,
	candidates []MetricDrilldownCandidate,
) ([]panoramaquery.ViewItem, error) {
	if len(candidates) == 0 {
		return []panoramaquery.ViewItem{}, nil
	}
	rawSources := unwrapMetricSources(sources)
	rawDisplay := rawSources
	if displaySources != nil {
		rawDisplay = unwrapMetricSources(displaySources)
	}
	rows := make([]panoramaQueryRow, len(candidates))
	for i, c := range candidates {
		rows[i] = panoramaQueryRow{
			source:    c.SourceIndex,
			item:      c.Item,
			titleKey:  c.TitleKey,
			sortValue: c.SortValue,
		}
	}
	if err := populatePanoramaQueryCells(ctx, tx, rawDisplay, rows); err != nil {
		return nil, err
	}
	if err := populatePanoramaQueryStatuses(ctx, tx, subject.TenantID(), rawSources, rows); err != nil {
		return nil, err
	}
	snapshots, err := projectPanoramaWorkItemSnapshots(ctx, tx, subject, rawSources, rows)
	if err != nil {
		return nil, err
	}
	isApp := subject.Kind() == authz.Installation
	items := make([]panoramaquery.ViewItem, len(rows))
	for i, row := range rows {
		src := rawSources[row.source]
		var viewItem panoramaquery.ViewItem
		if isApp {
			viewItem.ProjectID = src.source.ProjectID
		} else {
			project := src.project
			viewItem.Project = &project
			viewItem.SpaceName = src.spaceName
		}
		viewItem.TypeName = src.typeName
		viewItem.StatusName = row.statusName
		viewItem.StatusCategory = row.statusCategory
		viewItem.StatusColor = row.statusColor
		viewItem.Record = snapshots[i]
		viewItem.DisplayValues = row.displayValues
		items[i] = viewItem
	}
	return items, nil
}

// WorkItemRevisionTargetSpec identifies one (project, record, admin) revision lookup target.
type WorkItemRevisionTargetSpec struct {
	ProjectID string
	RecordID  string
	Admin     bool
}

// LoadWorkItemRevisionsTx computes caller-scoped WorkItemRevisions for active records inside tx.
func LoadWorkItemRevisionsTx(
	ctx context.Context,
	tx *sql.Tx,
	subject authz.Subject,
	specs []WorkItemRevisionTargetSpec,
) (map[[2]string]panoramaquery.WorkItemRevision, error) {
	targets := make([]workItemRevisionTarget, len(specs))
	for i, spec := range specs {
		targets[i] = workItemRevisionTarget{
			workItemRevisionKey: workItemRevisionKey{projectID: spec.ProjectID, recordID: spec.RecordID},
			admin:               spec.Admin,
		}
	}
	loaded, err := loadWorkItemRevisionScope(ctx, tx, subject, targets, authzsql.Active)
	if err != nil {
		return nil, err
	}
	out := make(map[[2]string]panoramaquery.WorkItemRevision, len(loaded))
	for k, rev := range loaded {
		out[[2]string{k.projectID, k.recordID}] = rev
	}
	return out, nil
}
