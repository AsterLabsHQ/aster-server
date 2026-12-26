// Package definition owns space lifecycle and governance.
package definition

import (
	"context"
	"database/sql"
	"errors"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/clock"
	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	crossspacetx "github.com/AsterLabsHQ/aster-server/internal/data/tx/crossspace"
	notificationtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/notification"
	planningtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/planning"
	searchtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/search"
	viewstx "github.com/AsterLabsHQ/aster-server/internal/data/tx/views"
)

type Option func(*Service)

type Service struct {
	tx                            *platformdb.TxManager
	clock                         clock.Clock
	searchWriter                  searchtx.Writer
	viewsWriter                   viewstx.Writer
	planningWriter                planningtx.DateRuleBindingsWriter
	appendSpaceAccessNotification func(context.Context, *sql.Tx, notificationmodel.SpaceAccessNotificationWrite) error
	crossSpaceHooks               crossspacetx.Hooks
	recordNumberSeriesWriter      RecordNumberSeriesWriter
	recordPresetCleaner           RecordPresetCleaner
	templateSampleSeeder          TemplateSampleSeeder
	roleDefaults                  ProjectRoleDefaultCollaborator
	workflowUpgrades              WorkflowUpgradeBatchExecutor
	projectBusinessLineAccess     ProjectBusinessLineAccess
	projectEventAppender          ProjectEventAppender
	projectMemberWorkItemCleanup  ProjectMemberWorkItemCleanup
	spacePermissionGroupMutations SpacePermissionGroupMutations
}

func WithSearchWriter(writer searchtx.Writer) Option {
	return func(service *Service) { service.searchWriter = writer }
}

func WithViewsWriter(writer viewstx.Writer) Option {
	return func(service *Service) { service.viewsWriter = writer }
}

func WithPlanningWriter(writer planningtx.DateRuleBindingsWriter) Option {
	return func(service *Service) { service.planningWriter = writer }
}

func WithNotificationWriter(writer notificationtx.Writer) Option {
	return func(service *Service) { service.appendSpaceAccessNotification = writer.AppendSpaceAccess }
}

func WithCrossSpaceHooks(hooks crossspacetx.Hooks) Option {
	return func(service *Service) { service.crossSpaceHooks = hooks }
}

func WithRecordNumberSeriesWriter(writer RecordNumberSeriesWriter) Option {
	return func(service *Service) { service.recordNumberSeriesWriter = writer }
}

func WithRecordPresetCleaner(clean RecordPresetCleaner) Option {
	return func(service *Service) { service.recordPresetCleaner = clean }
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

type (
	scanner = platformdb.RowScanner
	Error   = errs.Error
)

var (
	configIdentifier           = validate.ConfigIdentifierPattern
	errSpaceUserGroupLocksBusy = errors.New("space user groups are locked")
)

func configText(value string, max int) bool { return validate.ConfigText(value, max) }

func invalid(code, message string) error { return errs.Invalid(code, message) }

func missing(code, message string) error { return errs.NotFound(code, message) }

func conflict(code, message string) error { return errs.Conflict(code, message) }

func forbidden(code, message string) error { return errs.Forbidden(code, message) }

func applicationOperationForbidden() error {
	return forbidden("application_operation_forbidden", "应用身份不能执行此操作")
}

func tenantMembershipRequired() error {
	return forbidden("tenant_membership_required", "需要组织成员权限")
}

const tenantMemberActiveSQL = authzsql.TenantMemberActiveSQL

func tenantMemberActive(ctx context.Context, tx *sql.Tx, tenantID, memberID string) (bool, error) {
	var active bool
	err := tx.QueryRowContext(ctx, `SELECT `+tenantMemberActiveSQL,
		tenantID, memberID).Scan(&active)
	return active, err
}

func requireTenantMember(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor) error {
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
