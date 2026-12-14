// Package data provides repository implementations and transaction adapters.
package data

import (
	"github.com/google/wire"

	crossspacebiz "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace"
	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	reviewbiz "github.com/AsterLabsHQ/aster-server/internal/biz/review"
	"github.com/AsterLabsHQ/aster-server/internal/biz/workflow"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/data/crossspace"
	"github.com/AsterLabsHQ/aster-server/internal/data/definition"
	"github.com/AsterLabsHQ/aster-server/internal/data/identity"
	"github.com/AsterLabsHQ/aster-server/internal/data/planning"
	"github.com/AsterLabsHQ/aster-server/internal/data/review"
	"github.com/AsterLabsHQ/aster-server/internal/data/workitem"
)

// Wire selects only providers reachable from the requested command.
var ProviderSet = wire.NewSet(
	wire.FieldsOf(new(*Resources), "DB", "Tx"),
	NewHealthCheck, NewMemberTokenHumanCheck,
	NewCrossSpaceRepo, NewCrossSpaceHooks,
	NewProjectMemberCleanup, NewIdentityRepo, NewDefinitionRepo,
	NewPlanningRepo, NewWorkItemRepo, NewNotificationIntentReader,
	NewReviewRepo, NewHolidayImporter, NewFileLimits, NewWebhookKey,

	wire.Bind(new(crossspacebiz.Repo), new(*crossspace.Service)),
	wire.Bind(new(definitionbiz.Repo), new(*definition.Service)),
	wire.Bind(new(identitybiz.Repo), new(*identity.Service)),
	wire.Bind(new(definition.SpacePermissionGroupMutations), new(*identity.Service)),
	wire.Bind(new(identitybiz.TenantLookup), new(*identity.Service)),
	wire.Bind(new(planningbiz.Repo), new(*planning.Service)),
	wire.Bind(new(reviewbiz.Repo), new(*review.Service)),
	wire.Bind(new(workitembiz.Repo), new(*workitem.Service)),
	wire.Bind(new(workflow.Planning), new(*planning.Service)),
	wire.Bind(new(workflow.CrossSpace), new(*crossspace.Service)),
	wire.Bind(new(workflow.Definition), new(*definition.Service)),
	wire.Bind(new(workflow.Identity), new(*identity.Service)),
)
