package store

import (
	"database/sql"

	"ones.local/backend/internal/automationkit"
	"ones.local/backend/internal/testworld/automationfixture"
	"ones.local/backend/internal/testworld/definitionfixture"
	"ones.local/backend/internal/testworld/notificationfixture"
	"ones.local/backend/internal/testworld/reviewfixture"
	"ones.local/backend/internal/testworld/searchfixture"
	"ones.local/backend/internal/testworld/workitemfixture"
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
	if repo.workItemWriter.AttachmentClaims == nil {
		repo.workItemWriter = workitemfixture.DomainWriter()
	}
	return automationfixture.New(repo.db, AutomationCollaborators(CrossSpaceServiceForTest(repo).Hooks(), repo.reviewWriter, repo.searchWriter, repo.recordFlowWriter, repo.workItemWriter), repo.notificationWriter)
}

// AutomationActorForTest carries the fixture's authenticated actor into the automation service.
func AutomationActorForTest(principal Principal) automationkit.Actor {
	return automationContractActor(principal)
}
