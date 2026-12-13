// Package biz provides application use cases and the ports they consume.
package biz

import (
	"github.com/google/wire"

	"github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	"github.com/AsterLabsHQ/aster-server/internal/biz/review"
	"github.com/AsterLabsHQ/aster-server/internal/biz/workflow"
	"github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
)

// ProviderSet keeps the use cases independent of their storage implementations.
var ProviderSet = wire.NewSet(
	workitem.NewCreationUsecase,
	planning.NewUsecase,
	wire.Bind(new(planning.Operations), new(*planning.Usecase)),
	wire.Bind(new(planning.HolidayCalendarRepo), new(*planning.Usecase)),
	review.NewUsecase,
	wire.Bind(new(review.Operations), new(*review.Usecase)),
	wire.Struct(new(workflow.Workers), "*"),
)
