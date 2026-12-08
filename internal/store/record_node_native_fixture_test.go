package store

import (
	"context"

	"ones.local/backend/internal/testworld/workitemfixture"
)

// These fixtures exercise native graph transitions and business errors without
// creating a public synchronous command or allowing benchmark callers to use it.
func (s *Store) RecordNodeFlow(ctx context.Context, actor Principal, projectID, recordID string) (RecordNodeFlow, error) {
	flow, err := workitemfixture.NewNativeNodeFixture(WorkItemServiceForTest(s)).RecordNodeFlow(ctx, WorkItemActorForTest(actor), projectID, recordID)
	if err != nil {
		return RecordNodeFlow{}, mapWorkItemTestError(err)
	}
	return flow, nil
}

func (s *Store) ActOnRecordNode(ctx context.Context, actor Principal, projectID, recordID, nodeID string, input RecordNodeActionInput) (RecordNodeFlow, error) {
	if actor.IsApplication() && actor.MemberID != "" {
		return RecordNodeFlow{}, invalidApplicationToken()
	}
	flow, err := workitemfixture.NewNativeNodeFixture(WorkItemServiceForTest(s)).ActOnRecordNode(s.withNotificationWriter(ctx), WorkItemActorForTest(actor), projectID, recordID, nodeID, input)
	if err != nil {
		return RecordNodeFlow{}, mapWorkItemTestError(err)
	}
	return flow, nil
}
