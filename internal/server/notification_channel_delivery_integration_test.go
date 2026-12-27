package server_test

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

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	projectproviders "github.com/AsterLabsHQ/aster-server/internal/data/assembly/project"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/planning"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/notificationfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/openplatformfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

type deliveryChannelTestSender func(context.Context, string, string, []byte, string, notificationfixture.NotificationContent) openplatformfixture.WebhookDeliveryResult

func (send deliveryChannelTestSender) SendNotificationChannel(ctx context.Context, kind, endpoint string, secret []byte, id string,
	content notificationfixture.NotificationContent,
) openplatformfixture.WebhookDeliveryResult {
	return send(ctx, kind, endpoint, secret, id, content)
}

func TestNotificationChannelDeliveryLifecycleOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	var unsafeEndpoint bool
	var lastValidatedEndpoint string
	repo := projectfixture.New(db)
	cfg, err := notificationfixture.NewChannelConfig(bytes.Repeat([]byte{7}, 32), "https://ones.example/#/projects/{projectId}/work/{workItemId}")
	must(t, err)
	cfg = cfg.WithEndpointValidator(func(_ context.Context, endpoint string) error {
		lastValidatedEndpoint = endpoint
		if unsafeEndpoint {
			return errors.New("simulated unsafe DNS resolution")
		}
		return nil
	})
	channels := projectproviders.NewNotificationService(platformdb.NewTxManager(db), cfg, planning.LoadRegionalHolidayLookupTx, repo.WorkItems.Pipeline())
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	definition := projectfixture.BatchWorkflowMigrationDefinition()
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "通知渠道投递")
	must(t, err)
	project, err := createDefinedProject(ctx, repo.Definition, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: "通知渠道投递", SpaceID: space.ID}, definition)
	must(t, err)
	const endpoint, secret = "https://feishu.example/hooks/body-credential", "fixture-private-signing-secret"
	created, err := channels.CreateSpaceNotificationChannel(ctx, identityTestSubject(t, admin), admin.RequestID, project.SpaceID, notificationfixture.CreateNotificationChannelInput{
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
	listed, err := channels.ListSpaceNotificationChannels(ctx, identityTestSubject(t, admin), project.SpaceID)
	must(t, err)
	public, err := json.Marshal(listed)
	must(t, err)
	if strings.Contains(string(public), "body-credential") || strings.Contains(string(public), secret) {
		t.Fatal("channel projection disclosed credentials")
	}
	installation := installMetricDigestExecutor(t, repo.OpenPlatform, admin, project)
	const ruleID = "external-notices"
	_, err = repo.Automation.PutAutomationRule(ctx, metricDigestAutomationActor(t, admin), project.ID, ruleID, automationmodel.AutomationRuleInput{
		Name: "投递工作项", Enabled: true, InstallationID: installation.Installation.ID,
		Trigger: automationmodel.AutomationTrigger{EventType: "work_item.updated", TypeID: "issue"},
		Actions: []automationmodel.AutomationAction{{Kind: "send_channel_message", ChannelID: channel.ID,
			NotificationTemplate: &notificationmodel.NotificationTemplate{Title: "{{workItem.title}}"}}},
	})
	must(t, err)
	item, err := repo.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "issue", Title: "规则通知来源"}, "")
	must(t, err)
	enqueue := func(t *testing.T, title string) notificationmodel.NotificationChannelDeliveryReceipt {
		t.Helper()
		item, err = repo.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID, workitemtx.UpdateRecordTxInput{Revision: item.Revision, Title: &title})
		must(t, err)
		drainNativeNotificationAutomation(t, ctx, repo.Automation)
		runs, err := repo.Automation.ListAutomationRuns(ctx, metricDigestAutomationActor(t, admin), project.ID, ruleID, automationmodel.RecordPageQuery{})
		must(t, err)
		for _, run := range runs.Items {
			if run.ChannelDelivery != nil && run.ChannelDelivery.Status == "pending" {
				return *run.ChannelDelivery
			}
		}
		t.Fatalf("no pending channel delivery: %+v", runs)
		return notificationmodel.NotificationChannelDeliveryReceipt{}
	}
	runWorker := func(send deliveryChannelTestSender) {
		t.Helper()
		advanced, err := channels.RunNextNotificationChannelDelivery(ctx, send)
		must(t, err)
		if !advanced {
			t.Fatal("worker did not advance the due delivery")
		}
	}
	unexpectedSend := deliveryChannelTestSender(func(context.Context, string, string, []byte, string, notificationfixture.NotificationContent) openplatformfixture.WebhookDeliveryResult {
		t.Fatal("worker attempted an unauthorized or expired delivery")
		return openplatformfixture.WebhookDeliveryResult{}
	})
	receipt := func(t *testing.T, id string) notificationmodel.NotificationChannelDeliveryReceipt {
		t.Helper()
		runs, err := repo.Automation.ListAutomationRuns(ctx, metricDigestAutomationActor(t, admin), project.ID, ruleID, automationmodel.RecordPageQuery{})
		must(t, err)
		for _, run := range runs.Items {
			if run.ChannelDelivery != nil && run.ChannelDelivery.ID == id {
				return *run.ChannelDelivery
			}
		}
		t.Fatal("matching delivery receipt missing")
		return notificationmodel.NotificationChannelDeliveryReceipt{}
	}

	ready := enqueue(t, "群通知成功")
	runWorker(func(_ context.Context, kind, target string, signing []byte, id string, content notificationfixture.NotificationContent) openplatformfixture.WebhookDeliveryResult {
		if kind != "feishu_bot" || target != endpoint || string(signing) != secret || id != ready.ID ||
			content.Link == nil || content.Link.URL != "https://ones.example/#/projects/"+project.ID+"/work/"+item.ID ||
			content.Title != "群通知成功" {
			t.Fatal("worker delivered the wrong credentials, logical link or content")
		}
		return openplatformfixture.WebhookDeliveryResult{StatusCode: 200}
	})
	if done := receipt(t, ready.ID); done.Status != "delivered" || done.AttemptCount != 1 || done.LastStatusCode != 200 || done.FinishedAt == nil {
		t.Fatalf("successful delivery did not settle: %+v", done)
	}

	retrying := enqueue(t, "请求限流")
	// Waiting in the queue does not start a delivery's retry window.
	_, err = db.ExecContext(ctx, `UPDATE notification_channel_deliveries SET created_at=statement_timestamp()-interval '48 hours'
		WHERE (tenant_id,id)=($1,$2)`, admin.TenantID, retrying.ID)
	must(t, err)
	runWorker(func(context.Context, string, string, []byte, string, notificationfixture.NotificationContent) openplatformfixture.WebhookDeliveryResult {
		return openplatformfixture.WebhookDeliveryResult{StatusCode: 200, FailureReason: "provider_rate_limited", RetryAfter: 10 * time.Second}
	})
	if waiting := receipt(t, retrying.ID); waiting.Status != "retrying" || waiting.AttemptCount != 1 ||
		waiting.LastStatusCode != 200 || waiting.NextAttemptAt == nil || waiting.FailureReason != "provider_rate_limited" {
		t.Fatalf("logical provider throttling did not yield a retry receipt: %+v", waiting)
	}
	must(t, expireNotificationChannelTestLease(ctx, db, admin.TenantID, retrying.ID))
	runWorker(unexpectedSend)
	if stopped := receipt(t, retrying.ID); stopped.Status != "failed" || stopped.AttemptCount != 10 ||
		stopped.FailureReason != "retry_limit_reached" || stopped.NextAttemptAt != nil || stopped.FinishedAt == nil {
		t.Fatalf("crashed final lease did not settle: %+v", stopped)
	}

	overdue := enqueue(t, "重试窗口过期")
	runWorker(func(context.Context, string, string, []byte, string, notificationfixture.NotificationContent) openplatformfixture.WebhookDeliveryResult {
		return openplatformfixture.WebhookDeliveryResult{StatusCode: 503}
	})
	_, err = db.ExecContext(ctx, `UPDATE notification_channel_deliveries
		SET deadline_at=statement_timestamp()-interval '1 minute',next_attempt_at=statement_timestamp()-interval '1 second'
		WHERE (tenant_id,id)=($1,$2)`, admin.TenantID, overdue.ID)
	must(t, err)
	runWorker(unexpectedSend)
	if settled := receipt(t, overdue.ID); settled.Status != "failed" || settled.AttemptCount != 1 ||
		settled.FailureReason != "retry_window_exhausted" || settled.NextAttemptAt != nil || settled.FinishedAt == nil {
		t.Fatalf("expired retry sent a new request or counted an attempt: %+v", settled)
	}

	shortWindow := enqueue(t, "重试窗口即将过期")
	sendUnavailable := deliveryChannelTestSender(func(context.Context, string, string, []byte, string, notificationfixture.NotificationContent) openplatformfixture.WebhookDeliveryResult {
		return openplatformfixture.WebhookDeliveryResult{StatusCode: http.StatusServiceUnavailable}
	})
	runWorker(sendUnavailable)
	_, err = db.ExecContext(ctx, `UPDATE notification_channel_deliveries
		SET deadline_at=statement_timestamp()+interval '15 seconds',next_attempt_at=statement_timestamp()-interval '1 second'
		WHERE (tenant_id,id)=($1,$2)`, admin.TenantID, shortWindow.ID)
	must(t, err)
	runWorker(func(send context.Context, kind, target string, signing []byte, id string, content notificationfixture.NotificationContent) openplatformfixture.WebhookDeliveryResult {
		if deadline, ok := send.Deadline(); !ok || time.Until(deadline) > 16*time.Second {
			t.Fatal("retry could outlive its remaining delivery window")
		}
		return sendUnavailable(send, kind, target, signing, id, content)
	})
	if settled := receipt(t, shortWindow.ID); settled.Status != "failed" || settled.AttemptCount != 2 ||
		settled.FailureReason != "retry_window_exhausted" || settled.NextAttemptAt != nil {
		t.Fatalf("short retry window yielded another attempt: %+v", settled)
	}

	private := enqueue(t, "权限改变前排队")
	restricted := definition
	restricted.Types = slices.Clone(definition.Types)
	restricted.Types[1].Visibility = "participants"
	_, err = publishAPITestDefinition(ctx, repo.Definition, definitionActorForAPITest(t, admin), project.ID, restricted)
	must(t, err)
	runWorker(unexpectedSend)
	if canceled := receipt(t, private.ID); canceled.Status != "canceled" || canceled.FailureReason != "authorization_revoked" {
		t.Fatalf("private work item was not canceled: %+v", canceled)
	}
	_, err = publishAPITestDefinition(ctx, repo.Definition, definitionActorForAPITest(t, admin), project.ID, definition)
	must(t, err)

	t.Run("blocked sender releases project and channel locks", func(t *testing.T) {
		inFlight := enqueue(t, "等待外部地址响应")
		queued := enqueue(t, "停用前排队")
		started := make(chan string, 1)
		release := make(chan struct{}, 1)
		finished := make(chan struct{})
		var advanced bool
		var workerErr error
		go func() {
			defer close(finished)
			advanced, workerErr = channels.RunNextNotificationChannelDelivery(t.Context(), deliveryChannelTestSender(
				func(send context.Context, _ string, _ string, _ []byte, id string, _ notificationfixture.NotificationContent) openplatformfixture.WebhookDeliveryResult {
					started <- id
					select {
					case <-release:
						return openplatformfixture.WebhookDeliveryResult{StatusCode: http.StatusOK}
					case <-send.Done():
						return openplatformfixture.WebhookDeliveryResult{FailureReason: "timeout"}
					}
				},
			))
		}()
		defer func() {
			close(release)
			<-finished
		}()
		bounded, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		select {
		case id := <-started:
			if id != inFlight.ID {
				t.Fatalf("sender started for delivery %q, want %q", id, inFlight.ID)
			}
		case <-finished:
			t.Fatalf("worker returned before sending: advanced=%v, error=%v", advanced, workerErr)
		case <-bounded.Done():
			t.Fatalf("worker did not reach the sender: %v", bounded.Err())
		}
		_, err := repo.WorkItems.CreateWorkItem(bounded, workItemActorForAPITest(t, admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "issue", Title: "并发新建工作项"}, "")
		must(t, err)
		off, on := false, true
		disabled, err := channels.UpdateSpaceNotificationChannel(bounded, identityTestSubject(t, admin), admin.RequestID, project.SpaceID, channel.ID, notificationfixture.UpdateNotificationChannelInput{
			ExpectedRevision: channel.Revision, Enabled: &off,
		})
		must(t, err)
		for _, id := range []string{inFlight.ID, queued.ID} {
			if got := receipt(t, id); got.Status != "canceled" || got.FailureReason != "channel_changed" || got.FinishedAt == nil {
				t.Fatalf("disabling did not cancel the delivery: %+v", got)
			}
		}
		if advanced, err := channels.RunNextNotificationChannelDelivery(bounded, unexpectedSend); err != nil || advanced {
			t.Fatalf("disabled channel retained a deliverable job: advanced=%v, error=%v", advanced, err)
		}
		release <- struct{}{}
		select {
		case <-finished:
			must(t, workerErr)
			if !advanced {
				t.Fatal("worker did not advance the leased delivery")
			}
		case <-bounded.Done():
			t.Fatalf("worker did not settle after the sender returned: %v", bounded.Err())
		}
		if got := receipt(t, inFlight.ID); got.Status != "canceled" || got.FailureReason != "channel_changed" || got.LastStatusCode != 0 {
			t.Fatalf("in-flight HTTP success overwrote cancellation: %+v", got)
		}
		recovered, err := channels.UpdateSpaceNotificationChannel(bounded, identityTestSubject(t, admin), admin.RequestID, project.SpaceID, channel.ID, notificationfixture.UpdateNotificationChannelInput{
			ExpectedRevision: disabled.Channel.Revision, Enabled: &on,
		})
		must(t, err)
		channel = recovered.Channel
	})

	revoked := enqueue(t, "撤权前排队")
	must(t, repo.OpenPlatform.RemoveApplicationProjectGrant(ctx, identityTestSubject(t, admin), admin.RequestID, installation.Installation.ID, project.ID))
	runWorker(unexpectedSend)
	if canceled := receipt(t, revoked.ID); canceled.Status != "canceled" || canceled.FailureReason != "authorization_revoked" {
		t.Fatalf("revoked grant did not cancel delivery: %+v", canceled)
	}
	advanced, err := channels.RunNextNotificationChannelDelivery(ctx, unexpectedSend)
	must(t, err)
	if advanced {
		t.Fatal("settled deliveries kept retrying")
	}

	off, on := false, true
	disabled, err := channels.UpdateSpaceNotificationChannel(ctx, identityTestSubject(t, admin), admin.RequestID, project.SpaceID, channel.ID, notificationfixture.UpdateNotificationChannelInput{
		ExpectedRevision: channel.Revision, Enabled: &off,
	})
	must(t, err)
	unsafeEndpoint, lastValidatedEndpoint = true, ""
	_, err = channels.UpdateSpaceNotificationChannel(ctx, identityTestSubject(t, admin), admin.RequestID, project.SpaceID, channel.ID, notificationfixture.UpdateNotificationChannelInput{
		ExpectedRevision: disabled.Channel.Revision, Enabled: &on,
	})
	requireMetricSnapshotError(t, err, http.StatusBadRequest, "invalid_notification_channel_endpoint")
	unchanged, err := channels.GetSpaceNotificationChannel(ctx, identityTestSubject(t, admin), project.SpaceID, channel.ID)
	must(t, err)
	if lastValidatedEndpoint != endpoint || unchanged.Enabled || unchanged.Revision != disabled.Channel.Revision {
		t.Fatal("re-enabling did not validate the stored address or changed the rejected channel")
	}
	unsafeEndpoint = false
	recovered, err := channels.UpdateSpaceNotificationChannel(ctx, identityTestSubject(t, admin), admin.RequestID, project.SpaceID, channel.ID, notificationfixture.UpdateNotificationChannelInput{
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
