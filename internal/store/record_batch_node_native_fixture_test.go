package store

import (
	"context"

	"ones.local/backend/internal/testworld/workitemfixture"
)

func (s *Store) PreviewNativeRecordBatchNodeActions(ctx context.Context, actor Principal, projectID string, input workitemfixture.RecordBatchNodeActionInput) (workitemfixture.RecordBatchUpdatePreview, error) {
	preview, err := workitemfixture.NewNativeNodeFixture(WorkItemServiceForTest(s)).PreviewNativeBatchNodeActions(ctx, WorkItemActorForTest(actor), projectID, input)
	if err != nil {
		return workitemfixture.RecordBatchUpdatePreview{}, mapWorkItemTestError(err)
	}
	return preview, nil
}

func (s *Store) ApplyNativeRecordBatchNodeActions(ctx context.Context, actor Principal, projectID string, input workitemfixture.RecordBatchNodeActionInput) error {
	return mapWorkItemTestError(workitemfixture.NewNativeNodeFixture(WorkItemServiceForTest(s)).ApplyNativeBatchNodeActions(s.withNotificationWriter(ctx), WorkItemActorForTest(actor), projectID, input))
}
