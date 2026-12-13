// Package importexportfixture gives integration tests the production import
// service and the transaction collaborators supplied by composition roots.
package importexportfixture

import (
	"database/sql"
	"io"

	importexportbiz "github.com/AsterLabsHQ/aster-server/internal/biz/importexport"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/importexport"
	importexporttx "github.com/AsterLabsHQ/aster-server/internal/data/tx/importexport"
)

type (
	Service                        = importexport.Service
	Actor                          = importexportbiz.Actor
	ApplyRecordImportInput         = importexportbiz.ApplyRecordImportInput
	CreateRecordImportInput        = importexportbiz.CreateRecordImportInput
	RecordImportColumnMappingInput = importexportbiz.RecordImportColumnMappingInput
	RecordImportRowError           = importexportbiz.RecordImportRowError
	UpdateRecordImportMappingInput = importexportbiz.UpdateRecordImportMappingInput
)

const (
	RecordImportContentTypeCSV           = importexportbiz.RecordImportContentTypeCSV
	RecordImportContentTypeXLSX          = importexportbiz.RecordImportContentTypeXLSX
	RecordImportFormatCSV                = importexportbiz.RecordImportFormatCSV
	RecordImportFormatXLSX               = importexportbiz.RecordImportFormatXLSX
	RecordImportStatusCanceled           = importexport.RecordImportStatusCanceled
	RecordImportStatusFailed             = importexport.RecordImportStatusFailed
	RecordImportStatusPartiallySucceeded = importexport.RecordImportStatusPartiallySucceeded
	RecordImportStatusPending            = importexport.RecordImportStatusPending
	RecordImportStatusRunning            = importexport.RecordImportStatusRunning
	RecordImportStatusSucceeded          = importexport.RecordImportStatusSucceeded
)

func New(conn *sql.DB, project importexporttx.Collaborators, execution importexporttx.ExecutionCollaborators) *Service {
	project.Execution = execution
	return importexport.NewService(platformdb.NewTxManager(conn), project)
}

func StreamRecordImportFile(format string, reader io.Reader, onRow func(int, []string) error) error {
	return importexport.StreamRecordImportFile(format, reader, onRow)
}
