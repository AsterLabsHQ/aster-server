// Package pipeline binds the work-item and cross-space transaction pipelines.
package pipeline

import (
	"github.com/google/wire"

	crossspacebiz "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace"
	"github.com/AsterLabsHQ/aster-server/internal/biz/workflow"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/data/crossspace"
	"github.com/AsterLabsHQ/aster-server/internal/data/workitem"
)

var CrossSpaceSet = wire.NewSet(
	NewCrossSpaceRepo, NewCrossSpaceHooks,
	wire.Bind(new(crossspacebiz.Repo), new(*crossspace.Service)),
	wire.Bind(new(workflow.CrossSpace), new(*crossspace.Service)),
)

var ProviderSet = wire.NewSet(
	CrossSpaceSet, NewNotificationIntentReader, NewWorkItemRepo,
	wire.Bind(new(workitembiz.Repo), new(*workitem.Service)),
)
