package store_test

import (
	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/workitemfixture"
)

func workItemServiceForTest(repo *store.Store) *workitemfixture.Service {
	return store.WorkItemServiceForTest(repo)
}

func workItemActorForTest(principal store.Principal) workitemfixture.Actor {
	return store.WorkItemActorForTest(principal)
}
