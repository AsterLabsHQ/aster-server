package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) projectCrossSpaceFieldBindings(ctx kratoshttp.Context, actor store.Principal) error {
	result, err := s.storage.ProjectCrossSpaceFieldBindings(ctx, actor, ctx.Vars().Get("projectId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (s service) replaceProjectCrossSpaceFieldBindings(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[struct {
		ExpectedRevision       *int64                                `json:"expectedRevision"`
		ExpectedConfigRevision *int64                                `json:"expectedConfigRevision,omitempty"`
		Bindings               []store.ProjectCrossSpaceFieldBinding `json:"bindings"`
	}](ctx, maxConfigJSONBody, validateProjectCrossSpaceFieldBindingsJSON)
	if !ok {
		return nil
	}
	if input.ExpectedRevision == nil || *input.ExpectedRevision < 0 || input.Bindings == nil ||
		(input.ExpectedConfigRevision != nil && *input.ExpectedConfigRevision < 1) {
		return writeError(ctx, http.StatusBadRequest, "invalid_cross_space_field_bindings", "supply valid revisions and a bindings array")
	}
	result, err := s.storage.ReplaceProjectCrossSpaceFieldBindings(ctx, actor, ctx.Vars().Get("projectId"), store.ReplaceProjectCrossSpaceFieldBindingsInput{
		ExpectedRevision: *input.ExpectedRevision, ExpectedConfigRevision: input.ExpectedConfigRevision, Bindings: input.Bindings,
	})
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func validateProjectCrossSpaceFieldBindingsJSON(raw []byte) error {
	if err := validateObjectProperties(raw, "expectedRevision", "expectedConfigRevision", "bindings"); err != nil {
		return err
	}
	return validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		if name == "bindings" {
			return validateCrossSpaceFieldBindingRows(value)
		}
		return nil
	})
}

func validateCrossSpaceFieldBindingRows(raw json.RawMessage) error {
	var rows []json.RawMessage
	if err := json.Unmarshal(raw, &rows); err != nil {
		return err
	}
	for _, row := range rows {
		if err := validateObjectProperties(row, "typeId", "fieldId", "relationId", "candidateScope"); err != nil {
			return err
		}
		if err := validateObjectMembers(row, false, func(name string, value json.RawMessage) error {
			if name != "candidateScope" {
				return nil
			}
			return validateCrossSpaceScopeClause(value, "byBusinessLine", "bySourceField", "sharedPath")
		}); err != nil {
			return err
		}
	}
	return nil
}

func validateCrossSpaceScopeClause(raw json.RawMessage, keys ...string) error {
	properties := append([]string{"excludeStatuses", "titleContains", "fieldConditions"}, keys...)
	if err := validateObjectProperties(raw, properties...); err != nil {
		return err
	}
	return validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		switch name {
		case "fieldConditions", "when":
			return validateCrossSpaceFieldArray(value, "fieldId", "kind", "operator", "value")
		case "byBusinessLine":
			return validateCrossSpaceScopeBranches(value, "businessLineId")
		case "bySourceField":
			return validateCrossSpaceScopeBranches(value, "id", "when")
		case "sharedPath":
			return validateObjectProperties(value, "sourceRelationId", "targetRelationId")
		}
		return nil
	})
}

func validateCrossSpaceScopeBranches(raw json.RawMessage, keys ...string) error {
	var branches []json.RawMessage
	if err := json.Unmarshal(raw, &branches); err != nil {
		return err
	}
	for _, branch := range branches {
		if err := validateCrossSpaceScopeClause(branch, keys...); err != nil {
			return err
		}
	}
	return nil
}

func validateCrossSpaceFieldArray(raw json.RawMessage, keys ...string) error {
	var rows []json.RawMessage
	if err := json.Unmarshal(raw, &rows); err != nil {
		return err
	}
	for _, row := range rows {
		if err := validateObjectProperties(row, keys...); err != nil {
			return err
		}
	}
	return nil
}

func validateCrossSpaceFieldValuesJSON(raw json.RawMessage) error {
	return validateObjectMembers(raw, false, func(_ string, targets json.RawMessage) error {
		return validateCrossSpaceFieldArray(targets, "projectId", "recordId")
	})
}

func (s service) crossSpaceFieldCandidates(ctx kratoshttp.Context, actor store.Principal) error {
	query, err := url.ParseQuery(ctx.Request().URL.RawQuery)
	if err != nil {
		return writeError(ctx, http.StatusBadRequest, "invalid_query", "supply valid query parameters")
	}
	for key, entries := range query {
		if key == "limit" || key == "cursor" || ((key == "search" || key == "workflowId" || key == "sourceTitle" || key == "businessLineId") && len(entries) == 1) {
			continue
		}
		return writeError(ctx, http.StatusBadRequest, "invalid_query", "unknown or repeated cross-space field query parameter")
	}
	workflowID := query.Get("workflowId")
	if query.Has("workflowId") && !validIdentifier(workflowID) {
		return writeError(ctx, http.StatusBadRequest, "invalid_workflow_id", "supply a valid workflowId")
	}
	businessLineID := query.Get("businessLineId")
	if query.Has("businessLineId") && !validIdentifier(businessLineID) {
		return writeError(ctx, http.StatusBadRequest, "invalid_business_line", "supply a valid businessLineId")
	}
	paging, ok := readRecordPageValues(ctx, query, 1024)
	if !ok {
		return nil
	}
	return s.readCrossSpaceFieldCandidates(ctx, actor, store.CrossSpaceFieldCandidateQueryInput{
		Search: query.Get("search"), WorkflowID: workflowID, SourceTitle: query.Get("sourceTitle"),
		BusinessLineID: businessLineID, Limit: paging.Limit, Cursor: paging.Cursor,
	})
}

func (s service) previewCrossSpaceFieldCandidates(ctx kratoshttp.Context, actor store.Principal) error {
	if ctx.Request().URL.RawQuery != "" {
		return writeError(ctx, http.StatusBadRequest, "invalid_query", "supply preview parameters in the JSON body")
	}
	input, ok := readJSONWithValidator[struct {
		WorkflowID     *string                                 `json:"workflowId"`
		BusinessLineID *string                                 `json:"businessLineId"`
		SourceTitle    string                                  `json:"sourceTitle"`
		SourceValues   map[string]json.RawMessage              `json:"sourceValues"`
		SourceLinks    map[string][]store.CrossSpaceFieldValue `json:"sourceLinks"`
		Search         string                                  `json:"search"`
		Limit          *int                                    `json:"limit"`
		Cursor         string                                  `json:"cursor"`
	}](ctx, maxRecordValueJSONBody, validateCrossSpaceCandidatePreviewJSON)
	if !ok {
		return nil
	}
	var workflowID, businessLineID string
	if input.WorkflowID != nil {
		workflowID = *input.WorkflowID
		if !validIdentifier(workflowID) {
			return writeError(ctx, http.StatusBadRequest, "invalid_workflow_id", "supply a valid workflowId")
		}
	}
	if input.BusinessLineID != nil {
		businessLineID = *input.BusinessLineID
		if !validIdentifier(businessLineID) {
			return writeError(ctx, http.StatusBadRequest, "invalid_business_line", "supply a valid businessLineId")
		}
	}
	var limit int
	if input.Limit != nil {
		limit = *input.Limit
		if limit < 1 || limit > 100 {
			return writeError(ctx, http.StatusBadRequest, "invalid_limit", "limit must be between 1 and 100")
		}
	}
	return s.readCrossSpaceFieldCandidates(ctx, actor, store.CrossSpaceFieldCandidateQueryInput{
		WorkflowID: workflowID, BusinessLineID: businessLineID, SourceTitle: input.SourceTitle,
		SourceValues: input.SourceValues, SourceLinks: input.SourceLinks, Search: input.Search, Limit: limit, Cursor: input.Cursor,
	})
}

func validateCrossSpaceCandidatePreviewJSON(raw []byte) error {
	if err := validateObjectProperties(raw, "workflowId", "businessLineId", "sourceTitle", "sourceValues", "sourceLinks", "search", "limit", "cursor"); err != nil {
		return err
	}
	return validateObjectMembers(raw, false, func(name string, raw json.RawMessage) error {
		if name == "sourceLinks" {
			return validateCrossSpaceFieldValuesJSON(raw)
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
			if !validIdentifier(id) {
				return errors.New("invalid work item field key")
			}
			if string(value) == "null" {
				nullable = append(nullable, id)
			}
		}
		return validateObjectMembers(raw, false, func(id string, value json.RawMessage) error {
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

func (s service) readCrossSpaceFieldCandidates(ctx kratoshttp.Context, actor store.Principal, input store.CrossSpaceFieldCandidateQueryInput) error {
	vars := ctx.Vars()
	result, err := s.storage.CrossSpaceFieldCandidates(ctx, actor, vars.Get("projectId"), vars.Get("typeId"), vars.Get("fieldId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}
