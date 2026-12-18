package jobrunner

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestRunnerStopsNewClaimsDuringGrace(t *testing.T) {
	started, resume := make(chan struct{}), make(chan struct{})
	checked := make(chan error, 1)
	group := Start(t.Context(), RunnerConfig{AttemptTimeout: time.Second, ShutdownTimeout: 5 * time.Second},
		Queue{Name: "discovering", Run: func(ctx context.Context) (bool, error) {
			close(started)
			<-resume
			if err := ctx.Err(); err != nil {
				checked <- err
				return false, err
			}
			claim, cancel := AdmissionContext(ctx)
			defer cancel()
			if !errors.Is(claim.Err(), context.Canceled) {
				checked <- errors.New("new claim was admitted after signal")
			} else {
				checked <- nil
			}
			return false, nil
		}})
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("attempt never entered discovery")
	}
	group.PauseAdmission()
	group.PauseAdmission()
	close(resume)
	if !group.Stop(t.Context()) {
		t.Fatal("worker failed to drain")
	}
	if err := <-checked; err != nil {
		t.Fatal(err)
	}
}
