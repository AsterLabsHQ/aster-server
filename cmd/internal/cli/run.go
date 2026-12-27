package cli

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/go-kratos/kratos/v3/log"
	"github.com/google/wire"

	"github.com/AsterLabsHQ/aster-server/internal/conf"
	"github.com/AsterLabsHQ/aster-server/internal/data/files"
	"github.com/AsterLabsHQ/aster-server/internal/data/kafkaevents"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/internal/server/worker"
	"github.com/AsterLabsHQ/aster-server/tools/bench"
)

var ProviderSet = wire.NewSet(NewLogger, NewRunner)

// Runner shares the process logger with Kratos and the standalone commands.
type Runner struct {
	logger   *slog.Logger
	buildApp AppBuilder
}

func NewRunner(logger *slog.Logger, buildApp AppBuilder) *Runner {
	return &Runner{logger: logger, buildApp: buildApp}
}

// Run installs logging before configuration validation and returns the process exit code.
func (r *Runner) Run(args []string) int {
	log.SetDefault(r.logger)
	if err := r.run(args); err != nil {
		logProcessFailure(err)
		return 1
	}
	return 0
}

func (r *Runner) run(args []string) (runErr error) {
	cmd, err := parseCommand(args)
	if err != nil {
		return err
	}
	command := cmd.name
	defer func() {
		var failure processFailure
		if runErr != nil && !errors.As(runErr, &failure) {
			runErr = processFailure{operation: command, cause: runErr}
		}
	}()

	processContext := context.Background()
	switch command {
	case "run-workflow-jobs", "run-file-jobs", "run-media-jobs", "deliver-events", "run-automation", "relay-events", "relay-messages", "project-events", "rebuild-event-projection", "inspect-event-pipeline", "migrate", "search-reindex", "bench-seed", "bench-run", "bench-write", "bench-fast":
		var stop context.CancelFunc
		processContext, stop = signal.NotifyContext(processContext, os.Interrupt, syscall.SIGTERM)
		defer stop()
	}
	var eventConfig kafkaevents.Config
	switch command {
	case "relay-messages":
		eventConfig, err = kafkaevents.LoadMessageConfig(os.Getenv)
	case "relay-events", "project-events", "inspect-event-pipeline":
		eventConfig, err = kafkaevents.LoadConfig(os.Getenv)
	}
	if err != nil {
		// Kafka configuration errors contain only static operator messages.
		return operatorInputError(err.Error())
	}

	cfg, err := conf.Load(cmd.role, os.Getenv)
	if err != nil {
		return err
	}
	if err := validateDisabledQueues(cfg.Worker.DisabledQueues); err != nil {
		return err
	}
	if command == "bench-seed" || command == "bench-run" || command == "bench-write" || command == "bench-fast" {
		err := bench.RunCommand(processContext, command, cfg.Database.URL.Value(), args[1:])
		var input bench.InputError
		if errors.As(err, &input) {
			return operatorInputError(input)
		}
		return err
	}
	return r.execute(processContext, cmd, cfg, eventConfig)
}

// A shared environment can disable queues from several commands. Reject typos
// before connecting so a misspelled queue never runs on both sides of a handoff.
func validateDisabledQueues(names []string) error {
	for _, name := range names {
		if !worker.LegacyQueue(name) {
			return operatorInputError("ONES_WORKER_DISABLED_QUEUES contains an unknown queue")
		}
	}
	return nil
}

func (r *Runner) execute(processContext context.Context, cmd invocation, cfg conf.Config, eventConfig kafkaevents.Config) (runErr error) {
	command := cmd.name
	resources, closeResources, err := wireResources(cfg.Database)
	if err != nil {
		return operatorInputError("invalid ONES_DATABASE_URL")
	}
	defer func() {
		// On timeout the process must reclaim the pool after the last attempt.
		if !errors.Is(runErr, worker.ErrDrainTimeout) {
			closeResources()
		}
	}()
	db, events := resources.DB, resources.Events

	tel, stopTelemetry, err := startTelemetry(processContext, cfg, resources)
	if err != nil {
		return err
	}
	defer stopTelemetry()

	ctx, cancel := context.WithTimeout(processContext, cfg.Database.ConnectTimeout)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		if processContext.Err() != nil && command != "migrate" {
			return nil
		}
		return processFailure{operation: "connect_postgres", cause: err}
	}
	if requiresRuntimeSchema(command) {
		service := ""
		if command == "relay-messages" {
			service = "relay_v2"
		}
		if err := schema.CheckServiceRuntimeSchema(ctx, db, service); err != nil {
			if processContext.Err() != nil {
				return nil
			}
			return processFailure{operation: "check_runtime_schema", cause: err}
		}
		if err := registerBacklogObservers(tel, resources, cfg); err != nil {
			return err
		}
	}
	if command == "file-lifecycle" {
		return files.WriteLifecycle(ctx, db, cfg.FileUploadTTL, os.Stdout)
	}
	fileClient, err := wireFileClient(ctx, cfg)
	if err != nil {
		return processFailure{operation: "configure_filestore", cause: err}
	}
	switch command {
	case "serve":
		return r.serve(cfg, resources, fileClient.Store)
	case "deliver-events":
		queues, err := wireDelivery(cfg, resources)
		if err != nil {
			return err
		}
		return worker.RunQueues(processContext, cfg.Worker, queues...)
	case "run-automation":
		return worker.RunAutomation(processContext, wireAutomation(cfg, resources, fileClient.Store), cfg.Worker)
	case "run-media-jobs":
		queues, err := wireMediaQueues(cfg, resources, fileClient)
		if err != nil {
			return err
		}
		return worker.RunQueues(processContext, cfg.Worker, queues...)
	case "run-file-jobs":
		if fileClient.Store == nil {
			return errors.New("run-file-jobs requires ONES_FILESTORE_DRIVER=s3")
		}
		return worker.RunQueues(processContext, cfg.Worker, fileClient.Queues(db)...)
	case "run-workflow-jobs":
		start := wireWorkflowJobs(cfg, resources, fileClient.Store)
		stop := start(processContext)
		<-processContext.Done()
		return stop()
	case "relay-events":
		return runEventRelay(processContext, events, eventConfig)
	case "relay-messages":
		return runMessageRelay(processContext, events, eventConfig)
	case "project-events":
		return runEventProjection(processContext, events, eventConfig)
	case "rebuild-event-projection":
		return rebuildEventProjection(processContext, events, os.Stdout)
	case "inspect-event-pipeline":
		return inspectEventPipeline(ctx, events, eventConfig, os.Stdout)
	default:
		return cmd.runOperator(processContext, ctx, cfg, resources)
	}
}
