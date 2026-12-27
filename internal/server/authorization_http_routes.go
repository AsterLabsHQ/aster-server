package server

import (
	"context"
	"net/http"
	"net/url"
	"slices"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	identitypb "github.com/AsterLabsHQ/aster-proto/business/identity/v1"
	insightspb "github.com/AsterLabsHQ/aster-proto/business/insights/v1"
	projectpb "github.com/AsterLabsHQ/aster-proto/business/project/v1"
	workitempb "github.com/AsterLabsHQ/aster-proto/business/workitem/v1"
	sharedidentitypb "github.com/AsterLabsHQ/aster-proto/common/identity/v1"
	sharedinsightspb "github.com/AsterLabsHQ/aster-proto/common/insights/v1"
	sharedprojectpb "github.com/AsterLabsHQ/aster-proto/common/project/v1"
	sharedworkitempb "github.com/AsterLabsHQ/aster-proto/common/workitem/v1"
	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	importexportbiz "github.com/AsterLabsHQ/aster-server/internal/biz/importexport"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	metricsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/metrics"
	searchquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/search"
	viewsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/views"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	reviewbiz "github.com/AsterLabsHQ/aster-server/internal/biz/review"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/conf"
	automationapi "github.com/AsterLabsHQ/aster-server/internal/service/automation"
	crossspaceapi "github.com/AsterLabsHQ/aster-server/internal/service/crossspace"
	identityapi "github.com/AsterLabsHQ/aster-server/internal/service/identity"
	importexportapi "github.com/AsterLabsHQ/aster-server/internal/service/importexport"
	metricsapi "github.com/AsterLabsHQ/aster-server/internal/service/metrics"
	notificationapi "github.com/AsterLabsHQ/aster-server/internal/service/notification"
	openplatformapi "github.com/AsterLabsHQ/aster-server/internal/service/openplatform"
	panoramaapi "github.com/AsterLabsHQ/aster-server/internal/service/panorama"
	planningapi "github.com/AsterLabsHQ/aster-server/internal/service/planning"
	reviewapi "github.com/AsterLabsHQ/aster-server/internal/service/review"
	routeauth "github.com/AsterLabsHQ/aster-server/internal/service/route"
	scheduleapi "github.com/AsterLabsHQ/aster-server/internal/service/schedule"
	searchapi "github.com/AsterLabsHQ/aster-server/internal/service/search"
	viewsapi "github.com/AsterLabsHQ/aster-server/internal/service/views"
	workitemqueryapi "github.com/AsterLabsHQ/aster-server/internal/service/workitemquery"
)

type authorizationHTTPBinding struct {
	owner   conf.Role
	entry   routeauth.HTTPEntry
	handler kratoshttp.HandlerFunc
}

// AuthorizationHTTPEntries returns the same declarations used by Register, in router order.
func AuthorizationHTTPEntries() []routeauth.HTTPEntry {
	bindings := authorizationHTTPBindings(service{})
	entries := make([]routeauth.HTTPEntry, 0, len(bindings))
	for _, binding := range bindings {
		entry := binding.entry
		for index, scopes := range entry.ApplicationScopes {
			entry.ApplicationScopes[index] = slices.Clone(scopes)
		}
		entries = append(entries, entry)
	}
	return entries
}

func authorizationHTTPBindings(svc service) []authorizationHTTPBinding {
	raw := func(binding routeauth.Binding, credentials authz.CredentialSet, handler kratoshttp.HandlerFunc) authorizationHTTPBinding {
		return authorizationHTTPBinding{
			owner: conf.RoleIdentity,
			entry: routeauth.HTTPEntry{
				Binding:     binding,
				Credentials: credentials,
			},
			handler: handler,
		}
	}
	definitionHandler := svc.definitionHandler()
	definitionMember := func(binding routeauth.Binding, handler func(kratoshttp.Context, definitionbiz.Actor) error) authorizationHTTPBinding {
		return svc.bindDefinition(binding, authz.MemberCredentials, handler)
	}
	viewsWriteHandler := svc.viewsWriteHandler()
	viewsMember := func(binding routeauth.Binding, handler func(kratoshttp.Context, viewsmodel.Actor) error) authorizationHTTPBinding {
		return svc.bindViews(binding, authz.MemberCredentials, handler)
	}
	viewsMemberOrInstallation := func(binding routeauth.Binding, handler func(kratoshttp.Context, viewsmodel.Actor) error, applicationScopes ...[]string) authorizationHTTPBinding {
		return svc.bindViews(binding, authz.MemberOrInstallationCredentials, handler, applicationScopes...)
	}
	workItemHandler := svc.workItemHandler()
	workItemMember := func(binding routeauth.Binding, handler func(kratoshttp.Context, workitemmodel.Actor) error) authorizationHTTPBinding {
		return svc.bindWorkItem(binding, authz.MemberCredentials, handler)
	}
	workItemMemberOrInstallation := func(binding routeauth.Binding, handler func(kratoshttp.Context, workitemmodel.Actor) error, applicationScopes ...[]string) authorizationHTTPBinding {
		return svc.bindWorkItem(binding, authz.MemberOrInstallationCredentials, handler, applicationScopes...)
	}
	planningHandler := planningapi.NewHandler(
		svc.holidayCalendars,

		planningapi.WithWorkCalendars(svc.workCalendars),
		planningapi.WithPlanningTeams(svc.planningTeams),
		planningapi.WithWorkTime(svc.workTime),
		planningapi.WithDateRuleBindings(svc.dateRuleBindings),
		planningapi.WithPersonalPlan(svc.personalPlan),
		planningapi.WithTaskTemplates(svc.taskTemplates),
		planningapi.WithNodeTasks(svc.nodeTasks),
		planningapi.WithRecordPlan(svc.recordPlan),
		planningapi.WithPlanBaselines(svc.planBaselines),
		planningapi.WithRecordPlanDraft(svc.recordPlanDraft),
		planningapi.WithCrossProjectPlan(svc.crossProjectPlan),
		planningapi.WithRecordPlanSchedule(svc.recordPlanSchedule),
		planningapi.WithService(svc.planning),
		planningapi.WithErrorCodeObserver(captureAccessLogErrorCode),
		planningapi.WithFailureLogger(logRequestFailure),
	)
	mountPlanning := func(route planningapi.Route) authorizationHTTPBinding {
		return authorizationHTTPBinding{
			owner: conf.RolePlanning,
			entry: route.Entry,
			handler: svc.authorizeAuthenticated(route.Entry, func(ctx kratoshttp.Context, request authenticatedHTTPRequest, subject authz.Subject) error {
				return route.Handler(ctx, subject, request.requestID)
			}),
		}
	}
	mountPlanningActor := func(route planningapi.ActorRoute) authorizationHTTPBinding {
		return authorizationHTTPBinding{
			owner: conf.RolePlanning,
			entry: route.Entry,
			handler: svc.authorizeAuthenticated(route.Entry, func(ctx kratoshttp.Context, authenticated authenticatedHTTPRequest, subject authz.Subject) error {
				return route.Handler(ctx, planningmodel.Actor{Subject: subject, RequestID: authenticated.requestID, Bearer: authenticated.bearer})
			}),
		}
	}
	viewsHandler := viewsapi.NewHandler(
		svc.views,
		viewsapi.WithErrorCodeObserver(captureAccessLogErrorCode),
		viewsapi.WithFailureLogger(logRequestFailure),
	)
	mountViews := func(route viewsapi.Route) authorizationHTTPBinding {
		return authorizationHTTPBinding{
			owner: conf.RoleInsights,
			entry: route.Entry,
			handler: svc.authorizeAuthenticated(route.Entry, func(ctx kratoshttp.Context, authenticated authenticatedHTTPRequest, subject authz.Subject) error {
				var caller viewsquery.Caller
				if authenticated.credential == authz.CredentialInstallationToken {
					caller = viewsquery.InstallationCaller(subject, authenticated.bearer.TokenDigest())
				} else {
					caller = viewsquery.MemberCaller(subject)
				}
				return route.Handler(ctx, caller, authenticated.requestID)
			}),
		}
	}
	searchHandler := searchapi.NewHandler(
		svc.search,
		searchapi.WithWriter(svc.searchWriter),
		searchapi.WithErrorCodeObserver(captureAccessLogErrorCode),
		searchapi.WithFailureLogger(logRequestFailure),
	)
	mountSearch := func(route searchapi.Route) authorizationHTTPBinding {
		return authorizationHTTPBinding{
			owner: conf.RoleInsights,
			entry: route.Entry,
			handler: svc.authorizeAuthenticated(route.Entry, func(ctx kratoshttp.Context, authenticated authenticatedHTTPRequest, subject authz.Subject) error {
				var caller searchquery.Caller
				if authenticated.credential == authz.CredentialInstallationToken {
					caller = searchquery.InstallationCaller(subject, authenticated.bearer.TokenDigest())
				} else {
					caller = searchquery.MemberCaller(subject)
				}
				return route.Handler(ctx, caller, authenticated.requestID)
			}),
		}
	}
	scheduleHandler := scheduleapi.NewHandler(
		svc.schedule,
		scheduleapi.WithErrorCodeObserver(captureAccessLogErrorCode),
		scheduleapi.WithFailureLogger(logRequestFailure),
	)
	workItemQueryHandler := workitemqueryapi.NewHandler(
		svc.workItemQuery,
		workitemqueryapi.WithErrorCodeObserver(captureAccessLogErrorCode),
		workitemqueryapi.WithFailureLogger(logRequestFailure),
	)
	mountWorkItemQuery := func(route workitemqueryapi.Route) authorizationHTTPBinding {
		return authorizationHTTPBinding{
			owner: conf.RoleWorkItem,
			entry: route.Entry,
			handler: svc.authorizeAuthenticated(route.Entry, func(ctx kratoshttp.Context, authenticated authenticatedHTTPRequest, subject authz.Subject) error {
				var caller workitemquery.Caller
				if authenticated.credential == authz.CredentialInstallationToken {
					caller = workitemquery.InstallationCaller(subject, authenticated.bearer.TokenDigest())
				} else {
					caller = workitemquery.MemberCaller(subject)
				}
				return route.Handler(ctx, caller, authenticated.requestID)
			}),
		}
	}
	mountSchedule := func(route scheduleapi.Route) authorizationHTTPBinding {
		return authorizationHTTPBinding{
			owner: conf.RoleInsights,
			entry: route.Entry,
			handler: svc.authorizeAuthenticated(route.Entry, func(ctx kratoshttp.Context, authenticated authenticatedHTTPRequest, subject authz.Subject) error {
				var caller viewsquery.Caller
				if authenticated.credential == authz.CredentialInstallationToken {
					caller = viewsquery.InstallationCaller(subject, authenticated.bearer.TokenDigest())
				} else {
					caller = viewsquery.MemberCaller(subject)
				}
				return route.Handler(ctx, caller, authenticated.requestID)
			}),
		}
	}
	panoramaHandler := panoramaapi.NewHandler(
		svc.panorama,
		panoramaapi.WithErrorCodeObserver(captureAccessLogErrorCode),
		panoramaapi.WithFailureLogger(logRequestFailure),
	)
	mountPanorama := func(route panoramaapi.Route) authorizationHTTPBinding {
		return authorizationHTTPBinding{
			owner: conf.RoleInsights,
			entry: route.Entry,
			handler: svc.authorizeAuthenticated(route.Entry, func(ctx kratoshttp.Context, authenticated authenticatedHTTPRequest, subject authz.Subject) error {
				return route.Handler(ctx, subject, authenticated.requestID)
			}),
		}
	}
	metricsHandler := metricsapi.NewHandler(
		svc.metrics,
		metricsapi.WithErrorCodeObserver(captureAccessLogErrorCode),
		metricsapi.WithFailureLogger(logRequestFailure),
	)
	mountMetrics := func(route metricsapi.Route) authorizationHTTPBinding {
		return authorizationHTTPBinding{
			owner: conf.RoleInsights,
			entry: route.Entry,
			handler: svc.authorizeAuthenticated(route.Entry, func(ctx kratoshttp.Context, authenticated authenticatedHTTPRequest, subject authz.Subject) error {
				var caller metricsquery.Caller
				if authenticated.credential == authz.CredentialInstallationToken {
					caller = metricsquery.InstallationCaller(subject, authenticated.bearer.TokenDigest())
				} else {
					caller = metricsquery.MemberCaller(subject)
				}
				return route.Handler(ctx, caller, authenticated.requestID)
			}),
		}
	}

	projectsRead := []string{openplatformbiz.ApplicationScopeProjectsRead}
	workItemsRead := []string{openplatformbiz.ApplicationScopeWorkItemsRead}
	workItemsWrite := []string{openplatformbiz.ApplicationScopeWorkItemsWrite}
	workItemsReadWrite := []string{openplatformbiz.ApplicationScopeWorkItemsRead, openplatformbiz.ApplicationScopeWorkItemsWrite}
	platformHandler := openplatformapi.NewHandler(svc.openPlatform, svc.webhookKey, openplatformapi.Hooks{
		WebhookVerifier: svc.webhookVerifier,
		Organization: func(ctx context.Context, request *http.Request) (string, error) {
			site, err := svc.requestSite(ctx, request)
			return site.TenantID, err
		},
		ReadJSON: func(ctx kratoshttp.Context, target any) bool {
			return readJSONInto(ctx, maxJSONBody, validateObject, target)
		},
		ValidIdentifier:  validIdentifier,
		LimitRequestBody: limitRequestBody,
		RequestID:        ensureRequestID,
		WriteOAuthError:  writeOAuthError,
		ObserveErrorCode: captureAccessLogErrorCode,
		ObserveInstallation: func(ctx context.Context, installationID string) {
			captureAccessLogInstallation(ctx, "", "", installationID)
		},
		LogFailure: logRequestFailure,
	})
	identityHandler := identityapi.NewHandler(svc.identity, svc.secureCookies, identityapi.Hooks{
		ResolveSite:        svc.requestSite,
		OrganizationOrigin: svc.addresses.OrganizationOrigin,
		AccountOrigin:      svc.addresses.AccountOrigin(),
		ReadJSON:           readJSONInto,
		ReadPage: func(ctx kratoshttp.Context, values url.Values, cursorLimit int) (int, string, bool) {
			page, ok := readRecordPageValues(ctx, values, cursorLimit)
			return page.Limit, page.Cursor, ok
		},
		JSONBodyLimit:           maxJSONBody,
		ValidateObject:          validateObject,
		ValidateObjectMembers:   validateObjectMembers,
		ReadPermissionGroupJSON: readPermissionGroupJSON,
		ValidIdentifier:         validIdentifier,
		LimitRequestBody:        limitRequestBody,
		RequestID:               ensureRequestID,
		WriteError:              writeError,
		WriteOAuthError:         writeOAuthError,
		ReportError:             svc.storeError,
		ObserveErrorCode:        captureAccessLogErrorCode,
		ObserveMember: func(ctx context.Context, tenantID, memberID string) {
			captureAccessLogMember(ctx, tenantID, memberID)
		},
		LogFailure: logRequestFailure,
	}, identityapi.WithTrustedAuthProxyCIDRs(svc.trustedAuthProxyCIDRs))
	meEntry := routeauth.HTTPEntry{
		Binding:     routeauth.HTTP(sharedidentitypb.OperationDirectoryAPIGetCurrentMember),
		Credentials: authz.MemberOrInstallationCredentials, ApplicationScopes: [][]string{nil},
	}
	meHandler := svc.authorizeAuthenticated(meEntry, func(ctx kratoshttp.Context, authenticated authenticatedHTTPRequest, subject authz.Subject) error {
		if subject.Kind() == authz.Installation {
			return svc.applicationIdentity(ctx, authenticated)
		}
		return identityHandler.Me(ctx, subject, authenticated.requestID)
	})
	oauthEntry, oauthHandler := platformHandler.TokenRoute()
	notificationHandler := notificationapi.NewHandler(svc.notifications, notificationapi.Hooks{
		ReadJSON: func(ctx kratoshttp.Context, target any, validate func([]byte) error) bool {
			return readJSONInto(ctx, maxJSONBody, validate, target)
		},
		ReadPage: func(ctx kratoshttp.Context, values url.Values, cursorLimit int) (int, string, bool) {
			page, ok := readRecordPageValues(ctx, values, cursorLimit)
			return page.Limit, page.Cursor, ok
		},
		ValidateObjectProperties: validateObjectProperties,
		ValidIdentifier:          validIdentifier,
		RequestHasBody:           requestHasBody,
		WriteError:               writeError,
		HandleError:              svc.storeError,
	})
	automationHandler := automationapi.NewHandler(svc.automation, automationapi.Hooks{
		ReadJSON: func(ctx kratoshttp.Context, target any, validate func([]byte) error) bool {
			return readJSONInto(ctx, maxJSONBody, validate, target)
		},
		ReadRuleJSON: func(ctx kratoshttp.Context, target any, validate func([]byte) error) bool {
			return readJSONInto(ctx, maxRecordValueJSONBody, validate, target)
		},
		ReadPage: func(ctx kratoshttp.Context) (automationmodel.RecordPageQuery, bool) {
			page, ok := readRecordPage(ctx)
			return automationmodel.RecordPageQuery(page), ok
		},
		ReadDeleteRevision: readLifecycleDeleteRevision,
		ValidateObject:     validateObject,
		WriteError:         writeError,
		HandleError:        svc.storeError,
	}, automationAuthoringValidation())
	importHandler := importexportapi.NewHandler(svc.importExport, importexportapi.Hooks{
		ReadJSON: func(ctx kratoshttp.Context, target any, validate func([]byte) error) bool {
			return readJSONInto(ctx, maxJSONBody, validate, target)
		},
		ValidateObjectMembers:    validateObjectMembers,
		ValidateObjectProperties: validateObjectProperties,
		ValidIdentifier:          validIdentifier,
		LimitRequestBody:         limitRequestBody,
		RequestHasBody:           requestHasBody,
		ReadIdempotencyKey:       readIdempotencyKey,
		WriteAttachment: func(ctx kratoshttp.Context, content []byte, contentType, filename string) error {
			return writeExportAttachment(ctx, content, contentType, filename, "", 0)
		},
		WriteError:  writeError,
		HandleError: svc.storeError,
	})
	exportHandler := importexportapi.NewExportHandler(svc.exports, importexportapi.ExportHooks{
		ReadRequest: func(ctx kratoshttp.Context, input *workitemquery.RecordExportInput) bool {
			return readJSONInto(ctx, maxRecordValueJSONBody, workitemqueryapi.ValidateRecordExportJSON, input)
		},
		ValidIdentifier: validIdentifier,
		RequestHasBody:  requestHasBody,
		WriteError:      writeError,
		HandleError:     svc.storeError,
	})
	reviewHandler := reviewapi.NewHandler(svc.review, reviewapi.Hooks{
		ReadJSON: func(ctx kratoshttp.Context, sizeLimit int64, target any, validate func([]byte) error) bool {
			return readJSONInto(ctx, sizeLimit, validate, target)
		},
		ValidateObjectMembers:    validateObjectMembers,
		ValidateObjectProperties: validateObjectProperties,
		ValidateFieldAssignments: validateFieldAssignmentsJSON,
		ValidIdentifier:          validIdentifier,
		ValidUniqueIdentifiers:   validUniqueIdentifiers,
		ValidWorkItemID:          workitemmodel.ValidWorkItemID,
		WriteError:               writeError,
		HandleError:              svc.storeError,
	})
	bindings := []authorizationHTTPBinding{
		raw(routeauth.HTTP(sharedidentitypb.OperationDirectoryAPICheckHealth), authz.CredentialAnonymous, svc.health),
		raw(routeauth.HTTP(identitypb.OperationBusinessDirectoryAPIGetOpenAPI), authz.CredentialAnonymous, serveOpenAPI),
		{owner: conf.RoleIdentity, entry: oauthEntry, handler: oauthHandler},
	}
	crossSpaceHandler := newCrossSpaceHTTPHandler(svc.crossSpace)
	mountCrossSpace := func(routes []crossspaceapi.Route) {
		for _, route := range routes {
			bindings = append(bindings, authorizationHTTPBinding{
				owner: conf.RoleWorkItem,
				entry: route.Entry,
				handler: svc.authorizeAuthenticated(route.Entry, func(ctx kratoshttp.Context, authenticated authenticatedHTTPRequest, subject authz.Subject) error {
					credentialContext := crossspaceapi.WithCredentials(ctx, subject, authenticated.bearer)
					return route.Handler(credentialContext, subject, authenticated.requestID)
				}),
			})
		}
	}
	for _, route := range identityHandler.Routes() {
		handler := route.Raw
		if handler == nil {
			handler = svc.authorizeAuthenticated(route.Entry, func(ctx kratoshttp.Context, authenticated authenticatedHTTPRequest, subject authz.Subject) error {
				return route.Authorized(ctx, subject, authenticated.requestID, authenticated.sessionToken)
			})
		}
		bindings = append(bindings, authorizationHTTPBinding{owner: conf.RoleIdentity, entry: route.Entry, handler: handler})
	}
	for _, route := range planningHandler.WorkCalendarRoutes() {
		bindings = append(bindings, mountPlanning(route))
	}
	mountNotification := func(routes ...notificationapi.Route) {
		for _, route := range routes {
			bindings = append(bindings, authorizationHTTPBinding{
				owner: conf.RoleProject,
				entry: route.Entry,
				handler: svc.authorizeAuthenticated(route.Entry, func(ctx kratoshttp.Context, authenticated authenticatedHTTPRequest, subject authz.Subject) error {
					return route.Handler(ctx, subject, authenticated.requestID)
				}),
			})
		}
	}
	for _, route := range planningHandler.Routes() {
		bindings = append(bindings, mountPlanning(route))
	}
	for _, route := range planningHandler.AccountRoutes() {
		bindings = append(bindings, authorizationHTTPBinding{owner: conf.RolePlanning, entry: route.Entry, handler: svc.authorizeAccount(route.Handler)})
	}
	for _, route := range planningHandler.PlanningTeamRoutes() {
		bindings = append(bindings, mountPlanning(route))
	}
	bindings = append(bindings,
		authorizationHTTPBinding{owner: conf.RoleIdentity, entry: meEntry, handler: meHandler},
		mountSearch(searchHandler.RecentSearchItemsRoute()),
		mountSearch(searchHandler.RecordRecentSearchItemRoute()),
	)
	mountNotification(notificationHandler.InboxOverviewRoutes()...)
	bindings = append(bindings, workItemMember(routeauth.HTTP(workitempb.OperationCollaborationAPIListFollowedWorkItems), workItemHandler.FollowedRecords))
	mountNotification(notificationHandler.InboxDetailRoutes()...)
	for _, route := range platformHandler.Routes() {
		bindings = append(bindings, authorizationHTTPBinding{
			owner: conf.RoleIdentity,
			entry: route.Entry,
			handler: svc.authorizeAuthenticated(route.Entry, func(ctx kratoshttp.Context, request authenticatedHTTPRequest, subject authz.Subject) error {
				platformActor := openplatformbiz.EventActor{Subject: subject, Bearer: request.bearer}
				return route.Handler(ctx, platformActor, request.requestID)
			}),
		})
	}
	bindings = append(bindings,
		workItemMember(routeauth.HTTP(workitempb.OperationBusinessRecordsAPIListMyWork), workItemHandler.MyWork),
		mountPlanning(planningHandler.MyWorkTimeRoute()),
		viewsMember(routeauth.HTTP(insightspb.OperationPanoramaAPIListPanoramaViews), viewsWriteHandler.PanoramaViews),
		viewsMember(routeauth.HTTP(insightspb.OperationPanoramaAPICreatePanoramaView), viewsWriteHandler.CreatePanoramaView),
		viewsMember(routeauth.HTTP(insightspb.OperationPanoramaAPIGetPanoramaView), viewsWriteHandler.PanoramaView),
		viewsMember(routeauth.HTTP(insightspb.OperationPanoramaAPIUpdatePanoramaView), viewsWriteHandler.UpdatePanoramaView),
		viewsMember(routeauth.HTTP(insightspb.OperationPanoramaAPIGetPanoramaViewAccess), viewsWriteHandler.PanoramaViewAccess),
		viewsMember(routeauth.HTTP(insightspb.OperationPanoramaAPIUpdatePanoramaViewAccess), viewsWriteHandler.UpdatePanoramaViewAccess),
		viewsMember(routeauth.HTTP(insightspb.OperationPanoramaAPIDeletePanoramaView), viewsWriteHandler.DeletePanoramaView),
		viewsMember(routeauth.HTTP(insightspb.OperationPanoramaAPIUpdatePanoramaViewMembership), viewsWriteHandler.UpdatePanoramaViewMembership),
		mountPanorama(panoramaHandler.QueryPanoramaViewRoute()),
		mountMetrics(metricsHandler.QueryPanoramaMetricsRoute()),
		mountPanorama(panoramaHandler.QueryPanoramaWorkloadTimelineRoute()),
		viewsMember(routeauth.HTTP(insightspb.OperationPanoramaAPIPinPanoramaWorkloadView), viewsWriteHandler.PinPanoramaWorkloadView),
		viewsMember(routeauth.HTTP(insightspb.OperationPanoramaAPIUnpinPanoramaWorkloadView), viewsWriteHandler.UnpinPanoramaWorkloadView),
		viewsMember(routeauth.HTTP(insightspb.OperationPanoramaAPISetPanoramaWorkloadNavigation), viewsWriteHandler.SetPanoramaWorkloadNavigation),
		mountMetrics(metricsHandler.DrilldownPanoramaMetricsRoute()),
		viewsMemberOrInstallation(routeauth.HTTP(sharedinsightspb.OperationChartsAPIListPanoramaMetricCharts), viewsWriteHandler.PanoramaMetricCharts, workItemsRead),
		viewsMember(routeauth.HTTP(insightspb.OperationBusinessChartsAPICreatePanoramaMetricChart), viewsWriteHandler.CreatePanoramaMetricChart),
		viewsMember(routeauth.HTTP(insightspb.OperationBusinessChartsAPIListPanoramaMetricChartRecycleBin), viewsWriteHandler.PanoramaMetricChartRecycleBin),
		viewsMemberOrInstallation(routeauth.HTTP(sharedinsightspb.OperationChartsAPIGetPanoramaMetricChart), viewsWriteHandler.PanoramaMetricChart, workItemsRead),
		viewsMember(routeauth.HTTP(insightspb.OperationBusinessChartsAPIUpdatePanoramaMetricChart), viewsWriteHandler.UpdatePanoramaMetricChart),
		viewsMember(routeauth.HTTP(insightspb.OperationBusinessChartsAPIDeletePanoramaMetricChart), viewsWriteHandler.DeletePanoramaMetricChart),
		viewsMember(routeauth.HTTP(insightspb.OperationBusinessChartsAPIRestorePanoramaMetricChartFromRecycleBin), viewsWriteHandler.RestorePanoramaMetricChartFromRecycleBin),
		mountMetrics(metricsHandler.QueryPanoramaMetricChartRoute()),
		mountMetrics(metricsHandler.DrilldownPanoramaMetricChartRoute()),
		mountMetrics(metricsHandler.QueryFlowMetricsRoute()),
		definitionMember(routeauth.HTTP(projectpb.OperationSpacesAPIListSpaces), definitionHandler.Spaces),
		definitionMember(routeauth.HTTP(projectpb.OperationSpacesAPICreateSpace), definitionHandler.CreateSpace),
		definitionMember(routeauth.HTTP(projectpb.OperationSpacesAPIListSpaceRecycleBin), definitionHandler.SpaceRecycleBin),
		definitionMember(routeauth.HTTP(projectpb.OperationSpacesAPIGetSpaceLifecycle), definitionHandler.SpaceLifecycle),
		definitionMember(routeauth.HTTP(projectpb.OperationSpacesAPIRecycleSpace), definitionHandler.RecycleSpace),
		definitionMember(routeauth.HTTP(projectpb.OperationSpacesAPIRestoreSpaceFromRecycleBin), definitionHandler.RestoreSpaceFromRecycleBin),
		definitionMember(routeauth.HTTP(projectpb.OperationSpacesAPIGetSpaceSettings), definitionHandler.SpaceSettings),
		viewsMember(routeauth.HTTP(insightspb.OperationPanoramaAPIListPanoramaWorkloadViewPins), viewsWriteHandler.PanoramaWorkloadViewPins),
		mountPanorama(panoramaHandler.PanoramaWorkloadNavigationRoute()),
		viewsMember(routeauth.HTTP(insightspb.OperationPanoramaAPIListPanoramaViewRecycleBin), viewsWriteHandler.PanoramaViewRecycleBin),
		viewsMember(routeauth.HTTP(insightspb.OperationPanoramaAPIRestorePanoramaViewFromRecycleBin), viewsWriteHandler.RestorePanoramaViewFromRecycleBin),
		mountPanorama(panoramaHandler.QuerySpaceWorkloadTimelineRoute()),
		definitionMember(routeauth.HTTP(projectpb.OperationSpacesAPIUpdateSpaceSettings), definitionHandler.UpdateSpaceSettings),
		definitionMember(routeauth.HTTP(projectpb.OperationSpacesAPIGetSpaceAccessPolicy), definitionHandler.SpaceAccessPolicy),
	)
	mountNotification(notificationHandler.SpaceChannelRoutes()...)
	bindings = append(bindings,
		definitionMember(routeauth.HTTP(projectpb.OperationSpacesAPIReplaceSpaceAccessPolicy), definitionHandler.ReplaceSpaceAccessPolicy),
		definitionMember(routeauth.HTTP(projectpb.OperationSpacesAPIListSpaceAccessRequests), definitionHandler.SpaceAccessRequests),
		definitionMember(routeauth.HTTP(projectpb.OperationSpacesAPISubmitSpaceAccessRequest), definitionHandler.SubmitSpaceAccessRequest),
		definitionMember(routeauth.HTTP(projectpb.OperationSpacesAPIGetSpaceAccessAvailability), definitionHandler.SpaceAccessAvailability),
		definitionMember(routeauth.HTTP(projectpb.OperationSpacesAPIGetSpaceAccessRequestDetail), definitionHandler.SpaceAccessRequestDetail),
		definitionMember(routeauth.HTTP(projectpb.OperationSpacesAPIDecideSpaceAccessRequest), definitionHandler.DecideSpaceAccessRequest),
		definitionMember(routeauth.HTTP(projectpb.OperationSpacesAPIListSpaceMembers), definitionHandler.SpaceMembers),
		definitionMember(routeauth.HTTP(projectpb.OperationSpacesAPIListSpaceMemberCandidates), definitionHandler.SpaceMemberCandidates),
		definitionMember(routeauth.HTTP(projectpb.OperationSpacesAPIListSpacePermissionGroups), definitionHandler.SpacePermissionGroups),
		definitionMember(routeauth.HTTP(projectpb.OperationSpacesAPIListSpacePermissionGroupUsage), definitionHandler.SpacePermissionGroupUsage),
		definitionMember(routeauth.HTTP(projectpb.OperationSpacesAPIListSpacePermissionGroupHistoricalUsage), definitionHandler.SpacePermissionGroupHistoricalUsage),
		definitionMember(routeauth.HTTP(projectpb.OperationSpacesAPISearchSpacePermissionGroupDepartments), definitionHandler.SearchSpacePermissionGroupDepartments),
		definitionMember(routeauth.HTTP(projectpb.OperationSpacesAPIGetSpaceDepartmentGrants), definitionHandler.SpaceDepartmentGrants),
		definitionMember(routeauth.HTTP(projectpb.OperationSpacesAPIReplaceSpaceDepartmentGrants), definitionHandler.ReplaceSpaceDepartmentGrants),
		definitionMember(routeauth.HTTP(projectpb.OperationSpacesAPIListSpaceUserGroups), definitionHandler.SpaceUserGroups),
		definitionMember(routeauth.HTTP(projectpb.OperationSpacesAPICreateSpaceUserGroup), definitionHandler.CreateSpaceUserGroup),
		definitionMember(routeauth.HTTP(projectpb.OperationSpacesAPIGetSpaceUserGroup), definitionHandler.SpaceUserGroup),
		definitionMember(routeauth.HTTP(projectpb.OperationSpacesAPIUpdateSpaceUserGroup), definitionHandler.UpdateSpaceUserGroup),
		definitionMember(routeauth.HTTP(projectpb.OperationSpacesAPIGetSpaceBusinessLines), definitionHandler.SpaceBusinessLines),
		definitionMember(routeauth.HTTP(projectpb.OperationSpacesAPIReplaceSpaceBusinessLines), definitionHandler.ReplaceSpaceBusinessLines),
		definitionMember(routeauth.HTTP(projectpb.OperationSpacesAPIGetSpaceBusinessLineNodeGrants), definitionHandler.SpaceBusinessLineNodeGrants),
		definitionMember(routeauth.HTTP(projectpb.OperationSpacesAPIReplaceSpaceBusinessLineNodeGrants), definitionHandler.ReplaceSpaceBusinessLineNodeGrants),
		definitionMember(routeauth.HTTP(projectpb.OperationSpacesAPISetSpaceMember), definitionHandler.SetSpaceMember),
		definitionMember(routeauth.HTTP(projectpb.OperationSpacesAPIRemoveSpaceMember), definitionHandler.RemoveSpaceMember),
		definitionMember(routeauth.HTTP(projectpb.OperationSpacesAPIListSpaceAudit), definitionHandler.SpaceAudit),
		definitionMember(routeauth.HTTP(projectpb.OperationSpacesAPIGetSpaceAuditEvent), definitionHandler.SpaceAuditEvent),
	)
	mountCrossSpace(crossSpaceHandler.SpaceRoutes())
	bindings = append(bindings,
		svc.bindDefinition(routeauth.HTTP(sharedprojectpb.OperationProjectsAPIListProjects), authz.MemberOrInstallationCredentials, definitionHandler.Projects, projectsRead),
		definitionMember(routeauth.HTTP(projectpb.OperationBusinessProjectsAPICreateProject), definitionHandler.CreateProject),
		definitionMember(routeauth.HTTP(projectpb.OperationBusinessProjectsAPIListProjectRecycleBin), definitionHandler.ProjectRecycleBin),
		definitionMember(routeauth.HTTP(projectpb.OperationBusinessProjectsAPIGetProjectLifecycle), definitionHandler.ProjectLifecycle),
		definitionMember(routeauth.HTTP(projectpb.OperationBusinessProjectsAPIGetProjectSettings), definitionHandler.ProjectSettings),
		definitionMember(routeauth.HTTP(projectpb.OperationBusinessProjectsAPIUpdateProjectSettings), definitionHandler.UpdateProjectSettings),
		definitionMember(routeauth.HTTP(projectpb.OperationBusinessProjectsAPIListProjectAccessRequests), definitionHandler.ProjectAccessRequests),
		definitionMember(routeauth.HTTP(projectpb.OperationBusinessProjectsAPISubmitProjectAccessRequest), definitionHandler.SubmitProjectAccessRequest),
		definitionMember(routeauth.HTTP(projectpb.OperationBusinessProjectsAPIGetProjectAccessAvailability), definitionHandler.ProjectAccessAvailability),
		definitionMember(routeauth.HTTP(projectpb.OperationBusinessProjectsAPIGetProjectAccessRequest), definitionHandler.ProjectAccessRequestDetail),
		definitionMember(routeauth.HTTP(projectpb.OperationBusinessProjectsAPIDecideProjectAccessRequest), definitionHandler.DecideProjectAccessRequest),
		definitionMember(routeauth.HTTP(projectpb.OperationBusinessProjectsAPIWithdrawProjectAccessRequest), definitionHandler.WithdrawProjectAccessRequest),
		definitionMember(routeauth.HTTP(projectpb.OperationBusinessProjectsAPIDeleteProject), definitionHandler.DeleteProject),
		definitionMember(routeauth.HTTP(projectpb.OperationBusinessProjectsAPIRestoreProjectFromRecycleBin), definitionHandler.RestoreProjectFromRecycleBin),
		definitionMember(routeauth.HTTP(projectpb.OperationBusinessProjectsAPIPreviewProjectCreation), definitionHandler.PreviewProjectCreation),
		definitionMember(routeauth.HTTP(projectpb.OperationDefinitionsAPIGetProjectConfiguration), definitionHandler.ProjectConfig),
		svc.bindDefinition(routeauth.HTTP(sharedprojectpb.OperationProjectsAPIGetProjectBusinessLines), authz.MemberOrInstallationCredentials, definitionHandler.ProjectBusinessLines, workItemsRead),
		definitionMember(routeauth.HTTP(projectpb.OperationDefinitionsAPIPublishProjectConfiguration), definitionHandler.PublishConfig),
		definitionMember(routeauth.HTTP(projectpb.OperationDefinitionsAPIListProjectConfigurationAudit), definitionHandler.ProjectConfigurationAudit),
		definitionMember(routeauth.HTTP(projectpb.OperationDefinitionsAPIGetProjectConfigurationAuditEvent), definitionHandler.ProjectConfigurationAuditEvent),
		definitionMember(routeauth.HTTP(projectpb.OperationDefinitionsAPIGetProjectDefinitionDraft), definitionHandler.ProjectDefinitionDraft),
		definitionMember(routeauth.HTTP(projectpb.OperationDefinitionsAPISaveProjectDefinitionDraft), definitionHandler.SaveProjectDefinitionDraft),
		definitionMember(routeauth.HTTP(projectpb.OperationDefinitionsAPIPreviewProjectDefinitionDraft), definitionHandler.PreviewProjectDefinitionDraft),
		definitionMember(routeauth.HTTP(projectpb.OperationDefinitionsAPISimulateProjectDefinitionDraft), definitionHandler.SimulateProjectDefinitionDraft),
		definitionMember(routeauth.HTTP(projectpb.OperationDefinitionsAPIPublishProjectDefinitionDraft), definitionHandler.PublishProjectDefinitionDraft),
		definitionMember(routeauth.HTTP(projectpb.OperationDefinitionsAPIListProjectDefinitionReleases), definitionHandler.ProjectDefinitionReleases),
		definitionMember(routeauth.HTTP(projectpb.OperationDefinitionsAPIGetProjectDefinitionRelease), definitionHandler.ProjectDefinitionRelease),
		definitionMember(routeauth.HTTP(projectpb.OperationBusinessProjectsAPIGetProjectWorkflowUpgrade), definitionHandler.ProjectWorkflowUpgrade),
		definitionMember(routeauth.HTTP(projectpb.OperationDefinitionsAPICompareProjectDefinitionReleases), definitionHandler.CompareProjectDefinitionReleases),
		definitionMember(routeauth.HTTP(projectpb.OperationDefinitionsAPIRestoreProjectDefinitionDraft), definitionHandler.RestoreProjectDefinitionDraft),
		definitionMember(routeauth.HTTP(projectpb.OperationDefinitionsAPIListWorkItemTypeReuses), definitionHandler.WorkItemTypeReuses),
		definitionMember(routeauth.HTTP(projectpb.OperationDefinitionsAPICreateWorkItemTypeReuse), definitionHandler.CreateWorkItemTypeReuse),
		definitionMember(routeauth.HTTP(projectpb.OperationDefinitionsAPIApproveWorkItemTypeReuse), definitionHandler.ApproveWorkItemTypeReuse),
		definitionMember(routeauth.HTTP(projectpb.OperationDefinitionsAPIDetachWorkItemTypeReuse), definitionHandler.DetachWorkItemTypeReuse),
		definitionMember(routeauth.HTTP(projectpb.OperationDefinitionsAPIListIncomingWorkItemTypeReuses), definitionHandler.IncomingWorkItemTypeReuses),
		workItemMember(routeauth.HTTP(workitempb.OperationBusinessRecordsAPIGetProjectRoleDefaultBindings), workItemHandler.ProjectRoleDefaultBindings),
		workItemMember(routeauth.HTTP(workitempb.OperationBusinessRecordsAPIReplaceProjectRoleDefaultBindings), workItemHandler.ReplaceProjectRoleDefaultBindings),
	)
	mountCrossSpace(crossSpaceHandler.FieldBindingRoutes())
	for _, route := range planningHandler.DateRuleBindingsRoutes() {
		bindings = append(bindings, mountPlanningActor(route))
	}
	mountCrossSpace(crossSpaceHandler.FieldCandidateRoutes())
	bindings = append(bindings,
		definitionMember(routeauth.HTTP(projectpb.OperationTemplatesAPIPreviewProjectTemplateCapture), definitionHandler.PreviewProjectTemplateCapture),
		definitionMember(routeauth.HTTP(projectpb.OperationTemplatesAPIListProjectTemplates), definitionHandler.Templates),
		definitionMember(routeauth.HTTP(projectpb.OperationTemplatesAPICreateProjectTemplate), definitionHandler.CreateTemplate),
		definitionMember(routeauth.HTTP(projectpb.OperationTemplatesAPIListProjectTemplateRecycleBin), definitionHandler.TemplateRecycleBin),
		definitionMember(routeauth.HTTP(projectpb.OperationTemplatesAPIDeleteProjectTemplate), definitionHandler.DeleteTemplate),
		definitionMember(routeauth.HTTP(projectpb.OperationTemplatesAPIRestoreProjectTemplate), definitionHandler.RestoreTemplateFromRecycleBin),
		definitionMember(routeauth.HTTP(projectpb.OperationTemplatesAPIListProjectTemplateDrafts), definitionHandler.TemplateDrafts),
		definitionMember(routeauth.HTTP(projectpb.OperationTemplatesAPIGetProjectTemplateDraft), definitionHandler.TemplateDraft),
		definitionMember(routeauth.HTTP(projectpb.OperationTemplatesAPISaveProjectTemplateDraft), definitionHandler.SaveTemplateDraft),
		definitionMember(routeauth.HTTP(projectpb.OperationTemplatesAPIPreviewProjectTemplateImport), definitionHandler.PreviewProjectTemplateImport),
		definitionMember(routeauth.HTTP(projectpb.OperationTemplatesAPIImportProjectTemplate), definitionHandler.ImportProjectTemplate),
		definitionMember(routeauth.HTTP(projectpb.OperationTemplatesAPIValidateProjectTemplateDraftPublication), definitionHandler.ValidateTemplateDraftPublication),
		definitionMember(routeauth.HTTP(projectpb.OperationTemplatesAPISimulateProjectTemplateDraftWorkflow), definitionHandler.SimulateTemplateDraft),
		definitionMember(routeauth.HTTP(projectpb.OperationTemplatesAPIPublishProjectTemplateDraft), definitionHandler.PublishTemplateDraft),
		definitionMember(routeauth.HTTP(projectpb.OperationTemplatesAPIListProjectTemplateReleases), definitionHandler.TemplateReleases),
		definitionMember(routeauth.HTTP(projectpb.OperationTemplatesAPIGetProjectTemplateRelease), definitionHandler.TemplateRelease),
		definitionMember(routeauth.HTTP(projectpb.OperationTemplatesAPIListProjectTemplateUpgradeProjects), definitionHandler.TemplateUpgradeProjects),
		definitionMember(routeauth.HTTP(projectpb.OperationTemplatesAPIPreviewProjectTemplateUpgrade), definitionHandler.PreviewTemplateUpgrade),
		definitionMember(routeauth.HTTP(projectpb.OperationTemplatesAPIApplyProjectTemplateUpgrade), definitionHandler.ApplyTemplateUpgrade),
		workItemMember(routeauth.HTTP(workitempb.OperationBusinessRecordsAPIGetProjectWorkspace), workItemHandler.Workspace),
		definitionMember(routeauth.HTTP(projectpb.OperationBusinessProjectsAPIListProjectMembers), definitionHandler.ProjectMembers),
		definitionMember(routeauth.HTTP(projectpb.OperationBusinessProjectsAPIPreviewProjectPermissions), definitionHandler.PreviewProjectPermissions),
		definitionMember(routeauth.HTTP(projectpb.OperationBusinessProjectsAPIListProjectPermissionGroups), definitionHandler.ProjectPermissionGroups),
		definitionMember(routeauth.HTTP(projectpb.OperationBusinessProjectsAPIListProjectMemberCandidates), definitionHandler.MemberCandidates),
		definitionMember(routeauth.HTTP(projectpb.OperationBusinessProjectsAPISetProjectMember), definitionHandler.SetProjectMember),
		definitionMember(routeauth.HTTP(projectpb.OperationBusinessProjectsAPIRemoveProjectMember), definitionHandler.RemoveProjectMember),
		mountViews(viewsHandler.ListViewsRoute()),
		viewsMember(routeauth.HTTP(insightspb.OperationBusinessViewsAPIListProjectViewRecycleBin), viewsWriteHandler.ViewRecycleBin),
		viewsMember(routeauth.HTTP(insightspb.OperationBusinessViewsAPIRestoreProjectViewFromRecycleBin), viewsWriteHandler.RestoreViewFromRecycleBin),
		viewsMember(routeauth.HTTP(insightspb.OperationBusinessViewsAPICreateSavedView), viewsWriteHandler.CreateView),
		mountViews(viewsHandler.GetViewRoute()),
		viewsMember(routeauth.HTTP(insightspb.OperationBusinessViewsAPIUpdateSavedView), viewsWriteHandler.UpdateView),
		viewsMember(routeauth.HTTP(insightspb.OperationBusinessViewsAPIGetProjectViewAccess), viewsWriteHandler.ProjectViewAccess),
		viewsMember(routeauth.HTTP(insightspb.OperationBusinessViewsAPIUpdateProjectViewAccess), viewsWriteHandler.UpdateProjectViewAccess),
		viewsMember(routeauth.HTTP(insightspb.OperationBusinessViewsAPIUpdateFixedViewMembership), viewsWriteHandler.UpdateFixedViewMembership),
		viewsMember(routeauth.HTTP(insightspb.OperationBusinessViewsAPIDeleteSavedView), viewsWriteHandler.DeleteView),
		viewsMemberOrInstallation(routeauth.HTTP(sharedinsightspb.OperationChartsAPIListProjectViewMetricCharts), viewsWriteHandler.ProjectViewMetricCharts, workItemsRead),
		viewsMember(routeauth.HTTP(insightspb.OperationBusinessChartsAPICreateProjectViewMetricChart), viewsWriteHandler.CreateProjectViewMetricChart),
		viewsMember(routeauth.HTTP(insightspb.OperationBusinessChartsAPIPreviewProjectViewMetricChart), viewsWriteHandler.PreviewProjectViewMetricChart),
		viewsMember(routeauth.HTTP(insightspb.OperationBusinessChartsAPIListProjectViewMetricChartRecycleBin), viewsWriteHandler.ProjectViewMetricChartRecycleBin),
		viewsMemberOrInstallation(routeauth.HTTP(sharedinsightspb.OperationChartsAPIGetProjectViewMetricChart), viewsWriteHandler.ProjectViewMetricChart, workItemsRead),
		viewsMember(routeauth.HTTP(insightspb.OperationBusinessChartsAPIUpdateProjectViewMetricChart), viewsWriteHandler.UpdateProjectViewMetricChart),
		viewsMember(routeauth.HTTP(insightspb.OperationBusinessChartsAPIDeleteProjectViewMetricChart), viewsWriteHandler.DeleteProjectViewMetricChart),
		viewsMember(routeauth.HTTP(insightspb.OperationBusinessChartsAPIRestoreProjectViewMetricChartFromRecycleBin), viewsWriteHandler.RestoreProjectViewMetricChartFromRecycleBin),
		mountMetrics(metricsHandler.QueryProjectViewMetricChartRoute()),
		mountMetrics(metricsHandler.DrilldownProjectViewMetricChartRoute()),
		viewsMemberOrInstallation(routeauth.HTTP(sharedinsightspb.OperationBoardsAPIListProjectMetricBoards), viewsWriteHandler.MetricBoards, workItemsRead),
		viewsMember(routeauth.HTTP(insightspb.OperationBusinessBoardsAPICreateProjectMetricBoard), viewsWriteHandler.CreateMetricBoard),
		viewsMember(routeauth.HTTP(insightspb.OperationBusinessBoardsAPIListProjectMetricBoardRecycleBin), viewsWriteHandler.MetricBoardRecycleBin),
		viewsMember(routeauth.HTTP(insightspb.OperationBusinessBoardsAPIListSpaceMetricBoards), viewsWriteHandler.MetricBoards),
		viewsMember(routeauth.HTTP(insightspb.OperationBusinessBoardsAPICreateSpaceMetricBoard), viewsWriteHandler.CreateMetricBoard),
		viewsMember(routeauth.HTTP(insightspb.OperationBusinessBoardsAPIListSpaceMetricBoardRecycleBin), viewsWriteHandler.MetricBoardRecycleBin),
		viewsMemberOrInstallation(routeauth.HTTP(sharedinsightspb.OperationBoardsAPIGetMetricBoard), viewsWriteHandler.MetricBoard, workItemsRead),
		viewsMember(routeauth.HTTP(insightspb.OperationBusinessBoardsAPIUpdateMetricBoard), viewsWriteHandler.UpdateMetricBoard),
		viewsMember(routeauth.HTTP(insightspb.OperationBusinessBoardsAPIDeleteMetricBoard), viewsWriteHandler.DeleteMetricBoard),
		viewsMember(routeauth.HTTP(insightspb.OperationBusinessBoardsAPIRestoreMetricBoardFromRecycleBin), viewsWriteHandler.RestoreMetricBoardFromRecycleBin),
		viewsMember(routeauth.HTTP(insightspb.OperationBusinessBoardsAPIGetMetricBoardAccess), viewsWriteHandler.MetricBoardAccess),
		viewsMember(routeauth.HTTP(insightspb.OperationBusinessBoardsAPIUpdateMetricBoardAccess), viewsWriteHandler.UpdateMetricBoardAccess),
		viewsMemberOrInstallation(routeauth.HTTP(sharedinsightspb.OperationBoardsAPIListMetricBoardCharts), viewsWriteHandler.MetricBoardCharts, workItemsRead),
		viewsMember(routeauth.HTTP(insightspb.OperationBusinessBoardsAPICreateMetricBoardChart), viewsWriteHandler.CreateMetricBoardChart),
		viewsMember(routeauth.HTTP(insightspb.OperationBusinessBoardsAPIPreviewMetricBoardChart), viewsWriteHandler.PreviewMetricBoardChart),
		viewsMember(routeauth.HTTP(insightspb.OperationBusinessBoardsAPIListMetricBoardChartRecycleBin), viewsWriteHandler.MetricBoardChartRecycleBin),
		viewsMemberOrInstallation(routeauth.HTTP(sharedinsightspb.OperationBoardsAPIGetMetricBoardChart), viewsWriteHandler.MetricBoardChart, workItemsRead),
		viewsMember(routeauth.HTTP(insightspb.OperationBusinessBoardsAPIUpdateMetricBoardChart), viewsWriteHandler.UpdateMetricBoardChart),
		viewsMember(routeauth.HTTP(insightspb.OperationBusinessBoardsAPIDeleteMetricBoardChart), viewsWriteHandler.DeleteMetricBoardChart),
		viewsMember(routeauth.HTTP(insightspb.OperationBusinessBoardsAPIRestoreMetricBoardChartFromRecycleBin), viewsWriteHandler.RestoreMetricBoardChartFromRecycleBin),
		mountMetrics(metricsHandler.QueryMetricBoardChartRoute()),
		mountMetrics(metricsHandler.DrilldownMetricBoardChartRoute()),
		viewsMember(routeauth.HTTP(insightspb.OperationBusinessChartsAPIRefreshMetricChartSnapshot), viewsWriteHandler.RefreshMetricChartSnapshot),
		mountMetrics(metricsHandler.MetricChartSnapshotHistoryRoute()),
		mountMetrics(metricsHandler.MetricChartSnapshotRoute()),
		mountMetrics(metricsHandler.ExportMetricChartCSVRoute()),
	)
	for _, route := range planningHandler.TaskTemplateRoutes() {
		bindings = append(bindings, mountPlanningActor(route))
	}
	for _, route := range planningHandler.RecordPlanCoreRoutes() {
		bindings = append(bindings, mountPlanningActor(route))
	}
	for _, route := range planningHandler.PersonalPlanRoutes() {
		bindings = append(bindings, mountPlanningActor(route))
	}
	for _, route := range planningHandler.RecordNodeTaskRoutes() {
		bindings = append(bindings, mountPlanningActor(route))
	}
	bindings = append(bindings, mountPlanningActor(planningHandler.RecordPlanDateRulesRoute()))
	for _, route := range planningHandler.RecordPlanDependencyRoutes() {
		bindings = append(bindings, mountPlanningActor(route))
	}
	for _, route := range planningHandler.CrossProjectPlanRoutes() {
		bindings = append(bindings, mountPlanningActor(route))
	}
	for _, route := range planningHandler.RecordPlanScheduleRoutes() {
		bindings = append(bindings, mountPlanningActor(route))
	}
	for _, route := range planningHandler.RecordPlanDraftRoutes() {
		bindings = append(bindings, mountPlanningActor(route))
	}
	for _, route := range planningHandler.RecordPlanBaselineRoutes() {
		bindings = append(bindings, mountPlanningActor(route))
	}
	bindings = append(bindings,
		workItemMemberOrInstallation(routeauth.HTTP(sharedworkitempb.OperationRecordsAPICreateRecord), workItemHandler.CreateWorkItem, workItemsReadWrite),
		mountWorkItemQuery(workItemQueryHandler.ListRecordsRoute()),
		mountWorkItemQuery(workItemQueryHandler.QueryRecordsRoute()),
		mountWorkItemQuery(workItemQueryHandler.GroupRecordsRoute()),
		mountWorkItemQuery(workItemQueryHandler.SelectRecordsRoute()),
	)
	mountImportExport := func(routes []importexportapi.Route) {
		for _, route := range routes {
			bindings = append(bindings, authorizationHTTPBinding{
				owner: conf.RoleWorkItem,
				entry: route.Entry,
				handler: svc.authorizeAuthenticated(route.Entry, func(ctx kratoshttp.Context, request authenticatedHTTPRequest, subject authz.Subject) error {
					actor := importexportbiz.Actor{Subject: subject, RequestID: request.requestID, Bearer: request.bearer}
					return route.Handler(ctx, actor)
				}),
			})
		}
	}
	mountImportExport(exportHandler.Routes())
	bindings = append(bindings,
		workItemMember(routeauth.HTTP(workitempb.OperationBusinessRecordsAPICreateRecordBatch), workItemHandler.CreateRecordBatch),
		workItemMember(routeauth.HTTP(workitempb.OperationBusinessRecordsAPIListRecordBatches), workItemHandler.RecordBatches),
		workItemMember(routeauth.HTTP(workitempb.OperationBusinessRecordsAPIGetRecordBatch), workItemHandler.RecordBatch),
		workItemMember(routeauth.HTTP(workitempb.OperationBusinessRecordsAPIListRecordBatchRejections), workItemHandler.RecordBatchRejections),
		workItemMember(routeauth.HTTP(workitempb.OperationBusinessRecordsAPICancelRecordBatch), workItemHandler.CancelRecordBatch),
		workItemMember(routeauth.HTTP(workitempb.OperationBusinessRecordsAPIPreviewMemberHandover), workItemHandler.PreviewMemberHandover),
		workItemMember(routeauth.HTTP(workitempb.OperationBusinessRecordsAPICreateMemberHandover), workItemHandler.CreateMemberHandover),
		mountWorkItemQuery(workItemQueryHandler.ListRecordChangesRoute()),
		mountViews(viewsHandler.QueryProjectViewTreeRoute()),
		mountSchedule(scheduleHandler.QueryProjectViewScheduleRoute()),
		mountWorkItemQuery(workItemQueryHandler.QueryRecordsAcrossProjectsRoute()),
		mountSearch(searchHandler.GlobalSearchRoute()),
		mountSearch(searchHandler.SuggestSearchRoute()),
		workItemMemberOrInstallation(routeauth.HTTP(sharedworkitempb.OperationBatchAPIPreviewRecordBatchUpdate), workItemHandler.PreviewRecordBatchUpdate, workItemsReadWrite),
		workItemMemberOrInstallation(routeauth.HTTP(sharedworkitempb.OperationBatchAPIApplyRecordBatchUpdate), workItemHandler.ApplyRecordBatchUpdate, workItemsReadWrite),
		workItemMember(routeauth.HTTP(workitempb.OperationBusinessBatchAPIPreviewRecordBatchTransition), workItemHandler.PreviewRecordBatchTransition),
		workItemMember(routeauth.HTTP(workitempb.OperationBusinessBatchAPIApplyRecordBatchTransition), workItemHandler.ApplyRecordBatchTransition),
		workItemMember(routeauth.HTTP(workitempb.OperationBusinessBatchAPIListRecordTransitionTargets), workItemHandler.RecordTransitionTargets),
		workItemMember(routeauth.HTTP(workitempb.OperationBusinessBatchAPIListRecordCapabilities), workItemHandler.RecordCapabilities),
		workItemMember(routeauth.HTTP(workitempb.OperationBusinessBatchAPIListRecordAttachments), workItemHandler.RecordAttachments),
		workItemMember(routeauth.HTTP(workitempb.OperationBusinessBatchAPIRankRecords), workItemHandler.RankRecords),
		workItemMember(routeauth.HTTP(workitempb.OperationBusinessBatchAPIPreviewRecordBatchNodeAction), workItemHandler.PreviewRecordBatchNodeAction),
		workItemMember(routeauth.HTTP(workitempb.OperationBusinessBatchAPIApplyRecordBatchNodeAction), workItemHandler.ApplyRecordBatchNodeAction),
		workItemMember(routeauth.HTTP(workitempb.OperationBusinessBatchAPIPreviewRecordBatchLifecycle), workItemHandler.PreviewRecordBatchLifecycle),
		workItemMember(routeauth.HTTP(workitempb.OperationBusinessBatchAPIApplyRecordBatchLifecycle), workItemHandler.ApplyRecordBatchLifecycle),
		mountWorkItemQuery(workItemQueryHandler.ExportRecordsRoute()),
	)
	mountImportExport(importHandler.Routes(workItemsWrite))
	bindings = append(bindings,
		workItemMember(routeauth.HTTP(workitempb.OperationBusinessRecordsAPIPreviewRecordWorkflowMigration), workItemHandler.PreviewRecordWorkflowMigration),
		workItemMember(routeauth.HTTP(workitempb.OperationBusinessRecordsAPIApplyRecordWorkflowMigration), workItemHandler.ApplyRecordWorkflowMigration),
		workItemMemberOrInstallation(routeauth.HTTP(sharedworkitempb.OperationRecordsAPIGetProjectRecordSchema), workItemHandler.ProjectRecordSchema, workItemsRead),
		mountPanorama(panoramaHandler.PanoramaWorkloadSourceOptionsRoute()),
		workItemMemberOrInstallation(routeauth.HTTP(sharedworkitempb.OperationRecordsAPIGetCreateRecordForm), workItemHandler.CreateRecordForm, workItemsWrite),
		workItemMember(routeauth.HTTP(workitempb.OperationBusinessRecordsAPIListArchivedRecords), workItemHandler.ArchivedRecords),
		workItemMemberOrInstallation(routeauth.HTTP(sharedworkitempb.OperationRecordsAPIGetRecord), workItemHandler.Record, workItemsRead),
	)
	mountCrossSpace(crossSpaceHandler.RecordRoutes())
	bindings = append(bindings,
		workItemMemberOrInstallation(routeauth.HTTP(sharedworkitempb.OperationFilesAPICreateFileUpload), workItemHandler.CreateFileUpload, workItemsWrite),
		workItemMemberOrInstallation(routeauth.HTTP(sharedworkitempb.OperationFilesAPICreateFileUploadBatch), workItemHandler.BatchCreateFileUploads, workItemsWrite),
		workItemMemberOrInstallation(routeauth.HTTP(sharedworkitempb.OperationFilesAPIGetFileUpload), workItemHandler.GetFileUpload, workItemsWrite),
		workItemMemberOrInstallation(routeauth.HTTP(sharedworkitempb.OperationFilesAPICancelFileUpload), workItemHandler.CancelFileUpload, workItemsWrite),
		workItemMemberOrInstallation(routeauth.HTTP(sharedworkitempb.OperationFilesAPISignFileUploadParts), workItemHandler.SignFileUploadParts, workItemsWrite),
		workItemMemberOrInstallation(routeauth.HTTP(sharedworkitempb.OperationFilesAPICompleteFileUpload), workItemHandler.CompleteFileUpload, workItemsWrite),
		workItemMemberOrInstallation(routeauth.HTTP(sharedworkitempb.OperationFilesAPIGetWorkItemAttachmentDownload), workItemHandler.DownloadWorkItemAttachment, workItemsRead),
		workItemMemberOrInstallation(routeauth.HTTP(sharedworkitempb.OperationRecordsAPIUpdateRecord), workItemHandler.UpdateWorkItem, workItemsReadWrite),
		workItemMember(routeauth.HTTP(workitempb.OperationBusinessRecordsAPIDeleteRecord), workItemHandler.DeleteRecord),
		workItemMember(routeauth.HTTP(workitempb.OperationBusinessRecordsAPIListRecordRecycleBin), workItemHandler.RecordRecycleBin),
		workItemMember(routeauth.HTTP(workitempb.OperationBusinessRecordsAPIRestoreRecordFromRecycleBin), workItemHandler.RestoreRecordFromRecycleBin),
		workItemMemberOrInstallation(routeauth.HTTP(sharedworkitempb.OperationRecordsAPIGetRecordDetailForm), workItemHandler.RecordDetailForm, workItemsRead),
		mountMetrics(metricsHandler.RecordDetailMetricChartsRoute()),
		mountMetrics(metricsHandler.QueryRecordDetailMetricChartRoute()),
		mountMetrics(metricsHandler.DrilldownRecordDetailMetricChartRoute()),
		workItemMemberOrInstallation(routeauth.HTTP(sharedworkitempb.OperationRecordsAPIGetRecordRollups), workItemHandler.RecordRollups, workItemsRead),
		workItemMember(routeauth.HTTP(workitempb.OperationBusinessWorkflowAPIGetRecordNodeFlow), workItemHandler.RecordNodeFlow),
		workItemMember(routeauth.HTTP(workitempb.OperationBusinessWorkflowAPIActOnRecordNode), workItemHandler.ActOnRecordNode),
		workItemMember(routeauth.HTTP(workitempb.OperationBusinessWorkflowAPIActOnRecordNodeFromNotification), workItemHandler.ActOnRecordNodeFromNotification),
		workItemMember(routeauth.HTTP(workitempb.OperationBusinessWorkflowAPIWithdrawRecordNodeIntent), workItemHandler.WithdrawRecordNodeIntent),
	)
	for _, route := range reviewHandler.Routes(workItemsRead) {
		bindings = append(bindings, authorizationHTTPBinding{
			owner: conf.RoleWorkItem,
			entry: route.Entry,
			handler: svc.authorizeAuthenticated(route.Entry, func(ctx kratoshttp.Context, request authenticatedHTTPRequest, subject authz.Subject) error {
				actor := reviewbiz.Actor{Subject: subject, RequestID: request.requestID, Bearer: request.bearer}
				return route.Handler(ctx, actor)
			}),
		})
	}
	bindings = append(bindings,
		workItemMember(routeauth.HTTP(workitempb.OperationBusinessWorkflowAPISetRecordNodeAssignees), workItemHandler.SetRecordNodeAssignees),
		workItemMember(routeauth.HTTP(workitempb.OperationBusinessRecordsAPICopyRecord), workItemHandler.CopyWorkItem),
		workItemMember(routeauth.HTTP(workitempb.OperationBusinessRecordsAPIListRecordPresets), workItemHandler.ListRecordPresets),
		workItemMember(routeauth.HTTP(workitempb.OperationBusinessRecordsAPIGetRecordPreset), workItemHandler.GetRecordPreset),
		workItemMember(routeauth.HTTP(workitempb.OperationBusinessRecordsAPICreateRecordPreset), workItemHandler.CreateRecordPreset),
		workItemMember(routeauth.HTTP(workitempb.OperationBusinessRecordsAPIUpdateRecordPreset), workItemHandler.UpdateRecordPreset),
		workItemMember(routeauth.HTTP(workitempb.OperationBusinessRecordsAPIDeleteRecordPreset), workItemHandler.DeleteRecordPreset),
		workItemMember(routeauth.HTTP(workitempb.OperationBusinessRecordsAPIPreviewRecordTypeChange), workItemHandler.PreviewRecordTypeChange),
		workItemMember(routeauth.HTTP(workitempb.OperationBusinessRecordsAPIChangeRecordType), workItemHandler.ChangeRecordType),
		workItemMember(routeauth.HTTP(workitempb.OperationBusinessRecordsAPIPreviewRecordMove), workItemHandler.PreviewRecordMove),
		workItemMember(routeauth.HTTP(workitempb.OperationBusinessRecordsAPIMoveRecord), workItemHandler.MoveRecord),
		workItemMember(routeauth.HTTP(workitempb.OperationBusinessRecordsAPITerminateRecord), workItemHandler.TerminateRecord),
		workItemMember(routeauth.HTTP(workitempb.OperationBusinessRecordsAPIResumeRecord), workItemHandler.ResumeRecord),
		workItemMember(routeauth.HTTP(workitempb.OperationBusinessRecordsAPIFreezeRecord), workItemHandler.FreezeRecord),
		workItemMember(routeauth.HTTP(workitempb.OperationBusinessRecordsAPIUnfreezeRecord), workItemHandler.UnfreezeRecord),
		workItemMember(routeauth.HTTP(workitempb.OperationBusinessRecordsAPIListProjectSprints), workItemHandler.ListProjectSprints),
		workItemMember(routeauth.HTTP(workitempb.OperationBusinessRecordsAPIGetSprintReport), workItemHandler.GetSprintReport),
		workItemMember(routeauth.HTTP(workitempb.OperationBusinessRecordsAPIMoveSprintItems), workItemHandler.MoveSprintItems),
		workItemMember(routeauth.HTTP(workitempb.OperationBusinessRecordsAPIUpdateRecordFieldGroup), workItemHandler.UpdateRecordFieldGroup),
		workItemMember(routeauth.HTTP(workitempb.OperationBusinessRecordsAPIQueryRecordHistory), workItemHandler.QueryRecordHistory),
		workItemMember(routeauth.HTTP(workitempb.OperationBusinessRecordsAPIArchiveRecord), workItemHandler.ArchiveRecord),
		workItemMember(routeauth.HTTP(workitempb.OperationBusinessRecordsAPIRestoreRecord), workItemHandler.RestoreArchivedRecord),
		workItemMember(routeauth.HTTP(workitempb.OperationBusinessRecordsAPIListRecordHistory), workItemHandler.RecordHistory),
		workItemMember(routeauth.HTTP(workitempb.OperationCollaborationAPIListRecordComments), workItemHandler.RecordComments),
		workItemMember(routeauth.HTTP(workitempb.OperationCollaborationAPIListRecordFollowers), workItemHandler.RecordFollowers),
		workItemMember(routeauth.HTTP(workitempb.OperationBusinessRecordsAPIFollowWorkItem), workItemHandler.FollowRecord),
		workItemMember(routeauth.HTTP(workitempb.OperationBusinessRecordsAPIUnfollowWorkItem), workItemHandler.UnfollowRecord),
		workItemMember(routeauth.HTTP(workitempb.OperationCollaborationAPICreateRecordComment), workItemHandler.CreateRecordComment),
		workItemMember(routeauth.HTTP(workitempb.OperationCollaborationAPIGetRecordComment), workItemHandler.RecordComment),
		workItemMember(routeauth.HTTP(workitempb.OperationCollaborationAPIUpdateRecordComment), workItemHandler.UpdateRecordComment),
		workItemMember(routeauth.HTTP(workitempb.OperationCollaborationAPIDeleteRecordComment), workItemHandler.DeleteRecordComment),
		workItemMember(routeauth.HTTP(workitempb.OperationCollaborationAPIAddRecordCommentReaction), workItemHandler.AddRecordCommentReaction),
		workItemMember(routeauth.HTTP(workitempb.OperationCollaborationAPIRemoveRecordCommentReaction), workItemHandler.RemoveRecordCommentReaction),
	)
	for _, route := range planningHandler.WorkTimeEntryRoutes() {
		bindings = append(bindings, mountPlanning(route))
	}
	bindings = append(bindings,
		workItemMemberOrInstallation(routeauth.HTTP(sharedworkitempb.OperationRelationsAPIListRecordLinks), workItemHandler.ListRecordLinks, workItemsRead),
		workItemMemberOrInstallation(routeauth.HTTP(sharedworkitempb.OperationRelationsAPIReadRecordRelatedView), workItemHandler.ReadRecordRelatedView, workItemsRead),
		workItemMemberOrInstallation(routeauth.HTTP(sharedworkitempb.OperationRelationsAPIQueryRecordRelatedView), workItemHandler.QueryRecordRelatedView, workItemsRead),
		viewsMember(routeauth.HTTP(insightspb.OperationBusinessViewsAPIGetRecordRelatedViewSettings), viewsWriteHandler.GetRecordRelatedViewSettings),
		viewsMember(routeauth.HTTP(insightspb.OperationBusinessViewsAPIPutRecordRelatedViewSettings), viewsWriteHandler.PutRecordRelatedViewSettings),
		workItemMemberOrInstallation(routeauth.HTTP(sharedworkitempb.OperationRelationsAPIAttachRecordRelatedViewItems), workItemHandler.AttachRecordRelatedViewItems, workItemsReadWrite),
		workItemMemberOrInstallation(routeauth.HTTP(sharedworkitempb.OperationRelationsAPIPreviewRecordRelatedViewAttach), workItemHandler.PreviewRecordRelatedViewAttach, workItemsReadWrite),
		workItemMemberOrInstallation(routeauth.HTTP(sharedworkitempb.OperationRelationsAPILocalRelatedViewCreateOptions), workItemHandler.LocalRelatedViewCreateOptions, workItemsReadWrite),
		workItemMemberOrInstallation(routeauth.HTTP(sharedworkitempb.OperationRelationsAPICreateRecordLinkFromView), workItemHandler.CreateRecordLinkFromView, workItemsReadWrite),
		workItemMemberOrInstallation(routeauth.HTTP(sharedworkitempb.OperationRelationsAPIListRecordLinkCandidates), workItemHandler.ListRecordLinkCandidates, workItemsReadWrite),
		workItemMemberOrInstallation(routeauth.HTTP(sharedworkitempb.OperationRelationsAPICreateLink), workItemHandler.CreateLink, workItemsWrite),
		workItemMemberOrInstallation(routeauth.HTTP(sharedworkitempb.OperationRelationsAPIDeleteLink), workItemHandler.DeleteLink, workItemsWrite),
		workItemMemberOrInstallation(routeauth.HTTP(sharedworkitempb.OperationRelationsAPIListDevelopmentLinks), workItemHandler.DevelopmentLinks, workItemsRead),
		workItemMemberOrInstallation(routeauth.HTTP(sharedworkitempb.OperationRelationsAPIReportDevelopmentLink), workItemHandler.ReportDevelopmentLink, workItemsWrite),
		workItemMemberOrInstallation(routeauth.HTTP(sharedworkitempb.OperationRelationsAPIDeleteDevelopmentLink), workItemHandler.DeleteDevelopmentLink, workItemsWrite),
		workItemMemberOrInstallation(routeauth.HTTP(sharedworkitempb.OperationRelationsAPIReplaceLink), workItemHandler.ReplaceLink, workItemsWrite),
	)
	mountAutomation := func(routes ...automationapi.Route) {
		for _, route := range routes {
			bindings = append(bindings, authorizationHTTPBinding{
				owner: conf.RoleProject,
				entry: route.Entry,
				handler: svc.authorizeAuthenticated(route.Entry, func(ctx kratoshttp.Context, authenticated authenticatedHTTPRequest, subject authz.Subject) error {
					return route.Handler(ctx, subject, authenticated.requestID)
				}),
			})
		}
	}
	mountAutomation(automationHandler.CatalogRoutes()...)
	mountNotification(notificationHandler.ProjectChannelRoute())
	mountAutomation(automationHandler.RuleRoutes()...)
	bindings = append(bindings, svc.agentRoutes()...)
	return append(bindings, svc.agentToolRoutes()...)
}
