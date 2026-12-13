package jobrunner

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestRunnerStopsNewClaimsDuringGrace(t *testing.T) {
	parent, stop := context.WithCancel(t.Context())
	defer stop()
	started, resume := make(chan struct{}), make(chan struct{})
	checked := make(chan error, 1)
	group := Start(parent, RunnerConfig{AttemptTimeout: time.Second, ShutdownTimeout: 5 * time.Second},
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
	stop()
	close(resume)
	group.Wait()
	if err := <-checked; err != nil {
		t.Fatal(err)
	}
}
