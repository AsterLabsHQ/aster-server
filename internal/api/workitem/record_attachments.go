package workitem

import (
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"time"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	domain "ones.local/backend/internal/domain/workitem"
	"ones.local/backend/internal/workitemkit"
)

const AttachmentMediaType = "application/octet-stream"

func (h *Handler) UploadWorkItemAttachment(ctx kratoshttp.Context, actor domain.Actor) error {
	request := ctx.Request()
	query, err := url.ParseQuery(request.URL.RawQuery)
	if err != nil || len(query["fileName"]) != 1 || query.Get("fileName") == "" {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_attachment_filename", "supply one URL-encoded fileName")
	}
	mediaType, _, err := mime.ParseMediaType(request.Header.Get("Content-Type"))
	if err != nil || mediaType != AttachmentMediaType {
		return h.hooks.WriteError(ctx, http.StatusUnsupportedMediaType, "unsupported_media_type", "send an application/octet-stream body")
	}
	const sizeLimit = workitemkit.MaxWorkItemAttachmentBytes
	if request.ContentLength > sizeLimit {
		return h.attachmentBodyTooLarge(ctx)
	}
	_ = http.NewResponseController(ctx.Response()).SetReadDeadline(time.Now().Add(60 * time.Second))
	reader := h.hooks.LimitRequestBody(ctx, sizeLimit)
	defer reader.Close()
	content, err := io.ReadAll(reader)
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return h.attachmentBodyTooLarge(ctx)
	}
	if err != nil {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_attachment_body", "the attachment body could not be read")
	}
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	attachment, err := h.service.UploadWorkItemAttachment(ctx, actor, ctx.Vars().Get("projectId"), query.Get("fileName"), content)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusCreated, attachment)
}

func (h *Handler) attachmentBodyTooLarge(ctx kratoshttp.Context) error {
	return h.hooks.WriteError(ctx, http.StatusRequestEntityTooLarge, "body_too_large", "the attachment exceeds the 10 MiB limit")
}

func (h *Handler) DownloadWorkItemAttachment(ctx kratoshttp.Context, actor domain.Actor) error {
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	attachment, content, err := h.service.DownloadWorkItemAttachment(ctx, actor,
		ctx.Vars().Get("projectId"), ctx.Vars().Get("recordId"), ctx.Vars().Get("attachmentId"))
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	headers := ctx.Response().Header()
	headers.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": attachment.FileName}))
	headers.Set("X-Content-Type-Options", "nosniff")
	return ctx.Blob(http.StatusOK, AttachmentMediaType, content)
}
