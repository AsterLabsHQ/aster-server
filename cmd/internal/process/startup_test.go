package process

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/go-kratos/kratos/v3"

	"github.com/AsterLabsHQ/aster-server/internal/conf"
)

func TestTerminationDuringBlockedStartup(t *testing.T) {
	const child = "ASTER_TEST_STARTUP_CHILD"
	if os.Getenv(child) == "1" {
		os.Args = []string{"identity", "serve"}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		spec := ServiceSpec{Serve: func(rt *Runtime) (*kratos.App, func(), error) {
			if _, ok := rt.Startup.Deadline(); !ok {
				return nil, nil, errors.New("missing startup deadline")
			}
			rt.Lifecycle.Options(time.Second, nil, func() { fmt.Println("admission closed") })
			go func() {
				if runtime.GOOS == "windows" {
					// Windows has no Unix SIGTERM. Cancel the same parent as NotifyContext.
					cancel()
					return
				}
				self, err := os.FindProcess(os.Getpid())
				if err != nil {
					panic(err)
				}
				if err := self.Signal(syscall.SIGTERM); err != nil {
					panic(err)
				}
			}()
			<-rt.Startup.Done()
			fmt.Println("initialization interrupted")
			return nil, nil, rt.Startup.Err()
		}}
		if runtime.GOOS == "windows" {
			if err := runService(ctx, slog.Default(), conf.RoleIdentity, spec, nil); err != nil {
				t.Fatalf("%T: %v", err, err)
			}
			return
		}
		os.Exit(RunService(conf.RoleIdentity, spec))
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	for retry := 0; ; retry++ {
		// The child must bind its own listener. Retry address conflicts below.
		_ = serviceEnv(t).Close()
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestTerminationDuringBlockedStartup$")
		cmd.Env = append(os.Environ(), child+"=1", "ONES_DRAIN_WAIT=1h", "ONES_DB_CONNECT_TIMEOUT=1m")
		out, err := cmd.CombinedOutput()
		if retry < 3 && err != nil && strings.Contains(string(out), "*net.OpError") {
			continue
		}
		if err != nil || !strings.Contains(string(out), "initialization interrupted") || strings.Count(string(out), "admission closed") != 1 {
			t.Fatalf("blocked startup: %v\n%s", err, out)
		}
		break
	}
}

func TestAdminCommandCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		cancel()
		<-r.Context().Done()
	}))
	defer srv.Close()
	err := adminCommand(ctx, strings.TrimPrefix(srv.URL, "http://"), []string{"drain"})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("drain: %v", err)
	}
}
