// Package importexportfixture gives integration tests the production import
// service and the transaction collaborators supplied by composition roots.
package importexportfixture

import (
	"database/sql"
	"io"

	"ones.local/backend/internal/contracts/importexportcontract"
	"ones.local/backend/internal/domain/importexport"
	platformdb "ones.local/backend/internal/platform/db"
)

type (
	Service                        = importexport.Service
	Actor                          = importexport.Actor
	ApplyRecordImportInput         = importexport.ApplyRecordImportInput
	CreateRecordImportInput        = importexport.CreateRecordImportInput
	RecordImportColumnMappingInput = importexport.RecordImportColumnMappingInput
	RecordImportRowError           = importexport.RecordImportRowError
	UpdateRecordImportMappingInput = importexport.UpdateRecordImportMappingInput
)

const (
	RecordImportContentTypeCSV           = importexport.RecordImportContentTypeCSV
	RecordImportContentTypeXLSX          = importexport.RecordImportContentTypeXLSX
	RecordImportFormatCSV                = importexport.RecordImportFormatCSV
	RecordImportFormatXLSX               = importexport.RecordImportFormatXLSX
	RecordImportStatusCanceled           = importexport.RecordImportStatusCanceled
	RecordImportStatusFailed             = importexport.RecordImportStatusFailed
	RecordImportStatusPartiallySucceeded = importexport.RecordImportStatusPartiallySucceeded
	RecordImportStatusPending            = importexport.RecordImportStatusPending
	RecordImportStatusRunning            = importexport.RecordImportStatusRunning
	RecordImportStatusSucceeded          = importexport.RecordImportStatusSucceeded
)

func New(conn *sql.DB, project importexportcontract.Collaborators, execution importexportcontract.ExecutionCollaborators) *Service {
	project.Execution = execution
	return importexport.NewService(platformdb.NewTxManager(conn), project)
}

func StreamRecordImportFile(format string, reader io.Reader, onRow func(int, []string) error) error {
	return importexport.StreamRecordImportFile(format, reader, onRow)
}
