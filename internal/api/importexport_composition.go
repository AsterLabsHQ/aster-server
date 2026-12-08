package api

import (
	"ones.local/backend/internal/domain/importexport"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/store"
)

// NewImportExportService connects the import domain to the transaction-bound
// project authorization, direct domain/workitem record pipeline, and event writers.
func NewImportExportService(tx *platformdb.TxManager, repo *store.Store) *importexport.Service {
	workItems := NewWorkItemService(tx, repo)
	if repo != nil {
		repo.BindWorkItemPipeline(workItems.Pipeline())
	}
	collaborators := store.ImportExportProjectCollaborators(workItems.Pipeline())
	collaborators.Execution = repo.ImportExportExecutionCollaborators()
	return importexport.NewService(tx, collaborators)
}
