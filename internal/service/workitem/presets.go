package workitem

import (
	"encoding/json"
	"net/http"
	"strconv"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	routeauth "github.com/AsterLabsHQ/aster-server/internal/service/route"
)

func (h *Handler) ListRecordPresets(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	values, err := routeauth.Query(ctx)
	if err != nil {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "请提供有效的查询参数")
	}
	for key, entries := range values {
		switch key {
		case "typeId", "limit", "cursor":
			if len(entries) > 1 {
				return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "每个查询参数只能提供一次")
			}
		default:
			return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "工作项预设查询参数无效")
		}
	}
	query := workitemquery.RecordPresetListQuery{
		TypeID: values.Get("typeId"),
		Cursor: values.Get("cursor"),
	}
	if values.Has("typeId") && !h.hooks.ValidIdentifier(query.TypeID) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_identifier", "工作项类型标识无效")
	}
	if values.Has("limit") {
		limit, err := strconv.Atoi(values.Get("limit"))
		if err != nil || limit == 0 {
			return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_limit", "每页数量须在 1 到 100 之间")
		}
		query.Limit, err = workitemmodel.RecordPageLimit(limit)
		if err != nil {
			return h.hooks.HandleError(ctx, actor.RequestID, err)
		}
	}
	if len(query.Cursor) > workitemquery.MaxRecordPresetCursorBytes {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_cursor", "工作项预设分页游标无效")
	}
	projectID := ctx.Vars().Get("projectId")
	if !h.hooks.ValidIdentifier(projectID) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_identifier", "项目标识无效")
	}
	if h.projects == nil {
		return h.hooks.HandleError(ctx, actor.RequestID, errServiceNotConfigured)
	}
	page, err := h.projects.ListRecordPresets(ctx, actor, projectID, query)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	if page.Items == nil {
		page.Items = []workitemquery.RecordPresetSummary{}
	}
	return ctx.JSON(http.StatusOK, page)
}

func (h *Handler) GetRecordPreset(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	vars := ctx.Vars()
	projectID, presetID := vars.Get("projectId"), vars.Get("presetId")
	if !h.hooks.ValidIdentifier(projectID) || !workitembiz.ValidWorkItemID(presetID) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_identifier", "项目或预设标识无效")
	}
	if h.projects == nil {
		return h.hooks.HandleError(ctx, actor.RequestID, errServiceNotConfigured)
	}
	preset, err := h.projects.GetRecordPreset(ctx, actor, projectID, presetID)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	if preset.Values == nil {
		preset.Values = map[string]json.RawMessage{}
	}
	return ctx.JSON(http.StatusOK, preset)
}

func (h *Handler) CreateRecordPreset(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	projectID := ctx.Vars().Get("projectId")
	if !h.hooks.ValidIdentifier(projectID) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_identifier", "项目标识无效")
	}
	var hasType, hasSource, hasTitle bool
	input, ok := readJSON[workitembiz.CreateRecordPresetInput](h, ctx, h.hooks.RecordValueJSONBodyLimit, func(raw []byte) error {
		if err := h.hooks.ValidateObjectProperties(raw, "typeId", "sourceRecordId", "name", "description", "title", "values"); err != nil {
			return err
		}
		return h.hooks.ValidateObjectMembers(raw, false, func(key string, value json.RawMessage) error {
			switch key {
			case "typeId":
				hasType = true
			case "sourceRecordId":
				hasSource = true
			case "title":
				hasTitle = true
			case "values":
				return h.hooks.ValidateFieldAssignmentsJSON(value)
			}
			return nil
		})
	})
	if !ok {
		return nil
	}
	// Decoding into strings loses the distinction between empty and absent keys.
	if hasSource && (hasType || hasTitle) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_preset", "请仅指定工作项类型或来源工作项，从工作项创建时不能提交标题或字段值")
	}
	input, err := input.Normalize()
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	if h.presets == nil {
		return h.hooks.HandleError(ctx, actor.RequestID, errServiceNotConfigured)
	}
	preset, err := h.presets.CreateRecordPreset(ctx, actor, projectID, input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	if preset.Values == nil {
		preset.Values = map[string]json.RawMessage{}
	}
	return ctx.JSON(http.StatusCreated, preset)
}

func (h *Handler) UpdateRecordPreset(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	vars := ctx.Vars()
	projectID, presetID := vars.Get("projectId"), vars.Get("presetId")
	if !h.hooks.ValidIdentifier(projectID) || !workitembiz.ValidWorkItemID(presetID) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_identifier", "项目或预设标识无效")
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
	input, err := input.Normalize()
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	if h.presets == nil {
		return h.hooks.HandleError(ctx, actor.RequestID, errServiceNotConfigured)
	}
	preset, err := h.presets.UpdateRecordPreset(ctx, actor, projectID, presetID, input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	if preset.Values == nil {
		preset.Values = map[string]json.RawMessage{}
	}
	return ctx.JSON(http.StatusOK, preset)
}

func (h *Handler) DeleteRecordPreset(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	vars := ctx.Vars()
	projectID, presetID := vars.Get("projectId"), vars.Get("presetId")
	if !h.hooks.ValidIdentifier(projectID) || !workitembiz.ValidWorkItemID(presetID) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_identifier", "项目或预设标识无效")
	}
	query, err := routeauth.Query(ctx)
	if err != nil || len(query) != 1 || len(query["revision"]) != 1 {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "请提供一个当前预设修订号")
	}
	revision, err := strconv.ParseInt(query.Get("revision"), 10, 64)
	if err != nil {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "预设修订号须为正整数")
	}
	if err := workitemmodel.ValidatePresetRevision(revision); err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	if h.hooks.RequestHasBody(ctx.Request()) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "unexpected_request_body", "删除工作项预设时不能提交请求正文")
	}
	if h.presets == nil {
		return h.hooks.HandleError(ctx, actor.RequestID, errServiceNotConfigured)
	}
	if err := h.presets.DeleteRecordPreset(ctx, actor, projectID, presetID, revision); err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
}
