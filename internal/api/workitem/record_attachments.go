package workitem

import (
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	domain "ones.local/backend/internal/domain/workitem"
)

func (h *Handler) InitiateWorkItemAttachment(ctx kratoshttp.Context, actor domain.Actor) error {
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	input, ok := readJSON[domain.WorkItemAttachmentUploadInput](h, ctx, h.hooks.JSONBodyLimit, func(body []byte) error {
		return h.hooks.ValidateObjectProperties(body, "fileName", "contentType", "sizeBytes", "sha256")
	})
	if !ok {
		return nil
	}
	result, err := h.service.InitiateWorkItemAttachment(ctx, actor, ctx.Vars().Get("projectId"), input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	ctx.Response().Header().Set("Cache-Control", "no-store")
	return ctx.JSON(http.StatusCreated, result)
}

func (h *Handler) ConfirmWorkItemAttachment(ctx kratoshttp.Context, actor domain.Actor) error {
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	if h.hooks.RequestHasBody(ctx.Request()) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "unexpected_request_body", "do not send a request body when confirming an attachment")
	}
	result, err := h.service.ConfirmWorkItemAttachment(ctx, actor, ctx.Vars().Get("projectId"), ctx.Vars().Get("attachmentId"))
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) DownloadWorkItemAttachment(ctx kratoshttp.Context, actor domain.Actor) error {
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	result, err := h.service.DownloadWorkItemAttachment(ctx, actor,
		ctx.Vars().Get("projectId"), ctx.Vars().Get("recordId"), ctx.Vars().Get("attachmentId"))
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	ctx.Response().Header().Set("Cache-Control", "no-store")
	return ctx.JSON(http.StatusOK, result)
}
