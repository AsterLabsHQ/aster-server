package openplatform

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/authzread"
	"ones.local/backend/internal/eventkit"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/errs"
	platformid "ones.local/backend/internal/platform/id"
	"ones.local/backend/internal/webhook"
)

const (
	eventSubscriptionActive  = "active"
	eventSubscriptionPending = "pending_verification"
	eventSubscriptionRevoked = "revoked"
)

// EventActor carries the authenticated subject and, for an installation, the
// bearer proof checked again against live state inside the command transaction.
type EventActor struct {
	Subject authz.Subject
	Bearer  authz.InstallationBearer
}

type EventType = eventkit.EventType
type SubscriptionEvent = eventkit.SubscriptionEvent

func EventCatalog() []EventType { return eventkit.EventCatalog() }

type EventSubscription struct {
	ID             string     `json:"id"`
	InstallationID string     `json:"installationId"`
	ProjectID      string     `json:"projectId"`
	EventTypes     []string   `json:"eventTypes"`
	EndpointURL    string     `json:"endpointUrl,omitempty"`
	Status         string     `json:"status"`
	CreatedAt      time.Time  `json:"createdAt"`
	ActivatedAt    *time.Time `json:"activatedAt,omitempty"`
	RevokedAt      *time.Time `json:"revokedAt,omitempty"`
	StartCursor    string     `json:"startCursor,omitempty"`
}

type CreateEventSubscriptionInput struct {
	InstallationID string   `json:"installationId"`
	ProjectID      string   `json:"projectId"`
	EventTypes     []string `json:"eventTypes"`
	EndpointURL    string   `json:"endpointUrl,omitempty"`
	SigningSeed    []byte   `json:"-"`
}

type WebhookVerification struct {
	SubscriptionID  string `json:"-"`
	EndpointURL     string `json:"-"`
	SigningSeed     []byte `json:"-"`
	tenantID        string
	authorizationID int64
}

type eventSubscriptionRow struct {
	EventSubscription
	TenantID        string
	AuthorizationID int64
	StartPosition   int64
	StartSequence   int64
	SigningSeed     []byte
	CursorKey       []byte
}

const eventSubscriptionColumns = `tenant_id, id, installation_id, project_id, authorization_id,
	array_to_json(event_types), COALESCE(endpoint_url, ''), signing_seed, cursor_key,
	start_position, start_sequence, state, created_at, activated_at, revoked_at`

func scanEventSubscription(row platformdb.RowScanner) (eventSubscriptionRow, error) {
	var subscription eventSubscriptionRow
	var eventTypes []byte
	if err := row.Scan(&subscription.TenantID, &subscription.ID, &subscription.InstallationID, &subscription.ProjectID,
		&subscription.AuthorizationID, &eventTypes, &subscription.EndpointURL, &subscription.SigningSeed, &subscription.CursorKey,
		&subscription.StartPosition, &subscription.StartSequence, &subscription.Status, &subscription.CreatedAt, &subscription.ActivatedAt, &subscription.RevokedAt); err != nil {
		return eventSubscriptionRow{}, err
	}
	err := json.Unmarshal(eventTypes, &subscription.EventTypes)
	return subscription, err
}

func (row eventSubscriptionRow) summary() (EventSubscription, error) {
	result := row.EventSubscription
	if row.Status == eventSubscriptionActive {
		cursor, err := encodeEventCursor(row, row.startFeedCursor(), eventFeedAudience{})
		if err != nil {
			return EventSubscription{}, err
		}
		result.StartCursor = cursor
	}
	return result, nil
}

func loadEventSubscription(ctx context.Context, tx *sql.Tx, tenantID, subscriptionID string, lock bool) (eventSubscriptionRow, error) {
	const query = `SELECT ` + eventSubscriptionColumns + ` FROM event_subscriptions s WHERE tenant_id = $1 AND id = $2
		AND EXISTS (SELECT 1 FROM active_projects p WHERE (p.tenant_id, p.id) = (s.tenant_id, s.project_id))`
	var source *sql.Row
	if lock {
		source = tx.QueryRowContext(ctx, query+` FOR UPDATE OF s`, tenantID, subscriptionID)
	} else {
		source = tx.QueryRowContext(ctx, query, tenantID, subscriptionID)
	}
	row, err := scanEventSubscription(source)
	if errors.Is(err, sql.ErrNoRows) {
		return eventSubscriptionRow{}, errs.Concealed("event_subscription_not_found", "事件订阅不存在或无法访问")
	}
	return row, err
}

func eventSubscriptionGrantRequired() error {
	return errs.Conflict("event_subscription_grant_required", "应用安装须批准事件读取权限并取得当前项目授权")
}

func eventSubscriptionRevokedError() error {
	return errs.New(410, "event_subscription_revoked", "事件订阅或项目授权已撤销")
}

func requireActiveEventSubscription(row eventSubscriptionRow) error {
	switch row.Status {
	case eventSubscriptionActive:
		return nil
	case eventSubscriptionPending:
		return errs.Conflict("event_subscription_pending", "请先验证 Webhook 端点并激活订阅")
	default:
		return eventSubscriptionRevokedError()
	}
}

func lockEventInstallation(ctx context.Context, tx *sql.Tx, tenantID, installationID string) error {
	var id string
	err := tx.QueryRowContext(ctx, `SELECT id FROM application_installations WHERE tenant_id = $1 AND id = $2 FOR UPDATE`,
		tenantID, installationID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return errs.Concealed("application_installation_not_found", "应用安装不存在或无法访问")
	}
	return err
}

func loadEventGrant(ctx context.Context, tx *sql.Tx, tenantID, installationID, projectID string) (int64, error) {
	var epoch int64
	err := tx.QueryRowContext(ctx, `SELECT g.authorization_id FROM application_project_grants g
		JOIN application_installations i ON (i.tenant_id, i.id) = (g.tenant_id, g.installation_id)
		JOIN active_projects p ON (p.tenant_id, p.id) = (g.tenant_id, g.project_id)
		WHERE g.tenant_id = $1 AND g.installation_id = $2 AND g.project_id = $3 AND i.revoked_at IS NULL
		AND $4 = ANY(i.authorized_scopes)`, tenantID, installationID, projectID, ApplicationScopeEventsRead).Scan(&epoch)
	return epoch, err
}

// Mutating callers acquire the project lock first.
func activeEventSubscriptionGrant(ctx context.Context, tx *sql.Tx, row eventSubscriptionRow, lock bool) error {
	if lock {
		if err := lockEventInstallation(ctx, tx, row.TenantID, row.InstallationID); err != nil {
			return err
		}
	}
	epoch, err := loadEventGrant(ctx, tx, row.TenantID, row.InstallationID, row.ProjectID)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && epoch != row.AuthorizationID) {
		return eventSubscriptionRevokedError()
	}
	return err
}

const (
	eventSubscriptionManagePermission = "event_subscription.manage"
	eventFeedReadPermission           = "event_feed.read"
	webhookDeliveryReplayPermission   = "webhook_delivery.replay"
)

// Check the credential before looking up a subscription. Project membership
// and the installation's captured grant are checked separately after binding.
func authorizeEventActor(ctx context.Context, tx *sql.Tx, actor EventActor, permissionID string) (authz.Subject, error) {
	subject := actor.Subject
	switch subject.Kind() {
	case authz.Member:
		if actor.Bearer.Subject().Kind() != 0 {
			return authz.Subject{}, invalidApplicationToken()
		}
		if err := requireTenantAdmin(ctx, tx, subject); err != nil {
			return authz.Subject{}, err
		}
	case authz.Installation:
		if actor.Bearer.Subject() != subject {
			return authz.Subject{}, invalidApplicationToken()
		}
	default:
		return authz.Subject{}, invalidApplicationToken()
	}
	permission, ok := authz.PermissionByID(permissionID)
	if !ok {
		return authz.Subject{}, authz.ErrInvalidContext
	}
	if permission.Subjects&subject.Kind() == 0 {
		return authz.Subject{}, errs.Forbidden("application_operation_forbidden", "应用身份不能执行此操作")
	}
	if subject.Kind() == authz.Installation {
		if permission.InstallationScope == "" {
			return authz.Subject{}, authz.ErrInvalidContext
		}
		if err := requireEventInstallationScope(ctx, tx, actor, permission.InstallationScope, false); err != nil {
			return authz.Subject{}, err
		}
	}
	return subject, nil
}

// Mutating commands take the project row before locking the installation,
// then recheck the same bearer digest and its live scope.
func requireEventInstallationScope(ctx context.Context, tx *sql.Tx, actor EventActor, requiredScope string, lock bool) error {
	subject := actor.Subject
	if subject.Kind() != authz.Installation || actor.Bearer.Subject() != subject {
		return invalidApplicationToken()
	}
	if lock {
		var locked int
		err := tx.QueryRowContext(ctx, `SELECT 1 FROM application_installations
            WHERE tenant_id=$1 AND id=$2 AND application_id=$3 AND revoked_at IS NULL FOR UPDATE`,
			subject.TenantID(), subject.InstallationID(), subject.ApplicationID()).Scan(&locked)
		if errors.Is(err, sql.ErrNoRows) {
			return invalidApplicationToken()
		}
		if err != nil {
			return err
		}
	}
	identity, err := liveApplicationIdentity(ctx, tx, actor.Bearer)
	if err != nil {
		return err
	}
	if !slices.Contains(identity.Scopes, requiredScope) {
		return errs.Forbidden(errs.CodeInsufficientScope, "应用访问令牌未获得此权限")
	}
	return nil
}

func requireEventProjectAdmin(ctx context.Context, tx *sql.Tx, subject authz.Subject, projectID string, lock bool) error {
	_, err := authzread.RequireConfigAdmin(ctx, tx, subject, projectID, lock)
	return err
}

func lockEventProject(ctx context.Context, tx *sql.Tx, tenantID, projectID, installationID string) error {
	var id string
	err := tx.QueryRowContext(ctx, `SELECT p.id FROM projects p WHERE p.tenant_id = $1 AND p.id = $2 AND p.deleted_at IS NULL
		AND project_scope_is_active(p.tenant_id, p.id)
		AND ($3 = '' OR EXISTS (SELECT 1 FROM application_project_grants g
			WHERE (g.tenant_id, g.project_id, g.installation_id) = (p.tenant_id, p.id, $3))) FOR UPDATE OF p`,
		tenantID, projectID, installationID).Scan(&id)
	if err == nil {
		var active bool
		err = tx.QueryRowContext(ctx, `SELECT project_scope_is_active($1,$2)`, tenantID, projectID).Scan(&active)
		if err == nil && !active {
			err = sql.ErrNoRows
		}
	}
	if errors.Is(err, sql.ErrNoRows) {
		return errs.Concealed("project_not_found", "项目不存在或无法访问")
	}
	return err
}

func eventSubscriptionAccess(ctx context.Context, tx *sql.Tx, actor EventActor, subscriptionID, permissionID string, lock bool) (eventSubscriptionRow, error) {
	subject, err := authorizeEventActor(ctx, tx, actor, permissionID)
	if err != nil {
		return eventSubscriptionRow{}, err
	}
	row, err := loadEventSubscription(ctx, tx, subject.TenantID(), subscriptionID, false)
	if err != nil {
		return eventSubscriptionRow{}, err
	}
	scope, err := authz.NewProjectContext(tx, subject, row.TenantID, row.ProjectID, permissionID)
	if err != nil {
		return eventSubscriptionRow{}, err
	}
	isInstallation := scope.Subject().Kind() == authz.Installation
	if isInstallation {
		if scope.Subject().InstallationID() != row.InstallationID {
			return eventSubscriptionRow{}, errs.Concealed("event_subscription_not_found", "事件订阅不存在或无法访问")
		}
		if lock {
			if err := lockEventProject(ctx, tx, scope.Subject().TenantID(), scope.ProjectID(), ""); err != nil {
				return eventSubscriptionRow{}, err
			}
			if err := requireEventInstallationScope(ctx, tx, actor, scope.Permission().InstallationScope, true); err != nil {
				return eventSubscriptionRow{}, err
			}
		}
	} else {
		if err := requireEventProjectAdmin(ctx, tx, scope.Subject(), scope.ProjectID(), lock); err != nil {
			return eventSubscriptionRow{}, err
		}
		if lock {
			if err := lockEventInstallation(ctx, tx, row.TenantID, row.InstallationID); err != nil {
				return eventSubscriptionRow{}, err
			}
		}
	}
	if lock {
		row, err = loadEventSubscription(ctx, tx, scope.Subject().TenantID(), subscriptionID, true)
		if err != nil {
			return eventSubscriptionRow{}, err
		}
	}
	// Tenant and project administrators can inspect revoked subscriptions for delivery diagnostics.
	if isInstallation || row.Status != eventSubscriptionRevoked {
		if err := activeEventSubscriptionGrant(ctx, tx, row, false); err != nil {
			return eventSubscriptionRow{}, err
		}
	}
	return row, nil
}

func (s *Service) EventSubscriptions(ctx context.Context, actor EventActor, projectID string) ([]EventSubscription, error) {
	var subscriptions []EventSubscription
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		subject, err := authorizeEventActor(ctx, tx, actor, eventSubscriptionManagePermission)
		if err != nil {
			return err
		}
		if projectID == "" || strings.TrimSpace(projectID) != projectID {
			return errs.Concealed("project_not_found", "项目不存在或无法访问")
		}
		scope, err := authz.NewProjectContext(tx, subject, subject.TenantID(), projectID, eventSubscriptionManagePermission)
		if err != nil {
			return err
		}
		installationID := ""
		if scope.Subject().Kind() == authz.Installation {
			installationID = scope.Subject().InstallationID()
			if _, err := loadEventGrant(ctx, tx, scope.Subject().TenantID(), installationID, scope.ProjectID()); err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					return errs.Concealed("project_not_found", "项目不存在或无法访问")
				}
				return err
			}
		} else if err := requireEventProjectAdmin(ctx, tx, scope.Subject(), scope.ProjectID(), false); err != nil {
			return err
		}
		subscriptions, err = eventSubscriptionList(ctx, tx, scope.Subject().TenantID(), scope.ProjectID(), installationID)
		return err
	})
	if err != nil {
		return nil, err
	}
	return subscriptions, nil
}

func eventSubscriptionList(ctx context.Context, tx *sql.Tx, tenantID, projectID, installationID string) ([]EventSubscription, error) {
	rows, err := tx.QueryContext(ctx, `SELECT `+eventSubscriptionColumns+` FROM event_subscriptions
		WHERE tenant_id = $1 AND project_id = $2 AND ($3 = '' OR installation_id = $3) ORDER BY created_at, id`,
		tenantID, projectID, installationID)
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, func(row platformdb.RowScanner) (EventSubscription, error) {
		value, err := scanEventSubscription(row)
		if err != nil {
			return EventSubscription{}, err
		}
		return value.summary()
	})
}

func (s *Service) CreateEventSubscription(ctx context.Context, actor EventActor, input CreateEventSubscriptionInput) (EventSubscription, error) {
	eventTypes, err := eventkit.NormalizeSubscriptionEventTypes(input.EventTypes)
	if err != nil {
		return EventSubscription{}, err
	}
	if !configIdentifier.MatchString(input.InstallationID) || !configIdentifier.MatchString(input.ProjectID) {
		return EventSubscription{}, errs.Invalid("invalid_event_subscription", "请选择有效的应用安装和项目")
	}
	input.EndpointURL = strings.TrimSpace(input.EndpointURL)
	if !validEventEndpoint(input.EndpointURL, input.SigningSeed) {
		return EventSubscription{}, errs.Invalid("invalid_webhook_endpoint", "Webhook 须使用有效的 HTTPS 地址")
	}
	var subscription EventSubscription
	err = s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		subject, err := authorizeEventActor(ctx, tx, actor, eventSubscriptionManagePermission)
		if err != nil {
			return err
		}
		scope, err := authz.NewProjectContext(tx, subject, subject.TenantID(), input.ProjectID, eventSubscriptionManagePermission)
		if err != nil {
			return err
		}
		if scope.Subject().Kind() == authz.Installation {
			if scope.Subject().InstallationID() != input.InstallationID {
				return errs.Concealed("application_installation_not_found", "应用安装不存在或无法访问")
			}
			if err := lockEventProject(ctx, tx, scope.Subject().TenantID(), scope.ProjectID(), scope.Subject().InstallationID()); err != nil {
				return err
			}
			if err := requireEventInstallationScope(ctx, tx, actor, scope.Permission().InstallationScope, true); err != nil {
				return err
			}
		} else {
			if err := requireEventProjectAdmin(ctx, tx, scope.Subject(), scope.ProjectID(), true); err != nil {
				return err
			}
			if err := lockEventInstallation(ctx, tx, scope.Subject().TenantID(), input.InstallationID); err != nil {
				return err
			}
		}
		epoch, err := loadEventGrant(ctx, tx, scope.Subject().TenantID(), input.InstallationID, scope.ProjectID())
		if errors.Is(err, sql.ErrNoRows) {
			return eventSubscriptionGrantRequired()
		}
		if err != nil {
			return err
		}
		state := eventSubscriptionPending
		var position, sequence int64
		if input.EndpointURL == "" {
			state = eventSubscriptionActive
			input.SigningSeed = nil
			position, sequence, err = lockSubscriptionStart(ctx, tx, scope.Subject().TenantID(), scope.ProjectID())
			if err != nil {
				return err
			}
		} else if err := requireWebhookSubscriptionCapacity(ctx, tx, scope.Subject().TenantID(), scope.ProjectID(), input.InstallationID); err != nil {
			return err
		}
		id, err := platformid.NewString()
		if err != nil {
			return err
		}
		var cursorKey [32]byte
		rand.Read(cursorKey[:])
		row, err := scanEventSubscription(tx.QueryRowContext(ctx, `INSERT INTO event_subscriptions
		(tenant_id, id, installation_id, project_id, authorization_id, event_types, endpoint_url, signing_seed,
		 cursor_key, start_position, start_sequence, state, activated_at)
		VALUES ($1, $2, $3, $4, $5, $6, NULLIF($7, ''), $8, $9, $10, $11, $12,
			CASE WHEN $12 = 'active' THEN clock_timestamp() END) RETURNING `+eventSubscriptionColumns,
			scope.Subject().TenantID(), id, input.InstallationID, scope.ProjectID(), epoch, eventTypes, input.EndpointURL,
			input.SigningSeed, cursorKey[:], position, sequence, state))
		if err != nil {
			return err
		}
		result, err := row.summary()
		if err != nil {
			return err
		}
		subscription = result
		return nil
	})
	if err != nil {
		return EventSubscription{}, err
	}
	return subscription, nil
}

const (
	maxWebhookSubscriptionsPerInstallation = 32
	maxWebhookSubscriptionsPerProject      = 64
)

// The caller holds both the project and installation locks. Pending verification
// reserves capacity so concurrent activation cannot exceed either limit.
func requireWebhookSubscriptionCapacity(ctx context.Context, tx *sql.Tx, tenantID, projectID, installationID string) error {
	var byProject, byInstallation int
	err := tx.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE s.project_id=$2),
		count(*) FILTER (WHERE s.installation_id=$3)
		FROM event_subscriptions s WHERE s.tenant_id=$1 AND (s.project_id=$2 OR s.installation_id=$3)
		AND s.state IN ('pending_verification','active') AND s.endpoint_url IS NOT NULL AND s.signing_seed IS NOT NULL
		AND `+webhookSubscriptionGrantActiveSQL, tenantID, projectID, installationID).Scan(&byProject, &byInstallation)
	if err != nil {
		return err
	}
	if byInstallation >= maxWebhookSubscriptionsPerInstallation {
		return errs.Conflict("webhook_installation_subscription_limit", "当前应用安装的 Webhook 订阅已达上限")
	}
	if byProject >= maxWebhookSubscriptionsPerProject {
		return errs.Conflict("webhook_project_subscription_limit", "当前项目的 Webhook 订阅已达上限")
	}
	return nil
}

func validEventEndpoint(raw string, seed []byte) bool {
	if raw == "" {
		return len(seed) == 0
	}
	return len(seed) == 32 && webhook.ValidateEndpoint(raw) == nil
}

func (s *Service) DeleteEventSubscription(ctx context.Context, actor EventActor, subscriptionID string) error {
	return s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		row, err := eventSubscriptionAccess(ctx, tx, actor, subscriptionID, eventSubscriptionManagePermission, true)
		if err != nil {
			return err
		}
		if row.Status != eventSubscriptionRevoked {
			if _, err := tx.ExecContext(ctx, `UPDATE event_subscriptions SET state = 'revoked', revoked_at = clock_timestamp(), signing_seed = NULL
			WHERE tenant_id = $1 AND id = $2`, row.TenantID, row.ID); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Service) PrepareWebhookVerification(ctx context.Context, actor EventActor, subscriptionID string) (WebhookVerification, error) {
	var prepared WebhookVerification
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		row, err := eventSubscriptionAccess(ctx, tx, actor, subscriptionID, eventSubscriptionManagePermission, false)
		if err != nil {
			return err
		}
		if err := requirePendingWebhook(row); err != nil {
			return err
		}
		prepared = WebhookVerification{SubscriptionID: row.ID, EndpointURL: row.EndpointURL, SigningSeed: row.SigningSeed,
			tenantID: row.TenantID, authorizationID: row.AuthorizationID}
		return nil
	})
	if err != nil {
		return WebhookVerification{}, err
	}
	return prepared, nil
}

func (s *Service) ActivateVerifiedWebhook(ctx context.Context, actor EventActor, prepared WebhookVerification) (EventSubscription, error) {
	var subscription EventSubscription
	err := s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		row, err := eventSubscriptionAccess(ctx, tx, actor, prepared.SubscriptionID, eventSubscriptionManagePermission, true)
		if err != nil {
			return err
		}
		if err := requirePendingWebhook(row); err != nil {
			return err
		}
		if row.TenantID != prepared.tenantID || row.AuthorizationID != prepared.authorizationID ||
			row.EndpointURL != prepared.EndpointURL || !bytes.Equal(row.SigningSeed, prepared.SigningSeed) {
			return errs.Conflict("webhook_verification_changed", "订阅或 Webhook 凭据已变更，请重新验证")
		}
		position, sequence, err := lockSubscriptionStart(ctx, tx, row.TenantID, row.ProjectID)
		if err != nil {
			return err
		}
		row, err = scanEventSubscription(tx.QueryRowContext(ctx, `UPDATE event_subscriptions SET state = 'active',
		start_position = $3, start_sequence = $4, activated_at = clock_timestamp()
		WHERE tenant_id = $1 AND id = $2 RETURNING `+eventSubscriptionColumns,
			row.TenantID, row.ID, position, sequence))
		if err != nil {
			return err
		}
		result, err := row.summary()
		if err != nil {
			return err
		}
		subscription = result
		return nil
	})
	if err != nil {
		return EventSubscription{}, err
	}
	return subscription, nil
}

func requirePendingWebhook(row eventSubscriptionRow) error {
	if row.Status == eventSubscriptionRevoked {
		return eventSubscriptionRevokedError()
	}
	if row.Status != eventSubscriptionPending || row.EndpointURL == "" || len(row.SigningSeed) != 32 {
		return errs.Conflict("webhook_verification_not_pending", "此订阅无需验证 Webhook 端点")
	}
	return nil
}
