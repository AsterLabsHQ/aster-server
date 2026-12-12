package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ones.local/backend/internal/contracts/workitemcontract"
	domainworkitem "ones.local/backend/internal/domain/workitem"
)

type recordLinksHTTPTestStore struct {
	applicationHTTPTestStore
	workItemActor       domainworkitem.Actor
	input               domainworkitem.RecordLinkQueryInput
	created             workitemcontract.Link
	deleted             workitemcontract.Link
	replacement         domainworkitem.ReplaceLinkInput
	replacementRelation string
	replacementKey      string
	guarded             domainworkitem.CreateRecordLinkFromViewInput
}

func (s *recordLinksHTTPTestStore) ListRecordLinks(_ context.Context, actor domainworkitem.Actor, project, record string, input domainworkitem.RecordLinkQueryInput) (domainworkitem.RecordLinkPage, error) {
	s.workItemActor, s.project, s.record, s.input = actor, project, record, input
	return domainworkitem.RecordLinkPage{ConfigRevision: 1, Items: []domainworkitem.RecordLinkItem{}}, nil
}

func (s *recordLinksHTTPTestStore) CreateLink(_ context.Context, actor domainworkitem.Actor, project string, input domainworkitem.CreateLinkInput) (workitemcontract.Link, error) {
	s.workItemActor, s.project, s.created = actor, project, input
	return input, nil
}

func (s *recordLinksHTTPTestStore) CreateRecordLinkFromView(_ context.Context, _ domainworkitem.Actor, _, anchorID string,
	input domainworkitem.CreateRecordLinkFromViewInput) (workitemcontract.Link, error) {
	s.guarded = input
	return workitemcontract.Link{RelationID: "relation", SourceID: anchorID, TargetID: input.RecordID}, nil
}

const testRelatedViewAnchorRevision = "dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd"

func TestRecordLinkViewCommandCarriesAnchorGuard(t *testing.T) {
	data := &recordLinksHTTPTestStore{}
	server := signedInTestServer(t, data)
	const path = "/open/v1/projects/project/records/" + httpTestRecordID + "/links"
	body := `{"viewId":"ordinary","sourceId":"primary","recordId":"` + httpTestPeerRecordID +
		`","expectedConfigRevision":1,"expectedFormId":"ticket-detail","expectedAnchorRevision":"` + testRelatedViewAnchorRevision + `"}`
	for _, test := range []struct {
		body   string
		status int
	}{
		{body, http.StatusCreated},
		{strings.Replace(body, `,"expectedFormId":"ticket-detail"`, "", 1), http.StatusBadRequest},
		{strings.Replace(body, `"expectedAnchorRevision":"`+testRelatedViewAnchorRevision+`"`, `"expectedAnchorRevision":0`, 1), http.StatusBadRequest},
	} {
		request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(test.body))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != test.status {
			t.Fatalf("expected %d, got %d %s", test.status, response.Code, response.Body)
		}
	}
	if data.guarded.ExpectedFormID != "ticket-detail" || data.guarded.ExpectedAnchorRevision != testRelatedViewAnchorRevision {
		t.Fatalf("guarded command lost its anchor context: %+v", data.guarded)
	}
}

func (s *recordLinksHTTPTestStore) DeleteLink(_ context.Context, actor domainworkitem.Actor, project string, link workitemcontract.Link) error {
	s.workItemActor, s.project, s.deleted = actor, project, link
	return nil
}

func (s *recordLinksHTTPTestStore) ReplaceLink(_ context.Context, actor domainworkitem.Actor, project, relation string, input domainworkitem.ReplaceLinkInput, key string) (workitemcontract.Link, error) {
	s.workItemActor, s.project, s.replacementRelation, s.replacement, s.replacementKey = actor, project, relation, input, key
	return workitemcontract.Link{RelationID: relation, SourceID: input.AnchorID, TargetID: input.ReplacementID}, nil
}

func TestRecordLinkRoutesAcceptApplicationIdentity(t *testing.T) {
	data := &recordLinksHTTPTestStore{}
	server := testServer(t, data)
	const projectPath = "/open/v1/projects/project"
	const anchor = projectPath + "/records/" + httpTestRecordID + "/links"
	for _, test := range []struct {
		method, path, body, contains string
		status                       int
	}{
		{http.MethodGet, anchor + "?direction=inbound&relationId=rel&limit=2&cursor=cursor", "", `"configRevision":1`, 200},
		{http.MethodGet, anchor + "?direction=inbound&direction=outbound", "", "invalid_record_link_query", 400},
		{http.MethodGet, anchor + "?relationId=", "", "invalid_record_link_query", 400},
		{http.MethodGet, anchor + "?tenantId=override", "", "invalid_query", 400},
		{http.MethodGet, anchor + "?limit=0", "", "invalid_limit", 400},
		{http.MethodPost, projectPath + "/links", `{"relationId":"rel","sourceId":"` + httpTestRecordID + `","targetId":"` + httpTestPeerRecordID + `"}`, `"targetId":"` + httpTestPeerRecordID + `"`, 201},
		{http.MethodPost, projectPath + "/links", `{"relationId":"rel","sourceId":"legacy-source","targetId":"` + httpTestPeerRecordID + `"}`, "invalid_identifier", 400},
		{http.MethodPost, projectPath + "/links", `{"relationId":"rel","sourceId":"` + httpTestRecordID + `","targetId":"legacy-target"}`, "invalid_identifier", 400},
		{http.MethodDelete, projectPath + "/links/rel/" + httpTestRecordID + "/" + httpTestPeerRecordID, "", "", 204},
		{http.MethodDelete, projectPath + "/links/rel/legacy-source/" + httpTestPeerRecordID, "", "invalid_path", 400},
		{http.MethodDelete, projectPath + "/links/rel/" + httpTestRecordID + "/legacy-target", "", "invalid_path", 400},
	} {
		request := httptest.NewRequest(test.method, test.path, strings.NewReader(test.body))
		request.Header.Set("Authorization", "Bearer "+oauthTestAccessToken)
		if test.body != "" {
			request.Header.Set("Content-Type", "application/json")
		}
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != test.status || !strings.Contains(response.Body.String(), test.contains) || response.Header().Get("X-Request-ID") == "" {
			t.Fatalf("%s %s got %d: %s", test.method, test.path, response.Code, response.Body)
		}
	}
	wantLink := workitemcontract.Link{RelationID: "rel", SourceID: httpTestRecordID, TargetID: httpTestPeerRecordID}
	if data.project != "project" || data.record != httpTestRecordID || data.workItemActor.TenantID() != "tenant" ||
		data.workItemActor.InstallationID() != "installation" || data.created != wantLink || data.deleted != wantLink ||
		data.input != (domainworkitem.RecordLinkQueryInput{RelationID: "rel", Direction: "inbound", Limit: 2, Cursor: "cursor"}) {
		t.Fatalf("link route lost scoped inputs: %+v", data)
	}
	request := httptest.NewRequest(http.MethodGet, anchor+"?viewId=ordinary&sourceId=primary", nil)
	request.Header.Set("Authorization", "Bearer "+oauthTestAccessToken)
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	if response.Code != http.StatusOK || data.input.ViewID != "ordinary" || data.input.SourceID != "primary" {
		t.Fatalf("link route lost the declared view source: HTTP %d, %+v", response.Code, data.input)
	}
}

func TestLinkReplacementRouteAndIdempotencyHeader(t *testing.T) {
	data := &recordLinksHTTPTestStore{}
	server := testServer(t, data)
	const path = "/open/v1/projects/project/links/relation:replace"
	const valid = `{"direction":"outbound","anchorId":"source","previousId":"old","replacementId":"new","expectedConfigRevision":2}`
	for _, test := range []struct {
		body, contains string
		keys           []string
		status         int
	}{
		{valid, `"targetId":"new"`, []string{"retry.1"}, 200},
		{valid, "invalid_idempotency_key", []string{"retry.1", "retry.2"}, 400},
		{`{"direction":"outbound","anchorId":"source","previousId":"old","replacementId":"new"}`, "invalid_revision", nil, 400},
		{`{"direction":"both","anchorId":"source","previousId":"old","replacementId":"new","expectedConfigRevision":1}`, "invalid_link_replacement", nil, 400},
		{`{"direction":"inbound","anchorId":"source","previousId":"old","replacementId":"old","expectedConfigRevision":1}`, "invalid_link_replacement", nil, 400},
		{`{"direction":"outbound","anchorId":"source","previousId":"old","replacementId":null,"expectedConfigRevision":1}`, "invalid_json", nil, 400},
	} {
		request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(test.body))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Authorization", "Bearer "+oauthTestAccessToken)
		for _, key := range test.keys {
			request.Header.Add("Idempotency-Key", key)
		}
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != test.status || !strings.Contains(response.Body.String(), test.contains) {
			t.Fatalf("replacement got %d: %s", response.Code, response.Body)
		}
	}
	expected := domainworkitem.ReplaceLinkInput{Direction: "outbound", AnchorID: "source", PreviousID: "old", ReplacementID: "new", ExpectedConfigRevision: 2}
	if data.project != "project" || data.replacementRelation != "relation" || data.replacement != expected || data.replacementKey != "retry.1" ||
		data.workItemActor.TenantID() != "tenant" || data.workItemActor.InstallationID() != "installation" {
		t.Fatalf("replacement did not forward authorized inputs: %+v", data)
	}
}

func TestHierarchyReplacementRoutePassesBothRelations(t *testing.T) {
	data := &recordLinksHTTPTestStore{}
	server := testServer(t, data)
	const path = "/open/v1/projects/project/links/new-hierarchy:replace"
	const body = `{"direction":"inbound","anchorId":"child","previousId":"old-parent","previousRelationId":"old-hierarchy","replacementId":"new-parent","expectedConfigRevision":2}`
	request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+oauthTestAccessToken)
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	if response.Code != http.StatusOK || data.replacementRelation != "new-hierarchy" ||
		data.replacement.PreviousRelationID != "old-hierarchy" || data.replacement.Direction != "inbound" {
		t.Fatalf("hierarchy replacement lost its relation or direction: HTTP %d, %+v", response.Code, data.replacement)
	}
}
