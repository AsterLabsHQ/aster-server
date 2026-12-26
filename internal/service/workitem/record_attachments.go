package workitem

import (
	"encoding/json"
	"errors"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	"github.com/AsterLabsHQ/aster-server/internal/biz/files"
	"github.com/AsterLabsHQ/aster-server/internal/biz/filestore"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/service/httperr"
)

func (h *Handler) fileRequest(ctx kratoshttp.Context, actor workitembiz.Actor) (bool, error) {
	ctx.Response().Header().Set("Cache-Control", "no-store")
	if ctx.Request().URL.RawQuery != "" {
		return false, h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "file operations do not accept query parameters")
	}
	if ctx.Request().Method != http.MethodPost && h.hooks.RequestHasBody(ctx.Request()) {
		return false, h.hooks.WriteError(ctx, http.StatusBadRequest, "unexpected_request_body", "do not send a request body")
	}
	return h.requireService(ctx, actor)
}

func (h *Handler) fileError(ctx kratoshttp.Context, actor workitembiz.Actor, err error) error {
	if e, ok := errs.As(err); ok && e.Status == http.StatusServiceUnavailable && (e.Code == "multipart_unavailable" || e.Code == "attachment_storage_unavailable") {
		return h.hooks.WriteError(ctx, e.Status, "multipart_unavailable", "multipart storage is unavailable")
	}
	return h.hooks.HandleError(ctx, actor.RequestID, err)
}

func (h *Handler) CreateFileUpload(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	if ok, err := h.fileRequest(ctx, actor); !ok {
		return err
	}
	input, ok := readJSON[files.CreateInput](h, ctx, h.hooks.JSONBodyLimit, func(raw []byte) error {
		return h.hooks.ValidateObjectProperties(raw, "fileName", "sizeBytes", "sha256")
	})
	if !ok {
		return nil
	}
	key, ok := h.hooks.ReadIdempotencyKey(ctx)
	if !ok {
		return nil
	}
	if key == "" {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_idempotency_key", "supply an Idempotency-Key")
	}
	result, err := h.service.CreateFileUpload(ctx, actor, ctx.Vars().Get("projectId"), input, key)
	if err != nil {
		return h.fileError(ctx, actor, err)
	}
	return ctx.JSON(http.StatusAccepted, result)
}

type uploadBatchItem struct {
	files.CreateInput
	ClientID string `json:"clientId"`
	Key      string `json:"idempotencyKey"`
}

type uploadBatchResult struct {
	ClientID string                `json:"clientId"`
	Upload   *files.Upload         `json:"upload,omitempty"`
	Error    *httperr.ResponseBody `json:"error,omitempty"`
}

func (h *Handler) BatchCreateFileUploads(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	if ok, err := h.fileRequest(ctx, actor); !ok {
		return err
	}
	input, ok := readJSON[struct {
		Items []uploadBatchItem `json:"items"`
	}](h, ctx, h.hooks.RecordValueJSONBodyLimit,
		h.fileArray("items", 100, "clientId", "idempotencyKey", "fileName", "sizeBytes", "sha256"))
	if !ok {
		return nil
	}
	seen := make(map[string]bool)
	for _, item := range input.Items {
		if !h.hooks.ValidIdentifier(item.ClientID) || seen[item.ClientID] || !h.hooks.ValidIdentifier(item.Key) {
			return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_upload_batch", "supply distinct client IDs and a valid idempotency key for each file")
		}
		seen[item.ClientID] = true
	}
	results := make([]uploadBatchResult, len(input.Items))
	for i, item := range input.Items {
		results[i].ClientID = item.ClientID
		upload, err := h.service.CreateFileUpload(ctx, actor, ctx.Vars().Get("projectId"), item.CreateInput, item.Key)
		if err == nil {
			results[i].Upload = &upload
			continue
		}
		failure := httperr.MapHTTP(err)
		if failure.Status == http.StatusUnauthorized || failure.Status == http.StatusForbidden || failure.Status == http.StatusNotFound || failure.Status >= 500 {
			return h.fileError(ctx, actor, err)
		}
		body := failure.Body(actor.RequestID)
		results[i].Error = &body
	}
	return ctx.JSON(http.StatusOK, map[string]any{"items": results})
}

func (h *Handler) fileArray(key string, max int, fields ...string) func([]byte) error {
	return func(raw []byte) error {
		if err := h.hooks.ValidateObjectProperties(raw, key); err != nil {
			return err
		}
		var body map[string][]json.RawMessage
		if err := json.Unmarshal(raw, &body); err != nil || len(body[key]) == 0 || len(body[key]) > max {
			return errors.New("invalid file request list")
		}
		for _, item := range body[key] {
			if err := h.hooks.ValidateObjectProperties(item, fields...); err != nil {
				return err
			}
		}
		return nil
	}
}

func (h *Handler) GetFileUpload(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	if ok, err := h.fileRequest(ctx, actor); !ok {
		return err
	}
	result, err := h.service.GetFileUpload(ctx, actor, ctx.Vars().Get("projectId"), ctx.Vars().Get("uploadId"))
	if err != nil {
		return h.fileError(ctx, actor, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) CancelFileUpload(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	if ok, err := h.fileRequest(ctx, actor); !ok {
		return err
	}
	if err := h.service.CancelFileUpload(ctx, actor, ctx.Vars().Get("projectId"), ctx.Vars().Get("uploadId")); err != nil {
		return h.fileError(ctx, actor, err)
	}
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
}

func (h *Handler) SignFileUploadParts(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	if ok, err := h.fileRequest(ctx, actor); !ok {
		return err
	}
	input, ok := readJSON[struct {
		Parts []files.PartInput `json:"parts"`
	}](h, ctx, h.hooks.JSONBodyLimit,
		h.fileArray("parts", 16, "number", "sha256"))
	if !ok {
		return nil
	}
	result, err := h.service.SignFileUploadParts(ctx, actor, ctx.Vars().Get("projectId"), ctx.Vars().Get("uploadId"), input.Parts)
	if err != nil {
		return h.fileError(ctx, actor, err)
	}
	return ctx.JSON(http.StatusOK, map[string]any{"parts": result})
}

func (h *Handler) CompleteFileUpload(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	if ok, err := h.fileRequest(ctx, actor); !ok {
		return err
	}
	input, ok := readJSON[struct {
		Parts []files.CompletedPart `json:"parts"`
	}](h, ctx, h.hooks.ConfigJSONBodyLimit,
		h.fileArray("parts", 10000, "number", "etag"))
	if !ok {
		return nil
	}
	result, err := h.service.CompleteFileUpload(ctx, actor, ctx.Vars().Get("projectId"), ctx.Vars().Get("uploadId"), input.Parts)
	if err != nil {
		return h.fileError(ctx, actor, err)
	}
	return ctx.JSON(http.StatusAccepted, result)
}

func (h *Handler) DownloadWorkItemAttachment(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	if ok, err := h.fileRequest(ctx, actor); !ok {
		return err
	}
	result, err := h.service.DownloadWorkItemAttachment(ctx, actor,
		ctx.Vars().Get("projectId"), ctx.Vars().Get("recordId"), ctx.Vars().Get("attachmentId"))
	if err != nil {
		return h.fileError(ctx, actor, err)
	}
	return ctx.JSON(http.StatusOK, struct {
		workitembiz.WorkItemAttachment
		Download filestore.SignedRequest  `json:"download"`
		Preview  *filestore.SignedRequest `json:"preview,omitempty"`
	}{result.Attachment, result.Download, result.Preview})
}
