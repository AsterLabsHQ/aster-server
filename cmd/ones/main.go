package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/go-kratos/kratos/v3"
	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	_ "github.com/jackc/pgx/v5/stdlib"

	"ones.local/backend/internal/api"
	"ones.local/backend/internal/crossspacekit"
	"ones.local/backend/internal/domain/crossspace"
	"ones.local/backend/internal/domain/definition"
	"ones.local/backend/internal/domain/identity"
	"ones.local/backend/internal/domain/notification"
	"ones.local/backend/internal/domain/openplatform"
	"ones.local/backend/internal/domain/planning"
	"ones.local/backend/internal/domain/review"
	domainsearch "ones.local/backend/internal/domain/search"
	domainworkitem "ones.local/backend/internal/domain/workitem"
	"ones.local/backend/internal/eventkit"
	"ones.local/backend/internal/kafkaevents"
	platformconfig "ones.local/backend/internal/platform/config"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/telemetry"
	querymetrics "ones.local/backend/internal/query/metrics"
	querypanorama "ones.local/backend/internal/query/panorama"
	queryschedule "ones.local/backend/internal/query/schedule"
	querysearch "ones.local/backend/internal/query/search"
	queryviews "ones.local/backend/internal/query/views"
	queryworkitem "ones.local/backend/internal/query/workitem"
	"ones.local/backend/internal/store"
	"ones.local/backend/internal/usecase/nodecomplete"
	"ones.local/backend/internal/workitemkit"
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

	role, ok := platformconfig.RoleForCommand(command)
	if !ok {
		return usage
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

	cfg, err := platformconfig.Load(role, os.Getenv)
	if err != nil {
		return err
	}
	if command == "bench-seed" || command == "bench-run" || command == "bench-write" || command == "bench-fast" {
		return runBenchCommand(processContext, command, cfg.Database.URL.Value(), args[1:])
	}

	db, err := platformdb.Open("pgx", cfg.Database.URL.Value(), platformdb.PoolConfig{
		MaxOpenConns:    cfg.Database.MaxOpenConns,
		MaxIdleConns:    cfg.Database.MaxIdleConns,
		ConnMaxLifetime: cfg.Database.ConnMaxLifetime,
		ConnMaxIdleTime: cfg.Database.ConnMaxIdleTime,
	})
	if err != nil {
		return operatorInputError("invalid ONES_DATABASE_URL")
	}
	defer db.Close()

	platformdb.SetDefaultSlowTxThreshold(cfg.Telemetry.SlowQueryThreshold)
	tel, err := telemetry.Init(processContext, telemetryConfigFromPlatform(cfg.Role, cfg.Telemetry))
	if err != nil {
		return processFailure{operation: "init_telemetry", cause: err}
	}
	defer func() {
		shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancelShutdown()
		if err := tel.Shutdown(shutdownCtx); err != nil {
			slog.Warn("telemetry shutdown failed", "event", "telemetry.shutdown_failed", "error_type", fmt.Sprintf("%T", err))
		}
	}()
	if _, err := tel.RegisterDBStats(db, string(cfg.Role)); err != nil {
		return processFailure{operation: "register_db_metrics", cause: err}
	}

	ctx, cancel := context.WithTimeout(processContext, cfg.Database.ConnectTimeout)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		if processContext.Err() != nil && command != "migrate" {
			return nil
		}
		return processFailure{operation: "connect_postgres", cause: err}
	}
	txManager := platformdb.NewTxManager(db)
	events := eventkit.NewService(txManager)
	identities := identity.NewService(txManager, identity.WithProjectMemberDeactivation(
		api.NewDefinitionService(txManager, nil).ApplyProjectMemberDeactivation,
	))
	crossSpace := api.NewCrossSpaceService(db)
	if requiresRuntimeSchema(command) {
		if err := store.CheckRuntimeSchema(ctx, db); err != nil {
			if processContext.Err() != nil {
				return nil
			}
			return processFailure{operation: "check_runtime_schema", cause: err}
		}
		if shouldObserveEventBacklog(command) {
			if _, err := tel.RegisterEventBacklogObserver(events.EventBacklogSnapshot); err != nil {
				return processFailure{operation: "register_event_backlog_metrics", cause: err}
			}
		}
	}
	switch command {
	case "migrate":
		migrationContext, cancelMigration := context.WithTimeout(processContext, cfg.Migrate.Timeout)
		defer cancelMigration()
		return store.Migrate(migrationContext, db, planning.SeedBuiltinHolidayCalendars)
	case "seed-demo":
		searchWriter := domainsearch.Writer()
		return store.SeedDemo(ctx, db,
			func(ctx context.Context, tx *sql.Tx) error {
				return searchWriter.SeedDemoRecordDocuments(ctx, tx, store.DemoTenantID, store.DemoProjectID)
			},
			func(ctx context.Context, tx *sql.Tx) error {
				return searchWriter.SeedDemoCatalogDocuments(ctx, tx, store.DemoTenantID, store.DemoProjectID)
			},
		)
	case "search-reindex":
		indexed, err := domainsearch.NewService(txManager).ReindexSearch(processContext, reindexProject)
		if err != nil {
			return err
		}
		fmt.Fprintf(os.Stdout, "search reindex: projects=%d records=%d catalog=%d\n", indexed.Projects, indexed.Records, indexed.Catalog)
		return nil
	case "create-tenant":
		created, err := identities.CreateTenant(ctx, identity.CreateTenantInput{Slug: args[1], Name: args[2], AdminLogin: args[3], AdminName: args[4]})
		if err != nil {
			return err
		}
		fmt.Fprintf(os.Stdout, "tenant: %s\nmember: %s\n", created.TenantID, created.Setup.MemberID)
		printPasswordSetup(os.Stdout, created.Setup)
		return nil
	case "issue-password-setup":
		setup, err := identities.OperatorPasswordSetup(ctx, args[1], args[2])
		if err != nil {
			return err
		}
		printPasswordSetup(os.Stdout, setup)
		return nil
	case "grant-tenant-admin":
		return identities.GrantTenantAdmin(ctx, args[1], args[2])
	case "grant-platform-admin":
		return identities.GrantPlatformAdmin(ctx, args[1], args[2])
	case "import-holidays":
		return importHolidayCalendarFile(ctx, planning.NewHolidayCalendarService(txManager), args[1], args[2], args[3])
	case "bind-member-oidc":
		return identities.BindMemberOIDC(ctx, args[1], args[2], args[3], args[4])
	case "deliver-events":
		return deliverEvents(db, openplatform.NewService(txManager), cfg)
	case "relay-events":
		return runEventRelay(processContext, events, eventConfig)
	case "project-events":
		return runEventProjection(processContext, events, eventConfig)
	case "rebuild-event-projection":
		return rebuildEventProjection(processContext, events, os.Stdout)
	case "inspect-event-pipeline":
		return inspectEventPipeline(ctx, events, eventConfig, os.Stdout)
	case "run-automation":
		return runAutomation(api.NewAutomationService(db), cfg.Worker)
	case "run-workflow-jobs":
		planningService := api.NewPlanningService(txManager)
		repo := newStore(db, crossSpace.Hooks())
		definitions := api.NewDefinitionService(txManager, identities,
			api.WithDefinitionStore(repo),
			definition.WithCrossSpaceHooks(crossSpace.Hooks()),
		)
		imports := api.NewImportExportService(txManager, repo)
		workItems := api.NewWorkItemService(txManager, repo)
		planningService.BindWorkItemWriter(workItems.Writer())
		stopWorkers := startWorkflowJobs(processContext, planningService, crossSpace, definitions, imports, nodecomplete.New(txManager, workItems))
		<-processContext.Done()
		stopWorkers()
		return nil
	default:
		return serve(txManager, identities, crossSpace, cfg)
	}
}

// The link is the path to append to the address where Ones is served; the secret stays in the
// fragment, which browsers send neither to the server nor to other sites.
func printPasswordSetup(output io.Writer, setup identity.PasswordSetup) {
	fmt.Fprintf(output, "login: %s\npassword setup link: /#password-setup=%s\nexpires: %s\n",
		setup.Login, setup.Token, setup.ExpiresAt.Format(time.RFC3339))
}

func newStore(db *sql.DB, hooks crossspacekit.Hooks, opts ...store.StoreOption) *store.Store {
	all := make([]store.StoreOption, 0, len(opts)+7)
	all = append(all, store.WithRegionalHolidays(planningRegionalHolidayReader),
		store.WithNotificationWriter(notification.Writer()), store.WithCrossSpaceHooks(hooks),
		store.WithReviewWriter(review.Writer()),
		store.WithProjectRecordFlowWriter(definition.RecordFlowWriter()),
		store.WithSearchWriter(domainsearch.Writer()),
		store.WithWorkItemWriter(api.WorkItemWriter()))
	all = append(all, opts...)
	return store.New(db, all...)
}

func planningRegionalHolidayReader(ctx context.Context, tx *sql.Tx, region string) (*store.RegionalHolidayLookup, error) {
	lookup, err := planning.LoadRegionalHolidayLookupTx(ctx, tx, region)
	if err != nil || lookup == nil {
		return nil, err
	}
	dst := &store.RegionalHolidayLookup{
		Years: make(map[int]bool, len(lookup.Years)),
		Days:  make(map[int64]store.RegionalHolidayEntry, len(lookup.Days)),
	}
	for year, ok := range lookup.Years {
		dst.Years[year] = ok
	}
	for dayNum, entry := range lookup.Days {
		dst.Days[dayNum] = store.RegionalHolidayEntry{Working: entry.Working, Name: entry.Name}
	}
	return dst, nil
}

type holidayCalendarImporter interface {
	OperatorImportHolidayCalendar(ctx context.Context, region string, year int, input planning.ReplaceHolidayCalendarInput) (planning.HolidayCalendar, error)
}

func importHolidayCalendarFile(ctx context.Context, importer holidayCalendarImporter, region, yearText, path string) error {
	year, err := strconv.Atoi(yearText)
	if err != nil {
		return operatorInputError("YEAR must be an integer")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read holiday file: %w", err)
	}
	var payload struct {
		Region string                        `json:"region"`
		Year   int                           `json:"year"`
		Days   []planning.HolidayCalendarDay `json:"days"`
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
	saved, err := importer.OperatorImportHolidayCalendar(ctx, region, year, planning.ReplaceHolidayCalendarInput{Days: payload.Days})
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

func shouldObserveEventBacklog(command string) bool {
	switch command {
	case "serve", "run-workflow-jobs", "deliver-events", "run-automation", "relay-events", "project-events":
		return true
	default:
		return false
	}
}

func telemetryConfigFromPlatform(role platformconfig.Role, cfg platformconfig.TelemetryConfig) telemetry.Config {
	return telemetry.Config{
		Enabled:             cfg.Enabled,
		ServiceName:         cfg.ServiceName,
		ServiceRole:         string(role),
		OTLPEndpoint:        cfg.OTLPEndpoint,
		OTLPTracesEndpoint:  cfg.OTLPTracesEndpoint,
		OTLPMetricsEndpoint: cfg.OTLPMetricsEndpoint,
		Headers:             cfg.Headers.Value(),
		Insecure:            cfg.Insecure,
		MetricInterval:      cfg.MetricInterval,
		SampleRatio:         cfg.SampleRatio,
		SlowQueryThreshold:  cfg.SlowQueryThreshold,
	}
}

func serve(txManager *platformdb.TxManager, identities *identity.Service, crossSpace *crossspace.Service, cfg platformconfig.Config) error {
	webhookSigningKey := cfg.Webhook.SigningKey.Bytes()
	memberLogin, err := loadMemberOIDC(cfg.OIDC, cfg.HTTP.PlainHTTP)
	if err != nil {
		return processFailure{operation: "configure_member_oidc", cause: err}
	}
	channelConfig, err := readNotificationChannelConfig(webhookSigningKey, cfg.Webhook.NotificationWorkItemURLTemplate)
	if err != nil {
		return err
	}
	planningService := api.NewPlanningService(txManager)
	openPlatform := openplatform.NewService(txManager)
	viewsReader := queryviews.NewService(txManager)
	scheduleReader := queryschedule.NewService(txManager)
	searchReader := querysearch.NewService(txManager)
	searchWriter := domainsearch.NewService(txManager)
	panoramaReader := querypanorama.NewService(txManager)
	metricsReader := querymetrics.NewService(txManager)
	workItemQueryReader := queryworkitem.NewService(txManager)
	repo := newStore(txManager.DB(), crossSpace.Hooks())
	notifications := api.NewNotificationService(txManager, channelConfig, planningRegionalHolidayReader, api.WithNotificationStore(repo))
	apiConfig := api.Config{
		PlainHTTP:         cfg.HTTP.PlainHTTP,
		HealthCheck:       txManager.Ping,
		WebhookSigningKey: webhookSigningKey,
		MemberOIDC:        memberLogin,
		Identity:          identities,
		HolidayCalendars:  planningService,
		Planning:          api.NewPlanningHTTPService(txManager, planningService),
		OpenPlatform:      openPlatform,
		Views:             viewsReader,
		ViewsWrite:        api.NewViewsService(txManager, planningRegionalHolidayReader),
		Schedule:          scheduleReader,
		Search:            searchReader,
		SearchWriter:      searchWriter,
		Panorama:          panoramaReader,
		Metrics:           metricsReader,
		WorkItemQuery:     workItemQueryReader,
		Notifications:     notifications,
		Automation:        api.AutomationHTTPService(api.NewAutomationService(txManager.DB())),
		CrossSpace:        api.CrossSpaceHTTPService(crossSpace),
	}

	server := kratoshttp.NewServer(kratoshttp.Address(cfg.HTTP.Addr), kratoshttp.Timeout(cfg.HTTP.Timeout),
		kratoshttp.Filter(api.AccessLogFilter(slog.Default().With("component", "api"))))
	configureHTTPServerTimeouts(server, cfg.HTTP.Timeout)
	definitions := api.NewDefinitionService(txManager, identities,
		api.WithDefinitionStore(repo),
		definition.WithCrossSpaceHooks(crossSpace.Hooks()),
	)
	apiConfig.Definition = definitions
	imports := api.NewImportExportService(txManager, repo)
	apiConfig.ImportExport = imports
	apiConfig.Review = api.NewReviewService(txManager, repo)
	workItems := api.NewWorkItemService(txManager, repo,
		domainworkitem.WithNotificationIntentReader(workitemkit.NotificationIntentReader{
			Seed:           notifications.NotificationActionSeedTx,
			CheckCandidate: notifications.CheckNotificationActionCandidateTx,
		}))
	apiConfig.WorkItem = workItems
	if err := api.Register(server, apiConfig); err != nil {
		return processFailure{operation: "register_api", cause: err}
	}
	appOpts := []kratos.Option{
		kratos.Name("ones-api"),
		kratos.Server(server),
		kratos.StopTimeout(gracefulStopTimeout(cfg.HTTP.Timeout)),
	}
	if cfg.Serve.InlineWorkflowJobs {
		stopRaw := startWorkflowJobs(context.Background(), planningService, crossSpace, definitions, imports, nodecomplete.New(txManager, workItems))
		var stopOnce sync.Once
		stopWorkers := func() { stopOnce.Do(stopRaw) }
		defer stopWorkers()
		appOpts = append(appOpts, kratos.BeforeStop(func(context.Context) error {
			stopWorkers()
			return nil
		}))
	}
	slog.LogAttrs(context.Background(), slog.LevelInfo, "process configured", cfg.LogAttrs()...)
	return kratos.New(appOpts...).Run()
}

const (
	defaultHTTPReadHeaderTimeout = 10 * time.Second
	defaultHTTPIdleTimeout       = 60 * time.Second
	minHTTPReadTimeout           = 15 * time.Second
	minGracefulStopTimeout       = 15 * time.Second
	maxGracefulStopTimeout       = 20 * time.Second
)

func configureHTTPServerTimeouts(server *kratoshttp.Server, requestTimeout time.Duration) {
	if server == nil || server.Server == nil {
		return
	}
	readTimeout := requestTimeout + 5*time.Second
	if readTimeout < minHTTPReadTimeout {
		readTimeout = minHTTPReadTimeout
	}
	server.ReadHeaderTimeout = defaultHTTPReadHeaderTimeout
	server.ReadTimeout = readTimeout
	server.IdleTimeout = defaultHTTPIdleTimeout
}

func gracefulStopTimeout(requestTimeout time.Duration) time.Duration {
	timeout := requestTimeout + 5*time.Second
	if timeout < minGracefulStopTimeout {
		timeout = minGracefulStopTimeout
	}
	if timeout > maxGracefulStopTimeout {
		timeout = maxGracefulStopTimeout
	}
	return timeout
}
