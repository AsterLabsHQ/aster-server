package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	workitemapi "ones.local/backend/internal/api/workitem"
	"ones.local/backend/internal/authz"
	domainworkitem "ones.local/backend/internal/domain/workitem"
	"ones.local/backend/internal/store"
)

const (
	recordCommentListPath = "/open/v1/projects/delivery/records/" + httpTestRecordID + "/comments"
	recordCommentTestID   = "018dd52a-7628-71dd-9000-aaaa00000001"
	recordCommentItemPath = recordCommentListPath + "/" + recordCommentTestID
)

type recordCommentHTTPStore struct {
	testStore
	workitemapi.Service
	actor                        domainworkitem.Actor
	projectID, recordID, itemID  string
	method, body, idempotencyKey string
	mentionMemberIDs             []string
	revision                     int64
	query                        domainworkitem.RecordPageQuery
	comment                      domainworkitem.RecordComment
	err                          error
	calls                        int
}

func (s *recordCommentHTTPStore) ResolveApplicationToken(ctx context.Context, token string) (authz.InstallationBearer, error) {
	return (&applicationHTTPTestStore{}).ResolveApplicationToken(ctx, token)
}

func (s *recordCommentHTTPStore) capture(actor domainworkitem.Actor, method, projectID, recordID, itemID string) {
	s.actor, s.method, s.projectID, s.recordID, s.itemID = actor, method, projectID, recordID, itemID
	s.calls++
}

func (s *recordCommentHTTPStore) RecordComments(_ context.Context, actor domainworkitem.Actor, projectID, recordID string,
	query domainworkitem.RecordPageQuery,
) (domainworkitem.RecordCommentPage, error) {
	s.capture(actor, "list", projectID, recordID, "")
	s.query = query
	if s.comment.ID == "" {
		return domainworkitem.RecordCommentPage{}, s.err
	}
	return domainworkitem.RecordCommentPage{Items: []domainworkitem.RecordComment{s.comment}, NextCursor: "next-page"}, s.err
}

func (s *recordCommentHTTPStore) RecordComment(_ context.Context, actor domainworkitem.Actor, projectID, recordID, itemID string) (domainworkitem.RecordComment, error) {
	s.capture(actor, http.MethodGet, projectID, recordID, itemID)
	return s.comment, s.err
}

func (s *recordCommentHTTPStore) CreateRecordComment(_ context.Context, actor domainworkitem.Actor, projectID, recordID string,
	input domainworkitem.CreateRecordCommentInput, key string,
) (domainworkitem.RecordComment, error) {
	s.capture(actor, http.MethodPost, projectID, recordID, "")
	s.body, s.idempotencyKey = input.Body, key
	s.mentionMemberIDs = input.MentionMemberIDs
	return s.comment, s.err
}

func (s *recordCommentHTTPStore) UpdateRecordComment(_ context.Context, actor domainworkitem.Actor, projectID, recordID, itemID string,
	input domainworkitem.UpdateRecordCommentInput,
) (domainworkitem.RecordComment, error) {
	s.capture(actor, http.MethodPatch, projectID, recordID, itemID)
	s.body, s.revision = input.Body, input.Revision
	s.mentionMemberIDs = input.MentionMemberIDs
	return s.comment, s.err
}

func (s *recordCommentHTTPStore) DeleteRecordComment(_ context.Context, actor domainworkitem.Actor, projectID, recordID, itemID string, revision int64) error {
	s.capture(actor, http.MethodDelete, projectID, recordID, itemID)
	s.revision = revision
	return s.err
}

func TestRecordCommentRoutes(t *testing.T) {
	const (
		create = `{"body":" \t**first**\nsecond\tline \n"}`
		edit   = `{"body":"  edited  ","revision":3}`
		remove = recordCommentItemPath + "?revision=4"
	)
	data := &recordCommentHTTPStore{}
	server := testServer(t, data)
	for _, request := range []struct{ method, path, body string }{
		{http.MethodGet, recordCommentListPath, ""}, {http.MethodPost, recordCommentListPath, create},
		{http.MethodGet, recordCommentItemPath, ""}, {http.MethodPatch, recordCommentItemPath, edit},
		{http.MethodDelete, remove, ""},
	} {
		sendPanoramaMetricRequest(t, server, request.method, request.path, request.body, "", http.StatusUnauthorized)
		sendPanoramaMetricRequest(t, server, request.method, request.path, request.body, oauthTestAccessToken, http.StatusForbidden)
	}
	if data.calls != 0 {
		t.Fatalf("unauthorized requests reached the Store: %d", data.calls)
	}
	list := sendPanoramaMetricRequest(t, server, http.MethodGet, recordCommentListPath, "", testToken, http.StatusOK)
	if !strings.Contains(list.Body.String(), `"items":[]`) || data.query.Limit != 50 || data.method != "list" {
		t.Fatalf("missing default empty page: %s", list.Body)
	}
	now := time.Date(2026, time.November, 28, 8, 0, 0, 0, time.UTC)
	data.comment = domainworkitem.RecordComment{ID: recordCommentTestID, RecordID: httpTestRecordID, AuthorMemberID: "member",
		Body: "**first**\nsecond\tline", Revision: 3, CreatedAt: now, UpdatedAt: now, MentionMemberIDs: []string{}}
	request := httptest.NewRequest(http.MethodPost, recordCommentListPath, strings.NewReader(create))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+testToken)
	request.Header.Set("Idempotency-Key", "comment-once")
	created := httptest.NewRecorder()
	server.ServeHTTP(created, request)
	var comment domainworkitem.RecordComment
	if err := json.Unmarshal(created.Body.Bytes(), &comment); err != nil || created.Code != http.StatusCreated ||
		created.Header().Get("Cache-Control") != "no-store" || !reflect.DeepEqual(comment, data.comment) || data.body != data.comment.Body || data.idempotencyKey != "comment-once" {
		t.Fatalf("invalid creation response or Store scope: HTTP %d, %s, %v", created.Code, created.Body, err)
	}
	if data.actor.MemberID() != "member" || data.actor.TenantID() != "tenant" || data.projectID != "delivery" || data.recordID != httpTestRecordID {
		t.Fatalf("creation lost the current actor or route scope: %+v, %s, %s", data.actor, data.projectID, data.recordID)
	}
	sendPanoramaMetricRequest(t, server, http.MethodPost, recordCommentListPath, create, testToken, http.StatusCreated)
	if data.idempotencyKey != "" {
		t.Fatalf("creation without a key retained an old key: %q", data.idempotencyKey)
	}
	list = sendPanoramaMetricRequest(t, server, http.MethodGet, recordCommentListPath+"?limit=2&cursor=previous", "", testToken, http.StatusOK)
	var page domainworkitem.RecordCommentPage
	if err := json.Unmarshal(list.Body.Bytes(), &page); err != nil || len(page.Items) != 1 || !reflect.DeepEqual(page.Items[0], data.comment) ||
		page.NextCursor != "next-page" || data.query.Limit != 2 || data.query.Cursor != "previous" {
		t.Fatalf("pagination lost its scope or item: %v %s", err, list.Body)
	}
	item := sendPanoramaMetricRequest(t, server, http.MethodGet, recordCommentItemPath, "", testToken, http.StatusOK)
	if err := json.Unmarshal(item.Body.Bytes(), &comment); err != nil || !reflect.DeepEqual(comment, data.comment) || data.itemID != recordCommentTestID {
		t.Fatalf("single comment lost its path or response: %v %s", err, item.Body)
	}
	data.comment.Body, data.comment.Revision = "edited", 4
	data.comment.UpdatedAt = now.Add(time.Minute)
	updated := sendPanoramaMetricRequest(t, server, http.MethodPatch, recordCommentItemPath, edit, testToken, http.StatusOK)
	if err := json.Unmarshal(updated.Body.Bytes(), &comment); err != nil || !reflect.DeepEqual(comment, data.comment) ||
		data.method != http.MethodPatch || data.itemID != recordCommentTestID || data.revision != 3 || data.body != "edited" {
		t.Fatalf("update lost its body, revision, or response: %v %s", err, updated.Body)
	}
	deleted := sendPanoramaMetricRequest(t, server, http.MethodDelete, remove, "", testToken, http.StatusNoContent)
	if deleted.Body.Len() != 0 || data.method != http.MethodDelete || data.itemID != recordCommentTestID || data.revision != 4 {
		t.Fatalf("delete lost its revision or response contract: %d %s", deleted.Code, deleted.Body)
	}
}

func TestRecordCommentMentionTransport(t *testing.T) {
	data := &recordCommentHTTPStore{comment: domainworkitem.RecordComment{
		ID: recordCommentTestID, RecordID: httpTestRecordID, MentionMemberIDs: []string{"amy", "zoe"},
	}}
	server := testServer(t, data)
	create := sendPanoramaMetricRequest(t, server, http.MethodPost, recordCommentListPath,
		`{"body":"请查阅","mentionMemberIds":["zoe","amy"]}`, testToken, http.StatusCreated)
	var comment domainworkitem.RecordComment
	if err := json.Unmarshal(create.Body.Bytes(), &comment); err != nil ||
		!slices.Equal(data.mentionMemberIDs, []string{"zoe", "amy"}) || !slices.Equal(comment.MentionMemberIDs, data.comment.MentionMemberIDs) {
		t.Fatalf("creation lost mention input or response: %v %s", err, create.Body)
	}
	sendPanoramaMetricRequest(t, server, http.MethodPatch, recordCommentItemPath,
		`{"body":"修改正文","revision":1}`, testToken, http.StatusOK)
	if data.mentionMemberIDs != nil {
		t.Fatalf("omitted mention list must stay omitted in an update: %v", data.mentionMemberIDs)
	}
	data.comment.MentionMemberIDs = []string{}
	clear := sendPanoramaMetricRequest(t, server, http.MethodPatch, recordCommentItemPath,
		`{"body":"修改正文","revision":2,"mentionMemberIds":[]}`, testToken, http.StatusOK)
	if data.mentionMemberIDs == nil || len(data.mentionMemberIDs) != 0 || !strings.Contains(clear.Body.String(), `"mentionMemberIds":[]`) {
		t.Fatalf("explicit empty mention list was lost: %s", clear.Body)
	}
}

func TestRecordCommentMentionInputValidation(t *testing.T) {
	data := &recordCommentHTTPStore{}
	server := testServer(t, data)
	overLimitIDs := make([]string, domainworkitem.MaxRecordCommentMentions+1)
	for i := range overLimitIDs {
		overLimitIDs[i] = "peer-" + strconv.Itoa(i)
	}
	overLimit, err := json.Marshal(overLimitIDs)
	if err != nil {
		t.Fatal(err)
	}
	for _, candidate := range []struct{ value, code string }{
		{`null`, "invalid_json"},
		{`"peer"`, "invalid_json"},
		{`[42]`, "invalid_json"},
		{`[null]`, "invalid_record_comment_mentions"},
		{`["peer","peer"]`, "invalid_record_comment_mentions"},
		{`["not an id"]`, "invalid_record_comment_mentions"},
		{`["member"]`, "invalid_record_comment_mentions"},
		{string(overLimit), "invalid_record_comment_mentions"},
	} {
		for _, route := range []struct{ method, path, revision string }{
			{http.MethodPost, recordCommentListPath, ""},
			{http.MethodPatch, recordCommentItemPath, `,"revision":1`},
		} {
			body := `{"body":"请查阅","mentionMemberIds":` + candidate.value + route.revision + "}"
			response := sendPanoramaMetricRequest(t, server, route.method, route.path, body, testToken, http.StatusBadRequest)
			if !strings.Contains(response.Body.String(), `"code":"`+candidate.code+`"`) {
				t.Fatalf("invalid mention list %s returned the wrong error: %s", candidate.value, response.Body)
			}
		}
	}
	if data.calls != 0 {
		t.Fatalf("invalid mention inputs reached Store: %d calls", data.calls)
	}
}

func TestRecordCommentValidationAndErrors(t *testing.T) {
	data := &recordCommentHTTPStore{}
	server := testServer(t, data)
	for _, request := range []struct{ method, path, body, code string }{
		{http.MethodGet, recordCommentListPath + "?limit=0", "", "invalid_limit"},
		{http.MethodGet, recordCommentListPath + "?cursor=a&cursor=b", "", "invalid_query"},
		{http.MethodGet, recordCommentListPath + "/" + strings.ToUpper(recordCommentTestID), "", "invalid_identifier"},
		{http.MethodGet, recordCommentListPath + "/00000000-0000-0000-0000-000000000000", "", "invalid_identifier"},
		{http.MethodPost, recordCommentListPath, `{}`, "invalid_record_comment_body"},
		{http.MethodPost, recordCommentListPath, `{"body":" \t\n "}`, "invalid_record_comment_body"},
		{http.MethodPost, recordCommentListPath, `{"body":"x\u0000"}`, "invalid_record_comment_body"},
		{http.MethodPost, recordCommentListPath, `{"body":"` + strings.Repeat("例", 5334) + `"}`, "invalid_record_comment_body"},
		{http.MethodPost, recordCommentListPath, `{"body":"` + string([]byte{0xff}) + `"}`, "invalid_json"},
		{http.MethodPost, recordCommentListPath, `{"body":null}`, "invalid_json"},
		{http.MethodPost, recordCommentListPath, `{"body":"a","Body":"b"}`, "invalid_json"},
		{http.MethodPost, recordCommentListPath, `{"body":"a","revision":1}`, "invalid_json"},
		{http.MethodPatch, recordCommentItemPath, `{"body":"a","revision":0}`, "invalid_revision"},
		{http.MethodPatch, recordCommentItemPath, `{"body":"a","revision":null}`, "invalid_json"},
		{http.MethodPatch, recordCommentItemPath, `{"body":"a","revision":1,"authorMemberId":"other"}`, "invalid_json"},
		{http.MethodDelete, recordCommentItemPath, "", "invalid_revision"},
		{http.MethodDelete, recordCommentItemPath + "?revision=1&revision=2", "", "invalid_revision"},
		{http.MethodDelete, recordCommentItemPath + "?revision=1", `{}`, "unexpected_request_body"},
	} {
		response := sendPanoramaMetricRequest(t, server, request.method, request.path, request.body, testToken, http.StatusBadRequest)
		if !strings.Contains(response.Body.String(), `"code":"`+request.code+`"`) {
			t.Fatalf("invalid request returned the wrong code: %s", response.Body)
		}
	}
	if data.calls != 0 {
		t.Fatalf("invalid requests reached the Store: %d", data.calls)
	}
	escapedMaximum := `{"body":"` + strings.Repeat(`\u0061`, domainworkitem.MaxRecordCommentBodyBytes) + `"}`
	sendPanoramaMetricRequest(t, server, http.MethodPost, recordCommentListPath, escapedMaximum, testToken, http.StatusCreated)
	if len(data.body) != domainworkitem.MaxRecordCommentBodyBytes {
		t.Fatalf("maximum valid escaped input reached the Store as %d bytes", len(data.body))
	}
	for _, failure := range []struct {
		method, path, body, code string
		status                   int
	}{
		{http.MethodGet, recordCommentListPath + "?cursor=other", "", "invalid_cursor", http.StatusBadRequest},
		{http.MethodGet, recordCommentListPath, "", "record_not_found", http.StatusNotFound},
		{http.MethodGet, recordCommentItemPath, "", "record_comment_not_found", http.StatusNotFound},
		{http.MethodPost, recordCommentListPath, `{"body":"a"}`, "project_read_only", http.StatusForbidden},
		{http.MethodPost, recordCommentListPath, `{"body":"a"}`, "record_archived", http.StatusConflict},
		{http.MethodPatch, recordCommentItemPath, `{"body":"a","revision":1}`, "record_comment_forbidden", http.StatusForbidden},
		{http.MethodPatch, recordCommentItemPath, `{"body":"a","revision":1}`, "stale_revision", http.StatusConflict},
		{http.MethodDelete, recordCommentItemPath + "?revision=1", "", "stale_revision", http.StatusConflict},
	} {
		data.err = &store.Error{Status: failure.status, Code: failure.code}
		response := sendPanoramaMetricRequest(t, server, failure.method, failure.path, failure.body, testToken, failure.status)
		if !strings.Contains(response.Body.String(), `"code":"`+failure.code+`"`) {
			t.Fatalf("Store domain error was lost: %s", response.Body)
		}
	}
}
