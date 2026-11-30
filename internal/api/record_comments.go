package api

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"github.com/google/uuid"
	"ones.local/backend/internal/store"
)

// A decoded character can take up to six bytes in escaped JSON.
const maxRecordCommentJSONBody = 128 << 10

func (s service) recordComments(ctx kratoshttp.Context, actor store.Principal) error {
	query, ok := readRecordPage(ctx)
	if !ok {
		return nil
	}
	vars := ctx.Vars()
	page, err := s.storage.RecordComments(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), query)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	if page.Items == nil {
		page.Items = []store.RecordComment{}
	}
	return ctx.JSON(http.StatusOK, page)
}

func (s service) recordComment(ctx kratoshttp.Context, actor store.Principal) error {
	commentID, ok := readRecordCommentID(ctx)
	if !ok {
		return nil
	}
	vars := ctx.Vars()
	comment, err := s.storage.RecordComment(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), commentID)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, comment)
}

func (s service) createRecordComment(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[store.CreateRecordCommentInput](ctx, maxRecordCommentJSONBody, func(raw []byte) error {
		return validateRecordCommentJSON(raw, "body", "mentionMemberIds")
	})
	if !ok || !normalizeRecordCommentBody(ctx, &input.Body) {
		return nil
	}
	if err := store.ValidateRecordCommentMentionIDs(actor.MemberID, input.MentionMemberIDs); err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	key, ok := readIdempotencyKey(ctx)
	if !ok {
		return nil
	}
	vars := ctx.Vars()
	comment, err := s.storage.CreateRecordComment(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), input, key)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusCreated, comment)
}

func (s service) updateRecordComment(ctx kratoshttp.Context, actor store.Principal) error {
	commentID, ok := readRecordCommentID(ctx)
	if !ok {
		return nil
	}
	input, ok := readJSONWithValidator[store.UpdateRecordCommentInput](ctx, maxRecordCommentJSONBody, func(raw []byte) error {
		return validateRecordCommentJSON(raw, "body", "revision", "mentionMemberIds")
	})
	if !ok || !normalizeRecordCommentBody(ctx, &input.Body) {
		return nil
	}
	if input.Revision < 1 {
		return writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply the current comment revision")
	}
	if err := store.ValidateRecordCommentMentionIDs(actor.MemberID, input.MentionMemberIDs); err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	vars := ctx.Vars()
	comment, err := s.storage.UpdateRecordComment(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), commentID, input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, comment)
}

func (s service) deleteRecordComment(ctx kratoshttp.Context, actor store.Principal) error {
	commentID, ok := readRecordCommentID(ctx)
	if !ok {
		return nil
	}
	query, err := url.ParseQuery(ctx.Request().URL.RawQuery)
	if err != nil || len(query) != 1 || len(query["revision"]) != 1 {
		return writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply one current comment revision")
	}
	revision, err := strconv.ParseInt(query.Get("revision"), 10, 64)
	if err != nil || revision < 1 {
		return writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply a positive comment revision")
	}
	if requestHasBody(ctx.Request()) {
		return writeError(ctx, http.StatusBadRequest, "unexpected_request_body", "deleting a comment takes no request body")
	}
	vars := ctx.Vars()
	if err := s.storage.DeleteRecordComment(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), commentID, revision); err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
}

func readRecordCommentID(ctx kratoshttp.Context) (string, bool) {
	id := ctx.Vars().Get("commentId")
	if !validRecordCommentPathID(id) {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_identifier", "supply a canonical lowercase comment UUID")
		return "", false
	}
	return id, true
}

func validRecordCommentPathID(id string) bool {
	parsed, err := uuid.Parse(id)
	return err == nil && parsed != uuid.Nil && parsed.String() == id
}

func validateRecordCommentJSON(raw []byte, properties ...string) error {
	if !utf8.Valid(raw) {
		return errors.New("expected UTF-8 JSON")
	}
	return validateObjectProperties(raw, properties...)
}

func normalizeRecordCommentBody(ctx kratoshttp.Context, body *string) bool {
	*body = strings.TrimSpace(*body)
	if len(*body) == 0 || len(*body) > store.MaxRecordCommentBodyBytes || strings.ContainsRune(*body, 0) {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_record_comment_body",
			fmt.Sprintf("supply 1 to %d UTF-8 bytes of comment text without NUL", store.MaxRecordCommentBodyBytes))
		return false
	}
	return true
}
