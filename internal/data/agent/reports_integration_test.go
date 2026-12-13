package agent

import (
	"database/sql"
	"strings"
	"testing"

	"github.com/google/uuid"

	agentbiz "github.com/AsterLabsHQ/aster-server/internal/biz/agent"
)

func runningReportFixture(t *testing.T) (*sql.DB, *Service, agentbiz.RuntimeCommand, agentbiz.Run, agentbiz.Execution) {
	t.Helper()
	db, s, cmd, r := newControlFixture(t)
	c := claimForTest(t, s, cmd)
	x, err := s.Start(t.Context(), cmd, c.AttemptRef, agentbiz.StartInput{ConfigDigest: c.ConfigDigest})
	if err != nil {
		t.Fatal(err)
	}
	cmd.IdempotencyKey = uuid.NewString()
	return db, s, cmd, r, x
}

func TestReportActivitiesAndFinish(t *testing.T) {
	db, s, cmd, r, x := runningReportFixture(t)
	ctx, ref := t.Context(), x.AttemptRef
	_, err := s.Stopped(ctx, cmd, ref, agentbiz.StoppedInput{})
	requireRuntimeError(t, err, 409, "still_running")
	for _, bad := range []agentbiz.ActivityInput{{Kind: "state", Summary: "completed"}, {Kind: "plan", Summary: x.Token}, {Kind: "error", Summary: strings.Repeat("x", 8193)}} {
		_, err := s.ReportActivities(ctx, cmd, ref, agentbiz.ActivitiesInput{Items: []agentbiz.ActivityInput{bad}})
		requireRuntimeError(t, err, 422, "invalid_activity")
	}
	_, err = s.ReportActivities(ctx, cmd, ref, agentbiz.ActivitiesInput{Items: make([]agentbiz.ActivityInput, 51)})
	requireRuntimeError(t, err, 413, "batch_too_large")
	batch := agentbiz.ActivitiesInput{Items: []agentbiz.ActivityInput{{Kind: "plan", Summary: "列出检查步骤"}, {Kind: "tool", Summary: "读取记录"}, {Kind: "progress", Summary: "检查完成"}, {Kind: "error", Summary: "参考图缺失"}}}
	for range 2 {
		got, err := s.ReportActivities(ctx, cmd, ref, batch)
		if err != nil || got.FirstSeq != 4 || got.LastSeq != 7 {
			t.Fatalf("activity receipt: %+v %v", got, err)
		}
	}
	batch.Items[1].Summary = "冲突"
	_, err = s.ReportActivities(ctx, cmd, ref, batch)
	requireRuntimeError(t, err, 409, "idempotency_conflict")
	wrong := cmd
	wrong.InstanceID = uuid.NewString()
	_, err = s.ReportActivities(ctx, wrong, ref, batch)
	requireRuntimeError(t, err, 409, "instance_mismatch")

	in := agentbiz.FinishInput{Status: "completed", Summary: "已完成核对", Usage: &agentbiz.UsageInput{SampleNo: 4, InputTokens: 37}}
	for range 2 {
		out, err := s.Finish(ctx, cmd, ref, in)
		if err != nil || out.Status != "completed" || out.ResultSeq != 8 || !out.Stop {
			t.Fatalf("finish: %+v %v", out, err)
		}
	}
	in.Status = "failed"
	_, err = s.Finish(ctx, cmd, ref, in)
	requireRuntimeError(t, err, 409, "idempotency_conflict")
	cmd.IdempotencyKey = uuid.NewString()
	_, err = s.Finish(ctx, cmd, ref, in)
	requireRuntimeError(t, err, 409, "outcome_conflict")
	requireRetired(t, db, r)
	requireInvalidRunToken(t, s, "demo", x.Token)
	for range 2 {
		if _, err = s.Stopped(ctx, cmd, ref, agentbiz.StoppedInput{}); err != nil {
			t.Fatal(err)
		}
	}
	var ok bool
	err = db.QueryRowContext(ctx, `SELECT stopped_at IS NOT NULL AND result_code='completed' AND result_seq=8
		AND (SELECT count(*) FROM agent_usage WHERE run_id=$1)=1
		AND (SELECT count(*) FROM agent_run_activities WHERE run_id=$1 AND origin='daemon')=5
		AND (SELECT count(*) FROM agent_run_activities WHERE run_id=$1)=9
		FROM agent_attempts WHERE run_id=$1`, r.ID).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("finish, activity and usage were not atomic: %v", err)
	}
}

func TestReportUsageSamples(t *testing.T) {
	db, s, cmd, r, x := runningReportFixture(t)
	ctx, ref := t.Context(), x.AttemptRef
	cost := int64(100)
	first := agentbiz.UsageInput{SampleNo: 1, InputTokens: 10, OutputTokens: 2}
	next := agentbiz.UsageInput{SampleNo: 3, InputTokens: 20, OutputTokens: 3, CostMicros: &cost, Currency: "USD"}
	for _, sample := range []agentbiz.UsageInput{first, next, first, next} {
		cmd.IdempotencyKey = uuid.NewString()
		for range 2 {
			out, err := s.ReportUsage(ctx, cmd, ref, sample)
			if err != nil || out.SampleNo != sample.SampleNo {
				t.Fatalf("usage receipt: %+v %v", out, err)
			}
		}
	}
	report := func(sample agentbiz.UsageInput, code string, status int) {
		t.Helper()
		cmd.IdempotencyKey = uuid.NewString()
		_, err := s.ReportUsage(ctx, cmd, ref, sample)
		requireRuntimeError(t, err, status, code)
	}
	bad := first
	bad.InputTokens++
	report(bad, "sample_conflict", 409)
	bad = next
	bad.SampleNo = 2
	report(bad, "usage_regressed", 422)
	bad.SampleNo = 4
	bad.Currency = "EUR"
	report(bad, "usage_regressed", 422)
	bad.Currency = ""
	report(bad, "invalid_usage", 422)
	bad.CostMicros = nil
	report(bad, "usage_regressed", 422)
	_, err := s.Finish(ctx, cmd, ref, agentbiz.FinishInput{Status: "completed", Usage: &bad})
	requireRuntimeError(t, err, 422, "usage_regressed")
	requireDelegation(t, s, x.Token, r, ref)
	var count int
	err = db.QueryRowContext(ctx, `SELECT count(*) FROM agent_usage WHERE run_id=$1`, r.ID).Scan(&count)
	if err != nil || count != 2 {
		t.Fatalf("duplicate or missing samples: %d %v", count, err)
	}
}

func TestReportAbandonAndOldOwner(t *testing.T) {
	db, s, cmd, r := newControlFixture(t)
	ctx := t.Context()
	c := claimForTest(t, s, cmd)
	_, err := s.Finish(ctx, cmd, c.AttemptRef, agentbiz.FinishInput{Status: "completed"})
	requireRuntimeError(t, err, 422, "invalid_result")
	for range 2 {
		out, err := s.Finish(ctx, cmd, c.AttemptRef, agentbiz.FinishInput{Status: "abandoned"})
		if err != nil || out.Status != "queued" || !out.Stop {
			t.Fatalf("abandon: %+v %v", out, err)
		}
	}
	var backoff bool
	if err = db.QueryRowContext(ctx, `SELECT ready_at>now() AND lost_claims=1 FROM agent_runs WHERE id=$1`, r.ID).Scan(&backoff); err != nil || !backoff {
		t.Fatalf("no backoff: %v", err)
	}
	execRuntimeSQL(t, db, `UPDATE agent_runs SET ready_at=clock_timestamp() WHERE id=$1`, r.ID)
	next := claimForTest(t, s, cmd)
	if next.Attempt != 2 {
		t.Fatalf("unexpected attempt: %d", next.Attempt)
	}
	cmd.IdempotencyKey = uuid.NewString()
	_, err = s.Finish(ctx, cmd, c.AttemptRef, agentbiz.FinishInput{Status: "prepare_failed"})
	requireRuntimeError(t, err, 409, "outcome_conflict")
	out, err := s.Finish(ctx, cmd, next.AttemptRef, agentbiz.FinishInput{Status: "prepare_failed"})
	if err != nil || out.Status != "failed" {
		t.Fatalf("prepare failure: %+v %v", out, err)
	}
}

func TestReportLossDoesNotCommitUsage(t *testing.T) {
	for _, reason := range []string{"lease_lost", "access_revoked"} {
		t.Run(reason, func(t *testing.T) {
			db, s, cmd, r, x := runningReportFixture(t)
			code := 409
			if reason == "lease_lost" {
				expireLease(t, db, r)
			} else {
				code = 403
				execRuntimeSQL(t, db, `UPDATE agents SET enabled=false WHERE tenant_id='demo' AND agent_id=$1`, r.AgentID)
			}
			_, err := s.Finish(t.Context(), cmd, x.AttemptRef, agentbiz.FinishInput{Status: "completed", Usage: &agentbiz.UsageInput{SampleNo: 1}})
			requireRuntimeError(t, err, code, reason)
			requireRetired(t, db, r)
			var empty bool
			err = db.QueryRowContext(t.Context(), `SELECT NOT EXISTS(SELECT FROM agent_usage) AND NOT EXISTS(SELECT FROM agent_run_activities WHERE kind='result')`).Scan(&empty)
			if err != nil || !empty {
				t.Fatalf("stale report committed: %v", err)
			}
		})
	}
}

func TestReportFinishRaceAgainstCancellation(t *testing.T) {
	db, s, cmd, r, x := runningReportFixture(t)
	ctx := t.Context()
	admin := manualRunCommand(t, "demo", "producer")
	gate := make(chan struct{})
	done := make(chan error, 2)
	go func() {
		<-gate
		_, err := s.Finish(ctx, cmd, x.AttemptRef, agentbiz.FinishInput{Status: "completed", Usage: &agentbiz.UsageInput{SampleNo: 1}})
		done <- err
	}()
	go func() {
		<-gate
		_, err := s.ActOnRun(ctx, admin, r.ProjectID, r.ID, "cancel", agentbiz.ActionInput{ExpectedRevision: 3})
		done <- err
	}()
	close(gate)
	a, b := <-done, <-done
	if (a == nil) == (b == nil) {
		t.Fatalf("expected one terminal transition: %v / %v", a, b)
	}
	requireRetired(t, db, r)
	var status string
	var states, results, samples int
	err := db.QueryRowContext(ctx, `SELECT status,
		(SELECT count(*) FROM agent_run_activities WHERE run_id=$1 AND kind='state' AND payload->>'status' IN ('completed','cancelled')),
		(SELECT count(*) FROM agent_run_activities WHERE run_id=$1 AND kind='result'),
		(SELECT count(*) FROM agent_usage WHERE run_id=$1)
		FROM agent_runs WHERE id=$1`, r.ID).Scan(&status, &states, &results, &samples)
	if err != nil || states != 1 || results != samples || !((status == "completed" && results == 1) || (status == "cancelled" && results == 0)) {
		t.Fatalf("status %s states %d results %d samples %d err %v", status, states, results, samples, err)
	}
}
