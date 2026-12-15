package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/go-kratos/kratos/v3"

	"github.com/AsterLabsHQ/aster-server/cmd/internal/process"
	"github.com/AsterLabsHQ/aster-server/internal/conf"
	"github.com/AsterLabsHQ/aster-server/internal/server/worker"
	"github.com/AsterLabsHQ/aster-server/pkg/jobrunner"
)

// Exercise the actual process exit boundary. The child deliberately leaves a
// job blocked in the timeout case, so only process exit may reclaim its pool.
func TestWorkerProcess(t *testing.T) {
	if mode := os.Getenv("ASTER_TEST_WORKER_CHILD"); mode != "" {
		os.Args = []string{"project", "worker", "--only=selected"}
		os.Exit(process.RunService(conf.RoleProject, process.ServiceSpec{Worker: workerFixture(mode)}))
	}
	for _, mode := range []string{"prestop", "direct", "timeout"} {
		t.Run(mode, func(t *testing.T) {
			l, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			addr := l.Addr().String()
			l.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestWorkerProcess$")
			cmd.Env = append(os.Environ(), "ASTER_TEST_WORKER_CHILD="+mode, "ONES_ADMIN_ADDR="+addr, "ONES_DRAIN_WAIT=",
				"ONES_WORKER_ATTEMPT_TIMEOUT=1s", "ONES_WORKER_SHUTDOWN_TIMEOUT=1s", "ONES_DATABASE_URL=postgres://localhost/test")
			out, err := cmd.CombinedOutput()
			log := string(out)
			for _, source := range []string{"queue", "relay", "consumer"} {
				if strings.Count(log, source+" paused") != 1 {
					t.Fatalf("%s admission: %v\n%s", source, err, log)
				}
			}
			if strings.Contains(log, "unexpected queue") {
				t.Fatal(log)
			}
			if mode == "timeout" {
				var exit *exec.ExitError
				if !errors.As(err, &exit) || exit.ExitCode() != 1 || strings.Contains(log, "pool closed") || !strings.Contains(log, "worker drain timed out") {
					t.Fatalf("timeout: %v\n%s", err, log)
				}
			} else if err != nil || !strings.Contains(log, "pool closed") || !strings.Contains(log, "settled") {
				t.Fatalf("drain: %v\n%s", err, log)
			}
		})
	}
}

func workerFixture(mode string) process.AppBuilder {
	return func(rt *process.Runtime) (*kratos.App, func(), error) {
		var started, paused sync.WaitGroup
		started.Add(3)
		paused.Add(3)
		loop := func(name string) worker.Loop {
			return func(ctx context.Context) error {
				started.Done()
				<-ctx.Done()
				fmt.Println(name, "paused")
				paused.Done()
				return nil
			}
		}
		queue := jobrunner.Queue{Name: "selected", Run: func(ctx context.Context) (bool, error) {
			claim, cancel := jobrunner.AdmissionContext(ctx)
			defer cancel()
			started.Done()
			<-claim.Done()
			if ctx.Err() != nil {
				panic("admission did not stop before attempt deadline")
			}
			fmt.Println("queue paused")
			paused.Done()
			if mode == "timeout" {
				select {}
			}
			paused.Wait()
			fmt.Println("settled")
			return false, nil
		}}
		other := jobrunner.Queue{Name: "other", AttemptTimeout: time.Hour, Run: func(context.Context) (bool, error) { panic("unexpected queue") }}
		server, err := worker.NewServer(rt.Config, rt.Lifecycle, worker.Workload{
			Queues: []jobrunner.Queue{queue, other}, Relay: loop("relay"), Consumers: []worker.Loop{loop("consumer")},
		})
		if err != nil {
			return nil, nil, err
		}
		app := worker.NewApp(rt.Config, rt.Logger, server, func(context.Context) error { return nil })
		go func() {
			started.Wait()
			<-rt.Lifecycle.Started()
			if mode == "prestop" {
				for range 2 {
					resp, err := http.Post("http://"+os.Getenv("ONES_ADMIN_ADDR")+"/drain", "", nil)
					if err != nil {
						panic(err)
					}
					resp.Body.Close()
					if resp.StatusCode != 200 {
						panic(resp.Status)
					}
				}
				paused.Wait()
			}
			if runtime.GOOS == "windows" {
				// Windows cannot send Unix signals. Stop still runs Kratos BeforeStop.
				if err := app.Stop(); err != nil {
					panic(err)
				}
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
		return app, func() { fmt.Println("pool closed") }, nil
	}
}
