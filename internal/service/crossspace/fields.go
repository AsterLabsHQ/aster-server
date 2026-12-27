package crossspace

import (
	"encoding/json"
	"errors"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	routeauth "github.com/AsterLabsHQ/aster-server/internal/service/route"
)

func (h *Handler) projectCrossSpaceFieldBindings(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
	result, err := h.service.ProjectCrossSpaceFieldBindings(ctx, subject, requestID, ctx.Vars().Get("projectId"))
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) replaceProjectCrossSpaceFieldBindings(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
	input, ok := readJSON[struct {
		ExpectedRevision       *int64                                          `json:"expectedRevision"`
		ExpectedConfigRevision *int64                                          `json:"expectedConfigRevision,omitempty"`
		Bindings               []crossspacemodel.ProjectCrossSpaceFieldBinding `json:"bindings"`
	}](h, ctx, h.hooks.ConfigBodyLimit, h.hooks.Validation.validateProjectCrossSpaceFieldBindingsJSON)
	if !ok {
		return nil
	}
	if input.ExpectedRevision == nil || *input.ExpectedRevision < 0 || input.Bindings == nil ||
		(input.ExpectedConfigRevision != nil && *input.ExpectedConfigRevision < 1) {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_cross_space_field_bindings", "supply valid revisions and a bindings array")
	}
	result, err := h.service.ReplaceProjectCrossSpaceFieldBindings(ctx, subject, requestID, ctx.Vars().Get("projectId"), crossspacemodel.ReplaceProjectCrossSpaceFieldBindingsInput{
		ExpectedRevision: *input.ExpectedRevision, ExpectedConfigRevision: input.ExpectedConfigRevision, Bindings: input.Bindings,
	})
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (v JSONValidation) validateProjectCrossSpaceFieldBindingsJSON(raw []byte) error {
	if err := v.ObjectProperties(raw, "expectedRevision", "expectedConfigRevision", "bindings"); err != nil {
		return err
	}
	return v.ObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		if name == "bindings" {
			return v.validateCrossSpaceFieldBindingRows(value)
		}
		return nil
	})
}

func (v JSONValidation) validateCrossSpaceFieldBindingRows(raw json.RawMessage) error {
	var rows []json.RawMessage
	if err := json.Unmarshal(raw, &rows); err != nil {
		return err
	}
	for _, row := range rows {
		if err := v.ObjectProperties(row, "typeId", "fieldId", "relationId", "candidateScope"); err != nil {
			return err
		}
		hasScope := false
		if err := v.ObjectMembers(row, false, func(name string, value json.RawMessage) error {
			if name != "candidateScope" {
				return nil
			}
			hasScope = true
			return v.validateCrossSpaceScopeClause(value, "byBusinessLine", "bySourceField", "sharedPath")
		}); err != nil {
			return err
		}
		if !hasScope {
			return errors.New("each binding requires candidateScope")
		}
	}
	return nil
}

func (v JSONValidation) validateCrossSpaceScopeClause(raw json.RawMessage, keys ...string) error {
	properties := append([]string{"excludeStatuses", "titleContains", "fieldConditions"}, keys...)
	if err := v.ObjectProperties(raw, properties...); err != nil {
		return err
	}
	return v.ObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		switch name {
		case "fieldConditions", "when":
			return v.validateCrossSpaceFieldArray(value, "fieldId", "kind", "operator", "value")
		case "byBusinessLine":
			return v.validateCrossSpaceScopeBranches(value, "businessLineId")
		case "bySourceField":
			return v.validateCrossSpaceScopeBranches(value, "id", "when")
		case "sharedPath":
			return v.ObjectProperties(value, "sourceRelationId", "targetRelationId")
		}
		return nil
	})
}

func (v JSONValidation) validateCrossSpaceScopeBranches(raw json.RawMessage, keys ...string) error {
	var branches []json.RawMessage
	if err := json.Unmarshal(raw, &branches); err != nil {
		return err
	}
	for _, branch := range branches {
		if err := v.validateCrossSpaceScopeClause(branch, keys...); err != nil {
			return err
		}
	}
	return nil
}

func (v JSONValidation) validateCrossSpaceFieldArray(raw json.RawMessage, keys ...string) error {
	var rows []json.RawMessage
	if err := json.Unmarshal(raw, &rows); err != nil {
		return err
	}
	for _, row := range rows {
		if err := v.ObjectProperties(row, keys...); err != nil {
			return err
		}
	}
	return nil
}

func (v JSONValidation) ValidateCrossSpaceFieldValuesJSON(raw json.RawMessage) error {
	return v.ObjectMembers(raw, false, func(_ string, targets json.RawMessage) error {
		return v.validateCrossSpaceFieldArray(targets, "projectId", "recordId")
	})
}

func (h *Handler) crossSpaceFieldCandidates(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
	query, err := routeauth.Query(ctx)
	if err != nil {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_query", "supply valid query parameters")
	}
	for key, entries := range query {
		if key == "limit" || key == "cursor" || ((key == "search" || key == "workflowId" || key == "sourceTitle" || key == "businessLineId") && len(entries) == 1) {
			continue
		}
		return h.writeError(ctx, http.StatusBadRequest, "invalid_query", "unknown or repeated cross-space field query parameter")
	}
	workflowID := query.Get("workflowId")
	if query.Has("workflowId") && !crossspacemodel.ValidIdentifier(workflowID) {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_workflow_id", "supply a valid workflowId")
	}
	businessLineID := query.Get("businessLineId")
	if query.Has("businessLineId") && !crossspacemodel.ValidIdentifier(businessLineID) {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_business_line", "supply a valid businessLineId")
	}
	paging, ok := h.hooks.ReadPage(ctx, query, 1024)
	if !ok {
		return nil
	}
	return h.readCrossSpaceFieldCandidates(ctx, subject, requestID, crossspacemodel.CrossSpaceFieldCandidateQueryInput{
		Search: query.Get("search"), WorkflowID: workflowID, SourceTitle: query.Get("sourceTitle"),
		BusinessLineID: businessLineID, Limit: paging.Limit, Cursor: paging.Cursor,
	})
}

func (h *Handler) previewCrossSpaceFieldCandidates(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
	if ctx.Request().URL.RawQuery != "" {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_query", "supply preview parameters in the JSON body")
	}
	input, ok := readJSON[struct {
		WorkflowID     *string                                           `json:"workflowId"`
		BusinessLineID *string                                           `json:"businessLineId"`
		SourceTitle    string                                            `json:"sourceTitle"`
		SourceValues   map[string]json.RawMessage                        `json:"sourceValues"`
		SourceLinks    map[string][]crossspacemodel.CrossSpaceFieldValue `json:"sourceLinks"`
		Search         string                                            `json:"search"`
		Limit          *int                                              `json:"limit"`
		Cursor         string                                            `json:"cursor"`
	}](h, ctx, h.hooks.RecordValueBodyLimit, h.hooks.Validation.validateCrossSpaceCandidatePreviewJSON)
	if !ok {
		return nil
	}
	var workflowID, businessLineID string
	if input.WorkflowID != nil {
		workflowID = *input.WorkflowID
		if !crossspacemodel.ValidIdentifier(workflowID) {
			return h.writeError(ctx, http.StatusBadRequest, "invalid_workflow_id", "supply a valid workflowId")
		}
	}
	if input.BusinessLineID != nil {
		businessLineID = *input.BusinessLineID
		if !crossspacemodel.ValidIdentifier(businessLineID) {
			return h.writeError(ctx, http.StatusBadRequest, "invalid_business_line", "supply a valid businessLineId")
		}
	}
	var limit int
	if input.Limit != nil {
		limit = *input.Limit
		if limit < 1 || limit > 100 {
			return h.writeError(ctx, http.StatusBadRequest, "invalid_limit", "limit must be between 1 and 100")
		}
	}
	return h.readCrossSpaceFieldCandidates(ctx, subject, requestID, crossspacemodel.CrossSpaceFieldCandidateQueryInput{
		WorkflowID: workflowID, BusinessLineID: businessLineID, SourceTitle: input.SourceTitle,
		SourceValues: input.SourceValues, SourceLinks: input.SourceLinks, Search: input.Search, Limit: limit, Cursor: input.Cursor,
	})
}

func (v JSONValidation) validateCrossSpaceCandidatePreviewJSON(raw []byte) error {
	if err := v.ObjectProperties(raw, "workflowId", "businessLineId", "sourceTitle", "sourceValues", "sourceLinks", "search", "limit", "cursor"); err != nil {
		return err
	}
	return v.ObjectMembers(raw, false, func(name string, raw json.RawMessage) error {
		if name == "sourceLinks" {
			return v.ValidateCrossSpaceFieldValuesJSON(raw)
		}
		if name != "sourceValues" {
			return nil
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			return err
		}
		if len(fields) > 200 {
			return errors.New("too many work item fields")
		}
		var nullable []string
		for id, value := range fields {
			if !crossspacemodel.ValidIdentifier(id) {
				return errors.New("invalid work item field key")
			}
			if string(value) == "null" {
				nullable = append(nullable, id)
			}
		}
		return v.ObjectMembers(raw, false, func(id string, value json.RawMessage) error {
			switch value[0] {
			case '"', 'n':
				return nil
			case '[':
				var options []*string
				if err := json.Unmarshal(value, &options); err != nil {
					return err
				}
				for _, option := range options {
					if option == nil {
						return errors.New("expected string options")
					}
				}
				return nil
			default:
				return errors.New("expected a string or string array")
			}
		}, nullable...)
	})
}

func (h *Handler) readCrossSpaceFieldCandidates(ctx kratoshttp.Context, subject authz.Subject, requestID string, input crossspacemodel.CrossSpaceFieldCandidateQueryInput) error {
	vars := ctx.Vars()
	result, err := h.service.CrossSpaceFieldCandidates(ctx, subject, requestID, vars.Get("projectId"), vars.Get("typeId"), vars.Get("fieldId"), input)
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}
