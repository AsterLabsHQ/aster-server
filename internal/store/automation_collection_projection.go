package store

import (
	"context"

	"ones.local/backend/internal/automationkit"
)

type AutomationCollectionSample = automationkit.AutomationCollectionSample
type AutomationCollectionPreview = automationkit.AutomationCollectionPreview
type AutomationCollectionBatch = automationkit.AutomationCollectionBatch
type AutomationCollectionBatchPage = automationkit.AutomationCollectionBatchPage

func (s *Store) PreviewAutomationCollection(ctx context.Context, actor Principal, projectID, ruleID string, expectedRevision *int64) (AutomationCollectionPreview, error) {
	if s.automationManagement == nil {
		return AutomationCollectionPreview{}, errMissingAutomationManagement
	}
	return s.automationManagement.PreviewAutomationCollection(ctx, automationManagementActor(actor), projectID, ruleID, expectedRevision)
}

func (s *Store) ListAutomationCollectionBatches(ctx context.Context, actor Principal, projectID, ruleID string, input RecordPageQuery) (AutomationCollectionBatchPage, error) {
	if s.automationManagement == nil {
		return AutomationCollectionBatchPage{}, errMissingAutomationManagement
	}
	return s.automationManagement.ListAutomationCollectionBatches(ctx, automationManagementActor(actor), projectID, ruleID, automationkit.RecordPageQuery(input))
}
