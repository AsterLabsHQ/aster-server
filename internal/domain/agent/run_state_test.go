package agent

import (
	"database/sql"
	"errors"
	"slices"
	"strings"
	"testing"

	"ones.local/backend/internal/platform/errs"
)

func TestRunStateMachine(t *testing.T) {
	edges := map[string]string{
		"queued":        "claimed suspended failed cancelled",
		"claimed":       "queued running suspended failed cancelled",
		"running":       "waiting_input completed suspended failed cancelled",
		"waiting_input": "queued suspended failed cancelled",
		"suspended":     "queued waiting_input failed cancelled",
		"completed":     "", "failed": "", "cancelled": "", "unknown": "",
	}
	for from, allowed := range edges {
		for to := range edges {
			if canTransition(from, to) != slices.Contains(strings.Fields(allowed), to) {
				t.Errorf("unexpected transition decision %s -> %s", from, to)
			}
		}
	}
}

func TestRunInstructionValidation(t *testing.T) {
	cmd := manualRunCommand(t, "demo", "producer")
	for _, instruction := range []string{"", " \r\n", "\x00", "look \xff", "Authorization: Bearer example", strings.Repeat("甲", 2731)} {
		_, err := new(Service).StartRun(t.Context(), cmd, runProjectID, runRecordID, StartRunInput{
			AgentID: "reviewer", Instruction: instruction,
		})
		requireRuntimeError(t, err, 400, "invalid_run_input")
	}
}

func TestRunTransitionsAndActivityCursorOnPostgres(t *testing.T) {
	db, s, cmd, in := newManualRunFixture(t)
	ctx := t.Context()
	run, err := s.StartRun(ctx, cmd, runProjectID, runRecordID, in)
	if err != nil {
		t.Fatal(err)
	}
	first := run
	apply := func(previous Run, to string) (Run, error) {
		var out Run
		err := s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
			var err error
			out, err = s.transitionTx(ctx, tx, "demo", previous, to, "")
			return err
		})
		return out, err
	}
	// A rollback must leave neither a reserved sequence nor a state change.
	rollback := errors.New("outer command rolled back")
	err = s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		if _, err := s.transitionTx(ctx, tx, "demo", run, "claimed", ""); err != nil {
			return err
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatal(err)
	}
	requireManualRunCounts(t, db, 1)
	expected := []string{"queued", "claimed", "queued", "claimed", "running", "waiting_input", "suspended", "waiting_input", "queued", "claimed", "running", "completed"}
	attempt := 0
	for i, to := range expected[1:] {
		run, err = apply(run, to)
		if err != nil {
			t.Fatalf("transition %d -> %s: %v", i, to, err)
		}
		if to == "claimed" {
			attempt++
		}
		if run.Status != to || run.Revision != int64(i+2) || run.LastSeq != run.Revision || run.Attempt != attempt || (run.EndedAt != nil) != (to == "completed") {
			t.Fatalf("inconsistent transition %+v", run)
		}
		if to == "queued" {
			oldAttempt := run
			oldAttempt.Attempt--
			for _, stale := range []Run{first, oldAttempt} {
				if _, err := apply(stale, "claimed"); !errs.HasCode(err, "invalid_state") {
					t.Fatalf("stale attempt accepted: %v", err)
				}
			}
		}
	}
	if _, err := apply(run, "cancelled"); !errs.HasCode(err, "invalid_state") {
		t.Fatalf("terminal state reopened: %v", err)
	}
	replay, err := s.StartRun(ctx, cmd, runProjectID, runRecordID, in)
	if err != nil || replay.ID != run.ID || replay.Status != "completed" || replay.LastSeq != run.LastSeq {
		t.Fatalf("terminal replay: %+v, %v", replay, err)
	}
	var after int64
	var states []string
	for {
		page, err := s.Activities(ctx, cmd.Subject, runProjectID, run.ID, after, 3)
		if err != nil {
			t.Fatal(err)
		}
		if len(page.Items) > 3 || len(page.Items) == 0 {
			t.Fatalf("wrong activity page size %d", len(page.Items))
		}
		for _, a := range page.Items {
			if a.Kind != "state" || a.Origin != "server" || a.Seq != int64(len(states)+1) || a.CreatedAt.IsZero() {
				t.Fatalf("invalid activity %+v", a)
			}
			states = append(states, a.Status)
		}
		if page.NextCursor == 0 {
			break
		}
		if page.NextCursor != int64(len(states)) || len(states) >= len(expected) {
			t.Fatalf("bad cursor at %d: %d", len(states), page.NextCursor)
		}
		after = page.NextCursor
	}
	if !slices.Equal(states, expected) {
		t.Fatalf("states: %v", states)
	}
	page, err := s.Activities(ctx, cmd.Subject, runProjectID, run.ID, run.LastSeq, 0)
	if err != nil || page.Items == nil || len(page.Items) != 0 || page.NextCursor != 0 {
		t.Fatalf("end page %+v: %v", page, err)
	}
}

func TestRunTransitionRaceOnPostgres(t *testing.T) {
	_, s, cmd, in := newManualRunFixture(t)
	ctx := t.Context()
	run, err := s.StartRun(ctx, cmd, runProjectID, runRecordID, in)
	if err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	results := make(chan error, 2)
	for _, to := range []string{"cancelled", "claimed"} {
		go func() {
			<-start
			results <- s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
				_, err := s.transitionTx(ctx, tx, "demo", run, to, "")
				return err
			})
		}()
	}
	close(start)
	a, b := <-results, <-results
	if a == nil {
		a, b = b, a
	}
	if !errs.HasCode(a, "invalid_state") || b != nil {
		t.Fatalf("expected one winner and one stale writer: %v / %v", a, b)
	}
	result, err := s.Run(ctx, cmd.Subject, runProjectID, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	page, err := s.Activities(ctx, cmd.Subject, runProjectID, run.ID, 0, 200)
	if err != nil || len(page.Items) != 2 || page.Items[1].Status != result.Status || result.Revision != 2 || result.LastSeq != 2 {
		t.Fatalf("inconsistent race result %+v / %+v: %v", result, page, err)
	}
}

func TestRunWithdrawalRechecksFinalAssignmentOnPostgres(t *testing.T) {
	db, s, cmd, input := newManualRunFixture(t)
	ctx := t.Context()
	consult, err := s.StartRun(ctx, cmd, runProjectID, runRecordID, input)
	if err != nil {
		t.Fatal(err)
	}
	const assign = `INSERT INTO record_assignees (tenant_id,project_id,record_id,member_id)
		VALUES ('demo',$1,$2,$3)`
	execRuntimeSQL(t, db, assign, runProjectID, runRecordID, input.AgentID)
	input.Mode = "execute"
	cmd.IdempotencyKey = "execute"
	execute, err := s.StartRun(ctx, cmd, runProjectID, runRecordID, input)
	if err != nil {
		t.Fatal(err)
	}
	// An indirect assignment cannot initiate work, but the agent has lost
	// sole responsibility. Replaying the event must not append another state.
	err = s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, assign, runProjectID, runRecordID, "zhou"); err != nil {
			return err
		}
		for range 2 {
			if err := s.ApplyWorkItemEventTx(ctx, tx, WorkItemEvent{
				TenantID: "demo", ProjectID: runProjectID, RecordID: runRecordID, Kind: "assignment",
			}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.Run(ctx, cmd.Subject, runProjectID, execute.ID)
	if err != nil || got.Status != "cancelled" || got.Reason != "source_removed" || got.EndedAt == nil || got.LastSeq != 2 {
		t.Fatalf("withdrawal %+v: %v", got, err)
	}
	got, err = s.Run(ctx, cmd.Subject, runProjectID, consult.ID)
	if err != nil || got.Status != "queued" || got.LastSeq != 1 {
		t.Fatalf("assignment changed independent consultation %+v: %v", got, err)
	}
}
