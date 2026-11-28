package main

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/go-kratos/kratos/v3"
	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	_ "github.com/jackc/pgx/v5/stdlib"

	"ones.local/backend/internal/api"
	"ones.local/backend/internal/kafkaevents"
	"ones.local/backend/internal/store"
)

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, nil)).With("service", "ones"))
	if err := run(os.Args[1:]); err != nil {
		logProcessFailure(err)
		os.Exit(1)
	}
}

func run(args []string) (runErr error) {
	command := "serve"
	if len(args) != 0 {
		command = args[0]
	}
	usage := operatorInputError("usage: ones [serve|run-workflow-jobs|relay-events|project-events|rebuild-event-projection|inspect-event-pipeline|deliver-events|run-automation|run-space-template-sync|migrate|bootstrap-local|seed-demo|grant-tenant-admin TENANT_ID MEMBER_ID|bind-member-oidc TENANT_ID MEMBER_ID ISSUER SUBJECT]")
	switch command {
	case "serve", "run-workflow-jobs", "relay-events", "project-events", "rebuild-event-projection", "inspect-event-pipeline", "deliver-events", "run-automation", "run-space-template-sync", "migrate", "bootstrap-local", "seed-demo":
		if len(args) > 1 {
			return usage
		}
	case "grant-tenant-admin":
		if len(args) != 3 {
			return usage
		}
	case "bind-member-oidc":
		if len(args) != 5 {
			return usage
		}
	default:
		return usage
	}
	defer func() {
		var failure processFailure
		if runErr != nil && !errors.As(runErr, &failure) {
			runErr = processFailure{operation: command, cause: runErr}
		}
	}()

	var inlineWorkflowJobs bool
	if command == "serve" {
		var err error
		inlineWorkflowJobs, err = workflowJobsRunInline(os.Getenv("ONES_WORKFLOW_JOBS"))
		if err != nil {
			return err
		}
	}
	var migrationTimeout time.Duration
	if command == "migrate" {
		var err error
		migrationTimeout, err = parseMigrationTimeout(os.Getenv("ONES_MIGRATION_TIMEOUT"))
		if err != nil {
			return err
		}
	}
	processContext := context.Background()
	switch command {
	case "run-workflow-jobs", "relay-events", "project-events", "rebuild-event-projection", "inspect-event-pipeline", "migrate":
		var stop context.CancelFunc
		processContext, stop = signal.NotifyContext(processContext, os.Interrupt, syscall.SIGTERM)
		defer stop()
	}
	var eventConfig kafkaevents.Config
	switch command {
	case "relay-events", "project-events", "inspect-event-pipeline":
		var err error
		eventConfig, err = kafkaevents.LoadConfig(os.Getenv)
		if err != nil {
			// LoadConfig returns only static operator messages.
			return operatorInputError(err.Error())
		}
	}

	dsn := os.Getenv("ONES_DATABASE_URL")
	if dsn == "" {
		return operatorInputError("ONES_DATABASE_URL is required")
	}
	demo := os.Getenv("ONES_DEMO") == "1"
	if command == "bootstrap-local" && !demo {
		return operatorInputError("enable ONES_DEMO=1 before bootstrapping the local workspace")
	}
	if command == "seed-demo" && !demo {
		return operatorInputError("enable ONES_DEMO=1 before seeding demo data")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return operatorInputError("invalid ONES_DATABASE_URL")
	}
	defer db.Close()
	db.SetMaxOpenConns(16)
	db.SetMaxIdleConns(8)
	db.SetConnMaxLifetime(30 * time.Minute)

	ctx, cancel := context.WithTimeout(processContext, 30*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		if processContext.Err() != nil && command != "migrate" {
			return nil
		}
		return processFailure{operation: "connect_postgres", cause: err}
	}
	if requiresRuntimeSchema(command) {
		if err := store.CheckRuntimeSchema(ctx, db); err != nil {
			if processContext.Err() != nil {
				return nil
			}
			return processFailure{operation: "check_runtime_schema", cause: err}
		}
	}
	switch command {
	case "migrate":
		migrationContext, cancelMigration := context.WithTimeout(processContext, migrationTimeout)
		defer cancelMigration()
		return store.Migrate(migrationContext, db)
	case "bootstrap-local":
		return store.BootstrapLocal(ctx, db)
	case "seed-demo":
		return store.SeedDemo(ctx, db)
	case "grant-tenant-admin":
		return store.New(db).GrantTenantAdmin(ctx, args[1], args[2])
	case "bind-member-oidc":
		return store.New(db).BindMemberOIDC(ctx, args[1], args[2], args[3], args[4])
	case "deliver-events":
		return deliverEvents(store.New(db))
	case "relay-events":
		return runEventRelay(processContext, store.New(db), eventConfig)
	case "project-events":
		return runEventProjection(processContext, store.New(db), eventConfig)
	case "rebuild-event-projection":
		return rebuildEventProjection(processContext, store.New(db), os.Stdout)
	case "inspect-event-pipeline":
		return inspectEventPipeline(ctx, store.New(db), eventConfig, os.Stdout)
	case "run-automation":
		return runAutomation(store.New(db))
	case "run-space-template-sync":
		return runSpaceTemplateSync(store.New(db))
	case "run-workflow-jobs":
		stopWorkers := startWorkflowJobs(processContext, store.New(db))
		<-processContext.Done()
		stopWorkers()
		return nil
	default:
		return serve(ctx, db, demo, inlineWorkflowJobs)
	}
}

func requiresRuntimeSchema(command string) bool {
	switch command {
	case "serve", "run-workflow-jobs", "deliver-events", "run-automation", "run-space-template-sync", "relay-events", "project-events", "rebuild-event-projection":
		return true
	default:
		return false
	}
}

func parseMigrationTimeout(value string) (time.Duration, error) {
	if value == "" {
		return 30 * time.Second, nil
	}
	timeout, err := time.ParseDuration(value)
	if err != nil || timeout <= 0 {
		return 0, operatorInputError("ONES_MIGRATION_TIMEOUT must be a positive Go duration")
	}
	return timeout, nil
}

func serve(ctx context.Context, db *sql.DB, demo, inlineWorkflowJobs bool) error {
	webhookSigningKey, err := readWebhookSigningKey()
	if err != nil {
		return err
	}
	address := os.Getenv("ONES_HTTP_ADDR")
	if address == "" {
		address = "127.0.0.1:8080"
	}
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return operatorInputError("invalid ONES_HTTP_ADDR")
	}
	if demo && !net.ParseIP(host).IsLoopback() {
		return operatorInputError("ONES_DEMO=1 requires a loopback IP in ONES_HTTP_ADDR")
	}
	memberLogin, err := loadMemberOIDC(demo)
	if err != nil {
		return processFailure{operation: "configure_member_oidc", cause: err}
	}

	config := api.Config{
		TenantID:          os.Getenv("ONES_TENANT_ID"),
		MemberID:          os.Getenv("ONES_MEMBER_ID"),
		BearerToken:       os.Getenv("ONES_API_TOKEN"),
		Demo:              demo,
		WebhookSigningKey: webhookSigningKey,
		MemberOIDC:        memberLogin,
	}
	if demo && config.TenantID == "" && config.MemberID == "" {
		local, err := store.LocalBootstrapPrincipal(ctx, db)
		if err != nil {
			return err
		}
		config.TenantID, config.MemberID = local.TenantID, local.MemberID
	}
	if !demo && config.BearerToken != "" && len(config.BearerToken) < 32 {
		return operatorInputError("ONES_API_TOKEN must contain at least 32 characters")
	}

	filters := []kratoshttp.FilterFunc{api.AccessLogFilter(slog.Default().With("component", "api"))}
	if demo {
		filters = append(filters, localHostsOnly)
	}
	server := kratoshttp.NewServer(kratoshttp.Address(address), kratoshttp.Timeout(10*time.Second), kratoshttp.Filter(filters...))
	repo := store.New(db)
	if err := api.Register(server, repo, config); err != nil {
		return processFailure{operation: "register_api", cause: err}
	}
	if inlineWorkflowJobs {
		stopWorkers := startWorkflowJobs(context.Background(), repo)
		defer stopWorkers()
	}
	return kratos.New(kratos.Name("ones-api"), kratos.Server(server)).Run()
}

func localHostsOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		if name, _, err := net.SplitHostPort(host); err == nil {
			host = name
		}
		if host == "localhost" || net.ParseIP(host).IsLoopback() {
			next.ServeHTTP(w, r)
			return
		}
		http.Error(w, "demo requires a local request host", http.StatusForbidden)
	})
}
