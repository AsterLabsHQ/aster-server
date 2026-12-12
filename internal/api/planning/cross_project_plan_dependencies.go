package planning

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"ones.local/backend/internal/contracts/planningcontract"
	domainplanning "ones.local/backend/internal/domain/planning"
	"ones.local/backend/internal/kernel/authz"
)

// CrossProjectPlanStore is the narrow domain interface for cross-project plan
// dependency, date-rule, preset, and pending-rule routes.
type CrossProjectPlanStore interface {
	ListCrossProjectPlanDependencies(ctx context.Context, actor planningcontract.Actor, projectID, rootID string, input domainplanning.CrossProjectPlanDependencyQuery) (domainplanning.CrossProjectPlanDependencyPage, error)
	UpdateCrossProjectPlanDependency(ctx context.Context, actor planningcontract.Actor, projectID, rootID string, input domainplanning.UpdateCrossProjectPlanDependencyInput) (domainplanning.RecordPlanActivityDependencyResult, error)
	ListCrossProjectPlanDateRules(ctx context.Context, actor planningcontract.Actor, projectID, rootID string, input domainplanning.CrossProjectPlanDateRuleQuery) (domainplanning.CrossProjectPlanDateRulePage, error)
	UpdateCrossProjectPlanDateRule(ctx context.Context, actor planningcontract.Actor, projectID, rootID string, input domainplanning.UpdateCrossProjectPlanDateRuleInput) (domainplanning.RecordPlanActivityDependencyResult, error)
	ApplyRecordPlanCrossProjectDateRulePresets(ctx context.Context, actor planningcontract.Actor, projectID, rootID string, input domainplanning.ApplyRecordPlanCrossProjectDateRulePresetsInput) (domainplanning.RecordPlanCrossProjectDateRulePresetsResult, error)
	ApplyRecordPlanPendingDateRules(ctx context.Context, actor planningcontract.Actor, projectID, recordID string, revision domainplanning.PendingDateRuleRevision) error
}

// CrossProjectPlanRoutes returns the 6 cross-project dependency and date-rule
// routes in exact router registration order.
func (h *Handler) CrossProjectPlanRoutes() []ActorRoute {
	workItemsRead := []string{scopeWorkItemsRead}
	workItemsReadWrite := []string{scopeWorkItemsRead, scopeWorkItemsWrite}
	return []ActorRoute{
		{
			Entry: authz.HTTPEntry{
				Method:            http.MethodGet,
				Path:              "/open/v1/projects/{projectId}/records/{recordId}/plan/cross-project-dependencies",
				Credentials:       authz.MemberOrInstallationCredentials,
				ApplicationScopes: [][]string{workItemsRead},
			},
			Handler: h.listCrossProjectPlanDependencies,
		},
		{
			Entry: authz.HTTPEntry{
				Method:            http.MethodPatch,
				Path:              "/open/v1/projects/{projectId}/records/{recordId}/plan/cross-project-dependencies",
				Credentials:       authz.MemberOrInstallationCredentials,
				ApplicationScopes: [][]string{workItemsReadWrite},
			},
			Handler: h.updateCrossProjectPlanDependency,
		},
		{
			Entry: authz.HTTPEntry{
				Method:            http.MethodGet,
				Path:              "/open/v1/projects/{projectId}/records/{recordId}/plan/cross-project-date-rules",
				Credentials:       authz.MemberOrInstallationCredentials,
				ApplicationScopes: [][]string{workItemsRead},
			},
			Handler: h.listCrossProjectPlanDateRules,
		},
		{
			Entry: authz.HTTPEntry{
				Method:            http.MethodPatch,
				Path:              "/open/v1/projects/{projectId}/records/{recordId}/plan/cross-project-date-rules",
				Credentials:       authz.MemberOrInstallationCredentials,
				ApplicationScopes: [][]string{workItemsReadWrite},
			},
			Handler: h.updateCrossProjectPlanDateRule,
		},
		{
			Entry: authz.HTTPEntry{
				Method:            http.MethodPost,
				Path:              "/open/v1/projects/{projectId}/records/{recordId}/plan/cross-project-date-rules:apply-presets",
				Credentials:       authz.MemberOrInstallationCredentials,
				ApplicationScopes: [][]string{workItemsReadWrite},
			},
			Handler: h.applyRecordPlanCrossProjectDateRulePresets,
		},
		{
			Entry: authz.HTTPEntry{
				Method:      http.MethodPost,
				Path:        "/open/v1/projects/{projectId}/records/{recordId}/plan/cross-project-date-rules/pending:apply",
				Credentials: authz.MemberCredentials,
			},
			Handler: h.applyRecordPlanPendingDateRules,
		},
	}
}

type crossProjectPageQuery struct {
	Limit  int
	Cursor string
}

func (h *Handler) readCrossProjectPlanPage(ctx kratoshttp.Context) (crossProjectPageQuery, bool) {
	values, err := url.ParseQuery(ctx.Request().URL.RawQuery)
	if err != nil {
		_ = h.writeError(ctx, http.StatusBadRequest, "invalid_query", "supply valid query parameters", nil)
		return crossProjectPageQuery{}, false
	}
	for name := range values {
		if name != "limit" && name != "cursor" {
			_ = h.writeError(ctx, http.StatusBadRequest, "invalid_query", "unknown cross-project plan query parameter", nil)
			return crossProjectPageQuery{}, false
		}
	}
	var page crossProjectPageQuery
	if limits := values["limit"]; len(limits) > 0 {
		if len(limits) > 1 {
			_ = h.writeError(ctx, http.StatusBadRequest, "invalid_limit", "supply at most one limit parameter", nil)
			return crossProjectPageQuery{}, false
		}
		limit, err := strconv.Atoi(limits[0])
		if err != nil || limit < 1 || limit > 100 {
			_ = h.writeError(ctx, http.StatusBadRequest, "invalid_limit", "limit must be between 1 and 100", nil)
			return crossProjectPageQuery{}, false
		}
		page.Limit = limit
	}
	if cursors := values["cursor"]; len(cursors) > 0 {
		if len(cursors) > 1 || cursors[0] == "" || len(cursors[0]) > 512 {
			_ = h.writeError(ctx, http.StatusBadRequest, "invalid_cursor", "supply a valid pagination cursor", nil)
			return crossProjectPageQuery{}, false
		}
		page.Cursor = cursors[0]
	}
	return page, true
}

func (h *Handler) listCrossProjectPlanDependencies(ctx kratoshttp.Context, actor planningcontract.Actor) error {
	vars := ctx.Vars()
	projectID, rootID := vars.Get("projectId"), vars.Get("recordId")
	if !validIdentifier(projectID) || !planningcontract.ValidWorkItemID(rootID) {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project or work item identifier", nil)
	}
	paging, ok := h.readCrossProjectPlanPage(ctx)
	if !ok {
		return nil
	}
	if h.crossProjectPlan == nil {
		return h.handleError(ctx, actor.RequestID, errors.New("cross-project plan service not configured"))
	}
	input := domainplanning.CrossProjectPlanDependencyQuery{Limit: paging.Limit, Cursor: paging.Cursor}
	result, err := h.crossProjectPlan.ListCrossProjectPlanDependencies(ctx, actor, projectID, rootID, input)
	if err != nil {
		return h.handleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) updateCrossProjectPlanDependency(ctx kratoshttp.Context, actor planningcontract.Actor) error {
	vars := ctx.Vars()
	projectID, rootID := vars.Get("projectId"), vars.Get("recordId")
	if !validIdentifier(projectID) || !planningcontract.ValidWorkItemID(rootID) {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project or work item identifier", nil)
	}
	var input domainplanning.UpdateCrossProjectPlanDependencyInput
	if !h.readJSONWithValidator(ctx, maxPlanningJSONBody, validateCrossProjectPlanDependencyJSON, &input) {
		return nil
	}
	if h.crossProjectPlan == nil {
		return h.handleError(ctx, actor.RequestID, errors.New("cross-project plan service not configured"))
	}
	result, err := h.crossProjectPlan.UpdateCrossProjectPlanDependency(ctx, actor, projectID, rootID, input)
	if err != nil {
		return h.handleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func validateCrossProjectPlanDependencyJSON(raw []byte) error {
	if err := validateObjectProperties(raw, "revision", "targetId", "predecessor", "kind", "remove", "scheduleLinked"); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	if err := validateObjectProperties(fields["predecessor"], "projectId", "rootRecordId", "activityId"); err != nil {
		return err
	}
	var input domainplanning.UpdateCrossProjectPlanDependencyInput
	if err := json.Unmarshal(raw, &input); err != nil {
		return err
	}
	peer := input.Predecessor
	if !input.Revision.Valid() || !ValidPlanActivityID(input.TargetID) ||
		!validIdentifier(peer.ProjectID) || !planningcontract.ValidWorkItemID(peer.RootRecordID) || !ValidPlanActivityID(peer.ActivityID) {
		return errors.New("plan endpoint identifiers and target revision are required")
	}
	if input.Remove {
		if _, supplied := fields["kind"]; supplied {
			return errors.New("dependency removal does not take a kind")
		}
		if _, supplied := fields["scheduleLinked"]; supplied {
			return errors.New("dependency removal does not take schedule linkage")
		}
		return nil
	}
	if input.Kind == planningcontract.TaskDependencyFinishToFinish || input.Kind == planningcontract.TaskDependencyFinishToStart {
		return nil
	}
	return errors.New("choose finish to finish or finish to start")
}
