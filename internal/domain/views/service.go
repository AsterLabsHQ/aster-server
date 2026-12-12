// Package views owns the write domain for project views, panorama views,
// workload pins, metric boards, metric charts, chart snapshots, and record
// related view settings.
package views

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"ones.local/backend/internal/contracts/definitioncontract"
	"ones.local/backend/internal/contracts/viewscontract"
	"ones.local/backend/internal/kernel/authz"
	"ones.local/backend/internal/kernel/authzread"
	"ones.local/backend/internal/kernel/authzsql"
	"ones.local/backend/internal/platform/clock"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/errs"
	platformid "ones.local/backend/internal/platform/id"
	"ones.local/backend/internal/platform/validate"
)

const (
	MaxPanoramaSources         = viewscontract.MaxPanoramaSources
	maxProjectDefinitionBytes  = 1 << 20
	viewScopeCondition         = "condition"
	viewScopeFixed             = "fixed"
	maxFixedViewMembershipEdit = 500
	maxFixedViewMembership     = 5000
	projectViewCriteriaReaders = "view_readers"
	projectViewCriteriaAdmins  = "project_administrators"
	projectViewModeTree        = "tree"
	viewAccessProject          = "project"
	viewAccessRestricted       = "restricted"
	viewAccessViewer           = "viewer"
	viewAccessCollaborator     = "collaborator"
	maxViewAccessGrants        = 200
	panoramaAccessSpace        = "space"
	metricChartPanoramaOwner   = "panorama_view"
	metricChartProjectOwner    = "project_view"
	metricChartBoardOwner      = "metric_board"
	metricChartDetailOwner     = "work_item_type_detail"
	metricChartLiveMode        = "live"
	metricChartSnapshotMode    = "snapshot"
	maxMetricChartsPerOwner    = 50
	maxMetricChartSnapshots    = 12
)

// Type aliases re-export the shared L2 viewskit contracts cleanly on domain/views.
type (
	Actor                                 = viewscontract.Actor
	DetailMetricChartIDEntry              = viewscontract.DetailMetricChartIDEntry
	Collaborators                         = viewscontract.Collaborators
	CatalogSearchTitleWriter              = viewscontract.CatalogSearchTitleWriter
	CatalogSearchTitleWriterFunc          = viewscontract.CatalogSearchTitleWriterFunc
	ProjectEventWriter                    = viewscontract.ProjectEventWriter
	ProjectEventWriterFunc                = viewscontract.ProjectEventWriterFunc
	SnapshotScope                         = viewscontract.SnapshotScope
	SnapshotCalculation                   = viewscontract.SnapshotCalculation
	SnapshotCalculator                    = viewscontract.SnapshotCalculator
	SnapshotCalculatorFunc                = viewscontract.SnapshotCalculatorFunc
	ProjectViewUpdatePlan                 = viewscontract.ProjectViewUpdatePlan
	ProjectViewCollaborators              = viewscontract.ProjectViewCollaborators
	PanoramaViewCollaborators             = viewscontract.PanoramaViewCollaborators
	MetricsCollaborators                  = viewscontract.MetricsCollaborators
	RelatedViewSettingsContext            = viewscontract.RelatedViewSettingsContext
	RelatedViewSettingsCollaborators      = viewscontract.RelatedViewSettingsCollaborators
	RecordPageQuery                       = viewscontract.RecordPageQuery
	RecordQueryFilter                     = viewscontract.RecordQueryFilter
	RecordFormulaSort                     = viewscontract.RecordFormulaSort
	BusinessLineFilter                    = viewscontract.BusinessLineFilter
	ProjectTreeViewSettings               = viewscontract.ProjectTreeViewSettings
	ProjectTreeViewLevel                  = viewscontract.ProjectTreeViewLevel
	ProjectViewScheduleSettings           = viewscontract.ProjectViewScheduleSettings
	ProjectViewScheduleLevel              = viewscontract.ProjectViewScheduleLevel
	ProjectViewScheduleNodeFilter         = viewscontract.ProjectViewScheduleNodeFilter
	ProjectViewSettingsRevision           = viewscontract.ProjectViewSettingsRevision
	ProjectViewLifecycleRevision          = viewscontract.ProjectViewLifecycleRevision
	ProjectViewMembershipRevision         = viewscontract.ProjectViewMembershipRevision
	ViewAccessSettings                    = viewscontract.ViewAccessSettings
	ViewAccessInput                       = viewscontract.ViewAccessInput
	ViewAccessGrant                       = viewscontract.ViewAccessGrant
	ViewAccessGroupGrant                  = viewscontract.ViewAccessGroupGrant
	ViewInput                             = viewscontract.ViewInput
	SavedView                             = viewscontract.SavedView
	ProjectViewEditInput                  = viewscontract.ProjectViewEditInput
	ProjectViewSettings                   = viewscontract.ProjectViewSettings
	FixedViewMembershipInput              = viewscontract.FixedViewMembershipInput
	ViewRecycleBinEntry                   = viewscontract.ViewRecycleBinEntry
	ViewRecycleBinPage                    = viewscontract.ViewRecycleBinPage
	ColumnBindings                        = viewscontract.ColumnBindings
	PanoramaViewSource                    = viewscontract.PanoramaViewSource
	PanoramaViewColumnMapping             = viewscontract.PanoramaViewColumnMapping
	PanoramaViewColumn                    = viewscontract.PanoramaViewColumn
	PanoramaViewOperations                = viewscontract.PanoramaViewOperations
	PanoramaWorkloadTimelineNodeFilter    = viewscontract.PanoramaWorkloadTimelineNodeFilter
	PanoramaWorkloadTimelineDefaults      = viewscontract.PanoramaWorkloadTimelineDefaults
	PanoramaSettingsRevision              = viewscontract.PanoramaSettingsRevision
	PanoramaViewAccessRevision            = viewscontract.PanoramaViewAccessRevision
	PanoramaRecycleRevision               = viewscontract.PanoramaRecycleRevision
	PanoramaViewRecordRef                 = viewscontract.PanoramaViewRecordRef
	PanoramaViewInput                     = viewscontract.PanoramaViewInput
	PanoramaView                          = viewscontract.PanoramaView
	PanoramaViewEditInput                 = viewscontract.PanoramaViewEditInput
	PanoramaViewAccessInput               = viewscontract.PanoramaViewAccessInput
	PanoramaViewMembershipInput           = viewscontract.PanoramaViewMembershipInput
	PanoramaViewRecycleBinEntry           = viewscontract.PanoramaViewRecycleBinEntry
	PanoramaViewRecycleBinPage            = viewscontract.PanoramaViewRecycleBinPage
	PanoramaWorkloadViewPin               = viewscontract.PanoramaWorkloadViewPin
	PanoramaWorkloadNavigationPublication = viewscontract.PanoramaWorkloadNavigationPublication
	PanoramaMetricDateRange               = viewscontract.PanoramaMetricDateRange
	PanoramaMetricFormula                 = viewscontract.PanoramaMetricFormula
	PanoramaMetricFormulaOperand          = viewscontract.PanoramaMetricFormulaOperand
	PanoramaMetricDimension               = viewscontract.PanoramaMetricDimension
	PanoramaMetricMeasure                 = viewscontract.PanoramaMetricMeasure
	PanoramaMetricQueryInput              = viewscontract.PanoramaMetricQueryInput
	PanoramaMetricBucket                  = viewscontract.PanoramaMetricBucket
	MetricChartDisplay                    = viewscontract.MetricChartDisplay
	MetricChartSort                       = viewscontract.MetricChartSort
	MetricChartPivot                      = viewscontract.MetricChartPivot
	MetricChartPivotResult                = viewscontract.MetricChartPivotResult
	MetricChartPivotCell                  = viewscontract.MetricChartPivotCell
	MetricChartRef                        = viewscontract.MetricChartRef
	MetricChartSnapshotSummary            = viewscontract.MetricChartSnapshotSummary
	MetricChartOwner                      = viewscontract.MetricChartOwner
	MetricChartInput                      = viewscontract.MetricChartInput
	MetricBoardChartSettings              = viewscontract.MetricBoardChartSettings
	PanoramaMetricSourcePublication       = viewscontract.PanoramaMetricSourcePublication
	MetricChart                           = viewscontract.MetricChart
	MetricChartRecycleBinEntry            = viewscontract.MetricChartRecycleBinEntry
	MetricChartRecycleBinPage             = viewscontract.MetricChartRecycleBinPage
	MetricBoardScope                      = viewscontract.MetricBoardScope
	MetricBoardTypeFilter                 = viewscontract.MetricBoardTypeFilter
	MetricBoardFilters                    = viewscontract.MetricBoardFilters
	MetricBoard                           = viewscontract.MetricBoard
	MetricBoardInput                      = viewscontract.MetricBoardInput
	MetricBoardRecycleBinEntry            = viewscontract.MetricBoardRecycleBinEntry
	MetricBoardRecycleBinPage             = viewscontract.MetricBoardRecycleBinPage
	MetricBoardChartSource                = viewscontract.MetricBoardChartSource
	MetricBoardChartInput                 = viewscontract.MetricBoardChartInput
	MetricBoardChart                      = viewscontract.MetricBoardChart
	MetricChartSnapshotRefreshInput       = viewscontract.MetricChartSnapshotRefreshInput
	MetricChartSnapshotResult             = viewscontract.MetricChartSnapshotResult
	MetricChartSnapshot                   = viewscontract.MetricChartSnapshot
	RecordRelatedViewOperations           = viewscontract.RecordRelatedViewOperations
	RecordRelatedViewSettings             = viewscontract.RecordRelatedViewSettings
	RecordRelatedViewSettingsInput        = viewscontract.RecordRelatedViewSettingsInput
)

var (
	ValidProjectViewSettingsRevision   = viewscontract.ValidProjectViewSettingsRevision
	ValidProjectViewLifecycleRevision  = viewscontract.ValidProjectViewLifecycleRevision
	ValidProjectViewMembershipRevision = viewscontract.ValidProjectViewMembershipRevision
	ValidPanoramaSettingsRevision      = viewscontract.ValidPanoramaSettingsRevision
	ValidPanoramaViewAccessRevision    = viewscontract.ValidPanoramaViewAccessRevision
	ValidPanoramaRecycleRevision       = viewscontract.ValidPanoramaRecycleRevision
	ValidMetricChartID                 = viewscontract.ValidMetricChartID
	ValidMetricBoardID                 = viewscontract.ValidMetricBoardID
	ValidMetricChartSnapshotID         = viewscontract.ValidMetricChartSnapshotID
	ValidWorkItemID                    = viewscontract.ValidWorkItemID
)

// Service implements the views bounded context write and configuration surface.
type Service struct {
	tx            *platformdb.TxManager
	clock         clock.Clock
	collaborators Collaborators
}

// NewService constructs a views domain service backed by tx and collaborators.
func NewService(tx *platformdb.TxManager, collaborators Collaborators) *Service {
	return &Service{
		tx:            tx,
		clock:         clock.System(),
		collaborators: collaborators,
	}
}

type scanner = platformdb.RowScanner
type Error = errs.Error

var configIdentifier = validate.ConfigIdentifierPattern

func configText(value string, max int) bool { return validate.ConfigText(value, max) }

func invalid(code, message string) error   { return errs.Invalid(code, message) }
func missing(code, message string) error   { return errs.NotFound(code, message) }
func conflict(code, message string) error  { return errs.Conflict(code, message) }
func forbidden(code, message string) error { return errs.Forbidden(code, message) }

func applicationOperationForbidden() error {
	return forbidden("application_operation_forbidden", "应用身份不能执行此操作")
}

func invalidApplicationToken() error {
	return &Error{Status: http.StatusUnauthorized, Code: "invalid_token", Message: "应用访问令牌无效或已过期"}
}

func tenantMembershipRequired() error {
	return forbidden("tenant_membership_required", "需要组织成员权限")
}

func newSystemID() (string, error) {
	return platformid.NewString()
}

func validRecordIDs(ids []string, limit int) bool {
	if len(ids) > limit {
		return false
	}
	seen := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		if !ValidWorkItemID(id) {
			return false
		}
		if _, exists := seen[id]; exists {
			return false
		}
		seen[id] = struct{}{}
	}
	return true
}

func sliceOrEmpty[T any](items []T) []T { return validate.SliceOrEmpty(items) }

func indexBy[T any](items []T, key func(T) string) map[string]T { return validate.IndexBy(items, key) }

func sameDefinition(a, b any) bool {
	left, leftErr := json.Marshal(a)
	right, rightErr := json.Marshal(b)
	return leftErr == nil && rightErr == nil && bytes.Equal(left, right)
}

func recordQueryChecksum(data []byte) string {
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}

func recordPageLimit(limit int) (int, error) {
	if limit == 0 {
		return 50, nil
	}
	if limit < 1 || limit > 100 {
		return 0, invalid("invalid_limit", "每页工作项数量须为 1 至 100")
	}
	return limit, nil
}

type recycleBinPosition struct {
	Scope     string     `json:"scope"`
	DeletedAt *time.Time `json:"at"`
	ID        string     `json:"id"`
}

func recycleBinPagination(input RecordPageQuery, actor Actor, kind, containerID string) (int, recycleBinPosition, error) {
	limit, err := recordPageLimit(input.Limit)
	if err != nil {
		return 0, recycleBinPosition{}, err
	}
	scopeBytes, err := json.Marshal([]string{actor.TenantID(), actor.MemberID(), kind, containerID})
	if err != nil {
		return 0, recycleBinPosition{}, err
	}
	scope := recordQueryChecksum(scopeBytes)
	if input.Cursor == "" {
		return limit, recycleBinPosition{Scope: scope}, nil
	}
	invalidCursor := invalid("invalid_cursor", "回收站分页标识无效")
	if len(input.Cursor) > 512 {
		return 0, recycleBinPosition{}, invalidCursor
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(input.Cursor)
	var position recycleBinPosition
	if err != nil || json.Unmarshal(raw, &position) != nil || position.Scope != scope || position.DeletedAt == nil ||
		position.DeletedAt.IsZero() || !configIdentifier.MatchString(position.ID) {
		return 0, recycleBinPosition{}, invalidCursor
	}
	return limit, position, nil
}

func recycleBinCursor(scope, id string, deletedAt time.Time) (string, error) {
	encoded, err := json.Marshal(recycleBinPosition{Scope: scope, DeletedAt: &deletedAt, ID: id})
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(encoded), nil
}

const tenantMemberActiveSQL = authzsql.TenantMemberActiveSQL

func tenantMemberActive(ctx context.Context, tx *sql.Tx, tenantID, memberID string) (bool, error) {
	var active bool
	err := tx.QueryRowContext(ctx, `SELECT `+tenantMemberActiveSQL, tenantID, memberID).Scan(&active)
	return active, err
}

func requireTenantMember(ctx context.Context, tx *sql.Tx, actor Actor) error {
	if actor.IsApplication() {
		return applicationOperationForbidden()
	}
	if actor.Kind() != authz.Member {
		return tenantMembershipRequired()
	}
	active, err := tenantMemberActive(ctx, tx, actor.TenantID(), actor.MemberID())
	if err == nil && !active {
		return tenantMembershipRequired()
	}
	return err
}

func lockTenantDirectory(ctx context.Context, tx *sql.Tx, tenantID string) error {
	var id string
	err := tx.QueryRowContext(ctx, `SELECT id FROM tenants WHERE id = $1 FOR SHARE`, tenantID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return missing("tenant_not_found", "组织不存在或无法访问")
	}
	return err
}

type projectSummary struct {
	ID      string
	SpaceID string
}

func projectRoleAccess(ctx context.Context, tx *sql.Tx, actor Actor, projectID string, lock bool) (projectSummary, int64, string, error) {
	project, revision, role, err := authzread.ProjectRoleAccessWithProject(ctx, tx, actor.Subject, projectID, lock)
	if err != nil {
		return projectSummary{}, 0, "", err
	}
	return projectSummary{ID: project.ID, SpaceID: project.SpaceID}, revision, role, nil
}

type spaceSummary struct {
	ID   string
	Role string
}

func spaceAccess(ctx context.Context, tx *sql.Tx, actor Actor, spaceID string, write bool) (spaceSummary, error) {
	if actor.IsApplication() {
		return spaceSummary{}, applicationOperationForbidden()
	}
	if write {
		var locked string
		err := tx.QueryRowContext(ctx, `SELECT s.id FROM spaces s WHERE (s.tenant_id,s.id)=($1,$2) AND s.deleted_at IS NULL
			AND EXISTS (SELECT 1 FROM space_effective_members m WHERE (m.tenant_id,m.space_id,m.member_id)=(s.tenant_id,s.id,$3))
			FOR UPDATE OF s`, actor.TenantID(), spaceID, actor.MemberID()).Scan(&locked)
		if errors.Is(err, sql.ErrNoRows) {
			return spaceSummary{}, missing("space_not_found", "空间不存在或无法访问")
		}
		if err != nil {
			return spaceSummary{}, err
		}
	}
	var space spaceSummary
	err := tx.QueryRowContext(ctx, `SELECT s.id, m.role
		FROM active_spaces s JOIN space_effective_members m ON (m.tenant_id,m.space_id)=(s.tenant_id,s.id)
		WHERE (s.tenant_id,s.id,m.member_id)=($1,$2,$3)`, actor.TenantID(), spaceID, actor.MemberID()).Scan(&space.ID, &space.Role)
	if errors.Is(err, sql.ErrNoRows) {
		return spaceSummary{}, missing("space_not_found", "空间不存在或无法访问")
	}
	return space, err
}

func requireSpaceAdmin(ctx context.Context, tx *sql.Tx, actor Actor, spaceID string, write bool) (spaceSummary, error) {
	space, err := spaceAccess(ctx, tx, actor, spaceID, write)
	if err != nil {
		return spaceSummary{}, err
	}
	if space.Role != "admin" {
		return spaceSummary{}, forbidden("space_admin_required", "需要空间管理员权限")
	}
	return space, nil
}

type permissionGroupScope struct {
	projectID string
	spaceID   string
}

func matchesPermissionGroup(ctx context.Context, tx *sql.Tx, actor Actor, scope permissionGroupScope, ids []string, lock bool) (bool, error) {
	return authzread.MatchesPermissionGroup(ctx, tx, actor.Subject, scope.projectID, scope.spaceID, ids, lock)
}

func actorSubjectForProject(actor Actor) (authz.Subject, error) {
	if actor.Kind() == authz.Member || actor.Kind() == authz.Installation {
		return actor.Subject, nil
	}
	if actor.IsApplication() {
		return authz.Subject{}, invalidApplicationToken()
	}
	return authz.Subject{}, missing("project_not_found", "项目不存在或无法访问")
}

func projectAuthContext(tx *sql.Tx, actor Actor, projectID, permissionID string) (authz.Context, error) {
	subject, err := actorSubjectForProject(actor)
	if err != nil {
		return authz.Context{}, err
	}
	if projectID == "" || strings.TrimSpace(projectID) != projectID {
		return authz.Context{}, missing("project_not_found", "项目不存在或无法访问")
	}
	scope, err := authz.NewProjectContext(tx, subject, actor.TenantID(), projectID, permissionID)
	if errors.Is(err, authz.ErrSubjectNotAllowed) {
		return authz.Context{}, applicationOperationForbidden()
	}
	return scope, err
}

func tenantAuthContext(tx *sql.Tx, actor Actor, permissionID string) (authz.Context, error) {
	subject, err := actorSubjectForProject(actor)
	if err != nil {
		return authz.Context{}, err
	}
	scope, err := authz.NewTenantContext(tx, subject, actor.TenantID(), permissionID)
	if errors.Is(err, authz.ErrSubjectNotAllowed) {
		return authz.Context{}, applicationOperationForbidden()
	}
	return scope, err
}

func (s *Service) writeCatalogSearchTitle(ctx context.Context, tx *sql.Tx, tenantID, projectID, kind, entityID, title string) error {
	if s.collaborators.CatalogSearchTitle == nil {
		return errors.New("views catalog search title writer is not configured")
	}
	return s.collaborators.CatalogSearchTitle.WriteCatalogSearchTitle(ctx, tx, tenantID, projectID, kind, entityID, title)
}

func (s *Service) appendProjectEvent(ctx context.Context, tx *sql.Tx, actor Actor, projectID, eventType, resourceType, resourceID string, revision int64, details any) error {
	if s.collaborators.ProjectEvents == nil {
		return errors.New("views project event writer is not configured")
	}
	return s.collaborators.ProjectEvents.AppendProjectEvent(ctx, tx, actor, projectID, eventType, resourceType, resourceID, revision, details)
}

func (s *Service) appendSpaceEvent(ctx context.Context, tx *sql.Tx, actor Actor, spaceID, eventType, resourceType, resourceID string, revision int64, data, auditDetails map[string]any) error {
	if s.collaborators.SpaceAudit == nil {
		return errors.New("views space audit writer is not configured")
	}
	eventActor := definitioncontract.SpaceEventActor{Kind: "member", MemberID: actor.MemberID()}
	if actor.IsApplication() {
		eventActor = definitioncontract.SpaceEventActor{
			Kind:           "application",
			ApplicationID:  actor.ApplicationID(),
			InstallationID: actor.InstallationID(),
		}
	}
	return s.collaborators.SpaceAudit(ctx, tx, definitioncontract.SpaceEvent{
		TenantID:     actor.TenantID(),
		SpaceID:      spaceID,
		Type:         eventType,
		RequestID:    actor.RequestID,
		Actor:        eventActor,
		Resource:     definitioncontract.SpaceEventResource{Type: resourceType, ID: resourceID, Revision: revision},
		OccurredAt:   s.clock.Now().UTC(),
		Data:         data,
		AuditDetails: auditDetails,
	})
}

func scanRows[T any](rows *sql.Rows, err error, scan func(scanner) (T, error)) ([]T, error) {
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, scan)
}

func readValue[T any](ctx context.Context, s *Service, read func(*sql.Tx) (T, error)) (T, error) {
	var result T
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		var err error
		result, err = read(tx)
		return err
	})
	return result, err
}

func writeValue[T any](ctx context.Context, s *Service, write func(*sql.Tx) (T, error)) (T, error) {
	var result T
	err := s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		var err error
		result, err = write(tx)
		return err
	})
	if err != nil {
		var zero T
		return zero, err
	}
	return result, nil
}
