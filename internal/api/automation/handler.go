// Package automation serves project automation management and preview HTTP routes.
package automation

import (
	"context"
	"errors"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/automationkit"
)

// Service is the automation surface exposed to HTTP.
type Service interface {
	ListProjectAutomationTemplates(ctx context.Context, subject authz.Subject, requestID string, projectID string) (automationkit.ProjectAutomationTemplateCatalog, error)
	ListProjectAutomationExecutors(ctx context.Context, subject authz.Subject, requestID string, projectID string) ([]automationkit.ProjectAutomationExecutor, error)
	ActivateProjectAutomationTemplate(ctx context.Context, subject authz.Subject, requestID string, projectID, presetID string, input automationkit.ActivateProjectAutomationTemplateInput) (automationkit.AutomationRule, error)
	ListAutomationRules(ctx context.Context, subject authz.Subject, requestID string, projectID string) ([]automationkit.AutomationRule, error)
	GetAutomationRule(ctx context.Context, subject authz.Subject, requestID string, projectID, ruleID string) (automationkit.AutomationRule, error)
	GetAutomationRuleRevision(ctx context.Context, subject authz.Subject, requestID string, projectID, ruleID string, revision int64) (automationkit.AutomationRule, error)
	PutAutomationRule(ctx context.Context, subject authz.Subject, requestID string, projectID, ruleID string, input automationkit.AutomationRuleInput) (automationkit.AutomationRule, error)
	DeleteAutomationRule(ctx context.Context, subject authz.Subject, requestID string, projectID, ruleID string, expectedRevision int64) error
	PauseAutomationRule(ctx context.Context, subject authz.Subject, requestID string, projectID, ruleID string, expectedRevision int64) (automationkit.AutomationRule, error)
	PreviewAutomationRule(ctx context.Context, subject authz.Subject, requestID string, projectID, ruleID string, input automationkit.AutomationPreviewInput) (automationkit.AutomationPreview, error)
	ListAutomationRuns(ctx context.Context, subject authz.Subject, requestID string, projectID, ruleID string, input automationkit.RecordPageQuery) (automationkit.AutomationRunPage, error)
	PreviewAutomationCollection(ctx context.Context, subject authz.Subject, requestID string, projectID, ruleID string, expectedRevision *int64) (automationkit.AutomationCollectionPreview, error)
	ListAutomationCollectionBatches(ctx context.Context, subject authz.Subject, requestID string, projectID, ruleID string, input automationkit.RecordPageQuery) (automationkit.AutomationCollectionBatchPage, error)
}

// Hooks share strict request decoding and error responses with the HTTP composition root.
type Hooks struct {
	ReadJSON           func(kratoshttp.Context, any, func([]byte) error) bool
	ReadRuleJSON       func(kratoshttp.Context, any, func([]byte) error) bool
	ReadPage           func(kratoshttp.Context) (automationkit.RecordPageQuery, bool)
	ReadDeleteRevision func(kratoshttp.Context, string) (int64, bool)
	ValidateObject     func([]byte) error
	WriteError         func(kratoshttp.Context, int, string, string) error
	HandleError        func(kratoshttp.Context, string, error) error
}

type Handler struct {
	service   Service
	hooks     Hooks
	authoring AuthoringValidation
}

func NewHandler(service Service, hooks Hooks, authoring AuthoringValidation) *Handler {
	return &Handler{service: service, hooks: hooks, authoring: authoring}
}

type Route struct {
	Entry   authz.HTTPEntry
	Handler func(kratoshttp.Context, authz.Subject, string) error
}

func (h *Handler) memberRoute(method, path string, handler func(kratoshttp.Context, authz.Subject, string) error) Route {
	return Route{
		Entry: authz.HTTPEntry{Method: method, Path: path, Credentials: authz.MemberCredentials},
		Handler: func(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
			if h.service == nil {
				return h.hooks.HandleError(ctx, requestID, errors.New("automation service not configured"))
			}
			return handler(ctx, subject, requestID)
		},
	}
}

func (h *Handler) CatalogRoutes() []Route {
	return []Route{
		h.memberRoute(http.MethodGet, "/open/v1/projects/{projectId}/automation-templates", h.listProjectAutomationTemplates),
		h.memberRoute(http.MethodGet, "/open/v1/projects/{projectId}/automation-executors", h.listProjectAutomationExecutors),
		h.memberRoute(http.MethodPost, "/open/v1/projects/{projectId}/automation-templates/{presetId}:activate", h.activateProjectAutomationTemplate),
		h.memberRoute(http.MethodGet, "/open/v1/projects/{projectId}/automation-rules", h.listAutomationRules),
	}
}

func (h *Handler) RuleRoutes() []Route {
	return []Route{
		h.memberRoute(http.MethodGet, "/open/v1/projects/{projectId}/automation-rules/{ruleId}", h.getAutomationRule),
		h.memberRoute(http.MethodGet, "/open/v1/projects/{projectId}/automation-rules/{ruleId}/revisions/{revision}", h.getAutomationRuleRevision),
		h.memberRoute(http.MethodPut, "/open/v1/projects/{projectId}/automation-rules/{ruleId}", h.putAutomationRule),
		h.memberRoute(http.MethodDelete, "/open/v1/projects/{projectId}/automation-rules/{ruleId}", h.deleteAutomationRule),
		h.memberRoute(http.MethodPost, "/open/v1/projects/{projectId}/automation-rules/{ruleId}:pause", h.pauseAutomationRule),
		h.memberRoute(http.MethodPost, "/open/v1/projects/{projectId}/automation-rules/{ruleId}:preview", h.previewAutomationRule),
		h.memberRoute(http.MethodGet, "/open/v1/projects/{projectId}/automation-rules/{ruleId}/runs", h.listAutomationRuns),
		h.memberRoute(http.MethodGet, "/open/v1/projects/{projectId}/automation-rules/{ruleId}/collection-preview", h.previewAutomationCollection),
		h.memberRoute(http.MethodGet, "/open/v1/projects/{projectId}/automation-rules/{ruleId}/collection-batches", h.listAutomationCollectionBatches),
	}
}
