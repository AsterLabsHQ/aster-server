package workitem

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strconv"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	domain "ones.local/backend/internal/domain/workitem"
	"ones.local/backend/internal/platform/filestore"
	"ones.local/backend/internal/platform/media"
	"ones.local/backend/internal/workitemkit"
)

type versionService interface {
	RecordVersions(context.Context, domain.Actor, string, string, domain.RecordPageQuery) (domain.RecordVersionPage, error)
	RecordVersion(context.Context, domain.Actor, string, string, string) (domain.RecordVersion, error)
	AppendRecordVersion(context.Context, domain.Actor, string, string, workitemkit.VersionInput, string) (domain.RecordVersion, error)
	RecordVersionMedia(context.Context, domain.Actor, string, string, string, string) (media.Preview, error)
	RecordVersionFrames(context.Context, domain.Actor, string, string, string, string, int, int) ([]media.Frame, error)
	PreviewRecordVersion(context.Context, domain.Actor, string, string, string, string, string) (media.Link, error)
	DownloadRecordVersion(context.Context, domain.Actor, string, string, string) (filestore.SignedRequest, error)
	RetryRecordVersion(context.Context, domain.Actor, string, string, string, string) (string, error)
}

func (h *Handler) versionQuery(ctx kratoshttp.Context, actor domain.Actor, keys ...string) (url.Values, bool) {
	ctx.Response().Header().Set("Cache-Control", "no-store")
	if h.hooks.RequestHasBody(ctx.Request()) {
		_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "unexpected_request_body", "do not send a request body")
		return nil, false
	}
	values, err := url.ParseQuery(ctx.Request().URL.RawQuery)
	if err != nil {
		_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "invalid query parameters")
		return nil, false
	}
	for k, v := range values {
		if !slices.Contains(keys, k) || len(v) != 1 || v[0] == "" {
			_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "unexpected, repeated or empty query parameter")
			return nil, false
		}
	}
	ok, _ := h.requireService(ctx, actor)
	return values, ok
}

func (h *Handler) RecordVersions(ctx kratoshttp.Context, actor domain.Actor) error {
	values, ok := h.versionQuery(ctx, actor, "limit", "cursor")
	if !ok {
		return nil
	}
	input, ok := h.hooks.ReadRecordPageValues(ctx, values, 512)
	if !ok {
		return nil
	}
	vars := ctx.Vars()
	result, err := h.service.RecordVersions(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), input)
	if err != nil {
		return h.fileError(ctx, actor, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) RecordVersion(ctx kratoshttp.Context, actor domain.Actor) error {
	if ok, err := h.fileRequest(ctx, actor); !ok {
		return err
	}
	vars := ctx.Vars()
	result, err := h.service.RecordVersion(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), vars.Get("versionId"))
	if err != nil {
		return h.fileError(ctx, actor, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) AppendRecordVersion(ctx kratoshttp.Context, actor domain.Actor) error {
	if ok, err := h.fileRequest(ctx, actor); !ok {
		return err
	}
	key, ok := h.hooks.ReadIdempotencyKey(ctx)
	if !ok {
		return nil
	}
	if key == "" {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_idempotency_key", "supply an Idempotency-Key")
	}
	input, ok := readJSON[workitemkit.VersionInput](h, ctx, h.hooks.JSONBodyLimit, func(raw []byte) error {
		return h.hooks.ValidateObjectProperties(raw, "uploadId", "description", "sourceTaskId")
	})
	if !ok {
		return nil
	}
	vars := ctx.Vars()
	result, err := h.service.AppendRecordVersion(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), input, key)
	if err != nil {
		return h.fileError(ctx, actor, err)
	}
	return ctx.JSON(http.StatusCreated, result)
}

func (h *Handler) RecordVersionMedia(ctx kratoshttp.Context, actor domain.Actor) error {
	values, ok := h.versionQuery(ctx, actor, "runId")
	if !ok {
		return nil
	}
	vars := ctx.Vars()
	result, err := h.service.RecordVersionMedia(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), vars.Get("versionId"), values.Get("runId"))
	if err != nil {
		return h.fileError(ctx, actor, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) RecordVersionFrames(ctx kratoshttp.Context, actor domain.Actor) error {
	values, ok := h.versionQuery(ctx, actor, "runId", "first", "count")
	if !ok {
		return nil
	}
	first, errFirst := strconv.Atoi(values.Get("first"))
	count, errCount := strconv.Atoi(values.Get("count"))
	if errFirst != nil || errCount != nil {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_frame_window", "supply integer first and count")
	}
	vars := ctx.Vars()
	result, err := h.service.RecordVersionFrames(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), vars.Get("versionId"), values.Get("runId"), first, count)
	if err != nil {
		return h.fileError(ctx, actor, err)
	}
	return ctx.JSON(http.StatusOK, map[string]any{"items": result})
}

func (h *Handler) PreviewRecordVersion(ctx kratoshttp.Context, actor domain.Actor) error {
	if ok, err := h.fileRequest(ctx, actor); !ok {
		return err
	}
	input, ok := readJSON[struct {
		RunID string `json:"runId"`
		Name  string `json:"name"`
	}](h, ctx, h.hooks.JSONBodyLimit, func(raw []byte) error {
		return h.hooks.ValidateObjectProperties(raw, "runId", "name")
	})
	if !ok {
		return nil
	}
	vars := ctx.Vars()
	result, err := h.service.PreviewRecordVersion(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), vars.Get("versionId"), input.RunID, input.Name)
	if err != nil {
		return h.fileError(ctx, actor, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) DownloadRecordVersion(ctx kratoshttp.Context, actor domain.Actor) error {
	if _, ok := h.versionQuery(ctx, actor); !ok {
		return nil
	}
	vars := ctx.Vars()
	result, err := h.service.DownloadRecordVersion(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), vars.Get("versionId"))
	if err != nil {
		return h.fileError(ctx, actor, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) RetryRecordVersion(ctx kratoshttp.Context, actor domain.Actor) error {
	if ok, err := h.fileRequest(ctx, actor); !ok {
		return err
	}
	input, ok := readJSON[struct {
		RunID string `json:"runId"`
	}](h, ctx, h.hooks.JSONBodyLimit, func(raw []byte) error {
		return h.hooks.ValidateObjectProperties(raw, "runId")
	})
	if !ok {
		return nil
	}
	vars := ctx.Vars()
	id, err := h.service.RetryRecordVersion(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), vars.Get("versionId"), input.RunID)
	if err != nil {
		return h.fileError(ctx, actor, err)
	}
	return ctx.JSON(http.StatusAccepted, map[string]string{"runId": id})
}
