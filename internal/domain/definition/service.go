// Package definition owns space lifecycle and governance.
package definition

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"strings"
	"unicode/utf8"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/crossspacekit"
	"ones.local/backend/internal/definitionkit/configmodel"
	"ones.local/backend/internal/planningkit"
	"ones.local/backend/internal/platform/clock"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/errs"
	"ones.local/backend/internal/searchkit"
	"ones.local/backend/internal/viewskit"
)

// Actor carries the verified identity and request correlation ID at the service boundary.
type Actor = configmodel.Actor

type Option func(*Service)

type Service struct {
	tx                            *platformdb.TxManager
	clock                         clock.Clock
	searchWriter                  searchkit.Writer
	viewsWriter                   viewskit.Writer
	planningWriter                planningkit.DateRuleBindingsWriter
	crossSpaceHooks               crossspacekit.Hooks
	recordNumberSeriesWriter      RecordNumberSeriesWriter
	templateSampleSeeder          TemplateSampleSeeder
	roleDefaults                  ProjectRoleDefaultCollaborator
	workflowUpgrades              WorkflowUpgradeBatchExecutor
	configRuntime                 ConfigRuntime
	projectBusinessLineAccess     ProjectBusinessLineAccess
	projectEventAppender          ProjectEventAppender
	projectMemberWorkItemCleanup  ProjectMemberWorkItemCleanup
	spacePermissionGroupMutations SpacePermissionGroupMutations
}

func WithSearchWriter(writer searchkit.Writer) Option {
	return func(service *Service) { service.searchWriter = writer }
}

func WithViewsWriter(writer viewskit.Writer) Option {
	return func(service *Service) { service.viewsWriter = writer }
}

func WithPlanningWriter(writer planningkit.DateRuleBindingsWriter) Option {
	return func(service *Service) { service.planningWriter = writer }
}

func WithCrossSpaceHooks(hooks crossspacekit.Hooks) Option {
	return func(service *Service) { service.crossSpaceHooks = hooks }
}

func WithRecordNumberSeriesWriter(writer RecordNumberSeriesWriter) Option {
	return func(service *Service) { service.recordNumberSeriesWriter = writer }
}

func WithTemplateSampleSeeder(seeder TemplateSampleSeeder) Option {
	return func(service *Service) { service.templateSampleSeeder = seeder }
}

func WithProjectRoleDefaultCollaborator(collaborator ProjectRoleDefaultCollaborator) Option {
	return func(service *Service) { service.roleDefaults = collaborator }
}

func WithWorkflowUpgradeBatchExecutor(executor WorkflowUpgradeBatchExecutor) Option {
	return func(service *Service) { service.workflowUpgrades = executor }
}

func WithConfigRuntime(runtime ConfigRuntime) Option {
	return func(service *Service) { service.configRuntime = runtime }
}

func WithProjectEventAppender(appender ProjectEventAppender) Option {
	return func(service *Service) { service.projectEventAppender = appender }
}

func WithProjectMemberWorkItemCleanup(cleanup ProjectMemberWorkItemCleanup) Option {
	return func(service *Service) { service.projectMemberWorkItemCleanup = cleanup }
}

func NewService(tx *platformdb.TxManager, options ...Option) *Service {
	service := &Service{tx: tx, clock: clock.System()}
	for _, option := range options {
		option(service)
	}
	return service
}

type scanner = platformdb.RowScanner
type Error = errs.Error

var (
	configIdentifier           = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)
	errSpaceUserGroupLocksBusy = errors.New("space user groups are locked")
)

func configText(value string, max int) bool {
	return strings.TrimSpace(value) != "" && !strings.ContainsRune(value, 0) && utf8.RuneCountInString(value) <= max
}

func invalid(code, message string) error   { return errs.Invalid(code, message) }
func missing(code, message string) error   { return errs.NotFound(code, message) }
func conflict(code, message string) error  { return errs.Conflict(code, message) }
func forbidden(code, message string) error { return errs.Forbidden(code, message) }

func applicationOperationForbidden() error {
	return forbidden("application_operation_forbidden", "应用身份不能执行此操作")
}

func tenantMembershipRequired() error {
	return forbidden("tenant_membership_required", "需要组织成员权限")
}

const tenantMemberActiveSQL = `EXISTS (SELECT 1 FROM tenant_members m LEFT JOIN users u ON u.id = m.user_id
	WHERE m.tenant_id = $1 AND m.id = $2 AND m.disabled_at IS NULL AND (m.user_id IS NULL OR u.status = 'active'))`

func tenantMemberActive(ctx context.Context, tx *sql.Tx, tenantID, memberID string) (bool, error) {
	var active bool
	err := tx.QueryRowContext(ctx, `SELECT `+tenantMemberActiveSQL,
		tenantID, memberID).Scan(&active)
	return active, err
}

func requireTenantMember(ctx context.Context, tx *sql.Tx, actor Actor) error {
	if actor.Kind() != authz.Member {
		return applicationOperationForbidden()
	}
	active, err := tenantMemberActive(ctx, tx, actor.TenantID(), actor.MemberID())
	if err == nil && !active {
		return tenantMembershipRequired()
	}
	return err
}

// Directory locks precede locks on a space or any of its child projects.
func lockTenantDirectory(ctx context.Context, tx *sql.Tx, tenantID string, exclusive bool) error {
	var id string
	var err error
	if exclusive {
		err = tx.QueryRowContext(ctx, `SELECT id FROM tenants WHERE id = $1 FOR NO KEY UPDATE`, tenantID).Scan(&id)
	} else {
		err = tx.QueryRowContext(ctx, `SELECT id FROM tenants WHERE id = $1 FOR SHARE`, tenantID).Scan(&id)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return missing("tenant_not_found", "组织不存在或无法访问")
	}
	return err
}

func querySpaceRows[T any](rows *sql.Rows, err error, scan func(scanner) (T, error)) ([]T, error) {
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, scan)
}

func sliceOrEmpty[T any](items []T) []T {
	if items == nil {
		return []T{}
	}
	return items
}

func readSpaceValue[T any](ctx context.Context, service *Service, read func(*sql.Tx) (T, error)) (T, error) {
	var value T
	err := service.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		var err error
		value, err = read(tx)
		return err
	})
	return value, err
}

func writeSpaceValue[T any](ctx context.Context, service *Service, write func(*sql.Tx) (T, error)) (T, error) {
	var value T
	err := service.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		var err error
		value, err = write(tx)
		return err
	})
	if err != nil {
		var zero T
		return zero, err
	}
	return value, err
}
