package api

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"net/http"
	"net/netip"
	"slices"
	"strings"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	contract "ones.local/backend/api"
	automationapi "ones.local/backend/internal/api/automation"
	crossspaceapi "ones.local/backend/internal/api/crossspace"
	definitionapi "ones.local/backend/internal/api/definition"
	identityapi "ones.local/backend/internal/api/identity"
	importexportapi "ones.local/backend/internal/api/importexport"
	metricsapi "ones.local/backend/internal/api/metrics"
	notificationapi "ones.local/backend/internal/api/notification"
	openplatformapi "ones.local/backend/internal/api/openplatform"
	panoramaapi "ones.local/backend/internal/api/panorama"
	planningapi "ones.local/backend/internal/api/planning"
	reviewapi "ones.local/backend/internal/api/review"
	scheduleapi "ones.local/backend/internal/api/schedule"
	searchapi "ones.local/backend/internal/api/search"
	viewsapi "ones.local/backend/internal/api/views"
	workitemapi "ones.local/backend/internal/api/workitem"
	workitemqueryapi "ones.local/backend/internal/api/workitemquery"
	querymetrics "ones.local/backend/internal/app/query/metrics"
	querypanorama "ones.local/backend/internal/app/query/panorama"
	queryschedule "ones.local/backend/internal/app/query/schedule"
	querysearch "ones.local/backend/internal/app/query/search"
	queryviews "ones.local/backend/internal/app/query/views"
	queryworkitem "ones.local/backend/internal/app/query/workitem"
	"ones.local/backend/internal/domain/agent"
	domainidentity "ones.local/backend/internal/domain/identity"
	domainopenplatform "ones.local/backend/internal/domain/openplatform"
	domainsearch "ones.local/backend/internal/domain/search"
	domainworkitem "ones.local/backend/internal/domain/workitem"
	"ones.local/backend/internal/kernel/authz"
	"ones.local/backend/internal/kernel/authzread"
	platformconfig "ones.local/backend/internal/platform/config"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/errs"
)

// Config holds deployment-specific dependencies and settings for the HTTP surface.
type Config struct {
	// TrustedAuthProxyCIDRs lists the HTTP peers allowed to forward public auth client IPs.
	TrustedAuthProxyCIDRs []netip.Prefix

	// PlainHTTP drops the Secure attribute from cookies, for a loopback listener without TLS.
	PlainHTTP                     bool
	HealthCheck                   func(context.Context) error
	WebhookSigningKey             []byte
	TenantAddresses               platformconfig.TenantAddresses
	TenantLookup                  TenantLookup
	MemberTokenIsHuman            func(context.Context, authz.Subject) (bool, error)
	Agents                        *agent.Service
	PlatformCalendarAuthorization planningapi.PlatformCalendarAuthorization
	Identity                      identityapi.Service
	Definition                    definitionapi.Service
	ImportExport                  importexportapi.Service
	Review                        reviewapi.Service
	// HolidayCalendars serves the regional holiday calendar routes owned by
	// the planning bounded context.
	HolidayCalendars planningapi.HolidayCalendarStore
	// WorkCalendars, PlanningTeams, WorkTime, DateRuleBindings, PersonalPlan,
	// and Planning serve the routes owned by the planning domain.
	WorkCalendars      planningapi.WorkCalendarStore
	PlanningTeams      planningapi.PlanningTeamStore
	WorkTime           planningapi.WorkTimeStore
	DateRuleBindings   planningapi.DateRuleBindingsStore
	PersonalPlan       planningapi.PersonalPlanStore
	TaskTemplates      planningapi.TaskTemplatesStore
	NodeTasks          planningapi.NodeTasksStore
	RecordPlan         planningapi.RecordPlanStore
	PlanBaselines      planningapi.PlanBaselinesStore
	RecordPlanDraft    planningapi.RecordPlanDraftStore
	CrossProjectPlan   planningapi.CrossProjectPlanStore
	RecordPlanSchedule planningapi.RecordPlanScheduleStore
	Planning           planningapi.Service
	OpenPlatform       openplatformapi.Service
	Automation         automationapi.Service
	CrossSpace         crossspaceapi.Service
	Notifications      notificationapi.Service
	// Views serves the read-only project views listing, detail, and tree query
	// routes owned by internal/app/query/views.
	Views viewsapi.Reader
	// ViewsWrite serves the views, panorama views, metric boards/charts/snapshots,
	// and related-view-settings write domain owned by internal/domain/views.
	ViewsWrite viewsapi.WriteService
	// Schedule serves the read-only project view schedule (Gantt) query route
	// owned by internal/app/query/schedule.
	Schedule scheduleapi.Reader
	// Search serves the read-only global search, suggestion, and recent item
	// routes owned by internal/app/query/search.
	Search searchapi.Reader
	// SearchWriter serves the mutating recent search item route owned by
	// internal/domain/search.
	SearchWriter searchapi.Writer
	// Panorama serves the read-only panorama view query, workload timeline,
	// workload navigation, and workload source options routes owned by
	// internal/app/query/panorama.
	Panorama panoramaapi.Reader
	// Metrics serves the 14 read-only metric query, drilldown, snapshot read,
	// and CSV export routes owned by internal/app/query/metrics.
	Metrics metricsapi.Reader
	// WorkItemQuery serves the read-only work-item list, query, cross-project
	// query, and export routes owned by internal/app/query/workitem.
	WorkItemQuery workitemqueryapi.Reader
	// WorkItem serves the work-item collaboration (comments, followers),
	// project attachments, project role default bindings, record links, and
	// local related view routes owned by internal/domain/workitem.
	WorkItem workitemapi.Service
}

// NewMemberTokenHumanCheck checks the resolved membership, including for tokens
// issued before agent member tokens became read-only.
func NewMemberTokenHumanCheck(db *sql.DB) func(context.Context, authz.Subject) (bool, error) {
	return func(ctx context.Context, member authz.Subject) (bool, error) {
		return authzread.IsHumanMember(ctx, db, member)
	}
}

// NewViewsReader constructs the read-only views query service backed by db.
func NewViewsReader(db *sql.DB) viewsapi.Reader {
	return queryviews.NewService(platformdb.NewTxManager(db))
}

// NewScheduleReader constructs the read-only schedule query service backed by db.
func NewScheduleReader(db *sql.DB) scheduleapi.Reader {
	return queryschedule.NewService(platformdb.NewTxManager(db))
}

// NewSearchReader constructs the read-only search query service backed by db.
func NewSearchReader(db *sql.DB) searchapi.Reader {
	return querysearch.NewService(platformdb.NewTxManager(db))
}

// NewSearchWriter constructs the search write service backed by db.
func NewSearchWriter(db *sql.DB) searchapi.Writer {
	return domainsearch.NewService(platformdb.NewTxManager(db))
}

// NewPanoramaReader constructs the read-only panorama query service backed by db.
func NewPanoramaReader(db *sql.DB) panoramaapi.Reader {
	return querypanorama.NewService(platformdb.NewTxManager(db))
}

// NewMetricsReader constructs the read-only metrics query service backed by db.
func NewMetricsReader(db *sql.DB) metricsapi.Reader {
	return querymetrics.NewService(platformdb.NewTxManager(db))
}

// NewWorkItemQueryReader constructs the read-only work-item query/export service backed by db.
func NewWorkItemQueryReader(db *sql.DB) workitemqueryapi.Reader {
	return queryworkitem.NewService(platformdb.NewTxManager(db))
}

type service struct {
	healthCheck                   func(context.Context) error
	holidayCalendars              planningapi.HolidayCalendarStore
	workCalendars                 planningapi.WorkCalendarStore
	planningTeams                 planningapi.PlanningTeamStore
	workTime                      planningapi.WorkTimeStore
	dateRuleBindings              planningapi.DateRuleBindingsStore
	personalPlan                  planningapi.PersonalPlanStore
	taskTemplates                 planningapi.TaskTemplatesStore
	nodeTasks                     planningapi.NodeTasksStore
	recordPlan                    planningapi.RecordPlanStore
	planBaselines                 planningapi.PlanBaselinesStore
	recordPlanDraft               planningapi.RecordPlanDraftStore
	crossProjectPlan              planningapi.CrossProjectPlanStore
	recordPlanSchedule            planningapi.RecordPlanScheduleStore
	planning                      planningapi.Service
	views                         viewsapi.Reader
	viewsWrite                    viewsapi.WriteService
	schedule                      scheduleapi.Reader
	search                        searchapi.Reader
	searchWriter                  searchapi.Writer
	panorama                      panoramaapi.Reader
	metrics                       metricsapi.Reader
	workItemQuery                 workitemqueryapi.Reader
	workItem                      workitemapi.Service
	secureCookies                 bool
	addresses                     platformconfig.TenantAddresses
	tenantLookup                  TenantLookup
	memberTokenIsHuman            func(context.Context, authz.Subject) (bool, error)
	agents                        *agent.Service
	platformCalendarAuthorization planningapi.PlatformCalendarAuthorization
	identity                      identityapi.Service
	importExport                  importexportapi.Service
	review                        reviewapi.Service
	definition                    definitionapi.Service
	webhookKey                    []byte
	openPlatform                  openplatformapi.Service
	automation                    automationapi.Service
	crossSpace                    crossspaceapi.Service
	notifications                 notificationapi.Service

	trustedAuthProxyCIDRs []netip.Prefix
}

// Register attaches the HTTP contract to a Kratos server.
func Register(server *kratoshttp.Server, cfg Config) error {
	if len(cfg.WebhookSigningKey) != 0 && len(cfg.WebhookSigningKey) != 32 {
		return errors.New("api webhook signing key must contain 32 bytes")
	}
	if planningSvc, ok := cfg.Planning.(planningHTTPService); ok {
		if workItemSvc, ok := cfg.WorkItem.(*domainworkitem.Service); ok && workItemSvc != nil {
			planningSvc.BindWorkItemWriter(workItemSvc.Writer())
		}
	}
	svc := service{
		healthCheck:                   cfg.HealthCheck,
		holidayCalendars:              cfg.HolidayCalendars,
		workCalendars:                 cfg.WorkCalendars,
		planningTeams:                 cfg.PlanningTeams,
		workTime:                      cfg.WorkTime,
		dateRuleBindings:              cfg.DateRuleBindings,
		personalPlan:                  cfg.PersonalPlan,
		taskTemplates:                 cfg.TaskTemplates,
		nodeTasks:                     cfg.NodeTasks,
		recordPlan:                    cfg.RecordPlan,
		planBaselines:                 cfg.PlanBaselines,
		recordPlanDraft:               cfg.RecordPlanDraft,
		crossProjectPlan:              cfg.CrossProjectPlan,
		recordPlanSchedule:            cfg.RecordPlanSchedule,
		planning:                      cfg.Planning,
		views:                         cfg.Views,
		viewsWrite:                    cfg.ViewsWrite,
		schedule:                      cfg.Schedule,
		search:                        cfg.Search,
		searchWriter:                  cfg.SearchWriter,
		panorama:                      cfg.Panorama,
		metrics:                       cfg.Metrics,
		workItemQuery:                 cfg.WorkItemQuery,
		workItem:                      cfg.WorkItem,
		secureCookies:                 !cfg.PlainHTTP,
		addresses:                     cfg.TenantAddresses,
		tenantLookup:                  cfg.TenantLookup,
		memberTokenIsHuman:            cfg.MemberTokenIsHuman,
		agents:                        cfg.Agents,
		platformCalendarAuthorization: cfg.PlatformCalendarAuthorization,
		identity:                      cfg.Identity,
		importExport:                  cfg.ImportExport,
		review:                        cfg.Review,
		definition:                    cfg.Definition,
		webhookKey:                    slices.Clone(cfg.WebhookSigningKey),
		openPlatform:                  cfg.OpenPlatform,
		automation:                    cfg.Automation,
		crossSpace:                    cfg.CrossSpace,
		notifications:                 cfg.Notifications,

		trustedAuthProxyCIDRs: cfg.TrustedAuthProxyCIDRs,
	}

	root := server.Route("/", captureAccessLogRoute)
	for _, binding := range authorizationHTTPBindings(svc) {
		root.Handle(binding.entry.Method, binding.entry.Path, restrictRunBearer(binding))
	}
	return nil
}

func (s service) authorizeAuthenticated(
	entry authz.HTTPEntry,
	handle func(ctx kratoshttp.Context, authenticated authenticatedHTTPRequest, subject authz.Subject) error,
) kratoshttp.HandlerFunc {
	allowAgentRead := agentTokenRead(entry)
	return func(ctx kratoshttp.Context) error {
		requestID, err := ensureRequestID(ctx)
		if err != nil {
			return s.storeError(ctx, "", err)
		}
		ctx.Response().Header().Set("Cache-Control", "no-store")
		site, err := s.requestSite(ctx, ctx.Request())
		if err == nil && site.TenantID == "" {
			err = identityapi.ErrUnauthenticated
		}
		var authenticated authenticatedHTTPRequest
		if err == nil && (entry.Credentials == authz.CredentialAgentRuntime || allowsRunBearer(entry)) {
			authenticated, err = s.authenticateAgent(ctx, ctx.Request(), site.TenantID, entry.Credentials)
		} else if err == nil {
			authenticated, err = s.authenticate(ctx, ctx.Request(), site.TenantID)
		}
		subject := authenticated.subject
		if err == nil && (subject.TenantID() != site.TenantID || !subject.MatchesCredential(authenticated.credential)) {
			err = identityapi.ErrUnauthenticated
		}
		if errors.Is(err, identityapi.ErrUnauthenticated) {
			ctx.Response().Header().Set("WWW-Authenticate", "Bearer")
			if entry.Credentials == authz.CredentialAgentRuntime || allowsRunBearer(entry) {
				return writeError(ctx, http.StatusUnauthorized, "unauthenticated", "a valid runtime credential is required")
			}
			return writeError(ctx, http.StatusUnauthorized, "unauthenticated", "a valid session or bearer credential is required")
		}
		if err != nil {
			return s.storeError(ctx, requestID, err)
		}
		authenticated.requestID = requestID
		authenticated.origin = site.Origin
		switch subject.Kind() {
		case authz.Installation:
			captureAccessLogInstallation(ctx, subject.TenantID(), subject.ApplicationID(), subject.InstallationID())
		case authz.Member:
			captureAccessLogMember(ctx, subject.TenantID(), subject.MemberID())
		case authz.Runtime:
			captureAccessLogRuntime(ctx, subject.TenantID(), subject.RuntimeID())
		}
		allowed := entry.AllowsSubject(subject, authenticated.credential)
		if !allowed && authenticated.credential == authz.CredentialInstallationToken {
			return writeError(ctx, http.StatusForbidden, "application_operation_forbidden", "this operation requires a member identity")
		}
		if !isReadMethod(ctx.Request().Method) && authenticated.credential == authz.CredentialMemberSession &&
			!identityapi.ValidSessionCSRF(ctx.Request(), authenticated.sessionToken) {
			return writeError(ctx, http.StatusForbidden, "csrf_token_required", "supply the current session CSRF token")
		}
		for name, values := range ctx.Vars() {
			if len(values) != 1 || !validPathIdentifier(name, values[0]) {
				return writeError(ctx, http.StatusBadRequest, "invalid_path", "invalid resource identifier")
			}
		}
		captureAccessLogResources(ctx)
		if !allowed {
			return writeError(ctx, http.StatusForbidden, "session_required", "sign in with a browser session to manage credentials")
		}
		if authenticated.credential == authz.CredentialMemberToken && !allowAgentRead {
			if s.memberTokenIsHuman == nil {
				return s.storeError(ctx, requestID, errors.New("member token kind lookup is not configured"))
			}
			human, err := s.memberTokenIsHuman(ctx, subject)
			if err != nil {
				return s.storeError(ctx, requestID, err)
			}
			if !human {
				return writeError(ctx, http.StatusForbidden, "agent_token_read_only", "agent member tokens only allow approved read operations")
			}
		}
		return handle(ctx, authenticated, subject)
	}
}

func isReadMethod(method string) bool {
	return method == http.MethodGet || method == http.MethodHead || method == http.MethodOptions
}

type authenticatedHTTPRequest struct {
	origin       string
	subject      authz.Subject
	bearer       authz.InstallationBearer
	credential   authz.CredentialSet
	sessionToken string
	runtimeEpoch int64
	requestID    string
}

func (s service) authenticate(ctx context.Context, request *http.Request, tenantID string) (authenticatedHTTPRequest, error) {
	values := request.Header.Values("Authorization")
	if len(values) == 0 {
		cookies := request.CookiesNamed(identityapi.SessionCookieName(s.secureCookies))
		if len(cookies) != 1 {
			return authenticatedHTTPRequest{}, identityapi.ErrUnauthenticated
		}
		session, err := identityapi.ReadMemberSession(ctx, s.identity, tenantID, cookies[0].Value)
		if err != nil {
			return authenticatedHTTPRequest{}, err
		}
		subject, err := authz.NewMemberSubject(session.TenantID, session.MemberID)
		if err != nil {
			return authenticatedHTTPRequest{}, identityapi.ErrUnauthenticated
		}
		return authenticatedHTTPRequest{
			subject:      subject,
			credential:   authz.CredentialMemberSession,
			sessionToken: cookies[0].Value,
		}, nil
	}
	if len(values) != 1 {
		return authenticatedHTTPRequest{}, identityapi.ErrUnauthenticated
	}
	scheme, token, ok := strings.Cut(values[0], " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return authenticatedHTTPRequest{}, identityapi.ErrUnauthenticated
	}
	var authenticated authenticatedHTTPRequest
	var err error
	switch {
	case strings.HasPrefix(token, domainidentity.MemberAccessTokenPrefix):
		if s.identity == nil {
			return authenticatedHTTPRequest{}, identityapi.ErrUnauthenticated
		}
		authenticated.credential = authz.CredentialMemberToken
		authenticated.subject, err = s.identity.ResolveMemberAccessToken(ctx, tenantID, token)
	case strings.HasPrefix(token, domainopenplatform.ApplicationTokenPrefix):
		if s.openPlatform == nil {
			return authenticatedHTTPRequest{}, identityapi.ErrUnauthenticated
		}
		authenticated.credential = authz.CredentialInstallationToken
		authenticated.bearer, err = s.openPlatform.ResolveApplicationToken(ctx, token)
		if err == nil {
			authenticated.subject = authenticated.bearer.Subject()
			if authenticated.bearer.TokenDigest() != sha256.Sum256([]byte(token)) {
				return authenticatedHTTPRequest{}, identityapi.ErrUnauthenticated
			}
		}
	default:
		return authenticatedHTTPRequest{}, identityapi.ErrUnauthenticated
	}
	if public, ok := errs.As(err); ok && public.Status == http.StatusUnauthorized {
		return authenticatedHTTPRequest{}, identityapi.ErrUnauthenticated
	}
	return authenticated, err
}

func (s service) health(ctx kratoshttp.Context) error {
	ctx.Response().Header().Set("Cache-Control", "no-store")
	if s.healthCheck == nil {
		return ctx.JSON(http.StatusServiceUnavailable, healthResult{Status: "unavailable"})
	}
	if err := s.healthCheck(ctx); err != nil {
		return ctx.JSON(http.StatusServiceUnavailable, healthResult{Status: "unavailable"})
	}
	return ctx.JSON(http.StatusOK, healthResult{Status: "ok"})
}

func (s service) applicationIdentity(ctx kratoshttp.Context, request authenticatedHTTPRequest) error {
	identity, err := s.openPlatform.ApplicationIdentity(ctx, request.bearer)
	if err != nil {
		return s.storeError(ctx, request.requestID, err)
	}
	return ctx.JSON(http.StatusOK, identity)
}

func serveOpenAPI(ctx kratoshttp.Context) error {
	return ctx.Blob(http.StatusOK, "application/yaml; charset=utf-8", contract.OpenAPI())
}

func validRoleAssignments(assignments map[string][]string) bool {
	for roleID, members := range assignments {
		if !validIdentifier(roleID) || members == nil || !validIdentifiers(members) {
			return false
		}
	}
	return true
}

func (s service) storeError(ctx kratoshttp.Context, requestID string, err error) error {
	mapped := errs.MapHTTP(err)
	if mapped.WWWAuthenticate != "" {
		ctx.Response().Header().Set("WWW-Authenticate", mapped.WWWAuthenticate)
	}
	if mapped.Internal {
		logRequestFailure(ctx, "API request failed", requestID, err)
	}
	return writeErrorWithDetails(ctx, mapped.Status, mapped.Code, mapped.Message, mapped.Details)
}

type healthResult struct {
	Status string `json:"status"`
}

type errorResponse = errs.ResponseBody

func writeError(ctx kratoshttp.Context, status int, code, message string) error {
	return writeErrorWithDetails(ctx, status, code, message, nil)
}

func writeErrorWithDetails(ctx kratoshttp.Context, status int, code, message string, details any) error {
	captureAccessLogErrorCode(ctx, code)
	return ctx.JSON(status, errorResponse{
		Code: code, Message: message, RequestID: ctx.Response().Header().Get("X-Request-ID"), Details: details,
	})
}
