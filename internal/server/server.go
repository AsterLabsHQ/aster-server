// Package server registers the HTTP contract, authentication and request
// middleware. Command wiring provides the implementations of the business ports.
package server

import (
	"context"
	"crypto/sha256"
	"errors"
	"net/http"
	"net/netip"
	"slices"
	"strings"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	contract "github.com/AsterLabsHQ/aster-server/api"
	agentbiz "github.com/AsterLabsHQ/aster-server/internal/biz/agent"
	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	importexportbiz "github.com/AsterLabsHQ/aster-server/internal/biz/importexport"
	notificationbiz "github.com/AsterLabsHQ/aster-server/internal/biz/notification"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	metricsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/metrics"
	panoramaquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/panorama"
	schedulequery "github.com/AsterLabsHQ/aster-server/internal/biz/query/schedule"
	searchquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/search"
	viewsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/views"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	reviewbiz "github.com/AsterLabsHQ/aster-server/internal/biz/review"
	searchbiz "github.com/AsterLabsHQ/aster-server/internal/biz/search"
	viewsbiz "github.com/AsterLabsHQ/aster-server/internal/biz/views"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/conf"
	"github.com/AsterLabsHQ/aster-server/internal/server/httpbase"
	agentapi "github.com/AsterLabsHQ/aster-server/internal/service/agent"
	automationapi "github.com/AsterLabsHQ/aster-server/internal/service/automation"
	crossspaceapi "github.com/AsterLabsHQ/aster-server/internal/service/crossspace"
	"github.com/AsterLabsHQ/aster-server/internal/service/httperr"
	identityapi "github.com/AsterLabsHQ/aster-server/internal/service/identity"
	"github.com/AsterLabsHQ/aster-server/internal/service/protohttp"
	routeauth "github.com/AsterLabsHQ/aster-server/internal/service/route"
)

// Config holds deployment-specific dependencies and settings for the HTTP surface.
type Config struct {
	// TrustedAuthProxyCIDRs lists the HTTP peers allowed to forward public auth client IPs.
	TrustedAuthProxyCIDRs []netip.Prefix

	// PlainHTTP drops the Secure attribute from cookies, for a loopback listener without TLS.
	PlainHTTP          bool
	HealthCheck        func(context.Context) error
	WebhookSigningKey  []byte
	WebhookVerifier    openplatformbiz.WebhookVerifier
	TenantAddresses    conf.TenantAddresses
	TenantLookup       TenantLookup
	MemberTokenIsHuman func(context.Context, authz.Subject) (bool, error)
	Agents             agentbiz.Repo
	AgentTools         agentbiz.ToolRepo

	Identity     identitybiz.Repo
	Definition   definitionbiz.Repo
	ImportExport importexportbiz.Repo
	Exports      importexportbiz.ExportRepo
	Review       reviewbiz.Operations
	// HolidayCalendars serves the regional holiday calendar routes defined by
	// the planning bounded context.
	HolidayCalendars planningbiz.HolidayCalendarRepo
	// WorkCalendars, PlanningTeams, WorkTime, DateRuleBindings, PersonalPlan,
	// and Planning serve the routes defined by the planning domain.
	WorkCalendars      planningbiz.WorkCalendarRepo
	PlanningTeams      planningbiz.PlanningTeamRepo
	WorkTime           planningbiz.WorkTimeRepo
	DateRuleBindings   planningbiz.DateRuleBindingsRepo
	PersonalPlan       planningbiz.PersonalPlanRepo
	TaskTemplates      planningbiz.TaskTemplatesRepo
	NodeTasks          planningbiz.NodeTasksRepo
	RecordPlan         planningbiz.RecordPlanRepo
	PlanBaselines      planningbiz.PlanBaselinesRepo
	RecordPlanDraft    planningbiz.RecordPlanDraftOperations
	CrossProjectPlan   planningbiz.CrossProjectPlanRepo
	RecordPlanSchedule planningbiz.RecordPlanScheduleOperations
	Planning           planningbiz.Operations
	OpenPlatform       openplatformbiz.Repo
	Automation         automationapi.Service
	CrossSpace         crossspaceapi.Service
	Notifications      notificationbiz.Repo
	// Views serves the read-only project views listing, detail, and tree query
	// routes defined by internal/biz/query/views.
	Views viewsquery.Reader
	// ViewsWrite serves the views, panorama views, metric boards/charts/snapshots,
	// and related-view-settings writes defined by internal/biz/views.
	ViewsWrite viewsbiz.Repo
	// Schedule serves the read-only project view schedule (Gantt) query route
	// defined by internal/biz/query/schedule.
	Schedule schedulequery.Reader
	// Search serves the read-only global search, suggestion, and recent item
	// routes defined by internal/biz/query/search.
	Search searchquery.Reader
	// SearchWriter serves the mutating recent search item route owned by
	// internal/biz/search.
	SearchWriter searchbiz.Repo
	// Panorama serves the read-only panorama view query, workload timeline,
	// workload navigation, and workload source options routes defined by
	// internal/biz/query/panorama.
	Panorama panoramaquery.Reader
	// Metrics serves the 14 read-only metric query, drilldown, snapshot read,
	// and CSV export routes defined by internal/biz/query/metrics.
	Metrics metricsquery.Reader
	// WorkItemQuery serves the read-only work-item list, query, cross-project
	// query, and export routes defined by internal/biz/query/workitem.
	WorkItemQuery    workitemquery.Reader
	WorkItemProjects workitemquery.ProjectReader
	DelegatedQuery   workitemquery.DelegatedReader
	// WorkItem serves the work-item collaboration (comments, followers),
	// project attachments, project role default bindings, record links, and
	// local related view routes defined by internal/biz/workitem.
	WorkItem          workitembiz.Repo
	WorkItemBatches   workitembiz.BatchRepo
	WorkItemPresets   workitembiz.PresetRepo
	WorkItemSelection workitembiz.SelectionReader
	AgentWorkItems    workitembiz.AgentToolRepo
}

type service struct {
	remoteIdentity     *identityClient
	callers            *callerPolicy
	healthCheck        func(context.Context) error
	holidayCalendars   planningbiz.HolidayCalendarRepo
	workCalendars      planningbiz.WorkCalendarRepo
	planningTeams      planningbiz.PlanningTeamRepo
	workTime           planningbiz.WorkTimeRepo
	dateRuleBindings   planningbiz.DateRuleBindingsRepo
	personalPlan       planningbiz.PersonalPlanRepo
	taskTemplates      planningbiz.TaskTemplatesRepo
	nodeTasks          planningbiz.NodeTasksRepo
	recordPlan         planningbiz.RecordPlanRepo
	planBaselines      planningbiz.PlanBaselinesRepo
	recordPlanDraft    planningbiz.RecordPlanDraftOperations
	crossProjectPlan   planningbiz.CrossProjectPlanRepo
	recordPlanSchedule planningbiz.RecordPlanScheduleOperations
	planning           planningbiz.Operations
	views              viewsquery.Reader
	viewsWrite         viewsbiz.Repo
	schedule           schedulequery.Reader
	search             searchquery.Reader
	searchWriter       searchbiz.Repo
	panorama           panoramaquery.Reader
	metrics            metricsquery.Reader
	workItemQuery      workitemquery.Reader
	workItemProjects   workitemquery.ProjectReader
	delegatedQuery     workitemquery.DelegatedReader
	workItem           workitembiz.Repo
	workItemBatches    workitembiz.BatchRepo
	workItemPresets    workitembiz.PresetRepo
	workItemSelection  workitembiz.SelectionReader
	agentWorkItems     workitembiz.AgentToolRepo
	secureCookies      bool
	addresses          conf.TenantAddresses
	tenantLookup       TenantLookup
	memberTokenIsHuman func(context.Context, authz.Subject) (bool, error)
	agents             agentbiz.Repo
	agentTools         agentbiz.ToolRepo

	identity        identitybiz.Repo
	importExport    importexportbiz.Repo
	exports         importexportbiz.ExportRepo
	review          reviewbiz.Operations
	definition      definitionbiz.Repo
	webhookKey      []byte
	webhookVerifier openplatformbiz.WebhookVerifier
	openPlatform    openplatformbiz.Repo
	automation      automationapi.Service
	crossSpace      crossspaceapi.Service
	notifications   notificationbiz.Repo

	trustedAuthProxyCIDRs []netip.Prefix
}

// Register attaches the HTTP contract to a Kratos server.
func Register(server *kratoshttp.Server, cfg Config) error {
	return registerHTTP(server, cfg, conf.RoleServe, nil, nil)
}

func registerHTTP(server *kratoshttp.Server, cfg Config, role conf.Role, remote *identityClient, callers *callerPolicy) error {
	if len(cfg.WebhookSigningKey) != 0 && len(cfg.WebhookSigningKey) != 32 {
		return errors.New("api webhook signing key must contain 32 bytes")
	}
	svc := service{
		remoteIdentity:     remote,
		callers:            callers,
		healthCheck:        cfg.HealthCheck,
		holidayCalendars:   cfg.HolidayCalendars,
		workCalendars:      cfg.WorkCalendars,
		planningTeams:      cfg.PlanningTeams,
		workTime:           cfg.WorkTime,
		dateRuleBindings:   cfg.DateRuleBindings,
		personalPlan:       cfg.PersonalPlan,
		taskTemplates:      cfg.TaskTemplates,
		nodeTasks:          cfg.NodeTasks,
		recordPlan:         cfg.RecordPlan,
		planBaselines:      cfg.PlanBaselines,
		recordPlanDraft:    cfg.RecordPlanDraft,
		crossProjectPlan:   cfg.CrossProjectPlan,
		recordPlanSchedule: cfg.RecordPlanSchedule,
		planning:           cfg.Planning,
		views:              cfg.Views,
		viewsWrite:         cfg.ViewsWrite,
		schedule:           cfg.Schedule,
		search:             cfg.Search,
		searchWriter:       cfg.SearchWriter,
		panorama:           cfg.Panorama,
		metrics:            cfg.Metrics,
		workItemQuery:      cfg.WorkItemQuery,
		workItemProjects:   cfg.WorkItemProjects,
		delegatedQuery:     cfg.DelegatedQuery,
		workItem:           cfg.WorkItem,
		workItemBatches:    cfg.WorkItemBatches,
		workItemPresets:    cfg.WorkItemPresets,
		workItemSelection:  cfg.WorkItemSelection,
		agentWorkItems:     cfg.AgentWorkItems,
		secureCookies:      !cfg.PlainHTTP,
		addresses:          cfg.TenantAddresses,
		tenantLookup:       cfg.TenantLookup,
		memberTokenIsHuman: cfg.MemberTokenIsHuman,
		agents:             cfg.Agents,
		agentTools:         cfg.AgentTools,

		identity:        cfg.Identity,
		importExport:    cfg.ImportExport,
		exports:         cfg.Exports,
		review:          cfg.Review,
		definition:      cfg.Definition,
		webhookKey:      slices.Clone(cfg.WebhookSigningKey),
		webhookVerifier: cfg.WebhookVerifier,
		openPlatform:    cfg.OpenPlatform,
		automation:      cfg.Automation,
		crossSpace:      cfg.CrossSpace,
		notifications:   cfg.Notifications,

		trustedAuthProxyCIDRs: cfg.TrustedAuthProxyCIDRs,
	}

	endpoints, err := httpEndpoints(svc)
	if err != nil {
		return err
	}
	root := server.Route("/", httpbase.CaptureRoute)
	for _, endpoint := range endpoints {
		if role != conf.RoleServe && conf.Role(endpoint.Owner) != role && endpoint.Path != "/healthz" {
			continue
		}
		root.Handle(endpoint.Method, endpoint.Path, endpoint.Handle)
	}
	return nil
}

func httpEndpoints(svc service) ([]protohttp.Endpoint, error) {
	bindings := authorizationHTTPBindings(svc)
	policies := make([]protohttp.Policy, 0, len(bindings))
	for _, binding := range bindings {
		if !binding.owner.Backend() {
			return nil, errors.New("missing HTTP route owner")
		}
		action := restrictRunBearer(binding)
		if svc.callers != nil {
			action = svc.callers.route(binding.entry, action)
		}
		policies = append(policies, protohttp.Policy{
			Method: binding.entry.Method, Path: binding.entry.Path, Owner: string(binding.owner),
			Action: action,
		})
	}
	return protohttp.Bind(policies)
}

func (s service) authorizeAuthenticated(
	entry routeauth.HTTPEntry,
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
		if err == nil && (entry.Credentials == authz.CredentialAgentRuntime || agentapi.AllowsRunBearer(entry)) {
			authenticated, err = s.authenticateAgent(ctx, ctx.Request(), site.TenantID, entry.Credentials)
		} else if err == nil && s.remoteIdentity != nil {
			authenticated, err = s.remoteIdentity.authenticate(ctx, ctx.Request(), site.TenantID, s.secureCookies)
		} else if err == nil {
			authenticated, err = s.authenticate(ctx, ctx.Request(), site.TenantID)
		}
		subject := authenticated.subject
		if err == nil && (subject.TenantID() != site.TenantID || !subject.MatchesCredential(authenticated.credential)) {
			err = identityapi.ErrUnauthenticated
		}
		if errors.Is(err, errIdentityUnavailable) {
			return writeError(ctx, http.StatusBadGateway, "upstream_unavailable", "the identity service is unavailable")
		}
		if errors.Is(err, identityapi.ErrUnauthenticated) {
			ctx.Response().Header().Set("WWW-Authenticate", "Bearer")
			if entry.Credentials == authz.CredentialAgentRuntime || agentapi.AllowsRunBearer(entry) {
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
	run          agentbiz.RunScope
	runToken     string
	requestID    string
}

func (s service) authenticate(ctx context.Context, request *http.Request, tenantID string) (authenticatedHTTPRequest, error) {
	values := request.Header.Values("Authorization")
	if len(values) == 0 {
		cookies := request.CookiesNamed(identityapi.SessionCookieName(s.secureCookies))
		if len(cookies) != 1 {
			return authenticatedHTTPRequest{}, identityapi.ErrUnauthenticated
		}
		return s.resolveSession(ctx, tenantID, cookies[0].Value)
	}
	if len(values) != 1 {
		return authenticatedHTTPRequest{}, identityapi.ErrUnauthenticated
	}
	scheme, token, ok := strings.Cut(values[0], " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return authenticatedHTTPRequest{}, identityapi.ErrUnauthenticated
	}
	return s.resolveBearer(ctx, tenantID, token)
}

func (s service) resolveSession(ctx context.Context, tenantID, token string) (authenticatedHTTPRequest, error) {
	session, err := identityapi.ReadMemberSession(ctx, s.identity, tenantID, token)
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
		sessionToken: token,
	}, nil
}

func (s service) resolveBearer(ctx context.Context, tenantID, token string) (authenticatedHTTPRequest, error) {
	var authenticated authenticatedHTTPRequest
	var err error
	switch {
	case strings.HasPrefix(token, identitybiz.MemberAccessTokenPrefix):
		if s.identity == nil {
			return authenticatedHTTPRequest{}, identityapi.ErrUnauthenticated
		}
		authenticated.credential = authz.CredentialMemberToken
		authenticated.subject, err = s.identity.ResolveMemberAccessToken(ctx, tenantID, token)
	case strings.HasPrefix(token, openplatformbiz.ApplicationTokenPrefix):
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
	mapped := httperr.MapHTTP(err)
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

type errorResponse = httperr.ResponseBody

func writeError(ctx kratoshttp.Context, status int, code, message string) error {
	return writeErrorWithDetails(ctx, status, code, message, nil)
}

func writeErrorWithDetails(ctx kratoshttp.Context, status int, code, message string, details any) error {
	captureAccessLogErrorCode(ctx, code)
	return ctx.JSON(status, errorResponse{
		Code: code, Message: message, RequestID: ctx.Response().Header().Get("X-Request-ID"), Details: details,
	})
}
