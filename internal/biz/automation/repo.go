package automation

import (
	"context"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
)

// Repo defines the project automation operations.
type Repo interface {
	ListProjectAutomationTemplates(ctx context.Context, actor automationmodel.Actor, projectID string) (ProjectAutomationTemplateCatalog, error)
	ListProjectAutomationExecutors(ctx context.Context, actor automationmodel.Actor, projectID string) ([]ProjectAutomationExecutor, error)
	ActivateProjectAutomationTemplate(ctx context.Context, actor automationmodel.Actor, projectID, presetID string, input ActivateProjectAutomationTemplateInput) (AutomationRule, error)
	ListAutomationRules(ctx context.Context, actor automationmodel.Actor, projectID string) ([]AutomationRule, error)
	GetAutomationRule(ctx context.Context, actor automationmodel.Actor, projectID, ruleID string) (AutomationRule, error)
	GetAutomationRuleRevision(ctx context.Context, actor automationmodel.Actor, projectID, ruleID string, revision int64) (AutomationRule, error)
	PutAutomationRule(ctx context.Context, actor automationmodel.Actor, projectID, ruleID string, input AutomationRuleInput) (AutomationRule, error)
	DeleteAutomationRule(ctx context.Context, actor automationmodel.Actor, projectID, ruleID string, expectedRevision int64) error
	PauseAutomationRule(ctx context.Context, actor automationmodel.Actor, projectID, ruleID string, expectedRevision int64) (AutomationRule, error)
	PreviewAutomationRule(ctx context.Context, actor automationmodel.Actor, projectID, ruleID string, input AutomationPreviewInput) (AutomationPreview, error)
	ListAutomationRuns(ctx context.Context, actor automationmodel.Actor, projectID, ruleID string, input automationmodel.RecordPageQuery) (AutomationRunPage, error)
	PreviewAutomationCollection(ctx context.Context, actor automationmodel.Actor, projectID, ruleID string,
		expectedRevision *int64) (AutomationCollectionPreview, error)
	ListAutomationCollectionBatches(ctx context.Context, actor automationmodel.Actor, projectID, ruleID string,
		input automationmodel.RecordPageQuery) (AutomationCollectionBatchPage, error)
}
