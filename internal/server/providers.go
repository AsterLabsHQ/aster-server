package server

import (
	"github.com/google/wire"

	"github.com/AsterLabsHQ/aster-server/internal/conf"
	"github.com/AsterLabsHQ/aster-server/internal/server/worker"
)

// ProviderSet injects the production ports. Per-route planning overrides remain
// optional so Register can also serve focused test fixtures.
var ProviderSet = wire.NewSet(
	wire.FieldsOf(new(conf.Config), "HTTP"),
	wire.Struct(new(Config),
		"HealthCheck", "WebhookSigningKey", "WebhookVerifier",
		"TenantLookup", "MemberTokenIsHuman", "Agents",
		"Identity", "Definition", "ImportExport", "Review",
		"HolidayCalendars", "Planning", "OpenPlatform",
		"Automation", "CrossSpace", "Notifications",
		"Views", "ViewsWrite", "Schedule", "Search", "SearchWriter",
		"Panorama", "Metrics", "WorkItemQuery", "WorkItem",
	),
	worker.ProviderSet, NewHTTPServer, NewApp,
)
