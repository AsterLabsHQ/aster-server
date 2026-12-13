package server

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	workitemdata "github.com/AsterLabsHQ/aster-server/internal/data/workitem"
	crossspaceapi "github.com/AsterLabsHQ/aster-server/internal/service/crossspace"
)

type recordRelatedViewAttachTestStore struct {
	applicationHTTPTestStore
	crossSpaceTestService
	workItemActor workitembiz.Actor
	local         workitembiz.RecordLinkViewAttachGuard
	cross         crossspacemodel.CrossSpaceRelatedViewGuard
	crossActor    crossspacemodel.Actor
	ids           []string
	targets       []workitembiz.RelatedViewAttachTarget
	err           error
	preview       bool
	hash          string
}

func (s *recordRelatedViewAttachTestStore) PreviewLocalRelatedViewAttach(_ context.Context, actor workitembiz.Actor, project, record string,
	guard workitembiz.RecordLinkViewAttachGuard, ids []string) (workitembiz.RelatedViewAttachPreview, error) {
	s.workItemActor, s.project, s.record, s.local, s.ids, s.preview = actor, project, record, guard, ids, true
	return workitembiz.RelatedViewAttachPreview{PreviewHash: strings.Repeat("a", 64), Items: []workitemdata.RelatedViewAttachPreviewItem{{Title: "候选",
		Changes: []workitemdata.RelatedViewFieldAdjustment{{FieldID: "ready", FieldName: "就绪", Before: json.RawMessage(`false`), After: json.RawMessage(`true`)}}}}}, nil
}

func (s *recordRelatedViewAttachTestStore) ConfirmLocalRelatedViewAttach(ctx context.Context, actor workitembiz.Actor, project, record string,
	guard workitembiz.RecordLinkViewAttachGuard, ids []string, hash string) ([]workitemmodel.Link, error) {
	s.hash = hash
	return s.BatchCreateRecordLinksFromView(ctx, actor, project, record, guard, ids)
}

func (s *recordRelatedViewAttachTestStore) BatchCreateRecordLinksFromView(_ context.Context, actor workitembiz.Actor, project, record string,
	guard workitembiz.RecordLinkViewAttachGuard, ids []string) ([]workitemmodel.Link, error) {
	s.workItemActor, s.project, s.record, s.local, s.ids = actor, project, record, guard, ids
	links := make([]workitemmodel.Link, len(ids))
	for i := range links {
		links[i].RelationID = "related"
	}
	return links, s.err
}

func (s *recordRelatedViewAttachTestStore) BatchCreateCrossSpaceLinksFromView(ctx context.Context, subject authz.Subject, requestID string, project, record string,
	guard crossspacemodel.CrossSpaceRelatedViewGuard, targets []workitembiz.RelatedViewAttachTarget) ([]crossspacemodel.CrossSpaceRecordLink, error) {
	s.crossActor = crossspaceapi.ActorFromContext(ctx, subject, requestID)
	s.project, s.record, s.cross, s.targets = project, record, guard, targets
	return []crossspacemodel.CrossSpaceRecordLink{{RelationID: "release", ID: "cross-1"}, {RelationID: "release", ID: "cross-2"}}, s.err
}

func TestRecordRelatedViewAttachRoute(t *testing.T) {
	data := &recordRelatedViewAttachTestStore{}
	server := testServer(t, data)
	const path = "/open/v1/projects/project/records/" + httpTestRecordID + "/related-views/detail/sources/selected:attach"
	const target = `{"projectId":"project","recordId":"` + httpTestPeerRecordID + `"}`
	const local = `"localGuard":{"expectedConfigRevision":2,"expectedFormId":"form","expectedAnchorRevision":"` + testRelatedViewAnchorRevision + `"}`
	cross := `"crossSpaceGuard":{"snapshot":"` + strings.Repeat("A", 43) +
		`","expectedConfigRevision":2,"expectedCrossSpaceFieldBindingsRevision":3,"expectedRelationRevision":5}`
	requestBody := func(guard, items string) string { return `{"items":[` + items + `],` + guard + `}` }
	for _, test := range []struct {
		body, code string
	}{
		{`{"items":[` + target + `]}`, "invalid_related_view_attach_guard"},
		{requestBody(local+","+cross, target), "invalid_related_view_attach_guard"},
		{requestBody(local, ""), "invalid_related_view_attach_targets"},
		{requestBody(local, target+","+target), "invalid_related_view_attach_targets"},
		{requestBody(local, strings.Replace(target, `"project"`, `"peer"`, 1)), "invalid_related_view_attach_targets"},
		{requestBody(cross, target), "invalid_related_view_attach_targets"},
		{requestBody(local, strings.Replace(target, httpTestPeerRecordID, httpTestRecordID, 1)), "invalid_related_view_attach_targets"},
		{requestBody(`"localGuard":{"viewId":"body-override"}`, target), "invalid_json"},
		{requestBody(local, strings.Replace(target, `"recordId"`, `"tenantId":"outside","recordId"`, 1)), "invalid_json"},
		{requestBody(strings.Replace(local, `"expectedAnchorRevision":"`+testRelatedViewAnchorRevision+`"`, `"expectedAnchorRevision":""`, 1), target), "invalid_related_view_attach_guard"},
	} {
		response := serveBusinessLineRequest(server, http.MethodPost, path, oauthTestAccessToken, test.body)
		if response.Code != 400 || !strings.Contains(response.Body.String(), test.code) || data.project != "" {
			t.Fatalf("invalid batch reached storage or returned wrong error (%s): %d %s", test.body, response.Code, response.Body)
		}
	}

	secondID := "018e23cb-1b4c-72f1-8c70-47f0704826a9"
	localBatch := requestBody(local, target+`,{"projectId":"project","recordId":"`+secondID+`"}`)
	response := serveBusinessLineRequest(server, http.MethodPost, path, oauthTestAccessToken, localBatch)
	var result struct {
		ViewID   string `json:"viewId"`
		SourceID string `json:"sourceId"`
		Items    []struct {
			ProjectID  string `json:"projectId"`
			RecordID   string `json:"recordId"`
			RelationID string `json:"relationId"`
			LinkID     string `json:"linkId,omitempty"`
		} `json:"items"`
	}
	if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &result) != nil || result.ViewID != "detail" || result.SourceID != "selected" ||
		len(result.Items) != 2 || result.Items[0].RecordID != httpTestPeerRecordID || result.Items[1].RecordID != secondID ||
		result.Items[0].RelationID != "related" || result.Items[0].LinkID != "" || data.workItemActor.InstallationID() != "installation" ||
		data.record != httpTestRecordID || data.project != "project" || len(data.ids) != 2 || data.local.ViewID != "detail" ||
		data.local.SourceID != "selected" || data.local.ExpectedAnchorRevision != testRelatedViewAnchorRevision {
		t.Fatalf("local attachments lost order, scope or guard: %+v / %d %s", data, response.Code, response.Body)
	}

	crossBatch := requestBody(cross, strings.Replace(target, `"project"`, `"peer-1"`, 1)+
		`,{"projectId":"peer-2","recordId":"`+secondID+`"}`)
	response = serveBusinessLineRequest(server, http.MethodPost, path, oauthTestAccessToken, crossBatch)
	bearer, err := data.ResolveApplicationToken(t.Context(), oauthTestAccessToken)
	if err != nil {
		t.Fatal(err)
	}
	if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &result) != nil || len(result.Items) != 2 ||
		result.Items[0].ProjectID != "peer-1" || result.Items[1].ProjectID != "peer-2" || result.Items[1].LinkID != "cross-2" ||
		data.crossActor.InstallationID != "installation" || data.crossActor.TokenDigest != bearer.TokenDigest() || data.crossActor.RequestID == "" ||
		len(data.targets) != 2 || data.cross.ViewID != "detail" || data.cross.SourceID != "selected" || data.cross.ExpectedRelationRevision != 5 {
		t.Fatalf("cross-space attachments lost order, scope or guard: %+v / %d %s", data, response.Code, response.Body)
	}
	data.err = &errs.Error{Status: 409, Code: "stale_record_link_view", Message: "reload the source"}
	response = serveBusinessLineRequest(server, http.MethodPost, path, oauthTestAccessToken, localBatch)
	if response.Code != 409 || !strings.Contains(response.Body.String(), "stale_record_link_view") || strings.Contains(response.Body.String(), `"items"`) {
		t.Fatalf("batch error should never return partial items: %d %s", response.Code, response.Body)
	}

	data.err = nil
	previewPath := strings.TrimSuffix(path, ":attach") + ":preview-attach"
	hash := strings.Repeat("a", 64)
	confirmedBody := strings.TrimSuffix(localBatch, "}") + `,"previewHash":"` + hash + `"}`
	response = serveBusinessLineRequest(server, http.MethodPost, previewPath, oauthTestAccessToken, confirmedBody)
	if response.Code != 400 || data.preview {
		t.Fatalf("preview accepted a confirmation hash: %d %s", response.Code, response.Body)
	}
	response = serveBusinessLineRequest(server, http.MethodPost, previewPath, oauthTestAccessToken, localBatch)
	if response.Code != 200 || !data.preview || !strings.Contains(response.Body.String(), `"before":false,"after":true`) || data.hash != "" {
		t.Fatalf("field change preview not serialized or confirmed early: %d %s", response.Code, response.Body)
	}
	response = serveBusinessLineRequest(server, http.MethodPost, path, oauthTestAccessToken, confirmedBody)
	if response.Code != 200 || data.hash != hash {
		t.Fatalf("confirmation hash not forwarded to store: %d %s", response.Code, response.Body)
	}
}
