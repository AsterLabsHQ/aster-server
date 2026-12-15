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
	"github.com/AsterLabsHQ/aster-server/pkg/telemetry"
)

// Exercise the actual process exit boundary. The child deliberately leaves a
// job blocked in the timeout case, so only process exit may reclaim its pool.
func TestWorkerProcess(t *testing.T) {
	if mode := os.Getenv("ASTER_TEST_WORKER_CHILD"); mode != "" {
		os.Args = []string{"project", "worker", "--only=workflow_upgrade"}
		os.Exit(process.RunService(conf.RoleProject, process.ServiceSpec{Worker: workerFixture(mode)}))
	}
	for _, mode := range []string{"prestop", "direct", "timeout"} {
		t.Run(mode, func(t *testing.T) {
			log, err := runWorkerChild(t, mode)
			for _, source := range []string{"queue", "relay", "consumer"} {
				if strings.Count(log, source+" paused") != 1 {
					t.Fatalf("%s admission: %v\n%s", source, err, log)
				}
			}
			if strings.Contains(log, "unexpected queue") || !strings.Contains(log, "second submitted") || strings.Contains(log, "second claimed") {
				t.Fatal(log)
			}
			if mode == "timeout" {
				var exit *exec.ExitError
				if !errors.As(err, &exit) || exit.ExitCode() != 1 || strings.Contains(log, "pool closed") || !strings.Contains(log, "worker drain timed out") {
					t.Fatalf("timeout: %v\n%s", err, log)
				}
			} else if settled := strings.Index(log, "first settled"); err != nil || settled < 0 || strings.Index(log, "pool closed") <= settled {
				t.Fatalf("drain: %v\n%s", err, log)
			}
		})
	}
}

func runWorkerChild(t *testing.T, mode string) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	attempt := "15s"
	if mode == "timeout" {
		attempt = "3s"
	}
	for retry := 0; ; retry++ {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr := l.Addr().String()
		l.Close()
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestWorkerProcess$")
		cmd.Env = append(os.Environ(), "ASTER_TEST_WORKER_CHILD="+mode, "ONES_ADMIN_ADDR="+addr, "ONES_DRAIN_WAIT=",
			"ONES_WORKER_ATTEMPT_TIMEOUT="+attempt, "ONES_WORKER_SHUTDOWN_TIMEOUT=1s", "ONES_DATABASE_URL=postgres://localhost/test")
		out, err := cmd.CombinedOutput()
		log := string(out)
		// The loopback port can be taken between Close and the child's Listen.
		// Before this fixture is built, the only network operation is Listen.
		if retry < 3 && err != nil && strings.Contains(log, "*net.OpError") && !strings.Contains(log, "service configured") {
			continue
		}
		return log, err
	}
}

func workerFixture(mode string) process.AppBuilder {
	return func(rt *process.Runtime) (*kratos.App, func(), error) {
		var started, paused sync.WaitGroup
		started.Add(3)
		paused.Add(3)
		loop := func(name string) worker.Loop {
			return func(admission, work context.Context) error {
				started.Done()
				<-admission.Done()
				if work.Err() != nil {
					panic("work canceled before settlement")
				}
				fmt.Println(name, "paused")
				paused.Done()
				return nil
			}
		}
		jobs := make(chan string, 1)
		jobs <- "first"
		queue := jobrunner.Queue{Name: "workflow_upgrade", Run: func(ctx context.Context) (bool, error) {
			if <-jobs == "second" {
				panic("second claimed")
			}
			claim, cancel := jobrunner.AdmissionContext(ctx)
			defer cancel()
			started.Done()
			<-claim.Done()
			if ctx.Err() != nil {
				panic("admission did not stop before attempt deadline")
			}
			fmt.Println("queue paused")
			paused.Done()
			paused.Wait()
			jobs <- "second"
			fmt.Println("second submitted")
			if mode == "timeout" {
				select {}
			}
			fmt.Println("first settled")
			return true, nil
		}}
		other := jobrunner.Queue{Name: "work_item_type_reuse", AttemptTimeout: time.Hour, Run: func(context.Context) (bool, error) { panic("unexpected queue") }}
		server, err := worker.NewServer(rt.Config, rt.Lifecycle, rt.Telemetry, worker.Workload{
			Queues: []jobrunner.Queue{queue, other}, Relay: loop("relay"), Consumers: []worker.Loop{loop("consumer")},
			Backlog: func(context.Context, []string, []string) ([]telemetry.WorkerBacklogSample, error) { return nil, nil },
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
		return app, func() {
			if len(jobs) != 1 {
				panic("second claimed")
			}
			fmt.Println("pool closed")
		}, nil
	}
}
