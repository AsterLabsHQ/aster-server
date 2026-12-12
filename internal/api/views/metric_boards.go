package views

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"ones.local/backend/internal/contracts/viewscontract"
)

func metricBoardScope(ctx kratoshttp.Context) viewscontract.MetricBoardScope {
	vars := ctx.Vars()
	return viewscontract.MetricBoardScope{SpaceID: vars.Get("spaceId"), ProjectID: vars.Get("projectId")}
}

func (h *WriteHandler) MetricBoards(ctx kratoshttp.Context, actor viewscontract.Actor) error {
	if !h.ensureService(ctx, actor.RequestID) {
		return nil
	}
	items, err := h.service.MetricBoards(ctx, actor, metricBoardScope(ctx))
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	if items == nil {
		items = []viewscontract.MetricBoard{}
	}
	return ctx.JSON(http.StatusOK, itemList[viewscontract.MetricBoard]{Items: items})
}

func (h *WriteHandler) MetricBoard(ctx kratoshttp.Context, actor viewscontract.Actor) error {
	if !h.ensureService(ctx, actor.RequestID) {
		return nil
	}
	board, err := h.service.MetricBoard(ctx, actor, ctx.Vars().Get("boardId"))
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, board)
}

func (h *WriteHandler) CreateMetricBoard(ctx kratoshttp.Context, actor viewscontract.Actor) error {
	scope := metricBoardScope(ctx)
	accessMode := "project"
	if scope.SpaceID != "" {
		accessMode = "space"
	}
	var input viewscontract.MetricBoardInput
	if !h.hooks.ReadJSON(ctx, h.hooks.JSONBodyLimit, &input, func(raw []byte) error {
		return h.hooks.validateMetricBoardJSON(raw, accessMode, false)
	}) {
		return nil
	}
	if !h.ensureService(ctx, actor.RequestID) {
		return nil
	}
	board, err := h.service.CreateMetricBoard(ctx, actor, scope, input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	ctx.Response().Header().Set("Location", metricBoardsPath+url.PathEscape(board.ID))
	return ctx.JSON(http.StatusCreated, board)
}

func (h *WriteHandler) UpdateMetricBoard(ctx kratoshttp.Context, actor viewscontract.Actor) error {
	var input viewscontract.MetricBoardInput
	if !h.hooks.ReadJSON(ctx, h.hooks.JSONBodyLimit, &input, func(raw []byte) error {
		return h.hooks.validateMetricBoardJSON(raw, "", true)
	}) {
		return nil
	}
	if input.Revision < 1 {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "supply the current board revision")
	}
	if !h.ensureService(ctx, actor.RequestID) {
		return nil
	}
	board, err := h.service.UpdateMetricBoard(ctx, actor, ctx.Vars().Get("boardId"), input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, board)
}

func (h *WriteHandler) DeleteMetricBoard(ctx kratoshttp.Context, actor viewscontract.Actor) error {
	revision, ok := h.readMetricDeleteRevision(ctx, "board")
	if !ok {
		return nil
	}
	if !h.ensureService(ctx, actor.RequestID) {
		return nil
	}
	if err := h.service.DeleteMetricBoard(ctx, actor, ctx.Vars().Get("boardId"), revision); err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
}

func (h *WriteHandler) MetricBoardRecycleBin(ctx kratoshttp.Context, actor viewscontract.Actor) error {
	query, ok := h.hooks.ReadRecycleBinPage(ctx)
	if !ok {
		return nil
	}
	if !h.ensureService(ctx, actor.RequestID) {
		return nil
	}
	page, err := h.service.MetricBoardRecycleBin(ctx, actor, metricBoardScope(ctx), query)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	if page.Items == nil {
		page.Items = []viewscontract.MetricBoardRecycleBinEntry{}
	}
	return ctx.JSON(http.StatusOK, page)
}

func (h *WriteHandler) RestoreMetricBoardFromRecycleBin(ctx kratoshttp.Context, actor viewscontract.Actor) error {
	revision, ok := h.hooks.ReadRecycleBinRestoreRev(ctx, "board")
	if !ok {
		return nil
	}
	if !h.ensureService(ctx, actor.RequestID) {
		return nil
	}
	entry, err := h.service.RestoreMetricBoardFromRecycleBin(ctx, actor, ctx.Vars().Get("boardId"), revision)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, entry)
}

func (h *WriteHandler) MetricBoardAccess(ctx kratoshttp.Context, actor viewscontract.Actor) error {
	if !h.ensureService(ctx, actor.RequestID) {
		return nil
	}
	access, err := h.service.MetricBoardAccess(ctx, actor, ctx.Vars().Get("boardId"))
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, access)
}

func (h *WriteHandler) UpdateMetricBoardAccess(ctx kratoshttp.Context, actor viewscontract.Actor) error {
	var input viewscontract.ViewAccessInput
	if !h.hooks.ReadJSON(ctx, h.hooks.JSONBodyLimit, &input, func(raw []byte) error {
		var settings struct {
			Mode string `json:"mode"`
		}
		if err := json.Unmarshal(raw, &settings); err != nil {
			return err
		}
		defaultMode := "project"
		if settings.Mode == "space" {
			defaultMode = "space"
		}
		return h.hooks.validateViewAccessJSON(raw, defaultMode, true)
	}) {
		return nil
	}
	if input.Revision < 1 {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "supply the current board revision")
	}
	if !h.ensureService(ctx, actor.RequestID) {
		return nil
	}
	access, err := h.service.UpdateMetricBoardAccess(ctx, actor, ctx.Vars().Get("boardId"), input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, access)
}

func (hooks Hooks) validateMetricBoardJSON(raw []byte, accessMode string, update bool) error {
	properties := []string{"name", "filters"}
	if update {
		properties = append(properties, "revision")
	} else {
		properties = append(properties, "access")
	}
	if err := hooks.ValidateObjectProperties(raw, properties...); err != nil {
		return err
	}
	var input struct {
		Name    string          `json:"name"`
		Filters json.RawMessage `json:"filters"`
		Access  json.RawMessage `json:"access"`
	}
	if err := json.Unmarshal(raw, &input); err != nil {
		return err
	}
	name := strings.TrimSpace(input.Name)
	if !utf8.Valid(raw) || name == "" || utf8.RuneCountInString(name) > 120 || strings.ContainsRune(name, 0) {
		return errors.New("metric board name is required and can contain up to 120 characters")
	}
	if len(input.Access) != 0 {
		if err := hooks.validateViewAccessJSON(input.Access, accessMode, false); err != nil {
			return err
		}
	}
	if len(input.Filters) == 0 {
		return nil
	}
	return hooks.validateMetricBoardFiltersJSON(input.Filters)
}

func (hooks Hooks) validateMetricBoardFiltersJSON(raw json.RawMessage) error {
	if err := hooks.ValidateObjectProperties(raw, "createdFrom", "createdBefore", "assigneeMemberIds", "workItemTypes"); err != nil {
		return err
	}
	var filters struct {
		AssigneeMemberIDs []string          `json:"assigneeMemberIds"`
		WorkItemTypes     []json.RawMessage `json:"workItemTypes"`
	}
	if err := json.Unmarshal(raw, &filters); err != nil {
		return err
	}
	if len(filters.AssigneeMemberIDs) > viewscontract.MaxPanoramaSources || len(filters.WorkItemTypes) > viewscontract.MaxPanoramaSources {
		return errors.New("metric board filters accept at most 200 assignees and 200 work item types")
	}
	if !hooks.ValidIdentifiers(filters.AssigneeMemberIDs) {
		return errors.New("invalid board assignee identifier")
	}
	for _, kind := range filters.WorkItemTypes {
		if err := hooks.ValidateObjectProperties(kind, "projectId", "typeId"); err != nil {
			return err
		}
		var pair map[string]string
		if err := json.Unmarshal(kind, &pair); err != nil {
			return err
		}
		if !hooks.ValidIdentifier(pair["projectId"]) || !hooks.ValidIdentifier(pair["typeId"]) {
			return errors.New("board work item types require a project and type identifier")
		}
	}
	return nil
}
