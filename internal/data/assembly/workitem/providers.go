// Package workitem assembles the workitem service data providers.
package workitem

import (
	"github.com/google/wire"

	importexportbiz "github.com/AsterLabsHQ/aster-server/internal/biz/importexport"
	reviewbiz "github.com/AsterLabsHQ/aster-server/internal/biz/review"
	"github.com/AsterLabsHQ/aster-server/internal/biz/workflow"
	"github.com/AsterLabsHQ/aster-server/internal/data/importexport"
	"github.com/AsterLabsHQ/aster-server/internal/data/review"
)

var ProviderSet = wire.NewSet(
	QuerySet, NewHandoverReader, NewImportRepo, NewExportRepo, NewReviewRepo,
	wire.Bind(new(reviewbiz.Repo), new(*review.Service)),
	wire.Bind(new(importexportbiz.Repo), new(*importexport.Service)),
	wire.Bind(new(workflow.ImportExport), new(*importexport.Service)),
	wire.Bind(new(importexportbiz.ExportRepo), new(*importexport.Exports)),
	wire.Bind(new(workflow.Exports), new(*importexport.Exports)),
)
