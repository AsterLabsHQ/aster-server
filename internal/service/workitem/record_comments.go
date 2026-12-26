package workitem

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	routeauth "github.com/AsterLabsHQ/aster-server/internal/service/route"
)

// A decoded character can take up to six bytes in escaped JSON.
const maxRecordCommentJSONBody = 128 << 10

func (h *Handler) RecordComments(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	values, err := routeauth.Query(ctx)
	if err != nil || len(values["parentId"]) > 1 || len(values["topLevel"]) > 1 {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "请提供有效且不重复的评论查询参数")
	}
	paging, ok := h.hooks.ReadRecordPageValues(ctx, values, 512)
	if !ok {
		return nil
	}
	topLevel := values.Get("topLevel")
	if values.Has("topLevel") && topLevel != "true" && topLevel != "false" {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "topLevel 须为 true 或 false")
	}
	query := workitembiz.RecordCommentQuery{RecordPageQuery: paging, ParentID: values.Get("parentId"), TopLevel: topLevel == "true"}
	if values.Has("parentId") && (query.TopLevel || !workitemmodel.ValidRecordCommentID(query.ParentID)) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_comment_parent", "请单独指定一个有效的顶层评论")
	}
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	vars := ctx.Vars()
	page, err := h.service.QueryRecordComments(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), query)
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
	// An explicit empty parent must not silently create a top-level comment.
	type payload struct {
		Body             string   `json:"body"`
		ParentCommentID  *string  `json:"parentCommentId"`
		MentionMemberIDs []string `json:"mentionMemberIds"`
		FileIDs          []string `json:"fileIds"`
	}
	request, ok := readJSON[payload](h, ctx, maxRecordCommentJSONBody, func(raw []byte) error {
		return h.validateRecordCommentJSON(raw, "body", "mentionMemberIds", "parentCommentId", "fileIds")
	})
	if !ok || !h.normalizeRecordCommentBody(ctx, &request.Body) {
		return nil
	}
	input := workitembiz.CreateRecordCommentInput{Body: request.Body, MentionMemberIDs: request.MentionMemberIDs, FileIDs: request.FileIDs}
	if request.ParentCommentID != nil {
		if !workitemmodel.ValidRecordCommentID(*request.ParentCommentID) {
			return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_comment_parent", "请选择有效的顶层评论")
		}
		input.ParentCommentID = *request.ParentCommentID
	}
	if err := workitemmodel.ValidateRecordCommentFileIDs(input.FileIDs); err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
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
		return h.validateRecordCommentJSON(raw, "body", "revision", "mentionMemberIds", "fileIds")
	})
	if !ok || !h.normalizeRecordCommentBody(ctx, &input.Body) {
		return nil
	}
	if input.Revision < 1 {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "请提供有效的评论修订号")
	}
	if err := workitemmodel.ValidateRecordCommentFileIDs(input.FileIDs); err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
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
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "请只提供一个当前评论修订号")
	}
	revision, err := strconv.ParseInt(query.Get("revision"), 10, 64)
	if err != nil || revision < 1 {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "评论修订号须为正整数")
	}
	if h.hooks.RequestHasBody(ctx.Request()) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "unexpected_request_body", "删除评论时请勿提交请求正文")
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

func (h *Handler) AddRecordCommentReaction(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	return h.setRecordCommentReaction(ctx, actor, true)
}

func (h *Handler) RemoveRecordCommentReaction(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	return h.setRecordCommentReaction(ctx, actor, false)
}

func (h *Handler) setRecordCommentReaction(ctx kratoshttp.Context, actor workitembiz.Actor, add bool) error {
	commentID, ok := h.readRecordCommentID(ctx)
	if !ok {
		return nil
	}
	vars := ctx.Vars()
	key := vars.Get("key")
	if !workitemmodel.ValidRecordCommentReactionKey(key) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_comment_reaction", "请选择有效的评论表情")
	}
	if ctx.Request().URL.RawQuery != "" {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "操作评论表情时无需查询参数")
	}
	if h.hooks.RequestHasBody(ctx.Request()) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "unexpected_request_body", "操作评论表情时无需请求正文")
	}
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	reactions, err := h.service.SetRecordCommentReaction(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), commentID, key, add)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	if reactions == nil {
		reactions = []workitembiz.RecordCommentReaction{}
	}
	return ctx.JSON(http.StatusOK, struct {
		Reactions []workitembiz.RecordCommentReaction `json:"reactions"`
	}{Reactions: reactions})
}

func (h *Handler) readRecordCommentID(ctx kratoshttp.Context) (string, bool) {
	id := ctx.Vars().Get("commentId")
	if !workitemmodel.ValidRecordCommentID(id) {
		_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_identifier", "请选择有效的评论标识")
		return "", false
	}
	return id, true
}

func (h *Handler) validateRecordCommentJSON(raw []byte, properties ...string) error {
	if !utf8.Valid(raw) {
		return errors.New("请提交 UTF-8 编码的 JSON")
	}
	return h.hooks.ValidateObjectProperties(raw, properties...)
}

func (h *Handler) normalizeRecordCommentBody(ctx kratoshttp.Context, body *string) bool {
	*body = strings.TrimSpace(*body)
	if len(*body) == 0 || len(*body) > workitemmodel.MaxRecordCommentBodyBytes || strings.ContainsRune(*body, 0) {
		_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_record_comment_body",
			fmt.Sprintf("评论正文须为 1 至 %d 个 UTF-8 字节，且不能包含空字符", workitemmodel.MaxRecordCommentBodyBytes))
		return false
	}
	return true
}
