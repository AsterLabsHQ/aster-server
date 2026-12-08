package api

import (
	"context"
	"net/http"
	"net/url"
	"slices"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	automationapi "ones.local/backend/internal/api/automation"
	crossspaceapi "ones.local/backend/internal/api/crossspace"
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
	workitemqueryapi "ones.local/backend/internal/api/workitemquery"
	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/automationkit"
	"ones.local/backend/internal/domain/definition"
	domainimportexport "ones.local/backend/internal/domain/importexport"
	domainopenplatform "ones.local/backend/internal/domain/openplatform"
	domainreview "ones.local/backend/internal/domain/review"
	"ones.local/backend/internal/planningkit"
	querymetrics "ones.local/backend/internal/query/metrics"
	querysearch "ones.local/backend/internal/query/search"
	queryviews "ones.local/backend/internal/query/views"
	queryworkitem "ones.local/backend/internal/query/workitem"
	"ones.local/backend/internal/store"
	"ones.local/backend/internal/viewskit"
	"ones.local/backend/internal/workitemkit"
)

type authorizationHTTPBinding struct {
	entry   authz.HTTPEntry
	handler kratoshttp.HandlerFunc
}

type authorizationHTTPHandler func(kratoshttp.Context, store.Principal, string) error

// AuthorizationHTTPEntries returns the same declarations used by Register, in router order.
func AuthorizationHTTPEntries() []authz.HTTPEntry {
	bindings := authorizationHTTPBindings(service{})
	entries := make([]authz.HTTPEntry, 0, len(bindings))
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
			entry: authz.HTTPEntry{
				Method:      method,
				Path:        path,
				Credentials: credentials,
			},
			handler: handler,
		}
	}
	gated := func(method, path string, credentials authz.CredentialSet, handler authorizationHTTPHandler, scopes ...[]string) authorizationHTTPBinding {
		entry := authz.HTTPEntry{Method: method, Path: path, Credentials: credentials, ApplicationScopes: scopes}
		return authorizationHTTPBinding{entry: entry, handler: svc.authorize(entry, handler)}
	}
	ignoreSessionToken := func(handler func(kratoshttp.Context, store.Principal) error) authorizationHTTPHandler {
		return func(ctx kratoshttp.Context, actor store.Principal, _ string) error {
			return handler(ctx, actor)
		}
	}
	member := func(method, path string, handler func(kratoshttp.Context, store.Principal) error) authorizationHTTPBinding {
		return gated(method, path, authz.MemberCredentials, ignoreSessionToken(handler))
	}
	memberOrInstallation := func(method, path string, handler func(kratoshttp.Context, store.Principal) error, applicationScopes ...[]string) authorizationHTTPBinding {
		return gated(method, path, authz.MemberOrInstallationCredentials, ignoreSessionToken(handler), applicationScopes...)
	}
	definitionHandler := svc.definitionHandler()
	definitionMember := func(method, path string, handler func(kratoshttp.Context, definition.Actor) error) authorizationHTTPBinding {
		return svc.bindDefinition(method, path, authz.MemberCredentials, handler)
	}
	viewsWriteHandler := svc.viewsWriteHandler()
	viewsMember := func(method, path string, handler func(kratoshttp.Context, viewskit.Actor) error) authorizationHTTPBinding {
		return svc.bindViews(method, path, authz.MemberCredentials, handler)
	}
	viewsMemberOrInstallation := func(method, path string, handler func(kratoshttp.Context, viewskit.Actor) error, applicationScopes ...[]string) authorizationHTTPBinding {
		return svc.bindViews(method, path, authz.MemberOrInstallationCredentials, handler, applicationScopes...)
	}
	workItemHandler := svc.workItemHandler()
	workItemMember := func(method, path string, handler func(kratoshttp.Context, workitemkit.Actor) error) authorizationHTTPBinding {
		return svc.bindWorkItem(method, path, authz.MemberCredentials, handler)
	}
	workItemMemberOrInstallation := func(method, path string, handler func(kratoshttp.Context, workitemkit.Actor) error, applicationScopes ...[]string) authorizationHTTPBinding {
		return svc.bindWorkItem(method, path, authz.MemberOrInstallationCredentials, handler, applicationScopes...)
	}
	planningHandler := planningapi.NewHandler(
		svc.holidayCalendars,
		planningapi.WithWorkCalendars(svc.workCalendars),
		planningapi.WithPlanningTeams(svc.planningTeams),
		planningapi.WithWorkTime(svc.workTime),
		planningapi.WithDateRuleBindings(svc.dateRuleBindings),
		planningapi.WithPersonalPlan(svc.personalPlan),
		planningapi.WithService(svc.planning),
		planningapi.WithErrorCodeObserver(captureAccessLogErrorCode),
		planningapi.WithFailureLogger(logRequestFailure),
	)
	mountPlanning := func(route planningapi.Route) authorizationHTTPBinding {
		return authorizationHTTPBinding{
			entry: route.Entry,
			handler: svc.authorize(route.Entry, func(ctx kratoshttp.Context, actor store.Principal, _ string) error {
				subject, err := actor.AuthorizationSubject()
				if err != nil {
					return svc.storeError(ctx, actor.RequestID, err)
				}
				return route.Handler(ctx, subject, actor.RequestID)
			}),
		}
	}
	mountPlanningActor := func(route planningapi.ActorRoute) authorizationHTTPBinding {
		return authorizationHTTPBinding{
			entry: route.Entry,
			handler: svc.authorizeAuthenticated(route.Entry, func(ctx kratoshttp.Context, authenticated authenticatedHTTPRequest, subject authz.Subject) error {
				requestID := authenticated.actor.RequestID
				actor := planningkit.Actor{Subject: subject, RequestID: requestID}
				if authenticated.credential == authz.CredentialInstallationToken {
					var err error
					actor.Bearer, err = authz.NewInstallationBearer(subject, authenticated.installationTokenDigest)
					if err != nil {
						return svc.storeError(ctx, requestID, invalidPlanningApplicationToken())
					}
				}
				return route.Handler(ctx, actor)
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
			entry: route.Entry,
			handler: svc.authorizeAuthenticated(route.Entry, func(ctx kratoshttp.Context, authenticated authenticatedHTTPRequest, subject authz.Subject) error {
				var caller queryviews.Caller
				if authenticated.credential == authz.CredentialInstallationToken {
					caller = queryviews.InstallationCaller(subject, authenticated.installationTokenDigest)
				} else {
					caller = queryviews.MemberCaller(subject)
				}
				return route.Handler(ctx, caller, authenticated.actor.RequestID)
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
			entry: route.Entry,
			handler: svc.authorizeAuthenticated(route.Entry, func(ctx kratoshttp.Context, authenticated authenticatedHTTPRequest, subject authz.Subject) error {
				var caller querysearch.Caller
				if authenticated.credential == authz.CredentialInstallationToken {
					caller = querysearch.InstallationCaller(subject, authenticated.installationTokenDigest)
				} else {
					caller = querysearch.MemberCaller(subject)
				}
				return route.Handler(ctx, caller, authenticated.actor.RequestID)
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
			entry: route.Entry,
			handler: svc.authorizeAuthenticated(route.Entry, func(ctx kratoshttp.Context, authenticated authenticatedHTTPRequest, subject authz.Subject) error {
				var caller queryworkitem.Caller
				if authenticated.credential == authz.CredentialInstallationToken {
					caller = queryworkitem.InstallationCaller(subject, authenticated.installationTokenDigest)
				} else {
					caller = queryworkitem.MemberCaller(subject)
				}
				return route.Handler(ctx, caller, authenticated.actor.RequestID)
			}),
		}
	}
	mountSchedule := func(route scheduleapi.Route) authorizationHTTPBinding {
		return authorizationHTTPBinding{
			entry: route.Entry,
			handler: svc.authorizeAuthenticated(route.Entry, func(ctx kratoshttp.Context, authenticated authenticatedHTTPRequest, subject authz.Subject) error {
				var caller queryviews.Caller
				if authenticated.credential == authz.CredentialInstallationToken {
					caller = queryviews.InstallationCaller(subject, authenticated.installationTokenDigest)
				} else {
					caller = queryviews.MemberCaller(subject)
				}
				return route.Handler(ctx, caller, authenticated.actor.RequestID)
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
			entry: route.Entry,
			handler: svc.authorizeAuthenticated(route.Entry, func(ctx kratoshttp.Context, authenticated authenticatedHTTPRequest, subject authz.Subject) error {
				return route.Handler(ctx, subject, authenticated.actor.RequestID)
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
			entry: route.Entry,
			handler: svc.authorizeAuthenticated(route.Entry, func(ctx kratoshttp.Context, authenticated authenticatedHTTPRequest, subject authz.Subject) error {
				var caller querymetrics.Caller
				if authenticated.credential == authz.CredentialInstallationToken {
					caller = querymetrics.InstallationCaller(subject, authenticated.installationTokenDigest)
				} else {
					caller = querymetrics.MemberCaller(subject)
				}
				return route.Handler(ctx, caller, authenticated.actor.RequestID)
			}),
		}
	}

	projectsRead := []string{store.ApplicationScopeProjectsRead}
	workItemsRead := []string{store.ApplicationScopeWorkItemsRead}
	workItemsWrite := []string{store.ApplicationScopeWorkItemsWrite}
	workItemsReadWrite := []string{store.ApplicationScopeWorkItemsRead, store.ApplicationScopeWorkItemsWrite}
	platformHandler := openplatformapi.NewHandler(svc.openPlatform, svc.webhookKey, openplatformapi.Hooks{
		ReadJSON: func(ctx kratoshttp.Context, target any) bool {
			return readJSONInto(ctx, maxJSONBody, validateObject, target)
		},
		ValidIdentifier:  validIdentifier,
		LimitRequestBody: limitRequestBody,
		RequestID:        ensureRequestID,
		WriteOAuthError:  writeOAuthError,
		ObserveErrorCode: captureAccessLogErrorCode,
		ObserveInstallation: func(ctx context.Context, installationID string) {
			captureAccessLogActor(ctx, store.Principal{InstallationID: installationID})
		},
		LogFailure: logRequestFailure,
	})
	identityHandler := identityapi.NewHandler(svc.identity, svc.memberOIDC, svc.secureCookies, identityapi.Hooks{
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
			captureAccessLogActor(ctx, store.Principal{TenantID: tenantID, MemberID: memberID})
		},
		LogFailure: logRequestFailure,
	})
	meEntry := authz.HTTPEntry{
		Method: http.MethodGet, Path: "/open/v1/me",
		Credentials: authz.MemberOrInstallationCredentials, ApplicationScopes: [][]string{nil},
	}
	meHandler := svc.authorizeAuthenticated(meEntry, func(ctx kratoshttp.Context, authenticated authenticatedHTTPRequest, subject authz.Subject) error {
		if subject.Kind() == authz.Installation {
			return svc.applicationIdentity(ctx, authenticated.actor)
		}
		return identityHandler.Me(ctx, subject, authenticated.actor.RequestID)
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
		ReadPage: func(ctx kratoshttp.Context) (automationkit.RecordPageQuery, bool) {
			page, ok := readRecordPage(ctx)
			return automationkit.RecordPageQuery(page), ok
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
		ValidWorkItemID:          store.ValidWorkItemID,
		WriteError:               writeError,
		HandleError:              svc.storeError,
	})
	bindings := []authorizationHTTPBinding{
		raw(http.MethodGet, "/healthz", authz.CredentialAnonymous, svc.health),
		raw(http.MethodGet, "/open/v1/openapi.yaml", authz.CredentialAnonymous, serveOpenAPI),
		{entry: oauthEntry, handler: oauthHandler},
	}
	crossSpaceHandler := newCrossSpaceHTTPHandler(svc.crossSpace)
	mountCrossSpace := func(routes []crossspaceapi.Route) {
		for _, route := range routes {
			bindings = append(bindings, authorizationHTTPBinding{
				entry: route.Entry,
				handler: svc.authorizeAuthenticated(route.Entry, func(ctx kratoshttp.Context, authenticated authenticatedHTTPRequest, subject authz.Subject) error {
					credentialContext, err := crossSpaceAuthenticatedContext(ctx, authenticated.actor, subject)
					if err != nil {
						return svc.storeError(ctx, authenticated.actor.RequestID, err)
					}
					return route.Handler(credentialContext, subject, authenticated.actor.RequestID)
				}),
			})
		}
	}
	for _, route := range identityHandler.Routes() {
		handler := route.Raw
		if handler == nil {
			handler = svc.authorizeAuthenticated(route.Entry, func(ctx kratoshttp.Context, authenticated authenticatedHTTPRequest, subject authz.Subject) error {
				return route.Authorized(ctx, subject, authenticated.actor.RequestID, authenticated.sessionToken)
			})
		}
		bindings = append(bindings, authorizationHTTPBinding{entry: route.Entry, handler: handler})
	}
	for _, route := range planningHandler.WorkCalendarRoutes() {
		bindings = append(bindings, mountPlanning(route))
	}
	mountNotification := func(routes ...notificationapi.Route) {
		for _, route := range routes {
			bindings = append(bindings, authorizationHTTPBinding{
				entry: route.Entry,
				handler: svc.authorizeAuthenticated(route.Entry, func(ctx kratoshttp.Context, authenticated authenticatedHTTPRequest, subject authz.Subject) error {
					return route.Handler(ctx, subject, authenticated.actor.RequestID)
				}),
			})
		}
	}
	for _, route := range planningHandler.Routes() {
		bindings = append(bindings, mountPlanning(route))
	}
	for _, route := range planningHandler.PlanningTeamRoutes() {
		bindings = append(bindings, mountPlanning(route))
	}
	bindings = append(bindings,
		authorizationHTTPBinding{entry: meEntry, handler: meHandler},
		mountSearch(searchHandler.RecentSearchItemsRoute()),
		mountSearch(searchHandler.RecordRecentSearchItemRoute()),
	)
	mountNotification(notificationHandler.InboxOverviewRoutes()...)
	bindings = append(bindings, workItemMember(http.MethodGet, "/open/v1/me/followed-work-items", workItemHandler.FollowedRecords))
	mountNotification(notificationHandler.InboxDetailRoutes()...)
	for _, route := range platformHandler.Routes() {
		bindings = append(bindings, authorizationHTTPBinding{
			entry: route.Entry,
			handler: svc.authorize(route.Entry, func(ctx kratoshttp.Context, actor store.Principal, _ string) error {
				subject, err := actor.AuthorizationSubject()
				if err != nil {
					return svc.storeError(ctx, actor.RequestID, err)
				}
				platformActor := domainopenplatform.EventActor{Subject: subject}
				if subject.Kind() == authz.Installation {
					platformActor.Bearer, err = actor.InstallationBearer()
					if err != nil {
						return svc.storeError(ctx, actor.RequestID, err)
					}
				}
				return route.Handler(ctx, platformActor, actor.RequestID)
			}),
		})
	}
	bindings = append(bindings,
		workItemMember(http.MethodGet, "/open/v1/my-work", workItemHandler.MyWork),
		mountPlanning(planningHandler.MyWorkTimeRoute()),
		viewsMember(http.MethodGet, "/open/v1/panorama-views", viewsWriteHandler.PanoramaViews),
		viewsMember(http.MethodPost, "/open/v1/panorama-views", viewsWriteHandler.CreatePanoramaView),
		viewsMember(http.MethodGet, "/open/v1/panorama-views/{viewId}", viewsWriteHandler.PanoramaView),
		viewsMember(http.MethodPut, "/open/v1/panorama-views/{viewId}", viewsWriteHandler.UpdatePanoramaView),
		viewsMember(http.MethodGet, "/open/v1/panorama-views/{viewId}/access", viewsWriteHandler.PanoramaViewAccess),
		viewsMember(http.MethodPut, "/open/v1/panorama-views/{viewId}/access", viewsWriteHandler.UpdatePanoramaViewAccess),
		viewsMember(http.MethodDelete, "/open/v1/panorama-views/{viewId}", viewsWriteHandler.DeletePanoramaView),
		viewsMember(http.MethodPatch, "/open/v1/panorama-views/{viewId}/records", viewsWriteHandler.UpdatePanoramaViewMembership),
		mountPanorama(panoramaHandler.QueryPanoramaViewRoute()),
		mountMetrics(metricsHandler.QueryPanoramaMetricsRoute()),
		mountPanorama(panoramaHandler.QueryPanoramaWorkloadTimelineRoute()),
		viewsMember(http.MethodPut, "/open/v1/panorama-views/{viewId}/workload-pin", viewsWriteHandler.PinPanoramaWorkloadView),
		viewsMember(http.MethodDelete, "/open/v1/panorama-views/{viewId}/workload-pin", viewsWriteHandler.UnpinPanoramaWorkloadView),
		viewsMember(http.MethodPut, "/open/v1/panorama-views/{viewId}/workload-navigation", viewsWriteHandler.SetPanoramaWorkloadNavigation),
		mountMetrics(metricsHandler.DrilldownPanoramaMetricsRoute()),
		viewsMemberOrInstallation(http.MethodGet, "/open/v1/panorama-views/{viewId}/charts", viewsWriteHandler.PanoramaMetricCharts, workItemsRead),
		viewsMember(http.MethodPost, "/open/v1/panorama-views/{viewId}/charts", viewsWriteHandler.CreatePanoramaMetricChart),
		viewsMember(http.MethodGet, "/open/v1/panorama-views/{viewId}/charts/recycle-bin", viewsWriteHandler.PanoramaMetricChartRecycleBin),
		viewsMemberOrInstallation(http.MethodGet, "/open/v1/panorama-views/{viewId}/charts/{chartId}", viewsWriteHandler.PanoramaMetricChart, workItemsRead),
		viewsMember(http.MethodPut, "/open/v1/panorama-views/{viewId}/charts/{chartId}", viewsWriteHandler.UpdatePanoramaMetricChart),
		viewsMember(http.MethodDelete, "/open/v1/panorama-views/{viewId}/charts/{chartId}", viewsWriteHandler.DeletePanoramaMetricChart),
		viewsMember(http.MethodPost, "/open/v1/panorama-views/{viewId}/charts/{chartId}:restore", viewsWriteHandler.RestorePanoramaMetricChartFromRecycleBin),
		mountMetrics(metricsHandler.QueryPanoramaMetricChartRoute()),
		mountMetrics(metricsHandler.DrilldownPanoramaMetricChartRoute()),
		definitionMember(http.MethodGet, "/open/v1/spaces", definitionHandler.Spaces),
		definitionMember(http.MethodPost, "/open/v1/spaces", definitionHandler.CreateSpace),
		definitionMember(http.MethodGet, "/open/v1/spaces/recycle-bin", definitionHandler.SpaceRecycleBin),
		definitionMember(http.MethodGet, "/open/v1/spaces/{spaceId}/lifecycle", definitionHandler.SpaceLifecycle),
		definitionMember(http.MethodPost, "/open/v1/spaces/{spaceId}:recycle", definitionHandler.RecycleSpace),
		definitionMember(http.MethodPost, "/open/v1/spaces/recycle-bin/{spaceId}:restore", definitionHandler.RestoreSpaceFromRecycleBin),
		definitionMember(http.MethodGet, "/open/v1/spaces/{spaceId}/settings", definitionHandler.SpaceSettings),
		viewsMember(http.MethodGet, "/open/v1/spaces/{spaceId}/workload-view-pins", viewsWriteHandler.PanoramaWorkloadViewPins),
		mountPanorama(panoramaHandler.PanoramaWorkloadNavigationRoute()),
		viewsMember(http.MethodGet, "/open/v1/spaces/{spaceId}/panorama-view-recycle-bin", viewsWriteHandler.PanoramaViewRecycleBin),
		viewsMember(http.MethodPost, "/open/v1/spaces/{spaceId}/panorama-view-recycle-bin/{viewId}:restore", viewsWriteHandler.RestorePanoramaViewFromRecycleBin),
		mountPanorama(panoramaHandler.QuerySpaceWorkloadTimelineRoute()),
		definitionMember(http.MethodPut, "/open/v1/spaces/{spaceId}/settings", definitionHandler.UpdateSpaceSettings),
		definitionMember(http.MethodGet, "/open/v1/spaces/{spaceId}/access-policy", definitionHandler.SpaceAccessPolicy),
	)
	mountNotification(notificationHandler.SpaceChannelRoutes()...)
	bindings = append(bindings,
		definitionMember(http.MethodPut, "/open/v1/spaces/{spaceId}/access-policy", definitionHandler.ReplaceSpaceAccessPolicy),
		definitionMember(http.MethodGet, "/open/v1/spaces/{spaceId}/access-requests", definitionHandler.SpaceAccessRequests),
		definitionMember(http.MethodPost, "/open/v1/spaces/{spaceId}/access-requests", definitionHandler.SubmitSpaceAccessRequest),
		definitionMember(http.MethodGet, "/open/v1/spaces/{spaceId}/access-requests/{requestId}", definitionHandler.SpaceAccessRequestDetail),
		definitionMember(http.MethodPost, "/open/v1/spaces/{spaceId}/access-requests/{requestId}:decide", definitionHandler.DecideSpaceAccessRequest),
		definitionMember(http.MethodGet, "/open/v1/spaces/{spaceId}/members", definitionHandler.SpaceMembers),
		definitionMember(http.MethodGet, "/open/v1/spaces/{spaceId}/member-candidates", definitionHandler.SpaceMemberCandidates),
		definitionMember(http.MethodGet, "/open/v1/spaces/{spaceId}/permission-groups", definitionHandler.SpacePermissionGroups),
		definitionMember(http.MethodGet, "/open/v1/spaces/{spaceId}/permission-groups/{groupId}/usage", definitionHandler.SpacePermissionGroupUsage),
		definitionMember(http.MethodGet, "/open/v1/spaces/{spaceId}/permission-groups/{groupId}/historical-usage", definitionHandler.SpacePermissionGroupHistoricalUsage),
		definitionMember(http.MethodGet, "/open/v1/spaces/{spaceId}/user-group-departments", definitionHandler.SearchSpacePermissionGroupDepartments),
		definitionMember(http.MethodGet, "/open/v1/spaces/{spaceId}/system-user-group-departments", definitionHandler.SpaceDepartmentGrants),
		definitionMember(http.MethodPut, "/open/v1/spaces/{spaceId}/system-user-group-departments", definitionHandler.ReplaceSpaceDepartmentGrants),
		definitionMember(http.MethodGet, "/open/v1/spaces/{spaceId}/user-groups", definitionHandler.SpaceUserGroups),
		definitionMember(http.MethodPost, "/open/v1/spaces/{spaceId}/user-groups", definitionHandler.CreateSpaceUserGroup),
		definitionMember(http.MethodGet, "/open/v1/spaces/{spaceId}/user-groups/{groupId}", definitionHandler.SpaceUserGroup),
		definitionMember(http.MethodPut, "/open/v1/spaces/{spaceId}/user-groups/{groupId}", definitionHandler.UpdateSpaceUserGroup),
		definitionMember(http.MethodGet, "/open/v1/spaces/{spaceId}/business-lines", definitionHandler.SpaceBusinessLines),
		definitionMember(http.MethodPut, "/open/v1/spaces/{spaceId}/business-lines", definitionHandler.ReplaceSpaceBusinessLines),
		definitionMember(http.MethodGet, "/open/v1/spaces/{spaceId}/business-lines/{businessLineId}/node-grants", definitionHandler.SpaceBusinessLineNodeGrants),
		definitionMember(http.MethodPut, "/open/v1/spaces/{spaceId}/business-lines/{businessLineId}/node-grants", definitionHandler.ReplaceSpaceBusinessLineNodeGrants),
		definitionMember(http.MethodPut, "/open/v1/spaces/{spaceId}/members/{memberId}", definitionHandler.SetSpaceMember),
		definitionMember(http.MethodDelete, "/open/v1/spaces/{spaceId}/members/{memberId}", definitionHandler.RemoveSpaceMember),
		definitionMember(http.MethodGet, "/open/v1/spaces/{spaceId}/audit", definitionHandler.SpaceAudit),
		definitionMember(http.MethodGet, "/open/v1/spaces/{spaceId}/audit/{eventId}", definitionHandler.SpaceAuditEvent),
	)
	mountCrossSpace(crossSpaceHandler.SpaceRoutes())
	bindings = append(bindings,
		svc.bindDefinition(http.MethodGet, "/open/v1/projects", authz.MemberOrInstallationCredentials, definitionHandler.Projects, projectsRead),
		definitionMember(http.MethodPost, "/open/v1/projects", definitionHandler.CreateProject),
		definitionMember(http.MethodGet, "/open/v1/projects/recycle-bin", definitionHandler.ProjectRecycleBin),
		definitionMember(http.MethodGet, "/open/v1/projects/{projectId}/lifecycle", definitionHandler.ProjectLifecycle),
		definitionMember(http.MethodDelete, "/open/v1/projects/{projectId}", definitionHandler.DeleteProject),
		definitionMember(http.MethodPost, "/open/v1/projects/recycle-bin/{projectId}:restore", definitionHandler.RestoreProjectFromRecycleBin),
		definitionMember(http.MethodPost, "/open/v1/projects:preview", definitionHandler.PreviewProjectCreation),
		definitionMember(http.MethodGet, "/open/v1/projects/{projectId}/configuration", definitionHandler.ProjectConfig),
		svc.bindDefinition(http.MethodGet, "/open/v1/projects/{projectId}/business-lines", authz.MemberOrInstallationCredentials, definitionHandler.ProjectBusinessLines, workItemsRead),
		definitionMember(http.MethodPut, "/open/v1/projects/{projectId}/configuration", definitionHandler.PublishConfig),
		definitionMember(http.MethodGet, "/open/v1/projects/{projectId}/configuration-audit", definitionHandler.ProjectConfigurationAudit),
		definitionMember(http.MethodGet, "/open/v1/projects/{projectId}/configuration-audit/{eventId}", definitionHandler.ProjectConfigurationAuditEvent),
		definitionMember(http.MethodGet, "/open/v1/projects/{projectId}/definition-draft", definitionHandler.ProjectDefinitionDraft),
		definitionMember(http.MethodPut, "/open/v1/projects/{projectId}/definition-draft", definitionHandler.SaveProjectDefinitionDraft),
		definitionMember(http.MethodPost, "/open/v1/projects/{projectId}/definition-draft:preview", definitionHandler.PreviewProjectDefinitionDraft),
		definitionMember(http.MethodPost, "/open/v1/projects/{projectId}/definition-draft:simulate", definitionHandler.SimulateProjectDefinitionDraft),
		definitionMember(http.MethodPost, "/open/v1/projects/{projectId}/definition-draft:publish", definitionHandler.PublishProjectDefinitionDraft),
		definitionMember(http.MethodGet, "/open/v1/projects/{projectId}/definition-releases", definitionHandler.ProjectDefinitionReleases),
		definitionMember(http.MethodGet, "/open/v1/projects/{projectId}/definition-releases/{definitionRevision}", definitionHandler.ProjectDefinitionRelease),
		definitionMember(http.MethodGet, "/open/v1/projects/{projectId}/definition-releases/{definitionRevision}/workflow-upgrade", definitionHandler.ProjectWorkflowUpgrade),
		definitionMember(http.MethodPost, "/open/v1/projects/{projectId}/definition-releases:compare", definitionHandler.CompareProjectDefinitionReleases),
		definitionMember(http.MethodPost, "/open/v1/projects/{projectId}/definition-releases/{definitionRevision}:restore-draft", definitionHandler.RestoreProjectDefinitionDraft),
		definitionMember(http.MethodGet, "/open/v1/projects/{projectId}/work-item-type-reuses", definitionHandler.WorkItemTypeReuses),
		definitionMember(http.MethodPost, "/open/v1/projects/{projectId}/work-item-type-reuses", definitionHandler.CreateWorkItemTypeReuse),
		definitionMember(http.MethodPost, "/open/v1/projects/{projectId}/work-item-type-reuses/{reuseId}:approve", definitionHandler.ApproveWorkItemTypeReuse),
		definitionMember(http.MethodPost, "/open/v1/projects/{projectId}/work-item-type-reuses/{reuseId}:detach", definitionHandler.DetachWorkItemTypeReuse),
		definitionMember(http.MethodGet, "/open/v1/spaces/{spaceId}/incoming-work-item-type-reuses", definitionHandler.IncomingWorkItemTypeReuses),
		workItemMember(http.MethodGet, "/open/v1/projects/{projectId}/role-default-bindings", workItemHandler.ProjectRoleDefaultBindings),
		workItemMember(http.MethodPut, "/open/v1/projects/{projectId}/role-default-bindings", workItemHandler.ReplaceProjectRoleDefaultBindings),
	)
	mountCrossSpace(crossSpaceHandler.FieldBindingRoutes())
	for _, route := range planningHandler.DateRuleBindingsRoutes() {
		bindings = append(bindings, mountPlanningActor(route))
	}
	mountCrossSpace(crossSpaceHandler.FieldCandidateRoutes())
	bindings = append(bindings,
		definitionMember(http.MethodGet, "/open/v1/projects/{projectId}/template-capture-preview", definitionHandler.PreviewProjectTemplateCapture),
		definitionMember(http.MethodGet, "/open/v1/templates", definitionHandler.Templates),
		definitionMember(http.MethodPost, "/open/v1/templates", definitionHandler.CreateTemplate),
		definitionMember(http.MethodGet, "/open/v1/templates/recycle-bin", definitionHandler.TemplateRecycleBin),
		definitionMember(http.MethodDelete, "/open/v1/templates/{templateId}", definitionHandler.DeleteTemplate),
		definitionMember(http.MethodPost, "/open/v1/templates/recycle-bin/{templateId}:restore", definitionHandler.RestoreTemplateFromRecycleBin),
		definitionMember(http.MethodGet, "/open/v1/templates/drafts", definitionHandler.TemplateDrafts),
		definitionMember(http.MethodGet, "/open/v1/templates/{templateId}/draft", definitionHandler.TemplateDraft),
		definitionMember(http.MethodPut, "/open/v1/templates/{templateId}/draft", definitionHandler.SaveTemplateDraft),
		definitionMember(http.MethodPost, "/open/v1/templates/{templateId}/draft:preview-template-import", definitionHandler.PreviewProjectTemplateImport),
		definitionMember(http.MethodPost, "/open/v1/templates/{templateId}/draft:import-template", definitionHandler.ImportProjectTemplate),
		definitionMember(http.MethodPost, "/open/v1/templates/{templateId}/draft:validate", definitionHandler.ValidateTemplateDraftPublication),
		definitionMember(http.MethodPost, "/open/v1/templates/{templateId}/draft:simulate", definitionHandler.SimulateTemplateDraft),
		definitionMember(http.MethodPost, "/open/v1/templates/{templateId}/draft:publish", definitionHandler.PublishTemplateDraft),
		definitionMember(http.MethodGet, "/open/v1/templates/{templateId}/releases", definitionHandler.TemplateReleases),
		definitionMember(http.MethodGet, "/open/v1/templates/{templateId}/releases/{revision}", definitionHandler.TemplateRelease),
		definitionMember(http.MethodGet, "/open/v1/templates/{templateId}/upgrade-projects", definitionHandler.TemplateUpgradeProjects),
		definitionMember(http.MethodPost, "/open/v1/templates/{templateId}/upgrade-projects:preview", definitionHandler.PreviewTemplateUpgrade),
		definitionMember(http.MethodPost, "/open/v1/templates/{templateId}/upgrade-projects:apply", definitionHandler.ApplyTemplateUpgrade),
		workItemMember(http.MethodGet, "/open/v1/projects/{projectId}/workspace", workItemHandler.Workspace),
		definitionMember(http.MethodGet, "/open/v1/projects/{projectId}/members", definitionHandler.ProjectMembers),
		definitionMember(http.MethodPost, "/open/v1/projects/{projectId}/permissions:preview", definitionHandler.PreviewProjectPermissions),
		definitionMember(http.MethodGet, "/open/v1/projects/{projectId}/permission-groups", definitionHandler.ProjectPermissionGroups),
		definitionMember(http.MethodGet, "/open/v1/projects/{projectId}/member-candidates", definitionHandler.MemberCandidates),
		definitionMember(http.MethodPut, "/open/v1/projects/{projectId}/members/{memberId}", definitionHandler.SetProjectMember),
		definitionMember(http.MethodDelete, "/open/v1/projects/{projectId}/members/{memberId}", definitionHandler.RemoveProjectMember),
		mountViews(viewsHandler.ListViewsRoute()),
		viewsMember(http.MethodGet, "/open/v1/projects/{projectId}/view-recycle-bin", viewsWriteHandler.ViewRecycleBin),
		viewsMember(http.MethodPost, "/open/v1/projects/{projectId}/view-recycle-bin/{viewId}:restore", viewsWriteHandler.RestoreViewFromRecycleBin),
		viewsMember(http.MethodPost, "/open/v1/projects/{projectId}/views", viewsWriteHandler.CreateView),
		mountViews(viewsHandler.GetViewRoute()),
		viewsMember(http.MethodPut, "/open/v1/projects/{projectId}/views/{viewId}", viewsWriteHandler.UpdateView),
		viewsMember(http.MethodGet, "/open/v1/projects/{projectId}/views/{viewId}/access", viewsWriteHandler.ProjectViewAccess),
		viewsMember(http.MethodPut, "/open/v1/projects/{projectId}/views/{viewId}/access", viewsWriteHandler.UpdateProjectViewAccess),
		viewsMember(http.MethodPatch, "/open/v1/projects/{projectId}/views/{viewId}/fixed-membership", viewsWriteHandler.UpdateFixedViewMembership),
		viewsMember(http.MethodDelete, "/open/v1/projects/{projectId}/views/{viewId}", viewsWriteHandler.DeleteView),
		viewsMemberOrInstallation(http.MethodGet, "/open/v1/projects/{projectId}/views/{viewId}/charts", viewsWriteHandler.ProjectViewMetricCharts, workItemsRead),
		viewsMember(http.MethodPost, "/open/v1/projects/{projectId}/views/{viewId}/charts", viewsWriteHandler.CreateProjectViewMetricChart),
		viewsMember(http.MethodGet, "/open/v1/projects/{projectId}/views/{viewId}/charts/recycle-bin", viewsWriteHandler.ProjectViewMetricChartRecycleBin),
		viewsMemberOrInstallation(http.MethodGet, "/open/v1/projects/{projectId}/views/{viewId}/charts/{chartId}", viewsWriteHandler.ProjectViewMetricChart, workItemsRead),
		viewsMember(http.MethodPut, "/open/v1/projects/{projectId}/views/{viewId}/charts/{chartId}", viewsWriteHandler.UpdateProjectViewMetricChart),
		viewsMember(http.MethodDelete, "/open/v1/projects/{projectId}/views/{viewId}/charts/{chartId}", viewsWriteHandler.DeleteProjectViewMetricChart),
		viewsMember(http.MethodPost, "/open/v1/projects/{projectId}/views/{viewId}/charts/{chartId}:restore", viewsWriteHandler.RestoreProjectViewMetricChartFromRecycleBin),
		mountMetrics(metricsHandler.QueryProjectViewMetricChartRoute()),
		mountMetrics(metricsHandler.DrilldownProjectViewMetricChartRoute()),
		viewsMemberOrInstallation(http.MethodGet, "/open/v1/projects/{projectId}/metric-boards", viewsWriteHandler.MetricBoards, workItemsRead),
		viewsMember(http.MethodPost, "/open/v1/projects/{projectId}/metric-boards", viewsWriteHandler.CreateMetricBoard),
		viewsMember(http.MethodGet, "/open/v1/projects/{projectId}/metric-boards/recycle-bin", viewsWriteHandler.MetricBoardRecycleBin),
		viewsMember(http.MethodGet, "/open/v1/spaces/{spaceId}/metric-boards", viewsWriteHandler.MetricBoards),
		viewsMember(http.MethodPost, "/open/v1/spaces/{spaceId}/metric-boards", viewsWriteHandler.CreateMetricBoard),
		viewsMember(http.MethodGet, "/open/v1/spaces/{spaceId}/metric-boards/recycle-bin", viewsWriteHandler.MetricBoardRecycleBin),
		viewsMemberOrInstallation(http.MethodGet, "/open/v1/metric-boards/{boardId}", viewsWriteHandler.MetricBoard, workItemsRead),
		viewsMember(http.MethodPut, "/open/v1/metric-boards/{boardId}", viewsWriteHandler.UpdateMetricBoard),
		viewsMember(http.MethodDelete, "/open/v1/metric-boards/{boardId}", viewsWriteHandler.DeleteMetricBoard),
		viewsMember(http.MethodPost, "/open/v1/metric-boards/{boardId}:restore", viewsWriteHandler.RestoreMetricBoardFromRecycleBin),
		viewsMember(http.MethodGet, "/open/v1/metric-boards/{boardId}/access", viewsWriteHandler.MetricBoardAccess),
		viewsMember(http.MethodPut, "/open/v1/metric-boards/{boardId}/access", viewsWriteHandler.UpdateMetricBoardAccess),
		viewsMemberOrInstallation(http.MethodGet, "/open/v1/metric-boards/{boardId}/charts", viewsWriteHandler.MetricBoardCharts, workItemsRead),
		viewsMember(http.MethodPost, "/open/v1/metric-boards/{boardId}/charts", viewsWriteHandler.CreateMetricBoardChart),
		viewsMember(http.MethodGet, "/open/v1/metric-boards/{boardId}/charts/recycle-bin", viewsWriteHandler.MetricBoardChartRecycleBin),
		viewsMemberOrInstallation(http.MethodGet, "/open/v1/metric-boards/{boardId}/charts/{chartId}", viewsWriteHandler.MetricBoardChart, workItemsRead),
		viewsMember(http.MethodPut, "/open/v1/metric-boards/{boardId}/charts/{chartId}", viewsWriteHandler.UpdateMetricBoardChart),
		viewsMember(http.MethodDelete, "/open/v1/metric-boards/{boardId}/charts/{chartId}", viewsWriteHandler.DeleteMetricBoardChart),
		viewsMember(http.MethodPost, "/open/v1/metric-boards/{boardId}/charts/{chartId}:restore", viewsWriteHandler.RestoreMetricBoardChartFromRecycleBin),
		mountMetrics(metricsHandler.QueryMetricBoardChartRoute()),
		mountMetrics(metricsHandler.DrilldownMetricBoardChartRoute()),
		viewsMember(http.MethodPost, "/open/v1/metric-chart-snapshots:refresh", viewsWriteHandler.RefreshMetricChartSnapshot),
		mountMetrics(metricsHandler.MetricChartSnapshotHistoryRoute()),
		mountMetrics(metricsHandler.MetricChartSnapshotRoute()),
		mountMetrics(metricsHandler.ExportMetricChartCSVRoute()),
		memberOrInstallation(http.MethodGet, "/open/v1/projects/{projectId}/task-templates", svc.taskTemplates, workItemsRead),
		memberOrInstallation(http.MethodPost, "/open/v1/projects/{projectId}/records/{recordId}/task-templates/{templateId}:apply", svc.applyTaskTemplate, workItemsWrite),
		memberOrInstallation(http.MethodPost, "/open/v1/projects/{projectId}/records/{recordId}/task-templates/{templateId}:preview-schedule", svc.previewTaskTemplateSchedule, workItemsWrite),
		memberOrInstallation(http.MethodGet, "/open/v1/projects/{projectId}/records/{recordId}/plan", svc.recordPlan, workItemsRead),
		member(http.MethodPut, "/open/v1/projects/{projectId}/records/{recordId}/plan", svc.updateRecordPlan),
	)
	for _, route := range planningHandler.PersonalPlanRoutes() {
		bindings = append(bindings, mountPlanningActor(route))
	}
	bindings = append(bindings,
		memberOrInstallation(http.MethodGet, "/open/v1/projects/{projectId}/records/{recordId}/nodes/{nodeId}/tasks", svc.listRecordNodeTasks, workItemsRead),
		memberOrInstallation(http.MethodGet, "/open/v1/projects/{projectId}/records/{recordId}/tasks/{taskId}/node", svc.getRecordTaskNodeBinding, workItemsRead),
		memberOrInstallation(http.MethodPut, "/open/v1/projects/{projectId}/records/{recordId}/tasks/{taskId}/node", svc.setRecordTaskNode, workItemsReadWrite),
		member(http.MethodPut, "/open/v1/projects/{projectId}/records/{recordId}/plan/date-rules", svc.updateRecordPlanDateRules),
		memberOrInstallation(http.MethodPatch, "/open/v1/projects/{projectId}/records/{recordId}/plan/task-dependencies/{taskId}", svc.updateRecordPlanTaskDependencies, workItemsReadWrite),
		memberOrInstallation(http.MethodPatch, "/open/v1/projects/{projectId}/records/{recordId}/plan/activity-dependencies", svc.updateRecordPlanActivityDependencies, workItemsReadWrite),
		memberOrInstallation(http.MethodGet, "/open/v1/projects/{projectId}/records/{recordId}/plan/activity-revision", svc.recordPlanActivityRevision, workItemsRead),
		memberOrInstallation(http.MethodGet, "/open/v1/projects/{projectId}/records/{recordId}/plan/cross-project-dependencies", svc.listCrossProjectPlanDependencies, workItemsRead),
		memberOrInstallation(http.MethodPatch, "/open/v1/projects/{projectId}/records/{recordId}/plan/cross-project-dependencies", svc.updateCrossProjectPlanDependency, workItemsReadWrite),
		memberOrInstallation(http.MethodGet, "/open/v1/projects/{projectId}/records/{recordId}/plan/cross-project-date-rules", svc.listCrossProjectPlanDateRules, workItemsRead),
		memberOrInstallation(http.MethodPatch, "/open/v1/projects/{projectId}/records/{recordId}/plan/cross-project-date-rules", svc.updateCrossProjectPlanDateRule, workItemsReadWrite),
		memberOrInstallation(http.MethodPost, "/open/v1/projects/{projectId}/records/{recordId}/plan/cross-project-date-rules:apply-presets", svc.applyRecordPlanCrossProjectDateRulePresets, workItemsReadWrite),
		member(http.MethodPost, "/open/v1/projects/{projectId}/records/{recordId}/plan/cross-project-date-rules/pending:apply", svc.applyRecordPlanPendingDateRules),
		member(http.MethodPost, "/open/v1/cross-project-plan-schedules:preview", svc.previewCrossProjectPlanSchedule),
		member(http.MethodPost, "/open/v1/cross-project-plan-schedules:apply", svc.applyCrossProjectPlanSchedule),
		member(http.MethodPost, "/open/v1/cross-project-plan-schedules:undo", svc.undoCrossProjectPlanSchedule),
		member(http.MethodGet, "/open/v1/projects/{projectId}/records/{recordId}/plan/schedule-scope", svc.discoverRecordPlanScheduleScope),
		member(http.MethodPost, "/open/v1/projects/{projectId}/records/{recordId}/plan/schedule:preview", svc.previewRecordPlanSchedule),
		member(http.MethodPost, "/open/v1/projects/{projectId}/records/{recordId}/plan/schedule:apply", svc.applyRecordPlanSchedule),
		member(http.MethodPost, "/open/v1/projects/{projectId}/records/{recordId}/plan/schedule:undo", svc.undoRecordPlanSchedule),
		memberOrInstallation(http.MethodGet, "/open/v1/projects/{projectId}/records/{recordId}/plan/draft", svc.recordPlanDraft, workItemsRead),
		memberOrInstallation(http.MethodPatch, "/open/v1/projects/{projectId}/records/{recordId}/plan/draft", svc.saveRecordPlanDraft, workItemsReadWrite),
		memberOrInstallation(http.MethodPost, "/open/v1/projects/{projectId}/records/{recordId}/plan/draft:reset", svc.resetRecordPlanDraft, workItemsReadWrite),
		memberOrInstallation(http.MethodPost, "/open/v1/projects/{projectId}/records/{recordId}/plan/draft:preview", svc.previewRecordPlanDraft, workItemsReadWrite),
		memberOrInstallation(http.MethodPost, "/open/v1/projects/{projectId}/records/{recordId}/plan/draft:publish", svc.publishRecordPlanDraft, workItemsReadWrite),
		memberOrInstallation(http.MethodGet, "/open/v1/projects/{projectId}/records/{recordId}/plan/baselines", svc.listRecordPlanBaselines, workItemsRead),
		member(http.MethodPost, "/open/v1/projects/{projectId}/records/{recordId}/plan/baselines", svc.createRecordPlanBaseline),
		memberOrInstallation(http.MethodGet, "/open/v1/projects/{projectId}/records/{recordId}/plan/baselines/{baselineId}", svc.recordPlanBaseline, workItemsRead),
		member(http.MethodPatch, "/open/v1/projects/{projectId}/records/{recordId}/plan/baselines/{baselineId}", svc.updateRecordPlanBaseline),
		member(http.MethodDelete, "/open/v1/projects/{projectId}/records/{recordId}/plan/baselines/{baselineId}", svc.deleteRecordPlanBaseline),
		memberOrInstallation(http.MethodPost, "/open/v1/projects/{projectId}/records/{recordId}/plan/baselines:compare", svc.compareRecordPlanBaselines, workItemsRead),
		member(http.MethodPost, "/open/v1/projects/{projectId}/plan-baselines:batch-create", svc.batchCreateRecordPlanBaselines),
		workItemMemberOrInstallation(http.MethodPost, "/open/v1/projects/{projectId}/records", workItemHandler.CreateWorkItem, workItemsReadWrite),
		mountWorkItemQuery(workItemQueryHandler.ListRecordsRoute()),
		mountWorkItemQuery(workItemQueryHandler.QueryRecordsRoute()),
		mountViews(viewsHandler.QueryProjectViewTreeRoute()),
		mountSchedule(scheduleHandler.QueryProjectViewScheduleRoute()),
		mountWorkItemQuery(workItemQueryHandler.QueryRecordsAcrossProjectsRoute()),
		mountSearch(searchHandler.GlobalSearchRoute()),
		mountSearch(searchHandler.SuggestSearchRoute()),
		workItemMemberOrInstallation(http.MethodPost, "/open/v1/projects/{projectId}/records/batch-update:preview", workItemHandler.PreviewRecordBatchUpdate, workItemsReadWrite),
		workItemMemberOrInstallation(http.MethodPost, "/open/v1/projects/{projectId}/records/batch-update:apply", workItemHandler.ApplyRecordBatchUpdate, workItemsReadWrite),
		workItemMember(http.MethodPost, "/open/v1/projects/{projectId}/records/batch-transition:preview", workItemHandler.PreviewRecordBatchTransition),
		workItemMember(http.MethodPost, "/open/v1/projects/{projectId}/records/batch-transition:apply", workItemHandler.ApplyRecordBatchTransition),
		workItemMember(http.MethodPost, "/open/v1/projects/{projectId}/records/batch-node-action:preview", workItemHandler.PreviewRecordBatchNodeAction),
		workItemMember(http.MethodPost, "/open/v1/projects/{projectId}/records/batch-node-action:apply", workItemHandler.ApplyRecordBatchNodeAction),
		workItemMember(http.MethodPost, "/open/v1/projects/{projectId}/records/batch-lifecycle:preview", workItemHandler.PreviewRecordBatchLifecycle),
		workItemMember(http.MethodPost, "/open/v1/projects/{projectId}/records/batch-lifecycle:apply", workItemHandler.ApplyRecordBatchLifecycle),
		mountWorkItemQuery(workItemQueryHandler.ExportRecordsRoute()),
	)
	for _, route := range importHandler.Routes(workItemsWrite) {
		bindings = append(bindings, authorizationHTTPBinding{
			entry: route.Entry,
			handler: svc.authorizeAuthenticated(route.Entry, func(ctx kratoshttp.Context, request authenticatedHTTPRequest, subject authz.Subject) error {
				actor := domainimportexport.Actor{Subject: subject, RequestID: request.actor.RequestID}
				if subject.Kind() == authz.Installation {
					bearer, err := request.actor.InstallationBearer()
					if err != nil {
						return svc.storeError(ctx, actor.RequestID, err)
					}
					actor.Bearer = bearer
				}
				return route.Handler(ctx, actor)
			}),
		})
	}
	bindings = append(bindings,
		workItemMember(http.MethodPost, "/open/v1/projects/{projectId}/records/workflow-migrations:preview", workItemHandler.PreviewRecordWorkflowMigration),
		workItemMember(http.MethodPost, "/open/v1/projects/{projectId}/records/workflow-migrations:apply", workItemHandler.ApplyRecordWorkflowMigration),
		workItemMemberOrInstallation(http.MethodGet, "/open/v1/projects/{projectId}/record-schema", workItemHandler.ProjectRecordSchema, workItemsRead),
		mountPanorama(panoramaHandler.PanoramaWorkloadSourceOptionsRoute()),
		workItemMemberOrInstallation(http.MethodGet, "/open/v1/projects/{projectId}/record-types/{typeId}/create-form", workItemHandler.CreateRecordForm, workItemsWrite),
		workItemMember(http.MethodGet, "/open/v1/projects/{projectId}/records/archived", workItemHandler.ArchivedRecords),
		workItemMemberOrInstallation(http.MethodGet, "/open/v1/projects/{projectId}/records/{recordId}", workItemHandler.Record, workItemsRead),
	)
	mountCrossSpace(crossSpaceHandler.RecordRoutes())
	bindings = append(bindings,
		workItemMemberOrInstallation(http.MethodPost, "/open/v1/projects/{projectId}/attachments", workItemHandler.UploadWorkItemAttachment, workItemsWrite),
		workItemMemberOrInstallation(http.MethodGet, "/open/v1/projects/{projectId}/records/{recordId}/attachments/{attachmentId}", workItemHandler.DownloadWorkItemAttachment, workItemsRead),
		workItemMemberOrInstallation(http.MethodPatch, "/open/v1/projects/{projectId}/records/{recordId}", workItemHandler.UpdateWorkItem, workItemsReadWrite),
		workItemMember(http.MethodDelete, "/open/v1/projects/{projectId}/records/{recordId}", workItemHandler.DeleteRecord),
		workItemMember(http.MethodGet, "/open/v1/projects/{projectId}/record-recycle-bin", workItemHandler.RecordRecycleBin),
		workItemMember(http.MethodPost, "/open/v1/projects/{projectId}/record-recycle-bin/{recordId}:restore", workItemHandler.RestoreRecordFromRecycleBin),
		workItemMemberOrInstallation(http.MethodGet, "/open/v1/projects/{projectId}/records/{recordId}/detail-form", workItemHandler.RecordDetailForm, workItemsRead),
		mountMetrics(metricsHandler.RecordDetailMetricChartsRoute()),
		mountMetrics(metricsHandler.QueryRecordDetailMetricChartRoute()),
		mountMetrics(metricsHandler.DrilldownRecordDetailMetricChartRoute()),
		workItemMemberOrInstallation(http.MethodGet, "/open/v1/projects/{projectId}/records/{recordId}/rollups", workItemHandler.RecordRollups, workItemsRead),
		workItemMember(http.MethodGet, "/open/v1/projects/{projectId}/records/{recordId}/node-flow", workItemHandler.RecordNodeFlow),
		workItemMember(http.MethodPost, "/open/v1/projects/{projectId}/records/{recordId}/node-flow/nodes/{nodeId}:act", workItemHandler.ActOnRecordNode),
		workItemMember(http.MethodPost, "/open/v1/projects/{projectId}/records/{recordId}/node-flow/nodes/{nodeId}:actFromNotification", workItemHandler.ActOnRecordNodeFromNotification),
		workItemMember(http.MethodPost, "/open/v1/projects/{projectId}/record-node-intents/{intentId}:withdraw", workItemHandler.WithdrawRecordNodeIntent),
	)
	for _, route := range reviewHandler.Routes(workItemsRead) {
		bindings = append(bindings, authorizationHTTPBinding{
			entry: route.Entry,
			handler: svc.authorizeAuthenticated(route.Entry, func(ctx kratoshttp.Context, request authenticatedHTTPRequest, subject authz.Subject) error {
				actor := domainreview.Actor{Subject: subject, RequestID: request.actor.RequestID}
				if subject.Kind() == authz.Installation {
					bearer, err := request.actor.InstallationBearer()
					if err != nil {
						return svc.storeError(ctx, actor.RequestID, err)
					}
					actor.Bearer = bearer
				}
				return route.Handler(ctx, actor)
			}),
		})
	}
	bindings = append(bindings,
		workItemMember(http.MethodPut, "/open/v1/projects/{projectId}/records/{recordId}/node-flow/nodes/{nodeId}/assignees", workItemHandler.SetRecordNodeAssignees),
		workItemMember(http.MethodPost, "/open/v1/projects/{projectId}/records/{recordId}:archive", workItemHandler.ArchiveRecord),
		workItemMember(http.MethodPost, "/open/v1/projects/{projectId}/records/{recordId}:restore", workItemHandler.RestoreArchivedRecord),
		workItemMember(http.MethodGet, "/open/v1/projects/{projectId}/records/{recordId}/history", workItemHandler.RecordHistory),
		workItemMember(http.MethodGet, "/open/v1/projects/{projectId}/records/{recordId}/comments", workItemHandler.RecordComments),
		workItemMember(http.MethodGet, "/open/v1/projects/{projectId}/records/{recordId}/followers", workItemHandler.RecordFollowers),
		workItemMember(http.MethodPut, "/open/v1/projects/{projectId}/records/{recordId}/followers/{memberId}", workItemHandler.FollowRecord),
		workItemMember(http.MethodDelete, "/open/v1/projects/{projectId}/records/{recordId}/followers/{memberId}", workItemHandler.UnfollowRecord),
		workItemMember(http.MethodPost, "/open/v1/projects/{projectId}/records/{recordId}/comments", workItemHandler.CreateRecordComment),
		workItemMember(http.MethodGet, "/open/v1/projects/{projectId}/records/{recordId}/comments/{commentId}", workItemHandler.RecordComment),
		workItemMember(http.MethodPatch, "/open/v1/projects/{projectId}/records/{recordId}/comments/{commentId}", workItemHandler.UpdateRecordComment),
		workItemMember(http.MethodDelete, "/open/v1/projects/{projectId}/records/{recordId}/comments/{commentId}", workItemHandler.DeleteRecordComment),
	)
	for _, route := range planningHandler.WorkTimeEntryRoutes() {
		bindings = append(bindings, mountPlanning(route))
	}
	bindings = append(bindings,
		workItemMemberOrInstallation(http.MethodGet, "/open/v1/projects/{projectId}/records/{recordId}/links", workItemHandler.ListRecordLinks, workItemsRead),
		workItemMemberOrInstallation(http.MethodGet, "/open/v1/projects/{projectId}/records/{recordId}/related-views/{viewId}", workItemHandler.ReadRecordRelatedView, workItemsRead),
		workItemMemberOrInstallation(http.MethodPost, "/open/v1/projects/{projectId}/records/{recordId}/related-views/{viewId}:query", workItemHandler.QueryRecordRelatedView, workItemsRead),
		viewsMember(http.MethodGet, "/open/v1/projects/{projectId}/records/{recordId}/related-views/{viewId}/settings", viewsWriteHandler.GetRecordRelatedViewSettings),
		viewsMember(http.MethodPut, "/open/v1/projects/{projectId}/records/{recordId}/related-views/{viewId}/settings", viewsWriteHandler.PutRecordRelatedViewSettings),
		workItemMemberOrInstallation(http.MethodPost, "/open/v1/projects/{projectId}/records/{recordId}/related-views/{viewId}/sources/{viewSourceId}:attach", workItemHandler.AttachRecordRelatedViewItems, workItemsReadWrite),
		workItemMemberOrInstallation(http.MethodPost, "/open/v1/projects/{projectId}/records/{recordId}/related-views/{viewId}/sources/{viewSourceId}:preview-attach", workItemHandler.PreviewRecordRelatedViewAttach, workItemsReadWrite),
		workItemMemberOrInstallation(http.MethodGet, "/open/v1/projects/{projectId}/records/{recordId}/related-views/{viewId}/sources/{viewSourceId}/create-options", workItemHandler.LocalRelatedViewCreateOptions, workItemsReadWrite),
		workItemMemberOrInstallation(http.MethodPost, "/open/v1/projects/{projectId}/records/{recordId}/links", workItemHandler.CreateRecordLinkFromView, workItemsReadWrite),
		workItemMemberOrInstallation(http.MethodGet, "/open/v1/projects/{projectId}/records/{recordId}/link-candidates", workItemHandler.ListRecordLinkCandidates, workItemsReadWrite),
		workItemMemberOrInstallation(http.MethodPost, "/open/v1/projects/{projectId}/links", workItemHandler.CreateLink, workItemsWrite),
		workItemMemberOrInstallation(http.MethodDelete, "/open/v1/projects/{projectId}/links/{relationId}/{sourceId}/{targetId}", workItemHandler.DeleteLink, workItemsWrite),
		workItemMemberOrInstallation(http.MethodPost, "/open/v1/projects/{projectId}/links/{relationId}:replace", workItemHandler.ReplaceLink, workItemsWrite),
	)
	mountAutomation := func(routes ...automationapi.Route) {
		for _, route := range routes {
			bindings = append(bindings, authorizationHTTPBinding{
				entry: route.Entry,
				handler: svc.authorizeAuthenticated(route.Entry, func(ctx kratoshttp.Context, authenticated authenticatedHTTPRequest, subject authz.Subject) error {
					return route.Handler(ctx, subject, authenticated.actor.RequestID)
				}),
			})
		}
	}
	mountAutomation(automationHandler.CatalogRoutes()...)
	mountNotification(notificationHandler.ProjectChannelRoute())
	mountAutomation(automationHandler.RuleRoutes()...)
	return bindings
}
