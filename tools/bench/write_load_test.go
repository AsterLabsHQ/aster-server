package bench

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
)

func TestRunWriteBenchEndToEndOnPostgres(t *testing.T) {
	baseDSN := os.Getenv("ONES_TEST_DATABASE_URL")
	if baseDSN == "" {
		t.Skip("set ONES_TEST_DATABASE_URL to run PostgreSQL write load integration test")
	}

	// Public RunWriteBench must refuse ones_test.
	if _, err := RunWriteBench(context.Background(), baseDSN, WriteBenchOptions{}); !errors.Is(err, ErrWrongDatabase) {
		t.Fatalf("RunWriteBench against ONES_TEST_DATABASE_URL = %v, want ErrWrongDatabase", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	db := openSeededBenchTestSchema(t, ctx, baseDSN, tinyTestScale, 11)

	report, err := runWriteBenchOnDB(ctx, db, WriteBenchOptions{
		Duration:          2 * time.Second,
		DrainTimeout:      30 * time.Second,
		SingleWriters:     4,
		MultiWriters:      8,
		MultiProjectCount: 4,
		GitCommit:         "writetest",
	})
	if err != nil {
		t.Fatalf("runWriteBenchOnDB failed: %v", err)
	}
	if len(report.Scenarios) != 2 {
		t.Fatalf("expected 2 write scenarios, got %d", len(report.Scenarios))
	}
	for _, sc := range report.Scenarios {
		if sc.Deadlocks != 0 {
			t.Fatalf("scenario %s had %d deadlocks: %v", sc.Name, sc.Deadlocks, sc.SampleErrors)
		}
		if sc.UnexpectedErrors != 0 {
			t.Fatalf("scenario %s had %d unexpected errors: %v", sc.Name, sc.UnexpectedErrors, sc.SampleErrors)
		}
		if sc.TotalSucceeded == 0 {
			t.Fatalf("scenario %s had 0 succeeded writes", sc.Name)
		}
		if !sc.Reconciliation.Reconciled {
			t.Fatalf("scenario %s failed reconciliation: %+v", sc.Name, sc.Reconciliation)
		}
	}

	outPrefix := filepath.Join(t.TempDir(), "2026-12-02-write")
	mdPath, jsonPath, err := WriteWriteBenchReport(outPrefix, report)
	if err != nil {
		t.Fatalf("WriteWriteBenchReport failed: %v", err)
	}
	mdRaw, err := os.ReadFile(mdPath)
	if err != nil || !strings.Contains(string(mdRaw), "并发写入压测报告") || !strings.Contains(string(mdRaw), "writetest") {
		t.Fatalf("unexpected write markdown report: err=%v len=%d", err, len(mdRaw))
	}
	jsonRaw, err := os.ReadFile(jsonPath)
	if err != nil || !strings.Contains(string(jsonRaw), `"gitCommit": "writetest"`) {
		t.Fatalf("unexpected write json report: err=%v len=%d", err, len(jsonRaw))
	}
}

func checkDeliveryRetries(t *testing.T, db *sql.DB, m, other Manifest) {
	t.Helper()
	ctx := t.Context()
	exec := func(query string, args ...any) {
		t.Helper()
		res, err := db.ExecContext(ctx, query, args...)
		if err != nil {
			t.Fatal(err)
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			t.Fatalf("expected one delivery fixture change, got %d: %v", n, err)
		}
	}
	exec(`INSERT INTO event_subscriptions(tenant_id,id,project_id,installation_id,authorization_id,event_types,cursor_key,start_sequence,state,activated_at)
		SELECT tenant_id,'retry-sub',project_id,installation_id,authorization_id,ARRAY['test'],repeat('x',32)::bytea,0,'active',now()
		FROM application_project_grants WHERE tenant_id=$1 AND project_id=$2 AND installation_id=$3`,
		m.TenantID, m.LargestProjectID, m.App.Subject.InstallationID())
	exec(`INSERT INTO event_webhook_deliveries(tenant_id,subscription_id,id,event_id,event_type,outbox_position,payload,occurred_at,
		status,attempt_count,cycle_attempts,last_attempt_at,deadline_at,next_attempt_at)
		VALUES ($1,'retry-sub','retry','test-event','test',1,'{}',now(),'retrying',1,1,now(),now()+interval '1 day',now()+interval '1 hour')`, m.TenantID)
	exec(`INSERT INTO automation_runs(tenant_id,project_id,id,rule_id,rule_revision,scheduled_for,trigger_position,status,source_record_id)
		SELECT tenant_id,project_id,'retry-run',id,current_revision,now(),1,'succeeded',$3::uuid
		FROM automation_rules WHERE tenant_id=$1 AND project_id=$2 ORDER BY id LIMIT 1`, m.TenantID, m.LargestProjectID, m.DetailRecordID)
	const channel = "019b76da-a800-7afb-8cc7-19e3a0ae7721"
	exec(`INSERT INTO notification_channels(tenant_id,space_id,id,name,kind,endpoint_host,endpoint_ciphertext,enabled,created_by_member_id,updated_by_member_id)
		SELECT tenant_id,space_id,$3::uuid,'retry','feishu_bot','example.test',repeat('x',32)::bytea,true,$4,$4
		FROM projects WHERE tenant_id=$1 AND id=$2`, m.TenantID, m.LargestProjectID, channel, m.Admin.MemberID())
	exec(`INSERT INTO notification_channel_deliveries(tenant_id,project_id,run_id,record_id,space_id,channel_id,channel_kind,channel_generation,
		id,notification_template,status,attempt_count,last_attempt_at,deadline_at,next_attempt_at)
		SELECT tenant_id,$2,'retry-run',$3::uuid,space_id,id,kind,generation,'019b76da-a800-7afb-8cc7-19e3a0ae7722',
			'{}','retrying',1,now(),now()+interval '1 day',now()+interval '1 hour'
		FROM notification_channels WHERE tenant_id=$1 AND id=$4::uuid`, m.TenantID, m.LargestProjectID, m.DetailRecordID, channel)

	check := func(target Manifest, want int64) {
		t.Helper()
		_, channels, hooks, _, err := countPendingBacklog(ctx, db, target.TenantID, target.ProjectIDs)
		if err != nil || channels != want || hooks != want {
			t.Fatalf("%s: pending channel=%d webhook=%d, expected %d each: %v", target.TenantSlug, channels, hooks, want, err)
		}
	}
	check(m, 1)
	check(other, 0)
	t.Run("delivery counters share a snapshot", func(t *testing.T) {
		finishDeliveryRetries(t, db, m)
	})
	check(m, 0)
}

// Finish both retries in a single transaction while the reader waits on the
// webhook table. A mixed count can only come from reading different snapshots.
func finishDeliveryRetries(t *testing.T, db *sql.DB, m Manifest) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "LOCK TABLE event_webhook_deliveries IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	var blocker int
	if err := tx.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&blocker); err != nil {
		t.Fatal(err)
	}
	for _, update := range []string{
		`UPDATE event_webhook_deliveries SET status='delivered',next_attempt_at=NULL,finished_at=now()
			WHERE tenant_id=$1 AND subscription_id='retry-sub'`,
		`UPDATE notification_channel_deliveries SET status='delivered',next_attempt_at=NULL,finished_at=now()
			WHERE tenant_id=$1 AND run_id='retry-run'`,
	} {
		res, err := tx.ExecContext(ctx, update, m.TenantID)
		if err != nil {
			t.Fatal(err)
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			t.Fatalf("expected one delivery fixture change, got %d: %v", n, err)
		}
	}
	done := make(chan error, 1)
	go func() {
		_, channels, hooks, _, err := countPendingBacklog(ctx, db, m.TenantID, m.ProjectIDs)
		if err == nil && channels != hooks {
			err = fmt.Errorf("inconsistent backlog snapshot: channel=%d webhook=%d", channels, hooks)
		}
		done <- err
	}()
	pgfixture.WaitForBlockedStatement(t, ctx, db, blocker, "count(*)", done)
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func openSeededBenchTestSchema(t *testing.T, ctx context.Context, baseDSN string, scale Scale, seed int64) *sql.DB {
	t.Helper()
	var suffix [6]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		t.Fatal(err)
	}
	schema := "bench_write_" + hex.EncodeToString(suffix[:])

	adminDB, err := sql.Open("pgx", baseDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = adminDB.Close() })
	if _, err := adminDB.ExecContext(ctx, `CREATE SCHEMA `+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = adminDB.ExecContext(context.Background(), `DROP SCHEMA IF EXISTS `+schema+` CASCADE`)
	})

	parsed, err := url.Parse(baseDSN)
	if err != nil {
		t.Fatal(err)
	}
	q := parsed.Query()
	q.Set("search_path", schema)
	parsed.RawQuery = q.Encode()

	db, err := sql.Open("pgx", parsed.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(16)

	if err := migrateBenchDB(ctx, db); err != nil {
		t.Fatal(err)
	}
	if _, err := seedDatabase(ctx, db, SeedOptions{Scale: scale, Seed: seed, Reset: false, Verify: true}); err != nil {
		t.Fatalf("seedDatabase failed: %v", err)
	}
	return db
}
