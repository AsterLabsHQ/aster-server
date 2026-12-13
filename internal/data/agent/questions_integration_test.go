package agent

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	agentbiz "github.com/AsterLabsHQ/aster-server/internal/biz/agent"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	notificationtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/notification"
)

func TestDelegationRecheckedAtWrite(t *testing.T) {
	db, s, cmd, r, x := runningReportFixture(t)
	ctx := t.Context()
	principal, err := s.ResolveRunToken(ctx, "demo", x.Token)
	if err != nil {
		t.Fatal(err)
	}
	ask := func(token string) error {
		_, err := s.Ask(ctx, principal, token, uuid.NewString(), r.ProjectID, r.ID, agentbiz.AskInput{Question: "继续吗？"})
		return err
	}
	// HTTP authenticated the original token. Rotate before the command opens
	// its own transaction. The same attempt and subject cannot replace proof.
	cmd.IdempotencyKey = uuid.NewString()
	y, err := s.RotateRunToken(ctx, cmd, x.AttemptRef, agentbiz.RotateTokenInput{ExpectedTokenEpoch: x.TokenEpoch})
	if err != nil {
		t.Fatal(err)
	}
	requireRuntimeError(t, ask(x.Token), 401, errs.CodeUnauthenticated)
	requireRunState(t, s, r, "running", "", 1)
	requireDelegation(t, s, y.Token, r, x.AttemptRef)
	execRuntimeSQL(t, db, `UPDATE project_members SET role='viewer'
		WHERE tenant_id='demo' AND project_id=$1 AND member_id='producer'`, r.ProjectID)
	requireRuntimeError(t, ask(y.Token), 401, errs.CodeUnauthenticated)
	requireRunState(t, s, r, "cancelled", "access_revoked", 1)
	var n int
	if err = db.QueryRowContext(ctx, `SELECT count(*) FROM agent_questions`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("unauthorized question: %d %v", n, err)
	}
}

func TestQuestionRollbackResumeAndPrivacy(t *testing.T) {
	db, s, cmd, r, x := runningReportFixture(t)
	ctx := t.Context()
	principal, err := s.ResolveRunToken(ctx, "demo", x.Token)
	if err != nil {
		t.Fatal(err)
	}
	notifyErr := errors.New("inbox unavailable")
	broken := s.WithNotifications(notificationtx.Writer{NotifyAgentRun: func(context.Context, *sql.Tx, string, string, string, int64, string) error { return notifyErr }})
	in := agentbiz.AskInput{Question: "日景还是夜景？"}
	if _, err = broken.Ask(ctx, principal, x.Token, "ask", r.ProjectID, r.ID, in); !errors.Is(err, notifyErr) {
		t.Fatalf("notify: %v", err)
	}
	requireRunState(t, s, r, "running", "", 1)
	requireDelegation(t, s, x.Token, r, x.AttemptRef)
	q, err := s.Ask(ctx, principal, x.Token, "ask", r.ProjectID, r.ID, in)
	if err != nil || q.QuestionSeq != 4 || !q.Stop || q.Status != "waiting_input" {
		t.Fatalf("question %+v %v", q, err)
	}
	requireInvalidRunToken(t, s, "demo", x.Token)
	requireRetired(t, db, r)
	human := manualRunCommand(t, "demo", "producer")
	other := manualRunCommand(t, "demo", "zhou")
	answer := agentbiz.ActionInput{QuestionSeq: q.QuestionSeq, ExpectedRevision: q.Revision, Answer: "夜景"}
	if _, err = s.ActOnRun(ctx, other, r.ProjectID, r.ID, "answer", answer); err == nil {
		t.Fatal("other member answered")
	}
	a, err := s.ActOnRun(ctx, human, r.ProjectID, r.ID, "answer", answer)
	if err != nil || a.Status != "queued" || a.AnswerSeq != 6 {
		t.Fatalf("answer %+v %v", a, err)
	}
	if got, err := s.ActOnRun(ctx, human, r.ProjectID, r.ID, "answer", answer); err != nil || got != a {
		t.Fatalf("replay: %+v %v", got, err)
	}
	human.IdempotencyKey = uuid.NewString()
	_, err = s.ActOnRun(ctx, human, r.ProjectID, r.ID, "answer", answer)
	requireRuntimeError(t, err, 409, "question_closed")
	page, err := s.Activities(ctx, other.Subject, r.ProjectID, r.ID, 0, 10)
	if err != nil || len(page.Items) != 7 {
		t.Fatalf("other activity view: %v", err)
	}
	for _, i := range page.Items {
		if i.Answer != "" || i.Question != "" {
			t.Fatal("leaked private dialogue")
		}
	}
	cmd.IdempotencyKey = uuid.NewString()
	if c, err := s.Claim(ctx, cmd, agentbiz.ClaimInput{ClaimKey: cmd.IdempotencyKey}); err != nil || c != nil {
		t.Fatalf("restarted without proof of exit: %+v %v", c, err)
	}
	if _, err = s.Stopped(ctx, cmd, x.AttemptRef, agentbiz.StoppedInput{}); err != nil {
		t.Fatal(err)
	}
	c := claimForTest(t, s, cmd)
	if c.RunID != r.ID || c.Attempt != 2 || c.Resume == nil || *c.Resume != (agentbiz.ResumeInfo{QuestionSeq: 4, AnswerSeq: 6}) {
		t.Fatalf("unsafe claim: %+v", c.Resume)
	}
	y, err := s.Start(ctx, cmd, c.AttemptRef, agentbiz.StartInput{ConfigDigest: c.ConfigDigest})
	if err != nil || y.Resume == nil || y.Resume.Answer != answer.Answer || y.Resume.Question != in.Question {
		t.Fatalf("missing resume: %v", err)
	}
	if _, err = s.Ask(ctx, principal, y.Token, "wrong-attempt", r.ProjectID, r.ID, in); err == nil {
		t.Fatal("old principal used the next attempt")
	}
	requireDelegation(t, s, y.Token, r, c.AttemptRef)
}

func TestControlRequiresStopProof(t *testing.T) {
	db, s, cmd, r, x := runningReportFixture(t)
	ctx := t.Context()
	owner := manualRunCommand(t, "demo", "producer")
	suspended, err := s.ActOnRun(ctx, owner, r.ProjectID, r.ID, "suspend", agentbiz.ActionInput{ExpectedRevision: 3})
	if err != nil || suspended.Status != "suspended" {
		t.Fatalf("suspend: %+v %v", suspended, err)
	}
	requireInvalidRunToken(t, s, "demo", x.Token)
	_, err = s.ActOnRun(ctx, owner, r.ProjectID, r.ID, "resume", agentbiz.ActionInput{ExpectedRevision: 4})
	requireRuntimeError(t, err, 409, "cleanup_required")
	proof := agentbiz.ActionInput{ExpectedRevision: 4, Attempt: 1, Reason: "已核查进程和目录"}
	execRuntimeSQL(t, db, `UPDATE project_members SET role='admin' WHERE tenant_id='demo' AND member_id='producer' AND project_id=$1`, r.ProjectID)
	if _, err = s.ActOnRun(ctx, owner, r.ProjectID, r.ID, "confirm-stopped", proof); err != nil {
		t.Fatal(err)
	}
	got, err := s.ActOnRun(ctx, owner, r.ProjectID, r.ID, "resume", agentbiz.ActionInput{ExpectedRevision: 4})
	if err != nil || got.Status != "queued" {
		t.Fatalf("resume: %+v %v", got, err)
	}
	if claimForTest(t, s, cmd).Attempt != 2 {
		t.Fatal("missing successor")
	}
}

func TestPendingQuestionSurvivesSuspensionAndExpiresOnce(t *testing.T) {
	db, s, cmd, r, x := runningReportFixture(t)
	ctx := t.Context()
	var notices []string
	s = s.WithNotifications(notificationtx.Writer{NotifyAgentRun: func(_ context.Context, _ *sql.Tx, _, _, _ string, _ int64, status string) error {
		notices = append(notices, status)
		return nil
	}})
	subject, err := s.ResolveRunToken(ctx, "demo", x.Token)
	if err != nil {
		t.Fatal(err)
	}
	q, err := s.Ask(ctx, subject, x.Token, "ask", r.ProjectID, r.ID, agentbiz.AskInput{Question: "确认？"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Stopped(ctx, cmd, x.AttemptRef, agentbiz.StoppedInput{}); err != nil {
		t.Fatal(err)
	}
	owner := manualRunCommand(t, "demo", "producer")
	pause, err := s.ActOnRun(ctx, owner, r.ProjectID, r.ID, "suspend", agentbiz.ActionInput{ExpectedRevision: q.Revision})
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.ActOnRun(ctx, owner, r.ProjectID, r.ID, "resume", agentbiz.ActionInput{ExpectedRevision: pause.Revision})
	if err != nil || got.Status != "waiting_input" || got.QuestionSeq != q.QuestionSeq {
		t.Fatalf("resume lost the open question: %+v %v", got, err)
	}
	execRuntimeSQL(t, db, `UPDATE agent_runs SET created_at=now()-interval '2 hours',
		deadline_at=now()-interval '1 hour' WHERE id=$1`, r.ID)
	requireCleanup(t, s, 1)
	requireCleanup(t, s, 0)
	_, err = s.ActOnRun(ctx, owner, r.ProjectID, r.ID, "answer", agentbiz.ActionInput{QuestionSeq: q.QuestionSeq, ExpectedRevision: got.Revision, Answer: "迟到的回答"})
	requireRuntimeError(t, err, 409, "question_closed")
	final, err := s.Run(ctx, owner.Subject, r.ProjectID, r.ID)
	if err != nil || final.Status != "failed" || final.Reason != "deadline_exceeded" ||
		len(notices) != 2 || notices[0] != "waiting_input" || notices[1] != "failed" {
		t.Fatalf("unexpected timeout: %s, %v, %v", final.Status, notices, err)
	}
}

func TestRuntimePolicyControlsAdmission(t *testing.T) {
	db, s, cmd, _ := newControlFixture(t)
	execRuntimeSQL(t, db, `UPDATE agent_runtimes SET last_seen_at=clock_timestamp()-interval '20 seconds' WHERE tenant_id='demo'`)
	short := s.WithRuntimePolicy(RuntimePolicy{OfflineAfter: 10 * time.Second, PollRetrySeconds: 17})
	if short.PollRetrySeconds() != 17 || short.heartbeatSeconds() != 3 {
		t.Fatal("ignoring retry policy")
	}
	_, err := short.Claim(t.Context(), cmd, agentbiz.ClaimInput{ClaimKey: cmd.IdempotencyKey})
	requireRuntimeError(t, err, 409, "runtime_offline")
	execRuntimeSQL(t, db, `UPDATE agent_runtimes SET last_seen_at=clock_timestamp()-interval '65 seconds' WHERE tenant_id='demo'`)
	claimForTest(t, s.WithRuntimePolicy(RuntimePolicy{OfflineAfter: 2 * time.Minute}), cmd)
}
