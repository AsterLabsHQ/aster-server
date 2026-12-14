package workitem

import (
	"encoding/json"
	"errors"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	routeauth "github.com/AsterLabsHQ/aster-server/internal/service/route"
)

func (h *Handler) ReadRecordRelatedView(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	values, err := routeauth.Query(ctx)
	if err != nil {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "supply valid query parameters")
	}
	for key := range values {
		if key != "limit" && key != "cursor" {
			return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "unknown detail related view query parameter")
		}
	}
	vars := ctx.Vars()
	if !h.hooks.ValidIdentifier(vars.Get("viewId")) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_view_id", "supply a valid viewId")
	}
	input, ok := h.hooks.ReadRecordPageValues(ctx, values, 2048)
	if !ok {
		return nil
	}
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	page, err := h.service.ReadRecordRelatedView(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), vars.Get("viewId"), input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, page)
}

func (h *Handler) QueryRecordRelatedView(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	if ctx.Request().URL.RawQuery != "" {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "supply related view query options in the request body")
	}
	vars := ctx.Vars()
	if !h.hooks.ValidIdentifier(vars.Get("viewId")) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_view_id", "supply a valid viewId")
	}
	input, ok := readJSON[workitembiz.RecordRelatedViewQuery](h, ctx, h.hooks.RecordValueJSONBodyLimit, h.validateRecordRelatedViewQueryJSON)
	if !ok {
		return nil
	}
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	page, err := h.service.QueryRecordRelatedView(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), vars.Get("viewId"), input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, page)
}

func (h *Handler) validateRecordRelatedViewQueryJSON(raw []byte) error {
	var sortColumn, direction, parent, level, treeOptions, listOptions bool
	err := h.hooks.ValidateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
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
			return h.hooks.ValidateMappedViewOperationProperty(name, value)
		case "parentId", "parentLevel", "expandDepth", "search":
			treeOptions = true
			parent = parent || name == "parentId"
			level = level || name == "parentLevel"
			_, err := h.hooks.ValidateRecordTreeQueryProperty(name, value)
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
