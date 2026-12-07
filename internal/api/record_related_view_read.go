package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) readRecordRelatedView(ctx kratoshttp.Context, actor store.Principal) error {
	values, err := url.ParseQuery(ctx.Request().URL.RawQuery)
	if err != nil {
		return writeError(ctx, http.StatusBadRequest, "invalid_query", "supply valid query parameters")
	}
	for key := range values {
		if key != "limit" && key != "cursor" {
			return writeError(ctx, http.StatusBadRequest, "invalid_query", "unknown detail related view query parameter")
		}
	}
	vars := ctx.Vars()
	if !validIdentifier(vars.Get("viewId")) {
		return writeError(ctx, http.StatusBadRequest, "invalid_view_id", "supply a valid viewId")
	}
	input, ok := readRecordPageValues(ctx, values, 2048)
	if !ok {
		return nil
	}
	page, err := s.storage.ReadRecordRelatedView(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), vars.Get("viewId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	if page.Tree != nil {
		return ctx.JSON(http.StatusOK, recordRelatedTreeResponse{RecordRelatedViewPage: page, Tree: recordTreeResponse(*page.Tree)})
	}
	return ctx.JSON(http.StatusOK, page)
}

type recordRelatedTreeResponse struct {
	store.RecordRelatedViewPage
	Tree recordTreePageResponse `json:"tree"`
}

func (s service) queryRecordRelatedView(ctx kratoshttp.Context, actor store.Principal) error {
	if ctx.Request().URL.RawQuery != "" {
		return writeError(ctx, http.StatusBadRequest, "invalid_query", "supply related view query options in the request body")
	}
	vars := ctx.Vars()
	if !validIdentifier(vars.Get("viewId")) {
		return writeError(ctx, http.StatusBadRequest, "invalid_view_id", "supply a valid viewId")
	}
	input, ok := readJSONWithValidator[store.RecordRelatedViewQuery](ctx, maxRecordValueJSONBody, validateRecordRelatedViewQueryJSON)
	if !ok {
		return nil
	}
	page, err := s.storage.QueryRecordRelatedView(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), vars.Get("viewId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	if page.Tree != nil {
		return ctx.JSON(http.StatusOK, recordRelatedTreeResponse{RecordRelatedViewPage: page, Tree: recordTreeResponse(*page.Tree)})
	}
	return ctx.JSON(http.StatusOK, page)
}

func validateRecordRelatedViewQueryJSON(raw []byte) error {
	var sortColumn, direction, parent, level, treeOptions, listOptions bool
	err := validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		switch name {
		case "limit":
			var limit int
			if json.Unmarshal(value, &limit) != nil || limit < 1 || limit > 100 {
				return errors.New("invalid related view page size")
			}
		case "cursor":
			var cursor string
			if json.Unmarshal(value, &cursor) != nil || len(cursor) > 2048 {
				return errors.New("invalid related view cursor")
			}
		case "skipViewDefaults":
			listOptions = true
			var skip *bool
			if json.Unmarshal(value, &skip) != nil || skip == nil {
				return errors.New("related view defaults override must be a boolean")
			}
		case "filter", "sortColumnId", "sortDirection", "groupColumnId":
			listOptions = true
			sortColumn = sortColumn || name == "sortColumnId"
			direction = direction || name == "sortDirection"
			return viewsValidationOnlyHooks().ValidateMappedViewOperationProperty(name, value)
		case "parentId", "parentLevel", "expandDepth", "search":
			treeOptions = true
			parent = parent || name == "parentId"
			level = level || name == "parentLevel"
			_, err := validateRecordTreeQueryProperty(name, value)
			return err
		default:
			return errors.New("unknown related view query property")
		}
		return nil
	})
	if err == nil && direction && !sortColumn {
		return errors.New("sortDirection requires sortColumnId")
	}
	if err == nil && parent != level {
		return errors.New("parentId and parentLevel must be supplied together")
	}
	if err == nil && treeOptions && listOptions {
		return errors.New("tree query options cannot be combined with list operations")
	}
	return err
}
