package api

import (
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

const attachmentMediaType = "application/octet-stream"

func (s service) uploadWorkItemAttachment(ctx kratoshttp.Context, actor store.Principal) error {
	request := ctx.Request()
	query, err := url.ParseQuery(request.URL.RawQuery)
	if err != nil || len(query["fileName"]) != 1 || query.Get("fileName") == "" {
		return writeError(ctx, http.StatusBadRequest, "invalid_attachment_filename", "supply one URL-encoded fileName")
	}
	mediaType, _, err := mime.ParseMediaType(request.Header.Get("Content-Type"))
	if err != nil || mediaType != attachmentMediaType {
		return writeError(ctx, http.StatusUnsupportedMediaType, "unsupported_media_type", "send an application/octet-stream body")
	}
	const sizeLimit = store.MaxWorkItemAttachmentBytes
	if request.ContentLength > sizeLimit {
		return attachmentBodyTooLarge(ctx)
	}
	reader := limitRequestBody(ctx, sizeLimit)
	defer reader.Close()
	content, err := io.ReadAll(reader)
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return attachmentBodyTooLarge(ctx)
	}
	if err != nil {
		return writeError(ctx, http.StatusBadRequest, "invalid_attachment_body", "the attachment body could not be read")
	}
	attachment, err := s.storage.UploadWorkItemAttachment(ctx, actor, ctx.Vars().Get("projectId"), query.Get("fileName"), content)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusCreated, attachment)
}

func attachmentBodyTooLarge(ctx kratoshttp.Context) error {
	return writeError(ctx, http.StatusRequestEntityTooLarge, "body_too_large", "the attachment exceeds the 10 MiB limit")
}

func (s service) downloadWorkItemAttachment(ctx kratoshttp.Context, actor store.Principal) error {
	attachment, content, err := s.storage.DownloadWorkItemAttachment(ctx, actor,
		ctx.Vars().Get("projectId"), ctx.Vars().Get("recordId"), ctx.Vars().Get("attachmentId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	headers := ctx.Response().Header()
	headers.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": attachment.FileName}))
	headers.Set("X-Content-Type-Options", "nosniff")
	return ctx.Blob(http.StatusOK, attachmentMediaType, content)
}
