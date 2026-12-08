package api

import (
	"context"
	"database/sql"

	"ones.local/backend/internal/automationkit"
	"ones.local/backend/internal/crossspacekit"
	"ones.local/backend/internal/definitionkit"
	"ones.local/backend/internal/domain/automation"
	"ones.local/backend/internal/domain/definition"
	"ones.local/backend/internal/domain/notification"
	"ones.local/backend/internal/domain/review"
	domainsearch "ones.local/backend/internal/domain/search"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/reviewkit"
	"ones.local/backend/internal/searchkit"
	"ones.local/backend/internal/store"
	"ones.local/backend/internal/workitemkit"
)

// NewAutomationService assembles automation with workspace policy, notification
// commands, and direct domain/workitem execution for work-item mutations.
func NewAutomationService(db *sql.DB) *automation.Service {
	crossSpaceHooks := NewCrossSpaceService(db).Hooks()
	reviewWriter := review.Writer()
	searchWriter := domainsearch.Writer()
	recordFlowWriter := definition.RecordFlowWriter()
	workItems := newWorkItemPipelineService(platformdb.NewTxManager(db), nil, crossSpaceHooks)
	workItemWriter := workItems.Writer()
	collaborators := store.AutomationCollaborators(crossSpaceHooks, reviewWriter, searchWriter, recordFlowWriter, workItemWriter)
	withWriters := func(ctx context.Context) context.Context {
		return workitemkit.WithWriter(definitionkit.WithProjectRecordFlowWriter(reviewkit.WithWriter(searchkit.WithWriter(crossspacekit.WithHooks(ctx, crossSpaceHooks), searchWriter), reviewWriter), recordFlowWriter), workItemWriter)
	}
	collaborators.Worker.TransitionWorkItem = func(ctx context.Context, tx *sql.Tx, input automationkit.WorkItemMutationInput) (string, error) {
		return workItems.TransitionAutomationWorkItemTx(withWriters(ctx), tx, input)
	}
	collaborators.Worker.UpdateWorkItemFields = func(ctx context.Context, tx *sql.Tx, input automationkit.WorkItemMutationInput) (string, error) {
		return workItems.UpdateAutomationWorkItemFieldsTx(withWriters(ctx), tx, input)
	}
	collaborators.Worker.CreateWorkItem = func(ctx context.Context, tx *sql.Tx, input automationkit.WorkItemMutationInput) (string, error) {
		return workItems.CreateAutomationWorkItemTx(withWriters(ctx), tx, input)
	}
	return automation.NewService(db, collaborators, notification.Writer())
}
