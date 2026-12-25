package views

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	viewsbiz "github.com/AsterLabsHQ/aster-server/internal/biz/views"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
)

type stubWriteService struct {
	viewsbiz.Repo
	createdView      viewsmodel.SavedView
	createdBoard     viewsmodel.MetricBoard
	refreshedSnap    viewsmodel.MetricChartSnapshot
	relatedSettings  viewsmodel.RecordRelatedViewSettings
	lastProjectID    string
	lastViewID       string
	lastBoardScope   viewsmodel.MetricBoardScope
	lastSnapshotIn   viewsmodel.MetricChartSnapshotRefreshInput
	lastRelatedInput viewsmodel.RecordRelatedViewSettingsInput
	err              error
}

func (s *stubWriteService) CreateView(_ context.Context, _ viewsmodel.Actor, projectID string, input viewsmodel.ViewInput) (viewsmodel.SavedView, error) {
	s.lastProjectID = projectID
	if s.err != nil {
		return viewsmodel.SavedView{}, s.err
	}
	out := s.createdView
	out.ViewInput = input
	return out, nil
}

func (s *stubWriteService) CreateMetricBoard(_ context.Context, _ viewsmodel.Actor, scope viewsmodel.MetricBoardScope, input viewsmodel.MetricBoardInput) (viewsmodel.MetricBoard, error) {
	s.lastBoardScope = scope
	if s.err != nil {
		return viewsmodel.MetricBoard{}, s.err
	}
	out := s.createdBoard
	out.MetricBoardScope = scope
	out.Name = input.Name
	return out, nil
}

func (s *stubWriteService) RefreshMetricChartSnapshot(_ context.Context, _ viewsmodel.Actor, input viewsmodel.MetricChartSnapshotRefreshInput) (viewsmodel.MetricChartSnapshot, error) {
	s.lastSnapshotIn = input
	if s.err != nil {
		return viewsmodel.MetricChartSnapshot{}, s.err
	}
	return s.refreshedSnap, nil
}

func (s *stubWriteService) GetRecordRelatedViewSettings(_ context.Context, _ viewsmodel.Actor, projectID, _, viewID string) (viewsmodel.RecordRelatedViewSettings, error) {
	s.lastProjectID, s.lastViewID = projectID, viewID
	return s.relatedSettings, s.err
}

func (s *stubWriteService) PutRecordRelatedViewSettings(_ context.Context, _ viewsmodel.Actor, projectID, _, viewID string, input viewsmodel.RecordRelatedViewSettingsInput) (viewsmodel.RecordRelatedViewSettings, error) {
	s.lastProjectID, s.lastViewID, s.lastRelatedInput = projectID, viewID, input
	return s.relatedSettings, s.err
}

var testIdentifierRe = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)

func testWriteHooks() Hooks {
	validID := func(s string) bool { return testIdentifierRe.MatchString(s) }
	validateObjMembers := func(raw []byte, foldNames bool, visit func(string, json.RawMessage) error, nullableFields ...string) error {
		var m map[string]json.RawMessage
		if err := json.Unmarshal(raw, &m); err != nil || m == nil {
			return errors.New("expected JSON object")
		}
		nullable := map[string]bool{}
		for _, f := range nullableFields {
			nullable[f] = true
		}
		for k, v := range m {
			if strings.TrimSpace(string(v)) == "null" && !nullable[k] {
				return errors.New("null not allowed for " + k)
			}
			if visit != nil {
				if err := visit(k, v); err != nil {
					return err
				}
			}
		}
		return nil
	}
	return Hooks{
		JSONBodyLimit:             1 << 20,
		RecordValueJSONBodyLimit:  1 << 20,
		PanoramaViewJSONBodyLimit: 1 << 20,
		ReadJSON: func(ctx kratoshttp.Context, _ int64, dst any, validate func([]byte) error) bool {
			raw, err := io.ReadAll(ctx.Request().Body)
			if err != nil {
				_ = ctx.JSON(http.StatusBadRequest, map[string]string{"code": "invalid_json"})
				return false
			}
			if validate != nil {
				if err := validate(raw); err != nil {
					_ = ctx.JSON(http.StatusBadRequest, map[string]string{"code": "invalid_json", "message": err.Error()})
					return false
				}
			}
			dec := json.NewDecoder(bytes.NewReader(raw))
			dec.DisallowUnknownFields()
			if err := dec.Decode(dst); err != nil {
				_ = ctx.JSON(http.StatusBadRequest, map[string]string{"code": "invalid_json", "message": err.Error()})
				return false
			}
			return true
		},
		ValidateObject: func(raw []byte) error {
			return validateObjMembers(raw, false, nil)
		},
		ValidateObjectMembers: validateObjMembers,
		ValidateObjectProperties: func(raw []byte, allowed ...string) error {
			set := map[string]bool{}
			for _, a := range allowed {
				set[a] = true
			}
			return validateObjMembers(raw, false, func(k string, _ json.RawMessage) error {
				if !set[k] {
					return errors.New("unknown property: " + k)
				}
				return nil
			})
		},
		ValidIdentifier: validID,
		ValidIdentifiers: func(ids []string) bool {
			for _, id := range ids {
				if !validID(id) {
					return false
				}
			}
			return true
		},
		RequestHasBody: func(r *http.Request) bool { return r.ContentLength > 0 },
		ValidateRecordFilter: func(json.RawMessage) error {
			return nil
		},
		ValidateFormulaSort: func(json.RawMessage) error {
			return nil
		},
		ValidateFieldSorts: func(json.RawMessage) error {
			return nil
		},
		ValidateBusinessLine: func(json.RawMessage) error {
			return nil
		},
		ValidateTreeSettings: func(json.RawMessage) error {
			return nil
		},
		ValidateScheduleSettings: func(json.RawMessage, bool) error {
			return nil
		},
		ValidateWorkloadDefaults: func(json.RawMessage) error {
			return nil
		},
		ValidateMetricDisplay: func(json.RawMessage) error {
			return nil
		},
		ValidateTeamIDs: func(json.RawMessage) error {
			return nil
		},
		WriteError: func(ctx kratoshttp.Context, status int, code, message string) error {
			return ctx.JSON(status, map[string]string{"code": code, "message": message})
		},
		WriteJSONError: func(ctx kratoshttp.Context, err error) {
			_ = ctx.JSON(http.StatusBadRequest, map[string]string{"code": "invalid_json", "message": err.Error()})
		},
		HandleError: func(ctx kratoshttp.Context, _ string, err error) error {
			var problem *errs.Error
			if errors.As(err, &problem) {
				return ctx.JSON(problem.Status, map[string]string{"code": problem.Code, "message": problem.Message})
			}
			return ctx.JSON(http.StatusInternalServerError, map[string]string{"code": "internal", "message": err.Error()})
		},
	}
}

func TestWriteHandlerRoutesValidationAndEnsureService(t *testing.T) {
	subject, err := authz.NewMemberSubject("tenant-a", "member-a")
	if err != nil {
		t.Fatal(err)
	}
	actor := viewsmodel.Actor{Subject: subject, RequestID: "req-1"}
	const (
		boardID    = "019951e3-2c18-7000-8000-000000000021"
		chartID    = "019951e3-2c18-7000-8000-000000000011"
		snapshotID = "019951e3-2c18-7000-8000-000000000051"
		recordID   = "01961409-0ed9-720a-902a-100000000001"
	)
	stub := &stubWriteService{
		createdView:  viewsmodel.SavedView{ID: "view-1", CanEdit: true, SettingsRevision: viewsmodel.ProjectViewSettingsRevision(strings.Repeat("a", 64))},
		createdBoard: viewsmodel.MetricBoard{ID: boardID, Revision: 1},
		refreshedSnap: viewsmodel.MetricChartSnapshot{
			MetricChartSnapshotSummary: viewsmodel.MetricChartSnapshotSummary{ID: snapshotID, ChartRevision: 2},
			Available:                  true,
		},
		relatedSettings: viewsmodel.RecordRelatedViewSettings{
			ViewID: "deps", FormID: "detail", ConfigRevision: 3, Revision: 1, CanEdit: true,
		},
	}
	hooks := testWriteHooks()

	// Validation runs before nil-service failure.
	nilSrv := kratoshttp.NewServer()
	nilHandler := NewWriteHandler(nil, hooks)
	nilRoot := nilSrv.Route("/")
	nilRoot.Handle(http.MethodPost, "/open/v1/projects/{projectId}/views", func(ctx kratoshttp.Context) error {
		return nilHandler.CreateView(ctx, actor)
	})
	badRes := httptest.NewRecorder()
	nilSrv.ServeHTTP(badRes, httptest.NewRequest(http.MethodPost, "/open/v1/projects/proj-1/views", strings.NewReader(`{"unknown":true}`)))
	if badRes.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 validation error before nil service, got %d %s", badRes.Code, badRes.Body)
	}
	goodNilRes := httptest.NewRecorder()
	nilSrv.ServeHTTP(goodNilRes, httptest.NewRequest(http.MethodPost, "/open/v1/projects/proj-1/views", strings.NewReader(`{"name":"All","mode":"list","visibility":"shared"}`)))
	if goodNilRes.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 for nil service on valid request, got %d %s", goodNilRes.Code, goodNilRes.Body)
	}

	// Happy paths through WriteHandler with stub service.
	srv := kratoshttp.NewServer()
	h := NewWriteHandler(stub, hooks)
	root := srv.Route("/")
	root.Handle(http.MethodPost, "/open/v1/projects/{projectId}/views", func(ctx kratoshttp.Context) error {
		return h.CreateView(ctx, actor)
	})
	root.Handle(http.MethodPost, "/open/v1/spaces/{spaceId}/metric-boards", func(ctx kratoshttp.Context) error {
		return h.CreateMetricBoard(ctx, actor)
	})
	root.Handle(http.MethodPost, "/open/v1/metric-chart-snapshots:refresh", func(ctx kratoshttp.Context) error {
		return h.RefreshMetricChartSnapshot(ctx, actor)
	})
	root.Handle(http.MethodGet, "/open/v1/projects/{projectId}/records/{recordId}/related-views/{viewId}/settings", func(ctx kratoshttp.Context) error {
		return h.GetRecordRelatedViewSettings(ctx, actor)
	})
	root.Handle(http.MethodPut, "/open/v1/projects/{projectId}/records/{recordId}/related-views/{viewId}/settings", func(ctx kratoshttp.Context) error {
		return h.PutRecordRelatedViewSettings(ctx, actor)
	})

	// Create project view
	res := httptest.NewRecorder()
	srv.ServeHTTP(res, httptest.NewRequest(http.MethodPost, "/open/v1/projects/proj-1/views", strings.NewReader(`{"name":"All","mode":"list","visibility":"shared"}`)))
	if res.Code != http.StatusCreated || res.Header().Get("Location") != "/open/v1/projects/proj-1/views/view-1" || stub.lastProjectID != "proj-1" {
		t.Fatalf("CreateView failed: %d loc=%q body=%s", res.Code, res.Header().Get("Location"), res.Body)
	}

	// Create space metric board
	res = httptest.NewRecorder()
	srv.ServeHTTP(res, httptest.NewRequest(http.MethodPost, "/open/v1/spaces/space-1/metric-boards", strings.NewReader(`{"name":"Delivery KPI"}`)))
	if res.Code != http.StatusCreated || res.Header().Get("Location") != "/open/v1/metric-boards/"+boardID || stub.lastBoardScope != (viewsmodel.MetricBoardScope{SpaceID: "space-1"}) {
		t.Fatalf("CreateMetricBoard failed: %d loc=%q body=%s", res.Code, res.Header().Get("Location"), res.Body)
	}

	// Refresh metric chart snapshot
	res = httptest.NewRecorder()
	srv.ServeHTTP(res, httptest.NewRequest(http.MethodPost, "/open/v1/metric-chart-snapshots:refresh",
		strings.NewReader(`{"chart":{"kind":"project_view","chartId":"`+chartID+`","projectId":"proj-1","viewId":"view-1"},"chartRevision":2}`)))
	if res.Code != http.StatusCreated || res.Header().Get("Location") != "/open/v1/metric-chart-snapshots/"+snapshotID || stub.lastSnapshotIn.ChartRevision != 2 {
		t.Fatalf("RefreshMetricChartSnapshot failed: %d loc=%q body=%s", res.Code, res.Header().Get("Location"), res.Body)
	}

	// Related view settings get & put
	res = httptest.NewRecorder()
	srv.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/open/v1/projects/proj-1/records/"+recordID+"/related-views/deps/settings", nil))
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"viewId":"deps"`) {
		t.Fatalf("GetRecordRelatedViewSettings failed: %d %s", res.Code, res.Body)
	}
	res = httptest.NewRecorder()
	srv.ServeHTTP(res, httptest.NewRequest(http.MethodPut, "/open/v1/projects/proj-1/records/"+recordID+"/related-views/deps/settings",
		strings.NewReader(`{"expectedFormId":"detail","expectedConfigRevision":3,"expectedRevision":1,"resetToDefaults":true}`)))
	if res.Code != http.StatusOK || !stub.lastRelatedInput.ResetToDefaults {
		t.Fatalf("PutRecordRelatedViewSettings failed: %d %s", res.Code, res.Body)
	}

	// Exported helper validation checks.
	if _, err := DecodeMetricChartRefJSON(json.RawMessage(`{"kind":"metric_board","chartId":"` + chartID + `","boardId":"` + boardID + `"}`)); err != nil {
		t.Fatalf("DecodeMetricChartRefJSON rejected valid board ref: %v", err)
	}
	if _, err := DecodeMetricChartRefJSON(json.RawMessage(`{"kind":"metric_board","chartId":"bad","boardId":"` + boardID + `"}`)); err == nil {
		t.Fatal("DecodeMetricChartRefJSON accepted non-UUID chartId")
	}
	if err := hooks.ValidateTemplateSavedViewJSON([]byte(`{"name":"Shared","mode":"list","visibility":"shared"}`)); err != nil {
		t.Fatalf("ValidateTemplateSavedViewJSON rejected valid template view: %v", err)
	}
}

func TestValidateSavedViewQuickFiltersJSON(t *testing.T) {
	hooks := testWriteHooks()
	valid := `{"name":"List","mode":"list","visibility":"shared","typeId":"bug","quickFilters":[{"id":"qf1","name":"High","filter":{"fieldId":"priority","operator":"eq","value":"high"}}]}`
	if err := hooks.validateSavedViewJSON([]byte(valid), savedViewCreate); err != nil {
		t.Fatalf("valid quickFilters rejected: %v", err)
	}
	empty := `{"name":"List","mode":"list","visibility":"shared","quickFilters":[]}`
	if err := hooks.validateSavedViewJSON([]byte(empty), savedViewCreate); err != nil {
		t.Fatalf("empty quickFilters rejected: %v", err)
	}
	var eleven []string
	for i := 0; i < 11; i++ {
		id := string(rune('a' + i))
		eleven = append(eleven, `{"id":"qf-`+id+`","name":"Name `+id+`","filter":{"property":"status","operator":"is_set"}}`)
	}
	for _, raw := range []string{
		`{"name":"List","mode":"list","visibility":"shared","quickFilters":null}`,
		`{"name":"List","mode":"list","visibility":"shared","QuickFilters":[]}`,
		`{"name":"List","mode":"list","visibility":"shared","quickFilters":[` + strings.Join(eleven, ",") + `]}`,
		`{"name":"List","mode":"list","visibility":"shared","quickFilters":[{"id":"dup","name":"A","filter":{"property":"status","operator":"is_set"}},{"id":"dup","name":"B","filter":{"property":"status","operator":"is_set"}}]}`,
		`{"name":"List","mode":"list","visibility":"shared","quickFilters":[{"id":"a","name":"Same","filter":{"property":"status","operator":"is_set"}},{"id":"b","name":" Same ","filter":{"property":"status","operator":"is_set"}}]}`,
		`{"name":"List","mode":"list","visibility":"shared","quickFilters":[{"id":"a","name":"` + strings.Repeat("a", 61) + `","filter":{"property":"status","operator":"is_set"}}]}`,
		`{"name":"List","mode":"list","visibility":"shared","quickFilters":[{"id":"a","name":"NoFilter"}]}`,
		`{"name":"List","mode":"list","visibility":"shared","quickFilters":[{"id":"a","name":"Extra","filter":{"property":"status","operator":"is_set"},"extra":1}]}`,
	} {
		if err := hooks.validateSavedViewJSON([]byte(raw), savedViewCreate); err == nil {
			t.Errorf("invalid quickFilters payload accepted: %s", raw)
		}
	}
}
