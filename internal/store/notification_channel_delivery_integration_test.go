package store_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"ones.local/backend/internal/store"
)

type deliveryChannelTestSender func(context.Context, string, string, []byte, string, store.NotificationContent) store.WebhookDeliveryResult

func (send deliveryChannelTestSender) SendNotificationChannel(ctx context.Context, kind, endpoint string, secret []byte, id string,
	content store.NotificationContent,
) store.WebhookDeliveryResult {
	return send(ctx, kind, endpoint, secret, id, content)
}

func TestNotificationChannelDeliveryLifecycleOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	config, err := store.WithNotificationChannels(bytes.Repeat([]byte{7}, 32), "https://ones.example/#/projects/{projectId}/work/{workItemId}")
	must(t, err)
	var unsafeEndpoint bool
	var lastValidatedEndpoint string
	repo := store.New(db, config, store.WithTestNotificationChannelEndpointValidator(func(_ context.Context, endpoint string) error {
		lastValidatedEndpoint = endpoint
		if unsafeEndpoint {
			return errors.New("simulated unsafe DNS resolution")
		}
		return nil
	}))
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	definition := batchWorkflowMigrationConfiguration()
	project := notificationMergeProject(t, repo, admin, "通知渠道投递", definition)
	const endpoint, secret = "https://feishu.example/hooks/body-credential", "fixture-private-signing-secret"
	created, err := repo.CreateSpaceNotificationChannel(ctx, admin, project.SpaceID, store.CreateNotificationChannelInput{
		Name: "评审群", Kind: "feishu_bot", EndpointURL: endpoint, SigningSecret: secret,
	})
	must(t, err)
	channel := created.Channel
	if channel.ID == "" || channel.EndpointHost != "feishu.example" || !channel.SigningConfigured || created.WebhookSecret != "" {
		t.Fatalf("invalid Feishu channel metadata: %+v", created)
	}
	var endpointCipher, secretCipher []byte
	must(t, db.QueryRowContext(ctx, `SELECT endpoint_ciphertext,feishu_secret_ciphertext FROM notification_channels
		WHERE (tenant_id,space_id,id)=($1,$2,$3)`, admin.TenantID, project.SpaceID, channel.ID).Scan(&endpointCipher, &secretCipher))
	if bytes.Equal(endpointCipher, []byte(endpoint)) || bytes.Equal(secretCipher, []byte(secret)) ||
		bytes.Contains(endpointCipher, []byte("body-credential")) || bytes.Contains(secretCipher, []byte(secret)) {
		t.Fatal("channel credentials were persisted in plaintext")
	}
	listed, err := repo.ListSpaceNotificationChannels(ctx, admin, project.SpaceID)
	must(t, err)
	public, err := json.Marshal(listed)
	must(t, err)
	if strings.Contains(string(public), "body-credential") || strings.Contains(string(public), secret) {
		t.Fatal("channel projection disclosed credentials")
	}
	installation := installStatusAutomationApp(t, repo, admin, project)
	const ruleID = "external-notices"
	_, err = repo.PutAutomationRule(ctx, admin, project.ID, ruleID, store.AutomationRuleInput{
		Name: "投递工作项", Enabled: true, InstallationID: installation.Installation.ID,
		Trigger: store.AutomationTrigger{EventType: "work_item.updated", TypeID: "issue"},
		Action: store.AutomationAction{Kind: "send_channel_message", ChannelID: channel.ID,
			NotificationTemplate: &store.NotificationTemplate{Title: "{{workItem.title}}"}},
	})
	must(t, err)
	item, err := repo.CreateRecord(ctx, admin, project.ID, store.CreateRecordInput{TypeID: "issue", Title: "规则通知来源"}, "")
	must(t, err)
	enqueue := func(title string) store.NotificationChannelDeliveryReceipt {
		t.Helper()
		item, err = repo.UpdateRecord(ctx, admin, project.ID, item.ID, store.UpdateRecordInput{Revision: item.Revision, Title: &title})
		must(t, err)
		drainAutomation(t, ctx, repo)
		runs, err := repo.ListAutomationRuns(ctx, admin, project.ID, ruleID, store.RecordPageQuery{})
		must(t, err)
		for _, run := range runs.Items {
			if run.ChannelDelivery != nil && run.ChannelDelivery.Status == "pending" {
				return *run.ChannelDelivery
			}
		}
		t.Fatalf("no pending channel delivery: %+v", runs)
		return store.NotificationChannelDeliveryReceipt{}
	}
	runWorker := func(send deliveryChannelTestSender) {
		t.Helper()
		advanced, err := repo.RunNextNotificationChannelDelivery(ctx, send)
		must(t, err)
		if !advanced {
			t.Fatal("worker did not advance the due delivery")
		}
	}
	unexpectedSend := deliveryChannelTestSender(func(context.Context, string, string, []byte, string, store.NotificationContent) store.WebhookDeliveryResult {
		t.Fatal("worker attempted an unauthorized or expired delivery")
		return store.WebhookDeliveryResult{}
	})
	receipt := func(id string) store.NotificationChannelDeliveryReceipt {
		t.Helper()
		runs, err := repo.ListAutomationRuns(ctx, admin, project.ID, ruleID, store.RecordPageQuery{})
		must(t, err)
		for _, run := range runs.Items {
			if run.ChannelDelivery != nil && run.ChannelDelivery.ID == id {
				return *run.ChannelDelivery
			}
		}
		t.Fatal("matching delivery receipt missing")
		return store.NotificationChannelDeliveryReceipt{}
	}

	ready := enqueue("群通知成功")
	runWorker(func(_ context.Context, kind, target string, signing []byte, id string, content store.NotificationContent) store.WebhookDeliveryResult {
		if kind != "feishu_bot" || target != endpoint || string(signing) != secret || id != ready.ID ||
			content.Link == nil || content.Link.URL != "https://ones.example/#/projects/"+project.ID+"/work/"+item.ID ||
			content.Title != "群通知成功" {
			t.Fatal("worker delivered the wrong credentials, logical link or content")
		}
		return store.WebhookDeliveryResult{StatusCode: 200}
	})
	if done := receipt(ready.ID); done.Status != "delivered" || done.AttemptCount != 1 || done.LastStatusCode != 200 || done.FinishedAt == nil {
		t.Fatalf("successful delivery did not settle: %+v", done)
	}

	retrying := enqueue("请求限流")
	// Waiting in the queue does not start a delivery's retry window.
	_, err = db.ExecContext(ctx, `UPDATE notification_channel_deliveries SET created_at=statement_timestamp()-interval '48 hours'
		WHERE (tenant_id,id)=($1,$2)`, admin.TenantID, retrying.ID)
	must(t, err)
	runWorker(func(context.Context, string, string, []byte, string, store.NotificationContent) store.WebhookDeliveryResult {
		return store.WebhookDeliveryResult{StatusCode: 200, FailureReason: "provider_rate_limited", RetryAfter: 10 * time.Second}
	})
	if waiting := receipt(retrying.ID); waiting.Status != "retrying" || waiting.AttemptCount != 1 ||
		waiting.LastStatusCode != 200 || waiting.NextAttemptAt == nil || waiting.FailureReason != "provider_rate_limited" {
		t.Fatalf("logical provider throttling did not yield a retry receipt: %+v", waiting)
	}
	must(t, expireNotificationChannelTestLease(ctx, db, admin.TenantID, retrying.ID))
	runWorker(unexpectedSend)
	if stopped := receipt(retrying.ID); stopped.Status != "failed" || stopped.AttemptCount != 10 ||
		stopped.FailureReason != "retry_limit_reached" || stopped.NextAttemptAt != nil || stopped.FinishedAt == nil {
		t.Fatalf("crashed final lease did not settle: %+v", stopped)
	}

	overdue := enqueue("重试窗口过期")
	runWorker(func(context.Context, string, string, []byte, string, store.NotificationContent) store.WebhookDeliveryResult {
		return store.WebhookDeliveryResult{StatusCode: 503}
	})
	_, err = db.ExecContext(ctx, `UPDATE notification_channel_deliveries
		SET deadline_at=statement_timestamp()-interval '1 minute',next_attempt_at=statement_timestamp()-interval '1 second'
		WHERE (tenant_id,id)=($1,$2)`, admin.TenantID, overdue.ID)
	must(t, err)
	runWorker(unexpectedSend)
	if settled := receipt(overdue.ID); settled.Status != "failed" || settled.AttemptCount != 1 ||
		settled.FailureReason != "retry_window_exhausted" || settled.NextAttemptAt != nil || settled.FinishedAt == nil {
		t.Fatalf("expired retry sent a new request or counted an attempt: %+v", settled)
	}

	private := enqueue("权限改变前排队")
	restricted := definition
	restricted.Types = slices.Clone(definition.Types)
	restricted.Types[1].Visibility = "participants"
	_, err = publishProjectDefinition(ctx, repo, admin, project.ID, restricted)
	must(t, err)
	runWorker(unexpectedSend)
	if canceled := receipt(private.ID); canceled.Status != "canceled" || canceled.FailureReason != "authorization_revoked" {
		t.Fatalf("private work item was not canceled: %+v", canceled)
	}
	_, err = publishProjectDefinition(ctx, repo, admin, project.ID, definition)
	must(t, err)

	revoked := enqueue("撤权前排队")
	must(t, repo.RemoveApplicationProjectGrant(ctx, admin, installation.Installation.ID, project.ID))
	runWorker(unexpectedSend)
	if canceled := receipt(revoked.ID); canceled.Status != "canceled" || canceled.FailureReason != "authorization_revoked" {
		t.Fatalf("revoked grant did not cancel delivery: %+v", canceled)
	}
	advanced, err := repo.RunNextNotificationChannelDelivery(ctx, unexpectedSend)
	must(t, err)
	if advanced {
		t.Fatal("settled deliveries kept retrying")
	}

	off, on := false, true
	disabled, err := repo.UpdateSpaceNotificationChannel(ctx, admin, project.SpaceID, channel.ID, store.UpdateNotificationChannelInput{
		ExpectedRevision: channel.Revision, Enabled: &off,
	})
	must(t, err)
	unsafeEndpoint, lastValidatedEndpoint = true, ""
	_, err = repo.UpdateSpaceNotificationChannel(ctx, admin, project.SpaceID, channel.ID, store.UpdateNotificationChannelInput{
		ExpectedRevision: disabled.Channel.Revision, Enabled: &on,
	})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_notification_channel_endpoint")
	unchanged, err := repo.GetSpaceNotificationChannel(ctx, admin, project.SpaceID, channel.ID)
	must(t, err)
	if lastValidatedEndpoint != endpoint || unchanged.Enabled || unchanged.Revision != disabled.Channel.Revision {
		t.Fatal("re-enabling did not validate the stored address or changed the rejected channel")
	}
	unsafeEndpoint = false
	recovered, err := repo.UpdateSpaceNotificationChannel(ctx, admin, project.SpaceID, channel.ID, store.UpdateNotificationChannelInput{
		ExpectedRevision: unchanged.Revision, Enabled: &on,
	})
	must(t, err)
	if !recovered.Channel.Enabled || recovered.Channel.Revision != unchanged.Revision+1 {
		t.Fatal("safe stored address could not be re-enabled")
	}
}

func expireNotificationChannelTestLease(ctx context.Context, db *sql.DB, tenantID, id string) error {
	_, err := db.ExecContext(ctx, `UPDATE notification_channel_deliveries SET status='leased',attempt_count=10,
		next_attempt_at=NULL,lease_token=gen_random_uuid(),lease_expires_at=statement_timestamp()-interval '1 second'
		WHERE (tenant_id,id)=($1,$2)`, tenantID, id)
	return err
}
