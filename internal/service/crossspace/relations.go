package crossspace

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	routeauth "github.com/AsterLabsHQ/aster-server/internal/service/route"
)

func (h *Handler) crossSpaceRelations(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
	items, err := h.service.CrossSpaceRelations(ctx, subject, requestID, ctx.Vars().Get("spaceId"))
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	if items == nil {
		items = []crossspacemodel.CrossSpaceRelation{}
	}
	return ctx.JSON(http.StatusOK, struct {
		Items []crossspacemodel.CrossSpaceRelation `json:"items"`
	}{Items: items})
}

func (h *Handler) createCrossSpaceRelation(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
	input, ok := readJSON[crossspacemodel.CreateCrossSpaceRelationInput](h, ctx, h.hooks.JSONBodyLimit, h.hooks.Validation.validateCrossSpaceRelationJSON)
	if !ok {
		return nil
	}
	relation, err := h.service.CreateCrossSpaceRelation(ctx, subject, requestID, ctx.Vars().Get("spaceId"), input)
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusCreated, relation)
}

func (v JSONValidation) validateCrossSpaceRelationJSON(raw []byte) error {
	if err := v.ObjectProperties(raw, "name", "reverseName", "source", "target", "sourceMax", "targetMax"); err != nil {
		return err
	}
	return v.ObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		if name == "source" || name == "target" {
			return v.validateCrossSpaceRelationEndpointJSON(value)
		}
		return nil
	})
}

func (v JSONValidation) validateCrossSpaceRelationEndpointJSON(raw json.RawMessage) error {
	var familySet bool
	return v.ObjectMembers(raw, false, func(key string, _ json.RawMessage) error {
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

func (h *Handler) acceptCrossSpaceRelation(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
	return h.transitionCrossSpaceRelation(ctx, subject, requestID, h.service.AcceptCrossSpaceRelation)
}

func (h *Handler) revokeCrossSpaceRelation(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
	return h.transitionCrossSpaceRelation(ctx, subject, requestID, h.service.RevokeCrossSpaceRelation)
}

func (h *Handler) transitionCrossSpaceRelation(ctx kratoshttp.Context, subject authz.Subject, requestID string,
	transition func(context.Context, authz.Subject, string, string, string, int64) (crossspacemodel.CrossSpaceRelation, error)) error {
	input, ok := readJSON[struct {
		ExpectedRevision int64 `json:"expectedRevision"`
	}](h, ctx, h.hooks.JSONBodyLimit, func(raw []byte) error {
		return h.hooks.Validation.ObjectProperties(raw, "expectedRevision")
	})
	if !ok {
		return nil
	}
	if input.ExpectedRevision < 1 {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply a positive expected revision")
	}
	vars := ctx.Vars()
	relation, err := transition(ctx, subject, requestID, vars.Get("spaceId"), vars.Get("relationId"), input.ExpectedRevision)
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, relation)
}

func (h *Handler) crossSpaceRecordQuery(ctx kratoshttp.Context, candidates bool) (url.Values, crossspacemodel.CrossSpaceLinkQueryInput, bool) {
	values, err := routeauth.Query(ctx)
	if err != nil {
		_ = h.writeError(ctx, http.StatusBadRequest, "invalid_query", "supply valid query parameters")
		return nil, crossspacemodel.CrossSpaceLinkQueryInput{}, false
	}
	for key, entries := range values {
		if key == "limit" || key == "cursor" {
			continue
		}
		if len(entries) == 1 && (key == "viewId" || key == "sourceId" || (candidates && (key == "relationId" || key == "search" || key == "adjustable"))) {
			continue
		}
		_ = h.writeError(ctx, http.StatusBadRequest, "invalid_query", "unknown or repeated cross-space link query parameter")
		return nil, crossspacemodel.CrossSpaceLinkQueryInput{}, false
	}
	pagination, ok := h.hooks.ReadPage(ctx, values, 1024)
	return values, crossspacemodel.CrossSpaceLinkQueryInput{Limit: pagination.Limit, Cursor: pagination.Cursor,
		ViewID: values.Get("viewId"), SourceID: values.Get("sourceId")}, ok
}

func (h *Handler) listCrossSpaceRecordLinks(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
	query, input, ok := h.crossSpaceRecordQuery(ctx, false)
	if !ok {
		return nil
	}
	if !h.hooks.ValidViewSource(query) {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_view_id", "supply a valid viewId and sourceId")
	}
	vars := ctx.Vars()
	result, err := h.service.ListCrossSpaceRecordLinks(ctx, subject, requestID, vars.Get("projectId"), vars.Get("recordId"), input)
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) listCrossSpaceLinkCandidates(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
	query, paging, ok := h.crossSpaceRecordQuery(ctx, true)
	if !ok {
		return nil
	}
	if query.Has("viewId") || query.Has("sourceId") {
		if query.Has("relationId") {
			return h.writeError(ctx, http.StatusBadRequest, "invalid_query", "supply either viewId or relationId")
		}
		if !h.hooks.ValidViewSource(query) {
			return h.writeError(ctx, http.StatusBadRequest, "invalid_view_id", "supply a valid viewId and sourceId")
		}
	} else if !crossspacemodel.ValidIdentifier(query.Get("relationId")) {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_relation_id", "supply a valid relationId")
	}
	adjustable, ok := h.hooks.ReadAdjustable(ctx, query)
	if !ok {
		return nil
	}
	input := crossspacemodel.CrossSpaceCandidateQueryInput{RelationID: query.Get("relationId"), ViewID: paging.ViewID, SourceID: paging.SourceID, Search: query.Get("search"),
		Adjustable: adjustable, Limit: paging.Limit, Cursor: paging.Cursor}
	vars := ctx.Vars()
	result, err := h.service.ListCrossSpaceLinkCandidates(ctx, subject, requestID, vars.Get("projectId"), vars.Get("recordId"), input)
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) createCrossSpaceRecordLink(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
	input, ok := readJSON[crossspacemodel.CreateCrossSpaceRecordLinkInput](h, ctx, h.hooks.JSONBodyLimit, h.hooks.Validation.validateCreateCrossSpaceRecordLinkJSON)
	if !ok {
		return nil
	}
	if input.Field != nil && !validCrossSpaceFieldLinkGuard(*input.Field) {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_cross_space_field_guard", "supply a valid fieldId and project revisions")
	}
	if input.View != nil {
		if err := input.View.Validate(); err != nil {
			return h.handleError(ctx, requestID, err)
		}
	}
	vars := ctx.Vars()
	result, err := h.service.CreateCrossSpaceRecordLink(ctx, subject, requestID, vars.Get("projectId"), vars.Get("recordId"), input)
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusCreated, result)
}

func (v JSONValidation) validateCreateCrossSpaceRecordLinkJSON(raw []byte) error {
	if err := v.ObjectProperties(raw, "relationId", "targetProjectId", "targetRecordId", "field", "view"); err != nil {
		return err
	}
	var properties map[string]json.RawMessage
	if err := json.Unmarshal(raw, &properties); err != nil {
		return err
	}
	if properties["view"] != nil && (properties["relationId"] != nil || properties["field"] != nil) {
		return errors.New("view guard is exclusive with a direct relation and field guard")
	}
	return v.ObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		switch name {
		case "view":
			return v.validateCrossSpaceRelatedViewGuardJSON(value)
		case "field":
			if err := v.ObjectProperties(value, "fieldId", "expectedConfigRevision", "expectedCrossSpaceFieldBindingsRevision"); err != nil {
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

func (v JSONValidation) validateCrossSpaceRelatedViewGuardJSON(raw json.RawMessage) error {
	if err := v.ObjectProperties(raw, "viewId", "sourceId", "snapshot", "expectedConfigRevision",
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

func (h *Handler) deleteCrossSpaceRecordLink(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
	vars := ctx.Vars()
	projectID, recordID, linkID := vars.Get("projectId"), vars.Get("recordId"), vars.Get("linkId")
	guard, ok := h.readCrossSpaceFieldLinkGuard(ctx)
	if !ok {
		return nil
	}
	var err error
	if guard != nil {
		err = h.service.DeleteCrossSpaceFieldRecordLink(ctx, subject, requestID, projectID, recordID, linkID, *guard)
	} else {
		err = h.service.DeleteCrossSpaceRecordLink(ctx, subject, requestID, projectID, recordID, linkID)
	}
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
}

func validCrossSpaceFieldLinkGuard(guard crossspacemodel.CrossSpaceFieldLinkGuard) bool {
	return crossspacemodel.ValidIdentifier(guard.FieldID) && guard.ExpectedConfigRevision > 0 && guard.ExpectedCrossSpaceFieldBindingsRevision >= 0
}

func (h *Handler) readCrossSpaceFieldLinkGuard(ctx kratoshttp.Context) (*crossspacemodel.CrossSpaceFieldLinkGuard, bool) {
	raw := ctx.Request().URL.RawQuery
	if raw == "" {
		return nil, true
	}
	query, err := routeauth.Query(ctx)
	if err == nil && !query.Has("fieldId") && !query.Has("expectedConfigRevision") && !query.Has("expectedCrossSpaceFieldBindingsRevision") {
		return nil, true
	}
	if err != nil || len(query) != 3 || len(query["fieldId"]) != 1 || len(query["expectedConfigRevision"]) != 1 ||
		len(query["expectedCrossSpaceFieldBindingsRevision"]) != 1 {
		_ = h.writeError(ctx, http.StatusBadRequest, "invalid_cross_space_field_guard", "supply a fieldId and both expected revisions together")
		return nil, false
	}
	configRevision, configErr := strconv.ParseInt(query.Get("expectedConfigRevision"), 10, 64)
	bindingsRevision, bindingsErr := strconv.ParseInt(query.Get("expectedCrossSpaceFieldBindingsRevision"), 10, 64)
	guard := crossspacemodel.CrossSpaceFieldLinkGuard{FieldID: query.Get("fieldId"), ExpectedConfigRevision: configRevision,
		ExpectedCrossSpaceFieldBindingsRevision: bindingsRevision}
	if configErr != nil || bindingsErr != nil || !validCrossSpaceFieldLinkGuard(guard) {
		_ = h.writeError(ctx, http.StatusBadRequest, "invalid_cross_space_field_guard", "supply a valid fieldId and project revisions")
		return nil, false
	}
	return &guard, true
}
