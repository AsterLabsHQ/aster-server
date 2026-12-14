package workitem

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"github.com/google/uuid"

	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	routeauth "github.com/AsterLabsHQ/aster-server/internal/service/route"
)

// A decoded character can take up to six bytes in escaped JSON.
const maxRecordCommentJSONBody = 128 << 10

func (h *Handler) RecordComments(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	query, ok := h.hooks.ReadRecordPage(ctx)
	if !ok {
		return nil
	}
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	vars := ctx.Vars()
	page, err := h.service.RecordComments(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), query)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	if page.Items == nil {
		page.Items = []workitembiz.RecordComment{}
	}
	return ctx.JSON(http.StatusOK, page)
}

func (h *Handler) RecordComment(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	commentID, ok := h.readRecordCommentID(ctx)
	if !ok {
		return nil
	}
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	vars := ctx.Vars()
	comment, err := h.service.RecordComment(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), commentID)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, comment)
}

func (h *Handler) CreateRecordComment(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	input, ok := readJSON[workitembiz.CreateRecordCommentInput](h, ctx, maxRecordCommentJSONBody, func(raw []byte) error {
		return h.validateRecordCommentJSON(raw, "body", "mentionMemberIds")
	})
	if !ok || !h.normalizeRecordCommentBody(ctx, &input.Body) {
		return nil
	}
	if err := workitemmodel.ValidateRecordCommentMentionIDs(actor.MemberID(), input.MentionMemberIDs); err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	key, ok := h.hooks.ReadIdempotencyKey(ctx)
	if !ok {
		return nil
	}
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	vars := ctx.Vars()
	comment, err := h.service.CreateRecordComment(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), input, key)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusCreated, comment)
}

func (h *Handler) UpdateRecordComment(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	commentID, ok := h.readRecordCommentID(ctx)
	if !ok {
		return nil
	}
	input, ok := readJSON[workitembiz.UpdateRecordCommentInput](h, ctx, maxRecordCommentJSONBody, func(raw []byte) error {
		return h.validateRecordCommentJSON(raw, "body", "revision", "mentionMemberIds")
	})
	if !ok || !h.normalizeRecordCommentBody(ctx, &input.Body) {
		return nil
	}
	if input.Revision < 1 {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "supply the current comment revision")
	}
	if err := workitemmodel.ValidateRecordCommentMentionIDs(actor.MemberID(), input.MentionMemberIDs); err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	vars := ctx.Vars()
	comment, err := h.service.UpdateRecordComment(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), commentID, input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, comment)
}

func (h *Handler) DeleteRecordComment(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	commentID, ok := h.readRecordCommentID(ctx)
	if !ok {
		return nil
	}
	query, err := routeauth.Query(ctx)
	if err != nil || len(query) != 1 || len(query["revision"]) != 1 {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "supply one current comment revision")
	}
	revision, err := strconv.ParseInt(query.Get("revision"), 10, 64)
	if err != nil || revision < 1 {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "supply a positive comment revision")
	}
	if h.hooks.RequestHasBody(ctx.Request()) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "unexpected_request_body", "deleting a comment takes no request body")
	}
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	vars := ctx.Vars()
	if err := h.service.DeleteRecordComment(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), commentID, revision); err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
}

func (h *Handler) readRecordCommentID(ctx kratoshttp.Context) (string, bool) {
	id := ctx.Vars().Get("commentId")
	if !validRecordCommentPathID(id) {
		_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_identifier", "supply a canonical lowercase comment UUID")
		return "", false
	}
	return id, true
}

func validRecordCommentPathID(id string) bool {
	parsed, err := uuid.Parse(id)
	return err == nil && parsed != uuid.Nil && parsed.String() == id
}

func (h *Handler) validateRecordCommentJSON(raw []byte, properties ...string) error {
	if !utf8.Valid(raw) {
		return errors.New("expected UTF-8 JSON")
	}
	return h.hooks.ValidateObjectProperties(raw, properties...)
}

func (h *Handler) normalizeRecordCommentBody(ctx kratoshttp.Context, body *string) bool {
	*body = strings.TrimSpace(*body)
	if len(*body) == 0 || len(*body) > workitemmodel.MaxRecordCommentBodyBytes || strings.ContainsRune(*body, 0) {
		_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_record_comment_body",
			fmt.Sprintf("supply 1 to %d UTF-8 bytes of comment text without NUL", workitemmodel.MaxRecordCommentBodyBytes))
		return false
	}
	return true
}
