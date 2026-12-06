package store

import (
	"context"

	"ones.local/backend/internal/automationkit"
)

type AutomationPreviewInput = automationkit.AutomationPreviewInput
type AutomationPreview = automationkit.AutomationPreview
type AutomationRun = automationkit.AutomationRun
type AutomationRunPage = automationkit.AutomationRunPage

func (s *Store) PreviewAutomationRule(ctx context.Context, actor Principal, projectID, ruleID string, input AutomationPreviewInput) (AutomationPreview, error) {
	if s.automationManagement == nil {
		return AutomationPreview{}, errMissingAutomationManagement
	}
	return s.automationManagement.PreviewAutomationRule(ctx, automationManagementActor(actor), projectID, ruleID, input)
}

func (s *Store) ListAutomationRuns(ctx context.Context, actor Principal, projectID, ruleID string, input RecordPageQuery) (AutomationRunPage, error) {
	if s.automationManagement == nil {
		return AutomationRunPage{}, errMissingAutomationManagement
	}
	return s.automationManagement.ListAutomationRuns(ctx, automationManagementActor(actor), projectID, ruleID, automationkit.RecordPageQuery(input))
}
