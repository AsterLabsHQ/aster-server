package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ones.local/backend/internal/store"
)

type spaceTemplateImportTestStore struct {
	Store
	actor store.Principal
	space string
	input store.SpaceTemplateImportInput
	hash  string
	calls int
}

func (s *spaceTemplateImportTestStore) PreviewSpaceTemplateImport(_ context.Context, actor store.Principal, space string, input store.SpaceTemplateImportInput) (store.SpaceTemplateImportPreview, error) {
	s.actor, s.space, s.input = actor, space, input
	s.calls++
	return store.SpaceTemplateImportPreview{SourceTemplateID: input.SourceTemplateID, Items: []store.SpaceTemplateImportItem{}}, nil
}

func (s *spaceTemplateImportTestStore) ImportSpaceTemplate(_ context.Context, actor store.Principal, space string, input store.SpaceTemplateImportInput, hash string) (store.SpaceConfiguration, error) {
	s.actor, s.space, s.input, s.hash = actor, space, input, hash
	s.calls++
	return store.SpaceConfiguration{Revision: input.ExpectedDraftRevision + 1}, nil
}

func TestSpaceTemplateImportRoutes(t *testing.T) {
	const draft = "/open/v1/spaces/target/configuration/draft"
	const preview = draft + ":preview-template-import"
	const commit = draft + ":import-template"
	const input = `"sourceTemplateId":"template", "sourceTemplateRevision":2,"expectedDraftRevision":3`
	const roots = `,"selections":[{"kind":"type","id":"item"}]`
	const rename = `,"renames":[{"kind":"field","id":"text","targetKey":"note","targetName":"Note"}]`
	hash := strings.Repeat("a", 64)
	data := &spaceTemplateImportTestStore{}
	server := signedInTestServer(t, data)
	for _, test := range []struct {
		path, body, contains string
		status               int
	}{
		{preview, `{` + input + `,"selections":[null]}`, "invalid_json", 400},
		{preview, `{` + input + `,"selections":[{"kind":"type","Kind":"form","id":"item"}]}`, "invalid_json", 400},
		{preview, `{` + input + `,"selections":[{"Kind":"type","id":"item"}]}`, "invalid_json", 400},
		{preview, `{` + input + roots + `,"renames":[{"kind":"relation","id":"link","targetName":"Link","targetKey":""}]}`, "invalid_json", 400},
		{preview, `{` + input + roots + `,"renames":[{"kind":"field","id":"text","targetName":"Note","targetKey":" note "}]}`, "invalid_json", 400},
		{preview, `{` + input + roots + `,"previewHash":"` + hash + `"}`, "invalid_json", 400},
		{preview, `{"sourceTemplateId":"invalid id","sourceTemplateRevision":2,"expectedDraftRevision":3` + roots + `}`, "invalid_identifier", 400},
		{preview, `{"sourceTemplateId":"template","sourceTemplateRevision":0,"expectedDraftRevision":3` + roots + `}`, "invalid_revision", 400},
		{preview, `{` + input + roots + rename + `,"followSource":"yes"}`, "invalid_json", 400},
		{preview, `{` + input + roots + rename + `,"followSource":true}`, `"sourceTemplateId":"template"`, 200},
		{commit, `{` + input + roots + rename + `,"followSource":true,"previewHash":"` + hash + `"}`, `"revision":4`, 200},
	} {
		request := httptest.NewRequest(http.MethodPost, test.path, strings.NewReader(test.body))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != test.status || !strings.Contains(response.Body.String(), test.contains) {
			t.Fatalf("%s: got %d %s, want %d containing %q", test.path, response.Code, response.Body, test.status, test.contains)
		}
	}
	if data.calls != 2 || data.actor.TenantID != "tenant" || data.actor.MemberID != "member" || data.space != "target" ||
		data.input.SourceTemplateID != "template" || data.input.SourceTemplateRevision != 2 || data.input.ExpectedDraftRevision != 3 ||
		len(data.input.Selections) != 1 || data.input.Selections[0].ID != "item" || data.input.Selections[0].Kind != "type" ||
		len(data.input.Renames) != 1 || data.input.Renames[0].TargetKey != "note" || !data.input.FollowSource || data.hash != hash {
		t.Fatalf("unexpected forwarded import command: %+v", data)
	}
}
