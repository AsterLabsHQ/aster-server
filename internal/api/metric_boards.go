package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

const metricBoardsPath = "/open/v1/metric-boards/"

func metricBoardScope(ctx kratoshttp.Context) store.MetricBoardScope {
	vars := ctx.Vars()
	return store.MetricBoardScope{SpaceID: vars.Get("spaceId"), ProjectID: vars.Get("projectId")}
}

func (s service) metricBoards(ctx kratoshttp.Context, actor store.Principal) error {
	items, err := s.storage.MetricBoards(ctx, actor, metricBoardScope(ctx))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	if items == nil {
		items = []store.MetricBoard{}
	}
	return ctx.JSON(http.StatusOK, itemList[store.MetricBoard]{Items: items})
}

func (s service) metricBoard(ctx kratoshttp.Context, actor store.Principal) error {
	board, err := s.storage.MetricBoard(ctx, actor, ctx.Vars().Get("boardId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, board)
}

func (s service) createMetricBoard(ctx kratoshttp.Context, actor store.Principal) error {
	scope := metricBoardScope(ctx)
	accessMode := "project"
	if scope.SpaceID != "" {
		accessMode = "space"
	}
	input, ok := readJSONWithValidator[store.MetricBoardInput](ctx, maxJSONBody, func(raw []byte) error {
		return validateMetricBoardJSON(raw, accessMode, false)
	})
	if !ok {
		return nil
	}
	board, err := s.storage.CreateMetricBoard(ctx, actor, scope, input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	ctx.Response().Header().Set("Location", metricBoardsPath+url.PathEscape(board.ID))
	return ctx.JSON(http.StatusCreated, board)
}

func (s service) updateMetricBoard(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[store.MetricBoardInput](ctx, maxJSONBody, func(raw []byte) error {
		return validateMetricBoardJSON(raw, "", true)
	})
	if !ok {
		return nil
	}
	if input.Revision < 1 {
		return writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply the current board revision")
	}
	board, err := s.storage.UpdateMetricBoard(ctx, actor, ctx.Vars().Get("boardId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, board)
}

func (s service) deleteMetricBoard(ctx kratoshttp.Context, actor store.Principal) error {
	revision, ok := readMetricDeleteRevision(ctx, "board")
	if !ok {
		return nil
	}
	if err := s.storage.DeleteMetricBoard(ctx, actor, ctx.Vars().Get("boardId"), revision); err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
}

func (s service) metricBoardRecycleBin(ctx kratoshttp.Context, actor store.Principal) error {
	query, ok := readRecycleBinPage(ctx)
	if !ok {
		return nil
	}
	page, err := s.storage.MetricBoardRecycleBin(ctx, actor, metricBoardScope(ctx), query)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	if page.Items == nil {
		page.Items = []store.MetricBoardRecycleBinEntry{}
	}
	return ctx.JSON(http.StatusOK, page)
}

func (s service) restoreMetricBoardFromRecycleBin(ctx kratoshttp.Context, actor store.Principal) error {
	revision, ok := readRecycleBinRestoreRevision(ctx, "board")
	if !ok {
		return nil
	}
	entry, err := s.storage.RestoreMetricBoardFromRecycleBin(ctx, actor, ctx.Vars().Get("boardId"), revision)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, entry)
}

func (s service) metricBoardAccess(ctx kratoshttp.Context, actor store.Principal) error {
	access, err := s.storage.MetricBoardAccess(ctx, actor, ctx.Vars().Get("boardId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, access)
}

func (s service) updateMetricBoardAccess(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[store.ViewAccessInput](ctx, maxJSONBody, func(raw []byte) error {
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
		return validateViewAccessJSON(raw, defaultMode, true)
	})
	if !ok {
		return nil
	}
	if input.Revision < 1 {
		return writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply the current board revision")
	}
	access, err := s.storage.UpdateMetricBoardAccess(ctx, actor, ctx.Vars().Get("boardId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, access)
}

func validateMetricBoardJSON(raw []byte, accessMode string, update bool) error {
	properties := []string{"name", "filters"}
	if update {
		properties = append(properties, "revision")
	} else {
		properties = append(properties, "access")
	}
	if err := validateObjectProperties(raw, properties...); err != nil {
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
		if err := validateViewAccessJSON(input.Access, accessMode, false); err != nil {
			return err
		}
	}
	if len(input.Filters) == 0 {
		return nil
	}
	return validateMetricBoardFiltersJSON(input.Filters)
}

func validateMetricBoardFiltersJSON(raw json.RawMessage) error {
	if err := validateObjectProperties(raw, "createdFrom", "createdBefore", "assigneeMemberIds", "workItemTypes"); err != nil {
		return err
	}
	var filters struct {
		AssigneeMemberIDs []string          `json:"assigneeMemberIds"`
		WorkItemTypes     []json.RawMessage `json:"workItemTypes"`
	}
	if err := json.Unmarshal(raw, &filters); err != nil {
		return err
	}
	if len(filters.AssigneeMemberIDs) > store.MaxPanoramaSources || len(filters.WorkItemTypes) > store.MaxPanoramaSources {
		return errors.New("metric board filters accept at most 200 assignees and 200 work item types")
	}
	if !validIdentifiers(filters.AssigneeMemberIDs) {
		return errors.New("invalid board assignee identifier")
	}
	for _, kind := range filters.WorkItemTypes {
		if err := validateObjectProperties(kind, "projectId", "typeId"); err != nil {
			return err
		}
		var pair map[string]string
		if err := json.Unmarshal(kind, &pair); err != nil {
			return err
		}
		if !validIdentifier(pair["projectId"]) || !validIdentifier(pair["typeId"]) {
			return errors.New("board work item types require a project and type identifier")
		}
	}
	return nil
}
