package store_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/identityfixture"
)

func TestConcurrentTenantMemberOnboardingOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	db := openProjectModelTestDBWithTracer(t, ctx, tenantOnboardingPIDTracer{})
	repo := store.New(db)
	leader := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	follower := otherTenantAdmin(t, db)
	const issuer, subject = "https://identity.example.test/parallel-onboarding", "shared-new-subject"
	const leaderName, followerName = "First onboarding name", "Second onboarding name"

	raceCtx, cancelRace := context.WithTimeout(ctx, 15*time.Second)
	defer cancelRace()
	barrier, err := db.BeginTx(raceCtx, nil)
	must(t, err)
	defer barrier.Rollback()
	var barrierPID int32
	must(t, barrier.QueryRowContext(raceCtx, `SELECT pg_backend_pid()`).Scan(&barrierPID))
	// Identity lookups can proceed, but binding inserts must wait for the test.
	_, err = barrier.ExecContext(raceCtx, `LOCK TABLE member_oidc_identities IN SHARE MODE`)
	must(t, err)

	type outcome struct {
		member identityfixture.TenantMember
		err    error
	}
	type onboarding struct {
		pid    int32
		result <-chan outcome
	}
	start := func(actor store.Principal, name string) onboarding {
		t.Helper()
		pids := make(chan int32, 1)
		results := make(chan outcome, 1)
		go func() {
			requestCtx := context.WithValue(raceCtx, tenantOnboardingPIDKey{}, pids)
			member, err := identityServiceForTest(repo).CreateTenantMember(requestCtx, identitySubjectForTest(actor), actor.RequestID, identityfixture.CreateTenantMemberInput{
				Kind: identityfixture.MemberKindHuman, Name: name, Issuer: issuer, Subject: subject,
			})
			results <- outcome{member, err}
		}()
		select {
		case pid := <-pids:
			return onboarding{pid, results}
		case result := <-results:
			t.Fatalf("onboarding in %q finished before a backend was observed: %v", actor.TenantID, result.err)
		case <-raceCtx.Done():
			t.Fatalf("onboarding in %q did not start: %v", actor.TenantID, raceCtx.Err())
		}
		return onboarding{}
	}
	waitForBlock := func(write onboarding, blockers ...int32) {
		t.Helper()
		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()
		for {
			var blocked bool
			must(t, db.QueryRowContext(raceCtx, `SELECT pg_blocking_pids($1) && $2::int[]`, write.pid, blockers).Scan(&blocked))
			if blocked {
				return
			}
			select {
			case result := <-write.result:
				t.Fatalf("backend %d finished before reaching its expected lock: %v", write.pid, result.err)
			case <-raceCtx.Done():
				t.Fatalf("backend %d did not wait on the expected lock: %v", write.pid, raceCtx.Err())
			case <-ticker.C:
			}
		}
	}
	readOutcome := func(write onboarding) identityfixture.TenantMember {
		t.Helper()
		select {
		case result := <-write.result:
			must(t, result.err)
			return result.member
		case <-raceCtx.Done():
			t.Fatalf("backend %d did not finish after the barrier opened: %v", write.pid, raceCtx.Err())
		}
		return identityfixture.TenantMember{}
	}

	first := start(leader, leaderName)
	waitForBlock(first, barrierPID)
	second := start(follower, followerName)
	// Without identity serialization the second insert also reaches the table
	// barrier. With serialization it waits on the first onboarding transaction.
	waitForBlock(second, barrierPID, first.pid)
	must(t, barrier.Commit())
	firstMember, secondMember := readOutcome(first), readOutcome(second)
	if firstMember.TenantID != leader.TenantID || secondMember.TenantID != follower.TenantID ||
		firstMember.ID == secondMember.ID || !firstMember.Active || !secondMember.Active ||
		firstMember.TenantAdmin || secondMember.TenantAdmin ||
		firstMember.Name != leaderName || secondMember.Name != leaderName {
		t.Fatalf("onboarding did not create independent memberships with the original profile: %+v and %+v", firstMember, secondMember)
	}
	_, err = identityServiceForTest(repo).CreateTenantMember(ctx, identitySubjectForTest(follower), follower.RequestID, identityfixture.CreateTenantMemberInput{Kind: identityfixture.MemberKindHuman, Name: followerName, Issuer: issuer, Subject: subject})
	requireDomainError(t, err, http.StatusConflict, "tenant_member_already_exists")

	var accounts, bindings, memberships, matchingMemberships int
	must(t, db.QueryRowContext(ctx, `WITH binding AS (
		SELECT user_id FROM member_oidc_identities WHERE (issuer,subject)=($1,$2)
	), memberships AS (
		SELECT tenant_id,id FROM tenant_members WHERE user_id IN (SELECT user_id FROM binding)
	)
	SELECT (SELECT count(*) FROM users WHERE name IN ($3,$4)),
		(SELECT count(*) FROM binding),
		(SELECT count(*) FROM memberships),
		(SELECT count(*) FROM memberships WHERE (tenant_id,id) IN (($5,$6),($7,$8)))`,
		issuer, subject, leaderName, followerName,
		leader.TenantID, firstMember.ID, follower.TenantID, secondMember.ID).
		Scan(&accounts, &bindings, &memberships, &matchingMemberships))
	if accounts != 1 || bindings != 1 || memberships != 2 || matchingMemberships != 2 {
		t.Fatalf("unexpected onboarding rows: accounts=%d bindings=%d memberships=%d expected memberships=%d",
			accounts, bindings, memberships, matchingMemberships)
	}
}

func TestPasswordSetupWaitsForConcurrentTenantAttachmentOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	db := openProjectModelTestDBWithTracer(t, ctx, tenantOnboardingPIDTracer{})
	repo := store.New(db)
	local := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	foreign := otherTenantAdmin(t, db)
	input := identityfixture.CreateTenantMemberInput{Kind: identityfixture.MemberKindHuman, Name: "Shared person", Login: "shared.person",
		Issuer: "https://identity.example.test/parallel-password-setup", Subject: "existing-account"}
	member, err := identityServiceForTest(repo).CreateTenantMember(ctx, identitySubjectForTest(local), local.RequestID, input)
	must(t, err)
	setup, err := identityServiceForTest(repo).IssuePasswordSetup(ctx, identitySubjectForTest(local), member.ID)
	must(t, err)
	input.Login = ""

	raceCtx, cancelRace := context.WithTimeout(ctx, 15*time.Second)
	defer cancelRace()
	barrier, err := db.BeginTx(raceCtx, nil)
	must(t, err)
	defer barrier.Rollback()
	var barrierPID int32
	must(t, barrier.QueryRowContext(raceCtx, `SELECT pg_backend_pid()`).Scan(&barrierPID))
	// Stop the new membership just before its transaction can commit.
	_, err = barrier.ExecContext(raceCtx, `LOCK TABLE tenant_member_audit_events IN SHARE MODE`)
	must(t, err)

	start := func(run func(context.Context) error) (int32, <-chan error) {
		t.Helper()
		pids, result := make(chan int32, 1), make(chan error, 1)
		go func() { result <- run(context.WithValue(raceCtx, tenantOnboardingPIDKey{}, pids)) }()
		select {
		case pid := <-pids:
			return pid, result
		case <-raceCtx.Done():
			t.Fatalf("the request did not reach PostgreSQL: %v", raceCtx.Err())
		}
		return 0, nil
	}
	waitUntilBlocked := func(pid, blocker int32, result <-chan error) {
		t.Helper()
		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()
		for {
			var waiting bool
			must(t, db.QueryRowContext(raceCtx, `SELECT $2 = ANY(pg_blocking_pids($1))`, pid, blocker).Scan(&waiting))
			if waiting {
				return
			}
			select {
			case err := <-result:
				t.Fatalf("request finished before waiting on backend %d: %v", blocker, err)
			case <-raceCtx.Done():
				t.Fatalf("request did not wait on backend %d: %v", blocker, raceCtx.Err())
			case <-ticker.C:
			}
		}
	}
	onboardingPID, onboarded := start(func(requestCtx context.Context) error {
		_, err := identityServiceForTest(repo).CreateTenantMember(requestCtx, identitySubjectForTest(foreign), foreign.RequestID, input)
		return err
	})
	waitUntilBlocked(onboardingPID, barrierPID, onboarded)
	redemptionPID, redeemed := start(func(requestCtx context.Context) error {
		_, err := identityServiceForTest(repo).CompletePasswordSetup(requestCtx, setup.Token, "a sufficiently long password")
		return err
	})
	waitUntilBlocked(redemptionPID, onboardingPID, redeemed)
	must(t, barrier.Commit())
	select {
	case err := <-onboarded:
		must(t, err)
	case <-raceCtx.Done():
		t.Fatal(raceCtx.Err())
	}
	select {
	case err := <-redeemed:
		requireDomainError(t, err, http.StatusNotFound, "invalid_password_setup")
	case <-raceCtx.Done():
		t.Fatal(raceCtx.Err())
	}
}

type tenantOnboardingPIDKey struct{}
type tenantOnboardingPIDTracer struct{}

func (tenantOnboardingPIDTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	if pids, ok := ctx.Value(tenantOnboardingPIDKey{}).(chan int32); ok {
		select {
		case pids <- int32(conn.PgConn().PID()):
		default:
		}
	}
	return ctx
}

func (tenantOnboardingPIDTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}
