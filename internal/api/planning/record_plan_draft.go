package planning

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"ones.local/backend/internal/contracts/planningcontract"
	domainplanning "ones.local/backend/internal/domain/planning"
	"ones.local/backend/internal/kernel/authz"
)

// RecordPlanDraftStore is the narrow domain interface for shared plan draft routes.
type RecordPlanDraftStore interface {
	RecordPlanDraft(ctx context.Context, actor planningcontract.Actor, projectID, recordID string) (domainplanning.RecordPlanDraft, error)
	SaveRecordPlanDraft(ctx context.Context, actor planningcontract.Actor, projectID, recordID string, input domainplanning.SaveRecordPlanDraftInput) (domainplanning.RecordPlanDraft, error)
	ResetRecordPlanDraft(ctx context.Context, actor planningcontract.Actor, projectID, recordID string, input domainplanning.ResetRecordPlanDraftInput) (domainplanning.RecordPlanDraft, error)
	PreviewRecordPlanDraft(ctx context.Context, actor planningcontract.Actor, projectID, recordID string, input domainplanning.PreviewRecordPlanDraftInput) (domainplanning.RecordPlanDraftPreview, error)
	PublishRecordPlanDraft(ctx context.Context, actor planningcontract.Actor, projectID, recordID string, input domainplanning.PublishRecordPlanDraftInput) (domainplanning.RecordPlanDraftPublishResult, error)
}

// RecordPlanDraftRoutes returns the 5 shared plan draft routes in exact router registration order.
func (h *Handler) RecordPlanDraftRoutes() []ActorRoute {
	workItemsRead := []string{scopeWorkItemsRead}
	workItemsReadWrite := []string{scopeWorkItemsRead, scopeWorkItemsWrite}
	return []ActorRoute{
		{
			Entry: authz.HTTPEntry{
				Method:            http.MethodGet,
				Path:              "/open/v1/projects/{projectId}/records/{recordId}/plan/draft",
				Credentials:       authz.MemberOrInstallationCredentials,
				ApplicationScopes: [][]string{workItemsRead},
			},
			Handler: h.recordPlanDraft,
		},
		{
			Entry: authz.HTTPEntry{
				Method:            http.MethodPatch,
				Path:              "/open/v1/projects/{projectId}/records/{recordId}/plan/draft",
				Credentials:       authz.MemberOrInstallationCredentials,
				ApplicationScopes: [][]string{workItemsReadWrite},
			},
			Handler: h.saveRecordPlanDraft,
		},
		{
			Entry: authz.HTTPEntry{
				Method:            http.MethodPost,
				Path:              "/open/v1/projects/{projectId}/records/{recordId}/plan/draft:reset",
				Credentials:       authz.MemberOrInstallationCredentials,
				ApplicationScopes: [][]string{workItemsReadWrite},
			},
			Handler: h.resetRecordPlanDraft,
		},
		{
			Entry: authz.HTTPEntry{
				Method:            http.MethodPost,
				Path:              "/open/v1/projects/{projectId}/records/{recordId}/plan/draft:preview",
				Credentials:       authz.MemberOrInstallationCredentials,
				ApplicationScopes: [][]string{workItemsReadWrite},
			},
			Handler: h.previewRecordPlanDraft,
		},
		{
			Entry: authz.HTTPEntry{
				Method:            http.MethodPost,
				Path:              "/open/v1/projects/{projectId}/records/{recordId}/plan/draft:publish",
				Credentials:       authz.MemberOrInstallationCredentials,
				ApplicationScopes: [][]string{workItemsReadWrite},
			},
			Handler: h.publishRecordPlanDraft,
		},
	}
}

func (h *Handler) recordPlanDraft(ctx kratoshttp.Context, actor planningcontract.Actor) error {
	projectID, recordID := ctx.Vars().Get("projectId"), ctx.Vars().Get("recordId")
	if !validIdentifier(projectID) || !validIdentifier(recordID) {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project or work item identifier", nil)
	}
	if ctx.Request().URL.RawQuery != "" {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_query", "plan draft takes no query parameters", nil)
	}
	if h.planDraft == nil {
		return h.handleError(ctx, actor.RequestID, errors.New("record plan draft service not configured"))
	}
	draft, err := h.planDraft.RecordPlanDraft(ctx, actor, projectID, recordID)
	if err != nil {
		return h.handleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, draft)
}

func recordPlanDraftCommand[Input, Result any](h *Handler, ctx kratoshttp.Context, actor planningcontract.Actor,
	validator func([]byte) error, operation func(context.Context, planningcontract.Actor, string, string, Input) (Result, error)) error {
	projectID, recordID := ctx.Vars().Get("projectId"), ctx.Vars().Get("recordId")
	if !validIdentifier(projectID) || !validIdentifier(recordID) {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project or work item identifier", nil)
	}
	var input Input
	if !h.readJSONWithValidator(ctx, maxRecordValueJSONBody, validator, &input) {
		return nil
	}
	if h.planDraft == nil {
		return h.handleError(ctx, actor.RequestID, errors.New("record plan draft service not configured"))
	}
	result, err := operation(ctx, actor, projectID, recordID, input)
	if err != nil {
		return h.handleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) saveRecordPlanDraft(ctx kratoshttp.Context, actor planningcontract.Actor) error {
	if h.planDraft == nil {
		return h.handleError(ctx, actor.RequestID, errors.New("record plan draft service not configured"))
	}
	return recordPlanDraftCommand(h, ctx, actor, validateSaveRecordPlanDraftJSON, h.planDraft.SaveRecordPlanDraft)
}

func (h *Handler) resetRecordPlanDraft(ctx kratoshttp.Context, actor planningcontract.Actor) error {
	if h.planDraft == nil {
		return h.handleError(ctx, actor.RequestID, errors.New("record plan draft service not configured"))
	}
	return recordPlanDraftCommand(h, ctx, actor, func(raw []byte) error {
		_, err := recordPlanDraftJSON(raw)
		return err
	}, h.planDraft.ResetRecordPlanDraft)
}

func (h *Handler) previewRecordPlanDraft(ctx kratoshttp.Context, actor planningcontract.Actor) error {
	if h.planDraft == nil {
		return h.handleError(ctx, actor.RequestID, errors.New("record plan draft service not configured"))
	}
	return recordPlanDraftCommand(h, ctx, actor, func(raw []byte) error {
		return validateRecordPlanDraftReviewJSON(raw, false)
	}, h.planDraft.PreviewRecordPlanDraft)
}

func (h *Handler) publishRecordPlanDraft(ctx kratoshttp.Context, actor planningcontract.Actor) error {
	if h.planDraft == nil {
		return h.handleError(ctx, actor.RequestID, errors.New("record plan draft service not configured"))
	}
	return recordPlanDraftCommand(h, ctx, actor, func(raw []byte) error {
		return validateRecordPlanDraftReviewJSON(raw, true)
	}, h.planDraft.PublishRecordPlanDraft)
}

func validRecordPlanPreviewHash(value string) bool {
	decoded, err := hex.DecodeString(value)
	return err == nil && len(decoded) == sha256.Size && hex.EncodeToString(decoded) == value
}

func recordPlanDraftJSON(raw []byte, properties ...string) (map[string]json.RawMessage, error) {
	if err := validateObjectProperties(raw, append([]string{"revision"}, properties...)...); err != nil {
		return nil, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, err
	}
	var revision string
	if json.Unmarshal(fields["revision"], &revision) != nil || !validRecordPlanPreviewHash(revision) {
		return nil, errors.New("a draft revision is required")
	}
	return fields, nil
}

func validateSaveRecordPlanDraftJSON(raw []byte) error {
	fields, err := recordPlanDraftJSON(raw, "changes")
	if err != nil {
		return err
	}
	return ValidateRecordPlanArray(fields["changes"], 551, func(raw json.RawMessage) error {
		if err := validateObjectProperties(raw, "rowId", "dates", "estimate", "plannedDuration", "assignees", "dependencies", "deliverables", "revert"); err != nil {
			return err
		}
		return validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
			switch name {
			case "dates":
				return validateObjectProperties(value, "startDate", "dueDate")
			case "estimate":
				return validateObjectProperties(value, "minutes")
			case "plannedDuration":
				return validateObjectProperties(value, "workdays")
			case "dependencies":
				return ValidateRecordPlanArray(value, 100, func(entry json.RawMessage) error {
					return ValidatePlanDependencyJSON(entry, ValidPlanActivityID)
				})
			case "deliverables":
				return validatePlanDraftDeliverablesJSON(value)
			}
			return nil
		})
	})
}

func validatePlanDraftDeliverablesJSON(raw json.RawMessage) error {
	if err := validateObjectProperties(raw, "fields", "links"); err != nil {
		return err
	}
	return validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		if name == "links" {
			return ValidateRecordPlanArray(value, 40, func(entry json.RawMessage) error {
				return validateObjectProperties(entry, "relationId", "direction", "targetIds")
			})
		}
		var fields map[string]json.RawMessage
		if json.Unmarshal(value, &fields) != nil || fields == nil || len(fields) > 40 {
			return errors.New("deliverable fields require a bounded field map")
		}
		nullable := make([]string, 0, len(fields))
		for id := range fields {
			if !validIdentifier(id) {
				return errors.New("invalid deliverable field identifier")
			}
			nullable = append(nullable, id)
		}
		return validateObjectMembers(value, false, nil, nullable...)
	})
}

func validateRecordPlanDraftReviewJSON(raw []byte, publishing bool) error {
	allowed := []string{"direction"}
	if publishing {
		allowed = append(allowed, "previewHash", "createBaseline")
	}
	fields, err := recordPlanDraftJSON(raw, allowed...)
	if err != nil {
		return err
	}
	if value, present := fields["direction"]; present {
		var direction string
		if json.Unmarshal(value, &direction) != nil || (direction != "forward" && direction != "backward") {
			return errors.New("draft preview direction must be forward or backward")
		}
	}
	if publishing {
		var hash string
		if json.Unmarshal(fields["previewHash"], &hash) != nil || !validRecordPlanPreviewHash(hash) {
			return errors.New("a valid draft preview hash is required")
		}
		if value, present := fields["createBaseline"]; present {
			if err := ValidateCreatePlanBaselineJSON(value); err != nil {
				return err
			}
		}
	}
	return nil
}
