// Package insights assembles the insights service data providers.
package insights

import (
	"github.com/google/wire"

	searchbiz "github.com/AsterLabsHQ/aster-server/internal/biz/search"
	viewsbiz "github.com/AsterLabsHQ/aster-server/internal/biz/views"
	"github.com/AsterLabsHQ/aster-server/internal/biz/workflow"
	"github.com/AsterLabsHQ/aster-server/internal/data/search"
	"github.com/AsterLabsHQ/aster-server/internal/data/views"
)

var ProviderSet = wire.NewSet(
	QuerySet, NewViewsRepo, search.NewService,
	wire.Bind(new(searchbiz.Repo), new(*search.Service)),
	wire.Bind(new(viewsbiz.Repo), new(*views.Service)),
	wire.Bind(new(workflow.StatusSpans), new(*views.Service)),
)
