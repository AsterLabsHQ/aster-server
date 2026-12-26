package workitem

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
)

func TestRecordPresetHandlers(t *testing.T) {
	const (
		presetID = "019b76da-a800-7afb-8cc7-19e3a0ae7731"
		sourceID = "019b76da-a800-7afb-8cc7-19e3a0ae7732"
	)

	projects := &stubProjectReader{
		presetPage: workitemquery.RecordPresetPage{
			Items: []workitemquery.RecordPresetSummary{{
				ID: presetID, TypeID: "story", Name: "Release Checklist", Revision: 1, CreatedBy: "member-a",
			}},
		},
		preset: workitembiz.RecordPreset{
			ID: presetID, TypeID: "story", Name: "Release Checklist", Title: "Default Title", Revision: 1, CreatedBy: "member-a",
			Values: map[string]json.RawMessage{"priority": json.RawMessage(`"p1"`)},
		},
	}
	svc := &stubService{preset: projects.preset}
	srv := newTestServer(t, svc, projects, testActor(t))

	// ListRecordPresets omits values and rejects unknown or out-of-range query parameters.
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/projects/proj-1/record-presets?typeId=story&limit=25", nil))
	if rec.Code != http.StatusOK || projects.lastProjectID != "proj-1" ||
		projects.lastPresetListQuery.TypeID != "story" || projects.lastPresetListQuery.Limit != 25 {
		t.Fatalf("unexpected list presets response: HTTP %d %s query=%+v", rec.Code, rec.Body, projects.lastPresetListQuery)
	}
	if strings.Contains(rec.Body.String(), `"values"`) {
		t.Fatalf("list presets must omit values: %s", rec.Body)
	}
	for _, path := range []string{
		"/api/v1/projects/proj-1/record-presets?limit=0",
		"/api/v1/projects/proj-1/record-presets?limit=101",
		"/api/v1/projects/proj-1/record-presets?unknown=1",
		"/api/v1/projects/proj-1/record-presets?typeId=",
		"/api/v1/projects/proj-1/record-presets?typeId=a&typeId=b",
		"/api/v1/projects/proj-1/record-presets?cursor=" + strings.Repeat("a", 1025),
	} {
		rec = httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for %s, got %d %s", path, rec.Code, rec.Body)
		}
	}

	// GetRecordPreset returns values and rejects malformed presetId.
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/projects/proj-1/record-presets/"+presetID, nil))
	if rec.Code != http.StatusOK || projects.lastPresetID != presetID || !strings.Contains(rec.Body.String(), `"priority":"p1"`) {
		t.Fatalf("unexpected get preset response: HTTP %d %s", rec.Code, rec.Body)
	}
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/projects/proj-1/record-presets/not-a-uuid", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid presetId, got %d %s", rec.Code, rec.Body)
	}

	// CreateRecordPreset accepts both direct and sourceRecordId forms and rejects mixed or empty forms.
	rec = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/projects/proj-1/record-presets",
		strings.NewReader(`{"typeId":"story","name":"Direct","title":"T","values":{"priority":"p1"}}`))
	req.Header.Set("Content-Type", "application/json")
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated || svc.lastCreatePresetInput.TypeID != "story" ||
		svc.lastCreatePresetInput.Name != "Direct" || svc.lastCreatePresetInput.Title != "T" ||
		string(svc.lastCreatePresetInput.Values["priority"]) != `"p1"` {
		t.Fatalf("unexpected direct create preset response: HTTP %d %s input=%+v", rec.Code, rec.Body, svc.lastCreatePresetInput)
	}
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/v1/projects/proj-1/record-presets",
		strings.NewReader(`{"sourceRecordId":"`+sourceID+`","name":"From Source"}`))
	req.Header.Set("Content-Type", "application/json")
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated || svc.lastCreatePresetInput.SourceRecordID != sourceID ||
		svc.lastCreatePresetInput.Name != "From Source" {
		t.Fatalf("unexpected source create preset response: HTTP %d %s input=%+v", rec.Code, rec.Body, svc.lastCreatePresetInput)
	}
	for _, badBody := range []string{
		`{"name":"Missing Both"}`,
		`{"typeId":"","sourceRecordId":"` + sourceID + `","name":"Empty Type"}`,
		`{"typeId":"story","sourceRecordId":"","name":"Empty Source"}`,
		`{"typeId":"story","sourceRecordId":"` + sourceID + `","name":"Both Set"}`,
		`{"sourceRecordId":"not-a-uuid","name":"Bad Source"}`,
		`{"sourceRecordId":"` + sourceID + `","name":"With Title","title":"Forbidden"}`,
		`{"sourceRecordId":"` + sourceID + `","name":"With Empty Title","title":""}`,
		`{"sourceRecordId":"` + sourceID + `","name":"With Values","values":{"priority":"p1"}}`,
		`{"sourceRecordId":"` + sourceID + `","name":"With Empty Values","values":{}}`,
	} {
		rec = httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/projects/proj-1/record-presets", strings.NewReader(badBody))
		req.Header.Set("Content-Type", "application/json")
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for %s, got %d %s", badBody, rec.Code, rec.Body)
		}
	}

	// UpdateRecordPreset validates revision and non-empty update.
	rec = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPatch, "/api/v1/projects/proj-1/record-presets/"+presetID,
		strings.NewReader(`{"revision":1,"name":"Renamed","values":{"priority":"p2"}}`))
	req.Header.Set("Content-Type", "application/json")
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || svc.lastPresetID != presetID || svc.lastUpdatePresetInput.Revision != 1 ||
		svc.lastUpdatePresetInput.Name == nil || *svc.lastUpdatePresetInput.Name != "Renamed" {
		t.Fatalf("unexpected update preset response: HTTP %d %s input=%+v", rec.Code, rec.Body, svc.lastUpdatePresetInput)
	}
	for _, badBody := range []string{
		`{"revision":0,"name":"Zero Rev"}`,
		`{"revision":1}`,
	} {
		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodPatch, "/api/v1/projects/proj-1/record-presets/"+presetID, strings.NewReader(badBody))
		req.Header.Set("Content-Type", "application/json")
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for %s, got %d %s", badBody, rec.Code, rec.Body)
		}
	}

	// DeleteRecordPreset requires positive revision query parameter and no request body.
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/v1/projects/proj-1/record-presets/"+presetID+"?revision=2", nil))
	if rec.Code != http.StatusNoContent || svc.lastPresetID != presetID || svc.lastDeleteRev != 2 {
		t.Fatalf("unexpected delete preset response: HTTP %d %s rev=%d", rec.Code, rec.Body, svc.lastDeleteRev)
	}
	for _, path := range []string{
		"/api/v1/projects/proj-1/record-presets/" + presetID,
		"/api/v1/projects/proj-1/record-presets/" + presetID + "?revision=0",
		"/api/v1/projects/proj-1/record-presets/" + presetID + "?revision=1&extra=1",
	} {
		rec = httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, path, nil))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for %s, got %d %s", path, rec.Code, rec.Body)
		}
	}
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodDelete, "/api/v1/projects/proj-1/record-presets/"+presetID+"?revision=1", strings.NewReader(`{}`))
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for delete with body, got %d %s", rec.Code, rec.Body)
	}
}
