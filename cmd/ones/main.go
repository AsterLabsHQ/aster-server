package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"strconv"
	"strings"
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
	usage := operatorInputError("usage: ones [serve|run-workflow-jobs|relay-events|project-events|rebuild-event-projection|inspect-event-pipeline|deliver-events|run-automation|migrate|seed-demo|search-reindex [--project=ID]|bench-seed --scale=S|M|L --seed=N|bench-run --scenarios=... --duration=...|bench-write --duration=60s|bench-fast --seed=42|create-tenant SLUG NAME ADMIN_LOGIN ADMIN_NAME|issue-password-setup TENANT_ID MEMBER_ID|grant-tenant-admin TENANT_ID MEMBER_ID|grant-platform-admin TENANT_ID MEMBER_ID|import-holidays REGION YEAR FILE_PATH|bind-member-oidc TENANT_ID MEMBER_ID ISSUER SUBJECT]")
	var reindexProject string
	switch command {
	case "serve", "run-workflow-jobs", "relay-events", "project-events", "rebuild-event-projection", "inspect-event-pipeline", "deliver-events", "run-automation", "migrate", "seed-demo":
		if len(args) > 1 {
			return usage
		}
	case "bench-seed", "bench-run", "bench-write", "bench-fast":
	case "search-reindex":
		if len(args) == 2 {
			var ok bool
			reindexProject, ok = strings.CutPrefix(args[1], "--project=")
			if !ok || reindexProject == "" {
				return usage
			}
		} else if len(args) != 1 {
			return usage
		}
	case "grant-tenant-admin", "grant-platform-admin", "issue-password-setup":
		if len(args) != 3 {
			return usage
		}
	case "import-holidays":
		if len(args) != 4 {
			return usage
		}
	case "create-tenant", "bind-member-oidc":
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
	case "run-workflow-jobs", "relay-events", "project-events", "rebuild-event-projection", "inspect-event-pipeline", "migrate", "search-reindex", "bench-seed", "bench-run", "bench-write", "bench-fast":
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
	if command == "bench-seed" || command == "bench-run" || command == "bench-write" || command == "bench-fast" {
		return runBenchCommand(processContext, command, dsn, args[1:])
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
	case "seed-demo":
		return store.SeedDemo(ctx, db)
	case "search-reindex":
		indexed, err := store.New(db).ReindexSearch(processContext, reindexProject)
		if err != nil {
			return err
		}
		fmt.Fprintf(os.Stdout, "search reindex: projects=%d records=%d catalog=%d\n", indexed.Projects, indexed.Records, indexed.Catalog)
		return nil
	case "create-tenant":
		created, err := store.New(db).CreateTenant(ctx, store.CreateTenantInput{Slug: args[1], Name: args[2], AdminLogin: args[3], AdminName: args[4]})
		if err != nil {
			return err
		}
		fmt.Fprintf(os.Stdout, "tenant: %s\nmember: %s\n", created.TenantID, created.Setup.MemberID)
		printPasswordSetup(os.Stdout, created.Setup)
		return nil
	case "issue-password-setup":
		setup, err := store.New(db).OperatorPasswordSetup(ctx, args[1], args[2])
		if err != nil {
			return err
		}
		printPasswordSetup(os.Stdout, setup)
		return nil
	case "grant-tenant-admin":
		return store.New(db).GrantTenantAdmin(ctx, args[1], args[2])
	case "grant-platform-admin":
		return store.New(db).GrantPlatformAdmin(ctx, args[1], args[2])
	case "import-holidays":
		return importHolidayCalendarFile(ctx, store.New(db), args[1], args[2], args[3])
	case "bind-member-oidc":
		return store.New(db).BindMemberOIDC(ctx, args[1], args[2], args[3], args[4])
	case "deliver-events":
		return deliverEvents(db)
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
	case "run-workflow-jobs":
		stopWorkers := startWorkflowJobs(processContext, store.New(db))
		<-processContext.Done()
		stopWorkers()
		return nil
	default:
		return serve(db, inlineWorkflowJobs)
	}
}

// The link is the path to append to the address where Ones is served; the secret stays in the
// fragment, which browsers send neither to the server nor to other sites.
func printPasswordSetup(output io.Writer, setup store.PasswordSetup) {
	fmt.Fprintf(output, "login: %s\npassword setup link: /#password-setup=%s\nexpires: %s\n",
		setup.Login, setup.Token, setup.ExpiresAt.Format(time.RFC3339))
}

func importHolidayCalendarFile(ctx context.Context, repo *store.Store, region, yearText, path string) error {
	year, err := strconv.Atoi(yearText)
	if err != nil {
		return operatorInputError("YEAR must be an integer")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read holiday file: %w", err)
	}
	var payload struct {
		Region string                     `json:"region"`
		Year   int                        `json:"year"`
		Days   []store.HolidayCalendarDay `json:"days"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return operatorInputError("invalid holiday JSON file")
	}
	if payload.Region != "" && payload.Region != region {
		return operatorInputError("holiday file region does not match command argument")
	}
	if payload.Year != 0 && payload.Year != year {
		return operatorInputError("holiday file year does not match command argument")
	}
	saved, err := repo.OperatorImportHolidayCalendar(ctx, region, year, store.ReplaceHolidayCalendarInput{Days: payload.Days})
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stdout, "holiday calendar: %s %d revision=%d days=%d\n", saved.Region, saved.Year, saved.Revision, len(saved.Days))
	return nil
}

func requiresRuntimeSchema(command string) bool {
	switch command {
	case "serve", "run-workflow-jobs", "deliver-events", "run-automation", "relay-events", "project-events", "rebuild-event-projection", "search-reindex":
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

func serve(db *sql.DB, inlineWorkflowJobs bool) error {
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
	plainHTTP, err := plainHTTPListener(os.Getenv("ONES_PLAIN_HTTP"), host)
	if err != nil {
		return err
	}
	memberLogin, err := loadMemberOIDC(plainHTTP)
	if err != nil {
		return processFailure{operation: "configure_member_oidc", cause: err}
	}
	channelOption, err := readNotificationChannelOption(webhookSigningKey)
	if err != nil {
		return err
	}
	config := api.Config{PlainHTTP: plainHTTP, WebhookSigningKey: webhookSigningKey, MemberOIDC: memberLogin}

	server := kratoshttp.NewServer(kratoshttp.Address(address), kratoshttp.Timeout(10*time.Second),
		kratoshttp.Filter(api.AccessLogFilter(slog.Default().With("component", "api"))))
	repo := store.New(db, channelOption)
	if err := api.Register(server, repo, config); err != nil {
		return processFailure{operation: "register_api", cause: err}
	}
	if inlineWorkflowJobs {
		stopWorkers := startWorkflowJobs(context.Background(), repo)
		defer stopWorkers()
	}
	return kratos.New(kratos.Name("ones-api"), kratos.Server(server)).Run()
}

// Ones expects TLS in front of it. A developer may run it bare on a loopback address, where
// browsers would otherwise refuse the Secure session cookie.
func plainHTTPListener(value, host string) (bool, error) {
	switch value {
	case "":
		return false, nil
	case "1":
		if !net.ParseIP(host).IsLoopback() {
			return false, operatorInputError("ONES_PLAIN_HTTP=1 requires a loopback IP in ONES_HTTP_ADDR")
		}
		return true, nil
	default:
		return false, operatorInputError("ONES_PLAIN_HTTP must be 1 or unset")
	}
}
