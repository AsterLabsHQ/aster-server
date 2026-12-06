package api

import (
	"ones.local/backend/internal/domain/importexport"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/store"
)

// NewImportExportService connects the import domain to the transaction-bound
// project authorization, work-item commands, and event writers.
func NewImportExportService(tx *platformdb.TxManager, repo *store.Store) *importexport.Service {
	collaborators := store.ImportExportProjectCollaborators()
	collaborators.Execution = repo.ImportExportExecutionCollaborators()
	return importexport.NewService(tx, collaborators)
}
