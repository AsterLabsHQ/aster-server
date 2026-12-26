package panorama

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	panoramaquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/panorama"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/statussql"
)

type panoramaQueryOrder struct {
	sort       string
	direction  string
	comparison string
	title      bool
}

func panoramaQueryOrderFor(sort string) panoramaQueryOrder {
	if sort == "" {
		sort = panoramaquery.RecordQueryTitleAsc
	}
	order := panoramaQueryOrder{sort: sort, direction: "ASC", comparison: ">"}
	if sort == panoramaquery.RecordQueryTitleAsc || sort == panoramaquery.RecordQueryTitleDesc {
		order.title = true
	}
	if sort == panoramaquery.RecordQueryCreatedDesc || sort == panoramaquery.RecordQueryTitleDesc {
		order.direction = "DESC"
		order.comparison = "<"
	}
	return order
}

type panoramaQueryRow struct {
	source                                  int
	item                                    panoramaquery.RecordQueryItem
	titleKey                                string
	displayValues                           map[string]string
	statusName, statusCategory, statusColor string
	groupValue, sortValue                   *string
}

// ReadSourceMapping records a caller-authorized column-to-field mapping for read revisions.
type ReadSourceMapping struct {
	ColumnID string
	FieldID  string
	Kind     string
	Options  []OptionDef
}

type panoramaRecordReadMapping = ReadSourceMapping

// ReadSourceStamp records a caller-authorized source stamp for panorama read revisions.
type ReadSourceStamp struct {
	ProjectID, TypeID, TypeName, SpaceName string
	Admin, Editor                          bool
	Filter                                 *panoramaquery.RecordQueryFilter
	Mappings                               []ReadSourceMapping
}

type panoramaRecordReadSource = ReadSourceStamp

// QueryPanoramaView executes a paginated read-only query against a saved panorama view.
func (s *Service) QueryPanoramaView(ctx context.Context, subject authz.Subject, viewID string, input panoramaquery.ViewQueryInput) (panoramaquery.ViewPage, error) {
	if err := requireMemberSubject(subject, panoramaViewMissing()); err != nil {
		return panoramaquery.ViewPage{}, err
	}
	if !configIdentifier.MatchString(viewID) {
		return panoramaquery.ViewPage{}, errs.Invalid("invalid_panorama_view", "请提供有效的全景视图标识")
	}
	search, ok := normalizeSearch(input.Search)
	if !ok {
		return panoramaquery.ViewPage{}, errs.Invalid("invalid_record_query", "搜索词最多 200 字")
	}
	limit := input.Limit
	if limit == 0 {
		limit = 50
	}
	if limit < 1 || limit > 100 {
		return panoramaquery.ViewPage{}, errs.Invalid("invalid_record_query", "每页须查询 1 至 100 条工作项")
	}
	requested, err := normalizePanoramaOperations(ViewOperations{
		Filter:        input.Filter,
		SortColumnID:  input.SortColumnID,
		SortDirection: input.SortDirection,
		GroupColumnID: input.GroupColumnID,
	})
	if err != nil {
		return panoramaquery.ViewPage{}, err
	}
	var page panoramaquery.ViewPage
	err = s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		view, err := findPanoramaView(ctx, tx, subject, viewID)
		if err != nil {
			return err
		}
		order := panoramaQueryOrderFor(view.Sort)
		catalog, err := loadAuthorizedSourceCatalog(ctx, tx, subject, view.Sources, true)
		if err != nil {
			return err
		}
		catalog, stale := usableSourceCatalog(catalog)
		if stale {
			return errs.Conflict("panorama_view_source_unavailable", "来源筛选已失效，请重新绑定")
		}
		sources := panoramaQuerySourcesFromCatalog(view, catalog, true)
		scope, err := panoramaRecordQueryScope(subject, view.ID, search, requested, input.SkipViewDefaults)
		if err != nil {
			return err
		}
		sourceStamps, operationSources, kinds, err := panoramaRecordReadProjection(ctx, tx, subject, view, sources)
		if err != nil {
			return err
		}
		operations := requested
		if !requested.active() && !input.SkipViewDefaults && view.DefaultOperations != nil {
			if !ValidColumnBindings(wrapMetricSources(operationSources), panoramaOperationColumnIDs(*view.DefaultOperations), view.DefaultOperations.Bindings, viewsmodel.FilterLabels(view.DefaultOperations.Filter)) {
				return errs.Conflict("panorama_view_defaults_unavailable", "默认筛选或排序绑定已失效，请重新绑定")
			}
			if validPanoramaDefaultOperations(*view.DefaultOperations, kinds) {
				operations = *view.DefaultOperations
			}
		}
		fixedMembers, err := panoramaVisibleFixedMembers(ctx, tx, subject, sources)
		if err != nil {
			return err
		}
		revision, err := panoramaRecordReadRevision(scope, view, sourceStamps, operations, kinds, fixedMembers)
		if err != nil {
			return err
		}
		state := string(revision)
		var candidates []panoramaQueryRow
		if operations.active() {
			position, err := decodePanoramaOperationCursor(input.Cursor, scope, state, true)
			if err != nil {
				return err
			}
			candidates, err = queryPanoramaOperationCandidates(ctx, tx, subject, operationSources, search, limit, order, operations, kinds, position)
			if err != nil {
				return err
			}
		} else {
			position, err := decodePanoramaViewCursor(input.Cursor, scope, state, order)
			if err != nil {
				return err
			}
			candidates, err = queryPanoramaCandidates(ctx, tx, subject, sources, search, limit, order, position)
			if err != nil {
				return err
			}
		}
		result := panoramaquery.ViewPage{Items: make([]panoramaquery.ViewItem, 0, min(len(candidates), limit)), ViewRevision: revision}
		if len(candidates) > limit {
			candidates = candidates[:limit]
			last := candidates[len(candidates)-1]
			projectID := sources[last.source].source.ProjectID
			if operations.active() {
				result.NextCursor, err = encodePanoramaOperationCursor(scope, state, last, projectID)
			} else {
				result.NextCursor, err = encodePanoramaViewCursor(scope, state, order, last, projectID)
			}
			if err != nil {
				return err
			}
		}
		if err := populatePanoramaQueryCells(ctx, tx, sources, candidates); err != nil {
			return err
		}
		if err := populatePanoramaQueryStatuses(ctx, tx, subject.TenantID(), sources, candidates); err != nil {
			return err
		}
		items, err := projectPanoramaWorkItemSnapshots(ctx, tx, subject, sources, candidates)
		if err != nil {
			return err
		}
		for i, row := range candidates {
			source := sources[row.source]
			project := source.project
			result.Items = append(result.Items, panoramaquery.ViewItem{
				Project:        &project,
				SpaceName:      source.spaceName,
				TypeName:       source.typeName,
				StatusName:     row.statusName,
				StatusCategory: row.statusCategory,
				StatusColor:    row.statusColor,
				GroupValue:     row.groupValue,
				Record:         items[i],
				DisplayValues:  row.displayValues,
			})
		}
		page = result
		return nil
	})
	return page, err
}

func panoramaRecordReadRevision(scope string, view storedPanoramaView, sources []panoramaRecordReadSource,
	operations ViewOperations, kinds map[string]string, fixedMembers []viewRecordRef,
) (panoramaquery.ReadRevision, error) {
	raw, err := json.Marshal(struct {
		Scope, Sort, MembershipMode string
		Sources                     []panoramaRecordReadSource
		Bindings                    []readColumnBinding `json:",omitempty"`
		Operations                  ViewOperations
		OperationKinds              map[string]string
		FixedMembers                []viewRecordRef
	}{scope, view.Sort, view.Scope, sources, readColumnBindings(operations.Bindings, sources), operations, kinds, fixedMembers})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return panoramaquery.ReadRevision(hex.EncodeToString(sum[:])), nil
}

// Keep row-scoped mappings in the query sources for record projection. The
// read-settings fingerprint and shared operations use only source-level grants.
func panoramaRecordReadProjection(ctx context.Context, tx *sql.Tx, subject authz.Subject, view storedPanoramaView,
	sources []panoramaQuerySource,
) ([]panoramaRecordReadSource, []panoramaQuerySource, map[string]string, error) {
	groups, err := panoramaRecordMappingGroups(ctx, tx, subject, sources)
	if err != nil {
		return nil, nil, nil, err
	}
	projected := slices.Clone(sources)
	mapped := make(map[[3]string]bool)
	stamps := make([]panoramaRecordReadSource, 0, len(sources))
	for i, source := range sources {
		sourceID := source.source.ProjectID
		readable := func(string) bool { return true }
		if !source.access.admin {
			fields := indexBy(source.catalogFields, func(field fieldDef) string { return field.ID })
			readable = formulaReadabilityWithRollups(fields, func(id string) bool {
				field := fields[id]
				return !field.hasReadRestrictions() || slices.ContainsFunc(field.ReadGroupIDs, func(group string) bool {
					return groups[[2]string{sourceID, group}]
				})
			}, func(formulaRollupRef) bool { return false })
		}
		projected[i].mappings = nil
		stamp := panoramaRecordReadSource{
			ProjectID: sourceID, TypeID: source.source.TypeID, TypeName: source.typeName,
			SpaceName: source.spaceName, Admin: source.access.admin, Editor: source.access.projectEditor, Filter: source.source.Filter,
		}
		for _, mapping := range source.mappings {
			if !readable(mapping.field.ID) {
				continue
			}
			mapped[[3]string{sourceID, source.source.TypeID, mapping.id}] = true
			projected[i].mappings = append(projected[i].mappings, mapping)
			stamp.Mappings = append(stamp.Mappings, panoramaRecordReadMapping{
				ColumnID: mapping.id, FieldID: mapping.field.ID, Kind: panoramaFieldKind(mapping.field), Options: mapping.field.Options,
			})
		}
		slices.SortFunc(stamp.Mappings, func(a, b panoramaRecordReadMapping) int { return cmp.Compare(a.ColumnID, b.ColumnID) })
		stamps = append(stamps, stamp)
	}
	slices.SortFunc(stamps, func(a, b panoramaRecordReadSource) int {
		if compared := cmp.Compare(a.ProjectID, b.ProjectID); compared != 0 {
			return compared
		}
		return cmp.Compare(a.TypeID, b.TypeID)
	})
	view.Columns = slices.Clone(view.Columns)
	for i, column := range view.Columns {
		view.Columns[i].Mappings = slices.DeleteFunc(slices.Clone(column.Mappings), func(mapping viewColumnMapping) bool {
			return !mapped[[3]string{mapping.ProjectID, mapping.TypeID, column.ID}]
		})
	}
	return stamps, projected, panoramaOperationKinds(view, projected), nil
}

func panoramaRecordMappingGroups(ctx context.Context, tx *sql.Tx, subject authz.Subject, sources []panoramaQuerySource) (map[[2]string]bool, error) {
	var projects, groupIDs []string
	seen := make(map[[2]string]bool)
	for _, source := range sources {
		if source.access.admin || len(source.mappings) == 0 {
			continue
		}
		for _, field := range source.catalogFields {
			for _, group := range field.ReadGroupIDs {
				key := [2]string{source.source.ProjectID, group}
				if !seen[key] {
					seen[key] = true
					projects, groupIDs = append(projects, key[0]), append(groupIDs, key[1])
				}
			}
		}
	}
	if len(projects) == 0 {
		return nil, nil
	}
	groupGrant := authzsql.ActivePermissionGroup(
		authzsql.Param(1),
		authzsql.Ref("requested.project_id"),
		authzsql.Param(4),
		authzsql.OneGroupID(authzsql.Ref("requested.group_id")),
	)
	query := `SELECT requested.project_id, requested.group_id
		FROM unnest($2::text[], $3::text[]) AS requested(project_id, group_id)
		WHERE ` + groupGrant
	rows, err := tx.QueryContext(ctx, query, subject.TenantID(), projects, groupIDs, subject.MemberID())
	if err != nil {
		return nil, err
	}
	entries, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) ([2]string, error) {
		var grant [2]string
		err := row.Scan(&grant[0], &grant[1])
		return grant, err
	})
	if err != nil {
		return nil, err
	}
	grants := make(map[[2]string]bool, len(entries))
	for _, grant := range entries {
		grants[grant] = true
	}
	return grants, nil
}

func panoramaVisibleFixedMembers(ctx context.Context, tx *sql.Tx, subject authz.Subject, sources []panoramaQuerySource) ([]viewRecordRef, error) {
	if len(sources) == 0 || sources[0].fixedViewID == "" {
		return nil, nil
	}
	fixedViewID := sources[0].fixedViewID
	projectIDs := make([]string, 0, len(sources))
	typeIDs := make([]string, 0, len(sources))
	unrestricted := make([]bool, 0, len(sources))
	admins := make([]bool, 0, len(sources))
	filters := make([]any, 0, len(sources))
	for _, source := range sources {
		filterJSON, err := compileSourceFilterJSON(source.source.Filter, source.catalogFields)
		if err != nil {
			return nil, err
		}
		projectIDs = append(projectIDs, source.source.ProjectID)
		typeIDs = append(typeIDs, source.source.TypeID)
		unrestricted = append(unrestricted, source.access.admin || source.typeUnrestricted)
		admins = append(admins, source.access.admin)
		filters = append(filters, filterJSON)
	}
	lifecycle := authzsql.RecordLifecycle(authzsql.Table("r"), authzsql.Active)
	rowVisible := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(2), authzsql.Ref("false"), authzsql.Active)
	fieldReadable := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("filter_field"), authzsql.Param(2), authzsql.Ref("src.admin"))
	query := `SELECT r.project_id, r.id
		FROM unnest($4::text[], $5::text[], $6::boolean[], $7::boolean[], $8::jsonb[])
			AS src(project_id, type_id, unrestricted, admin, filter_json)
		JOIN panorama_view_records pinned
			ON (pinned.tenant_id, pinned.view_id, pinned.project_id) = ($1, $3, src.project_id)
		JOIN records r
			ON (r.tenant_id, r.project_id, r.id) = (pinned.tenant_id, pinned.project_id, pinned.record_id)
			AND r.type_id = src.type_id
		WHERE ` + lifecycle + `
		AND (src.unrestricted OR ` + rowVisible + `)
		AND (src.filter_json IS NULL OR ` + sqlFilterNodesCTEPrefix + `src.filter_json` + sqlFilterLeafRPrefix + fieldReadable + sqlFilterLeafRBody + sqlFilterNodesRollupSuffix + `)
		ORDER BY r.project_id, r.id`
	rows, err := tx.QueryContext(ctx, query, subject.TenantID(), subject.MemberID(), fixedViewID, projectIDs, typeIDs, unrestricted, admins, filters)
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, func(row platformdb.RowScanner) (viewRecordRef, error) {
		var ref viewRecordRef
		err := row.Scan(&ref.ProjectID, &ref.RecordID)
		return ref, err
	})
}

const (
	basicCandidateOuterSelect = `SELECT r.id, r.type_id, r.title, r.status, r.revision, r.created_at, r.title_key,
		COALESCE((SELECT jsonb_agg(assignee.member_id ORDER BY assignee.member_id) FROM record_assignees assignee
			WHERE (assignee.tenant_id, assignee.project_id, assignee.record_id) = (r.tenant_id, r.project_id, r.id)), '[]'::jsonb),
		COALESCE(r.business_line_id, ''), r.source_index`

	basicCandidateInnerColsCreated = `r.tenant_id, r.project_id, r.id, r.type_id, r.title, r.status, r.revision, r.created_at, r.business_line_id, ''::text AS title_key`
	basicCandidateInnerColsTitle   = `r.tenant_id, r.project_id, r.id, r.type_id, r.title, r.status, r.revision, r.created_at, r.business_line_id, (lower(r.title) COLLATE "C") AS title_key`

	basicCandidateFixedPred = `AND ($9::text = '' OR EXISTS (SELECT 1 FROM panorama_view_records pinned
		WHERE (pinned.tenant_id, pinned.view_id, pinned.project_id, pinned.record_id) = (r.tenant_id, $9::text, r.project_id, r.id)))`

	basicCandidateSearchPred = `AND ($10::text = '' OR strpos(lower(r.title), lower($10::text)) > 0)`
)

type basicCandidateBucket struct {
	projectIDs   []string
	typeIDs      []string
	sourceIndex  []int
	unrestricted []bool
	admins       []bool
	filters      []any
	cursorMode   []int // 0=none, 1=same project (strict pair), 2=inclusive key, 3=strict key
}

func queryPanoramaCandidates(ctx context.Context, tx *sql.Tx, subject authz.Subject, sources []panoramaQuerySource,
	search string, limit int, order panoramaQueryOrder, position panoramaViewCursor,
) ([]panoramaQueryRow, error) {
	if len(sources) == 0 {
		return nil, nil
	}
	fixedViewID := sources[0].fixedViewID
	anyFilter := false
	allUnrestricted := true
	bucket := basicCandidateBucket{
		projectIDs:   make([]string, 0, len(sources)),
		typeIDs:      make([]string, 0, len(sources)),
		sourceIndex:  make([]int, 0, len(sources)),
		unrestricted: make([]bool, 0, len(sources)),
		admins:       make([]bool, 0, len(sources)),
		filters:      make([]any, 0, len(sources)),
		cursorMode:   make([]int, 0, len(sources)),
	}
	for i, source := range sources {
		filterJSON, err := compileSourceFilterJSON(source.source.Filter, source.catalogFields)
		if err != nil {
			return nil, err
		}
		if filterJSON != nil {
			anyFilter = true
		}
		unrest := source.access.admin || source.typeUnrestricted
		if !unrest {
			allUnrestricted = false
		}
		mode := 0
		if position.ID != "" {
			if position.ProjectID == source.source.ProjectID {
				mode = 1
			} else {
				comparison := cmp.Compare(source.source.ProjectID, position.ProjectID)
				if order.direction == "DESC" {
					comparison = -comparison
				}
				if comparison > 0 {
					mode = 2
				} else {
					mode = 3
				}
			}
		}
		bucket.projectIDs = append(bucket.projectIDs, source.source.ProjectID)
		bucket.typeIDs = append(bucket.typeIDs, source.source.TypeID)
		bucket.sourceIndex = append(bucket.sourceIndex, i)
		bucket.unrestricted = append(bucket.unrestricted, unrest)
		bucket.admins = append(bucket.admins, source.access.admin)
		bucket.filters = append(bucket.filters, filterJSON)
		bucket.cursorMode = append(bucket.cursorMode, mode)
	}

	// Fast path: first page, no search, no source filter, no fixed view, all unrestricted.
	// Single batched LATERAL query lets PostgreSQL perform pure index scans on records_by_type / records_query_title.
	if position.ID == "" && search == "" && !anyFilter && fixedViewID == "" && allUnrestricted {
		return queryPanoramaCandidatesFast(ctx, tx, subject.TenantID(), bucket, limit+1, order)
	}
	if !anyFilter {
		return queryPanoramaCandidatesNoFilter(ctx, tx, subject, bucket, fixedViewID, search, limit+1, order, position)
	}
	return queryPanoramaCandidatesGeneral(ctx, tx, subject, bucket, fixedViewID, search, limit+1, order, position)
}

func queryPanoramaCandidatesFast(ctx context.Context, tx *sql.Tx, tenantID string, bucket basicCandidateBucket, fetchLimit int, order panoramaQueryOrder) ([]panoramaQueryRow, error) {
	lifecycle := authzsql.RecordLifecycle(authzsql.Table("r"), authzsql.Active)
	args := []any{tenantID, bucket.projectIDs, bucket.typeIDs, bucket.sourceIndex, fetchLimit}
	var rows *sql.Rows
	var err error
	switch order.sort {
	case panoramaquery.RecordQueryCreatedDesc:
		query := `WITH selected AS MATERIALIZED (
			SELECT r.*, src.source_index
			FROM unnest($2::text[], $3::text[], $4::integer[]) AS src(project_id, type_id, source_index)
			CROSS JOIN LATERAL (
				SELECT ` + basicCandidateInnerColsCreated + `
				FROM records r
				WHERE r.tenant_id = $1 AND r.project_id = src.project_id AND r.type_id = src.type_id AND ` + lifecycle + `
				ORDER BY r.created_at DESC, r.id DESC
				LIMIT $5
			) r
			ORDER BY r.created_at DESC, r.project_id COLLATE "C" DESC, r.id DESC
			LIMIT $5
		) ` + basicCandidateOuterSelect + ` FROM selected r ORDER BY r.created_at DESC, r.project_id COLLATE "C" DESC, r.id DESC`
		rows, err = tx.QueryContext(ctx, query, args...)
	case panoramaquery.RecordQueryCreatedAsc:
		query := `WITH selected AS MATERIALIZED (
			SELECT r.*, src.source_index
			FROM unnest($2::text[], $3::text[], $4::integer[]) AS src(project_id, type_id, source_index)
			CROSS JOIN LATERAL (
				SELECT ` + basicCandidateInnerColsCreated + `
				FROM records r
				WHERE r.tenant_id = $1 AND r.project_id = src.project_id AND r.type_id = src.type_id AND ` + lifecycle + `
				ORDER BY r.created_at ASC, r.id ASC
				LIMIT $5
			) r
			ORDER BY r.created_at ASC, r.project_id COLLATE "C" ASC, r.id ASC
			LIMIT $5
		) ` + basicCandidateOuterSelect + ` FROM selected r ORDER BY r.created_at ASC, r.project_id COLLATE "C" ASC, r.id ASC`
		rows, err = tx.QueryContext(ctx, query, args...)
	case panoramaquery.RecordQueryTitleDesc:
		query := `WITH selected AS MATERIALIZED (
			SELECT r.*, src.source_index
			FROM unnest($2::text[], $3::text[], $4::integer[]) AS src(project_id, type_id, source_index)
			CROSS JOIN LATERAL (
				SELECT ` + basicCandidateInnerColsTitle + `
				FROM records r
				WHERE r.tenant_id = $1 AND r.project_id = src.project_id AND r.type_id = src.type_id AND ` + lifecycle + `
				ORDER BY lower(r.title) COLLATE "C" DESC, r.id DESC
				LIMIT $5
			) r
			ORDER BY r.title_key COLLATE "C" DESC, r.project_id COLLATE "C" DESC, r.id DESC
			LIMIT $5
		) ` + basicCandidateOuterSelect + ` FROM selected r ORDER BY r.title_key COLLATE "C" DESC, r.project_id COLLATE "C" DESC, r.id DESC`
		rows, err = tx.QueryContext(ctx, query, args...)
	default: // recordQueryTitleAsc
		query := `WITH selected AS MATERIALIZED (
			SELECT r.*, src.source_index
			FROM unnest($2::text[], $3::text[], $4::integer[]) AS src(project_id, type_id, source_index)
			CROSS JOIN LATERAL (
				SELECT ` + basicCandidateInnerColsTitle + `
				FROM records r
				WHERE r.tenant_id = $1 AND r.project_id = src.project_id AND r.type_id = src.type_id AND ` + lifecycle + `
				ORDER BY lower(r.title) COLLATE "C" ASC, r.id ASC
				LIMIT $5
			) r
			ORDER BY r.title_key COLLATE "C" ASC, r.project_id COLLATE "C" ASC, r.id ASC
			LIMIT $5
		) ` + basicCandidateOuterSelect + ` FROM selected r ORDER BY r.title_key COLLATE "C" ASC, r.project_id COLLATE "C" ASC, r.id ASC`
		rows, err = tx.QueryContext(ctx, query, args...)
	}
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, scanBasicPanoramaRow)
}

func queryPanoramaCandidatesNoFilter(ctx context.Context, tx *sql.Tx, subject authz.Subject, bucket basicCandidateBucket,
	fixedViewID, search string, fetchLimit int, order panoramaQueryOrder, position panoramaViewCursor,
) ([]panoramaQueryRow, error) {
	lifecycle := authzsql.RecordLifecycle(authzsql.Table("r"), authzsql.Active)
	rowVisible := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(2), authzsql.Ref("false"), authzsql.Active)

	var posKey any
	if order.title {
		if position.Title != nil {
			posKey = *position.Title
		}
	} else if position.At != nil {
		posKey = *position.At
	}
	var posID any
	if position.ID != "" {
		posID = position.ID
	}

	args := []any{
		subject.TenantID(), subject.MemberID(),
		bucket.projectIDs, bucket.typeIDs, bucket.sourceIndex, bucket.unrestricted, bucket.cursorMode,
		fixedViewID, search, posKey, posID, fetchLimit,
	}
	fixedPred := `AND ($8::text = '' OR EXISTS (SELECT 1 FROM panorama_view_records pinned
		WHERE (pinned.tenant_id, pinned.view_id, pinned.project_id, pinned.record_id) = (r.tenant_id, $8::text, r.project_id, r.id)))`
	searchPred := `AND ($9::text = '' OR strpos(lower(r.title), lower($9::text)) > 0)`

	var rows *sql.Rows
	var err error
	switch order.sort {
	case panoramaquery.RecordQueryCreatedDesc:
		query := `WITH selected AS MATERIALIZED (
			SELECT r.*, src.source_index
			FROM unnest($3::text[], $4::text[], $5::integer[], $6::boolean[], $7::integer[])
				AS src(project_id, type_id, source_index, unrestricted, cursor_mode)
			CROSS JOIN LATERAL (
				SELECT ` + basicCandidateInnerColsCreated + `
				FROM records r
				WHERE r.tenant_id = $1 AND r.project_id = src.project_id AND r.type_id = src.type_id AND ` + lifecycle + `
				AND (src.unrestricted OR ` + rowVisible + `) ` + fixedPred + ` ` + searchPred + `
				AND (
					src.cursor_mode = 0
					OR (src.cursor_mode = 1 AND (r.created_at, r.id) < ($10::timestamptz, $11::uuid))
					OR (src.cursor_mode = 2 AND r.created_at <= $10::timestamptz)
					OR (src.cursor_mode = 3 AND r.created_at < $10::timestamptz)
				)
				ORDER BY r.created_at DESC, r.id DESC
				LIMIT $12
			) r
			ORDER BY r.created_at DESC, r.project_id COLLATE "C" DESC, r.id DESC
			LIMIT $12
		) ` + basicCandidateOuterSelect + ` FROM selected r ORDER BY r.created_at DESC, r.project_id COLLATE "C" DESC, r.id DESC`
		rows, err = tx.QueryContext(ctx, query, args...)
	case panoramaquery.RecordQueryCreatedAsc:
		query := `WITH selected AS MATERIALIZED (
			SELECT r.*, src.source_index
			FROM unnest($3::text[], $4::text[], $5::integer[], $6::boolean[], $7::integer[])
				AS src(project_id, type_id, source_index, unrestricted, cursor_mode)
			CROSS JOIN LATERAL (
				SELECT ` + basicCandidateInnerColsCreated + `
				FROM records r
				WHERE r.tenant_id = $1 AND r.project_id = src.project_id AND r.type_id = src.type_id AND ` + lifecycle + `
				AND (src.unrestricted OR ` + rowVisible + `) ` + fixedPred + ` ` + searchPred + `
				AND (
					src.cursor_mode = 0
					OR (src.cursor_mode = 1 AND (r.created_at, r.id) > ($10::timestamptz, $11::uuid))
					OR (src.cursor_mode = 2 AND r.created_at >= $10::timestamptz)
					OR (src.cursor_mode = 3 AND r.created_at > $10::timestamptz)
				)
				ORDER BY r.created_at ASC, r.id ASC
				LIMIT $12
			) r
			ORDER BY r.created_at ASC, r.project_id COLLATE "C" ASC, r.id ASC
			LIMIT $12
		) ` + basicCandidateOuterSelect + ` FROM selected r ORDER BY r.created_at ASC, r.project_id COLLATE "C" ASC, r.id ASC`
		rows, err = tx.QueryContext(ctx, query, args...)
	case panoramaquery.RecordQueryTitleDesc:
		query := `WITH selected AS MATERIALIZED (
			SELECT r.*, src.source_index
			FROM unnest($3::text[], $4::text[], $5::integer[], $6::boolean[], $7::integer[])
				AS src(project_id, type_id, source_index, unrestricted, cursor_mode)
			CROSS JOIN LATERAL (
				SELECT ` + basicCandidateInnerColsTitle + `
				FROM records r
				WHERE r.tenant_id = $1 AND r.project_id = src.project_id AND r.type_id = src.type_id AND ` + lifecycle + `
				AND (src.unrestricted OR ` + rowVisible + `) ` + fixedPred + ` ` + searchPred + `
				AND (
					src.cursor_mode = 0
					OR (src.cursor_mode = 1 AND (lower(r.title) COLLATE "C", r.id) < ($10::text COLLATE "C", $11::uuid))
					OR (src.cursor_mode = 2 AND (lower(r.title) COLLATE "C") <= ($10::text COLLATE "C"))
					OR (src.cursor_mode = 3 AND (lower(r.title) COLLATE "C") < ($10::text COLLATE "C"))
				)
				ORDER BY lower(r.title) COLLATE "C" DESC, r.id DESC
				LIMIT $12
			) r
			ORDER BY r.title_key COLLATE "C" DESC, r.project_id COLLATE "C" DESC, r.id DESC
			LIMIT $12
		) ` + basicCandidateOuterSelect + ` FROM selected r ORDER BY r.title_key COLLATE "C" DESC, r.project_id COLLATE "C" DESC, r.id DESC`
		rows, err = tx.QueryContext(ctx, query, args...)
	default: // recordQueryTitleAsc
		query := `WITH selected AS MATERIALIZED (
			SELECT r.*, src.source_index
			FROM unnest($3::text[], $4::text[], $5::integer[], $6::boolean[], $7::integer[])
				AS src(project_id, type_id, source_index, unrestricted, cursor_mode)
			CROSS JOIN LATERAL (
				SELECT ` + basicCandidateInnerColsTitle + `
				FROM records r
				WHERE r.tenant_id = $1 AND r.project_id = src.project_id AND r.type_id = src.type_id AND ` + lifecycle + `
				AND (src.unrestricted OR ` + rowVisible + `) ` + fixedPred + ` ` + searchPred + `
				AND (
					src.cursor_mode = 0
					OR (src.cursor_mode = 1 AND (lower(r.title) COLLATE "C", r.id) > ($10::text COLLATE "C", $11::uuid))
					OR (src.cursor_mode = 2 AND (lower(r.title) COLLATE "C") >= ($10::text COLLATE "C"))
					OR (src.cursor_mode = 3 AND (lower(r.title) COLLATE "C") > ($10::text COLLATE "C"))
				)
				ORDER BY lower(r.title) COLLATE "C" ASC, r.id ASC
				LIMIT $12
			) r
			ORDER BY r.title_key COLLATE "C" ASC, r.project_id COLLATE "C" ASC, r.id ASC
			LIMIT $12
		) ` + basicCandidateOuterSelect + ` FROM selected r ORDER BY r.title_key COLLATE "C" ASC, r.project_id COLLATE "C" ASC, r.id ASC`
		rows, err = tx.QueryContext(ctx, query, args...)
	}
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, scanBasicPanoramaRow)
}

func queryPanoramaCandidatesGeneral(ctx context.Context, tx *sql.Tx, subject authz.Subject, bucket basicCandidateBucket,
	fixedViewID, search string, fetchLimit int, order panoramaQueryOrder, position panoramaViewCursor,
) ([]panoramaQueryRow, error) {
	lifecycle := authzsql.RecordLifecycle(authzsql.Table("r"), authzsql.Active)
	rowVisible := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(2), authzsql.Ref("false"), authzsql.Active)
	fieldReadable := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("filter_field"), authzsql.Param(2), authzsql.Ref("src.admin"))

	var posKey any
	if order.title {
		if position.Title != nil {
			posKey = *position.Title
		}
	} else if position.At != nil {
		posKey = *position.At
	}
	var posID any
	if position.ID != "" {
		posID = position.ID
	}

	args := []any{
		subject.TenantID(), subject.MemberID(),
		bucket.projectIDs, bucket.typeIDs, bucket.sourceIndex, bucket.unrestricted, bucket.admins, bucket.filters,
		fixedViewID, search, bucket.cursorMode, posKey, posID, fetchLimit,
	}
	var rows *sql.Rows
	var err error
	switch order.sort {
	case panoramaquery.RecordQueryCreatedDesc:
		query := `WITH selected AS MATERIALIZED (
			SELECT r.*, src.source_index
			FROM unnest($3::text[], $4::text[], $5::integer[], $6::boolean[], $7::boolean[], $8::jsonb[], $11::integer[])
				AS src(project_id, type_id, source_index, unrestricted, admin, filter_json, cursor_mode)
			CROSS JOIN LATERAL (
				SELECT ` + basicCandidateInnerColsCreated + `
				FROM records r
				WHERE r.tenant_id = $1 AND r.project_id = src.project_id AND r.type_id = src.type_id AND ` + lifecycle + `
				AND (src.unrestricted OR ` + rowVisible + `) ` + basicCandidateFixedPred + ` ` + basicCandidateSearchPred + `
				AND (src.filter_json IS NULL OR ` + sqlFilterNodesCTEPrefix + `src.filter_json` + sqlFilterLeafRPrefix + fieldReadable + sqlFilterLeafRBody + sqlFilterNodesRollupSuffix + `)
				AND (
					src.cursor_mode = 0
					OR (src.cursor_mode = 1 AND (r.created_at, r.id) < ($12::timestamptz, $13::uuid))
					OR (src.cursor_mode = 2 AND r.created_at <= $12::timestamptz)
					OR (src.cursor_mode = 3 AND r.created_at < $12::timestamptz)
				)
				ORDER BY r.created_at DESC, r.id DESC
				LIMIT $14
			) r
			ORDER BY r.created_at DESC, r.project_id COLLATE "C" DESC, r.id DESC
			LIMIT $14
		) ` + basicCandidateOuterSelect + ` FROM selected r ORDER BY r.created_at DESC, r.project_id COLLATE "C" DESC, r.id DESC`
		rows, err = tx.QueryContext(ctx, query, args...)
	case panoramaquery.RecordQueryCreatedAsc:
		query := `WITH selected AS MATERIALIZED (
			SELECT r.*, src.source_index
			FROM unnest($3::text[], $4::text[], $5::integer[], $6::boolean[], $7::boolean[], $8::jsonb[], $11::integer[])
				AS src(project_id, type_id, source_index, unrestricted, admin, filter_json, cursor_mode)
			CROSS JOIN LATERAL (
				SELECT ` + basicCandidateInnerColsCreated + `
				FROM records r
				WHERE r.tenant_id = $1 AND r.project_id = src.project_id AND r.type_id = src.type_id AND ` + lifecycle + `
				AND (src.unrestricted OR ` + rowVisible + `) ` + basicCandidateFixedPred + ` ` + basicCandidateSearchPred + `
				AND (src.filter_json IS NULL OR ` + sqlFilterNodesCTEPrefix + `src.filter_json` + sqlFilterLeafRPrefix + fieldReadable + sqlFilterLeafRBody + sqlFilterNodesRollupSuffix + `)
				AND (
					src.cursor_mode = 0
					OR (src.cursor_mode = 1 AND (r.created_at, r.id) > ($12::timestamptz, $13::uuid))
					OR (src.cursor_mode = 2 AND r.created_at >= $12::timestamptz)
					OR (src.cursor_mode = 3 AND r.created_at > $12::timestamptz)
				)
				ORDER BY r.created_at ASC, r.id ASC
				LIMIT $14
			) r
			ORDER BY r.created_at ASC, r.project_id COLLATE "C" ASC, r.id ASC
			LIMIT $14
		) ` + basicCandidateOuterSelect + ` FROM selected r ORDER BY r.created_at ASC, r.project_id COLLATE "C" ASC, r.id ASC`
		rows, err = tx.QueryContext(ctx, query, args...)
	case panoramaquery.RecordQueryTitleDesc:
		query := `WITH selected AS MATERIALIZED (
			SELECT r.*, src.source_index
			FROM unnest($3::text[], $4::text[], $5::integer[], $6::boolean[], $7::boolean[], $8::jsonb[], $11::integer[])
				AS src(project_id, type_id, source_index, unrestricted, admin, filter_json, cursor_mode)
			CROSS JOIN LATERAL (
				SELECT ` + basicCandidateInnerColsTitle + `
				FROM records r
				WHERE r.tenant_id = $1 AND r.project_id = src.project_id AND r.type_id = src.type_id AND ` + lifecycle + `
				AND (src.unrestricted OR ` + rowVisible + `) ` + basicCandidateFixedPred + ` ` + basicCandidateSearchPred + `
				AND (src.filter_json IS NULL OR ` + sqlFilterNodesCTEPrefix + `src.filter_json` + sqlFilterLeafRPrefix + fieldReadable + sqlFilterLeafRBody + sqlFilterNodesRollupSuffix + `)
				AND (
					src.cursor_mode = 0
					OR (src.cursor_mode = 1 AND (lower(r.title) COLLATE "C", r.id) < ($12::text COLLATE "C", $13::uuid))
					OR (src.cursor_mode = 2 AND (lower(r.title) COLLATE "C") <= ($12::text COLLATE "C"))
					OR (src.cursor_mode = 3 AND (lower(r.title) COLLATE "C") < ($12::text COLLATE "C"))
				)
				ORDER BY lower(r.title) COLLATE "C" DESC, r.id DESC
				LIMIT $14
			) r
			ORDER BY r.title_key COLLATE "C" DESC, r.project_id COLLATE "C" DESC, r.id DESC
			LIMIT $14
		) ` + basicCandidateOuterSelect + ` FROM selected r ORDER BY r.title_key COLLATE "C" DESC, r.project_id COLLATE "C" DESC, r.id DESC`
		rows, err = tx.QueryContext(ctx, query, args...)
	default: // recordQueryTitleAsc
		query := `WITH selected AS MATERIALIZED (
			SELECT r.*, src.source_index
			FROM unnest($3::text[], $4::text[], $5::integer[], $6::boolean[], $7::boolean[], $8::jsonb[], $11::integer[])
				AS src(project_id, type_id, source_index, unrestricted, admin, filter_json, cursor_mode)
			CROSS JOIN LATERAL (
				SELECT ` + basicCandidateInnerColsTitle + `
				FROM records r
				WHERE r.tenant_id = $1 AND r.project_id = src.project_id AND r.type_id = src.type_id AND ` + lifecycle + `
				AND (src.unrestricted OR ` + rowVisible + `) ` + basicCandidateFixedPred + ` ` + basicCandidateSearchPred + `
				AND (src.filter_json IS NULL OR ` + sqlFilterNodesCTEPrefix + `src.filter_json` + sqlFilterLeafRPrefix + fieldReadable + sqlFilterLeafRBody + sqlFilterNodesRollupSuffix + `)
				AND (
					src.cursor_mode = 0
					OR (src.cursor_mode = 1 AND (lower(r.title) COLLATE "C", r.id) > ($12::text COLLATE "C", $13::uuid))
					OR (src.cursor_mode = 2 AND (lower(r.title) COLLATE "C") >= ($12::text COLLATE "C"))
					OR (src.cursor_mode = 3 AND (lower(r.title) COLLATE "C") > ($12::text COLLATE "C"))
				)
				ORDER BY lower(r.title) COLLATE "C" ASC, r.id ASC
				LIMIT $14
			) r
			ORDER BY r.title_key COLLATE "C" ASC, r.project_id COLLATE "C" ASC, r.id ASC
			LIMIT $14
		) ` + basicCandidateOuterSelect + ` FROM selected r ORDER BY r.title_key COLLATE "C" ASC, r.project_id COLLATE "C" ASC, r.id ASC`
		rows, err = tx.QueryContext(ctx, query, args...)
	}
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, scanBasicPanoramaRow)
}

func scanBasicPanoramaRow(row platformdb.RowScanner) (panoramaQueryRow, error) {
	var result panoramaQueryRow
	var assignees []byte
	if err := row.Scan(
		&result.item.ID, &result.item.TypeID, &result.item.Title, &result.item.Status, &result.item.Revision,
		&result.item.CreatedAt, &result.titleKey, &assignees, &result.item.BusinessLineID, &result.source,
	); err != nil {
		return panoramaQueryRow{}, err
	}
	result.item.Values = map[string]json.RawMessage{}
	if err := json.Unmarshal(assignees, &result.item.AssigneeIDs); err != nil {
		return panoramaQueryRow{}, err
	}
	result.item.CreatedAt = result.item.CreatedAt.UTC()
	return result, nil
}

// Read projected values only for the merged page so a wide column cannot be
// loaded once per candidate across every project.
func populatePanoramaQueryCells(ctx context.Context, tx *sql.Tx, sources []panoramaQuerySource, rows []panoramaQueryRow) error {
	indices := make(map[int][]int)
	for i, row := range rows {
		if len(sources[row.source].mappings) > 0 {
			indices[row.source] = append(indices[row.source], i)
		}
	}
	for sourceIndex, rowIndices := range indices {
		source := sources[sourceIndex]
		ids := make([]string, 0, len(rowIndices))
		for _, i := range rowIndices {
			ids = append(ids, rows[i].item.ID)
		}
		fieldIDs := make([]string, 0, len(source.mappings))
		for _, column := range source.mappings {
			fieldIDs = append(fieldIDs, column.field.ID)
		}
		formulas, err := source.access.formulaFields(ctx)
		if err != nil {
			return err
		}
		formulaTypeIDs, queryFieldIDs := formulaDependencyIDs(formulas, fieldIDs)
		if len(queryFieldIDs) == 0 {
			queryFieldIDs = fieldIDs
		}
		var projected []cellProjectionRow
		if len(formulaTypeIDs) == 0 {
			fieldReadable := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("field"), authzsql.Param(4), authzsql.Param(5))
			rowVisible := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(4), authzsql.Param(5), authzsql.Active)
			query := `SELECT r.id, r.type_id,
				COALESCE((SELECT jsonb_object_agg(field.id, r.attributes->field.id)
					FROM field_defs field WHERE (field.tenant_id, field.project_id, field.type_id) = (r.tenant_id, r.project_id, r.type_id)
					AND field.kind <> 'formula' AND r.attributes ? field.id AND ` + fieldReadable + `
					AND field.id = ANY($6::text[])), '{}'::jsonb),
				'[]'::jsonb
				FROM records r
				WHERE r.tenant_id = $1 AND r.project_id = $2 AND r.id = ANY($3::uuid[]) AND ` + rowVisible
			dbRows, err := tx.QueryContext(ctx, query, source.access.tenantID(), source.access.projectID, ids, source.access.memberID(), source.access.admin, queryFieldIDs)
			if err != nil {
				return err
			}
			projected, err = platformdb.ScanRows(dbRows, scanCellProjectionRow)
			if err != nil {
				return err
			}
		} else {
			fieldReadable := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("field"), authzsql.Param(4), authzsql.Param(5))
			rowVisible := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(4), authzsql.Param(5), authzsql.Active)
			query := `SELECT r.id, r.type_id,
				COALESCE((SELECT jsonb_object_agg(field.id, r.attributes->field.id)
					FROM field_defs field WHERE (field.tenant_id, field.project_id, field.type_id) = (r.tenant_id, r.project_id, r.type_id)
					AND field.kind <> 'formula' AND r.attributes ? field.id AND ` + fieldReadable + `
					AND field.id = ANY($6::text[])), '{}'::jsonb),
				CASE WHEN r.type_id = ANY($7::text[]) THEN COALESCE((SELECT jsonb_agg(field.id)
					FROM field_defs field WHERE (field.tenant_id, field.project_id, field.type_id) = (r.tenant_id, r.project_id, r.type_id)
					AND ` + fieldReadable + `), '[]'::jsonb) ELSE '[]'::jsonb END
				FROM records r
				WHERE r.tenant_id = $1 AND r.project_id = $2 AND r.id = ANY($3::uuid[]) AND ` + rowVisible
			dbRows, err := tx.QueryContext(ctx, query, source.access.tenantID(), source.access.projectID, ids, source.access.memberID(), source.access.admin, queryFieldIDs, formulaTypeIDs)
			if err != nil {
				return err
			}
			projected, err = platformdb.ScanRows(dbRows, scanCellProjectionRow)
			if err != nil {
				return err
			}
			if err := source.access.projectQueryFormulas(ctx, projected, formulas, &fieldIDs); err != nil {
				return err
			}
		}
		byID := indexBy(projected, func(row cellProjectionRow) string { return row.id })
		for _, i := range rowIndices {
			for _, column := range source.mappings {
				if value := byID[rows[i].item.ID].values[column.field.ID]; len(value) != 0 {
					rows[i].item.Values[column.id] = value
					if label, ok := panoramaDisplayValue(column.field, value); ok {
						if rows[i].displayValues == nil {
							rows[i].displayValues = make(map[string]string)
						}
						rows[i].displayValues[column.id] = label
					}
				}
			}
		}
	}
	return nil
}

func scanCellProjectionRow(row platformdb.RowScanner) (cellProjectionRow, error) {
	var result cellProjectionRow
	var values, readable []byte
	if err := row.Scan(&result.id, &result.typeID, &values, &readable); err != nil {
		return cellProjectionRow{}, err
	}
	if err := json.Unmarshal(values, &result.values); err != nil {
		return cellProjectionRow{}, err
	}
	if err := json.Unmarshal(readable, &result.formulaReadable); err != nil {
		return cellProjectionRow{}, err
	}
	return result, nil
}

func panoramaDisplayValue(field fieldDef, value json.RawMessage) (string, bool) {
	if (field.Kind == "number" || field.Kind == "percentage") && len(value) > 0 &&
		(value[0] == '-' || (value[0] >= '0' && value[0] <= '9')) {
		return string(value), true
	}
	return panoramaOptionLabel(field, value)
}

func panoramaOptionLabel(field fieldDef, value json.RawMessage) (string, bool) {
	var ids []string
	switch field.Kind {
	case "select":
		var id string
		if err := json.Unmarshal(value, &id); err != nil || id == "" {
			return "", false
		}
		ids = []string{id}
	case "multi_select":
		if err := json.Unmarshal(value, &ids); err != nil || len(ids) == 0 {
			return "", false
		}
	default:
		return "", false
	}
	options := indexBy(field.Options, func(option optionDef) string { return option.ID })
	labels := make([]string, 0, len(ids))
	for _, id := range ids {
		option, exists := options[id]
		if !exists {
			return "", false
		}
		labels = append(labels, option.Label)
	}
	return strings.Join(labels, "、"), true
}

func populatePanoramaQueryStatuses(ctx context.Context, tx *sql.Tx, tenantID string, sources []panoramaQuerySource, rows []panoramaQueryRow) error {
	if len(rows) == 0 {
		return nil
	}
	projects, ids := make([]string, 0, len(rows)), make([]string, 0, len(rows))
	for _, row := range rows {
		projects = append(projects, sources[row.source].source.ProjectID)
		ids = append(ids, row.item.ID)
	}
	type status struct {
		projectID, recordID, name, category, color string
		termination                                *panoramaquery.RecordTermination
		freeze                                     *panoramaquery.RecordFreeze
	}
	dbRows, err := tx.QueryContext(ctx, `SELECT r.project_id, r.id,
			COALESCE(status_definition->>'name', ''), COALESCE(status_definition->>'category', ''), `+statussql.Color+`,
			r.terminated_at, COALESCE(r.terminated_by_member_id, ''), COALESCE(r.termination_reason_id, ''), COALESCE(r.termination_note, ''),
			r.frozen_at, COALESCE(r.frozen_by_member_id, ''), COALESCE(r.freeze_note, '')
		FROM unnest($2::text[], $3::uuid[]) requested(project_id, record_id)
		JOIN records r ON (r.tenant_id, r.project_id, r.id) = ($1, requested.project_id, requested.record_id)
		LEFT JOIN project_record_flows flow ON (flow.tenant_id, flow.project_id, flow.config_revision, flow.type_id, flow.flow_key)
			= (r.tenant_id, r.project_id, r.flow_config_revision, r.type_id, r.flow_key)
		LEFT JOIN LATERAL (
			SELECT def AS status_definition FROM jsonb_array_elements(flow.snapshot->'statuses') AS def WHERE def->>'id' = r.status LIMIT 1
		) matched_status ON true`, tenantID, projects, ids)
	if err != nil {
		return err
	}
	entries, err := platformdb.ScanRows(dbRows, func(row platformdb.RowScanner) (status, error) {
		var result status
		var terminatedAt, frozenAt sql.NullTime
		var terminatedBy, terminationReasonID, terminationNote string
		var frozenBy, freezeNote string
		err := row.Scan(
			&result.projectID, &result.recordID, &result.name, &result.category, &result.color,
			&terminatedAt, &terminatedBy, &terminationReasonID, &terminationNote,
			&frozenAt, &frozenBy, &freezeNote,
		)
		if terminatedAt.Valid {
			result.termination = &panoramaquery.RecordTermination{
				At:       terminatedAt.Time.UTC(),
				MemberID: terminatedBy,
				ReasonID: terminationReasonID,
				Note:     terminationNote,
			}
		}
		if frozenAt.Valid {
			result.freeze = &panoramaquery.RecordFreeze{
				At:       frozenAt.Time.UTC(),
				MemberID: frozenBy,
				Note:     freezeNote,
			}
		}
		return result, err
	})
	if err != nil {
		return err
	}
	byRecord := make(map[[2]string]status, len(entries))
	for _, entry := range entries {
		byRecord[[2]string{entry.projectID, entry.recordID}] = entry
	}
	for i, row := range rows {
		entry := byRecord[[2]string{projects[i], row.item.ID}]
		rows[i].statusName, rows[i].statusCategory, rows[i].statusColor = entry.name, entry.category, entry.color
		rows[i].item.Termination, rows[i].item.Freeze = entry.termination, entry.freeze
		if entry.termination != nil || entry.freeze != nil {
			rows[i].item.CanEdit = false
		}
	}
	return nil
}

type workItemRevisionKey struct {
	projectID string
	recordID  string
}

type workItemRevisionTarget struct {
	workItemRevisionKey
	admin bool
}

type workItemRevisionFacts struct {
	projectID, recordID string
	headerGeneration    int64
	fields              json.RawMessage
	assigneeGeneration  int64
	roles               json.RawMessage
}

func (facts workItemRevisionFacts) revision(subject authz.Subject) (panoramaquery.WorkItemRevision, error) {
	memberID := ""
	if subject.Kind() == authz.Member {
		memberID = subject.MemberID()
	}
	encoded, err := json.Marshal(struct {
		Domain, TenantID, ProjectID, RecordID, MemberID, AppID, InstallationID string
		HeaderGeneration                                                       int64
		AssigneeGeneration                                                     int64
		Fields, Roles                                                          json.RawMessage
	}{
		Domain:             "work-item-mutation-v1",
		TenantID:           subject.TenantID(),
		ProjectID:          facts.projectID,
		RecordID:           facts.recordID,
		MemberID:           memberID,
		AppID:              subject.ApplicationID(),
		InstallationID:     subject.InstallationID(),
		HeaderGeneration:   facts.headerGeneration,
		Fields:             facts.fields,
		AssigneeGeneration: facts.assigneeGeneration,
		Roles:              facts.roles,
	})
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(encoded)
	return panoramaquery.WorkItemRevision(hex.EncodeToString(digest[:])), nil
}

func loadWorkItemRevisionScope(ctx context.Context, tx *sql.Tx, subject authz.Subject, targets []workItemRevisionTarget,
	lifecycle authzsql.Lifecycle,
) (map[workItemRevisionKey]panoramaquery.WorkItemRevision, error) {
	revisions := make(map[workItemRevisionKey]panoramaquery.WorkItemRevision, len(targets))
	if len(targets) == 0 {
		return revisions, nil
	}
	projects := make([]string, 0, len(targets))
	ids := make([]string, 0, len(targets))
	admins := make([]bool, 0, len(targets))
	for _, target := range targets {
		projects = append(projects, target.projectID)
		ids = append(ids, target.recordID)
		admins = append(admins, target.admin)
	}
	member := ""
	if subject.Kind() == authz.Member {
		member = subject.MemberID()
	}
	fieldReadable := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("field"), authzsql.Param(5), authzsql.Ref("target.admin"))
	rowVisible := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(5), authzsql.Ref("target.admin"), lifecycle)
	query := `SELECT r.project_id, r.id, r.record_header_generation,
		COALESCE((SELECT jsonb_agg(jsonb_build_array(field.id, COALESCE(clock.generation,0)) ORDER BY field.id COLLATE "C")
			FROM field_defs field
			LEFT JOIN record_field_clocks clock ON (clock.tenant_id,clock.project_id,clock.record_id,clock.field_id)
				=(r.tenant_id,r.project_id,r.id,field.id)
			WHERE (field.tenant_id,field.project_id,field.type_id)=(r.tenant_id,r.project_id,r.type_id)
				AND field.kind<>'formula' AND ` + fieldReadable + `), '[]'::jsonb),
		CASE WHEN $5::text<>'' THEN COALESCE(assignee_clock.generation,0) ELSE 0 END,
		CASE WHEN $5::text<>'' THEN COALESCE((
			SELECT jsonb_agg(jsonb_build_array(role.item->>'id',COALESCE(role_clock.generation,0)) ORDER BY (role.item->>'id') COLLATE "C")
			FROM jsonb_array_elements(COALESCE(NULLIF(pinned.snapshot->'roles','null'::jsonb),'[]'::jsonb)) AS role(item)
			LEFT JOIN record_assignment_clocks role_clock ON (role_clock.tenant_id,role_clock.project_id,role_clock.record_id,role_clock.role_id)
				=(r.tenant_id,r.project_id,r.id,role.item->>'id')
			WHERE NOT (COALESCE(r.inactive_role_ids,'[]'::jsonb) ? (role.item->>'id'))
		), '[]'::jsonb) ELSE '[]'::jsonb END
		FROM unnest($2::text[],$3::uuid[],$4::boolean[]) AS target(project_id,id,admin)
		JOIN records r ON (r.tenant_id,r.project_id,r.id)=($1,target.project_id,target.id)
		JOIN project_record_flows pinned ON (pinned.tenant_id,pinned.project_id,pinned.config_revision,pinned.type_id,pinned.flow_key)
			=(r.tenant_id,r.project_id,r.flow_config_revision,r.type_id,r.flow_key)
		LEFT JOIN record_assignment_clocks assignee_clock ON (assignee_clock.tenant_id,assignee_clock.project_id,assignee_clock.record_id,assignee_clock.role_id)
			=(r.tenant_id,r.project_id,r.id,'')
		WHERE ` + rowVisible
	dbRows, err := tx.QueryContext(ctx, query, subject.TenantID(), projects, ids, admins, member)
	if err != nil {
		return nil, err
	}
	factsList, err := platformdb.ScanRows(dbRows, func(row platformdb.RowScanner) (workItemRevisionFacts, error) {
		var facts workItemRevisionFacts
		err := row.Scan(&facts.projectID, &facts.recordID, &facts.headerGeneration, &facts.fields, &facts.assigneeGeneration, &facts.roles)
		return facts, err
	})
	if err != nil {
		return nil, err
	}
	for _, facts := range factsList {
		revision, err := facts.revision(subject)
		if err != nil {
			return nil, err
		}
		revisions[workItemRevisionKey{facts.projectID, facts.recordID}] = revision
	}
	return revisions, nil
}

func projectPanoramaWorkItemSnapshots(ctx context.Context, tx *sql.Tx, subject authz.Subject,
	sources []panoramaQuerySource, rows []panoramaQueryRow,
) ([]panoramaquery.WorkItemQuerySnapshot, error) {
	targets := make([]workItemRevisionTarget, len(rows))
	for i, row := range rows {
		source := sources[row.source]
		targets[i] = workItemRevisionTarget{
			workItemRevisionKey: workItemRevisionKey{projectID: source.source.ProjectID, recordID: row.item.ID},
			admin:               source.access.admin,
		}
	}
	revisions, err := loadWorkItemRevisionScope(ctx, tx, subject, targets, authzsql.Active)
	if err != nil {
		return nil, err
	}
	items := make([]panoramaquery.WorkItemQuerySnapshot, len(rows))
	for i, row := range rows {
		revision := revisions[targets[i].workItemRevisionKey]
		if revision == "" {
			return nil, invisibleRecord()
		}
		items[i] = panoramaquery.WorkItemQuerySnapshot{RecordQueryItem: row.item, Revision: revision}
	}
	return items, nil
}

const (
	panoramaBasicCursorVersion  = 3
	panoramaAnchorCursorVersion = 4
)

type panoramaViewCursor struct {
	Version   int        `json:"v"`
	Scope     string     `json:"scope"`
	State     string     `json:"state"`
	ProjectID string     `json:"projectId"`
	ID        string     `json:"id"`
	At        *time.Time `json:"at,omitempty"`
	Title     *string    `json:"title,omitempty"`
	Anchor    string     `json:"anchor,omitempty"`
}

func panoramaRecordQueryScope(subject authz.Subject, viewID, search string, requested ViewOperations, skipDefaults bool) (string, error) {
	raw, err := json.Marshal([]any{"panorama_records_v1", subject.TenantID(), subject.MemberID(), viewID, search, requested, skipDefaults})
	if err != nil {
		return "", err
	}
	return recordQueryChecksum(raw), nil
}

func encodePanoramaViewCursor(scope, state string, order panoramaQueryOrder, row panoramaQueryRow, projectID string) (string, error) {
	position := panoramaViewCursor{Version: panoramaBasicCursorVersion, Scope: scope, State: state, ProjectID: projectID, ID: row.item.ID}
	if order.title {
		position.Title = &row.titleKey
	} else {
		position.At = &row.item.CreatedAt
	}
	return encodePanoramaCursor(position)
}

func encodePanoramaCursor(position panoramaViewCursor) (string, error) {
	raw, err := json.Marshal(position)
	return base64.RawURLEncoding.EncodeToString(raw), err
}

func decodePanoramaViewCursor(cursor, scope, state string, order panoramaQueryOrder) (panoramaViewCursor, error) {
	position, err := readPanoramaViewCursor(cursor, scope, state, panoramaBasicCursorVersion)
	if err != nil || cursor == "" {
		return position, err
	}
	invalidCursor := errs.Invalid("invalid_cursor", "全景视图分页标识无效或不属于此查询")
	if !validWorkItemID(position.ID) || (position.At == nil) == (position.Title == nil) || position.Anchor != "" ||
		order.title != (position.Title != nil) || (position.At != nil && position.At.IsZero()) ||
		(position.Title != nil && strings.ContainsRune(*position.Title, 0)) {
		return panoramaViewCursor{}, invalidCursor
	}
	return position, nil
}

func readPanoramaViewCursor(cursor, scope, state string, version int) (panoramaViewCursor, error) {
	if cursor == "" {
		return panoramaViewCursor{}, nil
	}
	invalidCursor := errs.Invalid("invalid_cursor", "全景视图分页标识无效或不属于此查询")
	if len(cursor) > 4096 {
		return panoramaViewCursor{}, invalidCursor
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(cursor)
	if err != nil || !utf8.Valid(raw) {
		return panoramaViewCursor{}, invalidCursor
	}
	var position panoramaViewCursor
	if err := json.Unmarshal(raw, &position); err != nil ||
		(position.Version != panoramaBasicCursorVersion && position.Version != panoramaAnchorCursorVersion) ||
		position.Scope != scope || !configIdentifier.MatchString(position.ProjectID) || !configIdentifier.MatchString(position.ID) {
		return panoramaViewCursor{}, invalidCursor
	}
	if position.State != state {
		return panoramaViewCursor{}, errs.Conflict("stale_query_cursor", "视图或可访问的数据源已更新，请从首屏重新加载")
	}
	if position.Version != version {
		return panoramaViewCursor{}, invalidCursor
	}
	return position, nil
}
