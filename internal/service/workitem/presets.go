package workitem

import (
	"encoding/json"
	"net/http"
	"strconv"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	routeauth "github.com/AsterLabsHQ/aster-server/internal/service/route"
)

// ListRecordPresets handles GET /open/v1/projects/{projectId}/record-presets.
func (h *Handler) ListRecordPresets(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	values, err := routeauth.Query(ctx)
	if err != nil {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "supply valid query parameters")
	}
	for key, entries := range values {
		switch key {
		case "typeId", "limit", "cursor":
			if len(entries) > 1 {
				return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "supply each query parameter at most once")
			}
		default:
			return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "unknown record preset query parameter")
		}
	}
	query := workitembiz.RecordPresetListQuery{
		TypeID: values.Get("typeId"),
		Cursor: values.Get("cursor"),
	}
	if query.TypeID != "" && !h.hooks.ValidIdentifier(query.TypeID) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid work item type identifier")
	}
	if values.Has("limit") {
		limit, err := strconv.Atoi(values.Get("limit"))
		if err != nil || limit < 1 || limit > 100 {
			return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_limit", "limit must be between 1 and 100")
		}
		query.Limit = limit
	}
	if len(query.Cursor) > 1024 {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_cursor", "invalid record preset cursor")
	}
	projectID := ctx.Vars().Get("projectId")
	if !h.hooks.ValidIdentifier(projectID) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project identifier")
	}
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	page, err := h.service.ListRecordPresets(ctx, actor, projectID, query)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	if page.Items == nil {
		page.Items = []workitembiz.RecordPresetSummary{}
	}
	return ctx.JSON(http.StatusOK, page)
}

// GetRecordPreset handles GET /open/v1/projects/{projectId}/record-presets/{presetId}.
func (h *Handler) GetRecordPreset(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	vars := ctx.Vars()
	projectID, presetID := vars.Get("projectId"), vars.Get("presetId")
	if !h.hooks.ValidIdentifier(projectID) || !workitembiz.ValidWorkItemID(presetID) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project or preset identifier")
	}
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	preset, err := h.service.GetRecordPreset(ctx, actor, projectID, presetID)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	if preset.Values == nil {
		preset.Values = map[string]json.RawMessage{}
	}
	return ctx.JSON(http.StatusOK, preset)
}

// CreateRecordPreset handles POST /open/v1/projects/{projectId}/record-presets.
func (h *Handler) CreateRecordPreset(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	projectID := ctx.Vars().Get("projectId")
	if !h.hooks.ValidIdentifier(projectID) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project identifier")
	}
	var hasTitle, hasValues bool
	input, ok := readJSON[workitembiz.CreateRecordPresetInput](h, ctx, h.hooks.RecordValueJSONBodyLimit, func(raw []byte) error {
		if err := h.hooks.ValidateObjectProperties(raw, "typeId", "sourceRecordId", "name", "description", "title", "values"); err != nil {
			return err
		}
		return h.hooks.ValidateObjectMembers(raw, false, func(key string, value json.RawMessage) error {
			switch key {
			case "title":
				hasTitle = true
			case "values":
				hasValues = true
				return h.hooks.ValidateFieldAssignmentsJSON(value)
			}
			return nil
		})
	})
	if !ok {
		return nil
	}
	direct := input.TypeID != ""
	fromSource := input.SourceRecordID != ""
	if direct == fromSource {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_preset", "supply either typeId or sourceRecordId")
	}
	if direct && !h.hooks.ValidIdentifier(input.TypeID) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid work item type identifier")
	}
	if fromSource {
		if !workitembiz.ValidWorkItemID(input.SourceRecordID) {
			return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid source work item identifier")
		}
		if hasTitle || hasValues || input.Title != "" || input.Values != nil {
			return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_preset", "do not supply title or values when creating a preset from a source work item")
		}
	}
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	preset, err := h.service.CreateRecordPreset(ctx, actor, projectID, input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	if preset.Values == nil {
		preset.Values = map[string]json.RawMessage{}
	}
	return ctx.JSON(http.StatusCreated, preset)
}

// UpdateRecordPreset handles PATCH /open/v1/projects/{projectId}/record-presets/{presetId}.
func (h *Handler) UpdateRecordPreset(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	vars := ctx.Vars()
	projectID, presetID := vars.Get("projectId"), vars.Get("presetId")
	if !h.hooks.ValidIdentifier(projectID) || !workitembiz.ValidWorkItemID(presetID) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project or preset identifier")
	}
	input, ok := readJSON[workitembiz.UpdateRecordPresetInput](h, ctx, h.hooks.RecordValueJSONBodyLimit, func(raw []byte) error {
		if err := h.hooks.ValidateObjectProperties(raw, "revision", "name", "description", "title", "values"); err != nil {
			return err
		}
		return h.hooks.ValidateObjectMembers(raw, false, func(key string, value json.RawMessage) error {
			if key == "values" {
				return h.hooks.ValidateFieldAssignmentsJSON(value)
			}
			return nil
		})
	})
	if !ok {
		return nil
	}
	if input.Revision < 1 {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "supply a positive preset revision")
	}
	if input.Name == nil && input.Description == nil && input.Title == nil && input.Values == nil {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_update", "supply at least one preset field to update")
	}
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	preset, err := h.service.UpdateRecordPreset(ctx, actor, projectID, presetID, input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	if preset.Values == nil {
		preset.Values = map[string]json.RawMessage{}
	}
	return ctx.JSON(http.StatusOK, preset)
}

// DeleteRecordPreset handles DELETE /open/v1/projects/{projectId}/record-presets/{presetId}.
func (h *Handler) DeleteRecordPreset(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	vars := ctx.Vars()
	projectID, presetID := vars.Get("projectId"), vars.Get("presetId")
	if !h.hooks.ValidIdentifier(projectID) || !workitembiz.ValidWorkItemID(presetID) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project or preset identifier")
	}
	query, err := routeauth.Query(ctx)
	if err != nil || len(query) != 1 || len(query["revision"]) != 1 {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "supply one current preset revision")
	}
	revision, err := strconv.ParseInt(query.Get("revision"), 10, 64)
	if err != nil || revision < 1 {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "supply a positive preset revision")
	}
	if h.hooks.RequestHasBody(ctx.Request()) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "unexpected_request_body", "deleting a preset takes no request body")
	}
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	if err := h.service.DeleteRecordPreset(ctx, actor, projectID, presetID, revision); err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
}
