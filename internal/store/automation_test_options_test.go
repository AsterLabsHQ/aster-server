package store

import (
	"context"
	"database/sql"

	"ones.local/backend/internal/automationkit"
	"ones.local/backend/internal/crossspacekit"
	"ones.local/backend/internal/definitionkit"
	"ones.local/backend/internal/reviewkit"
	"ones.local/backend/internal/searchkit"
	"ones.local/backend/internal/testworld/automationfixture"
	"ones.local/backend/internal/testworld/definitionfixture"
	"ones.local/backend/internal/testworld/notificationfixture"
	"ones.local/backend/internal/testworld/reviewfixture"
	"ones.local/backend/internal/testworld/searchfixture"
	"ones.local/backend/internal/testworld/workitemfixture"
	"ones.local/backend/internal/workitemkit"
)

func NewTestAutomationStore(db *sql.DB, opts ...StoreOption) *Store {
	all := make([]StoreOption, 0, len(opts)+5)
	all = append(all, WithNotificationWriter(notificationfixture.Writer()),
		WithProjectRecordFlowWriter(definitionfixture.RecordFlowWriter()),
		WithReviewWriter(reviewfixture.DomainWriter()), WithSearchWriter(searchfixture.Writer()),
		WithWorkItemWriter(workitemfixture.DomainWriter()))
	return New(db, append(all, opts...)...)
}

// AutomationServiceForTest composes the domain alongside an existing Store fixture.
func AutomationServiceForTest(repo *Store) *automationfixture.Service {
	if repo.reviewWriter.MoveReviewIssueGates == nil {
		repo.reviewWriter = reviewfixture.DomainWriter()
	}
	crossSpaceHooks := CrossSpaceServiceForTest(repo).Hooks()
	workItems := WorkItemServiceForTest(repo)
	workItemWriter := workItems.Writer()
	collaborators := AutomationCollaborators(crossSpaceHooks, repo.reviewWriter, repo.searchWriter, repo.recordFlowWriter, workItemWriter)
	withWriters := func(ctx context.Context) context.Context {
		return workitemkit.WithWriter(definitionkit.WithProjectRecordFlowWriter(reviewkit.WithWriter(searchkit.WithWriter(crossspacekit.WithHooks(ctx, crossSpaceHooks), repo.searchWriter), repo.reviewWriter), repo.recordFlowWriter), workItemWriter)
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
	return automationfixture.New(repo.db, collaborators, repo.notificationWriter)
}

// AutomationActorForTest carries the fixture's authenticated actor into the automation service.
func AutomationActorForTest(principal Principal) automationkit.Actor {
	return automationContractActor(principal)
}
