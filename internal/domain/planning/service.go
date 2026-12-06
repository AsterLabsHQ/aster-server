package planning

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"ones.local/backend/internal/authz"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/errs"
)

const tenantManagePermission = "tenant.manage"

var configIdentifier = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)

// WorkTimeCollaborators supplies transaction-bound authorization, idempotency
// receipt persistence, and outbox emission owned by peer bounded contexts.
// Every callback executes inside the caller's active *sql.Tx so locks, receipts,
// outbox events, and work-time ledger writes commit or roll back atomically.
type WorkTimeCollaborators struct {
	AuthorizeRecordRead       func(ctx context.Context, tx *sql.Tx, subject authz.Subject, projectID, recordID string) error
	AuthorizeSummaryRead      func(ctx context.Context, tx *sql.Tx, subject authz.Subject, projectID, recordID, nodeID string) (recordTypeID string, err error)
	AuthorizeWrite            func(ctx context.Context, tx *sql.Tx, subject authz.Subject, projectID, recordID string) (validateCreateNode func(ctx context.Context, nodeID string) error, err error)
	LookupIdempotency         func(ctx context.Context, tx *sql.Tx, subject authz.Subject, projectID, key string, digest [sha256.Size]byte) (response []byte, found bool, err error)
	SaveIdempotency           func(ctx context.Context, tx *sql.Tx, subject authz.Subject, projectID, key string, digest [sha256.Size]byte, response any) error
	AppendWorkTimeEntryOutbox func(ctx context.Context, tx *sql.Tx, subject authz.Subject, requestID, projectID, recordID, entryID string, revision int64, eventType string) error
}

// Service owns the planning bounded context's regional holiday calendars,
// tenant work calendars, planning teams, and work-time entry ledgers.
type Service struct {
	*HolidayCalendarService
	tx       *platformdb.TxManager
	workTime WorkTimeCollaborators
}

// NewService constructs a planning Service backed by tx and workTime collaborators.
func NewService(tx *platformdb.TxManager, workTime WorkTimeCollaborators) *Service {
	return &Service{
		HolidayCalendarService: NewHolidayCalendarService(tx),
		tx:                     tx,
		workTime:               workTime,
	}
}

func requireMemberIdentity(subject authz.Subject) error {
	if subject.Kind() == authz.Installation || subject.Kind() == authz.Delegated {
		return errs.Forbidden(errs.CodeApplicationOperationDenied, "该操作仅限成员使用")
	}
	if subject.Kind() != authz.Member {
		return errs.Forbidden(errs.CodeTenantMembershipRequired, "需要组织成员权限")
	}
	return nil
}

func tenantAdminRequired() error {
	return errs.Forbidden("tenant_admin_required", "需要租户管理员权限")
}

func requireTenantAdminTx(ctx context.Context, tx *sql.Tx, subject authz.Subject) error {
	if subject.Kind() != authz.Member || subject.MemberID() == "" {
		return tenantAdminRequired()
	}
	var allowed bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM tenant_admins a
		JOIN tenant_members m ON (m.tenant_id, m.id) = (a.tenant_id, a.member_id)
		LEFT JOIN users u ON u.id = m.user_id
		WHERE a.tenant_id = $1 AND a.member_id = $2 AND m.disabled_at IS NULL
		AND (m.user_id IS NULL OR u.status = 'active'))`,
		subject.TenantID(), subject.MemberID()).Scan(&allowed)
	if err == nil && !allowed {
		return tenantAdminRequired()
	}
	return err
}

func requireTenantManagementTx(ctx context.Context, tx *sql.Tx, subject authz.Subject) error {
	if err := requireTenantAdminTx(ctx, tx, subject); err != nil {
		return err
	}
	_, err := authz.NewTenantContext(tx, subject, subject.TenantID(), tenantManagePermission)
	return err
}

func lockTenantDirectoryTx(ctx context.Context, tx *sql.Tx, tenantID string, exclusive bool) error {
	var id string
	var err error
	if exclusive {
		err = tx.QueryRowContext(ctx, `SELECT id FROM tenants WHERE id = $1 FOR NO KEY UPDATE`, tenantID).Scan(&id)
	} else {
		err = tx.QueryRowContext(ctx, `SELECT id FROM tenants WHERE id = $1 FOR SHARE`, tenantID).Scan(&id)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return errs.NotFound("tenant_not_found", "组织不存在或无法访问")
	}
	return err
}

func requireTenantManagementWriteTx(ctx context.Context, tx *sql.Tx, subject authz.Subject) error {
	if err := lockTenantDirectoryTx(ctx, tx, subject.TenantID(), false); err != nil {
		return err
	}
	return requireTenantManagementTx(ctx, tx, subject)
}

func requireSpaceReadTx(ctx context.Context, tx *sql.Tx, subject authz.Subject, spaceID string) error {
	if err := requireMemberIdentity(subject); err != nil {
		return err
	}
	var exists bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM active_spaces s
		JOIN space_effective_members m ON (m.tenant_id, m.space_id) = (s.tenant_id, s.id)
		WHERE (s.tenant_id, s.id, m.member_id) = ($1, $2, $3))`,
		subject.TenantID(), spaceID, subject.MemberID()).Scan(&exists)
	if err != nil {
		return err
	}
	if !exists {
		return errs.NotFound("space_not_found", "空间不存在或无法访问")
	}
	return nil
}

func validScheduleDate(value string) bool {
	if value == "" {
		return true
	}
	date, err := time.Parse(time.DateOnly, value)
	return err == nil && date.Year() > 0 && date.Format(time.DateOnly) == value
}

func configText(value string, maxRunes int) bool {
	return strings.TrimSpace(value) != "" && !strings.ContainsRune(value, 0) && utf8.RuneCountInString(value) <= maxRunes
}

func validDefinitionIDs(ids []string, limit int) bool {
	if len(ids) > limit {
		return false
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if !configIdentifier.MatchString(id) || seen[id] {
			return false
		}
		seen[id] = true
	}
	return true
}

func sortedDifference(all, other []string) []string {
	var difference []string
	for _, id := range all {
		if _, exists := slices.BinarySearch(other, id); !exists {
			difference = append(difference, id)
		}
	}
	return difference
}

func sliceOrEmpty[T any](items []T) []T {
	if items == nil {
		return []T{}
	}
	return items
}
