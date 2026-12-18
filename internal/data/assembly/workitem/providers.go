// Package workitem assembles the workitem service data providers.
package workitem

import (
	"github.com/google/wire"

	importexportbiz "github.com/AsterLabsHQ/aster-server/internal/biz/importexport"
	"github.com/AsterLabsHQ/aster-server/internal/biz/workflow"
	"github.com/AsterLabsHQ/aster-server/internal/data/importexport"
)

var ProviderSet = wire.NewSet(
	QuerySet, NewImportRepo,
	wire.Bind(new(importexportbiz.Repo), new(*importexport.Service)),
	wire.Bind(new(workflow.ImportExport), new(*importexport.Service)),
)
