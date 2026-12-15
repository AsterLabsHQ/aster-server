package lifecycle

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-kratos/kratos/v3"
)

func TestJoinUsesHandlerStateWhenTransportAndDeadlineAreReady(t *testing.T) {
	for _, tc := range []struct {
		name   string
		active bool
	}{
		{"finished", false},
		{"in flight", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := New(0)
			defer state.Cancel()
			state.exits = make(chan struct{}, 2)
			state.exits <- struct{}{}
			state.exits <- struct{}{}
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			join := func() {
				t.Helper()
				if err := state.Join(ctx); (err != nil) != tc.active || state.DrainFailed() != tc.active {
					t.Fatalf("active=%t drain failed=%t err=%v", tc.active, state.DrainFailed(), err)
				}
			}
			calls := 0
			handler := state.trackHandler(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
				calls++
				if tc.active {
					join()
				}
			}))
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			handler.ServeHTTP(httptest.NewRecorder(), req)
			if !tc.active {
				join()
			}
			late := httptest.NewRecorder()
			handler.ServeHTTP(late, req)
			if calls != 1 || late.Code != http.StatusServiceUnavailable {
				t.Fatal("late request entered after join")
			}
		})
	}
}

func TestDrainSharesOneWindowBeforeAndAfterInjection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		state := New(10 * time.Second)
		defer state.Cancel()
		start := time.Now()
		first := state.Drain()
		time.Sleep(3 * time.Second)
		pauses := 0
		app := kratos.New(state.Options(time.Minute, nil, func() { pauses++ })...)
		if first != state.Drain() {
			t.Fatal("drain restarted")
		}
		if err := app.Stop(); err != nil {
			t.Fatal(err)
		}
		if elapsed := time.Since(start); elapsed != 10*time.Second || pauses != 1 {
			t.Fatalf("drain took %v with %d pauses", elapsed, pauses)
		}
	})
}

type deadlineServer struct{ remaining chan time.Duration }

func (*deadlineServer) Start(context.Context) error { return nil }
func (s *deadlineServer) Stop(ctx context.Context) error {
	deadline, _ := ctx.Deadline()
	s.remaining <- time.Until(deadline)
	return nil
}

func TestStopTimeoutExcludesCleanup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		state := New(10 * time.Second)
		defer state.Cancel()
		srv := &deadlineServer{remaining: make(chan time.Duration, 1)}
		opts := state.Options(time.Minute, nil, nil)
		// Return before Kratos installs its process-wide OS signal goroutine,
		// which cannot participate in synctest virtual time.
		app := kratos.New(append(opts, kratos.Server(srv), kratos.AfterStart(func(context.Context) error {
			return context.Canceled
		}))...)
		if err := app.Run(); err != context.Canceled {
			t.Fatal(err)
		}
		state.Cancel()
		if got := <-srv.remaining; got != time.Minute {
			t.Fatalf("stop timeout = %v", got)
		}
	})
}
