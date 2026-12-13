// Package data provides repository implementations and transaction adapters.
package data

import (
	"github.com/google/wire"

	agentbiz "github.com/AsterLabsHQ/aster-server/internal/biz/agent"
	automationbiz "github.com/AsterLabsHQ/aster-server/internal/biz/automation"
	crossspacebiz "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace"
	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	importexportbiz "github.com/AsterLabsHQ/aster-server/internal/biz/importexport"
	notificationbiz "github.com/AsterLabsHQ/aster-server/internal/biz/notification"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	reviewbiz "github.com/AsterLabsHQ/aster-server/internal/biz/review"
	searchbiz "github.com/AsterLabsHQ/aster-server/internal/biz/search"
	viewsbiz "github.com/AsterLabsHQ/aster-server/internal/biz/views"
	"github.com/AsterLabsHQ/aster-server/internal/biz/workflow"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/data/agent"
	"github.com/AsterLabsHQ/aster-server/internal/data/automation"
	"github.com/AsterLabsHQ/aster-server/internal/data/crossspace"
	"github.com/AsterLabsHQ/aster-server/internal/data/definition"
	"github.com/AsterLabsHQ/aster-server/internal/data/identity"
	"github.com/AsterLabsHQ/aster-server/internal/data/importexport"
	"github.com/AsterLabsHQ/aster-server/internal/data/nodecomplete"
	"github.com/AsterLabsHQ/aster-server/internal/data/notification"
	"github.com/AsterLabsHQ/aster-server/internal/data/openplatform"
	"github.com/AsterLabsHQ/aster-server/internal/data/planning"
	"github.com/AsterLabsHQ/aster-server/internal/data/review"
	"github.com/AsterLabsHQ/aster-server/internal/data/search"
	"github.com/AsterLabsHQ/aster-server/internal/data/views"
	"github.com/AsterLabsHQ/aster-server/internal/data/webhook"
	"github.com/AsterLabsHQ/aster-server/internal/data/workitem"
)

// Wire selects only providers reachable from the requested command.
var ProviderSet = wire.NewSet(
	wire.FieldsOf(new(*Resources), "DB", "Tx"),
	NewHealthCheck, NewMemberTokenHumanCheck,
	NewCrossSpaceRepo, NewCrossSpaceHooks,
	NewProjectMemberCleanup, NewIdentityRepo, NewDefinitionRepo,
	NewPlanningRepo, NewWorkItemRepo, NewNotificationIntentReader,
	NewImportRepo, NewReviewRepo, NewAutomationRepo, NewViewsRepo,
	NewWebhookKey, NewChannelConfig, NewNotificationRepo,
	NewHolidayImporter, NewAgentService, NewFileLimits, openplatform.NewService,
	search.NewService, webhook.NewClient, nodecomplete.New,
	QuerySet,

	wire.Bind(new(agentbiz.Repo), new(*agent.Service)),
	wire.Bind(new(automationbiz.Repo), new(*automation.Service)),
	wire.Bind(new(crossspacebiz.Repo), new(*crossspace.Service)),
	wire.Bind(new(definitionbiz.Repo), new(*definition.Service)),
	wire.Bind(new(identitybiz.Repo), new(*identity.Service)),
	wire.Bind(new(definition.SpacePermissionGroupMutations), new(*identity.Service)),
	wire.Bind(new(identitybiz.TenantLookup), new(*identity.Service)),
	wire.Bind(new(importexportbiz.Repo), new(*importexport.Service)),
	wire.Bind(new(notificationbiz.Repo), new(*notification.Service)),
	wire.Bind(new(openplatformbiz.Repo), new(*openplatform.Service)),
	wire.Bind(new(openplatformbiz.WebhookVerifier), new(*webhook.Client)),
	wire.Bind(new(planningbiz.Repo), new(*planning.Service)),
	wire.Bind(new(reviewbiz.Repo), new(*review.Service)),
	wire.Bind(new(searchbiz.Repo), new(*search.Service)),
	wire.Bind(new(viewsbiz.Repo), new(*views.Service)),
	wire.Bind(new(workitembiz.Repo), new(*workitem.Service)),

	wire.Bind(new(workflow.Planning), new(*planning.Service)),
	wire.Bind(new(workflow.CrossSpace), new(*crossspace.Service)),
	wire.Bind(new(workflow.Definition), new(*definition.Service)),
	wire.Bind(new(workflow.ImportExport), new(*importexport.Service)),
	wire.Bind(new(workflow.NodeCompletion), new(*nodecomplete.Service)),
	wire.Bind(new(workflow.Identity), new(*identity.Service)),
	wire.Bind(new(workflow.Agent), new(*agent.Service)),
)
