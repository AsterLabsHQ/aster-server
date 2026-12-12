package api

import (
	"context"

	automationapi "ones.local/backend/internal/api/automation"
	viewsapi "ones.local/backend/internal/api/views"
	"ones.local/backend/internal/contracts/automationcontract"
	"ones.local/backend/internal/contracts/notificationcontract"
	domain "ones.local/backend/internal/domain/automation"
	"ones.local/backend/internal/kernel/authz"
	"ones.local/backend/internal/kernel/configengine"
)

func automationAuthoringValidation() automationapi.AuthoringValidation {
	return automationapi.AuthoringValidation{
		ValidateObjectProperties: validateObjectProperties,
		ValidateObjectMembers:    validateObjectMembers,
		ValidateFieldAssignments: validateFieldAssignmentsJSON,
		ValidateIdentifierList:   validatePlanningIdentifierList,
		DecodeMetricChartRef:     viewsapi.DecodeMetricChartRefJSON,
		ValidateRecipients:       configengine.ValidateAutomationNotificationRecipients,
		ValidateNotificationTemplate: func(template *notificationcontract.NotificationTemplate) error {
			return configengine.ValidateNotificationTemplate(template.Normalized(), nil, false)
		},
	}
}

// AutomationHTTPService adapts the automation domain to authenticated HTTP requests.
func AutomationHTTPService(service *domain.Service) automationapi.Service {
	return automationHTTPService{service: service}
}

type automationHTTPService struct {
	service *domain.Service
}

func automationHTTPActor(subject authz.Subject, requestID string) automationcontract.Actor {
	return automationcontract.Actor{TenantID: subject.TenantID(), MemberID: subject.MemberID(), RequestID: requestID}
}

func (s automationHTTPService) ListProjectAutomationTemplates(ctx context.Context, subject authz.Subject, requestID string, projectID string) (automationcontract.ProjectAutomationTemplateCatalog, error) {
	return s.service.ListProjectAutomationTemplates(ctx, automationHTTPActor(subject, requestID), projectID)
}

func (s automationHTTPService) ListProjectAutomationExecutors(ctx context.Context, subject authz.Subject, requestID string, projectID string) ([]automationcontract.ProjectAutomationExecutor, error) {
	return s.service.ListProjectAutomationExecutors(ctx, automationHTTPActor(subject, requestID), projectID)
}

func (s automationHTTPService) ActivateProjectAutomationTemplate(ctx context.Context, subject authz.Subject, requestID string, projectID, presetID string, input automationcontract.ActivateProjectAutomationTemplateInput) (automationcontract.AutomationRule, error) {
	return s.service.ActivateProjectAutomationTemplate(ctx, automationHTTPActor(subject, requestID), projectID, presetID, input)
}

func (s automationHTTPService) ListAutomationRules(ctx context.Context, subject authz.Subject, requestID string, projectID string) ([]automationcontract.AutomationRule, error) {
	return s.service.ListAutomationRules(ctx, automationHTTPActor(subject, requestID), projectID)
}

func (s automationHTTPService) GetAutomationRule(ctx context.Context, subject authz.Subject, requestID string, projectID, ruleID string) (automationcontract.AutomationRule, error) {
	return s.service.GetAutomationRule(ctx, automationHTTPActor(subject, requestID), projectID, ruleID)
}

func (s automationHTTPService) GetAutomationRuleRevision(ctx context.Context, subject authz.Subject, requestID string, projectID, ruleID string, revision int64) (automationcontract.AutomationRule, error) {
	return s.service.GetAutomationRuleRevision(ctx, automationHTTPActor(subject, requestID), projectID, ruleID, revision)
}

func (s automationHTTPService) PutAutomationRule(ctx context.Context, subject authz.Subject, requestID string, projectID, ruleID string, input automationcontract.AutomationRuleInput) (automationcontract.AutomationRule, error) {
	return s.service.PutAutomationRule(ctx, automationHTTPActor(subject, requestID), projectID, ruleID, input)
}

func (s automationHTTPService) DeleteAutomationRule(ctx context.Context, subject authz.Subject, requestID string, projectID, ruleID string, expectedRevision int64) error {
	return s.service.DeleteAutomationRule(ctx, automationHTTPActor(subject, requestID), projectID, ruleID, expectedRevision)
}

func (s automationHTTPService) PauseAutomationRule(ctx context.Context, subject authz.Subject, requestID string, projectID, ruleID string, expectedRevision int64) (automationcontract.AutomationRule, error) {
	return s.service.PauseAutomationRule(ctx, automationHTTPActor(subject, requestID), projectID, ruleID, expectedRevision)
}

func (s automationHTTPService) PreviewAutomationRule(ctx context.Context, subject authz.Subject, requestID string, projectID, ruleID string, input automationcontract.AutomationPreviewInput) (automationcontract.AutomationPreview, error) {
	return s.service.PreviewAutomationRule(ctx, automationHTTPActor(subject, requestID), projectID, ruleID, input)
}

func (s automationHTTPService) ListAutomationRuns(ctx context.Context, subject authz.Subject, requestID string, projectID, ruleID string, input automationcontract.RecordPageQuery) (automationcontract.AutomationRunPage, error) {
	return s.service.ListAutomationRuns(ctx, automationHTTPActor(subject, requestID), projectID, ruleID, input)
}

func (s automationHTTPService) PreviewAutomationCollection(ctx context.Context, subject authz.Subject, requestID string, projectID, ruleID string, expectedRevision *int64) (automationcontract.AutomationCollectionPreview, error) {
	return s.service.PreviewAutomationCollection(ctx, automationHTTPActor(subject, requestID), projectID, ruleID, expectedRevision)
}

func (s automationHTTPService) ListAutomationCollectionBatches(ctx context.Context, subject authz.Subject, requestID string, projectID, ruleID string, input automationcontract.RecordPageQuery) (automationcontract.AutomationCollectionBatchPage, error) {
	return s.service.ListAutomationCollectionBatches(ctx, automationHTTPActor(subject, requestID), projectID, ruleID, input)
}
