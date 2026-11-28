package store

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"ones.local/backend/internal/webhook"
)

const (
	eventSubscriptionActive  = "active"
	eventSubscriptionPending = "pending_verification"
	eventSubscriptionRevoked = "revoked"
)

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
	StartEventID    string
	SigningSeed     []byte
	CursorKey       []byte
}

const eventSubscriptionColumns = `tenant_id, id, installation_id, project_id, authorization_id,
	array_to_json(event_types), COALESCE(endpoint_url, ''), signing_seed, cursor_key,
	start_position, COALESCE(start_event_id, ''), state, created_at, activated_at, revoked_at`

func scanEventSubscription(row scanner) (eventSubscriptionRow, error) {
	var subscription eventSubscriptionRow
	var eventTypes []byte
	if err := row.Scan(&subscription.TenantID, &subscription.ID, &subscription.InstallationID, &subscription.ProjectID,
		&subscription.AuthorizationID, &eventTypes, &subscription.EndpointURL, &subscription.SigningSeed, &subscription.CursorKey,
		&subscription.StartPosition, &subscription.StartEventID, &subscription.Status, &subscription.CreatedAt, &subscription.ActivatedAt, &subscription.RevokedAt); err != nil {
		return eventSubscriptionRow{}, err
	}
	err := json.Unmarshal(eventTypes, &subscription.EventTypes)
	return subscription, err
}

func (row eventSubscriptionRow) startAnchor() eventCursorAnchor {
	return eventCursorAnchor{Position: row.StartPosition, EventID: row.StartEventID}
}

func (row eventSubscriptionRow) summary() (EventSubscription, error) {
	result := row.EventSubscription
	if row.Status == eventSubscriptionActive && row.startAnchor().valid() {
		cursor, err := encodeEventCursor(row, row.startAnchor())
		if err != nil {
			return EventSubscription{}, err
		}
		result.StartCursor = cursor
	}
	return result, nil
}

func loadEventSubscription(ctx context.Context, tx *sql.Tx, tenantID, subscriptionID string, lock bool) (eventSubscriptionRow, error) {
	query := `SELECT ` + eventSubscriptionColumns + ` FROM event_subscriptions s WHERE tenant_id = $1 AND id = $2
		AND EXISTS (SELECT 1 FROM active_projects p WHERE (p.tenant_id, p.id) = (s.tenant_id, s.project_id))`
	if lock {
		query += ` FOR UPDATE OF s`
	}
	row, err := scanEventSubscription(tx.QueryRowContext(ctx, query, tenantID, subscriptionID))
	if errors.Is(err, sql.ErrNoRows) {
		return eventSubscriptionRow{}, missing("event_subscription_not_found", "事件订阅不存在或无法访问")
	}
	return row, err
}

func eventSubscriptionGrantRequired() error {
	return conflict("event_subscription_grant_required", "应用安装须批准事件读取权限并取得当前项目授权")
}

func eventSubscriptionRevokedError() error {
	return &Error{Code: "event_subscription_revoked", Message: "事件订阅或项目授权已撤销", Status: 410}
}

func requireActiveEventSubscription(row eventSubscriptionRow) error {
	switch row.Status {
	case eventSubscriptionActive:
		return nil
	case eventSubscriptionPending:
		return conflict("event_subscription_pending", "请先验证 Webhook 端点并激活订阅")
	default:
		return eventSubscriptionRevokedError()
	}
}

func lockEventInstallation(ctx context.Context, tx *sql.Tx, tenantID, installationID string) error {
	var id string
	err := tx.QueryRowContext(ctx, `SELECT id FROM application_installations WHERE tenant_id = $1 AND id = $2 FOR UPDATE`,
		tenantID, installationID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return missing("application_installation_not_found", "应用安装不存在或无法访问")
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

func authorizeEventActor(ctx context.Context, tx *sql.Tx, actor Principal, scope string) error {
	if actor.IsApplication() {
		return appInstallationAccess(ctx, tx, actor, scope, false)
	}
	return requireApplicationTenantAdmin(ctx, tx, actor)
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
		active, err = lockedProjectScopeActive(ctx, tx, tenantID, projectID)
		if err == nil && !active {
			err = sql.ErrNoRows
		}
	}
	if errors.Is(err, sql.ErrNoRows) {
		return missing("project_not_found", "项目不存在或无法访问")
	}
	return err
}

func eventSubscriptionAccess(ctx context.Context, tx *sql.Tx, actor Principal, subscriptionID, scope string, lock bool) (eventSubscriptionRow, error) {
	if err := authorizeEventActor(ctx, tx, actor, scope); err != nil {
		return eventSubscriptionRow{}, err
	}
	row, err := loadEventSubscription(ctx, tx, actor.TenantID, subscriptionID, false)
	if err != nil {
		return eventSubscriptionRow{}, err
	}
	if actor.IsApplication() {
		if actor.InstallationID != row.InstallationID {
			return eventSubscriptionRow{}, missing("event_subscription_not_found", "事件订阅不存在或无法访问")
		}
		if lock {
			if err := lockEventProject(ctx, tx, actor.TenantID, row.ProjectID, ""); err != nil {
				return eventSubscriptionRow{}, err
			}
			if err := appInstallationAccess(ctx, tx, actor, scope, true); err != nil {
				return eventSubscriptionRow{}, err
			}
		}
	} else {
		if _, err := requireConfigAdmin(ctx, tx, actor, row.ProjectID, lock); err != nil {
			return eventSubscriptionRow{}, err
		}
		if lock {
			if err := lockEventInstallation(ctx, tx, row.TenantID, row.InstallationID); err != nil {
				return eventSubscriptionRow{}, err
			}
		}
	}
	if lock {
		row, err = loadEventSubscription(ctx, tx, actor.TenantID, subscriptionID, true)
		if err != nil {
			return eventSubscriptionRow{}, err
		}
	}
	// Tenant and project administrators can inspect revoked subscriptions for delivery diagnostics.
	if actor.IsApplication() || row.Status != eventSubscriptionRevoked {
		if err := activeEventSubscriptionGrant(ctx, tx, row, false); err != nil {
			return eventSubscriptionRow{}, err
		}
	}
	return row, nil
}

func (s *Store) EventSubscriptions(ctx context.Context, actor Principal, projectID string) ([]EventSubscription, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := authorizeEventActor(ctx, tx, actor, ApplicationScopeEventsManage); err != nil {
		return nil, err
	}
	installationID := ""
	if actor.IsApplication() {
		installationID = actor.InstallationID
		if _, err := loadEventGrant(ctx, tx, actor.TenantID, installationID, projectID); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil, missing("project_not_found", "项目不存在或无法访问")
			}
			return nil, err
		}
	} else if _, err := requireConfigAdmin(ctx, tx, actor, projectID, false); err != nil {
		return nil, err
	}
	return eventSubscriptionList(ctx, tx, actor.TenantID, projectID, installationID)
}

func eventSubscriptionList(ctx context.Context, tx *sql.Tx, tenantID, projectID, installationID string) ([]EventSubscription, error) {
	rows, err := queryRows(ctx, tx, scanEventSubscription, `SELECT `+eventSubscriptionColumns+` FROM event_subscriptions
		WHERE tenant_id = $1 AND project_id = $2 AND ($3 = '' OR installation_id = $3) ORDER BY created_at, id`,
		tenantID, projectID, installationID)
	if err != nil {
		return nil, err
	}
	items := make([]EventSubscription, 0, len(rows))
	for _, row := range rows {
		item, err := row.summary()
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, tx.Commit()
}

func (s *Store) CreateEventSubscription(ctx context.Context, actor Principal, input CreateEventSubscriptionInput) (EventSubscription, error) {
	eventTypes, err := normalizeSubscriptionEventTypes(input.EventTypes)
	if err != nil {
		return EventSubscription{}, err
	}
	if !configIdentifier.MatchString(input.InstallationID) || !configIdentifier.MatchString(input.ProjectID) {
		return EventSubscription{}, invalid("invalid_event_subscription", "请选择有效的应用安装和项目")
	}
	input.EndpointURL = strings.TrimSpace(input.EndpointURL)
	if !validEventEndpoint(input.EndpointURL, input.SigningSeed) {
		return EventSubscription{}, invalid("invalid_webhook_endpoint", "Webhook 须使用有效的 HTTPS 地址")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return EventSubscription{}, err
	}
	defer tx.Rollback()
	if err := authorizeEventActor(ctx, tx, actor, ApplicationScopeEventsManage); err != nil {
		return EventSubscription{}, err
	}
	if actor.IsApplication() {
		if actor.InstallationID != input.InstallationID {
			return EventSubscription{}, missing("application_installation_not_found", "应用安装不存在或无法访问")
		}
		if err := lockEventProject(ctx, tx, actor.TenantID, input.ProjectID, actor.InstallationID); err != nil {
			return EventSubscription{}, err
		}
		if err := appInstallationAccess(ctx, tx, actor, ApplicationScopeEventsManage, true); err != nil {
			return EventSubscription{}, err
		}
	} else {
		if _, err := requireConfigAdmin(ctx, tx, actor, input.ProjectID, true); err != nil {
			return EventSubscription{}, err
		}
		if err := lockEventInstallation(ctx, tx, actor.TenantID, input.InstallationID); err != nil {
			return EventSubscription{}, err
		}
	}
	epoch, err := loadEventGrant(ctx, tx, actor.TenantID, input.InstallationID, input.ProjectID)
	if errors.Is(err, sql.ErrNoRows) {
		return EventSubscription{}, eventSubscriptionGrantRequired()
	}
	if err != nil {
		return EventSubscription{}, err
	}
	state := eventSubscriptionPending
	var start eventCursorAnchor
	if input.EndpointURL == "" {
		state = eventSubscriptionActive
		input.SigningSeed = nil
		start, err = latestEventCursorAnchor(ctx, tx, actor.TenantID, input.ProjectID)
		if err != nil {
			return EventSubscription{}, err
		}
	}
	var cursorKey [32]byte
	rand.Read(cursorKey[:])
	row, err := scanEventSubscription(tx.QueryRowContext(ctx, `INSERT INTO event_subscriptions
		(tenant_id, id, installation_id, project_id, authorization_id, event_types, endpoint_url, signing_seed,
		 cursor_key, start_position, start_event_id, state, activated_at)
		VALUES ($1, $2, $3, $4, $5, $6, NULLIF($7, ''), $8, $9, $10, NULLIF($11, ''), $12,
			CASE WHEN $12 = 'active' THEN clock_timestamp() END) RETURNING `+eventSubscriptionColumns,
		actor.TenantID, uuid.NewString(), input.InstallationID, input.ProjectID, epoch, eventTypes, input.EndpointURL,
		input.SigningSeed, cursorKey[:], start.Position, start.EventID, state))
	if err != nil {
		return EventSubscription{}, err
	}
	result, err := row.summary()
	if err != nil {
		return EventSubscription{}, err
	}
	return result, tx.Commit()
}

func validEventEndpoint(raw string, seed []byte) bool {
	if raw == "" {
		return len(seed) == 0
	}
	return len(seed) == 32 && webhook.ValidateEndpoint(raw) == nil
}

func (s *Store) DeleteEventSubscription(ctx context.Context, actor Principal, subscriptionID string) error {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	row, err := eventSubscriptionAccess(ctx, tx, actor, subscriptionID, ApplicationScopeEventsManage, true)
	if err != nil {
		return err
	}
	if row.Status != eventSubscriptionRevoked {
		if _, err := tx.ExecContext(ctx, `UPDATE event_subscriptions SET state = 'revoked', revoked_at = clock_timestamp(), signing_seed = NULL
			WHERE tenant_id = $1 AND id = $2`, row.TenantID, row.ID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func revokeEventSubscriptionsForGrant(ctx context.Context, tx *sql.Tx, tenantID, installationID, projectID string) error {
	_, err := tx.ExecContext(ctx, `UPDATE event_subscriptions SET state = 'revoked', revoked_at = clock_timestamp(), signing_seed = NULL
		WHERE tenant_id = $1 AND installation_id = $2 AND ($3 = '' OR project_id = $3) AND state <> 'revoked'`,
		tenantID, installationID, projectID)
	return err
}

func (s *Store) PrepareWebhookVerification(ctx context.Context, actor Principal, subscriptionID string) (WebhookVerification, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return WebhookVerification{}, err
	}
	defer tx.Rollback()
	row, err := eventSubscriptionAccess(ctx, tx, actor, subscriptionID, ApplicationScopeEventsManage, false)
	if err != nil {
		return WebhookVerification{}, err
	}
	if err := requirePendingWebhook(row); err != nil {
		return WebhookVerification{}, err
	}
	return WebhookVerification{SubscriptionID: row.ID, EndpointURL: row.EndpointURL, SigningSeed: row.SigningSeed,
		tenantID: row.TenantID, authorizationID: row.AuthorizationID}, tx.Commit()
}

func (s *Store) ActivateVerifiedWebhook(ctx context.Context, actor Principal, prepared WebhookVerification) (EventSubscription, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return EventSubscription{}, err
	}
	defer tx.Rollback()
	row, err := eventSubscriptionAccess(ctx, tx, actor, prepared.SubscriptionID, ApplicationScopeEventsManage, true)
	if err != nil {
		return EventSubscription{}, err
	}
	if err := requirePendingWebhook(row); err != nil {
		return EventSubscription{}, err
	}
	if row.TenantID != prepared.tenantID || row.AuthorizationID != prepared.authorizationID ||
		row.EndpointURL != prepared.EndpointURL || !bytes.Equal(row.SigningSeed, prepared.SigningSeed) {
		return EventSubscription{}, conflict("webhook_verification_changed", "订阅或 Webhook 凭据已变更，请重新验证")
	}
	start, err := latestEventCursorAnchor(ctx, tx, row.TenantID, row.ProjectID)
	if err != nil {
		return EventSubscription{}, err
	}
	row, err = scanEventSubscription(tx.QueryRowContext(ctx, `UPDATE event_subscriptions SET state = 'active',
		start_position = $3, start_event_id = NULLIF($4, ''), activated_at = clock_timestamp()
		WHERE tenant_id = $1 AND id = $2 RETURNING `+eventSubscriptionColumns,
		row.TenantID, row.ID, start.Position, start.EventID))
	if err != nil {
		return EventSubscription{}, err
	}
	result, err := row.summary()
	if err != nil {
		return EventSubscription{}, err
	}
	return result, tx.Commit()
}

func requirePendingWebhook(row eventSubscriptionRow) error {
	if row.Status == eventSubscriptionRevoked {
		return eventSubscriptionRevokedError()
	}
	if row.Status != eventSubscriptionPending || row.EndpointURL == "" || len(row.SigningSeed) != 32 {
		return conflict("webhook_verification_not_pending", "此订阅无需验证 Webhook 端点")
	}
	return nil
}
