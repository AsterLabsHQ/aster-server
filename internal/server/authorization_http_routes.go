package server

import (
	"context"
	"net/http"
	"net/url"
	"slices"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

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
	raw := func(method, path string, credentials authz.CredentialSet, handler kratoshttp.HandlerFunc) authorizationHTTPBinding {
		return authorizationHTTPBinding{
			owner: conf.RoleIdentity,
			entry: routeauth.HTTPEntry{
				Method:      method,
				Path:        path,
				Credentials: credentials,
			},
			handler: handler,
		}
	}
	definitionHandler := svc.definitionHandler()
	definitionMember := func(method, path string, handler func(kratoshttp.Context, definitionbiz.Actor) error) authorizationHTTPBinding {
		return svc.bindDefinition(method, path, authz.MemberCredentials, handler)
	}
	viewsWriteHandler := svc.viewsWriteHandler()
	viewsMember := func(method, path string, handler func(kratoshttp.Context, viewsmodel.Actor) error) authorizationHTTPBinding {
		return svc.bindViews(method, path, authz.MemberCredentials, handler)
	}
	viewsMemberOrInstallation := func(method, path string, handler func(kratoshttp.Context, viewsmodel.Actor) error, applicationScopes ...[]string) authorizationHTTPBinding {
		return svc.bindViews(method, path, authz.MemberOrInstallationCredentials, handler, applicationScopes...)
	}
	workItemHandler := svc.workItemHandler()
	workItemMember := func(method, path string, handler func(kratoshttp.Context, workitemmodel.Actor) error) authorizationHTTPBinding {
		return svc.bindWorkItem(method, path, authz.MemberCredentials, handler)
	}
	workItemMemberOrInstallation := func(method, path string, handler func(kratoshttp.Context, workitemmodel.Actor) error, applicationScopes ...[]string) authorizationHTTPBinding {
		return svc.bindWorkItem(method, path, authz.MemberOrInstallationCredentials, handler, applicationScopes...)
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
		ResolveSite:             svc.requestSite,
		OrganizationOrigin:      svc.addresses.OrganizationOrigin,
		AccountOrigin:           svc.addresses.AccountOrigin(),
		ReadJSON:                readJSONInto,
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
		Method: routeauth.GetCurrentMemberMethod, Path: routeauth.GetCurrentMemberPath,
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
		raw(routeauth.CheckHealthMethod, routeauth.CheckHealthPath, authz.CredentialAnonymous, svc.health),
		raw(routeauth.GetOpenAPIMethod, routeauth.GetOpenAPIPath, authz.CredentialAnonymous, serveOpenAPI),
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
	bindings = append(bindings, workItemMember(routeauth.ListFollowedWorkItemsMethod, routeauth.ListFollowedWorkItemsPath, workItemHandler.FollowedRecords))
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
		workItemMember(routeauth.ListMyWorkMethod, routeauth.ListMyWorkPath, workItemHandler.MyWork),
		mountPlanning(planningHandler.MyWorkTimeRoute()),
		viewsMember(routeauth.ListPanoramaViewsMethod, routeauth.ListPanoramaViewsPath, viewsWriteHandler.PanoramaViews),
		viewsMember(routeauth.CreatePanoramaViewMethod, routeauth.CreatePanoramaViewPath, viewsWriteHandler.CreatePanoramaView),
		viewsMember(routeauth.GetPanoramaViewMethod, routeauth.GetPanoramaViewPath, viewsWriteHandler.PanoramaView),
		viewsMember(routeauth.UpdatePanoramaViewMethod, routeauth.UpdatePanoramaViewPath, viewsWriteHandler.UpdatePanoramaView),
		viewsMember(routeauth.GetPanoramaViewAccessMethod, routeauth.GetPanoramaViewAccessPath, viewsWriteHandler.PanoramaViewAccess),
		viewsMember(routeauth.UpdatePanoramaViewAccessMethod, routeauth.UpdatePanoramaViewAccessPath, viewsWriteHandler.UpdatePanoramaViewAccess),
		viewsMember(routeauth.DeletePanoramaViewMethod, routeauth.DeletePanoramaViewPath, viewsWriteHandler.DeletePanoramaView),
		viewsMember(routeauth.UpdatePanoramaViewMembershipMethod, routeauth.UpdatePanoramaViewMembershipPath, viewsWriteHandler.UpdatePanoramaViewMembership),
		mountPanorama(panoramaHandler.QueryPanoramaViewRoute()),
		mountMetrics(metricsHandler.QueryPanoramaMetricsRoute()),
		mountPanorama(panoramaHandler.QueryPanoramaWorkloadTimelineRoute()),
		viewsMember(routeauth.PinPanoramaWorkloadViewMethod, routeauth.PinPanoramaWorkloadViewPath, viewsWriteHandler.PinPanoramaWorkloadView),
		viewsMember(routeauth.UnpinPanoramaWorkloadViewMethod, routeauth.UnpinPanoramaWorkloadViewPath, viewsWriteHandler.UnpinPanoramaWorkloadView),
		viewsMember(routeauth.SetPanoramaWorkloadNavigationMethod, routeauth.SetPanoramaWorkloadNavigationPath, viewsWriteHandler.SetPanoramaWorkloadNavigation),
		mountMetrics(metricsHandler.DrilldownPanoramaMetricsRoute()),
		viewsMemberOrInstallation(routeauth.ListPanoramaMetricChartsMethod, routeauth.ListPanoramaMetricChartsPath, viewsWriteHandler.PanoramaMetricCharts, workItemsRead),
		viewsMember(routeauth.CreatePanoramaMetricChartMethod, routeauth.CreatePanoramaMetricChartPath, viewsWriteHandler.CreatePanoramaMetricChart),
		viewsMember(routeauth.ListPanoramaMetricChartRecycleBinMethod, routeauth.ListPanoramaMetricChartRecycleBinPath, viewsWriteHandler.PanoramaMetricChartRecycleBin),
		viewsMemberOrInstallation(routeauth.GetPanoramaMetricChartMethod, routeauth.GetPanoramaMetricChartPath, viewsWriteHandler.PanoramaMetricChart, workItemsRead),
		viewsMember(routeauth.UpdatePanoramaMetricChartMethod, routeauth.UpdatePanoramaMetricChartPath, viewsWriteHandler.UpdatePanoramaMetricChart),
		viewsMember(routeauth.DeletePanoramaMetricChartMethod, routeauth.DeletePanoramaMetricChartPath, viewsWriteHandler.DeletePanoramaMetricChart),
		viewsMember(routeauth.RestorePanoramaMetricChartFromRecycleBinMethod, routeauth.RestorePanoramaMetricChartFromRecycleBinPath, viewsWriteHandler.RestorePanoramaMetricChartFromRecycleBin),
		mountMetrics(metricsHandler.QueryPanoramaMetricChartRoute()),
		mountMetrics(metricsHandler.DrilldownPanoramaMetricChartRoute()),
		definitionMember(routeauth.ListSpacesMethod, routeauth.ListSpacesPath, definitionHandler.Spaces),
		definitionMember(routeauth.CreateSpaceMethod, routeauth.CreateSpacePath, definitionHandler.CreateSpace),
		definitionMember(routeauth.ListSpaceRecycleBinMethod, routeauth.ListSpaceRecycleBinPath, definitionHandler.SpaceRecycleBin),
		definitionMember(routeauth.GetSpaceLifecycleMethod, routeauth.GetSpaceLifecyclePath, definitionHandler.SpaceLifecycle),
		definitionMember(routeauth.RecycleSpaceMethod, routeauth.RecycleSpacePath, definitionHandler.RecycleSpace),
		definitionMember(routeauth.RestoreSpaceFromRecycleBinMethod, routeauth.RestoreSpaceFromRecycleBinPath, definitionHandler.RestoreSpaceFromRecycleBin),
		definitionMember(routeauth.GetSpaceSettingsMethod, routeauth.GetSpaceSettingsPath, definitionHandler.SpaceSettings),
		viewsMember(routeauth.ListPanoramaWorkloadViewPinsMethod, routeauth.ListPanoramaWorkloadViewPinsPath, viewsWriteHandler.PanoramaWorkloadViewPins),
		mountPanorama(panoramaHandler.PanoramaWorkloadNavigationRoute()),
		viewsMember(routeauth.ListPanoramaViewRecycleBinMethod, routeauth.ListPanoramaViewRecycleBinPath, viewsWriteHandler.PanoramaViewRecycleBin),
		viewsMember(routeauth.RestorePanoramaViewFromRecycleBinMethod, routeauth.RestorePanoramaViewFromRecycleBinPath, viewsWriteHandler.RestorePanoramaViewFromRecycleBin),
		mountPanorama(panoramaHandler.QuerySpaceWorkloadTimelineRoute()),
		definitionMember(routeauth.UpdateSpaceSettingsMethod, routeauth.UpdateSpaceSettingsPath, definitionHandler.UpdateSpaceSettings),
		definitionMember(routeauth.GetSpaceAccessPolicyMethod, routeauth.GetSpaceAccessPolicyPath, definitionHandler.SpaceAccessPolicy),
	)
	mountNotification(notificationHandler.SpaceChannelRoutes()...)
	bindings = append(bindings,
		definitionMember(routeauth.ReplaceSpaceAccessPolicyMethod, routeauth.ReplaceSpaceAccessPolicyPath, definitionHandler.ReplaceSpaceAccessPolicy),
		definitionMember(routeauth.ListSpaceAccessRequestsMethod, routeauth.ListSpaceAccessRequestsPath, definitionHandler.SpaceAccessRequests),
		definitionMember(routeauth.SubmitSpaceAccessRequestMethod, routeauth.SubmitSpaceAccessRequestPath, definitionHandler.SubmitSpaceAccessRequest),
		definitionMember(routeauth.GetSpaceAccessRequestDetailMethod, routeauth.GetSpaceAccessRequestDetailPath, definitionHandler.SpaceAccessRequestDetail),
		definitionMember(routeauth.DecideSpaceAccessRequestMethod, routeauth.DecideSpaceAccessRequestPath, definitionHandler.DecideSpaceAccessRequest),
		definitionMember(routeauth.ListSpaceMembersMethod, routeauth.ListSpaceMembersPath, definitionHandler.SpaceMembers),
		definitionMember(routeauth.ListSpaceMemberCandidatesMethod, routeauth.ListSpaceMemberCandidatesPath, definitionHandler.SpaceMemberCandidates),
		definitionMember(routeauth.ListSpacePermissionGroupsMethod, routeauth.ListSpacePermissionGroupsPath, definitionHandler.SpacePermissionGroups),
		definitionMember(routeauth.ListSpacePermissionGroupUsageMethod, routeauth.ListSpacePermissionGroupUsagePath, definitionHandler.SpacePermissionGroupUsage),
		definitionMember(routeauth.ListSpacePermissionGroupHistoricalUsageMethod, routeauth.ListSpacePermissionGroupHistoricalUsagePath, definitionHandler.SpacePermissionGroupHistoricalUsage),
		definitionMember(routeauth.SearchSpacePermissionGroupDepartmentsMethod, routeauth.SearchSpacePermissionGroupDepartmentsPath, definitionHandler.SearchSpacePermissionGroupDepartments),
		definitionMember(routeauth.GetSpaceDepartmentGrantsMethod, routeauth.GetSpaceDepartmentGrantsPath, definitionHandler.SpaceDepartmentGrants),
		definitionMember(routeauth.ReplaceSpaceDepartmentGrantsMethod, routeauth.ReplaceSpaceDepartmentGrantsPath, definitionHandler.ReplaceSpaceDepartmentGrants),
		definitionMember(routeauth.ListSpaceUserGroupsMethod, routeauth.ListSpaceUserGroupsPath, definitionHandler.SpaceUserGroups),
		definitionMember(routeauth.CreateSpaceUserGroupMethod, routeauth.CreateSpaceUserGroupPath, definitionHandler.CreateSpaceUserGroup),
		definitionMember(routeauth.GetSpaceUserGroupMethod, routeauth.GetSpaceUserGroupPath, definitionHandler.SpaceUserGroup),
		definitionMember(routeauth.UpdateSpaceUserGroupMethod, routeauth.UpdateSpaceUserGroupPath, definitionHandler.UpdateSpaceUserGroup),
		definitionMember(routeauth.GetSpaceBusinessLinesMethod, routeauth.GetSpaceBusinessLinesPath, definitionHandler.SpaceBusinessLines),
		definitionMember(routeauth.ReplaceSpaceBusinessLinesMethod, routeauth.ReplaceSpaceBusinessLinesPath, definitionHandler.ReplaceSpaceBusinessLines),
		definitionMember(routeauth.GetSpaceBusinessLineNodeGrantsMethod, routeauth.GetSpaceBusinessLineNodeGrantsPath, definitionHandler.SpaceBusinessLineNodeGrants),
		definitionMember(routeauth.ReplaceSpaceBusinessLineNodeGrantsMethod, routeauth.ReplaceSpaceBusinessLineNodeGrantsPath, definitionHandler.ReplaceSpaceBusinessLineNodeGrants),
		definitionMember(routeauth.SetSpaceMemberMethod, routeauth.SetSpaceMemberPath, definitionHandler.SetSpaceMember),
		definitionMember(routeauth.RemoveSpaceMemberMethod, routeauth.RemoveSpaceMemberPath, definitionHandler.RemoveSpaceMember),
		definitionMember(routeauth.ListSpaceAuditMethod, routeauth.ListSpaceAuditPath, definitionHandler.SpaceAudit),
		definitionMember(routeauth.GetSpaceAuditEventMethod, routeauth.GetSpaceAuditEventPath, definitionHandler.SpaceAuditEvent),
	)
	mountCrossSpace(crossSpaceHandler.SpaceRoutes())
	bindings = append(bindings,
		svc.bindDefinition(routeauth.ListProjectsMethod, routeauth.ListProjectsPath, authz.MemberOrInstallationCredentials, definitionHandler.Projects, projectsRead),
		definitionMember(routeauth.CreateProjectMethod, routeauth.CreateProjectPath, definitionHandler.CreateProject),
		definitionMember(routeauth.ListProjectRecycleBinMethod, routeauth.ListProjectRecycleBinPath, definitionHandler.ProjectRecycleBin),
		definitionMember(routeauth.GetProjectLifecycleMethod, routeauth.GetProjectLifecyclePath, definitionHandler.ProjectLifecycle),
		definitionMember(routeauth.DeleteProjectMethod, routeauth.DeleteProjectPath, definitionHandler.DeleteProject),
		definitionMember(routeauth.RestoreProjectFromRecycleBinMethod, routeauth.RestoreProjectFromRecycleBinPath, definitionHandler.RestoreProjectFromRecycleBin),
		definitionMember(routeauth.PreviewProjectCreationMethod, routeauth.PreviewProjectCreationPath, definitionHandler.PreviewProjectCreation),
		definitionMember(routeauth.GetProjectConfigurationMethod, routeauth.GetProjectConfigurationPath, definitionHandler.ProjectConfig),
		svc.bindDefinition(routeauth.GetProjectBusinessLinesMethod, routeauth.GetProjectBusinessLinesPath, authz.MemberOrInstallationCredentials, definitionHandler.ProjectBusinessLines, workItemsRead),
		definitionMember(routeauth.PublishProjectConfigurationMethod, routeauth.PublishProjectConfigurationPath, definitionHandler.PublishConfig),
		definitionMember(routeauth.ListProjectConfigurationAuditMethod, routeauth.ListProjectConfigurationAuditPath, definitionHandler.ProjectConfigurationAudit),
		definitionMember(routeauth.GetProjectConfigurationAuditEventMethod, routeauth.GetProjectConfigurationAuditEventPath, definitionHandler.ProjectConfigurationAuditEvent),
		definitionMember(routeauth.GetProjectDefinitionDraftMethod, routeauth.GetProjectDefinitionDraftPath, definitionHandler.ProjectDefinitionDraft),
		definitionMember(routeauth.SaveProjectDefinitionDraftMethod, routeauth.SaveProjectDefinitionDraftPath, definitionHandler.SaveProjectDefinitionDraft),
		definitionMember(routeauth.PreviewProjectDefinitionDraftMethod, routeauth.PreviewProjectDefinitionDraftPath, definitionHandler.PreviewProjectDefinitionDraft),
		definitionMember(routeauth.SimulateProjectDefinitionDraftMethod, routeauth.SimulateProjectDefinitionDraftPath, definitionHandler.SimulateProjectDefinitionDraft),
		definitionMember(routeauth.PublishProjectDefinitionDraftMethod, routeauth.PublishProjectDefinitionDraftPath, definitionHandler.PublishProjectDefinitionDraft),
		definitionMember(routeauth.ListProjectDefinitionReleasesMethod, routeauth.ListProjectDefinitionReleasesPath, definitionHandler.ProjectDefinitionReleases),
		definitionMember(routeauth.GetProjectDefinitionReleaseMethod, routeauth.GetProjectDefinitionReleasePath, definitionHandler.ProjectDefinitionRelease),
		definitionMember(routeauth.GetProjectWorkflowUpgradeMethod, routeauth.GetProjectWorkflowUpgradePath, definitionHandler.ProjectWorkflowUpgrade),
		definitionMember(routeauth.CompareProjectDefinitionReleasesMethod, routeauth.CompareProjectDefinitionReleasesPath, definitionHandler.CompareProjectDefinitionReleases),
		definitionMember(routeauth.RestoreProjectDefinitionDraftMethod, routeauth.RestoreProjectDefinitionDraftPath, definitionHandler.RestoreProjectDefinitionDraft),
		definitionMember(routeauth.ListWorkItemTypeReusesMethod, routeauth.ListWorkItemTypeReusesPath, definitionHandler.WorkItemTypeReuses),
		definitionMember(routeauth.CreateWorkItemTypeReuseMethod, routeauth.CreateWorkItemTypeReusePath, definitionHandler.CreateWorkItemTypeReuse),
		definitionMember(routeauth.ApproveWorkItemTypeReuseMethod, routeauth.ApproveWorkItemTypeReusePath, definitionHandler.ApproveWorkItemTypeReuse),
		definitionMember(routeauth.DetachWorkItemTypeReuseMethod, routeauth.DetachWorkItemTypeReusePath, definitionHandler.DetachWorkItemTypeReuse),
		definitionMember(routeauth.ListIncomingWorkItemTypeReusesMethod, routeauth.ListIncomingWorkItemTypeReusesPath, definitionHandler.IncomingWorkItemTypeReuses),
		workItemMember(routeauth.GetProjectRoleDefaultBindingsMethod, routeauth.GetProjectRoleDefaultBindingsPath, workItemHandler.ProjectRoleDefaultBindings),
		workItemMember(routeauth.ReplaceProjectRoleDefaultBindingsMethod, routeauth.ReplaceProjectRoleDefaultBindingsPath, workItemHandler.ReplaceProjectRoleDefaultBindings),
	)
	mountCrossSpace(crossSpaceHandler.FieldBindingRoutes())
	for _, route := range planningHandler.DateRuleBindingsRoutes() {
		bindings = append(bindings, mountPlanningActor(route))
	}
	mountCrossSpace(crossSpaceHandler.FieldCandidateRoutes())
	bindings = append(bindings,
		definitionMember(routeauth.PreviewProjectTemplateCaptureMethod, routeauth.PreviewProjectTemplateCapturePath, definitionHandler.PreviewProjectTemplateCapture),
		definitionMember(routeauth.ListProjectTemplatesMethod, routeauth.ListProjectTemplatesPath, definitionHandler.Templates),
		definitionMember(routeauth.CreateProjectTemplateMethod, routeauth.CreateProjectTemplatePath, definitionHandler.CreateTemplate),
		definitionMember(routeauth.ListProjectTemplateRecycleBinMethod, routeauth.ListProjectTemplateRecycleBinPath, definitionHandler.TemplateRecycleBin),
		definitionMember(routeauth.DeleteProjectTemplateMethod, routeauth.DeleteProjectTemplatePath, definitionHandler.DeleteTemplate),
		definitionMember(routeauth.RestoreProjectTemplateMethod, routeauth.RestoreProjectTemplatePath, definitionHandler.RestoreTemplateFromRecycleBin),
		definitionMember(routeauth.ListProjectTemplateDraftsMethod, routeauth.ListProjectTemplateDraftsPath, definitionHandler.TemplateDrafts),
		definitionMember(routeauth.GetProjectTemplateDraftMethod, routeauth.GetProjectTemplateDraftPath, definitionHandler.TemplateDraft),
		definitionMember(routeauth.SaveProjectTemplateDraftMethod, routeauth.SaveProjectTemplateDraftPath, definitionHandler.SaveTemplateDraft),
		definitionMember(routeauth.PreviewProjectTemplateImportMethod, routeauth.PreviewProjectTemplateImportPath, definitionHandler.PreviewProjectTemplateImport),
		definitionMember(routeauth.ImportProjectTemplateMethod, routeauth.ImportProjectTemplatePath, definitionHandler.ImportProjectTemplate),
		definitionMember(routeauth.ValidateProjectTemplateDraftPublicationMethod, routeauth.ValidateProjectTemplateDraftPublicationPath, definitionHandler.ValidateTemplateDraftPublication),
		definitionMember(routeauth.SimulateProjectTemplateDraftWorkflowMethod, routeauth.SimulateProjectTemplateDraftWorkflowPath, definitionHandler.SimulateTemplateDraft),
		definitionMember(routeauth.PublishProjectTemplateDraftMethod, routeauth.PublishProjectTemplateDraftPath, definitionHandler.PublishTemplateDraft),
		definitionMember(routeauth.ListProjectTemplateReleasesMethod, routeauth.ListProjectTemplateReleasesPath, definitionHandler.TemplateReleases),
		definitionMember(routeauth.GetProjectTemplateReleaseMethod, routeauth.GetProjectTemplateReleasePath, definitionHandler.TemplateRelease),
		definitionMember(routeauth.ListProjectTemplateUpgradeProjectsMethod, routeauth.ListProjectTemplateUpgradeProjectsPath, definitionHandler.TemplateUpgradeProjects),
		definitionMember(routeauth.PreviewProjectTemplateUpgradeMethod, routeauth.PreviewProjectTemplateUpgradePath, definitionHandler.PreviewTemplateUpgrade),
		definitionMember(routeauth.ApplyProjectTemplateUpgradeMethod, routeauth.ApplyProjectTemplateUpgradePath, definitionHandler.ApplyTemplateUpgrade),
		workItemMember(routeauth.GetProjectWorkspaceMethod, routeauth.GetProjectWorkspacePath, workItemHandler.Workspace),
		definitionMember(routeauth.ListProjectMembersMethod, routeauth.ListProjectMembersPath, definitionHandler.ProjectMembers),
		definitionMember(routeauth.PreviewProjectPermissionsMethod, routeauth.PreviewProjectPermissionsPath, definitionHandler.PreviewProjectPermissions),
		definitionMember(routeauth.ListProjectPermissionGroupsMethod, routeauth.ListProjectPermissionGroupsPath, definitionHandler.ProjectPermissionGroups),
		definitionMember(routeauth.ListProjectMemberCandidatesMethod, routeauth.ListProjectMemberCandidatesPath, definitionHandler.MemberCandidates),
		definitionMember(routeauth.SetProjectMemberMethod, routeauth.SetProjectMemberPath, definitionHandler.SetProjectMember),
		definitionMember(routeauth.RemoveProjectMemberMethod, routeauth.RemoveProjectMemberPath, definitionHandler.RemoveProjectMember),
		mountViews(viewsHandler.ListViewsRoute()),
		viewsMember(routeauth.ListProjectViewRecycleBinMethod, routeauth.ListProjectViewRecycleBinPath, viewsWriteHandler.ViewRecycleBin),
		viewsMember(routeauth.RestoreProjectViewFromRecycleBinMethod, routeauth.RestoreProjectViewFromRecycleBinPath, viewsWriteHandler.RestoreViewFromRecycleBin),
		viewsMember(routeauth.CreateSavedViewMethod, routeauth.CreateSavedViewPath, viewsWriteHandler.CreateView),
		mountViews(viewsHandler.GetViewRoute()),
		viewsMember(routeauth.UpdateSavedViewMethod, routeauth.UpdateSavedViewPath, viewsWriteHandler.UpdateView),
		viewsMember(routeauth.GetProjectViewAccessMethod, routeauth.GetProjectViewAccessPath, viewsWriteHandler.ProjectViewAccess),
		viewsMember(routeauth.UpdateProjectViewAccessMethod, routeauth.UpdateProjectViewAccessPath, viewsWriteHandler.UpdateProjectViewAccess),
		viewsMember(routeauth.UpdateFixedViewMembershipMethod, routeauth.UpdateFixedViewMembershipPath, viewsWriteHandler.UpdateFixedViewMembership),
		viewsMember(routeauth.DeleteSavedViewMethod, routeauth.DeleteSavedViewPath, viewsWriteHandler.DeleteView),
		viewsMemberOrInstallation(routeauth.ListProjectViewMetricChartsMethod, routeauth.ListProjectViewMetricChartsPath, viewsWriteHandler.ProjectViewMetricCharts, workItemsRead),
		viewsMember(routeauth.CreateProjectViewMetricChartMethod, routeauth.CreateProjectViewMetricChartPath, viewsWriteHandler.CreateProjectViewMetricChart),
		viewsMember(routeauth.ListProjectViewMetricChartRecycleBinMethod, routeauth.ListProjectViewMetricChartRecycleBinPath, viewsWriteHandler.ProjectViewMetricChartRecycleBin),
		viewsMemberOrInstallation(routeauth.GetProjectViewMetricChartMethod, routeauth.GetProjectViewMetricChartPath, viewsWriteHandler.ProjectViewMetricChart, workItemsRead),
		viewsMember(routeauth.UpdateProjectViewMetricChartMethod, routeauth.UpdateProjectViewMetricChartPath, viewsWriteHandler.UpdateProjectViewMetricChart),
		viewsMember(routeauth.DeleteProjectViewMetricChartMethod, routeauth.DeleteProjectViewMetricChartPath, viewsWriteHandler.DeleteProjectViewMetricChart),
		viewsMember(routeauth.RestoreProjectViewMetricChartFromRecycleBinMethod, routeauth.RestoreProjectViewMetricChartFromRecycleBinPath, viewsWriteHandler.RestoreProjectViewMetricChartFromRecycleBin),
		mountMetrics(metricsHandler.QueryProjectViewMetricChartRoute()),
		mountMetrics(metricsHandler.DrilldownProjectViewMetricChartRoute()),
		viewsMemberOrInstallation(routeauth.ListProjectMetricBoardsMethod, routeauth.ListProjectMetricBoardsPath, viewsWriteHandler.MetricBoards, workItemsRead),
		viewsMember(routeauth.CreateProjectMetricBoardMethod, routeauth.CreateProjectMetricBoardPath, viewsWriteHandler.CreateMetricBoard),
		viewsMember(routeauth.ListProjectMetricBoardRecycleBinMethod, routeauth.ListProjectMetricBoardRecycleBinPath, viewsWriteHandler.MetricBoardRecycleBin),
		viewsMember(routeauth.ListSpaceMetricBoardsMethod, routeauth.ListSpaceMetricBoardsPath, viewsWriteHandler.MetricBoards),
		viewsMember(routeauth.CreateSpaceMetricBoardMethod, routeauth.CreateSpaceMetricBoardPath, viewsWriteHandler.CreateMetricBoard),
		viewsMember(routeauth.ListSpaceMetricBoardRecycleBinMethod, routeauth.ListSpaceMetricBoardRecycleBinPath, viewsWriteHandler.MetricBoardRecycleBin),
		viewsMemberOrInstallation(routeauth.GetMetricBoardMethod, routeauth.GetMetricBoardPath, viewsWriteHandler.MetricBoard, workItemsRead),
		viewsMember(routeauth.UpdateMetricBoardMethod, routeauth.UpdateMetricBoardPath, viewsWriteHandler.UpdateMetricBoard),
		viewsMember(routeauth.DeleteMetricBoardMethod, routeauth.DeleteMetricBoardPath, viewsWriteHandler.DeleteMetricBoard),
		viewsMember(routeauth.RestoreMetricBoardFromRecycleBinMethod, routeauth.RestoreMetricBoardFromRecycleBinPath, viewsWriteHandler.RestoreMetricBoardFromRecycleBin),
		viewsMember(routeauth.GetMetricBoardAccessMethod, routeauth.GetMetricBoardAccessPath, viewsWriteHandler.MetricBoardAccess),
		viewsMember(routeauth.UpdateMetricBoardAccessMethod, routeauth.UpdateMetricBoardAccessPath, viewsWriteHandler.UpdateMetricBoardAccess),
		viewsMemberOrInstallation(routeauth.ListMetricBoardChartsMethod, routeauth.ListMetricBoardChartsPath, viewsWriteHandler.MetricBoardCharts, workItemsRead),
		viewsMember(routeauth.CreateMetricBoardChartMethod, routeauth.CreateMetricBoardChartPath, viewsWriteHandler.CreateMetricBoardChart),
		viewsMember(routeauth.ListMetricBoardChartRecycleBinMethod, routeauth.ListMetricBoardChartRecycleBinPath, viewsWriteHandler.MetricBoardChartRecycleBin),
		viewsMemberOrInstallation(routeauth.GetMetricBoardChartMethod, routeauth.GetMetricBoardChartPath, viewsWriteHandler.MetricBoardChart, workItemsRead),
		viewsMember(routeauth.UpdateMetricBoardChartMethod, routeauth.UpdateMetricBoardChartPath, viewsWriteHandler.UpdateMetricBoardChart),
		viewsMember(routeauth.DeleteMetricBoardChartMethod, routeauth.DeleteMetricBoardChartPath, viewsWriteHandler.DeleteMetricBoardChart),
		viewsMember(routeauth.RestoreMetricBoardChartFromRecycleBinMethod, routeauth.RestoreMetricBoardChartFromRecycleBinPath, viewsWriteHandler.RestoreMetricBoardChartFromRecycleBin),
		mountMetrics(metricsHandler.QueryMetricBoardChartRoute()),
		mountMetrics(metricsHandler.DrilldownMetricBoardChartRoute()),
		viewsMember(routeauth.RefreshMetricChartSnapshotMethod, routeauth.RefreshMetricChartSnapshotPath, viewsWriteHandler.RefreshMetricChartSnapshot),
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
		workItemMemberOrInstallation(routeauth.CreateRecordMethod, routeauth.CreateRecordPath, workItemHandler.CreateWorkItem, workItemsReadWrite),
		mountWorkItemQuery(workItemQueryHandler.ListRecordsRoute()),
		mountWorkItemQuery(workItemQueryHandler.QueryRecordsRoute()),
		mountViews(viewsHandler.QueryProjectViewTreeRoute()),
		mountSchedule(scheduleHandler.QueryProjectViewScheduleRoute()),
		mountWorkItemQuery(workItemQueryHandler.QueryRecordsAcrossProjectsRoute()),
		mountSearch(searchHandler.GlobalSearchRoute()),
		mountSearch(searchHandler.SuggestSearchRoute()),
		workItemMemberOrInstallation(routeauth.PreviewRecordBatchUpdateMethod, routeauth.PreviewRecordBatchUpdatePath, workItemHandler.PreviewRecordBatchUpdate, workItemsReadWrite),
		workItemMemberOrInstallation(routeauth.ApplyRecordBatchUpdateMethod, routeauth.ApplyRecordBatchUpdatePath, workItemHandler.ApplyRecordBatchUpdate, workItemsReadWrite),
		workItemMember(routeauth.PreviewRecordBatchTransitionMethod, routeauth.PreviewRecordBatchTransitionPath, workItemHandler.PreviewRecordBatchTransition),
		workItemMember(routeauth.ApplyRecordBatchTransitionMethod, routeauth.ApplyRecordBatchTransitionPath, workItemHandler.ApplyRecordBatchTransition),
		workItemMember(routeauth.PreviewRecordBatchNodeActionMethod, routeauth.PreviewRecordBatchNodeActionPath, workItemHandler.PreviewRecordBatchNodeAction),
		workItemMember(routeauth.ApplyRecordBatchNodeActionMethod, routeauth.ApplyRecordBatchNodeActionPath, workItemHandler.ApplyRecordBatchNodeAction),
		workItemMember(routeauth.PreviewRecordBatchLifecycleMethod, routeauth.PreviewRecordBatchLifecyclePath, workItemHandler.PreviewRecordBatchLifecycle),
		workItemMember(routeauth.ApplyRecordBatchLifecycleMethod, routeauth.ApplyRecordBatchLifecyclePath, workItemHandler.ApplyRecordBatchLifecycle),
		mountWorkItemQuery(workItemQueryHandler.ExportRecordsRoute()),
	)
	for _, route := range importHandler.Routes(workItemsWrite) {
		bindings = append(bindings, authorizationHTTPBinding{
			owner: conf.RoleWorkItem,
			entry: route.Entry,
			handler: svc.authorizeAuthenticated(route.Entry, func(ctx kratoshttp.Context, request authenticatedHTTPRequest, subject authz.Subject) error {
				actor := importexportbiz.Actor{Subject: subject, RequestID: request.requestID, Bearer: request.bearer}
				return route.Handler(ctx, actor)
			}),
		})
	}
	bindings = append(bindings,
		workItemMember(routeauth.PreviewRecordWorkflowMigrationMethod, routeauth.PreviewRecordWorkflowMigrationPath, workItemHandler.PreviewRecordWorkflowMigration),
		workItemMember(routeauth.ApplyRecordWorkflowMigrationMethod, routeauth.ApplyRecordWorkflowMigrationPath, workItemHandler.ApplyRecordWorkflowMigration),
		workItemMemberOrInstallation(routeauth.GetProjectRecordSchemaMethod, routeauth.GetProjectRecordSchemaPath, workItemHandler.ProjectRecordSchema, workItemsRead),
		mountPanorama(panoramaHandler.PanoramaWorkloadSourceOptionsRoute()),
		workItemMemberOrInstallation(routeauth.GetCreateRecordFormMethod, routeauth.GetCreateRecordFormPath, workItemHandler.CreateRecordForm, workItemsWrite),
		workItemMember(routeauth.ListArchivedRecordsMethod, routeauth.ListArchivedRecordsPath, workItemHandler.ArchivedRecords),
		workItemMemberOrInstallation(routeauth.GetRecordMethod, routeauth.GetRecordPath, workItemHandler.Record, workItemsRead),
	)
	mountCrossSpace(crossSpaceHandler.RecordRoutes())
	bindings = append(bindings,
		workItemMemberOrInstallation(routeauth.CreateFileUploadMethod, routeauth.CreateFileUploadPath, workItemHandler.CreateFileUpload, workItemsWrite),
		workItemMemberOrInstallation(routeauth.CreateFileUploadBatchMethod, routeauth.CreateFileUploadBatchPath, workItemHandler.BatchCreateFileUploads, workItemsWrite),
		workItemMemberOrInstallation(routeauth.GetFileUploadMethod, routeauth.GetFileUploadPath, workItemHandler.GetFileUpload, workItemsWrite),
		workItemMemberOrInstallation(routeauth.CancelFileUploadMethod, routeauth.CancelFileUploadPath, workItemHandler.CancelFileUpload, workItemsWrite),
		workItemMemberOrInstallation(routeauth.SignFileUploadPartsMethod, routeauth.SignFileUploadPartsPath, workItemHandler.SignFileUploadParts, workItemsWrite),
		workItemMemberOrInstallation(routeauth.CompleteFileUploadMethod, routeauth.CompleteFileUploadPath, workItemHandler.CompleteFileUpload, workItemsWrite),
		workItemMemberOrInstallation(routeauth.GetWorkItemAttachmentDownloadMethod, routeauth.GetWorkItemAttachmentDownloadPath, workItemHandler.DownloadWorkItemAttachment, workItemsRead),
		workItemMemberOrInstallation(routeauth.UpdateRecordMethod, routeauth.UpdateRecordPath, workItemHandler.UpdateWorkItem, workItemsReadWrite),
		workItemMember(routeauth.DeleteRecordMethod, routeauth.DeleteRecordPath, workItemHandler.DeleteRecord),
		workItemMember(routeauth.ListRecordRecycleBinMethod, routeauth.ListRecordRecycleBinPath, workItemHandler.RecordRecycleBin),
		workItemMember(routeauth.RestoreRecordFromRecycleBinMethod, routeauth.RestoreRecordFromRecycleBinPath, workItemHandler.RestoreRecordFromRecycleBin),
		workItemMemberOrInstallation(routeauth.GetRecordDetailFormMethod, routeauth.GetRecordDetailFormPath, workItemHandler.RecordDetailForm, workItemsRead),
		mountMetrics(metricsHandler.RecordDetailMetricChartsRoute()),
		mountMetrics(metricsHandler.QueryRecordDetailMetricChartRoute()),
		mountMetrics(metricsHandler.DrilldownRecordDetailMetricChartRoute()),
		workItemMemberOrInstallation(routeauth.GetRecordRollupsMethod, routeauth.GetRecordRollupsPath, workItemHandler.RecordRollups, workItemsRead),
		workItemMember(routeauth.GetRecordNodeFlowMethod, routeauth.GetRecordNodeFlowPath, workItemHandler.RecordNodeFlow),
		workItemMember(routeauth.ActOnRecordNodeMethod, routeauth.ActOnRecordNodePath, workItemHandler.ActOnRecordNode),
		workItemMember(routeauth.ActOnRecordNodeFromNotificationMethod, routeauth.ActOnRecordNodeFromNotificationPath, workItemHandler.ActOnRecordNodeFromNotification),
		workItemMember(routeauth.WithdrawRecordNodeIntentMethod, routeauth.WithdrawRecordNodeIntentPath, workItemHandler.WithdrawRecordNodeIntent),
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
		workItemMember(routeauth.SetRecordNodeAssigneesMethod, routeauth.SetRecordNodeAssigneesPath, workItemHandler.SetRecordNodeAssignees),
		workItemMember(routeauth.ArchiveRecordMethod, routeauth.ArchiveRecordPath, workItemHandler.ArchiveRecord),
		workItemMember(routeauth.RestoreRecordMethod, routeauth.RestoreRecordPath, workItemHandler.RestoreArchivedRecord),
		workItemMember(routeauth.ListRecordHistoryMethod, routeauth.ListRecordHistoryPath, workItemHandler.RecordHistory),
		workItemMember(routeauth.ListRecordCommentsMethod, routeauth.ListRecordCommentsPath, workItemHandler.RecordComments),
		workItemMember(routeauth.ListRecordFollowersMethod, routeauth.ListRecordFollowersPath, workItemHandler.RecordFollowers),
		workItemMember(routeauth.FollowWorkItemMethod, routeauth.FollowWorkItemPath, workItemHandler.FollowRecord),
		workItemMember(routeauth.UnfollowWorkItemMethod, routeauth.UnfollowWorkItemPath, workItemHandler.UnfollowRecord),
		workItemMember(routeauth.CreateRecordCommentMethod, routeauth.CreateRecordCommentPath, workItemHandler.CreateRecordComment),
		workItemMember(routeauth.GetRecordCommentMethod, routeauth.GetRecordCommentPath, workItemHandler.RecordComment),
		workItemMember(routeauth.UpdateRecordCommentMethod, routeauth.UpdateRecordCommentPath, workItemHandler.UpdateRecordComment),
		workItemMember(routeauth.DeleteRecordCommentMethod, routeauth.DeleteRecordCommentPath, workItemHandler.DeleteRecordComment),
	)
	for _, route := range planningHandler.WorkTimeEntryRoutes() {
		bindings = append(bindings, mountPlanning(route))
	}
	bindings = append(bindings,
		workItemMemberOrInstallation(routeauth.ListRecordLinksMethod, routeauth.ListRecordLinksPath, workItemHandler.ListRecordLinks, workItemsRead),
		workItemMemberOrInstallation(routeauth.ReadRecordRelatedViewMethod, routeauth.ReadRecordRelatedViewPath, workItemHandler.ReadRecordRelatedView, workItemsRead),
		workItemMemberOrInstallation(routeauth.QueryRecordRelatedViewMethod, routeauth.QueryRecordRelatedViewPath, workItemHandler.QueryRecordRelatedView, workItemsRead),
		viewsMember(routeauth.GetRecordRelatedViewSettingsMethod, routeauth.GetRecordRelatedViewSettingsPath, viewsWriteHandler.GetRecordRelatedViewSettings),
		viewsMember(routeauth.PutRecordRelatedViewSettingsMethod, routeauth.PutRecordRelatedViewSettingsPath, viewsWriteHandler.PutRecordRelatedViewSettings),
		workItemMemberOrInstallation(routeauth.AttachRecordRelatedViewItemsMethod, routeauth.AttachRecordRelatedViewItemsPath, workItemHandler.AttachRecordRelatedViewItems, workItemsReadWrite),
		workItemMemberOrInstallation(routeauth.PreviewRecordRelatedViewAttachMethod, routeauth.PreviewRecordRelatedViewAttachPath, workItemHandler.PreviewRecordRelatedViewAttach, workItemsReadWrite),
		workItemMemberOrInstallation(routeauth.LocalRelatedViewCreateOptionsMethod, routeauth.LocalRelatedViewCreateOptionsPath, workItemHandler.LocalRelatedViewCreateOptions, workItemsReadWrite),
		workItemMemberOrInstallation(routeauth.CreateRecordLinkFromViewMethod, routeauth.CreateRecordLinkFromViewPath, workItemHandler.CreateRecordLinkFromView, workItemsReadWrite),
		workItemMemberOrInstallation(routeauth.ListRecordLinkCandidatesMethod, routeauth.ListRecordLinkCandidatesPath, workItemHandler.ListRecordLinkCandidates, workItemsReadWrite),
		workItemMemberOrInstallation(routeauth.CreateLinkMethod, routeauth.CreateLinkPath, workItemHandler.CreateLink, workItemsWrite),
		workItemMemberOrInstallation(routeauth.DeleteLinkMethod, routeauth.DeleteLinkPath, workItemHandler.DeleteLink, workItemsWrite),
		workItemMemberOrInstallation(routeauth.ReplaceLinkMethod, routeauth.ReplaceLinkPath, workItemHandler.ReplaceLink, workItemsWrite),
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
	return bindings
}
