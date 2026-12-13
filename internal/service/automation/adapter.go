package automation

import (
	"context"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	automationbiz "github.com/AsterLabsHQ/aster-server/internal/biz/automation"
	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
)

// NewService adapts the automation domain to authenticated HTTP requests.
func NewService(repo automationbiz.Repo) Service {
	return automationHTTPService{repo: repo}
}

type automationHTTPService struct {
	repo automationbiz.Repo
}

func automationHTTPActor(subject authz.Subject, requestID string) automationmodel.Actor {
	return automationmodel.Actor{TenantID: subject.TenantID(), MemberID: subject.MemberID(), RequestID: requestID}
}

func (s automationHTTPService) ListProjectAutomationTemplates(ctx context.Context, subject authz.Subject, requestID string, projectID string) (automationmodel.ProjectAutomationTemplateCatalog, error) {
	return s.repo.ListProjectAutomationTemplates(ctx, automationHTTPActor(subject, requestID), projectID)
}

func (s automationHTTPService) ListProjectAutomationExecutors(ctx context.Context, subject authz.Subject, requestID string, projectID string) ([]automationmodel.ProjectAutomationExecutor, error) {
	return s.repo.ListProjectAutomationExecutors(ctx, automationHTTPActor(subject, requestID), projectID)
}

func (s automationHTTPService) ActivateProjectAutomationTemplate(ctx context.Context, subject authz.Subject, requestID string, projectID, presetID string, input automationmodel.ActivateProjectAutomationTemplateInput) (automationmodel.AutomationRule, error) {
	return s.repo.ActivateProjectAutomationTemplate(ctx, automationHTTPActor(subject, requestID), projectID, presetID, input)
}

func (s automationHTTPService) ListAutomationRules(ctx context.Context, subject authz.Subject, requestID string, projectID string) ([]automationmodel.AutomationRule, error) {
	return s.repo.ListAutomationRules(ctx, automationHTTPActor(subject, requestID), projectID)
}

func (s automationHTTPService) GetAutomationRule(ctx context.Context, subject authz.Subject, requestID string, projectID, ruleID string) (automationmodel.AutomationRule, error) {
	return s.repo.GetAutomationRule(ctx, automationHTTPActor(subject, requestID), projectID, ruleID)
}

func (s automationHTTPService) GetAutomationRuleRevision(ctx context.Context, subject authz.Subject, requestID string, projectID, ruleID string, revision int64) (automationmodel.AutomationRule, error) {
	return s.repo.GetAutomationRuleRevision(ctx, automationHTTPActor(subject, requestID), projectID, ruleID, revision)
}

func (s automationHTTPService) PutAutomationRule(ctx context.Context, subject authz.Subject, requestID string, projectID, ruleID string, input automationmodel.AutomationRuleInput) (automationmodel.AutomationRule, error) {
	return s.repo.PutAutomationRule(ctx, automationHTTPActor(subject, requestID), projectID, ruleID, input)
}

func (s automationHTTPService) DeleteAutomationRule(ctx context.Context, subject authz.Subject, requestID string, projectID, ruleID string, expectedRevision int64) error {
	return s.repo.DeleteAutomationRule(ctx, automationHTTPActor(subject, requestID), projectID, ruleID, expectedRevision)
}

func (s automationHTTPService) PauseAutomationRule(ctx context.Context, subject authz.Subject, requestID string, projectID, ruleID string, expectedRevision int64) (automationmodel.AutomationRule, error) {
	return s.repo.PauseAutomationRule(ctx, automationHTTPActor(subject, requestID), projectID, ruleID, expectedRevision)
}

func (s automationHTTPService) PreviewAutomationRule(ctx context.Context, subject authz.Subject, requestID string, projectID, ruleID string, input automationmodel.AutomationPreviewInput) (automationmodel.AutomationPreview, error) {
	return s.repo.PreviewAutomationRule(ctx, automationHTTPActor(subject, requestID), projectID, ruleID, input)
}

func (s automationHTTPService) ListAutomationRuns(ctx context.Context, subject authz.Subject, requestID string, projectID, ruleID string, input automationmodel.RecordPageQuery) (automationmodel.AutomationRunPage, error) {
	return s.repo.ListAutomationRuns(ctx, automationHTTPActor(subject, requestID), projectID, ruleID, input)
}

func (s automationHTTPService) PreviewAutomationCollection(ctx context.Context, subject authz.Subject, requestID string, projectID, ruleID string, expectedRevision *int64) (automationmodel.AutomationCollectionPreview, error) {
	return s.repo.PreviewAutomationCollection(ctx, automationHTTPActor(subject, requestID), projectID, ruleID, expectedRevision)
}

func (s automationHTTPService) ListAutomationCollectionBatches(ctx context.Context, subject authz.Subject, requestID string, projectID, ruleID string, input automationmodel.RecordPageQuery) (automationmodel.AutomationCollectionBatchPage, error) {
	return s.repo.ListAutomationCollectionBatches(ctx, automationHTTPActor(subject, requestID), projectID, ruleID, input)
}
