package bench

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"time"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/api"
	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/domain/identity"
	"ones.local/backend/internal/domain/notification"
	"ones.local/backend/internal/domain/openplatform"
	domainplanning "ones.local/backend/internal/domain/planning"
	domainsearch "ones.local/backend/internal/domain/search"
	domainworkitem "ones.local/backend/internal/domain/workitem"
	"ones.local/backend/internal/planningkit"
	platformdb "ones.local/backend/internal/platform/db"
	querymetrics "ones.local/backend/internal/query/metrics"
	querypanorama "ones.local/backend/internal/query/panorama"
	queryschedule "ones.local/backend/internal/query/schedule"
	querysearch "ones.local/backend/internal/query/search"
	queryviews "ones.local/backend/internal/query/views"
	queryworkitem "ones.local/backend/internal/query/workitem"
	"ones.local/backend/internal/store"
)

// ReadBenchOptions controls `ones bench-run`.
type ReadBenchOptions struct {
	Scenarios   []string      // empty => all scenarios (store + http control)
	Duration    time.Duration // per (scenario, identity) run duration; default 5s
	MinIters    int           // minimum iterations per (scenario, identity); default 3
	MaxIters    int           // maximum iterations per (scenario, identity); default 300
	IncludeHTTP bool          // include HTTP comparison control scenarios; default true
	ExplainSlow bool          // capture over-target SQL and hierarchy child query plans; default true
	GitCommit   string        // optional override; auto-detected if empty
}

// IdentityResult holds latency percentiles and row counts for one (scenario, identity) pair.
type IdentityResult struct {
	Identity   string  `json:"identity"`
	Applicable bool    `json:"applicable"`
	Note       string  `json:"note,omitempty"`
	Iterations int     `json:"iterations"`
	P50Ms      float64 `json:"p50Ms"`
	P95Ms      float64 `json:"p95Ms"`
	P99Ms      float64 `json:"p99Ms"`
	MinMs      float64 `json:"minMs"`
	MaxMs      float64 `json:"maxMs"`
	AvgMs      float64 `json:"avgMs"`
	AvgRows    float64 `json:"avgRows"`
	Passed     bool    `json:"passed"`
	Errors     int     `json:"errors,omitempty"`
	LastError  string  `json:"lastError,omitempty"`

	SlowExplains      []ExplainCapture `json:"slowExplains,omitempty"`
	HierarchyExplains []ExplainCapture `json:"hierarchyExplains,omitempty"`
}

// ScenarioResult groups results across all three identities for one benchmark scenario.
type ScenarioResult struct {
	Name        string           `json:"name"`
	Label       string           `json:"label"`
	Transport   string           `json:"transport"` // "store" or "http"
	TargetP95Ms float64          `json:"targetP95Ms"`
	Identities  []IdentityResult `json:"identities"`
}

// MachineInfo captures host & PostgreSQL runtime metadata for reproducible benchmark reports.
type MachineInfo struct {
	OS                string `json:"os"`
	Arch              string `json:"arch"`
	NumCPU            int    `json:"numCpu"`
	GoVersion         string `json:"goVersion"`
	PostgresVersion   string `json:"postgresVersion"`
	SharedBuffers     string `json:"sharedBuffers"`
	WorkMem           string `json:"workMem"`
	EffectiveCache    string `json:"effectiveCacheSize"`
	MaxConnections    string `json:"maxConnections"`
	DatabaseSizeBytes int64  `json:"databaseSizeBytes"`
	DatabaseSizeHuman string `json:"databaseSizeHuman"`
}

// ReadBenchReport is the full structured report written as both .md and .json.
type ReadBenchReport struct {
	GeneratedAt     time.Time            `json:"generatedAt"`
	GitCommit       string               `json:"gitCommit"`
	Scale           string               `json:"scale"`
	Seed            int64                `json:"seed"`
	DurationSeconds float64              `json:"durationSeconds"`
	Machine         MachineInfo          `json:"machine"`
	RowCounts       map[string]int64     `json:"rowCounts"`
	Scenarios       []ScenarioResult     `json:"scenarios"`
	Comparison      *ReadBenchComparison `json:"comparison,omitempty"`
}

type benchIdentity struct {
	name      string
	principal store.Principal
	token     string
	isApp     bool
}

func (id benchIdentity) viewsCaller() (queryviews.Caller, error) {
	subject, err := id.principal.AuthorizationSubject()
	if err != nil {
		return queryviews.Caller{}, err
	}
	if id.isApp {
		return queryviews.InstallationCaller(subject, sha256.Sum256([]byte(id.token))), nil
	}
	return queryviews.MemberCaller(subject), nil
}

func (id benchIdentity) metricsCaller() (querymetrics.Caller, error) {
	subject, err := id.principal.AuthorizationSubject()
	if err != nil {
		return querymetrics.Caller{}, err
	}
	if id.isApp {
		return querymetrics.InstallationCaller(subject, sha256.Sum256([]byte(id.token))), nil
	}
	return querymetrics.MemberCaller(subject), nil
}

func (id benchIdentity) workItemActor() (domainworkitem.Actor, error) {
	subject, err := id.principal.AuthorizationSubject()
	if err != nil {
		return domainworkitem.Actor{}, err
	}
	actor := domainworkitem.Actor{Subject: subject, RequestID: id.principal.RequestID}
	if id.isApp {
		actor.Bearer, err = authz.NewInstallationBearer(subject, sha256.Sum256([]byte(id.token)))
		if err != nil {
			return domainworkitem.Actor{}, err
		}
	}
	return actor, nil
}

func (id benchIdentity) planningActor() (planningkit.Actor, error) {
	subject, err := id.principal.AuthorizationSubject()
	if err != nil {
		return planningkit.Actor{}, err
	}
	actor := planningkit.Actor{Subject: subject, RequestID: id.principal.RequestID}
	if id.isApp {
		actor.Bearer, err = authz.NewInstallationBearer(subject, sha256.Sum256([]byte(id.token)))
		if err != nil {
			return planningkit.Actor{}, err
		}
	}
	return actor, nil
}

type readScenarioDef struct {
	name        string
	label       string
	transport   string // "store" or "http"
	targetP95Ms float64
	memberOnly  bool

	explainHierarchy bool
	// run executes one sample (or a slice of per-chart durations for multi-chart scenarios).
	run               func(ctx context.Context, repo *store.Store, httpClient *http.Client, baseURL string, id benchIdentity) (sampleLatencies []time.Duration, rowCount int, err error)
	runWorkItem       func(ctx context.Context, workItem *queryworkitem.Service, id benchIdentity) (sampleLatencies []time.Duration, rowCount int, err error)
	runWorkItemDomain func(ctx context.Context, workItem *domainworkitem.Service, id benchIdentity) (sampleLatencies []time.Duration, rowCount int, err error)
	runPlanning       func(ctx context.Context, planningSvc *domainplanning.Service, id benchIdentity) (sampleLatencies []time.Duration, rowCount int, err error)
	runViews          func(ctx context.Context, views *queryviews.Service, id benchIdentity) (sampleLatencies []time.Duration, rowCount int, err error)
	runSchedule       func(ctx context.Context, schedule *queryschedule.Service, id benchIdentity) (sampleLatencies []time.Duration, rowCount int, err error)
	runPanorama       func(ctx context.Context, panorama *querypanorama.Service, id benchIdentity) (sampleLatencies []time.Duration, rowCount int, err error)
	runMetrics        func(ctx context.Context, metrics *querymetrics.Service, id benchIdentity) (sampleLatencies []time.Duration, rowCount int, err error)
	runNotifications  func(ctx context.Context, notifications *notification.Service, id benchIdentity) (sampleLatencies []time.Duration, rowCount int, err error)
}

func (sc readScenarioDef) execute(ctx context.Context, repo *store.Store, workItem *queryworkitem.Service, workItemDomain *domainworkitem.Service, planningSvc *domainplanning.Service, views *queryviews.Service, schedule *queryschedule.Service, panorama *querypanorama.Service, metricsSvc *querymetrics.Service, notifications *notification.Service, httpClient *http.Client, baseURL string, id benchIdentity) ([]time.Duration, int, error) {
	if sc.runWorkItem != nil {
		return sc.runWorkItem(ctx, workItem, id)
	}
	if sc.runWorkItemDomain != nil {
		return sc.runWorkItemDomain(ctx, workItemDomain, id)
	}
	if sc.runPlanning != nil {
		return sc.runPlanning(ctx, planningSvc, id)
	}
	if sc.runSchedule != nil {
		return sc.runSchedule(ctx, schedule, id)
	}
	if sc.runViews != nil {
		return sc.runViews(ctx, views, id)
	}
	if sc.runPanorama != nil {
		return sc.runPanorama(ctx, panorama, id)
	}
	if sc.runMetrics != nil {
		return sc.runMetrics(ctx, metricsSvc, id)
	}
	if sc.runNotifications != nil {
		return sc.runNotifications(ctx, notifications, id)
	}
	return sc.run(ctx, repo, httpClient, baseURL, id)
}

// DefaultFastScenarios is a curated subset of key scenarios designed to finish in well under 5 minutes on S-scale.
var DefaultFastScenarios = []string{
	"project_list_page1",
	"project_query_filtered_sort_p10",
	"cross_project_query_20",
	"panorama_records_100",
	"panorama_metrics_100_2d",
	"project_view_charts",
	"record_detail_and_history",
	"record_plan_critical_path",
	"my_work",
	"notifications_page1",
	"notifications_unread_count",
	"http_project_list_page1",
	"http_notifications_unread_count",
}

// RunReadBench validates that dsn points to ones_bench and executes the read benchmark suite.
func RunReadBench(ctx context.Context, dsn string, opts ReadBenchOptions) (ReadBenchReport, error) {
	if err := ValidateDSN(dsn); err != nil {
		return ReadBenchReport{}, err
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return ReadBenchReport{}, fmt.Errorf("open benchmark database: %w", err)
	}
	defer db.Close()
	db.SetMaxOpenConns(16)
	db.SetMaxIdleConns(8)

	if err := db.PingContext(ctx); err != nil {
		return ReadBenchReport{}, fmt.Errorf("ping benchmark database: %w", err)
	}
	if err := VerifyDatabase(ctx, db); err != nil {
		return ReadBenchReport{}, err
	}
	return runReadBenchOnDB(ctx, db, dsn, opts)
}

func runReadBenchOnDB(ctx context.Context, db *sql.DB, dsn string, opts ReadBenchOptions) (ReadBenchReport, error) {
	started := time.Now()
	if opts.Duration <= 0 {
		opts.Duration = 5 * time.Second
	}
	if opts.MinIters <= 0 {
		opts.MinIters = 3
	}
	if opts.MaxIters <= 0 {
		opts.MaxIters = 300
	}

	manifest, err := LoadManifest(ctx, db)
	if err != nil {
		return ReadBenchReport{}, fmt.Errorf("load bench manifest: %w", err)
	}
	machine, err := collectMachineInfo(ctx, db)
	if err != nil {
		return ReadBenchReport{}, fmt.Errorf("collect machine info: %w", err)
	}
	rowCounts, err := collectRowCounts(ctx, db, manifest.TenantID)
	if err != nil {
		return ReadBenchReport{}, fmt.Errorf("collect row counts: %w", err)
	}
	commit := opts.GitCommit
	if commit == "" {
		commit = detectGitCommit()
	}

	tx := platformdb.NewTxManager(db)
	identityService := identity.NewService(tx, identity.WithProjectMemberDeactivation(
		api.NewDefinitionService(tx, nil).ApplyProjectMemberDeactivation,
	))
	repo := newBenchStore(db)
	viewsSvc := queryviews.NewService(tx)
	scheduleSvc := queryschedule.NewService(tx)
	panoramaSvc := querypanorama.NewService(tx)
	metricsSvc := querymetrics.NewService(tx)
	workItemSvc := queryworkitem.NewService(tx)
	workItemDomainSvc := api.NewWorkItemService(tx, repo)
	planningSvc := api.NewPlanningService(tx)
	planningSvc.BindWorkItemWriter(workItemDomainSvc.Writer())
	notifications := newBenchNotificationService(db)
	identities := []benchIdentity{
		{name: "admin", principal: manifest.Admin, token: BenchAdminToken},
		{name: "restricted_member", principal: manifest.RestrictedMember, token: BenchRestrictedMemberToken},
		{name: "app", principal: manifest.App, token: BenchAppAccessToken, isApp: true},
	}

	// Precompute page-9 cursors for Scenario 2 ("3 个筛选条件 + 自定义字段排序 + 翻到第 10 页")
	// per identity so each benchmark iteration measures deep page-10 latency cleanly.
	p10Query, p10Cursors, p10Depth, err := preparePage10Scenario(ctx, workItemSvc, manifest, identities)
	if err != nil {
		return ReadBenchReport{}, fmt.Errorf("prepare page-10 scenario: %w", err)
	}

	allDefs := buildReadScenarios(manifest, p10Query, p10Cursors, p10Depth, opts.IncludeHTTP)
	selected := filterScenarios(allDefs, opts.Scenarios)
	if len(selected) == 0 {
		return ReadBenchReport{}, fmt.Errorf("no matching scenarios for filter %v", opts.Scenarios)
	}

	// Start in-process Kratos HTTP server only if any HTTP scenario is selected.
	var (
		httpServer *httptest.Server
		httpClient *http.Client
		baseURL    string
	)
	needsHTTP := slices.ContainsFunc(selected, func(d readScenarioDef) bool { return d.transport == "http" })
	if needsHTTP {
		kratosSrv := kratoshttp.NewServer(kratoshttp.Timeout(60 * time.Second))
		platform := openplatform.NewService(tx)
		searchSvc := querysearch.NewService(tx)
		searchWriteSvc := domainsearch.NewService(tx)
		if err := api.Register(kratosSrv, api.Config{
			PlainHTTP:        true,
			HealthCheck:      tx.Ping,
			HolidayCalendars: planningSvc,
			Planning:         api.NewPlanningHTTPService(tx, planningSvc),
			Identity:         identityService,
			Definition:       api.NewDefinitionService(tx, identityService, api.WithDefinitionStore(repo)),
			OpenPlatform:     platform,
			Views:            viewsSvc,
			Schedule:         scheduleSvc,
			Search:           searchSvc,
			SearchWriter:     searchWriteSvc,
			Panorama:         panoramaSvc,
			Metrics:          metricsSvc,
			WorkItemQuery:    workItemSvc,
			WorkItem:         workItemDomainSvc,
			Notifications:    notifications,
			Review:           api.NewReviewService(tx, repo),
			Automation:       api.AutomationHTTPService(api.NewAutomationService(db)),
			CrossSpace:       api.CrossSpaceHTTPService(api.NewCrossSpaceService(db)),
		}); err != nil {
			return ReadBenchReport{}, fmt.Errorf("register benchmark HTTP API: %w", err)
		}
		httpServer = httptest.NewServer(kratosSrv)
		defer httpServer.Close()
		baseURL = httpServer.URL
		httpClient = &http.Client{Timeout: 60 * time.Second}
	}

	// Optional traced DB for automatic EXPLAIN (ANALYZE, BUFFERS) on slow scenarios.
	var (
		tracedDB             *sql.DB
		tracedRepo           *store.Store
		tracedWorkItem       *queryworkitem.Service
		tracedWorkItemDomain *domainworkitem.Service
		tracedPlanning       *domainplanning.Service
		tracedViews          *queryviews.Service
		tracedSchedule       *queryschedule.Service
		tracedPanorama       *querypanorama.Service
		tracedMetrics        *querymetrics.Service
		tracedNotifications  *notification.Service
		tracer               *sqlCaptureTracer
	)
	if opts.ExplainSlow && dsn != "" {
		var openErr error
		tracedDB, tracer, openErr = openTracedDB(dsn)
		if openErr == nil {
			defer tracedDB.Close()
			tracedRepo = newBenchStore(tracedDB)
			tracedTx := platformdb.NewTxManager(tracedDB)
			tracedWorkItem = queryworkitem.NewService(tracedTx)
			tracedWorkItemDomain = api.NewWorkItemService(tracedTx, tracedRepo)
			tracedPlanning = api.NewPlanningService(tracedTx)
			tracedPlanning.BindWorkItemWriter(tracedWorkItemDomain.Writer())
			tracedViews = queryviews.NewService(tracedTx)
			tracedSchedule = queryschedule.NewService(tracedTx)
			tracedPanorama = querypanorama.NewService(tracedTx)
			tracedMetrics = querymetrics.NewService(tracedTx)
			tracedNotifications = newBenchNotificationService(tracedDB)
		}
	}

	results := make([]ScenarioResult, 0, len(selected))
	for _, sc := range selected {
		sr := ScenarioResult{
			Name:        sc.name,
			Label:       sc.label,
			Transport:   sc.transport,
			TargetP95Ms: sc.targetP95Ms,
			Identities:  make([]IdentityResult, 0, len(identities)),
		}
		for _, id := range identities {
			if sc.memberOnly && id.isApp {
				// Confirm member-only endpoint actually rejects app principal as expected.
				note := "member-only endpoint (N/A for app)"
				if sc.transport == "store" {
					if _, _, err := sc.execute(ctx, repo, workItemSvc, workItemDomainSvc, planningSvc, viewsSvc, scheduleSvc, panoramaSvc, metricsSvc, notifications, httpClient, baseURL, id); err == nil {
						note = "UNEXPECTED: app principal was allowed on member-only endpoint"
					}
				}
				sr.Identities = append(sr.Identities, IdentityResult{
					Identity:   id.name,
					Applicable: false,
					Note:       note,
					Passed:     true,
				})
				continue
			}

			res := executeScenarioIdentity(ctx, sc, repo, workItemSvc, workItemDomainSvc, planningSvc, viewsSvc, scheduleSvc, panoramaSvc, metricsSvc, notifications, httpClient, baseURL, id, opts)

			// Trace out of band so collecting SQL and executing EXPLAIN do not affect the measured latency.
			if opts.ExplainSlow && sc.transport == "store" && (!res.Passed || sc.explainHierarchy) && res.Errors == 0 && tracedRepo != nil && tracer != nil {
				tracer.reset(true)
				_, _, traceErr := sc.execute(ctx, tracedRepo, tracedWorkItem, tracedWorkItemDomain, tracedPlanning, tracedViews, tracedSchedule, tracedPanorama, tracedMetrics, tracedNotifications, nil, "", id)
				captured := tracer.snapshot()
				tracer.reset(false)
				if traceErr == nil {
					if !res.Passed {
						res.SlowExplains = captureSlowExplains(ctx, db, captured, 2)
					}
					if sc.explainHierarchy {
						res.HierarchyExplains = captureHierarchyExplain(ctx, db, captured)
					}
				}
			}
			sr.Identities = append(sr.Identities, res)
		}
		results = append(results, sr)
	}

	return ReadBenchReport{
		GeneratedAt:     time.Now().UTC(),
		GitCommit:       commit,
		Scale:           manifest.ScaleName,
		Seed:            manifest.Seed,
		DurationSeconds: time.Since(started).Seconds(),
		Machine:         machine,
		RowCounts:       rowCounts,
		Scenarios:       results,
	}, nil
}

func executeScenarioIdentity(ctx context.Context, sc readScenarioDef, repo *store.Store, workItemSvc *queryworkitem.Service, workItemDomainSvc *domainworkitem.Service, planningSvc *domainplanning.Service, viewsSvc *queryviews.Service, scheduleSvc *queryschedule.Service, panoramaSvc *querypanorama.Service, metricsSvc *querymetrics.Service, notifications *notification.Service, httpClient *http.Client, baseURL string, id benchIdentity, opts ReadBenchOptions) IdentityResult {
	// 1 warm-up call to prime caches / prepared statements (bounded to 60s).
	warmCtx, warmCancel := context.WithTimeout(ctx, 60*time.Second)
	_, _, warmErr := sc.execute(warmCtx, repo, workItemSvc, workItemDomainSvc, planningSvc, viewsSvc, scheduleSvc, panoramaSvc, metricsSvc, notifications, httpClient, baseURL, id)
	warmCancel()
	if warmErr != nil {
		return IdentityResult{
			Identity:   id.name,
			Applicable: true,
			Errors:     1,
			LastError:  warmErr.Error(),
			Passed:     false,
		}
	}

	deadline := time.Now().Add(opts.Duration)
	latencies := make([]float64, 0, 64)
	var totalRows int64
	var errCount int
	var lastErr string
	iters := 0

	for iters < opts.MaxIters {
		if iters >= opts.MinIters && time.Now().After(deadline) {
			break
		}
		iterCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
		samples, rows, err := sc.execute(iterCtx, repo, workItemSvc, workItemDomainSvc, planningSvc, viewsSvc, scheduleSvc, panoramaSvc, metricsSvc, notifications, httpClient, baseURL, id)
		cancel()
		iters++
		if err != nil {
			errCount++
			lastErr = err.Error()
			if errCount >= 3 {
				break
			}
			continue
		}
		totalRows += int64(rows)
		for _, d := range samples {
			latencies = append(latencies, float64(d.Microseconds())/1000.0)
		}
	}

	res := IdentityResult{
		Identity:   id.name,
		Applicable: true,
		Iterations: iters,
		Errors:     errCount,
		LastError:  lastErr,
	}
	if len(latencies) > 0 {
		slices.Sort(latencies)
		res.MinMs = latencies[0]
		res.MaxMs = latencies[len(latencies)-1]
		res.P50Ms = percentile(latencies, 50)
		res.P95Ms = percentile(latencies, 95)
		res.P99Ms = percentile(latencies, 99)
		var sum float64
		for _, v := range latencies {
			sum += v
		}
		res.AvgMs = sum / float64(len(latencies))
		if okIters := iters - errCount; okIters > 0 {
			res.AvgRows = float64(totalRows) / float64(okIters)
		}
		res.Passed = errCount == 0 && res.P95Ms <= sc.targetP95Ms
	}
	return res
}

func percentile(sorted []float64, p float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	if len(sorted) == 1 {
		return sorted[0]
	}
	rank := (p / 100.0) * float64(len(sorted)-1)
	lower := int(math.Floor(rank))
	upper := int(math.Ceil(rank))
	if lower == upper {
		return sorted[lower]
	}
	frac := rank - float64(lower)
	return sorted[lower]*(1-frac) + sorted[upper]*frac
}

func preparePage10Scenario(ctx context.Context, workItemSvc *queryworkitem.Service, m Manifest, identities []benchIdentity) (queryworkitem.RecordQueryInput, map[string]string, int, error) {
	// 3 filter conditions + custom formula field sort, narrowed safely under maxFormulaQueryCandidates=2000
	// while still producing >= 10 pages (500+ rows) in M-scale!
	// In M-scale (50K records -> ~27K requirements):
	//   status IN (development, review) (~55%) * priority=normal (65%) * category=feature (55%) * score>=600 (~17%) ~= 900 rows (18 pages of 50).
	baseQuery := queryworkitem.RecordQueryInput{
		TypeIDs:   []string{"requirement"},
		StatusIDs: []string{"development", "review"},
		Filter: &queryworkitem.RecordQueryFilter{
			All: []queryworkitem.RecordQueryFilter{
				{FieldID: "requirement_priority", Operator: "eq", Value: json.RawMessage(`"normal"`)},
				{FieldID: "requirement_category", Operator: "eq", Value: json.RawMessage(`"feature"`)},
				{FieldID: "requirement_score", Operator: "gte", Value: json.RawMessage(`600`)},
			},
		},
		FormulaSort: &queryworkitem.RecordFormulaSort{FieldID: "requirement_weighted_score", Direction: "desc"},
		Limit:       50,
	}

	// If in L-scale (100K records in proj-0000), raise score threshold slightly to stay < 2000 candidates.
	if m.ScaleName == "L" {
		baseQuery.Filter.All[2].Value = json.RawMessage(`750`)
	}
	// In tiny/S scales, lower score threshold so we still get multiple pages.
	if m.ScaleName == "S" || m.ScaleName == "TEST" {
		baseQuery.Filter.All[2].Value = json.RawMessage(`10`)
	}

	cursors := make(map[string]string, len(identities))
	depth := 1
	for _, id := range identities {
		caller, err := id.viewsCaller()
		if err != nil {
			return queryworkitem.RecordQueryInput{}, nil, 0, fmt.Errorf("build caller for %s: %w", id.name, err)
		}
		cursor := ""
		reached := 1
		for page := 1; page < 10; page++ {
			q := baseQuery
			q.Cursor = cursor
			res, err := workItemSvc.QueryRecords(ctx, caller, m.LargestProjectID, q)
			if err != nil {
				return queryworkitem.RecordQueryInput{}, nil, 0, fmt.Errorf("walk page %d for %s: %w", page, id.name, err)
			}
			if res.NextCursor == "" {
				break
			}
			cursor = res.NextCursor
			reached = page + 1
		}
		cursors[id.name] = cursor
		if reached > depth {
			depth = reached
		}
	}
	return baseQuery, cursors, depth, nil
}

func buildReadScenarios(m Manifest, p10Query queryworkitem.RecordQueryInput, p10Cursors map[string]string, p10Depth int, includeHTTP bool) []readScenarioDef {
	crossCount := min(20, len(m.ProjectIDs))
	crossProjects := make([]queryworkitem.CrossRecordProjectQuery, crossCount)
	for i := 0; i < crossCount; i++ {
		crossProjects[i] = queryworkitem.CrossRecordProjectQuery{ProjectID: m.ProjectIDs[i]}
	}

	defs := []readScenarioDef{
		{
			name:        "project_list_page1",
			label:       "单个项目工作项列表（第一页，默认排序）",
			transport:   "store",
			targetP95Ms: 200,
			runWorkItem: func(ctx context.Context, workItem *queryworkitem.Service, id benchIdentity) ([]time.Duration, int, error) {
				caller, err := id.viewsCaller()
				if err != nil {
					return nil, 0, err
				}
				t0 := time.Now()
				page, err := workItem.QueryRecords(ctx, caller, m.LargestProjectID, queryworkitem.RecordQueryInput{Limit: 50})
				return []time.Duration{time.Since(t0)}, len(page.Items), err
			},
		},
		{
			name:        "project_query_filtered_sort_p10",
			label:       fmt.Sprintf("单项目复杂查询（3 筛选 + 自定义公式排序 + 第 %d 页）", p10Depth),
			transport:   "store",
			targetP95Ms: 300,
			runWorkItem: func(ctx context.Context, workItem *queryworkitem.Service, id benchIdentity) ([]time.Duration, int, error) {
				caller, err := id.viewsCaller()
				if err != nil {
					return nil, 0, err
				}
				q := p10Query
				q.Cursor = p10Cursors[id.name]
				t0 := time.Now()
				page, err := workItem.QueryRecords(ctx, caller, m.LargestProjectID, q)
				return []time.Duration{time.Since(t0)}, len(page.Items), err
			},
		},
		{
			name:        "cross_project_query_20",
			label:       fmt.Sprintf("跨项目工作项查询（%d 个项目）", crossCount),
			transport:   "store",
			targetP95Ms: 500,
			runWorkItem: func(ctx context.Context, workItem *queryworkitem.Service, id benchIdentity) ([]time.Duration, int, error) {
				caller, err := id.viewsCaller()
				if err != nil {
					return nil, 0, err
				}
				t0 := time.Now()
				page, err := workItem.QueryRecordsAcrossProjects(ctx, caller, queryworkitem.CrossProjectRecordQueryInput{
					Projects: crossProjects,
					Limit:    50,
				})
				return []time.Duration{time.Since(t0)}, len(page.Items), err
			},
		},
		{
			name:        "panorama_records_100",
			label:       "全景视图记录查询（100 数据源）",
			transport:   "store",
			targetP95Ms: 1000,
			memberOnly:  true,
			runPanorama: func(ctx context.Context, panorama *querypanorama.Service, id benchIdentity) ([]time.Duration, int, error) {
				subject, err := id.principal.AuthorizationSubject()
				if err != nil {
					return nil, 0, err
				}
				t0 := time.Now()
				page, err := panorama.QueryPanoramaView(ctx, subject, m.PanoramaViewID, querypanorama.ViewQueryInput{Limit: 50})
				return []time.Duration{time.Since(t0)}, len(page.Items), err
			},
		},
		{
			name:        "panorama_metrics_100_2d",
			label:       "全景视图度量查询（100 数据源，二维分组）",
			transport:   "store",
			targetP95Ms: 1500,
			memberOnly:  true,
			runMetrics: func(ctx context.Context, metricsSvc *querymetrics.Service, id benchIdentity) ([]time.Duration, int, error) {
				caller, err := id.metricsCaller()
				if err != nil {
					return nil, 0, err
				}
				t0 := time.Now()
				res, err := metricsSvc.QueryPanoramaMetrics(ctx, caller, m.PanoramaViewID, querymetrics.PanoramaMetricQueryInput{
					Dimensions: []querymetrics.PanoramaMetricDimension{
						{Kind: "column", ColumnID: "col_category"},
						{Kind: "column", ColumnID: "col_priority"},
					},
					Measures: []querymetrics.PanoramaMetricMeasure{
						{ID: "total", Operation: "count"},
						{ID: "sum_score", Operation: "sum", ColumnID: "col_score"},
					},
				})
				return []time.Duration{time.Since(t0)}, len(res.Buckets), err
			},
		},
		{
			name:        "project_view_charts",
			label:       fmt.Sprintf("项目视图图表查询（%d 张图表，单图口径）", len(m.ProjectViewChartIDs)),
			transport:   "store",
			targetP95Ms: 500,
			runMetrics: func(ctx context.Context, metricsSvc *querymetrics.Service, id benchIdentity) ([]time.Duration, int, error) {
				caller, err := id.metricsCaller()
				if err != nil {
					return nil, 0, err
				}
				durs := make([]time.Duration, 0, len(m.ProjectViewChartIDs))
				rows := 0
				for _, cid := range m.ProjectViewChartIDs {
					t0 := time.Now()
					res, err := metricsSvc.QueryProjectViewMetricChart(ctx, caller, m.LargestProjectID, m.ProjectViewID, cid)
					durs = append(durs, time.Since(t0))
					if err != nil {
						return nil, 0, err
					}
					rows += len(res.Buckets)
				}
				return durs, rows, nil
			},
		},
		{
			name:        "metric_board_10_charts",
			label:       fmt.Sprintf("度量看板查询（%d 张图表，单图口径）", len(m.MetricBoardChartIDs)),
			transport:   "store",
			targetP95Ms: 500,
			runMetrics: func(ctx context.Context, metricsSvc *querymetrics.Service, id benchIdentity) ([]time.Duration, int, error) {
				caller, err := id.metricsCaller()
				if err != nil {
					return nil, 0, err
				}
				durs := make([]time.Duration, 0, len(m.MetricBoardChartIDs))
				rows := 0
				for _, cid := range m.MetricBoardChartIDs {
					t0 := time.Now()
					res, err := metricsSvc.QueryMetricBoardChart(ctx, caller, m.MetricBoardID, cid)
					durs = append(durs, time.Since(t0))
					if err != nil {
						return nil, 0, err
					}
					rows += len(res.Buckets)
				}
				return durs, rows, nil
			},
		},
		{
			name:        "record_detail_and_history",
			label:       "工作项详情 + 历史第一页",
			transport:   "store",
			targetP95Ms: 150,
			runWorkItemDomain: func(ctx context.Context, workItem *domainworkitem.Service, id benchIdentity) ([]time.Duration, int, error) {
				actor, err := id.workItemActor()
				if err != nil {
					return nil, 0, err
				}
				t0 := time.Now()
				if _, err := workItem.Record(ctx, actor, m.LargestProjectID, m.DetailRecordID); err != nil {
					return nil, 0, err
				}
				if id.isApp {
					return []time.Duration{time.Since(t0)}, 1, nil
				}
				hist, err := workItem.RecordHistory(ctx, actor, m.LargestProjectID, m.DetailRecordID, domainworkitem.RecordPageQuery{Limit: 20})
				return []time.Duration{time.Since(t0)}, 1 + len(hist.Items), err
			},
		},
		{
			name:        "record_plan_critical_path",
			label:       "计划表（2000 行，带关键路径）",
			transport:   "store",
			targetP95Ms: 500,
			runPlanning: func(ctx context.Context, planningSvc *domainplanning.Service, id benchIdentity) ([]time.Duration, int, error) {
				actor, err := id.planningActor()
				if err != nil {
					return nil, 0, err
				}
				t0 := time.Now()
				plan, err := planningSvc.RecordPlanWithOptions(ctx, actor, m.LargestProjectID, m.PlanRootRecordID, planningkit.RecordPlanOptions{CriticalPath: true})
				return []time.Duration{time.Since(t0)}, len(plan.Rows), err
			},
		},
		{
			name:        "my_work",
			label:       "我的工作",
			transport:   "store",
			targetP95Ms: 300,
			memberOnly:  true,
			runWorkItemDomain: func(ctx context.Context, workItem *domainworkitem.Service, id benchIdentity) ([]time.Duration, int, error) {
				actor, err := id.workItemActor()
				if err != nil {
					return nil, 0, err
				}
				t0 := time.Now()
				page, err := workItem.MyWork(ctx, actor, domainworkitem.MyWorkQuery{Limit: 50})
				return []time.Duration{time.Since(t0)}, len(page.Items), err
			},
		},
		{
			name:        "notifications_page1",
			label:       "通知列表第一页",
			transport:   "store",
			targetP95Ms: 100,
			memberOnly:  true,
			runNotifications: func(ctx context.Context, notifications *notification.Service, id benchIdentity) ([]time.Duration, int, error) {
				t0 := time.Now()
				subject, err := id.principal.AuthorizationSubject()
				if err != nil {
					return nil, 0, err
				}
				page, err := notifications.MemberNotifications(ctx, subject, notification.MemberNotificationQuery{Limit: 20})
				return []time.Duration{time.Since(t0)}, len(page.Items), err
			},
		},
		{
			name:        "notifications_unread_count",
			label:       "通知未读数",
			transport:   "store",
			targetP95Ms: 30,
			memberOnly:  true,
			runNotifications: func(ctx context.Context, notifications *notification.Service, id benchIdentity) ([]time.Duration, int, error) {
				t0 := time.Now()
				subject, err := id.principal.AuthorizationSubject()
				if err != nil {
					return nil, 0, err
				}
				_, err = notifications.CountUnreadMemberNotifications(ctx, subject, "", "")
				return []time.Duration{time.Since(t0)}, 1, err
			},
		},
	}
	defs = append(defs, benchTreeReadScenarios(m)...)

	if includeHTTP {
		httpGetJSON := func(ctx context.Context, client *http.Client, url, token string, dst any) error {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
			if err != nil {
				return err
			}
			req.Header.Set("Authorization", "Bearer "+token)
			resp, err := client.Do(req)
			if err != nil {
				return err
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			if err != nil {
				return err
			}
			if resp.StatusCode != http.StatusOK {
				return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
			}
			if dst != nil {
				return json.Unmarshal(body, dst)
			}
			return nil
		}

		defs = append(defs,
			readScenarioDef{
				name:        "http_project_list_page1",
				label:       "[HTTP 对照] 单项目工作项列表第一页",
				transport:   "http",
				targetP95Ms: 200,
				run: func(ctx context.Context, _ *store.Store, client *http.Client, baseURL string, id benchIdentity) ([]time.Duration, int, error) {
					var page struct {
						Items []json.RawMessage `json:"items"`
					}
					t0 := time.Now()
					err := httpGetJSON(ctx, client, fmt.Sprintf("%s/open/v1/projects/%s/records?limit=50", baseURL, m.LargestProjectID), id.token, &page)
					return []time.Duration{time.Since(t0)}, len(page.Items), err
				},
			},
			readScenarioDef{
				name:        "http_record_detail_and_history",
				label:       "[HTTP 对照] 工作项详情 + 历史第一页",
				transport:   "http",
				targetP95Ms: 150,
				run: func(ctx context.Context, _ *store.Store, client *http.Client, baseURL string, id benchIdentity) ([]time.Duration, int, error) {
					var hist struct {
						Items []json.RawMessage `json:"items"`
					}
					t0 := time.Now()
					if err := httpGetJSON(ctx, client, fmt.Sprintf("%s/open/v1/projects/%s/records/%s", baseURL, m.LargestProjectID, m.DetailRecordID), id.token, nil); err != nil {
						return nil, 0, err
					}
					if id.isApp {
						return []time.Duration{time.Since(t0)}, 1, nil
					}
					err := httpGetJSON(ctx, client, fmt.Sprintf("%s/open/v1/projects/%s/records/%s/history?limit=20", baseURL, m.LargestProjectID, m.DetailRecordID), id.token, &hist)
					return []time.Duration{time.Since(t0)}, 1 + len(hist.Items), err
				},
			},
			readScenarioDef{
				name:        "http_record_plan_critical_path",
				label:       "[HTTP 对照] 计划表（带关键路径）",
				transport:   "http",
				targetP95Ms: 500,
				run: func(ctx context.Context, _ *store.Store, client *http.Client, baseURL string, id benchIdentity) ([]time.Duration, int, error) {
					var plan struct {
						Rows []json.RawMessage `json:"rows"`
					}
					t0 := time.Now()
					err := httpGetJSON(ctx, client, fmt.Sprintf("%s/open/v1/projects/%s/records/%s/plan?criticalPath=true", baseURL, m.LargestProjectID, m.PlanRootRecordID), id.token, &plan)
					return []time.Duration{time.Since(t0)}, len(plan.Rows), err
				},
			},
			readScenarioDef{
				name:        "http_notifications_page1",
				label:       "[HTTP 对照] 通知列表第一页",
				transport:   "http",
				targetP95Ms: 100,
				memberOnly:  true,
				run: func(ctx context.Context, _ *store.Store, client *http.Client, baseURL string, id benchIdentity) ([]time.Duration, int, error) {
					var page struct {
						Items []json.RawMessage `json:"items"`
					}
					t0 := time.Now()
					err := httpGetJSON(ctx, client, fmt.Sprintf("%s/open/v1/me/notifications?limit=20", baseURL), id.token, &page)
					return []time.Duration{time.Since(t0)}, len(page.Items), err
				},
			},
			readScenarioDef{
				name:        "http_notifications_unread_count",
				label:       "[HTTP 对照] 通知未读数",
				transport:   "http",
				targetP95Ms: 30,
				memberOnly:  true,
				run: func(ctx context.Context, _ *store.Store, client *http.Client, baseURL string, id benchIdentity) ([]time.Duration, int, error) {
					t0 := time.Now()
					err := httpGetJSON(ctx, client, fmt.Sprintf("%s/open/v1/me/notifications/unread-count", baseURL), id.token, nil)
					return []time.Duration{time.Since(t0)}, 1, err
				},
			},
		)
	}
	return defs
}

func filterScenarios(all []readScenarioDef, requested []string) []readScenarioDef {
	if len(requested) == 0 {
		return all
	}
	want := make(map[string]bool, len(requested))
	for _, r := range requested {
		r = strings.TrimSpace(r)
		if r == "all" || r == "*" {
			return all
		}
		if r == "fast" {
			for _, f := range DefaultFastScenarios {
				want[f] = true
			}
			continue
		}
		if r != "" {
			want[r] = true
		}
	}
	var out []readScenarioDef
	for _, d := range all {
		if want[d.name] {
			out = append(out, d)
		}
	}
	return out
}

func collectMachineInfo(ctx context.Context, db *sql.DB) (MachineInfo, error) {
	info := MachineInfo{
		OS:        runtime.GOOS,
		Arch:      runtime.GOARCH,
		NumCPU:    runtime.NumCPU(),
		GoVersion: runtime.Version(),
	}
	_ = db.QueryRowContext(ctx, `SELECT version()`).Scan(&info.PostgresVersion)
	_ = db.QueryRowContext(ctx, `SHOW shared_buffers`).Scan(&info.SharedBuffers)
	_ = db.QueryRowContext(ctx, `SHOW work_mem`).Scan(&info.WorkMem)
	_ = db.QueryRowContext(ctx, `SHOW effective_cache_size`).Scan(&info.EffectiveCache)
	_ = db.QueryRowContext(ctx, `SHOW max_connections`).Scan(&info.MaxConnections)
	_ = db.QueryRowContext(ctx, `SELECT pg_database_size(current_database()), pg_size_pretty(pg_database_size(current_database()))`).
		Scan(&info.DatabaseSizeBytes, &info.DatabaseSizeHuman)
	return info, nil
}

func detectGitCommit() string {
	cmd := exec.Command("git", "rev-parse", "--short", "HEAD")
	if out, err := cmd.Output(); err == nil {
		if rev := strings.TrimSpace(string(out)); rev != "" {
			return rev
		}
	}
	if rev := os.Getenv("ONES_BENCH_COMMIT"); rev != "" {
		return rev
	}
	return "unknown"
}

// ParseScenarioList splits a comma-separated --scenarios argument.
func ParseScenarioList(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.EqualFold(raw, "all") {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// ErrNoBenchScenarios is returned when --scenarios matches no known benchmark scenario.
var ErrNoBenchScenarios = errors.New("no matching benchmark scenarios")
