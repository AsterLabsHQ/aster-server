package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	workitemapi "ones.local/backend/internal/api/workitem"
	"ones.local/backend/internal/contracts/viewscontract"
	"ones.local/backend/internal/contracts/workitemcontract"
	domainworkitem "ones.local/backend/internal/domain/workitem"
	"ones.local/backend/internal/tools/testworld"
)

type lifecycleTestStore struct {
	workitemapi.Service
	actor    testworld.Actor
	project  string
	record   string
	revision workitemcontract.WorkItemRevision
	archived bool
	query    viewscontract.RecordPageQuery
}

func (s *lifecycleTestStore) ArchivedRecords(_ context.Context, actor domainworkitem.Actor, project string, query domainworkitem.RecordPageQuery) (domainworkitem.ArchivedRecordPage, error) {
	s.actor, s.project, s.query = testworld.Actor{TenantID: actor.TenantID(), MemberID: actor.MemberID()}, project, query
	return domainworkitem.ArchivedRecordPage{NextCursor: "next-page"}, nil
}

func (s *lifecycleTestStore) SetRecordArchived(_ context.Context, actor domainworkitem.Actor, project, record string, revision workitemcontract.WorkItemRevision, archived bool) (domainworkitem.Record, error) {
	s.actor, s.project, s.record = workItemActorPrincipal(actor), project, record
	s.revision, s.archived = revision, archived
	return domainworkitem.Record{ID: record, WorkItemRevision: "4444444444444444444444444444444444444444444444444444444444444444"}, nil
}

func (s *lifecycleTestStore) RecordHistory(_ context.Context, actor domainworkitem.Actor, project, record string, query domainworkitem.RecordPageQuery) (domainworkitem.RecordHistoryPage, error) {
	s.actor, s.project, s.record, s.query = testworld.Actor{TenantID: actor.TenantID(), MemberID: actor.MemberID()}, project, record, query
	return domainworkitem.RecordHistoryPage{}, nil
}

func TestWorkItemArchiveCommands(t *testing.T) {
	data := &lifecycleTestStore{}
	server := signedInTestServer(t, data)
	const record = "/open/v1/projects/project/records/" + httpTestRecordID
	for _, body := range []string{`{}`, `{"revision":0}`, `{"revision":1,"archived":true}`, `{"revision":null}`} {
		req := httptest.NewRequest(http.MethodPost, record+":archive", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		res := httptest.NewRecorder()
		server.ServeHTTP(res, req)
		if res.Code != http.StatusBadRequest || data.record != "" {
			t.Fatalf("invalid archive body %s got %d: %s", body, res.Code, res.Body)
		}
	}
	for _, cmd := range []string{"archive", "restore"} {
		req := httptest.NewRequest(http.MethodPost, record+":"+cmd, strings.NewReader(`{"revision":"3333333333333333333333333333333333333333333333333333333333333333"}`))
		req.Header.Set("Content-Type", "application/json")
		res := httptest.NewRecorder()
		server.ServeHTTP(res, req)
		if res.Code != http.StatusOK || data.actor.MemberID != "member" || data.project != "project" ||
			data.record != httpTestRecordID || data.revision != "3333333333333333333333333333333333333333333333333333333333333333" || data.archived != (cmd == "archive") ||
			!strings.Contains(res.Body.String(), `"revision":"4444444444444444444444444444444444444444444444444444444444444444"`) {
			t.Fatalf("%s got %d: %s, store call: %+v", cmd, res.Code, res.Body, data)
		}
	}
}

func TestWorkItemArchiveAndHistoryPagination(t *testing.T) {
	data := &lifecycleTestStore{}
	server := signedInTestServer(t, data)
	const records = "/open/v1/projects/project/records"
	for _, suffix := range []string{"?limit=0", "?limit=101", "?cursor=x&cursor=y", "?cursor=%ZZ"} {
		res := httptest.NewRecorder()
		server.ServeHTTP(res, httptest.NewRequest(http.MethodGet, records+"/archived"+suffix, nil))
		if res.Code != http.StatusBadRequest || data.project != "" {
			t.Fatalf("invalid page query %s got %d: %s", suffix, res.Code, res.Body)
		}
	}
	res := httptest.NewRecorder()
	server.ServeHTTP(res, httptest.NewRequest(http.MethodGet, records+"/archived?limit=1&cursor=previous", nil))
	if res.Code != http.StatusOK || strings.TrimSpace(res.Body.String()) != `{"items":[],"nextCursor":"next-page"}` ||
		data.project != "project" || data.query.Limit != 1 || data.query.Cursor != "previous" {
		t.Fatalf("archive page got %d: %s, store call: %+v", res.Code, res.Body, data)
	}
	res = httptest.NewRecorder()
	server.ServeHTTP(res, httptest.NewRequest(http.MethodGet, records+"/"+httpTestRecordID+"/history", nil))
	if res.Code != http.StatusOK || strings.TrimSpace(res.Body.String()) != `{"items":[]}` ||
		data.record != httpTestRecordID || data.query.Limit != 50 || data.query.Cursor != "" {
		t.Fatalf("history page got %d: %s, store call: %+v", res.Code, res.Body, data)
	}
}
