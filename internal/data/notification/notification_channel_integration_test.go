package notification

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	notificationbiz "github.com/AsterLabsHQ/aster-server/internal/biz/notification"
	webhookbiz "github.com/AsterLabsHQ/aster-server/internal/biz/webhook"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

func TestNotificationChannelDomainOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openNotificationTestDB(t)
	const tenant, space, project = "notification-tenant", "space", "project"
	execNotification(t, db, `INSERT INTO tenants (id,slug,name) VALUES ($1,$1,$1)`, tenant)
	admin := seedNotificationMember(t, db, tenant, "owner")
	viewer := seedNotificationMember(t, db, tenant, "viewer")
	execNotification(t, db, `INSERT INTO spaces (tenant_id,id,name) VALUES ($1,$2,$2)`, tenant, space)
	execNotification(t, db, `INSERT INTO projects (tenant_id,id,name,space_id) VALUES ($1,$2,$2,$3)`, tenant, project, space)
	execNotification(t, db, `INSERT INTO space_members (tenant_id,space_id,member_id,role)
		VALUES ($1,$2,$3,'admin'),($1,$2,$4,'member')`, tenant, space, admin.MemberID(), viewer.MemberID())

	authorizeSpace := func(ctx context.Context, tx *sql.Tx, subject authz.Subject, spaceID string, _ bool) (authz.Context[sql.Tx], error) {
		var role string
		err := tx.QueryRowContext(ctx, `SELECT role FROM space_members
			WHERE (tenant_id,space_id,member_id)=($1,$2,$3)`, subject.TenantID(), spaceID, subject.MemberID()).Scan(&role)
		if err != nil {
			return authz.Context[sql.Tx]{}, err
		}
		if role != "admin" {
			return authz.Context[sql.Tx]{}, errs.Forbidden("space_admin_required", "Space administrator required")
		}
		return authz.NewSpaceContext(tx, subject, subject.TenantID(), spaceID, "notification_channel.manage")
	}
	config, err := NewChannelConfig(bytes.Repeat([]byte{4}, 32), "https://workspace.example/{projectId}/{workItemId}")
	mustNotification(t, err)
	auditFailure := errors.New("audit write failed")
	rejectAudit := false
	service := NewService(platformdb.NewTxManager(db), config.WithEndpointValidator(func(context.Context, string) error { return nil }), ChannelCollaborators{
		AuthorizeSpace: authorizeSpace,
		AppendAudit: func(context.Context, *sql.Tx, authz.Subject, string, notificationbiz.NotificationChannel, string, bool) error {
			if rejectAudit {
				return auditFailure
			}
			return nil
		},
		LoadMetricDigest: func(_ context.Context, _ *sql.Tx, request MetricDigestRequest) (func(string) (notificationbiz.NotificationContent, error), error) {
			if request.ProjectID != project || !request.ScheduledFor.Valid {
				t.Fatalf("incorrect metric notification context: %+v", request)
			}
			return func(string) (notificationbiz.NotificationContent, error) {
				return notificationbiz.NotificationContent{Title: request.Title}, nil
			}, nil
		},
	})

	const endpoint, secret = "https://feishu.example/hooks/credential-path", "fixture signing value"
	input := notificationbiz.CreateNotificationChannelInput{Name: "updates", Kind: "feishu_bot", EndpointURL: endpoint, SigningSecret: secret}
	_, err = service.CreateSpaceNotificationChannel(ctx, viewer, "not-admin", space, input)
	if domainErr, ok := errs.As(err); !ok || domainErr.Code != "space_admin_required" {
		t.Fatalf("unauthorized create returned: %v", err)
	}
	rejectAudit = true
	_, err = service.CreateSpaceNotificationChannel(ctx, admin, "failed-audit", space, input)
	if !errors.Is(err, auditFailure) {
		t.Fatalf("create did not return audit failure: %v", err)
	}
	listed, err := service.ListSpaceNotificationChannels(ctx, admin, space)
	mustNotification(t, err)
	if len(listed) != 0 {
		t.Fatalf("channel committed despite audit failure: %+v", listed)
	}

	rejectAudit = false
	created, err := service.CreateSpaceNotificationChannel(ctx, admin, "create-channel", space, input)
	mustNotification(t, err)
	channel := created.Channel
	if !channel.Enabled || channel.Revision != 1 || !channel.SigningConfigured ||
		channel.EndpointHost != "feishu.example" || created.WebhookSecret != "" {
		t.Fatalf("invalid Feishu channel projection: %+v", created)
	}
	listed, err = service.ListSpaceNotificationChannels(ctx, admin, space)
	mustNotification(t, err)
	if len(listed) != 1 || listed[0].ID != channel.ID {
		t.Fatalf("channel query did not return the new channel: %+v", listed)
	}
	public, err := json.Marshal(listed)
	mustNotification(t, err)
	if strings.Contains(string(public), "credential-path") || strings.Contains(string(public), secret) {
		t.Fatalf("public projection exposed channel credentials: %s", public)
	}

	seedNotificationChannelRun(t, db, tenant, project, admin.MemberID())
	delivery := ChannelDelivery{
		TenantID: tenant, ProjectID: project, RunID: "run", SpaceID: space,
		ChannelID: channel.ID, ChannelKind: channel.Kind, Generation: 1,
	}
	tx, err := db.BeginTx(ctx, nil)
	mustNotification(t, err)
	defer tx.Rollback()
	mustNotification(t, EnqueueChannelDeliveryTx(ctx, tx, delivery))
	mustNotification(t, EnqueueChannelDeliveryTx(ctx, tx, delivery))
	mustNotification(t, tx.Commit())
	var count int
	mustNotification(t, db.QueryRowContext(ctx, `SELECT count(*) FROM notification_channel_deliveries
		WHERE (tenant_id,project_id,run_id)=($1,$2,'run')`, tenant, project).Scan(&count))
	if count != 1 {
		t.Fatalf("repeated enqueue created %d deliveries, want 1", count)
	}

	statusAndAttempts := func(wantStatus string, wantAttempts int) {
		t.Helper()
		var status string
		var attempts int
		mustNotification(t, db.QueryRowContext(ctx, `SELECT status,attempt_count FROM notification_channel_deliveries
			WHERE (tenant_id,project_id,run_id)=($1,$2,'run')`, tenant, project).Scan(&status, &attempts))
		if status != wantStatus || attempts != wantAttempts {
			t.Fatalf("delivery = %q after %d attempts, want %q after %d", status, attempts, wantStatus, wantAttempts)
		}
	}
	sends := 0
	var deliveryID string
	sender := channelIntegrationSender(func(_ context.Context, kind, target string, signingSecret []byte, id string, content notificationbiz.NotificationContent) webhookbiz.DeliveryResult {
		sends++
		if kind != "feishu_bot" || target != endpoint || string(signingSecret) != secret || content.Title != "Scheduled updates" {
			t.Fatal("worker passed incorrect credentials or content to the sender")
		}
		if sends == 1 {
			deliveryID = id
			return webhookbiz.DeliveryResult{StatusCode: http.StatusTooManyRequests}
		}
		if id != deliveryID {
			t.Fatal("retry changed the delivery ID")
		}
		return webhookbiz.DeliveryResult{StatusCode: http.StatusNoContent}
	})
	for _, state := range []struct {
		status   string
		attempts int
	}{{"retrying", 1}, {"delivered", 2}} {
		worked, err := service.RunNextNotificationChannelDelivery(ctx, sender)
		mustNotification(t, err)
		if !worked {
			t.Fatal("notification worker did not process a due delivery")
		}
		statusAndAttempts(state.status, state.attempts)
		if state.status == "retrying" {
			execNotification(t, db, `UPDATE notification_channel_deliveries SET next_attempt_at=statement_timestamp()
				WHERE (tenant_id,id)=($1,$2)`, tenant, deliveryID)
		}
	}
	if sends != 2 {
		t.Fatalf("worker sent %d requests, want 2", sends)
	}
}

type channelIntegrationSender func(context.Context, string, string, []byte, string, notificationbiz.NotificationContent) webhookbiz.DeliveryResult

func (send channelIntegrationSender) SendNotificationChannel(ctx context.Context, kind, endpoint string, secret []byte, id string,
	content notificationbiz.NotificationContent,
) webhookbiz.DeliveryResult {
	return send(ctx, kind, endpoint, secret, id, content)
}

func seedNotificationChannelRun(t *testing.T, db *sql.DB, tenant, project, publisher string) {
	t.Helper()
	application := "app-" + tenant
	installation := "installation-" + tenant
	execNotification(t, db, `INSERT INTO applications (id,tenant_id,name,visibility,scopes)
		VALUES ($2,$1,'Fixture App','private',ARRAY['work_items:read'])`, tenant, application)
	execNotification(t, db, `INSERT INTO application_installations (tenant_id,id,application_id,authorized_scopes,secret_digest)
		VALUES ($1,$2,$3,ARRAY['work_items:read'],$4)`, tenant, installation, application, make([]byte, 32))
	ctx := t.Context()
	tx, err := db.BeginTx(ctx, nil)
	mustNotification(t, err)
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `INSERT INTO automation_rules (tenant_id,project_id,id,current_revision) VALUES ($1,$2,'rule',1)`, tenant, project)
	mustNotification(t, err)
	_, err = tx.ExecContext(ctx, `INSERT INTO automation_rule_revisions
		(tenant_id,project_id,rule_id,revision,name,installation_id,authorization_id,enabled,trigger,conditions,actions,
			start_position,created_by_member_id,schedule_generation,schedule_active_since)
		VALUES ($1,$2,'rule',1,'Scheduled updates',$4,1,true,'{"eventType":"automation.recurring_scheduled","schedule":{}}',
			'[]','[{"kind":"send_metric_digest"}]',0,$3,1,statement_timestamp())`, tenant, project, publisher, installation)
	mustNotification(t, err)
	_, err = tx.ExecContext(ctx, `INSERT INTO automation_runs
		(tenant_id,project_id,id,rule_id,rule_revision,trigger_position,status,scheduled_for,occurrence_date,schedule_generation)
		VALUES ($1,$2,'run','rule',1,1,'succeeded',$3,$3::timestamptz::date,1)`, tenant, project, time.Now().UTC())
	mustNotification(t, err)
	mustNotification(t, tx.Commit())
}
