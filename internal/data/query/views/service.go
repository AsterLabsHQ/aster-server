package views

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	viewsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/views"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzread"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

const (
	viewScopeCondition         = "condition"
	viewScopeFixed             = "fixed"
	viewAccessProject          = "project"
	viewAccessRestricted       = "restricted"
	viewAccessViewer           = "viewer"
	viewAccessCollaborator     = "collaborator"
	projectViewModeTree        = "tree"
	projectViewCriteriaReaders = "view_readers"
	projectViewCriteriaAdmins  = "project_administrators"

	projectHierarchyTreeLevelHierarchy = "hierarchy"
	projectHierarchyTreeLevelTask      = "task"
	maxRecordHierarchyDepth            = 10
	maxProjectHierarchyTreeLevels      = maxRecordHierarchyDepth - 1
	maxRecordTreeRows                  = 2000
	maxProjectViewScheduleAssignees    = 100
	maxBusinessLineFilterSelectors     = 40
	maxBusinessLines                   = 2000
	maxBusinessLineDepth               = 32

	nodeInactive  = "inactive"
	nodeWaiting   = "waiting"
	nodeActive    = "active"
	nodeCompleted = "completed"
	nodeSkipped   = "skipped"
)

// Service provides read-only project view listing, detail projection, and tree queries.
type Service struct {
	tx *platformdb.TxManager
}

// NewService constructs a views read-only query service backed by tx.
func NewService(tx *platformdb.TxManager) *Service {
	return &Service{tx: tx}
}

// Views lists the saved project views visible to subject in projectID, projected
// according to subject's current field and type permissions.
func (s *Service) Views(ctx context.Context, subject authz.Subject, projectID string) ([]viewsquery.ProjectViewSettings, error) {
	if s == nil || s.tx == nil {
		return nil, platformdb.ErrNilDB
	}
	var result []viewsquery.ProjectViewSettings
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		role, err := projectViewRole(ctx, tx, subject, projectID, "project_view.read")
		if err != nil {
			return err
		}
		views, err := listAccessibleViews(ctx, tx, subject, projectID, role == "admin")
		if err != nil {
			return err
		}
		if len(views) > 0 {
			access := newReadAccess(tx, viewsquery.MemberCaller(subject), projectID)
			access.admin = role == "admin"
			catalog, err := readViewCatalog(ctx, access, views)
			if err != nil {
				return err
			}
			projection := newViewSettingsProjection(access, catalog, role)
			for i := range views {
				if err := projection.metadata(ctx, &views[i]); err != nil {
					return err
				}
			}
		}
		result = make([]viewsquery.ProjectViewSettings, 0, len(views))
		for _, item := range views {
			result = append(result, item.Settings())
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// View returns one saved project view visible to subject, including its
// caller-scoped settings, fixed membership, and lifecycle revisions.
func (s *Service) View(ctx context.Context, subject authz.Subject, projectID, viewID string) (viewsquery.ProjectViewSettings, error) {
	if s == nil || s.tx == nil {
		return viewsquery.ProjectViewSettings{}, platformdb.ErrNilDB
	}
	var result viewsquery.ProjectViewSettings
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		role, err := projectViewRole(ctx, tx, subject, projectID, "project_view.read")
		if err != nil {
			return err
		}
		view, found, err := findAccessibleView(ctx, tx, subject, projectID, viewID, role == "admin")
		if err != nil {
			return err
		}
		if !found {
			return errs.Concealed("view_not_found", "视图不存在或无法访问")
		}
		access := newReadAccess(tx, viewsquery.MemberCaller(subject), projectID)
		access.admin = role == "admin"
		if err := projectViewMetadata(ctx, access, role, &view); err != nil {
			return err
		}
		if err := projectViewMembershipMetadata(ctx, access, &view); err != nil {
			return err
		}
		result = view.Settings()
		return nil
	})
	if err != nil {
		return viewsquery.ProjectViewSettings{}, err
	}
	return result, nil
}

// QueryProjectViewTree executes a hierarchical tree query against a saved tree view.
func (s *Service) QueryProjectViewTree(ctx context.Context, caller viewsquery.Caller, projectID, viewID string, input viewsquery.TreeQuery) (viewsquery.TreePage, error) {
	if s == nil || s.tx == nil {
		return viewsquery.TreePage{}, platformdb.ErrNilDB
	}
	if !configIdentifier.MatchString(viewID) {
		return viewsquery.TreePage{}, errs.Invalid("invalid_view_id", "请选择有效的视图")
	}
	var page viewsquery.TreePage
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		access, configRevision, err := authorizeTreeResourceRead(ctx, tx, caller, projectID, "project_view.query_tree")
		if err != nil {
			return err
		}
		view, err := findProjectTreeView(ctx, access, viewID)
		if err != nil {
			return err
		}
		if view.Tree == nil || view.Mode != projectViewModeTree {
			return errs.Invalid("invalid_tree_view", "请选择树形视图")
		}
		definition, err := loadProjectDefinition(ctx, tx, caller.Subject.TenantID(), projectID, configRevision)
		if err != nil {
			return err
		}
		tree, err := resolveProjectTreeView(&definition, view)
		if err != nil {
			return err
		}
		viewRevision, err := projectViewReadRevision(ctx, access, view)
		if err != nil {
			return err
		}
		page, err = queryRecordTree(ctx, access, tree, view, configRevision, viewRevision, input)
		return err
	})
	if err != nil {
		return viewsquery.TreePage{}, err
	}
	return page, nil
}

// LoadRecordQueryViewTx loads and authorizes a saved project view for a
// work-item read or export query inside an existing read-only transaction.
// Unlike tree/schedule view queries, saved-view filtering on work-item list and
// export endpoints requires the member-only project_view.read permission.
func LoadRecordQueryViewTx(
	ctx context.Context,
	tx *sql.Tx,
	caller viewsquery.Caller,
	projectID, viewID string,
	admin bool,
	includeRevision bool,
) (viewsquery.SavedView, viewsquery.ProjectViewReadRevision, error) {
	if viewID == "" {
		return viewsquery.SavedView{}, "", nil
	}
	if tx == nil {
		return viewsquery.SavedView{}, "", platformdb.ErrNilTransaction
	}
	scope, err := projectAuthContext(tx, caller.Subject, projectID, "project_view.read")
	if err != nil {
		return viewsquery.SavedView{}, "", err
	}
	view, found, err := findAccessibleView(ctx, scope.Transaction(), scope.Subject(), scope.ProjectID(), viewID, admin)
	if err != nil {
		return viewsquery.SavedView{}, "", err
	}
	if !found {
		return viewsquery.SavedView{}, "", errs.Concealed("view_not_found", "视图不存在或无法访问")
	}
	if !projectViewMayQuery(view, admin) {
		return viewsquery.SavedView{}, "", errs.Forbidden("project_view_query_forbidden", "当前成员无权执行此视图的查询")
	}
	if !includeRevision {
		view.Board = nil
		return view, "", nil
	}
	access := newReadAccess(scope.Transaction(), caller, scope.ProjectID())
	access.admin = admin
	visible := view
	revision, err := projectedViewReadRevision(ctx, access, &visible)
	if err != nil {
		return viewsquery.SavedView{}, "", err
	}
	// Queries use the saved criteria but only disclose visible limits.
	view.Board = visible.Board
	return view, revision, nil
}

// ResolveRecordFilterTx replaces the current member, relative dates, and sprint
// references of a filter. Today follows the base time zone of the project's space.
func ResolveRecordFilterTx(
	ctx context.Context,
	tx *sql.Tx,
	caller viewsquery.Caller,
	projectID string,
	filter *viewsquery.RecordQueryFilter,
	fields map[string]configengine.RecordFilterField,
) (*viewsquery.RecordQueryFilter, error) {
	return resolveRecordFilterTx(ctx, tx, caller, projectID, filter, fields, false)
}

func resolveRecordFilterTx(
	ctx context.Context,
	tx *sql.Tx,
	caller viewsquery.Caller,
	projectID string,
	filter *viewsquery.RecordQueryFilter,
	fields map[string]configengine.RecordFilterField,
	publicRead bool,
) (*viewsquery.RecordQueryFilter, error) {
	dynamic := configengine.RecordFilterIsDynamic(filter)
	needsZone := configengine.RecordFilterNeedsZone(filter)
	usesSprint := configengine.RecordFilterUsesSprint(filter)
	if !dynamic && !needsZone && !usesSprint {
		return filter, nil
	}
	resolved := filter
	if dynamic || needsZone {
		var zone string
		if err := tx.QueryRowContext(ctx, `SELECT space.base_time_zone FROM projects p
			JOIN spaces space ON (space.tenant_id, space.id) = (p.tenant_id, p.space_id)
			WHERE (p.tenant_id, p.id) = ($1, $2)`, caller.Subject.TenantID(), projectID).Scan(&zone); err != nil {
			return nil, err
		}
		location, err := time.LoadLocation(zone)
		if err != nil {
			return nil, err
		}
		configengine.AllowRecordFilterProperties(fields, zone)
		resolved, err = configengine.ResolveRecordFilter(filter, fields, caller.Subject.MemberID(), time.Now().In(location))
		if err != nil {
			return nil, err
		}
	}
	if usesSprint {
		if resolved == filter {
			resolved = configengine.CloneRecordFilter(filter, nil)
		}
		if err := resolveSprintFilterTx(ctx, tx, caller, projectID, resolved, fields, publicRead); err != nil {
			return nil, err
		}
	}
	return resolved, nil
}

type projectSprintFilterConfig struct {
	sprintTypeIDs []string
	srcRelIDs     []string
	tgtRelIDs     []string
	restricted    bool
}

func (c projectSprintFilterConfig) hasRelations() bool {
	return len(c.srcRelIDs) > 0 || len(c.tgtRelIDs) > 0
}

func loadProjectSprintFilterConfigsTx(ctx context.Context, tx *sql.Tx, tenantID string, projectIDs []string) (map[string]projectSprintFilterConfig, error) {
	configs := make(map[string]projectSprintFilterConfig, len(projectIDs))
	if len(projectIDs) == 0 {
		return configs, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT p.id, jsonb_build_object(
			'types', jsonb_path_query_array(rev.definition, '$.types[*] ? (exists (@.sprint))'),
			'relations', COALESCE(rev.definition->'relations', '[]'::jsonb))
		FROM projects p
		JOIN project_config_revisions rev
			ON (rev.tenant_id, rev.project_id, rev.revision) = (
				p.tenant_id, p.id,
				COALESCE(NULLIF(p.current_config_revision, 0), (
					SELECT latest.revision FROM project_config_revisions latest
					WHERE (latest.tenant_id, latest.project_id) = (p.tenant_id, p.id)
					ORDER BY latest.revision DESC LIMIT 1
				))
			)
		WHERE p.tenant_id = $1 AND p.id = ANY($2::text[])
		  AND jsonb_path_exists(rev.definition, '$.types[*].sprint')`, tenantID, projectIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var projectID string
		var raw []byte
		if err := rows.Scan(&projectID, &raw); err != nil {
			return nil, err
		}
		var def configengine.ProjectDefinition
		if err := json.Unmarshal(raw, &def); err != nil {
			return nil, err
		}
		rels := make(map[string]configengine.Relation, len(def.Relations))
		for _, rel := range def.Relations {
			rels[rel.ID] = rel
		}
		var cfg projectSprintFilterConfig
		for _, kind := range def.Types {
			if kind.Sprint == nil || len(kind.Sprint.ItemRelationIDs) == 0 {
				continue
			}
			cfg.sprintTypeIDs = append(cfg.sprintTypeIDs, kind.ID)
			if (kind.Visibility != "" && kind.Visibility != "project") ||
				len(kind.ReadGroupIDs) > 0 || len(kind.VisibilityRules) > 0 {
				cfg.restricted = true
			}
			for _, relID := range kind.Sprint.ItemRelationIDs {
				rel, ok := rels[relID]
				if !ok {
					continue
				}
				if _, ok := configengine.SprintItemRelationTarget(rel, kind.ID); !ok {
					continue
				}
				if rel.SourceTypeID == kind.ID {
					cfg.srcRelIDs = append(cfg.srcRelIDs, rel.ID)
				} else {
					cfg.tgtRelIDs = append(cfg.tgtRelIDs, rel.ID)
				}
			}
		}
		configs[projectID] = cfg
	}
	return configs, rows.Err()
}

type sprintFilterRequests struct {
	needsActive bool
	explicitIDs []string
	hasPresence bool
}

func collectSprintFilterRequests(filter *viewsquery.RecordQueryFilter, req *sprintFilterRequests) {
	if filter == nil {
		return
	}
	for i := range filter.All {
		collectSprintFilterRequests(&filter.All[i], req)
	}
	for i := range filter.Any {
		collectSprintFilterRequests(&filter.Any[i], req)
	}
	if filter.Property != "sprint" {
		return
	}
	switch filter.Operator {
	case "is_empty", "is_set":
		req.hasPresence = true
	case "any_of", "none_of":
		var items []string
		if json.Unmarshal(filter.Value, &items) != nil {
			return
		}
		for _, item := range items {
			if item == "active" {
				req.needsActive = true
			} else if !slices.Contains(req.explicitIDs, item) {
				req.explicitIDs = append(req.explicitIDs, item)
			}
		}
	}
}

func resolveSprintFilterTx(
	ctx context.Context,
	tx *sql.Tx,
	caller viewsquery.Caller,
	projectID string,
	filter *viewsquery.RecordQueryFilter,
	fields map[string]configengine.RecordFilterField,
	publicRead bool,
) error {
	configs, err := loadProjectSprintFilterConfigsTx(ctx, tx, caller.Subject.TenantID(), []string{projectID})
	if err != nil {
		return err
	}
	cfg := configs[projectID]
	field := fields["record.sprint"]
	field.SprintSourceRelationIDs = cfg.srcRelIDs
	field.SprintTargetRelationIDs = cfg.tgtRelIDs
	fields["record.sprint"] = field

	var req sprintFilterRequests
	collectSprintFilterRequests(filter, &req)

	var (
		activeIDs         []string
		visibleExplicit   = make(map[string]bool)
		visibleAllSprints []string
		rewritePresence   bool
	)
	if len(cfg.sprintTypeIDs) > 0 && (req.needsActive || len(req.explicitIDs) > 0 || (req.hasPresence && cfg.restricted)) {
		memberID := ""
		admin := false
		memberHasProject := true
		if !publicRead && caller.Subject.Kind() == authz.Member {
			memberID = caller.Subject.MemberID()
			_, role, err := authzread.ProjectRoleAccess(ctx, tx, caller.Subject, projectID, false)
			if err != nil {
				if errs.HasCode(err, "project_not_found") {
					memberHasProject = false
				} else {
					return err
				}
			} else {
				admin = role == "admin"
			}
		}
		if req.needsActive && memberHasProject {
			var rows *sql.Rows
			if publicRead {
				rows, err = tx.QueryContext(ctx, `SELECT r.id::text
					FROM records r
					JOIN project_record_flows flow
						ON (flow.tenant_id, flow.project_id, flow.config_revision, flow.type_id, flow.flow_key)
						 = (r.tenant_id, r.project_id, r.flow_config_revision, r.type_id, r.flow_key)
					CROSS JOIN LATERAL (
						SELECT definition->>'category' AS category
						FROM jsonb_array_elements(flow.snapshot->'statuses') AS definition
						WHERE definition->>'id' = r.status
						LIMIT 1
					) status
					WHERE r.tenant_id = $1 AND r.project_id = $2
						AND r.type_id = ANY($3::text[])
						AND r.terminated_at IS NULL
						AND status.category = 'in_progress'
						AND `+authzsql.PublicRowVisible(authzsql.Table("r"), authzsql.Active)+`
					ORDER BY r.id`,
					caller.Subject.TenantID(), projectID, cfg.sprintTypeIDs)
			} else {
				rows, err = tx.QueryContext(ctx, `SELECT r.id::text
					FROM records r
					JOIN project_record_flows flow
						ON (flow.tenant_id, flow.project_id, flow.config_revision, flow.type_id, flow.flow_key)
						 = (r.tenant_id, r.project_id, r.flow_config_revision, r.type_id, r.flow_key)
					CROSS JOIN LATERAL (
						SELECT definition->>'category' AS category
						FROM jsonb_array_elements(flow.snapshot->'statuses') AS definition
						WHERE definition->>'id' = r.status
						LIMIT 1
					) status
					WHERE r.tenant_id = $1 AND r.project_id = $2
						AND r.type_id = ANY($3::text[])
						AND r.terminated_at IS NULL
						AND status.category = 'in_progress'
						AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(4), authzsql.Param(5), authzsql.Active)+`
					ORDER BY r.id`,
					caller.Subject.TenantID(), projectID, cfg.sprintTypeIDs, memberID, admin)
			}
			if err != nil {
				return err
			}
			activeIDs, err = platformdb.ScanRows(rows, func(row platformdb.RowScanner) (string, error) {
				var id string
				return id, row.Scan(&id)
			})
			if err != nil {
				return err
			}
		}
		if len(req.explicitIDs) > 0 && memberHasProject {
			var rows *sql.Rows
			if publicRead {
				rows, err = tx.QueryContext(ctx, `SELECT r.id::text
					FROM records r
					WHERE r.tenant_id = $1 AND r.project_id = $2
						AND r.type_id = ANY($3::text[])
						AND r.id = ANY($4::uuid[])
						AND `+authzsql.PublicRowVisible(authzsql.Table("r"), authzsql.Active),
					caller.Subject.TenantID(), projectID, cfg.sprintTypeIDs, req.explicitIDs)
			} else {
				rows, err = tx.QueryContext(ctx, `SELECT r.id::text
					FROM records r
					WHERE r.tenant_id = $1 AND r.project_id = $2
						AND r.type_id = ANY($3::text[])
						AND r.id = ANY($4::uuid[])
						AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(5), authzsql.Param(6), authzsql.Active),
					caller.Subject.TenantID(), projectID, cfg.sprintTypeIDs, req.explicitIDs, memberID, admin)
			}
			if err != nil {
				return err
			}
			ids, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (string, error) {
				var id string
				return id, row.Scan(&id)
			})
			if err != nil {
				return err
			}
			for _, id := range ids {
				visibleExplicit[id] = true
			}
		}
		// Restricted sprint types cannot use raw link presence without leaking hidden sprints.
		if req.hasPresence && cfg.restricted && (publicRead || !admin) {
			rewritePresence = true
			if memberHasProject {
				var rows *sql.Rows
				if publicRead {
					rows, err = tx.QueryContext(ctx, `SELECT r.id::text
						FROM records r
						WHERE r.tenant_id = $1 AND r.project_id = $2
							AND r.type_id = ANY($3::text[])
							AND `+authzsql.PublicRowVisible(authzsql.Table("r"), authzsql.Active)+`
						ORDER BY r.id`,
						caller.Subject.TenantID(), projectID, cfg.sprintTypeIDs)
				} else {
					rows, err = tx.QueryContext(ctx, `SELECT r.id::text
						FROM records r
						WHERE r.tenant_id = $1 AND r.project_id = $2
							AND r.type_id = ANY($3::text[])
							AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(4), authzsql.Param(5), authzsql.Active)+`
						ORDER BY r.id`,
						caller.Subject.TenantID(), projectID, cfg.sprintTypeIDs, memberID, admin)
				}
				if err != nil {
					return err
				}
				visibleAllSprints, err = platformdb.ScanRows(rows, func(row platformdb.RowScanner) (string, error) {
					var id string
					return id, row.Scan(&id)
				})
				if err != nil {
					return err
				}
			}
		}
	}
	return rewriteSprintFilterNode(filter, activeIDs, visibleExplicit, visibleAllSprints, rewritePresence)
}

func rewriteSprintFilterNode(
	filter *viewsquery.RecordQueryFilter,
	activeIDs []string,
	visibleExplicit map[string]bool,
	visibleAllSprints []string,
	rewritePresence bool,
) error {
	if filter == nil {
		return nil
	}
	for i := range filter.All {
		if err := rewriteSprintFilterNode(&filter.All[i], activeIDs, visibleExplicit, visibleAllSprints, rewritePresence); err != nil {
			return err
		}
	}
	for i := range filter.Any {
		if err := rewriteSprintFilterNode(&filter.Any[i], activeIDs, visibleExplicit, visibleAllSprints, rewritePresence); err != nil {
			return err
		}
	}
	if filter.Property != "sprint" {
		return nil
	}
	switch filter.Operator {
	case "is_set", "is_empty":
		if !rewritePresence {
			return nil
		}
		if filter.Operator == "is_set" {
			filter.Operator = "any_of"
		} else {
			filter.Operator = "none_of"
		}
		ids := visibleAllSprints
		if len(ids) == 0 {
			ids = []string{configengine.EmptySprintFilterSentinel}
		}
		raw, err := json.Marshal(ids)
		if err != nil {
			return err
		}
		filter.Value = raw
	case "any_of", "none_of":
		var items []string
		if json.Unmarshal(filter.Value, &items) != nil {
			return nil
		}
		resolved := make([]string, 0, len(items))
		seen := make(map[string]bool, len(items))
		add := func(id string) {
			if !seen[id] {
				seen[id] = true
				resolved = append(resolved, id)
			}
		}
		for _, item := range items {
			if item == "active" {
				for _, id := range activeIDs {
					add(id)
				}
			} else if visibleExplicit[item] {
				add(item)
			}
		}
		if len(resolved) == 0 {
			resolved = []string{configengine.EmptySprintFilterSentinel}
		}
		raw, err := json.Marshal(resolved)
		if err != nil {
			return err
		}
		filter.Value = raw
	}
	return nil
}

func projectAuthContext(tx *sql.Tx, subject authz.Subject, projectID, permissionID string) (authz.Context[sql.Tx], error) {
	if subject.Kind() == 0 {
		return authz.Context[sql.Tx]{}, errs.Concealed("project_not_found", "项目不存在或无法访问")
	}
	if projectID == "" || strings.TrimSpace(projectID) != projectID {
		return authz.Context[sql.Tx]{}, errs.Concealed("project_not_found", "项目不存在或无法访问")
	}
	scope, err := authz.NewProjectContext(tx, subject, subject.TenantID(), projectID, permissionID)
	if errors.Is(err, authz.ErrSubjectNotAllowed) {
		return authz.Context[sql.Tx]{}, errs.Forbidden("application_operation_forbidden", "应用身份不能执行此操作")
	}
	if errors.Is(err, authz.ErrInvalidContext) {
		if subject.Kind() == authz.Installation {
			return authz.Context[sql.Tx]{}, invalidApplicationToken()
		}
		return authz.Context[sql.Tx]{}, errs.Concealed("project_not_found", "项目不存在或无法访问")
	}
	return scope, err
}

func projectViewRole(ctx context.Context, tx *sql.Tx, subject authz.Subject, projectID, permissionID string) (string, error) {
	scope, err := projectAuthContext(tx, subject, projectID, permissionID)
	if err != nil {
		return "", err
	}
	_, role, err := projectRoleAccess(ctx, scope.Transaction(), scope.Subject(), scope.ProjectID())
	return role, err
}

func authorizeTreeResourceRead(ctx context.Context, tx *sql.Tx, caller viewsquery.Caller, projectID, permissionID string) (readAccess, int64, error) {
	scope, err := projectAuthContext(tx, caller.Subject, projectID, permissionID)
	if err != nil {
		return readAccess{}, 0, err
	}
	access := newReadAccess(scope.Transaction(), caller, scope.ProjectID())
	if scope.Subject().Kind() == authz.Installation {
		revision, err := applicationProjectRevision(ctx, scope.Transaction(), caller, scope.ProjectID(), scope.Permission().InstallationScope)
		return access, revision, err
	}
	revision, role, err := projectRoleAccess(ctx, scope.Transaction(), scope.Subject(), scope.ProjectID())
	access.admin = role == "admin"
	access.projectEditor = role == "editor"
	return access, revision, err
}

func projectRoleAccess(ctx context.Context, tx *sql.Tx, subject authz.Subject, projectID string) (int64, string, error) {
	if subject.Kind() != authz.Member {
		return 0, "", errs.Forbidden("application_operation_forbidden", "应用身份不能执行此操作")
	}
	return authzread.ProjectRoleAccess(ctx, tx, subject, projectID, false)
}

func invalidApplicationToken() error {
	return errs.Unauthorized("invalid_token", "应用访问令牌无效或已过期")
}

func applicationProjectRevision(ctx context.Context, tx *sql.Tx, caller viewsquery.Caller, projectID, requiredScope string) (int64, error) {
	subject := caller.Subject
	if subject.Kind() != authz.Installation || subject.TenantID() == "" || subject.ApplicationID() == "" ||
		subject.InstallationID() == "" || caller.InstallationTokenDigest == [32]byte{} {
		return 0, invalidApplicationToken()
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
		return 0, invalidApplicationToken()
	}
	if err != nil {
		return 0, err
	}
	var scopes []string
	if err := json.Unmarshal(rawScopes, &scopes); err != nil {
		return 0, err
	}
	if requiredScope != "" && !slices.Contains(scopes, requiredScope) {
		return 0, errs.Forbidden("insufficient_scope", "应用访问令牌未获得此权限")
	}
	var revision int64
	err = tx.QueryRowContext(ctx, `SELECT COALESCE(p.current_config_revision, 0)
		FROM active_projects p JOIN application_project_grants grant_role
			ON (grant_role.tenant_id, grant_role.project_id) = (p.tenant_id, p.id)
		WHERE p.tenant_id = $1 AND p.id = $2 AND grant_role.installation_id = $3`,
		subject.TenantID(), projectID, subject.InstallationID()).Scan(&revision)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, errs.Concealed("project_not_found", "项目不存在或无法访问")
	}
	if err != nil {
		return 0, err
	}
	return revision, nil
}

func isTenantAdmin(ctx context.Context, tx *sql.Tx, subject authz.Subject) (bool, error) {
	if subject.Kind() != authz.Member || subject.MemberID() == "" {
		return false, nil
	}
	var allowed bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM tenant_admins a
		JOIN tenant_members m ON (m.tenant_id, m.id) = (a.tenant_id, a.member_id)
		LEFT JOIN users u ON u.id = m.user_id
		WHERE a.tenant_id = $1 AND a.member_id = $2 AND m.disabled_at IS NULL
		AND (m.user_id IS NULL OR u.status = 'active'))`,
		subject.TenantID(), subject.MemberID()).Scan(&allowed)
	return allowed, err
}

const accessibleViewColumns = `project_views.id, project_views.revision, project_views.settings, project_views.access_mode,
	COALESCE(view_grant.role, ''), COALESCE(view_grant.is_direct, false), project_views.active_generation`

const applicationProjectViewVisibilitySQL = `project_views.deleted_at IS NULL
	AND project_views.visibility='shared' AND project_views.access_mode='project'
	AND (NULLIF(project_views.settings->>'typeId','') IS NULL OR EXISTS (
		SELECT 1 FROM entity_types kind WHERE (kind.tenant_id,kind.project_id,kind.id)=
		(project_views.tenant_id,project_views.project_id,project_views.settings->>'typeId') AND cardinality(kind.read_group_ids)=0))`

func listAccessibleViews(ctx context.Context, tx *sql.Tx, subject authz.Subject, projectID string, admin bool) ([]viewsquery.SavedView, error) {
	groupGrant := authzsql.ActivePermissionGroup(
		authzsql.Ref("group_grant.tenant_id"),
		authzsql.Ref("group_grant.project_id"),
		authzsql.Param(3),
		authzsql.OneGroupID(authzsql.Ref("group_grant.group_id")),
	)
	typeGroupGrant := authzsql.ActivePermissionGroup(
		authzsql.Ref("kind.tenant_id"),
		authzsql.Ref("kind.project_id"),
		authzsql.Param(3),
		authzsql.GroupIDsColumn(authzsql.Table("kind")),
	)
	query := `SELECT ` + accessibleViewColumns + ` FROM project_views LEFT JOIN LATERAL (
		SELECT $3::text AS member_id, candidate.role, candidate.is_direct
		FROM (
			SELECT grant_row.role, true AS is_direct FROM project_view_member_grants grant_row
			WHERE (grant_row.tenant_id,grant_row.project_id,grant_row.view_id) =
				(project_views.tenant_id,project_views.project_id,project_views.id) AND grant_row.member_id = $3
			UNION ALL
			SELECT group_grant.role, false FROM project_view_group_grants group_grant
			WHERE (group_grant.tenant_id,group_grant.project_id,group_grant.view_id) =
				(project_views.tenant_id,project_views.project_id,project_views.id) AND ` + groupGrant + `
		) candidate ORDER BY (candidate.role = 'collaborator') DESC, candidate.is_direct DESC LIMIT 1
	) view_grant ON project_views.visibility = 'shared'
	WHERE project_views.tenant_id = $1 AND project_views.project_id = $2
		AND (project_views.deleted_at IS NULL AND (
			(project_views.visibility = 'private' AND project_views.created_by_member_id = $3)
			OR (project_views.visibility = 'shared' AND ($4::boolean OR project_views.access_mode = 'project' OR view_grant.member_id IS NOT NULL))))
		AND ($4::boolean OR NULLIF(project_views.settings->>'typeId', '') IS NULL OR EXISTS (
			SELECT 1 FROM entity_types kind WHERE (kind.tenant_id, kind.project_id, kind.id) =
				(project_views.tenant_id, project_views.project_id, project_views.settings->>'typeId')
			AND (cardinality(kind.read_group_ids) = 0 OR ` + typeGroupGrant + `)))
	ORDER BY project_views.visibility, project_views.settings->>'name', project_views.id`
	rows, err := tx.QueryContext(ctx, query, subject.TenantID(), projectID, subject.MemberID(), admin)
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, scanAccessibleView)
}

func findAccessibleView(ctx context.Context, tx *sql.Tx, subject authz.Subject, projectID, viewID string, admin bool) (viewsquery.SavedView, bool, error) {
	groupGrant := authzsql.ActivePermissionGroup(
		authzsql.Ref("group_grant.tenant_id"),
		authzsql.Ref("group_grant.project_id"),
		authzsql.Param(4),
		authzsql.OneGroupID(authzsql.Ref("group_grant.group_id")),
	)
	typeGroupGrant := authzsql.ActivePermissionGroup(
		authzsql.Ref("kind.tenant_id"),
		authzsql.Ref("kind.project_id"),
		authzsql.Param(4),
		authzsql.GroupIDsColumn(authzsql.Table("kind")),
	)
	query := `SELECT ` + accessibleViewColumns + ` FROM project_views LEFT JOIN LATERAL (
		SELECT $4::text AS member_id, candidate.role, candidate.is_direct
		FROM (
			SELECT grant_row.role, true AS is_direct FROM project_view_member_grants grant_row
			WHERE (grant_row.tenant_id,grant_row.project_id,grant_row.view_id) =
				(project_views.tenant_id,project_views.project_id,project_views.id) AND grant_row.member_id = $4
			UNION ALL
			SELECT group_grant.role, false FROM project_view_group_grants group_grant
			WHERE (group_grant.tenant_id,group_grant.project_id,group_grant.view_id) =
				(project_views.tenant_id,project_views.project_id,project_views.id) AND ` + groupGrant + `
		) candidate ORDER BY (candidate.role = 'collaborator') DESC, candidate.is_direct DESC LIMIT 1
	) view_grant ON project_views.visibility = 'shared'
	WHERE (project_views.tenant_id,project_views.project_id,project_views.id) = ($1,$2,$3)
		AND (project_views.deleted_at IS NULL AND (
			(project_views.visibility = 'private' AND project_views.created_by_member_id = $4)
			OR (project_views.visibility = 'shared' AND ($5::boolean OR project_views.access_mode = 'project' OR view_grant.member_id IS NOT NULL))))
		AND ($5::boolean OR NULLIF(project_views.settings->>'typeId', '') IS NULL OR EXISTS (
			SELECT 1 FROM entity_types kind WHERE (kind.tenant_id, kind.project_id, kind.id) =
				(project_views.tenant_id, project_views.project_id, project_views.settings->>'typeId')
			AND (cardinality(kind.read_group_ids) = 0 OR ` + typeGroupGrant + `)))`
	return platformdb.ScanOptional(tx.QueryRowContext(ctx, query, subject.TenantID(), projectID, viewID, subject.MemberID(), admin), scanAccessibleView)
}

func findProjectTreeView(ctx context.Context, access readAccess, viewID string) (viewsquery.SavedView, error) {
	subject := access.caller.Subject
	var view viewsquery.SavedView
	var found bool
	var err error
	if subject.Kind() == authz.Installation {
		query := `SELECT id,revision,settings,access_mode,''::text,false,active_generation FROM project_views
			WHERE (project_views.tenant_id,project_views.project_id,project_views.id)=($1,$2,$3) AND ` + applicationProjectViewVisibilitySQL
		view, found, err = platformdb.ScanOptional(access.tx.QueryRowContext(ctx, query, subject.TenantID(), access.projectID, viewID), scanAccessibleView)
	} else {
		view, found, err = findAccessibleView(ctx, access.tx, subject, access.projectID, viewID, access.admin)
	}
	if err != nil {
		return viewsquery.SavedView{}, err
	}
	if !found {
		return viewsquery.SavedView{}, errs.Concealed("view_not_found", "视图不存在或无法访问")
	}
	if !projectViewMayQuery(view, access.admin) {
		return viewsquery.SavedView{}, errs.Forbidden("project_view_query_forbidden", "当前成员无权执行此视图的查询")
	}
	return view, nil
}

type storedProjectViewSettings struct {
	viewsquery.ViewInput
	TreeBinding string `json:"treeBinding,omitempty"`
}

func scanAccessibleView(row platformdb.RowScanner) (viewsquery.SavedView, error) {
	var item viewsquery.SavedView
	var revision int64
	var data []byte
	if err := row.Scan(&item.ID, &revision, &data, &item.AccessMode, &item.MemberGrantRole, &item.MemberGrantDirect, &item.ActiveGeneration); err != nil {
		return viewsquery.SavedView{}, err
	}
	var settings storedProjectViewSettings
	if err := json.Unmarshal(data, &settings); err != nil {
		return viewsquery.SavedView{}, err
	}
	item.ViewInput, item.TreeBinding = settings.ViewInput, settings.TreeBinding
	item.RecordIDs, item.Access = nil, nil
	if filter, err := configengine.NormalizeRecordQueryFilterForRead(item.Filter); err == nil {
		item.Filter = filter
	}
	if len(item.QuickFilters) == 0 {
		item.QuickFilters = nil
	} else {
		quickFilters := slices.Clone(item.QuickFilters)
		for i := range quickFilters {
			if filter, err := configengine.NormalizeRecordQueryFilterForRead(quickFilters[i].Filter); err == nil {
				quickFilters[i].Filter = filter
			}
		}
		item.QuickFilters = quickFilters
	}
	if tree, err := normalizeProjectTreeViewSettings(item.Tree, item.FormulaSort); err == nil {
		item.Tree = tree
	}
	if schedule, err := normalizeProjectViewScheduleSettings(item.Schedule, item.Mode); err == nil {
		item.Schedule = schedule
	}
	item.Revision = revision
	return item, nil
}
