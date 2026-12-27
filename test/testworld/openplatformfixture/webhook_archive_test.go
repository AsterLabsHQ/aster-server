package openplatformfixture_test

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"reflect"
	"regexp"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	"github.com/AsterLabsHQ/aster-server/internal/biz/webhook"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/conf"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/identity"
	"github.com/AsterLabsHQ/aster-server/internal/data/openplatform"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemdata "github.com/AsterLabsHQ/aster-server/internal/data/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld/datafixture"
)

const archiveWebhookEndpoint = "https://recovery.example.test/ones"

type archiveWebhookMessage struct {
	ID         string `json:"id"`
	EventID    string `json:"eventId"`
	RecordID   string `json:"recordId"`
	BodyDigest string `json:"bodySha256"`
}

type archiveWebhookQueueRow struct {
	ID, EventID, Status, LeaseToken, PayloadDigest string
	Attempts, LastStatus                           int
	Position                                       int64
	NextAttempt, LeaseExpires, Deadline, Finished  *time.Time
}

type webhookArchiveFixture struct {
	Suffix                 string `json:"suffix"`
	TenantID               string `json:"tenantId"`
	ProjectID              string `json:"projectId"`
	SubscriptionID         string `json:"subscriptionId"`
	SecretDigest           string `json:"secretSha256"`
	DispatchSequence       int64  `json:"dispatchSequence"`
	StartSequence          int64  `json:"startSequence"`
	UnqueuedSequence       int64  `json:"unqueuedSequence"`
	UnqueuedOutboxPosition int64  `json:"unqueuedOutboxPosition"`
	UnqueuedEventID        string `json:"unqueuedEventId"`
	UnqueuedRecordID       string `json:"unqueuedRecordId"`
	Messages               [3]archiveWebhookMessage
	Queue                  []archiveWebhookQueueRow
}

type webhookArchiveWitness struct {
	Message      archiveWebhookMessage `json:"message"`
	SecretDigest string                `json:"secretSha256"`
}

func TestWebhookArchiveRecoveryFixture(t *testing.T) {
	mode, path := os.Getenv("ONES_WEBHOOK_RECOVERY_MODE"), os.Getenv("ONES_WEBHOOK_RECOVERY_FIXTURE")
	if mode == "" && path == "" {
		t.Skip("requires the isolated Webhook archive recovery drill")
	}
	if (mode != "seed" && mode != "source" && mode != "restore") || path == "" {
		t.Fatal("set a valid Webhook recovery phase and fixture path")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	db, suffix := openWebhookArchiveDatabase(t, ctx, mode)
	archiveMust(t, schema.CheckRuntimeSchema(ctx, db))
	txManager := platformdb.NewTxManager(db)
	platform := openplatform.NewService(txManager)
	var tenantID, memberID string
	archiveMust(t, db.QueryRowContext(ctx, `
		SELECT administrator.tenant_id, administrator.member_id
		FROM tenants
		JOIN tenant_admins administrator ON administrator.tenant_id = tenants.id
		JOIN tenant_members member ON (member.tenant_id, member.id) = (administrator.tenant_id, administrator.member_id)
		LEFT JOIN users account ON account.id = member.user_id
		WHERE tenants.slug = $1 AND member.disabled_at IS NULL AND (member.user_id IS NULL OR account.status = 'active')`,
		"recovery-"+suffix).Scan(&tenantID, &memberID))
	owner, err := authz.NewMemberSubject(tenantID, memberID)
	archiveMust(t, err)
	key, err := conf.ParseWebhookSigningKey(os.Getenv("ONES_WEBHOOK_SIGNING_KEY"))
	if err != nil || len(key) != 32 {
		t.Fatal("the archive fixture requires its dedicated signing key")
	}
	if mode == "seed" {
		fixture := seedWebhookArchive(t, ctx, db, platform, owner, suffix, key)
		writeWebhookArchiveJSON(t, path, fixture)
		fmt.Println("WEBHOOK_RECOVERY_SEED_OK")
		return
	}
	var fixture webhookArchiveFixture
	readWebhookArchiveJSON(t, path, &fixture)
	if fixture.Suffix != suffix || fixture.TenantID != owner.TenantID() || len(fixture.Queue) != 3 {
		t.Fatal("Webhook recovery fixture does not belong to this scratch database pair")
	}
	assertWebhookArchiveSeedState(t, ctx, db, fixture)
	if mode == "source" {
		settled := resumeWebhookArchiveQueue(t, ctx, db, platform, fixture, key)
		job := leaseWebhookArchiveJob(t, ctx, platform, fixture, fixture.UnqueuedRecordID, 1)
		if job.Event.ID != fixture.UnqueuedEventID {
			t.Fatal("source leased a different event after the archive snapshot")
		}
		witness := webhookArchiveWitness{Message: webhookArchiveMessageFor(t, job), SecretDigest: fixture.SecretDigest}
		sendWebhookArchiveJob(t, ctx, platform, key, job, witness.Message, witness.SecretDigest, http.StatusNoContent, 0)
		assertWebhookArchiveExtraDelivery(t, ctx, db, fixture, settled, witness.Message)
		writeWebhookArchiveJSON(t, path+".source", witness)
		fmt.Println("WEBHOOK_RECOVERY_SOURCE_OK")
		return
	}
	var witness webhookArchiveWitness
	readWebhookArchiveJSON(t, path+".source", &witness)
	if witness.Message.EventID != fixture.UnqueuedEventID || witness.Message.RecordID != fixture.UnqueuedRecordID ||
		witness.SecretDigest != fixture.SecretDigest {
		t.Fatal("post-backup source witness does not match the committed source event")
	}
	restoreWebhookArchive(t, ctx, db, platform, fixture, witness, key)
	fmt.Println("WEBHOOK_RECOVERY_RESTORE_OK")
}

func openWebhookArchiveDatabase(t *testing.T, ctx context.Context, mode string) (*sql.DB, string) {
	t.Helper()
	config, err := pgx.ParseConfig(os.Getenv("ONES_DATABASE_URL"))
	if err != nil {
		t.Fatal("invalid PostgreSQL recovery connection configuration")
	}
	match := regexp.MustCompile(`^ones_recovery_(src|dst)_([0-9a-f]{12})$`).FindStringSubmatch(config.Database)
	if len(match) != 3 || (mode == "restore") != (match[1] == "dst") {
		t.Fatal("Webhook recovery requires the uniquely named source or target scratch database for this phase")
	}
	role := "ones_recovery_role_" + match[2]
	if config.User != role {
		t.Fatal("Webhook recovery requires the scratch runtime login")
	}
	if ip := net.ParseIP(config.Host); ip == nil || !ip.IsLoopback() {
		t.Fatal("Webhook recovery requires a loopback PostgreSQL address")
	}
	for _, fallback := range config.Fallbacks {
		if ip := net.ParseIP(fallback.Host); ip == nil || !ip.IsLoopback() {
			t.Fatal("Webhook recovery disallows non-loopback PostgreSQL fallbacks")
		}
	}
	db := stdlib.OpenDB(*config)
	t.Cleanup(func() { archiveMust(t, db.Close()) })
	var matched bool
	err = db.QueryRowContext(ctx, `SELECT current_database()=$1 AND session_user=$2 AND current_user=$2
		AND NOT (rolsuper OR rolcreaterole OR rolcreatedb OR rolreplication OR rolbypassrls)
		FROM pg_roles WHERE rolname=current_user`, config.Database, role).Scan(&matched)
	if err != nil || !matched {
		t.Fatal("could not confirm a scratch PostgreSQL session under the ordinary runtime login")
	}
	return db, match[2]
}

func seedWebhookArchive(t *testing.T, ctx context.Context, db *sql.DB, platform *openplatform.Service, administrator authz.Subject, suffix string, key []byte) webhookArchiveFixture {
	t.Helper()
	txManager := platformdb.NewTxManager(db)
	hooks := datafixture.NewCrossSpaceService(db).Hooks()
	definitions := datafixture.NewDefinitionService(txManager, identity.NewService(txManager), hooks)
	workItems := datafixture.NewWorkItemService(txManager, hooks)
	definitionActor := definitionbiz.Actor{Subject: administrator}
	space, err := definitions.CreateSpace(ctx, definitionActor, "Webhook archive recovery")
	archiveMust(t, err)
	project, err := definitions.CreateProject(ctx, definitionActor, definitionbiz.CreateProjectInput{
		Name: "Webhook archive recovery", SpaceID: space.ID, TemplateID: "software",
	})
	archiveMust(t, err)
	actor := openplatformbiz.EventActor{Subject: administrator}
	scopes := []string{openplatformbiz.ApplicationScopeEventsRead, openplatformbiz.ApplicationScopeEventsManage}
	app, err := platform.CreateApplication(ctx, administrator, "", openplatformbiz.CreateApplicationInput{Name: "Webhook recovery archive", Visibility: "private", Scopes: scopes})
	archiveMust(t, err)
	installation, err := platform.InstallApplication(ctx, administrator, "", openplatformbiz.InstallApplicationInput{ApplicationID: app.ID, Scopes: scopes})
	archiveMust(t, err)
	_, err = platform.PutApplicationProjectGrant(ctx, administrator, "", installation.Installation.ID, project.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "viewer", AutomationAssign: false})
	archiveMust(t, err)
	seed := make([]byte, 32)
	_, err = rand.Read(seed)
	archiveMust(t, err)
	sub, err := platform.CreateEventSubscription(ctx, actor, openplatformbiz.CreateEventSubscriptionInput{
		InstallationID: installation.Installation.ID, ProjectID: project.ID,
		EndpointURL: archiveWebhookEndpoint, SigningSeed: seed, EventTypes: []string{"work_item.created"},
	})
	archiveMust(t, err)
	// Exercise enrollment transitions without sending a verification request.
	prepared, err := platform.PrepareWebhookVerification(ctx, actor, sub.ID)
	archiveMust(t, err)
	_, err = platform.ActivateVerifiedWebhook(ctx, actor, prepared)
	archiveMust(t, err)
	fixture := webhookArchiveFixture{Suffix: suffix, TenantID: administrator.TenantID(), ProjectID: project.ID, SubscriptionID: sub.ID,
		SecretDigest: webhookArchiveDigest(webhook.DeriveSecret(key, sub.ID, seed))}
	archiveMust(t, db.QueryRowContext(ctx, `SELECT start_sequence FROM event_subscriptions WHERE (tenant_id,id)=($1,$2)`,
		fixture.TenantID, fixture.SubscriptionID).Scan(&fixture.StartSequence))
	for index, status := range []int{http.StatusNoContent, http.StatusServiceUnavailable, 0} {
		record := createWebhookArchiveRecord(t, ctx, workItems, administrator, project.ID, fmt.Sprintf("Webhook archive sample %d", index+1))
		job := leaseWebhookArchiveJob(t, ctx, platform, fixture, record.ID, 1)
		fixture.Messages[index] = webhookArchiveMessageFor(t, job)
		if status != 0 {
			sendWebhookArchiveJob(t, ctx, platform, key, job, fixture.Messages[index], fixture.SecretDigest, status, 30*time.Minute)
		} else {
			archiveExecOne(t, ctx, db, `UPDATE event_webhook_deliveries SET lease_expires_at=statement_timestamp()+interval '30 minutes'
				WHERE (tenant_id,subscription_id,id,status,lease_token)=($1,$2,$3,'leased',$4)`,
				fixture.TenantID, fixture.SubscriptionID, job.ID, job.LeaseToken)
		}
	}
	fixture.Queue = readWebhookArchiveQueue(t, ctx, db, fixture)
	assertWebhookArchiveQueuedStates(t, fixture.Queue, []string{"delivered", "retrying", "leased"}, []int{1, 1, 1})
	if fixture.Queue[0].LastStatus != http.StatusNoContent || fixture.Queue[1].LastStatus != http.StatusServiceUnavailable ||
		fixture.Queue[1].NextAttempt == nil || fixture.Queue[2].LeaseExpires == nil || fixture.Queue[2].LeaseToken == "" {
		t.Fatal("source did not persist the expected delivered, retrying and leased states")
	}
	fixture.DispatchSequence = webhookArchiveProgress(t, ctx, db, fixture)
	var thirdSequence int64
	archiveMust(t, db.QueryRowContext(ctx, `SELECT stream_sequence FROM event_log_positions
		WHERE (tenant_id,scope_kind,scope_id,event_id)=($1,'project',$2,$3)`,
		fixture.TenantID, fixture.ProjectID, fixture.Queue[2].EventID).Scan(&thirdSequence))
	if fixture.DispatchSequence != thirdSequence || fixture.StartSequence >= fixture.DispatchSequence {
		t.Fatal("source dispatch progress did not end at the third event")
	}
	unqueued := createWebhookArchiveRecord(t, ctx, workItems, administrator, project.ID, "Webhook archive committed but unqueued")
	fixture.UnqueuedRecordID = unqueued.ID
	archiveMust(t, db.QueryRowContext(ctx, `SELECT q.stream_sequence,o.position,o.event_id FROM event_outbox o
		JOIN event_log_positions q ON (q.tenant_id,q.scope_kind,q.scope_id,q.event_id)=(o.tenant_id,'project',o.project_id,o.event_id)
		WHERE (o.tenant_id,o.project_id,o.event_type)=($1,$2,'work_item.created') AND o.payload #>> '{resource,id}'=$3`,
		fixture.TenantID, fixture.ProjectID, unqueued.ID).Scan(&fixture.UnqueuedSequence, &fixture.UnqueuedOutboxPosition, &fixture.UnqueuedEventID))
	if fixture.UnqueuedSequence <= fixture.DispatchSequence {
		t.Fatal("the fourth event must be beyond the durable dispatch watermark")
	}
	assertWebhookArchiveSeedState(t, ctx, db, fixture)
	return fixture
}

// Only one delivery may be in flight per subscription. Both sides of the
// snapshot must drain the leased third event before dispatching the fourth.
func resumeWebhookArchiveQueue(t *testing.T, ctx context.Context, db *sql.DB, platform *openplatform.Service,
	fixture webhookArchiveFixture, key []byte,
) archiveWebhookQueueRow {
	t.Helper()
	// The poll enqueues the committed event, but the active lease blocks its claim.
	assertWebhookArchiveIdle(t, ctx, platform)
	rows := readWebhookArchiveQueue(t, ctx, db, fixture)
	assertWebhookArchiveQueuedStates(t, rows, []string{"delivered", "retrying", "leased", "pending"}, []int{1, 1, 1, 0})
	if !reflect.DeepEqual(rows[:3], fixture.Queue) || rows[3].EventID != fixture.UnqueuedEventID ||
		rows[3].Position != fixture.UnqueuedOutboxPosition || webhookArchiveProgress(t, ctx, db, fixture) != fixture.UnqueuedSequence {
		t.Fatal("enqueue changed archived receipts or failed to record the fourth event")
	}

	leased := fixture.Messages[2]
	oldLeaseToken := fixture.Queue[2].LeaseToken
	archiveExecOne(t, ctx, db, `UPDATE event_webhook_deliveries SET lease_expires_at=statement_timestamp()-interval '1 second'
		WHERE (tenant_id,subscription_id,id,status,lease_token)=($1,$2,$3,'leased',$4) AND deadline_at > statement_timestamp()`,
		fixture.TenantID, fixture.SubscriptionID, leased.ID, oldLeaseToken)
	leaseJob := leaseWebhookArchiveJob(t, ctx, platform, fixture, leased.RecordID, 2)
	if leaseJob.LeaseToken == oldLeaseToken {
		t.Fatal("restored lease retained its expired token")
	}
	stale := leaseJob
	stale.LeaseToken = oldLeaseToken
	archiveMust(t, platform.FinishWebhookDelivery(ctx, stale, webhook.DeliveryResult{StatusCode: http.StatusNoContent}))
	stillLeased, err := platform.CheckWebhookDelivery(ctx, leaseJob)
	archiveMust(t, err)
	if !stillLeased {
		t.Fatal("a stale pre-backup acknowledgment settled the new lease")
	}
	sendWebhookArchiveJob(t, ctx, platform, key, leaseJob, leased, fixture.SecretDigest, http.StatusNoContent, 0)
	after := readWebhookArchiveQueue(t, ctx, db, fixture)
	assertWebhookArchiveQueuedStates(t, after, []string{"delivered", "retrying", "delivered", "pending"}, []int{1, 1, 2, 0})
	if !reflect.DeepEqual(rows[:2], after[:2]) || !reflect.DeepEqual(rows[3], after[3]) ||
		after[2].ID != leased.ID || after[2].EventID != leased.EventID || after[2].LastStatus != http.StatusNoContent {
		t.Fatal("lease recovery changed another delivery or failed to settle the original event")
	}
	return after[2]
}

func restoreWebhookArchive(t *testing.T, ctx context.Context, db *sql.DB, platform *openplatform.Service,
	fixture webhookArchiveFixture, witness webhookArchiveWitness, key []byte,
) {
	t.Helper()
	settled := resumeWebhookArchiveQueue(t, ctx, db, platform, fixture, key)
	unqueued := leaseWebhookArchiveJob(t, ctx, platform, fixture, fixture.UnqueuedRecordID, 1)
	sendWebhookArchiveJob(t, ctx, platform, key, unqueued, witness.Message, witness.SecretDigest, http.StatusNoContent, 0)
	assertWebhookArchiveExtraDelivery(t, ctx, db, fixture, settled, witness.Message)
	assertWebhookArchiveIdle(t, ctx, platform)

	retry := fixture.Messages[1]
	archiveExecOne(t, ctx, db, `UPDATE event_webhook_deliveries SET next_attempt_at=statement_timestamp()-interval '1 second'
		WHERE (tenant_id,subscription_id,id,status)=($1,$2,$3,'retrying') AND deadline_at > statement_timestamp()`,
		fixture.TenantID, fixture.SubscriptionID, retry.ID)
	retryJob := leaseWebhookArchiveJob(t, ctx, platform, fixture, retry.RecordID, 2)
	sendWebhookArchiveJob(t, ctx, platform, key, retryJob, retry, fixture.SecretDigest, http.StatusNoContent, 0)
	assertWebhookArchiveIdle(t, ctx, platform)

	restored := readWebhookArchiveQueue(t, ctx, db, fixture)
	assertWebhookArchiveQueuedStates(t, restored, []string{"delivered", "delivered", "delivered", "delivered"}, []int{1, 2, 2, 1})
	if !reflect.DeepEqual(restored[0], fixture.Queue[0]) {
		t.Fatal("restored worker changed the pre-backup successful delivery")
	}
	for _, receipt := range restored {
		if receipt.LastStatus != http.StatusNoContent || receipt.Finished == nil || receipt.NextAttempt != nil || receipt.LeaseExpires != nil || receipt.LeaseToken != "" {
			t.Fatal("restored queue still has unfinished deliveries")
		}
	}

	// Re-scan retained outbox history while keeping the already acknowledged deliveries.
	archiveExecOne(t, ctx, db, `UPDATE event_webhook_dispatch_progress SET position=$3
		WHERE (tenant_id,subscription_id,position)=($1,$2,$4)`,
		fixture.TenantID, fixture.SubscriptionID, fixture.StartSequence, fixture.UnqueuedSequence)
	assertWebhookArchiveIdle(t, ctx, platform)
	if !reflect.DeepEqual(readWebhookArchiveQueue(t, ctx, db, fixture), restored) || webhookArchiveProgress(t, ctx, db, fixture) != fixture.UnqueuedSequence {
		t.Fatal("re-enqueue did not preserve exact delivered identities and advance the dispatch watermark")
	}
}

func createWebhookArchiveRecord(t *testing.T, ctx context.Context, workItems *workitemdata.Service, owner authz.Subject, id, title string) workitembiz.Record {
	t.Helper()
	record, err := workItems.CreateWorkItem(ctx, workitembiz.Actor{Subject: owner}, id, workitembiz.CreateWorkItemInput{TypeID: "bug", Title: title}, "")
	archiveMust(t, err)
	return record
}

func leaseWebhookArchiveJob(t *testing.T, ctx context.Context, platform *openplatform.Service, fixture webhookArchiveFixture, recordID string, attempt int) openplatform.WebhookJob {
	t.Helper()
	job, err := platform.LeaseWebhookDelivery(ctx)
	archiveMust(t, err)
	if job == nil || job.TenantID != fixture.TenantID || job.SubscriptionID != fixture.SubscriptionID ||
		job.Event.ProjectID != fixture.ProjectID || job.Event.Resource.ID != recordID || job.Event.Type != "work_item.created" ||
		job.Attempt != attempt || job.EndpointURL != archiveWebhookEndpoint || job.ID == "" || job.Event.ID == "" || job.LeaseToken == "" {
		t.Fatalf("worker did not return the expected scoped delivery on attempt %d", attempt)
	}
	return *job
}

type archiveWebhookSender func(context.Context, string, string, []byte, []byte) (int, time.Duration, error)

func (send archiveWebhookSender) Send(ctx context.Context, endpoint, id string, secret, payload []byte) (int, time.Duration, error) {
	return send(ctx, endpoint, id, secret, payload)
}

func sendWebhookArchiveJob(t *testing.T, ctx context.Context, platform *openplatform.Service, key []byte, job openplatform.WebhookJob,
	message archiveWebhookMessage, secretDigest string, status int, retryAfter time.Duration,
) {
	t.Helper()
	calls := 0
	if webhookArchiveMessageFor(t, job) != message {
		t.Fatal("leased delivery or payload identity differs from the source")
	}
	sender := archiveWebhookSender(func(_ context.Context, endpoint, id string, secret, payload []byte) (int, time.Duration, error) {
		calls++
		if endpoint != archiveWebhookEndpoint || id != message.ID || webhookArchiveDigest(secret) != secretDigest ||
			webhookArchiveDigest(payload) != message.BodyDigest {
			t.Fatal("production send path supplied different delivery, payload or signing inputs")
		}
		return status, retryAfter, nil
	})
	archiveMust(t, platform.SendWebhookDelivery(ctx, sender, key, job))
	if calls != 1 {
		t.Fatal("production send path did not pass preflight and invoke the socketless sender exactly once")
	}
}

func webhookArchiveMessageFor(t *testing.T, job openplatform.WebhookJob) archiveWebhookMessage {
	t.Helper()
	payload, err := json.Marshal(job.Event)
	archiveMust(t, err)
	return archiveWebhookMessage{ID: job.ID, EventID: job.Event.ID, RecordID: job.Event.Resource.ID, BodyDigest: webhookArchiveDigest(payload)}
}

func webhookArchiveDigest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func assertWebhookArchiveIdle(t *testing.T, ctx context.Context, platform *openplatform.Service) {
	t.Helper()
	job, err := platform.LeaseWebhookDelivery(ctx)
	archiveMust(t, err)
	if job != nil {
		t.Fatal("worker leased a blocked, completed or not-yet-due delivery")
	}
}

func assertWebhookArchiveSeedState(t *testing.T, ctx context.Context, db *sql.DB, fixture webhookArchiveFixture) {
	t.Helper()
	if !reflect.DeepEqual(readWebhookArchiveQueue(t, ctx, db, fixture), fixture.Queue) || webhookArchiveProgress(t, ctx, db, fixture) != fixture.DispatchSequence {
		t.Fatal("archive snapshot changed the first three deliveries or already enqueued the fourth event")
	}
}

func assertWebhookArchiveExtraDelivery(t *testing.T, ctx context.Context, db *sql.DB, fixture webhookArchiveFixture, settled archiveWebhookQueueRow, latest archiveWebhookMessage) {
	t.Helper()
	rows := readWebhookArchiveQueue(t, ctx, db, fixture)
	assertWebhookArchiveQueuedStates(t, rows, []string{"delivered", "retrying", "delivered", "delivered"}, []int{1, 1, 2, 1})
	if !reflect.DeepEqual(rows[:2], fixture.Queue[:2]) || !reflect.DeepEqual(rows[2], settled) || rows[3].ID != latest.ID || rows[3].EventID != latest.EventID ||
		rows[3].LastStatus != http.StatusNoContent || rows[3].Position != fixture.UnqueuedOutboxPosition ||
		webhookArchiveProgress(t, ctx, db, fixture) != fixture.UnqueuedSequence {
		t.Fatal("processing the fourth event changed existing deliveries or failed to persist its receipt")
	}
}

func assertWebhookArchiveQueuedStates(t *testing.T, rows []archiveWebhookQueueRow, states []string, attempts []int) {
	t.Helper()
	if len(rows) != len(states) {
		t.Fatalf("queue contains %d deliveries, want %d", len(rows), len(states))
	}
	for i, row := range rows {
		if row.Status != states[i] || row.Attempts != attempts[i] {
			t.Fatalf("delivery %d status/attempts = %s/%d, want %s/%d", i, row.Status, row.Attempts, states[i], attempts[i])
		}
	}
}

func readWebhookArchiveQueue(t *testing.T, ctx context.Context, db *sql.DB, fixture webhookArchiveFixture) []archiveWebhookQueueRow {
	t.Helper()
	rows, err := db.QueryContext(ctx, `SELECT id,event_id,status,COALESCE(lease_token,''),encode(sha256(convert_to(payload::text,'UTF8')),'hex'),
		attempt_count,COALESCE(last_status_code,0),outbox_position,next_attempt_at,lease_expires_at,deadline_at,finished_at
		FROM event_webhook_deliveries WHERE (tenant_id,subscription_id)=($1,$2) ORDER BY outbox_position`, fixture.TenantID, fixture.SubscriptionID)
	archiveMust(t, err)
	defer rows.Close()
	var result []archiveWebhookQueueRow
	for rows.Next() {
		var item archiveWebhookQueueRow
		archiveMust(t, rows.Scan(&item.ID, &item.EventID, &item.Status, &item.LeaseToken, &item.PayloadDigest,
			&item.Attempts, &item.LastStatus, &item.Position, &item.NextAttempt, &item.LeaseExpires, &item.Deadline, &item.Finished))
		for _, date := range []*time.Time{item.NextAttempt, item.LeaseExpires, item.Deadline, item.Finished} {
			if date != nil {
				*date = date.UTC()
			}
		}
		result = append(result, item)
	}
	archiveMust(t, rows.Err())
	return result
}

func webhookArchiveProgress(t *testing.T, ctx context.Context, db *sql.DB, fixture webhookArchiveFixture) int64 {
	t.Helper()
	var position int64
	archiveMust(t, db.QueryRowContext(ctx, `SELECT position FROM event_webhook_dispatch_progress WHERE (tenant_id,subscription_id)=($1,$2)`,
		fixture.TenantID, fixture.SubscriptionID).Scan(&position))
	return position
}

func archiveExecOne(t *testing.T, ctx context.Context, db *sql.DB, statement string, args ...any) {
	t.Helper()
	result, err := db.ExecContext(ctx, statement, args...)
	archiveMust(t, err)
	count, err := result.RowsAffected()
	archiveMust(t, err)
	if count != 1 {
		t.Fatalf("expected one scoped fixture update, got %d", count)
	}
}

func writeWebhookArchiveJSON(t *testing.T, path string, value any) {
	t.Helper()
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	archiveMust(t, err)
	defer file.Close()
	archiveMust(t, json.NewEncoder(file).Encode(value))
	archiveMust(t, file.Close())
}

func readWebhookArchiveJSON(t *testing.T, path string, value any) {
	t.Helper()
	file, err := os.Open(path)
	archiveMust(t, err)
	defer file.Close()
	decoder := json.NewDecoder(io.LimitReader(file, 16<<10))
	decoder.DisallowUnknownFields()
	archiveMust(t, decoder.Decode(value))
	if decoder.Decode(new(any)) != io.EOF {
		t.Fatal("fixture file contains trailing data")
	}
}

func archiveMust(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
