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
	"github.com/google/uuid"
	_ "github.com/jackc/pgx/v5/stdlib"

	"ones.local/backend/internal/api"
	"ones.local/backend/internal/app/command/nodecomplete"
	querymetrics "ones.local/backend/internal/app/query/metrics"
	querypanorama "ones.local/backend/internal/app/query/panorama"
	queryschedule "ones.local/backend/internal/app/query/schedule"
	querysearch "ones.local/backend/internal/app/query/search"
	queryviews "ones.local/backend/internal/app/query/views"
	queryworkitem "ones.local/backend/internal/app/query/workitem"
	"ones.local/backend/internal/contracts/workitemcontract"
	"ones.local/backend/internal/domain/crossspace"
	"ones.local/backend/internal/domain/identity"
	"ones.local/backend/internal/domain/openplatform"
	"ones.local/backend/internal/domain/planning"
	domainsearch "ones.local/backend/internal/domain/search"
	domainworkitem "ones.local/backend/internal/domain/workitem"
	kernelevents "ones.local/backend/internal/kernel/events"
	platformconfig "ones.local/backend/internal/platform/config"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/files"
	"ones.local/backend/internal/platform/filestore"
	"ones.local/backend/internal/platform/jobs"
	"ones.local/backend/internal/platform/kafkaevents"
	"ones.local/backend/internal/platform/media"
	"ones.local/backend/internal/platform/schema"
	"ones.local/backend/internal/platform/telemetry"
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
	usage := operatorInputError("usage: ones [serve|run-workflow-jobs|run-file-jobs|run-media-jobs|file-lifecycle|relay-events|project-events|rebuild-event-projection|inspect-event-pipeline|deliver-events|run-automation|migrate|seed-demo|search-reindex [--project=ID]|bench-seed --scale=S|M|M10|L|SQ6 --seed=N|bench-run [--tenant=SLUG] --scenarios=... --duration=...|bench-write [--tenant=SLUG] --duration=60s|bench-fast --seed=42|create-tenant SLUG NAME (--owner-email EMAIL|--owner-login LOGIN) --owner-name NAME|issue-password-setup (--email EMAIL|--phone PHONE|--tenant TENANT --member MEMBER)|create-platform-admin EMAIL NAME|set-account-contact USER_ID (--email EMAIL|--phone PHONE)|import-holidays REGION YEAR FILE_PATH]")
	var reindexProject string
	switch command {
	case "serve", "run-workflow-jobs", "run-file-jobs", "run-media-jobs", "file-lifecycle", "relay-events", "project-events", "rebuild-event-projection", "inspect-event-pipeline", "deliver-events", "run-automation", "migrate", "seed-demo":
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
	case "create-platform-admin":
		if len(args) != 3 {
			return usage
		}
	case "issue-password-setup":
		personal := len(args) == 3 && (args[1] == "--email" || args[1] == "--phone")
		managed := len(args) == 5 && args[1] == "--tenant" && args[3] == "--member"
		if !personal && !managed {
			return usage
		}
	case "set-account-contact":
		if len(args) != 4 || (args[2] != "--email" && args[2] != "--phone") {
			return usage
		}
		if _, err := uuid.Parse(args[1]); err != nil {
			return usage
		}
	case "import-holidays":
		if len(args) != 4 {
			return usage
		}
	case "create-tenant":
		if len(args) != 7 || (args[3] != "--owner-email" && args[3] != "--owner-login") || args[5] != "--owner-name" {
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
	case "run-workflow-jobs", "run-file-jobs", "run-media-jobs", "deliver-events", "run-automation", "relay-events", "project-events", "rebuild-event-projection", "inspect-event-pipeline", "migrate", "search-reindex", "bench-seed", "bench-run", "bench-write", "bench-fast":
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
	if command == "file-lifecycle" {
		return files.WriteLifecycle(ctx, db, cfg.FileUploadTTL, os.Stdout)
	}
	txManager := platformdb.NewTxManager(db)
	events := kernelevents.NewService(txManager)
	crossSpace := api.NewCrossSpaceService(db)
	identities := identity.NewService(txManager, identity.WithProjectMemberDeactivation(
		api.NewDefinitionService(txManager, nil, crossSpace.Hooks()).ApplyProjectMemberDeactivation,
	))
	if requiresRuntimeSchema(command) {
		if err := schema.CheckRuntimeSchema(ctx, db); err != nil {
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
		switch command {
		case "serve", "run-workflow-jobs", "run-file-jobs", "run-media-jobs", "run-automation", "deliver-events":
			var tenants []string
			if !cfg.Worker.MetricTenants.IsEmpty() {
				tenants = strings.Split(cfg.Worker.MetricTenants.Value(), ",")
			}
			if err := tel.RegisterWorkerBacklogObserver(func(ctx context.Context) ([]telemetry.WorkerBacklogSample, error) {
				return observeWorkerBacklog(ctx, db, tenants)
			}); err != nil {
				return processFailure{operation: "register_worker_backlog_metrics", cause: err}
			}
		}
	}
	fileStore, err := openFileStore(ctx, cfg.FileStore)
	if err != nil {
		return processFailure{operation: "configure_filestore", cause: err}
	}

	switch command {
	case "migrate":
		migrationContext, cancelMigration := context.WithTimeout(processContext, cfg.Migrate.Timeout)
		defer cancelMigration()
		return schema.Migrate(migrationContext, db, planning.SeedBuiltinHolidayCalendars)
	case "seed-demo":
		searchWriter := domainsearch.Writer()
		seed := schema.SeedDemo
		if cfg.HTTP.TenantAddresses.Single() {
			seed = schema.SeedDemoForSingleTenant
		}
		return seed(ctx, db,
			func(ctx context.Context, tx *sql.Tx) error {
				return searchWriter.SeedDemoRecordDocuments(ctx, tx, schema.DemoTenantID, schema.DemoProjectID)
			},
			func(ctx context.Context, tx *sql.Tx) error {
				return searchWriter.SeedDemoCatalogDocuments(ctx, tx, schema.DemoTenantID, schema.DemoProjectID)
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
		input := identity.CreateTenantInput{Slug: args[1], Name: args[2], OwnerName: args[6], SingleTenant: cfg.HTTP.TenantAddresses.Single()}
		if args[3] == "--owner-email" {
			input.OwnerEmail = args[4]
		} else {
			input.OwnerLogin = args[4]
		}
		created, err := identities.CreateTenant(ctx, input)
		if err != nil {
			return err
		}
		fmt.Fprintf(os.Stdout, "tenant: %s\nmember: %s\n", created.TenantID, created.MemberID)
		return printPasswordSetup(ctx, os.Stdout, identities, cfg.HTTP.TenantAddresses, created.Setup)
	case "issue-password-setup":
		var setup identity.PasswordSetup
		var err error
		if args[1] == "--tenant" {
			setup, err = identities.OperatorPasswordSetup(ctx, args[2], args[4])
		} else {
			setup, err = identities.OperatorPersonalPasswordSetup(ctx, strings.TrimPrefix(args[1], "--"), args[2])
		}
		if err != nil {
			return err
		}
		return printPasswordSetup(ctx, os.Stdout, identities, cfg.HTTP.TenantAddresses, setup)
	case "create-platform-admin":
		created, err := identities.CreatePlatformAdmin(ctx, args[1], args[2])
		if err != nil {
			return err
		}
		fmt.Fprintf(os.Stdout, "account: %s\n", created.UserID)
		return printPasswordSetup(ctx, os.Stdout, identities, cfg.HTTP.TenantAddresses, created.Setup)
	case "set-account-contact":
		return identities.SetAccountContact(ctx, uuid.MustParse(args[1]), strings.TrimPrefix(args[2], "--"), args[3])
	case "import-holidays":
		return importHolidayCalendarFile(ctx, planning.NewHolidayCalendarService(txManager), args[1], args[2], args[3])
	case "deliver-events":
		return deliverEvents(processContext, db, openplatform.NewService(txManager), cfg)
	case "relay-events":
		return runEventRelay(processContext, events, eventConfig)
	case "project-events":
		return runEventProjection(processContext, events, eventConfig)
	case "rebuild-event-projection":
		return rebuildEventProjection(processContext, events, os.Stdout)
	case "inspect-event-pipeline":
		return inspectEventPipeline(ctx, events, eventConfig, os.Stdout)
	case "run-automation":
		runAutomation(processContext, api.NewAutomationService(db), cfg.Worker)
		return nil
	case "run-media-jobs":
		if fileStore == nil {
			return errors.New("run-media-jobs requires ONES_FILESTORE_DRIVER=s3")
		}
		node, err := media.NewLauncher(cfg.MediaURL, cfg.MediaCA, cfg.MediaCert, cfg.MediaKey)
		if err != nil {
			return err
		}
		worker := media.Worker{DB: db, Files: files.Client{Store: fileStore, Limits: fileLimits(cfg)}, Node: node, Timeout: cfg.Worker.AttemptTimeout}
		jobs.Start(processContext, workerRunnerConfig(cfg.Worker), worker.Queues()...).Wait()
		return nil
	case "run-file-jobs":
		if fileStore == nil {
			return errors.New("run-file-jobs requires ONES_FILESTORE_DRIVER=s3")
		}
		client := files.Client{Store: fileStore, Limits: fileLimits(cfg)}
		jobs.Start(processContext, workerRunnerConfig(cfg.Worker), client.Queues(db)...).Wait()
		return nil
	case "run-workflow-jobs":
		planningService := api.NewPlanningService(txManager)
		definitions := api.NewDefinitionService(txManager, identities, crossSpace.Hooks())
		workItems := api.NewWorkItemService(txManager, crossSpace.Hooks())
		imports := api.NewImportExportService(txManager, workItems, crossSpace.Hooks())
		planningService.BindWorkItemWriter(workItems.Writer())
		stopWorkers := startWorkflowJobs(processContext, cfg.Worker, planningService, crossSpace, definitions, imports, nodecomplete.New(txManager, workItems), identities, api.NewAgentService(txManager))
		<-processContext.Done()
		stopWorkers()
		return nil
	default:
		return serve(txManager, identities, crossSpace, cfg, fileStore)
	}
}

// The setup secret remains in the URL fragment.
func printPasswordSetup(ctx context.Context, output io.Writer, identities *identity.Service, addresses platformconfig.TenantAddresses, setup identity.PasswordSetup) error {
	if setup.Token == "" {
		return nil
	}
	origin := addresses.AccountOrigin()
	if setup.TenantID != "" {
		var err error
		origin, err = identities.OrganizationOrigin(ctx, addresses, setup.TenantID)
		if err != nil {
			return err
		}
	}
	_, err := fmt.Fprintf(output, "login: %s\npassword setup link: %s\nexpires: %s\n",
		setup.Login, platformconfig.PasswordSetupURL(origin, setup.TenantID == "", setup.Token), setup.ExpiresAt.Format(time.RFC3339))
	return err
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
	case "serve", "run-workflow-jobs", "run-file-jobs", "run-media-jobs", "deliver-events", "run-automation", "relay-events", "project-events", "rebuild-event-projection", "search-reindex":
		return true
	default:
		return false
	}
}

func shouldObserveEventBacklog(command string) bool {
	switch command {
	case "serve", "run-workflow-jobs", "run-file-jobs", "run-media-jobs", "deliver-events", "run-automation", "relay-events", "project-events":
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

func serve(txManager *platformdb.TxManager, identities *identity.Service, crossSpace *crossspace.Service, cfg platformconfig.Config, fileStore filestore.Store) error {
	webhookSigningKey := cfg.Webhook.SigningKey.Bytes()
	if cfg.HTTP.TenantAddresses.Single() {
		if _, err := identities.SingleTenant(context.Background()); err != nil {
			return processFailure{operation: "check_tenant_address_mode", cause: err}
		}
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
	workItems := api.NewWorkItemService(txManager, crossSpace.Hooks(), domainworkitem.WithFileStore(fileStore),
		domainworkitem.WithFileLimits(fileLimits(cfg)))
	channelConfig = channelConfig.WithOrganizationOrigin(notificationOrganizationOrigin(cfg.HTTP.TenantAddresses))
	notifications := api.NewNotificationService(txManager, channelConfig, planning.LoadRegionalHolidayLookupTx, workItems.Pipeline())
	domainworkitem.WithNotificationIntentReader(workitemcontract.NotificationIntentReader{
		Seed:           notifications.NotificationActionSeedTx,
		CheckCandidate: notifications.CheckNotificationActionCandidateTx,
	})(workItems)
	apiConfig := api.Config{
		PlainHTTP:                     cfg.HTTP.PlainHTTP,
		HealthCheck:                   txManager.Ping,
		WebhookSigningKey:             webhookSigningKey,
		TenantAddresses:               cfg.HTTP.TenantAddresses,
		TenantLookup:                  identities,
		MemberTokenIsHuman:            api.NewMemberTokenHumanCheck(txManager.DB()),
		Agents:                        api.NewAgentService(txManager),
		PlatformCalendarAuthorization: identities.RequirePlatformAdminSessionTx,
		Identity:                      identities,
		HolidayCalendars:              planningService,
		Planning:                      api.NewPlanningHTTPService(txManager, planningService),
		OpenPlatform:                  openPlatform,
		Views:                         viewsReader,
		ViewsWrite:                    api.NewViewsService(txManager, planning.LoadRegionalHolidayLookupTx, crossSpace.Hooks()),
		Schedule:                      scheduleReader,
		Search:                        searchReader,
		SearchWriter:                  searchWriter,
		Panorama:                      panoramaReader,
		Metrics:                       metricsReader,
		WorkItemQuery:                 workItemQueryReader,
		Notifications:                 notifications,
		Automation:                    api.AutomationHTTPService(api.NewAutomationService(txManager.DB())),
		CrossSpace:                    api.CrossSpaceHTTPService(crossSpace),

		TrustedAuthProxyCIDRs: cfg.HTTP.TrustedAuthProxyCIDRs,
	}

	server := kratoshttp.NewServer(kratoshttp.Address(cfg.HTTP.Addr), kratoshttp.Timeout(cfg.HTTP.Timeout),
		kratoshttp.Filter(api.AccessLogFilter(slog.Default().With("component", "api"))))
	configureHTTPServerTimeouts(server, cfg.HTTP.Timeout)
	definitions := api.NewDefinitionService(txManager, identities, crossSpace.Hooks())
	apiConfig.Definition = definitions
	imports := api.NewImportExportService(txManager, workItems, crossSpace.Hooks())
	apiConfig.ImportExport = imports
	planningService.BindWorkItemWriter(workItems.Writer())
	apiConfig.Review = api.NewReviewService(txManager, workItems)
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
		stopRaw := startWorkflowJobs(context.Background(), cfg.Worker, planningService, crossSpace, definitions, imports, nodecomplete.New(txManager, workItems), identities, apiConfig.Agents)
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
