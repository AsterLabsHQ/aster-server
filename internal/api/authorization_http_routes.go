package api

import (
	"context"
	"net/http"
	"net/url"
	"slices"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	notificationapi "ones.local/backend/internal/api/notification"
	openplatformapi "ones.local/backend/internal/api/openplatform"
	planningapi "ones.local/backend/internal/api/planning"
	scheduleapi "ones.local/backend/internal/api/schedule"
	searchapi "ones.local/backend/internal/api/search"
	viewsapi "ones.local/backend/internal/api/views"
	"ones.local/backend/internal/authz"
	domainopenplatform "ones.local/backend/internal/domain/openplatform"
	querysearch "ones.local/backend/internal/query/search"
	queryviews "ones.local/backend/internal/query/views"
	"ones.local/backend/internal/store"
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
	session := func(method, path string, handler authorizationHTTPHandler) authorizationHTTPBinding {
		return gated(method, path, authz.CredentialMemberSession, handler)
	}
	memberOrInstallation := func(method, path string, handler func(kratoshttp.Context, store.Principal) error, applicationScopes ...[]string) authorizationHTTPBinding {
		return gated(method, path, authz.MemberOrInstallationCredentials, ignoreSessionToken(handler), applicationScopes...)
	}
	planningHandler := planningapi.NewHandler(
		svc.holidayCalendars,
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
	bindings := []authorizationHTTPBinding{
		raw(http.MethodGet, "/healthz", authz.CredentialAnonymous, svc.health),
		raw(http.MethodGet, "/open/v1/openapi.yaml", authz.CredentialAnonymous, serveOpenAPI),
		{entry: oauthEntry, handler: oauthHandler},
		raw(http.MethodGet, "/open/v1/auth/oidc/start", authz.CredentialAnonymous, svc.startMemberLogin),
		raw(http.MethodGet, "/open/v1/auth/oidc/callback", authz.CredentialOIDCBrowserExchange, svc.completeMemberLogin),
		raw(http.MethodPost, "/open/v1/auth/oidc/backchannel-logout", authz.CredentialOIDCLogoutToken, svc.logoutMemberProviderSession),
		raw(http.MethodGet, "/open/v1/auth/methods", authz.CredentialAnonymous, svc.signInMethods),
		raw(http.MethodGet, "/open/v1/auth/session", authz.CredentialMemberSession, svc.memberSession),
		raw(http.MethodPost, "/open/v1/auth/session", authz.CredentialPassword, svc.passwordLogin),
		raw(http.MethodPost, "/open/v1/auth/password-setup:inspect", authz.CredentialPasswordSetupToken, svc.inspectPasswordSetup),
		raw(http.MethodPost, "/open/v1/auth/password-setup:complete", authz.CredentialPasswordSetupToken, svc.completePasswordSetup),
		session(http.MethodPut, "/open/v1/me/password", svc.changePassword),
		raw(http.MethodDelete, "/open/v1/auth/session", authz.CredentialAnonymous|authz.CredentialMemberSession, svc.logoutMemberSession),
		member(http.MethodGet, "/open/v1/tenant", svc.tenantProfile),
		member(http.MethodGet, "/open/v1/tenant/members", svc.tenantMembers),
		member(http.MethodPost, "/open/v1/tenant/members", svc.createTenantMember),
		member(http.MethodGet, "/open/v1/tenant/members/{memberId}", svc.tenantMember),
		member(http.MethodPut, "/open/v1/tenant/members/{memberId}/profile", svc.updateTenantMemberProfile),
		member(http.MethodPut, "/open/v1/tenant/members/{memberId}/active", svc.setTenantMemberActive),
		member(http.MethodPut, "/open/v1/tenant/members/{memberId}/login", svc.setTenantMemberLogin),
		session(http.MethodPost, "/open/v1/tenant/members/{memberId}/password-setup", svc.issuePasswordSetup),
		member(http.MethodGet, "/open/v1/tenant/members/{memberId}/access-tokens", svc.memberAccessTokens),
		session(http.MethodPost, "/open/v1/tenant/members/{memberId}/access-tokens", svc.issueMemberAccessToken),
		member(http.MethodDelete, "/open/v1/tenant/members/{memberId}/access-tokens/{tokenId}", svc.revokeMemberAccessToken),
		member(http.MethodGet, "/open/v1/tenant/organization-directory", svc.organizationDirectory),
		member(http.MethodPut, "/open/v1/tenant/organization-directory", svc.replaceOrganizationDirectory),
		member(http.MethodGet, "/open/v1/tenant/permission-groups", svc.tenantPermissionGroups),
		member(http.MethodPost, "/open/v1/tenant/permission-groups", svc.createTenantPermissionGroup),
		member(http.MethodGet, "/open/v1/tenant/permission-groups/{groupId}", svc.tenantPermissionGroup),
		member(http.MethodPut, "/open/v1/tenant/permission-groups/{groupId}", svc.updateTenantPermissionGroup),
		member(http.MethodGet, "/open/v1/tenant/work-calendar", svc.tenantWorkCalendar),
		member(http.MethodPut, "/open/v1/tenant/work-calendar", svc.updateTenantWorkCalendar),
		member(http.MethodPost, "/open/v1/tenant/work-calendar:preview", svc.previewTenantWorkCalendar),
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
	bindings = append(bindings,
		member(http.MethodGet, "/open/v1/planning-teams", svc.planningTeams),
		member(http.MethodPost, "/open/v1/planning-teams", svc.createPlanningTeam),
		member(http.MethodGet, "/open/v1/planning-teams/{teamId}", svc.planningTeam),
		member(http.MethodPut, "/open/v1/planning-teams/{teamId}", svc.updatePlanningTeam),
		memberOrInstallation(http.MethodGet, "/open/v1/me", svc.me, nil),
		mountSearch(searchHandler.RecentSearchItemsRoute()),
		member(http.MethodPost, "/open/v1/me/recent-items", svc.recordRecentSearchItem),
	)
	mountNotification(notificationHandler.InboxOverviewRoutes()...)
	bindings = append(bindings, member(http.MethodGet, "/open/v1/me/followed-work-items", svc.followedRecords))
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
		member(http.MethodGet, "/open/v1/my-work", svc.myWork),
		member(http.MethodGet, "/open/v1/my-work/time-entries", svc.myWorkTime),
		member(http.MethodGet, "/open/v1/panorama-views", svc.panoramaViews),
		member(http.MethodPost, "/open/v1/panorama-views", svc.createPanoramaView),
		member(http.MethodGet, "/open/v1/panorama-views/{viewId}", svc.panoramaView),
		member(http.MethodPut, "/open/v1/panorama-views/{viewId}", svc.updatePanoramaView),
		member(http.MethodGet, "/open/v1/panorama-views/{viewId}/access", svc.panoramaViewAccess),
		member(http.MethodPut, "/open/v1/panorama-views/{viewId}/access", svc.updatePanoramaViewAccess),
		member(http.MethodDelete, "/open/v1/panorama-views/{viewId}", svc.deletePanoramaView),
		member(http.MethodPatch, "/open/v1/panorama-views/{viewId}/records", svc.updatePanoramaViewMembership),
		member(http.MethodPost, "/open/v1/panorama-views/{viewId}/records:query", svc.queryPanoramaView),
		member(http.MethodPost, "/open/v1/panorama-views/{viewId}/metrics:query", svc.queryPanoramaMetrics),
		member(http.MethodPost, "/open/v1/panorama-views/{viewId}/workload-timeline:query", svc.queryPanoramaWorkloadTimeline),
		member(http.MethodPut, "/open/v1/panorama-views/{viewId}/workload-pin", svc.pinPanoramaWorkloadView),
		member(http.MethodDelete, "/open/v1/panorama-views/{viewId}/workload-pin", svc.unpinPanoramaWorkloadView),
		member(http.MethodPut, "/open/v1/panorama-views/{viewId}/workload-navigation", svc.setPanoramaWorkloadNavigation),
		member(http.MethodPost, "/open/v1/panorama-views/{viewId}/metrics:drilldown", svc.drilldownPanoramaMetrics),
		memberOrInstallation(http.MethodGet, "/open/v1/panorama-views/{viewId}/charts", svc.panoramaMetricCharts, workItemsRead),
		member(http.MethodPost, "/open/v1/panorama-views/{viewId}/charts", svc.createPanoramaMetricChart),
		member(http.MethodGet, "/open/v1/panorama-views/{viewId}/charts/recycle-bin", svc.panoramaMetricChartRecycleBin),
		memberOrInstallation(http.MethodGet, "/open/v1/panorama-views/{viewId}/charts/{chartId}", svc.panoramaMetricChart, workItemsRead),
		member(http.MethodPut, "/open/v1/panorama-views/{viewId}/charts/{chartId}", svc.updatePanoramaMetricChart),
		member(http.MethodDelete, "/open/v1/panorama-views/{viewId}/charts/{chartId}", svc.deletePanoramaMetricChart),
		member(http.MethodPost, "/open/v1/panorama-views/{viewId}/charts/{chartId}:restore", svc.restorePanoramaMetricChartFromRecycleBin),
		memberOrInstallation(http.MethodPost, "/open/v1/panorama-views/{viewId}/charts/{chartId}:query", svc.queryPanoramaMetricChart, workItemsRead),
		memberOrInstallation(http.MethodPost, "/open/v1/panorama-views/{viewId}/charts/{chartId}:drilldown", svc.drilldownPanoramaMetricChart, workItemsRead),
		member(http.MethodGet, "/open/v1/spaces", svc.spaces),
		member(http.MethodPost, "/open/v1/spaces", svc.createSpace),
		member(http.MethodGet, "/open/v1/spaces/recycle-bin", svc.spaceRecycleBin),
		member(http.MethodGet, "/open/v1/spaces/{spaceId}/lifecycle", svc.spaceLifecycle),
		member(http.MethodPost, "/open/v1/spaces/{spaceId}:recycle", svc.recycleSpace),
		member(http.MethodPost, "/open/v1/spaces/recycle-bin/{spaceId}:restore", svc.restoreSpaceFromRecycleBin),
		member(http.MethodGet, "/open/v1/spaces/{spaceId}/settings", svc.spaceSettings),
		member(http.MethodGet, "/open/v1/spaces/{spaceId}/workload-view-pins", svc.panoramaWorkloadViewPins),
		member(http.MethodGet, "/open/v1/spaces/{spaceId}/workload-navigation", svc.panoramaWorkloadNavigation),
		member(http.MethodGet, "/open/v1/spaces/{spaceId}/panorama-view-recycle-bin", svc.panoramaViewRecycleBin),
		member(http.MethodPost, "/open/v1/spaces/{spaceId}/panorama-view-recycle-bin/{viewId}:restore", svc.restorePanoramaViewFromRecycleBin),
		member(http.MethodPost, "/open/v1/spaces/{spaceId}/workload-timeline:query", svc.querySpaceWorkloadTimeline),
		member(http.MethodPut, "/open/v1/spaces/{spaceId}/settings", svc.updateSpaceSettings),
		member(http.MethodGet, "/open/v1/spaces/{spaceId}/access-policy", svc.spaceAccessPolicy),
	)
	mountNotification(notificationHandler.SpaceChannelRoutes()...)
	bindings = append(bindings,
		member(http.MethodPut, "/open/v1/spaces/{spaceId}/access-policy", svc.replaceSpaceAccessPolicy),
		member(http.MethodGet, "/open/v1/spaces/{spaceId}/access-requests", svc.spaceAccessRequests),
		member(http.MethodPost, "/open/v1/spaces/{spaceId}/access-requests", svc.submitSpaceAccessRequest),
		member(http.MethodGet, "/open/v1/spaces/{spaceId}/access-requests/{requestId}", svc.spaceAccessRequestDetail),
		member(http.MethodPost, "/open/v1/spaces/{spaceId}/access-requests/{requestId}:decide", svc.decideSpaceAccessRequest),
		member(http.MethodGet, "/open/v1/spaces/{spaceId}/members", svc.spaceMembers),
		member(http.MethodGet, "/open/v1/spaces/{spaceId}/member-candidates", svc.spaceMemberCandidates),
		member(http.MethodGet, "/open/v1/spaces/{spaceId}/permission-groups", svc.spacePermissionGroups),
		member(http.MethodGet, "/open/v1/spaces/{spaceId}/permission-groups/{groupId}/usage", svc.spacePermissionGroupUsage),
		member(http.MethodGet, "/open/v1/spaces/{spaceId}/permission-groups/{groupId}/historical-usage", svc.spacePermissionGroupHistoricalUsage),
		member(http.MethodGet, "/open/v1/spaces/{spaceId}/user-group-departments", svc.searchSpacePermissionGroupDepartments),
		member(http.MethodGet, "/open/v1/spaces/{spaceId}/system-user-group-departments", svc.spaceDepartmentGrants),
		member(http.MethodPut, "/open/v1/spaces/{spaceId}/system-user-group-departments", svc.replaceSpaceDepartmentGrants),
		member(http.MethodGet, "/open/v1/spaces/{spaceId}/user-groups", svc.spaceUserGroups),
		member(http.MethodPost, "/open/v1/spaces/{spaceId}/user-groups", svc.createSpaceUserGroup),
		member(http.MethodGet, "/open/v1/spaces/{spaceId}/user-groups/{groupId}", svc.spaceUserGroup),
		member(http.MethodPut, "/open/v1/spaces/{spaceId}/user-groups/{groupId}", svc.updateSpaceUserGroup),
		member(http.MethodGet, "/open/v1/spaces/{spaceId}/business-lines", svc.spaceBusinessLines),
		member(http.MethodPut, "/open/v1/spaces/{spaceId}/business-lines", svc.replaceSpaceBusinessLines),
		member(http.MethodGet, "/open/v1/spaces/{spaceId}/business-lines/{businessLineId}/node-grants", svc.spaceBusinessLineNodeGrants),
		member(http.MethodPut, "/open/v1/spaces/{spaceId}/business-lines/{businessLineId}/node-grants", svc.replaceSpaceBusinessLineNodeGrants),
		member(http.MethodPut, "/open/v1/spaces/{spaceId}/members/{memberId}", svc.setSpaceMember),
		member(http.MethodDelete, "/open/v1/spaces/{spaceId}/members/{memberId}", svc.removeSpaceMember),
		member(http.MethodGet, "/open/v1/spaces/{spaceId}/audit", svc.spaceAudit),
		member(http.MethodGet, "/open/v1/spaces/{spaceId}/audit/{eventId}", svc.spaceAuditEvent),
		member(http.MethodGet, "/open/v1/spaces/{spaceId}/cross-space-relations", svc.crossSpaceRelations),
		member(http.MethodPost, "/open/v1/spaces/{spaceId}/cross-space-relations", svc.createCrossSpaceRelation),
		member(http.MethodPost, "/open/v1/spaces/{spaceId}/cross-space-relations/{relationId}:accept", svc.acceptCrossSpaceRelation),
		member(http.MethodPost, "/open/v1/spaces/{spaceId}/cross-space-relations/{relationId}:revoke", svc.revokeCrossSpaceRelation),
		member(http.MethodGet, "/open/v1/spaces/{spaceId}/cross-space-relations/{relationId}/sync", svc.listCrossSpaceSync),
		member(http.MethodGet, "/open/v1/spaces/{spaceId}/cross-space-relations/{relationId}/sync/{direction}/runs", svc.listCrossSpaceSyncRuns),
		member(http.MethodGet, "/open/v1/spaces/{spaceId}/cross-space-relations/{relationId}/sync/flows", svc.listCrossSpaceFlows),
		member(http.MethodPut, "/open/v1/spaces/{spaceId}/cross-space-relations/{relationId}/sync/{direction}/flow-grant", svc.setCrossSpaceFlowGrant),
		member(http.MethodPut, "/open/v1/spaces/{spaceId}/cross-space-relations/{relationId}/sync/{direction}/flow-rules", svc.setCrossSpaceFlowRules),
		member(http.MethodGet, "/open/v1/spaces/{spaceId}/cross-space-relations/{relationId}/sync/nodes", svc.listCrossSpaceNodeSync),
		member(http.MethodPut, "/open/v1/spaces/{spaceId}/cross-space-relations/{relationId}/sync/{direction}/node-grant", svc.setCrossSpaceNodeSyncGrant),
		member(http.MethodPut, "/open/v1/spaces/{spaceId}/cross-space-relations/{relationId}/sync/{direction}/node-rules", svc.setCrossSpaceNodeSyncRules),
		member(http.MethodPut, "/open/v1/spaces/{spaceId}/cross-space-relations/{relationId}/sync/{direction}/grant", svc.setCrossSpaceSyncGrant),
		member(http.MethodPut, "/open/v1/spaces/{spaceId}/cross-space-relations/{relationId}/sync/{direction}/rule", svc.setCrossSpaceSyncRule),
		memberOrInstallation(http.MethodGet, "/open/v1/projects", svc.projects, projectsRead),
		member(http.MethodPost, "/open/v1/projects", svc.createProject),
		member(http.MethodGet, "/open/v1/projects/recycle-bin", svc.projectRecycleBin),
		member(http.MethodGet, "/open/v1/projects/{projectId}/lifecycle", svc.projectLifecycle),
		member(http.MethodDelete, "/open/v1/projects/{projectId}", svc.deleteProject),
		member(http.MethodPost, "/open/v1/projects/recycle-bin/{projectId}:restore", svc.restoreProjectFromRecycleBin),
		member(http.MethodPost, "/open/v1/projects:preview", svc.previewProjectCreation),
		member(http.MethodGet, "/open/v1/projects/{projectId}/configuration", svc.projectConfig),
		memberOrInstallation(http.MethodGet, "/open/v1/projects/{projectId}/business-lines", svc.projectBusinessLines, workItemsRead),
		member(http.MethodPut, "/open/v1/projects/{projectId}/configuration", svc.publishConfig),
		member(http.MethodGet, "/open/v1/projects/{projectId}/configuration-audit", svc.projectConfigurationAudit),
		member(http.MethodGet, "/open/v1/projects/{projectId}/configuration-audit/{eventId}", svc.projectConfigurationAuditEvent),
		member(http.MethodGet, "/open/v1/projects/{projectId}/definition-draft", svc.projectDefinitionDraft),
		member(http.MethodPut, "/open/v1/projects/{projectId}/definition-draft", svc.saveProjectDefinitionDraft),
		member(http.MethodPost, "/open/v1/projects/{projectId}/definition-draft:preview", svc.previewProjectDefinitionDraft),
		member(http.MethodPost, "/open/v1/projects/{projectId}/definition-draft:simulate", svc.simulateProjectDefinitionDraft),
		member(http.MethodPost, "/open/v1/projects/{projectId}/definition-draft:publish", svc.publishProjectDefinitionDraft),
		member(http.MethodGet, "/open/v1/projects/{projectId}/definition-releases", svc.projectDefinitionReleases),
		member(http.MethodGet, "/open/v1/projects/{projectId}/definition-releases/{definitionRevision}", svc.projectDefinitionRelease),
		member(http.MethodGet, "/open/v1/projects/{projectId}/definition-releases/{definitionRevision}/workflow-upgrade", svc.projectWorkflowUpgrade),
		member(http.MethodPost, "/open/v1/projects/{projectId}/definition-releases:compare", svc.compareProjectDefinitionReleases),
		member(http.MethodPost, "/open/v1/projects/{projectId}/definition-releases/{definitionRevision}:restore-draft", svc.restoreProjectDefinitionDraft),
		member(http.MethodGet, "/open/v1/projects/{projectId}/work-item-type-reuses", svc.workItemTypeReuses),
		member(http.MethodPost, "/open/v1/projects/{projectId}/work-item-type-reuses", svc.createWorkItemTypeReuse),
		member(http.MethodPost, "/open/v1/projects/{projectId}/work-item-type-reuses/{reuseId}:approve", svc.approveWorkItemTypeReuse),
		member(http.MethodPost, "/open/v1/projects/{projectId}/work-item-type-reuses/{reuseId}:detach", svc.detachWorkItemTypeReuse),
		member(http.MethodGet, "/open/v1/spaces/{spaceId}/incoming-work-item-type-reuses", svc.incomingWorkItemTypeReuses),
		member(http.MethodGet, "/open/v1/projects/{projectId}/role-default-bindings", svc.projectRoleDefaultBindings),
		member(http.MethodPut, "/open/v1/projects/{projectId}/role-default-bindings", svc.replaceProjectRoleDefaultBindings),
		member(http.MethodGet, "/open/v1/projects/{projectId}/cross-space-field-bindings", svc.projectCrossSpaceFieldBindings),
		member(http.MethodPut, "/open/v1/projects/{projectId}/cross-space-field-bindings", svc.replaceProjectCrossSpaceFieldBindings),
		member(http.MethodGet, "/open/v1/projects/{projectId}/cross-project-date-rule-bindings", svc.projectCrossProjectDateRuleBindings),
		member(http.MethodPut, "/open/v1/projects/{projectId}/cross-project-date-rule-bindings", svc.replaceProjectCrossProjectDateRuleBindings),
		memberOrInstallation(http.MethodGet, "/open/v1/projects/{projectId}/record-types/{typeId}/cross-space-fields/{fieldId}/candidates", svc.crossSpaceFieldCandidates, workItemsReadWrite),
		memberOrInstallation(http.MethodPost, "/open/v1/projects/{projectId}/record-types/{typeId}/cross-space-fields/{fieldId}/candidates", svc.previewCrossSpaceFieldCandidates, workItemsReadWrite),
		member(http.MethodGet, "/open/v1/projects/{projectId}/template-capture-preview", svc.previewProjectTemplateCapture),
		member(http.MethodGet, "/open/v1/templates", svc.templates),
		member(http.MethodPost, "/open/v1/templates", svc.createTemplate),
		member(http.MethodGet, "/open/v1/templates/recycle-bin", svc.templateRecycleBin),
		member(http.MethodDelete, "/open/v1/templates/{templateId}", svc.deleteTemplate),
		member(http.MethodPost, "/open/v1/templates/recycle-bin/{templateId}:restore", svc.restoreTemplateFromRecycleBin),
		member(http.MethodGet, "/open/v1/templates/drafts", svc.templateDrafts),
		member(http.MethodGet, "/open/v1/templates/{templateId}/draft", svc.templateDraft),
		member(http.MethodPut, "/open/v1/templates/{templateId}/draft", svc.saveTemplateDraft),
		member(http.MethodPost, "/open/v1/templates/{templateId}/draft:preview-template-import", svc.previewProjectTemplateImport),
		member(http.MethodPost, "/open/v1/templates/{templateId}/draft:import-template", svc.importProjectTemplate),
		member(http.MethodPost, "/open/v1/templates/{templateId}/draft:validate", svc.validateTemplateDraftPublication),
		member(http.MethodPost, "/open/v1/templates/{templateId}/draft:simulate", svc.simulateTemplateDraft),
		member(http.MethodPost, "/open/v1/templates/{templateId}/draft:publish", svc.publishTemplateDraft),
		member(http.MethodGet, "/open/v1/templates/{templateId}/releases", svc.templateReleases),
		member(http.MethodGet, "/open/v1/templates/{templateId}/releases/{revision}", svc.templateRelease),
		member(http.MethodGet, "/open/v1/templates/{templateId}/upgrade-projects", svc.templateUpgradeProjects),
		member(http.MethodPost, "/open/v1/templates/{templateId}/upgrade-projects:preview", svc.previewTemplateUpgrade),
		member(http.MethodPost, "/open/v1/templates/{templateId}/upgrade-projects:apply", svc.applyTemplateUpgrade),
		member(http.MethodGet, "/open/v1/projects/{projectId}/workspace", svc.workspace),
		member(http.MethodGet, "/open/v1/projects/{projectId}/members", svc.projectMembers),
		member(http.MethodPost, "/open/v1/projects/{projectId}/permissions:preview", svc.previewProjectPermissions),
		member(http.MethodGet, "/open/v1/projects/{projectId}/permission-groups", svc.projectPermissionGroups),
		member(http.MethodGet, "/open/v1/projects/{projectId}/member-candidates", svc.memberCandidates),
		member(http.MethodPut, "/open/v1/projects/{projectId}/members/{memberId}", svc.setProjectMember),
		member(http.MethodDelete, "/open/v1/projects/{projectId}/members/{memberId}", svc.removeProjectMember),
		mountViews(viewsHandler.ListViewsRoute()),
		member(http.MethodGet, "/open/v1/projects/{projectId}/view-recycle-bin", svc.viewRecycleBin),
		member(http.MethodPost, "/open/v1/projects/{projectId}/view-recycle-bin/{viewId}:restore", svc.restoreViewFromRecycleBin),
		member(http.MethodPost, "/open/v1/projects/{projectId}/views", svc.createView),
		mountViews(viewsHandler.GetViewRoute()),
		member(http.MethodPut, "/open/v1/projects/{projectId}/views/{viewId}", svc.updateView),
		member(http.MethodGet, "/open/v1/projects/{projectId}/views/{viewId}/access", svc.projectViewAccess),
		member(http.MethodPut, "/open/v1/projects/{projectId}/views/{viewId}/access", svc.updateProjectViewAccess),
		member(http.MethodPatch, "/open/v1/projects/{projectId}/views/{viewId}/fixed-membership", svc.updateFixedViewMembership),
		member(http.MethodDelete, "/open/v1/projects/{projectId}/views/{viewId}", svc.deleteView),
		memberOrInstallation(http.MethodGet, "/open/v1/projects/{projectId}/views/{viewId}/charts", svc.projectViewMetricCharts, workItemsRead),
		member(http.MethodPost, "/open/v1/projects/{projectId}/views/{viewId}/charts", svc.createProjectViewMetricChart),
		member(http.MethodGet, "/open/v1/projects/{projectId}/views/{viewId}/charts/recycle-bin", svc.projectViewMetricChartRecycleBin),
		memberOrInstallation(http.MethodGet, "/open/v1/projects/{projectId}/views/{viewId}/charts/{chartId}", svc.projectViewMetricChart, workItemsRead),
		member(http.MethodPut, "/open/v1/projects/{projectId}/views/{viewId}/charts/{chartId}", svc.updateProjectViewMetricChart),
		member(http.MethodDelete, "/open/v1/projects/{projectId}/views/{viewId}/charts/{chartId}", svc.deleteProjectViewMetricChart),
		member(http.MethodPost, "/open/v1/projects/{projectId}/views/{viewId}/charts/{chartId}:restore", svc.restoreProjectViewMetricChartFromRecycleBin),
		memberOrInstallation(http.MethodPost, "/open/v1/projects/{projectId}/views/{viewId}/charts/{chartId}:query", svc.queryProjectViewMetricChart, workItemsRead),
		memberOrInstallation(http.MethodPost, "/open/v1/projects/{projectId}/views/{viewId}/charts/{chartId}:drilldown", svc.drilldownProjectViewMetricChart, workItemsRead),
		memberOrInstallation(http.MethodGet, "/open/v1/projects/{projectId}/metric-boards", svc.metricBoards, workItemsRead),
		member(http.MethodPost, "/open/v1/projects/{projectId}/metric-boards", svc.createMetricBoard),
		member(http.MethodGet, "/open/v1/projects/{projectId}/metric-boards/recycle-bin", svc.metricBoardRecycleBin),
		member(http.MethodGet, "/open/v1/spaces/{spaceId}/metric-boards", svc.metricBoards),
		member(http.MethodPost, "/open/v1/spaces/{spaceId}/metric-boards", svc.createMetricBoard),
		member(http.MethodGet, "/open/v1/spaces/{spaceId}/metric-boards/recycle-bin", svc.metricBoardRecycleBin),
		memberOrInstallation(http.MethodGet, "/open/v1/metric-boards/{boardId}", svc.metricBoard, workItemsRead),
		member(http.MethodPut, "/open/v1/metric-boards/{boardId}", svc.updateMetricBoard),
		member(http.MethodDelete, "/open/v1/metric-boards/{boardId}", svc.deleteMetricBoard),
		member(http.MethodPost, "/open/v1/metric-boards/{boardId}:restore", svc.restoreMetricBoardFromRecycleBin),
		member(http.MethodGet, "/open/v1/metric-boards/{boardId}/access", svc.metricBoardAccess),
		member(http.MethodPut, "/open/v1/metric-boards/{boardId}/access", svc.updateMetricBoardAccess),
		memberOrInstallation(http.MethodGet, "/open/v1/metric-boards/{boardId}/charts", svc.metricBoardCharts, workItemsRead),
		member(http.MethodPost, "/open/v1/metric-boards/{boardId}/charts", svc.createMetricBoardChart),
		member(http.MethodGet, "/open/v1/metric-boards/{boardId}/charts/recycle-bin", svc.metricBoardChartRecycleBin),
		memberOrInstallation(http.MethodGet, "/open/v1/metric-boards/{boardId}/charts/{chartId}", svc.metricBoardChart, workItemsRead),
		member(http.MethodPut, "/open/v1/metric-boards/{boardId}/charts/{chartId}", svc.updateMetricBoardChart),
		member(http.MethodDelete, "/open/v1/metric-boards/{boardId}/charts/{chartId}", svc.deleteMetricBoardChart),
		member(http.MethodPost, "/open/v1/metric-boards/{boardId}/charts/{chartId}:restore", svc.restoreMetricBoardChartFromRecycleBin),
		memberOrInstallation(http.MethodPost, "/open/v1/metric-boards/{boardId}/charts/{chartId}:query", svc.queryMetricBoardChart, workItemsRead),
		memberOrInstallation(http.MethodPost, "/open/v1/metric-boards/{boardId}/charts/{chartId}:drilldown", svc.drilldownMetricBoardChart, workItemsRead),
		member(http.MethodPost, "/open/v1/metric-chart-snapshots:refresh", svc.refreshMetricChartSnapshot),
		memberOrInstallation(http.MethodPost, "/open/v1/metric-chart-snapshots:history", svc.metricChartSnapshotHistory, workItemsRead),
		memberOrInstallation(http.MethodGet, "/open/v1/metric-chart-snapshots/{snapshotId}", svc.metricChartSnapshot, workItemsRead),
		memberOrInstallation(http.MethodPost, "/open/v1/metric-charts:export", svc.exportMetricChartCSV, workItemsRead),
		memberOrInstallation(http.MethodGet, "/open/v1/projects/{projectId}/task-templates", svc.taskTemplates, workItemsRead),
		memberOrInstallation(http.MethodPost, "/open/v1/projects/{projectId}/records/{recordId}/task-templates/{templateId}:apply", svc.applyTaskTemplate, workItemsWrite),
		memberOrInstallation(http.MethodPost, "/open/v1/projects/{projectId}/records/{recordId}/task-templates/{templateId}:preview-schedule", svc.previewTaskTemplateSchedule, workItemsWrite),
		memberOrInstallation(http.MethodGet, "/open/v1/projects/{projectId}/records/{recordId}/plan", svc.recordPlan, workItemsRead),
		member(http.MethodPut, "/open/v1/projects/{projectId}/records/{recordId}/plan", svc.updateRecordPlan),
		memberOrInstallation(http.MethodGet, "/open/v1/projects/{projectId}/records/{recordId}/nodes/{nodeId}/personal-plan", svc.getRecordNodePersonalPlan, workItemsRead),
		member(http.MethodPut, "/open/v1/projects/{projectId}/records/{recordId}/nodes/{nodeId}/personal-plan", svc.updateRecordNodePersonalPlan),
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
		memberOrInstallation(http.MethodPost, "/open/v1/projects/{projectId}/records", svc.createRecord, workItemsReadWrite),
		memberOrInstallation(http.MethodGet, "/open/v1/projects/{projectId}/records", svc.listRecords, workItemsRead),
		memberOrInstallation(http.MethodPost, "/open/v1/projects/{projectId}/records:query", svc.queryRecords, workItemsRead),
		mountViews(viewsHandler.QueryProjectViewTreeRoute()),
		mountSchedule(scheduleHandler.QueryProjectViewScheduleRoute()),
		memberOrInstallation(http.MethodPost, "/open/v1/records:query", svc.queryRecordsAcrossProjects, workItemsRead),
		mountSearch(searchHandler.GlobalSearchRoute()),
		mountSearch(searchHandler.SuggestSearchRoute()),
		memberOrInstallation(http.MethodPost, "/open/v1/projects/{projectId}/records/batch-update:preview", svc.previewRecordBatchUpdate, workItemsReadWrite),
		memberOrInstallation(http.MethodPost, "/open/v1/projects/{projectId}/records/batch-update:apply", svc.applyRecordBatchUpdate, workItemsReadWrite),
		member(http.MethodPost, "/open/v1/projects/{projectId}/records/batch-transition:preview", svc.previewRecordBatchTransition),
		member(http.MethodPost, "/open/v1/projects/{projectId}/records/batch-transition:apply", svc.applyRecordBatchTransition),
		member(http.MethodPost, "/open/v1/projects/{projectId}/records/batch-node-action:preview", svc.previewRecordBatchNodeAction),
		member(http.MethodPost, "/open/v1/projects/{projectId}/records/batch-node-action:apply", svc.applyRecordBatchNodeAction),
		member(http.MethodPost, "/open/v1/projects/{projectId}/records/batch-lifecycle:preview", svc.previewRecordBatchLifecycle),
		member(http.MethodPost, "/open/v1/projects/{projectId}/records/batch-lifecycle:apply", svc.applyRecordBatchLifecycle),
		memberOrInstallation(http.MethodPost, "/open/v1/projects/{projectId}/records:export", svc.exportRecords, workItemsRead),
		memberOrInstallation(http.MethodGet, "/open/v1/projects/{projectId}/record-import-template", svc.recordImportTemplate, workItemsWrite),
		memberOrInstallation(http.MethodPost, "/open/v1/projects/{projectId}/record-imports", svc.createRecordImport, workItemsWrite),
		memberOrInstallation(http.MethodGet, "/open/v1/projects/{projectId}/record-imports/{importId}", svc.recordImport, workItemsWrite),
		memberOrInstallation(http.MethodPut, "/open/v1/projects/{projectId}/record-imports/{importId}/mapping", svc.updateRecordImportMapping, workItemsWrite),
		memberOrInstallation(http.MethodPost, "/open/v1/projects/{projectId}/record-imports/{importId}:preview", svc.previewRecordImport, workItemsWrite),
		memberOrInstallation(http.MethodPost, "/open/v1/projects/{projectId}/record-imports/{importId}:apply", svc.applyRecordImport, workItemsWrite),
		memberOrInstallation(http.MethodPost, "/open/v1/projects/{projectId}/record-imports/{importId}:cancel", svc.cancelRecordImport, workItemsWrite),
		memberOrInstallation(http.MethodGet, "/open/v1/projects/{projectId}/record-imports/{importId}/errors", svc.recordImportErrors, workItemsWrite),
		member(http.MethodPost, "/open/v1/projects/{projectId}/records/workflow-migrations:preview", svc.previewRecordWorkflowMigration),
		member(http.MethodPost, "/open/v1/projects/{projectId}/records/workflow-migrations:apply", svc.applyRecordWorkflowMigration),
		memberOrInstallation(http.MethodGet, "/open/v1/projects/{projectId}/record-schema", svc.projectRecordSchema, workItemsRead),
		member(http.MethodGet, "/open/v1/projects/{projectId}/workload-source-options", svc.panoramaWorkloadSourceOptions),
		memberOrInstallation(http.MethodGet, "/open/v1/projects/{projectId}/record-types/{typeId}/create-form", svc.createRecordForm, workItemsWrite),
		member(http.MethodGet, "/open/v1/projects/{projectId}/records/archived", svc.archivedRecords),
		memberOrInstallation(http.MethodGet, "/open/v1/projects/{projectId}/records/{recordId}", svc.record, workItemsRead),
		memberOrInstallation(http.MethodGet, "/open/v1/projects/{projectId}/records/{recordId}/cross-space-links", svc.listCrossSpaceRecordLinks, workItemsRead),
		memberOrInstallation(http.MethodGet, "/open/v1/projects/{projectId}/records/{recordId}/cross-space-related-view-create-options", svc.listCrossSpaceRelatedViewCreateOptions, workItemsReadWrite),
		memberOrInstallation(http.MethodPost, "/open/v1/projects/{projectId}/records/{recordId}/cross-space-links", svc.createCrossSpaceRecordLink, workItemsWrite),
		memberOrInstallation(http.MethodDelete, "/open/v1/projects/{projectId}/records/{recordId}/cross-space-links/{linkId}", svc.deleteCrossSpaceRecordLink, workItemsWrite),
		memberOrInstallation(http.MethodGet, "/open/v1/projects/{projectId}/records/{recordId}/cross-space-link-candidates", svc.listCrossSpaceLinkCandidates, workItemsRead),
		memberOrInstallation(http.MethodPost, "/open/v1/projects/{projectId}/attachments", svc.uploadWorkItemAttachment, workItemsWrite),
		memberOrInstallation(http.MethodGet, "/open/v1/projects/{projectId}/records/{recordId}/attachments/{attachmentId}", svc.downloadWorkItemAttachment, workItemsRead),
		memberOrInstallation(http.MethodPatch, "/open/v1/projects/{projectId}/records/{recordId}", svc.updateRecord, workItemsReadWrite),
		member(http.MethodDelete, "/open/v1/projects/{projectId}/records/{recordId}", svc.deleteRecord),
		member(http.MethodGet, "/open/v1/projects/{projectId}/record-recycle-bin", svc.recordRecycleBin),
		member(http.MethodPost, "/open/v1/projects/{projectId}/record-recycle-bin/{recordId}:restore", svc.restoreRecordFromRecycleBin),
		memberOrInstallation(http.MethodGet, "/open/v1/projects/{projectId}/records/{recordId}/detail-form", svc.recordDetailForm, workItemsRead),
		memberOrInstallation(http.MethodGet, "/open/v1/projects/{projectId}/records/{recordId}/charts", svc.recordDetailMetricCharts, workItemsRead),
		memberOrInstallation(http.MethodPost, "/open/v1/projects/{projectId}/records/{recordId}/charts/{chartId}:query", svc.queryRecordDetailMetricChart, workItemsRead),
		memberOrInstallation(http.MethodPost, "/open/v1/projects/{projectId}/records/{recordId}/charts/{chartId}:drilldown", svc.drilldownRecordDetailMetricChart, workItemsRead),
		memberOrInstallation(http.MethodGet, "/open/v1/projects/{projectId}/records/{recordId}/rollups", svc.recordRollups, workItemsRead),
		member(http.MethodGet, "/open/v1/projects/{projectId}/records/{recordId}/node-flow", svc.recordNodeFlow),
		member(http.MethodPost, "/open/v1/projects/{projectId}/records/{recordId}/node-flow/nodes/{nodeId}:act", svc.actOnRecordNode),
		member(http.MethodPost, "/open/v1/projects/{projectId}/records/{recordId}/node-flow/nodes/{nodeId}:actFromNotification", svc.actOnRecordNodeFromNotification),
		member(http.MethodPost, "/open/v1/projects/{projectId}/record-node-intents/{intentId}:withdraw", svc.withdrawRecordNodeIntent),
		member(http.MethodPost, "/open/v1/projects/{projectId}/records/{recordId}/node-flow/nodes/{nodeId}/review-elements:trim", svc.trimRecordReviewElement),
		member(http.MethodPost, "/open/v1/projects/{projectId}/records/{recordId}/node-flow/nodes/{nodeId}/review-elements:add", svc.addRecordReviewElement),
		member(http.MethodPost, "/open/v1/projects/{projectId}/records/{recordId}/node-flow/nodes/{nodeId}/review-issues", svc.raiseRecordReviewIssue),
		memberOrInstallation(http.MethodGet, "/open/v1/projects/{projectId}/records/{recordId}/node-flow/nodes/{nodeId}/review-issues", svc.listRecordReviewIssues, workItemsRead),
		member(http.MethodPut, "/open/v1/projects/{projectId}/records/{recordId}/node-flow/nodes/{nodeId}/assignees", svc.setRecordNodeAssignees),
		member(http.MethodPost, "/open/v1/projects/{projectId}/records/{recordId}:archive", svc.setRecordArchived(true)),
		member(http.MethodPost, "/open/v1/projects/{projectId}/records/{recordId}:restore", svc.setRecordArchived(false)),
		member(http.MethodGet, "/open/v1/projects/{projectId}/records/{recordId}/history", svc.recordHistory),
		member(http.MethodGet, "/open/v1/projects/{projectId}/records/{recordId}/comments", svc.recordComments),
		member(http.MethodGet, "/open/v1/projects/{projectId}/records/{recordId}/followers", svc.recordFollowers),
		member(http.MethodPut, "/open/v1/projects/{projectId}/records/{recordId}/followers/{memberId}", svc.setRecordFollower(true)),
		member(http.MethodDelete, "/open/v1/projects/{projectId}/records/{recordId}/followers/{memberId}", svc.setRecordFollower(false)),
		member(http.MethodPost, "/open/v1/projects/{projectId}/records/{recordId}/comments", svc.createRecordComment),
		member(http.MethodGet, "/open/v1/projects/{projectId}/records/{recordId}/comments/{commentId}", svc.recordComment),
		member(http.MethodPatch, "/open/v1/projects/{projectId}/records/{recordId}/comments/{commentId}", svc.updateRecordComment),
		member(http.MethodDelete, "/open/v1/projects/{projectId}/records/{recordId}/comments/{commentId}", svc.deleteRecordComment),
		member(http.MethodGet, "/open/v1/projects/{projectId}/records/{recordId}/time-entries", svc.listWorkTimeEntries),
		member(http.MethodGet, "/open/v1/projects/{projectId}/records/{recordId}/time-entries/summary", svc.workTimeSummary),
		member(http.MethodPost, "/open/v1/projects/{projectId}/records/{recordId}/time-entries", svc.createWorkTimeEntry),
		member(http.MethodPut, "/open/v1/projects/{projectId}/records/{recordId}/time-entries/{entryId}", svc.updateWorkTimeEntry),
		member(http.MethodDelete, "/open/v1/projects/{projectId}/records/{recordId}/time-entries/{entryId}", svc.voidWorkTimeEntry),
		memberOrInstallation(http.MethodGet, "/open/v1/projects/{projectId}/records/{recordId}/links", svc.listRecordLinks, workItemsRead),
		memberOrInstallation(http.MethodGet, "/open/v1/projects/{projectId}/records/{recordId}/related-views/{viewId}", svc.readRecordRelatedView, workItemsRead),
		memberOrInstallation(http.MethodPost, "/open/v1/projects/{projectId}/records/{recordId}/related-views/{viewId}:query", svc.queryRecordRelatedView, workItemsRead),
		member(http.MethodGet, "/open/v1/projects/{projectId}/records/{recordId}/related-views/{viewId}/settings", svc.getRecordRelatedViewSettings),
		member(http.MethodPut, "/open/v1/projects/{projectId}/records/{recordId}/related-views/{viewId}/settings", svc.putRecordRelatedViewSettings),
		memberOrInstallation(http.MethodPost, "/open/v1/projects/{projectId}/records/{recordId}/related-views/{viewId}/sources/{viewSourceId}:attach", svc.attachRecordRelatedViewItems, workItemsReadWrite),
		memberOrInstallation(http.MethodPost, "/open/v1/projects/{projectId}/records/{recordId}/related-views/{viewId}/sources/{viewSourceId}:preview-attach", svc.previewRecordRelatedViewAttach, workItemsReadWrite),
		memberOrInstallation(http.MethodGet, "/open/v1/projects/{projectId}/records/{recordId}/related-views/{viewId}/sources/{viewSourceId}/create-options", svc.localRelatedViewCreateOptions, workItemsReadWrite),
		memberOrInstallation(http.MethodPost, "/open/v1/projects/{projectId}/records/{recordId}/links", svc.createRecordLinkFromView, workItemsReadWrite),
		memberOrInstallation(http.MethodGet, "/open/v1/projects/{projectId}/records/{recordId}/link-candidates", svc.listRecordLinkCandidates, workItemsReadWrite),
		memberOrInstallation(http.MethodPost, "/open/v1/projects/{projectId}/links", svc.createLink, workItemsWrite),
		memberOrInstallation(http.MethodDelete, "/open/v1/projects/{projectId}/links/{relationId}/{sourceId}/{targetId}", svc.deleteLink, workItemsWrite),
		memberOrInstallation(http.MethodPost, "/open/v1/projects/{projectId}/links/{relationId}:replace", svc.replaceLink, workItemsWrite),
		member(http.MethodGet, "/open/v1/projects/{projectId}/automation-templates", svc.listProjectAutomationTemplates),
		member(http.MethodGet, "/open/v1/projects/{projectId}/automation-executors", svc.listProjectAutomationExecutors),
		member(http.MethodPost, "/open/v1/projects/{projectId}/automation-templates/{presetId}:activate", svc.activateProjectAutomationTemplate),
		member(http.MethodGet, "/open/v1/projects/{projectId}/automation-rules", svc.listAutomationRules),
	)
	mountNotification(notificationHandler.ProjectChannelRoute())
	return append(bindings,
		member(http.MethodGet, "/open/v1/projects/{projectId}/automation-rules/{ruleId}", svc.getAutomationRule),
		member(http.MethodGet, "/open/v1/projects/{projectId}/automation-rules/{ruleId}/revisions/{revision}", svc.getAutomationRuleRevision),
		member(http.MethodPut, "/open/v1/projects/{projectId}/automation-rules/{ruleId}", svc.putAutomationRule),
		member(http.MethodDelete, "/open/v1/projects/{projectId}/automation-rules/{ruleId}", svc.deleteAutomationRule),
		member(http.MethodPost, "/open/v1/projects/{projectId}/automation-rules/{ruleId}:pause", svc.pauseAutomationRule),
		member(http.MethodPost, "/open/v1/projects/{projectId}/automation-rules/{ruleId}:preview", svc.previewAutomationRule),
		member(http.MethodGet, "/open/v1/projects/{projectId}/automation-rules/{ruleId}/runs", svc.listAutomationRuns),
		member(http.MethodGet, "/open/v1/projects/{projectId}/automation-rules/{ruleId}/collection-preview", svc.previewAutomationCollection),
		member(http.MethodGet, "/open/v1/projects/{projectId}/automation-rules/{ruleId}/collection-batches", svc.listAutomationCollectionBatches),
	)
}
