package agent

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	agentbiz "github.com/AsterLabsHQ/aster-server/internal/biz/agent"
	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	"github.com/AsterLabsHQ/aster-server/internal/biz/id"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
)

func TestMain(m *testing.M) {
	os.Exit(pgfixture.Run(m))
}

func newAdminFixture(t *testing.T) (*sql.DB, agentbiz.Command) {
	t.Helper()
	db := pgfixture.Open(t, t.Context())
	return db, seedRuntimeAdmin(t, db, "test-org")
}

func seedRuntimeAdmin(t *testing.T, db *sql.DB, tenantID string) agentbiz.Command {
	t.Helper()
	userID, err := id.NewString()
	if err != nil {
		t.Fatal(err)
	}
	const memberID = "test-admin"
	execRuntimeSQL(t, db, `INSERT INTO tenants (id, slug, name) VALUES ($1,$1,$1)`, tenantID)
	execRuntimeSQL(t, db, `INSERT INTO users (id,name) VALUES ($1,$2)`, userID, memberID)
	execRuntimeSQL(t, db, `INSERT INTO tenant_members (tenant_id,id,user_id,name) VALUES ($1,$2,$3,$2)`, tenantID, memberID, userID)
	execRuntimeSQL(t, db, `INSERT INTO tenant_admins (tenant_id,member_id,role) VALUES ($1,$2,'admin')`, tenantID, memberID)
	subject, err := authz.NewMemberSubject(tenantID, memberID)
	if err != nil {
		t.Fatal(err)
	}
	return agentbiz.Command{Subject: subject, RequestID: "agent-request", IdempotencyKey: "agent-issue"}
}

func execRuntimeSQL(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.ExecContext(t.Context(), query, args...); err != nil {
		t.Fatal(err)
	}
}

func requireRuntimeError(t *testing.T, err error, status int, code string) *errs.Error {
	t.Helper()
	public, ok := errs.As(err)
	if !ok || public.Status != status || public.Code != code {
		t.Fatalf("got %v, want HTTP %d %s", err, status, code)
	}
	return public
}

func requireSecretReplay(t *testing.T, got agentbiz.IssuedRuntime, err error, want agentbiz.Result) {
	t.Helper()
	public := requireRuntimeError(t, err, 409, "secret_already_issued")
	if got != (agentbiz.IssuedRuntime{}) || !reflect.DeepEqual(public.Details, want) {
		t.Fatal("replay must return only the original non-secret result as error details")
	}
}

func requireRuntimeAuth(t *testing.T, service *Service, tenantID, token string, want agentbiz.Result) {
	t.Helper()
	subject, epoch, err := service.ResolveRuntimeToken(t.Context(), tenantID, token)
	if want.ID == "" {
		requireRuntimeError(t, err, 401, errs.CodeUnauthenticated)
		if subject != (authz.Subject{}) || epoch != 0 {
			t.Fatal("invalid token returned a subject or epoch")
		}
		return
	}
	if err != nil || !subject.MatchesCredential(authz.CredentialAgentRuntime) || subject.MemberID() != "" ||
		subject.RuntimeID() != want.ID || subject.TenantID() != tenantID || epoch != want.KeyEpoch {
		t.Fatalf("expected runtime subject for epoch %d, got %v, %d, %v", want.KeyEpoch, subject, epoch, err)
	}
}

func TestRuntimeLifecycle(t *testing.T) {
	ctx := t.Context()
	db, cmd := newAdminFixture(t)
	service := NewService(platformdb.NewTxManager(db))
	tenantID := cmd.Subject.TenantID()
	input := agentbiz.IssueInput{Name: "镜头拆解机"}
	first, err := service.IssueRuntime(ctx, cmd, input)
	if err != nil || !id.IsValidUUIDv7(first.ID) || first.Revision != 1 || first.KeyEpoch != 1 ||
		first.Digest != "" || first.ExpiresAt == nil || first.RevokedAt != nil {
		t.Fatalf("unexpected initial metadata, err %v", err)
	}
	requireRuntimeAuth(t, service, tenantID, first.Token, first.Result)
	otherToken, _ := newRuntimeToken(first.ID)
	requireRuntimeAuth(t, service, tenantID, otherToken, agentbiz.Result{})
	unknownID, err := id.NewString()
	if err != nil {
		t.Fatal(err)
	}
	unknownToken, _ := newRuntimeToken(unknownID)
	requireRuntimeAuth(t, service, tenantID, unknownToken, agentbiz.Result{})
	var stored []byte
	var expiresInThirtyDays bool
	if err := db.QueryRowContext(ctx, `SELECT key_digest, expires_at - clock_timestamp() BETWEEN interval '719 hours' AND interval '720 hours'
		FROM agent_runtimes WHERE tenant_id=$1 AND id=$2`, tenantID, first.ID).Scan(&stored, &expiresInThirtyDays); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte(first.Token))
	if !bytes.Equal(stored, digest[:]) || !expiresInThirtyDays {
		t.Fatal("credential digest or database expiry is wrong")
	}
	replayed, err := service.IssueRuntime(ctx, cmd, input)
	requireSecretReplay(t, replayed, err, first.Result)
	_, err = service.IssueRuntime(ctx, cmd, agentbiz.IssueInput{Name: "另一台机器"})
	requireRuntimeError(t, err, 409, "idempotency_conflict")

	execRuntimeSQL(t, db, `UPDATE agent_runtimes SET instance_id=id, last_seen_at=clock_timestamp(), capabilities='{"profile":"test"}'
		WHERE tenant_id=$1 AND id=$2`, tenantID, first.ID)
	rotate := cmd
	rotate.IdempotencyKey = "rotate"
	second, err := service.RotateRuntime(ctx, rotate, first.ID, first.Revision)
	if err != nil || second.ID != first.ID || second.Token == first.Token || second.Revision != 2 || second.KeyEpoch != 2 {
		t.Fatalf("unexpected rotation, err %v", err)
	}
	requireRuntimeAuth(t, service, tenantID, first.Token, agentbiz.Result{})
	requireRuntimeAuth(t, service, tenantID, second.Token, second.Result)
	var disconnected bool
	if err := db.QueryRowContext(ctx, `SELECT instance_id IS NULL AND last_seen_at IS NULL AND capabilities='{}'::jsonb
		FROM agent_runtimes WHERE tenant_id=$1 AND id=$2`, tenantID, first.ID).Scan(&disconnected); err != nil || !disconnected {
		t.Fatalf("old instance remained bound, err %v", err)
	}
	replayed, err = service.RotateRuntime(ctx, rotate, first.ID, first.Revision)
	requireSecretReplay(t, replayed, err, second.Result)
	_, err = service.RotateRuntime(ctx, rotate, first.ID, second.Revision)
	requireRuntimeError(t, err, 409, "idempotency_conflict")
	_, err = service.RevokeRuntime(ctx, cmd, first.ID, first.Revision)
	requireRuntimeError(t, err, 409, "revision_conflict")

	revoke := cmd
	revoke.IdempotencyKey = "revoke"
	revoked, err := service.RevokeRuntime(ctx, revoke, first.ID, second.Revision)
	if err != nil || revoked.Revision != 3 || revoked.KeyEpoch != 3 || revoked.RevokedAt == nil {
		t.Fatalf("unexpected revocation, err %v", err)
	}
	requireRuntimeAuth(t, service, tenantID, second.Token, agentbiz.Result{})
	again, err := service.RevokeRuntime(ctx, revoke, first.ID, second.Revision)
	if err != nil || !reflect.DeepEqual(again, revoked) {
		t.Fatalf("revoke replay changed metadata, err %v", err)
	}
	again, err = service.RevokeRuntime(ctx, cmd, first.ID, revoked.Revision)
	if err != nil || !reflect.DeepEqual(again, revoked) {
		t.Fatalf("repeated revocation changed metadata, err %v", err)
	}
	_, err = service.RotateRuntime(ctx, cmd, first.ID, revoked.Revision)
	requireRuntimeError(t, err, 409, "agent_runtime_revoked")
	replayed, err = service.IssueRuntime(ctx, cmd, input)
	requireSecretReplay(t, replayed, err, first.Result)

	item, err := service.Runtime(ctx, cmd.Subject, first.ID)
	if err != nil || item.Name != input.Name || item.RevokedAt == nil || !item.RevokedAt.Equal(*revoked.RevokedAt) ||
		item.Revision != revoked.Revision || item.KeyEpoch != revoked.KeyEpoch {
		t.Fatalf("metadata did not reflect revocation, err %v", err)
	}
	all, err := service.ListRuntimes(ctx, cmd.Subject)
	if err != nil || len(all) != 1 || !reflect.DeepEqual(all[0], item) {
		t.Fatalf("unexpected runtime list, err %v", err)
	}
	metadata, err := json.Marshal(all)
	if err != nil {
		t.Fatal(err)
	}
	var receipts, audits string
	if err := db.QueryRowContext(ctx, `SELECT (SELECT json_agg(r)::text FROM agent_receipts r WHERE tenant_id=$1),
		(SELECT json_agg(a)::text FROM agent_audits a WHERE tenant_id=$1)`, tenantID).Scan(&receipts, &audits); err != nil {
		t.Fatal(err)
	}
	visible := receipts + audits + string(metadata)
	for _, raw := range []string{first.Token, second.Token} {
		_, secret, _ := strings.Cut(raw, ".")
		digest := sha256.Sum256([]byte(raw))
		if strings.Contains(visible, secret) || strings.Contains(visible, hex.EncodeToString(digest[:])) {
			t.Fatal("secret or digest leaked into an audit, receipt or metadata")
		}
	}
}

func TestRuntimeTenantIsolationExpiryAndReplayAuthorization(t *testing.T) {
	ctx := t.Context()
	db, cmd := newAdminFixture(t)
	other := seedRuntimeAdmin(t, db, "other-org")
	service := NewService(platformdb.NewTxManager(db))
	input := agentbiz.IssueInput{Name: "worker"}
	issued, err := service.IssueRuntime(ctx, cmd, input)
	if err != nil {
		t.Fatal(err)
	}
	requireRuntimeAuth(t, service, other.Subject.TenantID(), issued.Token, agentbiz.Result{})
	_, err = service.Runtime(ctx, other.Subject, issued.ID)
	requireRuntimeError(t, err, 404, "agent_runtime_not_found")
	_, err = service.RotateRuntime(ctx, other, issued.ID, issued.Revision)
	requireRuntimeError(t, err, 404, "agent_runtime_not_found")
	_, err = service.RevokeRuntime(ctx, other, issued.ID, issued.Revision)
	requireRuntimeError(t, err, 404, "agent_runtime_not_found")
	if all, err := service.ListRuntimes(ctx, other.Subject); err != nil || all == nil || len(all) != 0 {
		t.Fatalf("expected empty list in second tenant, err %v", err)
	}
	tenantID := cmd.Subject.TenantID()
	requireRuntimeAuth(t, service, tenantID, issued.Token, issued.Result)
	execRuntimeSQL(t, db, `UPDATE agent_runtimes SET expires_at=clock_timestamp() WHERE tenant_id=$1 AND id=$2`, tenantID, issued.ID)
	requireRuntimeAuth(t, service, tenantID, issued.Token, agentbiz.Result{})
	rotated, err := service.RotateRuntime(ctx, cmd, issued.ID, issued.Revision)
	if err != nil {
		t.Fatal(err)
	}
	requireRuntimeAuth(t, service, tenantID, rotated.Token, rotated.Result)
	execRuntimeSQL(t, db, `DELETE FROM tenant_admins WHERE tenant_id=$1 AND member_id=$2`, tenantID, cmd.Subject.MemberID())
	_, err = service.IssueRuntime(ctx, cmd, input)
	requireRuntimeError(t, err, 403, errs.CodeTenantAdminRequired)
	_, err = service.ListRuntimes(ctx, cmd.Subject)
	requireRuntimeError(t, err, 403, errs.CodeTenantAdminRequired)
}

func TestRuntimeConcurrentWriters(t *testing.T) {
	ctx := t.Context()
	db, cmd := newAdminFixture(t)
	service := NewService(platformdb.NewTxManager(db))
	type outcome struct {
		issued agentbiz.IssuedRuntime
		err    error
	}
	runPair := func(operation func(int) (agentbiz.IssuedRuntime, error)) (outcome, outcome) {
		start := make(chan struct{})
		results := make(chan outcome, 2)
		for i := range 2 {
			go func() {
				<-start
				result, err := operation(i)
				results <- outcome{result, err}
			}()
		}
		close(start)
		a, b := <-results, <-results
		if a.err != nil {
			a, b = b, a
		}
		if a.err != nil || a.issued.Token == "" || b.issued.Token != "" {
			t.Fatalf("expected exactly one successful writer, errors %v %v", a.err, b.err)
		}
		return a, b
	}
	created, replay := runPair(func(int) (agentbiz.IssuedRuntime, error) {
		return service.IssueRuntime(ctx, cmd, agentbiz.IssueInput{Name: "worker"})
	})
	requireSecretReplay(t, replay.issued, replay.err, created.issued.Result)
	rotated, stale := runPair(func(i int) (agentbiz.IssuedRuntime, error) {
		rotate := cmd
		rotate.IdempotencyKey = []string{"rotate-one", "rotate-two"}[i]
		return service.RotateRuntime(ctx, rotate, created.issued.ID, created.issued.Revision)
	})
	requireRuntimeError(t, stale.err, 409, "revision_conflict")
	requireRuntimeAuth(t, service, cmd.Subject.TenantID(), created.issued.Token, agentbiz.Result{})
	requireRuntimeAuth(t, service, cmd.Subject.TenantID(), rotated.issued.Token, rotated.issued.Result)
	var receipts, audits int
	if err := db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM agent_receipts WHERE tenant_id=$1),
		(SELECT count(*) FROM agent_audits WHERE tenant_id=$1)`, cmd.Subject.TenantID()).Scan(&receipts, &audits); err != nil ||
		receipts != 2 || audits != 2 {
		t.Fatalf("expected one receipt and audit per change, got %d %d, err %v", receipts, audits, err)
	}
}
