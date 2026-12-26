package panorama

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	panoramaquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/panorama"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzread"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

var configIdentifier = validate.ConfigIdentifierPattern

// Service executes read-only panorama view, workload timeline, workload navigation,
// and workload source options queries.
type Service struct {
	tx *platformdb.TxManager
}

// NewService constructs a panorama read-only query service backed by tx.
func NewService(tx *platformdb.TxManager) *Service {
	return &Service{tx: tx}
}

type groupAccessCache struct {
	loaded bool
	ids    []string
}

type formulaAccessCache struct {
	byType  map[string][]fieldDef
	rollups map[string]projectRollup
}

type readAccess struct {
	tx               *sql.Tx
	subject          authz.Subject
	projectID        string
	admin            bool
	projectEditor    bool
	publicMetricOnly bool
	groupAccess      *groupAccessCache
	formulaAccess    *formulaAccessCache
}

func newReadAccess(tx *sql.Tx, subject authz.Subject, projectID string) readAccess {
	return readAccess{
		tx:            tx,
		subject:       subject,
		projectID:     projectID,
		groupAccess:   &groupAccessCache{},
		formulaAccess: &formulaAccessCache{},
	}
}

func (access readAccess) tenantID() string {
	return access.subject.TenantID()
}

func (access readAccess) memberID() string {
	if access.subject.Kind() != authz.Member {
		return ""
	}
	return access.subject.MemberID()
}

func (access readAccess) matchesGroups(ctx context.Context, groups []string) (bool, error) {
	if len(groups) == 0 || access.memberID() == "" {
		return false, nil
	}
	if !access.groupAccess.loaded {
		ids, err := activePermissionGroupIDs(ctx, access.tx, access.subject, access.projectID)
		if err != nil {
			return false, err
		}
		access.groupAccess.ids, access.groupAccess.loaded = ids, true
	}
	return matchesGroupIDs(access.groupAccess.ids, groups), nil
}

func matchesGroupIDs(active, allowed []string) bool {
	return slices.ContainsFunc(allowed, func(id string) bool { return slices.Contains(active, id) })
}

func applicationOperationForbidden() error {
	return errs.Forbidden("application_operation_forbidden", "应用身份不能执行此操作")
}

func panoramaViewMissing() error {
	return errs.Concealed("panorama_view_not_found", "全景视图不存在或无法访问")
}

func invisibleRecord() error {
	return errs.Concealed("record_not_found", "工作项不存在或无法访问")
}

func validWorkItemID(id string) bool {
	return platformid.IsValidUUIDv7(id)
}

func validPlanningTeamID(id string) bool {
	parsed, err := uuid.Parse(id)
	return err == nil && parsed != uuid.Nil && parsed.String() == id
}

func validDefinitionIDs(ids []string, limit int) bool {
	return validate.ValidDefinitionIDs(ids, limit)
}

func normalizeSearch(value string) (string, bool) {
	search := strings.TrimSpace(value)
	return search, utf8.ValidString(search) && utf8.RuneCountInString(search) <= 200 && !strings.ContainsRune(search, 0)
}

func indexBy[T any](items []T, key func(T) string) map[string]T {
	return validate.IndexBy(items, key)
}

func recordQueryChecksum(raw []byte) string {
	checksum := sha256.Sum256(raw)
	return base64.RawURLEncoding.EncodeToString(checksum[:])
}

func scanString(row platformdb.RowScanner) (string, error) {
	var id string
	err := row.Scan(&id)
	return id, err
}

func requireMemberSubject(subject authz.Subject, missingErr error) error {
	if subject.Kind() == authz.Installation {
		return applicationOperationForbidden()
	}
	if subject.Kind() != authz.Member || subject.TenantID() == "" || subject.MemberID() == "" {
		return missingErr
	}
	return nil
}

func panoramaMemberReadScope(tx *sql.Tx, subject authz.Subject) (authz.Context[sql.Tx], error) {
	if err := requireMemberSubject(subject, panoramaViewMissing()); err != nil {
		return authz.Context[sql.Tx]{}, err
	}
	scope, err := authz.NewTenantContext(tx, subject, subject.TenantID(), "panorama_view.read")
	if errors.Is(err, authz.ErrSubjectNotAllowed) {
		return authz.Context[sql.Tx]{}, applicationOperationForbidden()
	}
	if errors.Is(err, authz.ErrInvalidContext) {
		return authz.Context[sql.Tx]{}, panoramaViewMissing()
	}
	return scope, err
}

const (
	tenantMemberActiveSQL = `EXISTS (SELECT 1 FROM tenant_members m LEFT JOIN users u ON u.id = m.user_id
		WHERE m.tenant_id = $1 AND m.id = $2 AND m.disabled_at IS NULL AND (m.user_id IS NULL OR u.status = 'active'))`

	projectRowColumns = `p.id, p.name, p.space_id, p.template_id, p.template_revision, p.lifecycle_revision`

	projectTypeColumns = `t.id, t.name, t.is_task, t.disabled, COALESCE(NULLIF(t.visibility, 'project'), ''),
		t.action_policy, to_jsonb(t.read_group_ids), t.visibility_rules, t.overall_schedule, COALESCE((
		SELECT jsonb_agg(jsonb_build_object('id', f.id, 'kind', f.kind,
			'formula', f.formula,
			'readRoleIds', NULLIF(f.read_role_ids, '{}'::text[]),
			'readGroupIds', NULLIF(f.read_group_ids, '{}'::text[]),
			'options', COALESCE((SELECT jsonb_agg(jsonb_build_object('id', o.id, 'label', o.label, 'color', o.color, 'disabled', o.disabled, 'parentId', o.parent_id)
				ORDER BY o.position, o.id) FROM field_options o WHERE
				(o.tenant_id, o.project_id, o.type_id, o.field_id) = (f.tenant_id, f.project_id, f.type_id, f.id)
			), '[]'::jsonb)) ORDER BY f.position, f.id)
		FROM field_defs f WHERE (f.tenant_id, f.project_id, f.type_id) = (t.tenant_id, t.project_id, t.id)
	), '[]'::jsonb)`

	panoramaViewSelectSQL = `SELECT v.id, v.space_id, v.visibility, v.settings
	FROM panorama_views v
	JOIN active_spaces s ON (s.tenant_id,s.id)=(v.tenant_id,v.space_id)
	JOIN space_effective_members m ON (m.tenant_id,m.space_id,m.member_id)=(v.tenant_id,v.space_id,$2)
	LEFT JOIN LATERAL (
		SELECT candidate.role, candidate.is_direct
		FROM (
			SELECT grant_row.role, true AS is_direct FROM panorama_view_member_grants grant_row
			WHERE (grant_row.tenant_id,grant_row.view_id,grant_row.member_id) = (v.tenant_id,v.id,$2)
			UNION ALL
			SELECT group_grant.role, false FROM panorama_view_group_grants group_grant
			JOIN tenant_permission_groups g ON (g.tenant_id,g.id) = (group_grant.tenant_id,group_grant.group_id)
			JOIN tenant_permission_group_effective_members roster
				ON (roster.tenant_id,roster.group_id,roster.member_id) = (g.tenant_id,g.id,$2)
			WHERE (group_grant.tenant_id,group_grant.view_id) = (v.tenant_id,v.id)
			AND g.active AND permission_group_space_allows(g.tenant_id,g.space_id,NULL,v.space_id,$2)
		) candidate ORDER BY (candidate.role = 'collaborator') DESC, candidate.is_direct DESC LIMIT 1
	) view_grant ON v.visibility = 'shared'
	WHERE v.tenant_id = $1 AND v.deleted_at IS NULL AND (
		(v.visibility='private' AND v.created_by_member_id=$2)
		OR (v.visibility='shared' AND (m.role='admin' OR v.access_mode='space' OR view_grant.role IS NOT NULL))
	)`
)

type projectRow struct {
	project          panoramaquery.Project
	templateID       sql.NullString
	templateRevision sql.NullInt64
}

func (row *projectRow) targets() []any {
	return []any{
		&row.project.ID, &row.project.Name, &row.project.SpaceID,
		&row.templateID, &row.templateRevision, &row.project.LifecycleRevision,
	}
}

func (row projectRow) value() panoramaquery.Project {
	project := row.project
	if row.templateID.Valid {
		project.TemplateID = row.templateID.String
	}
	if row.templateRevision.Valid {
		project.TemplateRevision = row.templateRevision.Int64
	}
	return project
}

func scanPanoramaView(row platformdb.RowScanner) (storedPanoramaView, error) {
	var view storedPanoramaView
	var settings []byte
	if err := row.Scan(&view.ID, &view.SpaceID, &view.Visibility, &settings); err != nil {
		return storedPanoramaView{}, err
	}
	var stored storedPanoramaViewSettings
	if err := json.Unmarshal(settings, &stored); err != nil {
		return storedPanoramaView{}, err
	}
	view.Name = stored.Name
	view.Scope = stored.Scope
	view.Sort = stored.Sort
	view.Sources = stored.Sources
	view.Columns = stored.Columns
	view.DefaultOperations = stored.DefaultOperations
	if view.DefaultOperations != nil {
		view.DefaultOperations.Bindings = stored.DefaultBindings
	}
	view.WorkloadTimelineDefaults = stored.WorkloadTimelineDefaults
	view.ColumnKinds = stored.ColumnKinds
	view.WorkloadNavigationPublished = stored.WorkloadNavigationPublished
	return view, nil
}

func findPanoramaView(ctx context.Context, tx *sql.Tx, subject authz.Subject, viewID string) (storedPanoramaView, error) {
	scope, err := panoramaMemberReadScope(tx, subject)
	if err != nil {
		return storedPanoramaView{}, err
	}
	query := panoramaViewSelectSQL + ` AND v.id = $3`
	view, found, err := platformdb.ScanOptional(
		scope.Transaction().QueryRowContext(ctx, query, scope.TenantID(), scope.Subject().MemberID(), viewID),
		scanPanoramaView,
	)
	if err != nil {
		return storedPanoramaView{}, err
	}
	if !found {
		return storedPanoramaView{}, panoramaViewMissing()
	}
	return view, nil
}

func requireSpaceAccess(ctx context.Context, tx *sql.Tx, subject authz.Subject, spaceID string) error {
	if err := requireMemberSubject(subject, errs.Concealed("space_not_found", "空间不存在或无法访问")); err != nil {
		return err
	}
	var id string
	err := tx.QueryRowContext(ctx, `SELECT s.id
		FROM active_spaces s JOIN space_effective_members m ON (m.tenant_id,m.space_id)=(s.tenant_id,s.id)
		WHERE (s.tenant_id,s.id,m.member_id)=($1,$2,$3)`,
		subject.TenantID(), spaceID, subject.MemberID()).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return errs.Concealed("space_not_found", "空间不存在或无法访问")
	}
	return err
}

func projectRoleAccess(ctx context.Context, tx *sql.Tx, subject authz.Subject, projectID string) (panoramaquery.Project, int64, string, error) {
	if err := requireMemberSubject(subject, errs.Concealed("project_not_found", "项目不存在或无法访问")); err != nil {
		return panoramaquery.Project{}, 0, "", err
	}
	project, revision, role, err := authzread.ProjectRoleAccessWithProject(ctx, tx, subject, projectID, false)
	if err != nil {
		return panoramaquery.Project{}, 0, "", err
	}
	return panoramaquery.Project{
		ID:                project.ID,
		Name:              project.Name,
		SpaceID:           project.SpaceID,
		TemplateID:        project.TemplateID,
		TemplateRevision:  project.TemplateRevision,
		LifecycleRevision: project.LifecycleRevision,
	}, revision, role, nil
}

func activePermissionGroupIDs(ctx context.Context, tx *sql.Tx, subject authz.Subject, projectID string) ([]string, error) {
	return authzread.ActivePermissionGroupIDs(ctx, tx, subject, projectID, "")
}

func scanEntityTypeWithPrefix(row platformdb.RowScanner, prefix ...any) (entityTypeDef, error) {
	var result entityTypeDef
	var policy, readGroups, visibilityRules, overallSchedule, fields []byte
	err := row.Scan(append(prefix, &result.ID, &result.Name, &result.IsTask, &result.Disabled,
		&result.Visibility, &policy, &readGroups, &visibilityRules, &overallSchedule, &fields)...)
	if err != nil {
		return entityTypeDef{}, err
	}
	if err := json.Unmarshal(fields, &result.Fields); err != nil {
		return entityTypeDef{}, err
	}
	if len(policy) != 0 {
		if err := json.Unmarshal(policy, &result.ActionPolicy); err != nil {
			return entityTypeDef{}, err
		}
	}
	if len(overallSchedule) != 0 {
		if err := json.Unmarshal(overallSchedule, &result.OverallSchedule); err != nil {
			return entityTypeDef{}, err
		}
	}
	if err := json.Unmarshal(readGroups, &result.ReadGroupIDs); err != nil {
		return entityTypeDef{}, err
	}
	if len(result.ReadGroupIDs) == 0 {
		result.ReadGroupIDs = nil
	}
	if len(visibilityRules) != 0 {
		if err := json.Unmarshal(visibilityRules, &result.VisibilityRules); err != nil {
			return entityTypeDef{}, err
		}
		if len(result.VisibilityRules) == 0 {
			result.VisibilityRules = nil
		}
	}
	return result, nil
}

func loadProjectTypes(ctx context.Context, tx *sql.Tx, tenantID, projectID string) ([]entityTypeDef, error) {
	rows, err := tx.QueryContext(ctx, `SELECT `+projectTypeColumns+` FROM entity_types t
		WHERE t.tenant_id = $1 AND t.project_id = $2 ORDER BY t.position, t.id`, tenantID, projectID)
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, func(row platformdb.RowScanner) (entityTypeDef, error) {
		return scanEntityTypeWithPrefix(row)
	})
}

func loadProjectDefinition(ctx context.Context, tx *sql.Tx, tenantID, projectID string, revision int64) (projectDefinition, error) {
	var definition projectDefinition
	var snapshot []byte
	err := tx.QueryRowContext(ctx, `SELECT definition FROM project_config_revisions
		WHERE (tenant_id, project_id, revision) = ($1, $2, $3)`, tenantID, projectID, revision).Scan(&snapshot)
	if errors.Is(err, sql.ErrNoRows) {
		return definition, errs.Concealed("project_config_not_found", "项目配置版本不存在或无法访问")
	}
	if err != nil {
		return definition, err
	}
	if err := json.Unmarshal(snapshot, &definition); err != nil {
		return definition, err
	}
	definition.Revision = revision
	return definition, nil
}

type panoramaSourceCatalogEntry struct {
	source    viewSource
	access    readAccess
	kind      entityTypeDef
	revision  int64
	project   panoramaquery.Project
	spaceName string
}

type panoramaQueryColumn struct {
	id    string
	field fieldDef
}

type panoramaQuerySource struct {
	source               viewSource
	access               readAccess
	fixedViewID          string
	project              panoramaquery.Project
	spaceName            string
	typeName             string
	configRevision       int64
	mappings             []panoramaQueryColumn
	catalogFields        []fieldDef
	operationsDisallowed bool
	typeUnrestricted     bool
	teamWorkloadEnabled  bool
	workloadNodeIDs      []string
	overallSchedule      *overallScheduleDef
	isTask               bool
}

// Project and type access is enforced in SQL. Check source filters only
// after that projection so inaccessible sources cannot affect availability.
func usableSourceCatalog(entries []panoramaSourceCatalogEntry) ([]panoramaSourceCatalogEntry, bool) {
	stale := false
	usable := slices.DeleteFunc(entries, func(entry panoramaSourceCatalogEntry) bool {
		if validPanoramaFilter(entry.source.Filter, entry.kind.Fields) {
			return false
		}
		stale = stale || entry.access.admin
		return true
	})
	return usable, stale
}

func loadPanoramaSourceCatalog(ctx context.Context, tx *sql.Tx, subject authz.Subject, sources []viewSource, includeProject bool) ([]panoramaSourceCatalogEntry, error) {
	catalog, err := loadAuthorizedSourceCatalog(ctx, tx, subject, sources, includeProject)
	if err != nil {
		return nil, err
	}
	catalog, _ = usableSourceCatalog(catalog)
	return catalog, nil
}

func loadAuthorizedSourceCatalog(ctx context.Context, tx *sql.Tx, subject authz.Subject, sources []viewSource, includeProject bool) ([]panoramaSourceCatalogEntry, error) {
	if len(sources) == 0 {
		return nil, nil
	}
	scope, err := panoramaMemberReadScope(tx, subject)
	if err != nil {
		return nil, err
	}
	projectIDs := make([]string, 0, len(sources))
	typeIDs := make([]string, 0, len(sources))
	for _, source := range sources {
		projectIDs = append(projectIDs, source.ProjectID)
		typeIDs = append(typeIDs, source.TypeID)
	}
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
	rows, err := scope.Transaction().QueryContext(ctx, query, scope.TenantID(), scope.Subject().MemberID(), projectIDs, typeIDs, includeProject)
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
			access = newReadAccess(scope.Transaction(), subject, entry.project.ID)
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

func panoramaFieldKind(field fieldDef) string {
	if field.Formula != nil {
		return "formula:" + field.Formula.ResultKind
	}
	return field.Kind
}

func loadPanoramaQuerySources(ctx context.Context, tx *sql.Tx, subject authz.Subject, view storedPanoramaView, includeProject bool) ([]panoramaQuerySource, error) {
	catalog, err := loadPanoramaSourceCatalog(ctx, tx, subject, view.Sources, includeProject)
	if err != nil {
		return nil, err
	}
	return panoramaQuerySourcesFromCatalog(view, catalog, includeProject), nil
}

func panoramaQuerySourcesFromCatalog(view storedPanoramaView, catalog []panoramaSourceCatalogEntry, includeProject bool) []panoramaQuerySource {
	type fieldMapping struct{ columnID, fieldID string }
	mappingsBySource := make(map[[2]string][]fieldMapping, len(catalog))
	for _, column := range view.Columns {
		for _, mapping := range column.Mappings {
			key := [2]string{mapping.ProjectID, mapping.TypeID}
			mappingsBySource[key] = append(mappingsBySource[key], fieldMapping{columnID: column.ID, fieldID: mapping.FieldID})
		}
	}
	sources := make([]panoramaQuerySource, 0, len(catalog))
	for _, metadata := range catalog {
		source, kind := metadata.source, metadata.kind
		entry := panoramaQuerySource{
			source:               source,
			access:               metadata.access,
			configRevision:       metadata.revision,
			typeName:             kind.Name,
			operationsDisallowed: kind.Visibility == panoramaquery.ParticipantsRecordVisibility || len(kind.ReadGroupIDs) != 0,
			typeUnrestricted:     entityTypeUnrestricted(kind),
			teamWorkloadEnabled:  kind.ActionPolicy != nil && kind.ActionPolicy.TeamWorkload != nil,
			overallSchedule:      kind.OverallSchedule,
			isTask:               kind.IsTask,
			catalogFields:        kind.Fields,
		}
		if view.Scope == panoramaquery.ViewScopeFixed {
			entry.fixedViewID = view.ID
		}
		if includeProject {
			entry.project, entry.spaceName = metadata.project, metadata.spaceName
		}
		fields := indexBy(kind.Fields, func(field fieldDef) string { return field.ID })
		for _, mapping := range mappingsBySource[[2]string{source.ProjectID, source.TypeID}] {
			field, exists := fields[mapping.fieldID]
			if exists && panoramaFieldKind(field) == view.ColumnKinds[mapping.columnID] {
				entry.mappings = append(entry.mappings, panoramaQueryColumn{id: mapping.columnID, field: field})
			}
		}
		sources = append(sources, entry)
	}
	return sources
}
