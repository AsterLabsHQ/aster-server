package server

import (
	"github.com/google/wire"

	"github.com/AsterLabsHQ/aster-server/internal/conf"
	"github.com/AsterLabsHQ/aster-server/internal/infra/discovery"
	"github.com/AsterLabsHQ/aster-server/internal/server/worker"
)

// ProviderSet injects the production ports. Per-route planning overrides remain
// optional so Register can also serve focused test fixtures.
var ProviderSet = wire.NewSet(
	wire.FieldsOf(new(conf.Config), "HTTP"),
	wire.Struct(new(Config),
		"HealthCheck", "WebhookSigningKey", "WebhookVerifier",
		"TenantLookup", "MemberTokenIsHuman", "Agents", "AgentTools",
		"Identity", "Definition", "ImportExport", "Exports", "Review",
		"HolidayCalendars", "Planning", "OpenPlatform",
		"Automation", "CrossSpace", "Notifications",
		"Views", "ViewsWrite", "Schedule", "Search", "SearchWriter",
		"Panorama", "Metrics", "WorkItemQuery", "WorkItemProjects", "DelegatedQuery", "WorkItem",
		"WorkItemBatches", "WorkItemPresets", "WorkItemSelection", "AgentWorkItems",
	),
	worker.ProviderSet, NewHTTPServer, NewApp,
)

// Keep command-side collaborators in the same transaction, but only provide
// the HTTP ports for each service. The worker graph belongs to ones alone.
var backendSet = wire.NewSet(discovery.New, NewBackendIdentity, NewBackendHTTPServer, NewBackendApp)

var IdentitySet = wire.NewSet(backendSet, wire.Struct(new(Config),
	"HealthCheck", "TenantLookup", "MemberTokenIsHuman",
	"Identity", "OpenPlatform", "Agents", "AgentTools", "WebhookSigningKey", "WebhookVerifier",
))
var ProjectSet = wire.NewSet(backendSet, wire.Struct(new(Config),
	"HealthCheck", "TenantLookup", "MemberTokenIsHuman",
	"Definition", "Automation", "Notifications",
))
var WorkItemSet = wire.NewSet(backendSet, wire.Struct(new(Config),
	"HealthCheck", "TenantLookup", "MemberTokenIsHuman",
	"WorkItem", "WorkItemQuery", "WorkItemProjects", "DelegatedQuery", "ImportExport", "Exports", "Review", "CrossSpace", "AgentTools",
	"WorkItemBatches", "WorkItemPresets", "WorkItemSelection", "AgentWorkItems",
))
var PlanningSet = wire.NewSet(backendSet, wire.Struct(new(Config),
	"HealthCheck", "TenantLookup", "MemberTokenIsHuman",
	"HolidayCalendars", "Planning",
))
var InsightsSet = wire.NewSet(backendSet, wire.Struct(new(Config),
	"HealthCheck", "TenantLookup", "MemberTokenIsHuman",
	"Views", "ViewsWrite", "Schedule", "Search", "SearchWriter", "Panorama", "Metrics",
))
