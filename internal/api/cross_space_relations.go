package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) crossSpaceRelations(ctx kratoshttp.Context, actor store.Principal) error {
	items, err := s.storage.CrossSpaceRelations(ctx, actor, ctx.Vars().Get("spaceId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	if items == nil {
		items = []store.CrossSpaceRelation{}
	}
	return ctx.JSON(http.StatusOK, struct {
		Items []store.CrossSpaceRelation `json:"items"`
	}{Items: items})
}

func (s service) createCrossSpaceRelation(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[store.CreateCrossSpaceRelationInput](ctx, maxJSONBody, validateCrossSpaceRelationJSON)
	if !ok {
		return nil
	}
	relation, err := s.storage.CreateCrossSpaceRelation(ctx, actor, ctx.Vars().Get("spaceId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusCreated, relation)
}

func validateCrossSpaceRelationJSON(raw []byte) error {
	if err := validateObjectProperties(raw, "name", "reverseName", "source", "target", "sourceMax", "targetMax"); err != nil {
		return err
	}
	return validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		if name == "source" || name == "target" {
			return validateCrossSpaceRelationEndpointJSON(value)
		}
		return nil
	})
}

func validateCrossSpaceRelationEndpointJSON(raw json.RawMessage) error {
	var familySet bool
	return validateObjectMembers(raw, false, func(key string, _ json.RawMessage) error {
		switch key {
		case "spaceId", "typeId", "workflowIds":
			return nil
		case "projectId", "templateId":
			if familySet {
				return errors.New("cross-space endpoint definition sources are mutually exclusive")
			}
			familySet = true
			return nil
		default:
			return errors.New("unknown cross-space endpoint property")
		}
	})
}

func (s service) acceptCrossSpaceRelation(ctx kratoshttp.Context, actor store.Principal) error {
	return s.transitionCrossSpaceRelation(ctx, actor, s.storage.AcceptCrossSpaceRelation)
}

func (s service) revokeCrossSpaceRelation(ctx kratoshttp.Context, actor store.Principal) error {
	return s.transitionCrossSpaceRelation(ctx, actor, s.storage.RevokeCrossSpaceRelation)
}

func (s service) transitionCrossSpaceRelation(ctx kratoshttp.Context, actor store.Principal,
	transition func(context.Context, store.Principal, string, string, int64) (store.CrossSpaceRelation, error)) error {
	input, ok := readJSONWithValidator[struct {
		ExpectedRevision int64 `json:"expectedRevision"`
	}](ctx, maxJSONBody, func(raw []byte) error {
		return validateObjectProperties(raw, "expectedRevision")
	})
	if !ok {
		return nil
	}
	if input.ExpectedRevision < 1 {
		return writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply a positive expected revision")
	}
	vars := ctx.Vars()
	relation, err := transition(ctx, actor, vars.Get("spaceId"), vars.Get("relationId"), input.ExpectedRevision)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, relation)
}

func crossSpaceRecordQuery(ctx kratoshttp.Context, candidates bool) (url.Values, store.CrossSpaceLinkQueryInput, bool) {
	values, err := url.ParseQuery(ctx.Request().URL.RawQuery)
	if err != nil {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_query", "supply valid query parameters")
		return nil, store.CrossSpaceLinkQueryInput{}, false
	}
	for key, entries := range values {
		if key == "limit" || key == "cursor" {
			continue
		}
		if len(entries) == 1 && (key == "viewId" || key == "sourceId" || (candidates && (key == "relationId" || key == "search" || key == "adjustable"))) {
			continue
		}
		_ = writeError(ctx, http.StatusBadRequest, "invalid_query", "unknown or repeated cross-space link query parameter")
		return nil, store.CrossSpaceLinkQueryInput{}, false
	}
	pagination, ok := readRecordPageValues(ctx, values, 1024)
	return values, store.CrossSpaceLinkQueryInput{Limit: pagination.Limit, Cursor: pagination.Cursor,
		ViewID: values.Get("viewId"), SourceID: values.Get("sourceId")}, ok
}

func (s service) listCrossSpaceRecordLinks(ctx kratoshttp.Context, actor store.Principal) error {
	query, input, ok := crossSpaceRecordQuery(ctx, false)
	if !ok {
		return nil
	}
	if !validViewSourceQuery(query) {
		return writeError(ctx, http.StatusBadRequest, "invalid_view_id", "supply a valid viewId and sourceId")
	}
	vars := ctx.Vars()
	result, err := s.storage.ListCrossSpaceRecordLinks(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (s service) listCrossSpaceLinkCandidates(ctx kratoshttp.Context, actor store.Principal) error {
	query, paging, ok := crossSpaceRecordQuery(ctx, true)
	if !ok {
		return nil
	}
	if query.Has("viewId") || query.Has("sourceId") {
		if query.Has("relationId") {
			return writeError(ctx, http.StatusBadRequest, "invalid_query", "supply either viewId or relationId")
		}
		if !validViewSourceQuery(query) {
			return writeError(ctx, http.StatusBadRequest, "invalid_view_id", "supply a valid viewId and sourceId")
		}
	} else if !validIdentifier(query.Get("relationId")) {
		return writeError(ctx, http.StatusBadRequest, "invalid_relation_id", "supply a valid relationId")
	}
	adjustable, ok := readAdjustableLinkCandidateQuery(ctx, query)
	if !ok {
		return nil
	}
	input := store.CrossSpaceCandidateQueryInput{RelationID: query.Get("relationId"), ViewID: paging.ViewID, SourceID: paging.SourceID, Search: query.Get("search"),
		Adjustable: adjustable, Limit: paging.Limit, Cursor: paging.Cursor}
	vars := ctx.Vars()
	result, err := s.storage.ListCrossSpaceLinkCandidates(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (s service) createCrossSpaceRecordLink(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[store.CreateCrossSpaceRecordLinkInput](ctx, maxJSONBody, validateCreateCrossSpaceRecordLinkJSON)
	if !ok {
		return nil
	}
	if input.Field != nil && !validCrossSpaceFieldLinkGuard(*input.Field) {
		return writeError(ctx, http.StatusBadRequest, "invalid_cross_space_field_guard", "supply a valid fieldId and project revisions")
	}
	if input.View != nil {
		if err := input.View.Validate(); err != nil {
			return s.storeError(ctx, actor.RequestID, err)
		}
	}
	vars := ctx.Vars()
	result, err := s.storage.CreateCrossSpaceRecordLink(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusCreated, result)
}

func validateCreateCrossSpaceRecordLinkJSON(raw []byte) error {
	if err := validateObjectProperties(raw, "relationId", "targetProjectId", "targetRecordId", "field", "view"); err != nil {
		return err
	}
	var properties map[string]json.RawMessage
	if err := json.Unmarshal(raw, &properties); err != nil {
		return err
	}
	if properties["view"] != nil && (properties["relationId"] != nil || properties["field"] != nil) {
		return errors.New("view guard is exclusive with a direct relation and field guard")
	}
	return validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		switch name {
		case "view":
			return validateCrossSpaceRelatedViewGuardJSON(value)
		case "field":
			if err := validateObjectProperties(value, "fieldId", "expectedConfigRevision", "expectedCrossSpaceFieldBindingsRevision"); err != nil {
				return err
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(value, &fields); err != nil {
				return err
			}
			if len(fields) != 3 {
				return errors.New("field guard requires a field ID and both revisions")
			}
		}
		return nil
	})
}

func validateCrossSpaceRelatedViewGuardJSON(raw json.RawMessage) error {
	if err := validateObjectProperties(raw, "viewId", "sourceId", "snapshot", "expectedConfigRevision",
		"expectedCrossSpaceFieldBindingsRevision", "expectedRelationRevision"); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	if len(fields) != 6 {
		return errors.New("view guard requires a view ID, source ID, snapshot and all three revisions")
	}
	return nil
}

func (s service) deleteCrossSpaceRecordLink(ctx kratoshttp.Context, actor store.Principal) error {
	vars := ctx.Vars()
	projectID, recordID, linkID := vars.Get("projectId"), vars.Get("recordId"), vars.Get("linkId")
	guard, ok := readCrossSpaceFieldLinkGuard(ctx)
	if !ok {
		return nil
	}
	var err error
	if guard != nil {
		err = s.storage.DeleteCrossSpaceFieldRecordLink(ctx, actor, projectID, recordID, linkID, *guard)
	} else {
		err = s.storage.DeleteCrossSpaceRecordLink(ctx, actor, projectID, recordID, linkID)
	}
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
}

func validCrossSpaceFieldLinkGuard(guard store.CrossSpaceFieldLinkGuard) bool {
	return validIdentifier(guard.FieldID) && guard.ExpectedConfigRevision > 0 && guard.ExpectedCrossSpaceFieldBindingsRevision >= 0
}

func readCrossSpaceFieldLinkGuard(ctx kratoshttp.Context) (*store.CrossSpaceFieldLinkGuard, bool) {
	raw := ctx.Request().URL.RawQuery
	if raw == "" {
		return nil, true
	}
	query, err := url.ParseQuery(raw)
	if err == nil && !query.Has("fieldId") && !query.Has("expectedConfigRevision") && !query.Has("expectedCrossSpaceFieldBindingsRevision") {
		return nil, true
	}
	if err != nil || len(query) != 3 || len(query["fieldId"]) != 1 || len(query["expectedConfigRevision"]) != 1 ||
		len(query["expectedCrossSpaceFieldBindingsRevision"]) != 1 {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_cross_space_field_guard", "supply a fieldId and both expected revisions together")
		return nil, false
	}
	configRevision, configErr := strconv.ParseInt(query.Get("expectedConfigRevision"), 10, 64)
	bindingsRevision, bindingsErr := strconv.ParseInt(query.Get("expectedCrossSpaceFieldBindingsRevision"), 10, 64)
	guard := store.CrossSpaceFieldLinkGuard{FieldID: query.Get("fieldId"), ExpectedConfigRevision: configRevision,
		ExpectedCrossSpaceFieldBindingsRevision: bindingsRevision}
	if configErr != nil || bindingsErr != nil || !validCrossSpaceFieldLinkGuard(guard) {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_cross_space_field_guard", "supply a valid fieldId and project revisions")
		return nil, false
	}
	return &guard, true
}
