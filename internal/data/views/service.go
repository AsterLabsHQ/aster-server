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

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/clock"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzread"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	viewstx "github.com/AsterLabsHQ/aster-server/internal/data/tx/views"
)

const (
	MaxPanoramaSources         = viewsmodel.MaxPanoramaSources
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

// View repositories share contracts with the transaction adapters.
type (
	Actor                                 = viewsmodel.Actor
	DetailMetricChartIDEntry              = viewsmodel.DetailMetricChartIDEntry
	Collaborators                         = viewstx.Collaborators
	CatalogSearchTitleWriter              = viewstx.CatalogSearchTitleWriter
	CatalogSearchTitleWriterFunc          = viewstx.CatalogSearchTitleWriterFunc
	ProjectEventWriter                    = viewstx.ProjectEventWriter
	ProjectEventWriterFunc                = viewstx.ProjectEventWriterFunc
	SnapshotScope                         = viewsmodel.SnapshotScope
	SnapshotCalculation                   = viewsmodel.SnapshotCalculation
	SnapshotCalculator                    = viewstx.SnapshotCalculator
	SnapshotCalculatorFunc                = viewstx.SnapshotCalculatorFunc
	ProjectViewUpdatePlan                 = viewsmodel.ProjectViewUpdatePlan
	ProjectViewCollaborators              = viewstx.ProjectViewCollaborators
	PanoramaViewCollaborators             = viewstx.PanoramaViewCollaborators
	MetricsCollaborators                  = viewstx.MetricsCollaborators
	RelatedViewSettingsContext            = viewsmodel.RelatedViewSettingsContext
	RelatedViewSettingsCollaborators      = viewstx.RelatedViewSettingsCollaborators
	RecordPageQuery                       = viewsmodel.RecordPageQuery
	RecordQueryFilter                     = viewsmodel.RecordQueryFilter
	RecordFormulaSort                     = viewsmodel.RecordFormulaSort
	BusinessLineFilter                    = viewsmodel.BusinessLineFilter
	ProjectTreeViewSettings               = viewsmodel.ProjectTreeViewSettings
	ProjectTreeViewLevel                  = viewsmodel.ProjectTreeViewLevel
	ProjectViewScheduleSettings           = viewsmodel.ProjectViewScheduleSettings
	ProjectViewScheduleLevel              = viewsmodel.ProjectViewScheduleLevel
	ProjectViewScheduleNodeFilter         = viewsmodel.ProjectViewScheduleNodeFilter
	ProjectViewSettingsRevision           = viewsmodel.ProjectViewSettingsRevision
	ProjectViewLifecycleRevision          = viewsmodel.ProjectViewLifecycleRevision
	ProjectViewMembershipRevision         = viewsmodel.ProjectViewMembershipRevision
	ViewAccessSettings                    = viewsmodel.ViewAccessSettings
	ViewAccessInput                       = viewsmodel.ViewAccessInput
	ViewAccessGrant                       = viewsmodel.ViewAccessGrant
	ViewAccessGroupGrant                  = viewsmodel.ViewAccessGroupGrant
	ViewInput                             = viewsmodel.ViewInput
	SavedView                             = viewsmodel.SavedView
	ProjectViewEditInput                  = viewsmodel.ProjectViewEditInput
	ProjectViewSettings                   = viewsmodel.ProjectViewSettings
	FixedViewMembershipInput              = viewsmodel.FixedViewMembershipInput
	ViewRecycleBinEntry                   = viewsmodel.ViewRecycleBinEntry
	ViewRecycleBinPage                    = viewsmodel.ViewRecycleBinPage
	ColumnBindings                        = viewsmodel.ColumnBindings
	PanoramaViewSource                    = viewsmodel.PanoramaViewSource
	PanoramaViewColumnMapping             = viewsmodel.PanoramaViewColumnMapping
	PanoramaViewColumn                    = viewsmodel.PanoramaViewColumn
	PanoramaViewOperations                = viewsmodel.PanoramaViewOperations
	PanoramaWorkloadTimelineNodeFilter    = viewsmodel.PanoramaWorkloadTimelineNodeFilter
	PanoramaWorkloadTimelineDefaults      = viewsmodel.PanoramaWorkloadTimelineDefaults
	PanoramaSettingsRevision              = viewsmodel.PanoramaSettingsRevision
	PanoramaViewAccessRevision            = viewsmodel.PanoramaViewAccessRevision
	PanoramaRecycleRevision               = viewsmodel.PanoramaRecycleRevision
	PanoramaViewRecordRef                 = viewsmodel.PanoramaViewRecordRef
	PanoramaViewInput                     = viewsmodel.PanoramaViewInput
	PanoramaView                          = viewsmodel.PanoramaView
	PanoramaViewEditInput                 = viewsmodel.PanoramaViewEditInput
	PanoramaViewAccessInput               = viewsmodel.PanoramaViewAccessInput
	PanoramaViewMembershipInput           = viewsmodel.PanoramaViewMembershipInput
	PanoramaViewRecycleBinEntry           = viewsmodel.PanoramaViewRecycleBinEntry
	PanoramaViewRecycleBinPage            = viewsmodel.PanoramaViewRecycleBinPage
	PanoramaWorkloadViewPin               = viewsmodel.PanoramaWorkloadViewPin
	PanoramaWorkloadNavigationPublication = viewsmodel.PanoramaWorkloadNavigationPublication
	PanoramaMetricDateRange               = viewsmodel.PanoramaMetricDateRange
	PanoramaMetricFormula                 = viewsmodel.PanoramaMetricFormula
	PanoramaMetricFormulaOperand          = viewsmodel.PanoramaMetricFormulaOperand
	PanoramaMetricDimension               = viewsmodel.PanoramaMetricDimension
	PanoramaMetricMeasure                 = viewsmodel.PanoramaMetricMeasure
	PanoramaMetricQueryInput              = viewsmodel.PanoramaMetricQueryInput
	PanoramaMetricBucket                  = viewsmodel.PanoramaMetricBucket
	MetricChartDisplay                    = viewsmodel.MetricChartDisplay
	MetricChartSort                       = viewsmodel.MetricChartSort
	MetricChartPivot                      = viewsmodel.MetricChartPivot
	MetricChartPivotResult                = viewsmodel.MetricChartPivotResult
	MetricChartPivotCell                  = viewsmodel.MetricChartPivotCell
	MetricChartRef                        = viewsmodel.MetricChartRef
	MetricChartSnapshotSummary            = viewsmodel.MetricChartSnapshotSummary
	MetricChartOwner                      = viewsmodel.MetricChartOwner
	MetricChartInput                      = viewsmodel.MetricChartInput
	MetricBoardChartSettings              = viewsmodel.MetricBoardChartSettings
	PanoramaMetricSourcePublication       = viewsmodel.PanoramaMetricSourcePublication
	MetricChart                           = viewsmodel.MetricChart
	MetricChartRecycleBinEntry            = viewsmodel.MetricChartRecycleBinEntry
	MetricChartRecycleBinPage             = viewsmodel.MetricChartRecycleBinPage
	MetricBoardScope                      = viewsmodel.MetricBoardScope
	MetricBoardTypeFilter                 = viewsmodel.MetricBoardTypeFilter
	MetricBoardFilters                    = viewsmodel.MetricBoardFilters
	MetricBoard                           = viewsmodel.MetricBoard
	MetricBoardInput                      = viewsmodel.MetricBoardInput
	MetricBoardRecycleBinEntry            = viewsmodel.MetricBoardRecycleBinEntry
	MetricBoardRecycleBinPage             = viewsmodel.MetricBoardRecycleBinPage
	MetricBoardChartSource                = viewsmodel.MetricBoardChartSource
	MetricBoardChartInput                 = viewsmodel.MetricBoardChartInput
	MetricBoardChart                      = viewsmodel.MetricBoardChart
	MetricChartSnapshotRefreshInput       = viewsmodel.MetricChartSnapshotRefreshInput
	MetricChartSnapshotResult             = viewsmodel.MetricChartSnapshotResult
	MetricChartSnapshot                   = viewsmodel.MetricChartSnapshot
	RecordRelatedViewOperations           = viewsmodel.RecordRelatedViewOperations
	RecordRelatedViewSettings             = viewsmodel.RecordRelatedViewSettings
	RecordRelatedViewSettingsInput        = viewsmodel.RecordRelatedViewSettingsInput
)

var (
	ValidProjectViewSettingsRevision   = viewsmodel.ValidProjectViewSettingsRevision
	ValidProjectViewLifecycleRevision  = viewsmodel.ValidProjectViewLifecycleRevision
	ValidProjectViewMembershipRevision = viewsmodel.ValidProjectViewMembershipRevision
	ValidPanoramaSettingsRevision      = viewsmodel.ValidPanoramaSettingsRevision
	ValidPanoramaViewAccessRevision    = viewsmodel.ValidPanoramaViewAccessRevision
	ValidPanoramaRecycleRevision       = viewsmodel.ValidPanoramaRecycleRevision
	ValidMetricChartID                 = viewsmodel.ValidMetricChartID
	ValidMetricBoardID                 = viewsmodel.ValidMetricBoardID
	ValidMetricChartSnapshotID         = viewsmodel.ValidMetricChartSnapshotID
	ValidWorkItemID                    = viewsmodel.ValidWorkItemID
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

type (
	scanner = platformdb.RowScanner
	Error   = errs.Error
)

var configIdentifier = validate.ConfigIdentifierPattern

func configText(value string, max int) bool { return validate.ConfigText(value, max) }

func invalid(code, message string) error { return errs.Invalid(code, message) }

func missing(code, message string) error { return errs.NotFound(code, message) }

func conflict(code, message string) error { return errs.Conflict(code, message) }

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

func projectAuthContext(tx *sql.Tx, actor Actor, projectID, permissionID string) (authz.Context[sql.Tx], error) {
	subject, err := actorSubjectForProject(actor)
	if err != nil {
		return authz.Context[sql.Tx]{}, err
	}
	if projectID == "" || strings.TrimSpace(projectID) != projectID {
		return authz.Context[sql.Tx]{}, missing("project_not_found", "项目不存在或无法访问")
	}
	scope, err := authz.NewProjectContext(tx, subject, actor.TenantID(), projectID, permissionID)
	if errors.Is(err, authz.ErrSubjectNotAllowed) {
		return authz.Context[sql.Tx]{}, applicationOperationForbidden()
	}
	return scope, err
}

func tenantAuthContext(tx *sql.Tx, actor Actor, permissionID string) (authz.Context[sql.Tx], error) {
	subject, err := actorSubjectForProject(actor)
	if err != nil {
		return authz.Context[sql.Tx]{}, err
	}
	scope, err := authz.NewTenantContext(tx, subject, actor.TenantID(), permissionID)
	if errors.Is(err, authz.ErrSubjectNotAllowed) {
		return authz.Context[sql.Tx]{}, applicationOperationForbidden()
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

func (s *Service) appendSpaceEvent(ctx context.Context, tx *sql.Tx, actor Actor, spaceID, eventType, resourceType, resourceID, resourceName string, revision int64, data, auditDetails map[string]any) error {
	if s.collaborators.SpaceAudit == nil {
		return errors.New("views space audit writer is not configured")
	}
	eventActor := definitionmodel.SpaceEventActor{Kind: "member", MemberID: actor.MemberID()}
	if actor.IsApplication() {
		eventActor = definitionmodel.SpaceEventActor{
			Kind:           "application",
			ApplicationID:  actor.ApplicationID(),
			InstallationID: actor.InstallationID(),
		}
	}
	return s.collaborators.SpaceAudit(ctx, tx, definitionmodel.SpaceEvent{
		TenantID:     actor.TenantID(),
		SpaceID:      spaceID,
		Type:         eventType,
		RequestID:    actor.RequestID,
		Actor:        eventActor,
		Resource:     definitionmodel.SpaceEventResource{Type: resourceType, ID: resourceID, Revision: revision, Name: resourceName},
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
