package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ones.local/backend/internal/store"
)

type templateSpaceCopyTestStore struct {
	Store
	actor    store.Principal
	template string
	revision int64
	input    store.TemplateSpaceCopyInput
	key      string
	calls    int
}

func (s *templateSpaceCopyTestStore) PreviewTemplateSpaceCopy(_ context.Context, actor store.Principal, template string, revision int64, input store.TemplateSpaceCopyInput) (store.TemplateSpaceCopyPreview, error) {
	s.actor, s.template, s.revision, s.input = actor, template, revision, input
	s.calls++
	return store.TemplateSpaceCopyPreview{SourceTemplateID: template, SourceTemplateRevision: revision, Name: input.Name}, nil
}

func (s *templateSpaceCopyTestStore) CopyTemplateToSpace(_ context.Context, actor store.Principal, template string, revision int64, input store.TemplateSpaceCopyInput, key string) (store.TemplateSpaceCopyResult, error) {
	s.actor, s.template, s.revision, s.input, s.key = actor, template, revision, input, key
	s.calls++
	return store.TemplateSpaceCopyResult{Space: store.Space{ID: "new-space", Name: input.Name, Role: "admin"},
		Template: store.Template{ID: "new-template", Revision: 1, SpaceID: "new-space"}}, nil
}

func TestTemplateSpaceCopyRoutes(t *testing.T) {
	const release = "/open/v1/templates/source/releases/"
	const preview = release + "3/copy-space:preview"
	const copyPath = release + "3/copy-space"
	const input = `{"name":"Destination","templateParts":[],"groupMappings":{"A":"B","a":"b"}}`
	data := &templateSpaceCopyTestStore{}
	server := signedInTestServer(t, data)
	for _, test := range []struct {
		path, body, key, contains string
		status                    int
	}{
		{release + "0/copy-space:preview", input, "", "invalid_revision", 400},
		{preview, `{"name":"Destination","groupMappings":{"a":"b","a":"c"}}`, "", "invalid_json", 400},
		{preview, `{"name":"Destination","groupMappings":{"a":null}}`, "", "invalid_json", 400},
		{preview, `{"name":"Destination","templateParts":null}`, "", "invalid_json", 400},
		{preview, `{"Name":"Destination"}`, "", "invalid_json", 400},
		{preview, input, "", `"sourceTemplateRevision":3`, 200},
		{copyPath, input, "bad key", "invalid_idempotency_key", 400},
		{copyPath, input, "copy-attempt.1", `"id":"new-template"`, 201},
	} {
		request := httptest.NewRequest(http.MethodPost, test.path, strings.NewReader(test.body))
		request.Header.Set("Content-Type", "application/json")
		if test.key != "" {
			request.Header.Set("Idempotency-Key", test.key)
		}
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != test.status || !strings.Contains(response.Body.String(), test.contains) {
			t.Fatalf("%s: got %d %q, want %d containing %q", test.path, response.Code, response.Body, test.status, test.contains)
		}
	}
	if data.calls != 2 || data.template != "source" || data.revision != 3 || data.key != "copy-attempt.1" ||
		data.actor.TenantID != "tenant" || data.actor.MemberID != "member" || data.input.Name != "Destination" ||
		data.input.TemplateParts == nil || len(*data.input.TemplateParts) != 0 ||
		len(data.input.GroupMappings) != 2 || data.input.GroupMappings["A"] != "B" || data.input.GroupMappings["a"] != "b" {
		t.Fatalf("template copy command was not forwarded correctly: %+v", data)
	}
}
