package store_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"ones.local/backend/internal/api"
	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/identityfixture"
	"ones.local/backend/internal/testworld/openplatformfixture"
)

const (
	testViewsMemberToken = identityfixture.MemberAccessTokenPrefix + "views_test_reader_token"
	testViewsAppToken    = openplatformfixture.ApplicationTokenPrefix + "views_test_reader_token"
)

type testViewsIdentity struct {
	*identityfixture.Service
	actor store.Principal
}

func (s testViewsIdentity) ResolveMemberAccessToken(_ context.Context, token string) (authz.Subject, error) {
	if token == testViewsMemberToken && !s.actor.IsApplication() {
		return s.actor.AuthorizationSubject()
	}
	return authz.Subject{}, &store.Error{Code: "unauthenticated", Status: http.StatusUnauthorized}
}

type testViewsOpenPlatform struct {
	*openplatformfixture.Service
	actor store.Principal
}

func (s testViewsOpenPlatform) ResolveApplicationToken(_ context.Context, token string) (authz.InstallationBearer, error) {
	if token == testViewsAppToken && s.actor.IsApplication() {
		if bearer, err := s.actor.InstallationBearer(); err == nil {
			return bearer, nil
		}
	}
	return authz.InstallationBearer{}, &store.Error{Code: "unauthenticated", Status: http.StatusUnauthorized}
}

type testViewsReader struct {
	t    *testing.T
	db   *sql.DB
	repo *store.Store
}

func newTestViewsReader(t *testing.T, db *sql.DB, repo *store.Store) testViewsReader {
	t.Helper()
	return testViewsReader{t: t, db: db, repo: repo}
}

func (r testViewsReader) do(ctx context.Context, actor store.Principal, method, path string, body any) (*httptest.ResponseRecorder, error) {
	srv := kratoshttp.NewServer()
	if err := api.Register(srv, r.repo, api.Config{
		PlainHTTP:    true,
		Identity:     testViewsIdentity{Service: identityServiceForTest(r.repo), actor: actor},
		OpenPlatform: testViewsOpenPlatform{Service: openplatformfixture.New(r.db), actor: actor},
		Views:        api.NewViewsReader(r.db),
		ViewsWrite:   viewsServiceForTest(r.repo),
		Schedule:     api.NewScheduleReader(r.db),
		Panorama:     api.NewPanoramaReader(r.db),
		Metrics:      api.NewMetricsReader(r.db),
	}); err != nil {
		return nil, err
	}
	var payload []byte
	if body != nil {
		var err error
		payload, err = json.Marshal(body)
		if err != nil {
			return nil, err
		}
	}
	req := httptest.NewRequestWithContext(ctx, method, path, bytes.NewReader(payload))
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if actor.IsApplication() {
		req.Header.Set("Authorization", "Bearer "+testViewsAppToken)
	} else {
		req.Header.Set("Authorization", "Bearer "+testViewsMemberToken)
	}
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		var problem struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &problem)
		return rec, &store.Error{Status: rec.Code, Code: problem.Code, Message: problem.Message}
	}
	return rec, nil
}

func savedViewFromSettings(ps store.ProjectViewSettings) store.SavedView {
	v := ps.SavedView
	v.SettingsRevision = ps.Revision
	v.MembershipRevision = ps.MembershipRevision
	v.LifecycleRevision = ps.LifecycleRevision
	v.CanAddFixedMembers = ps.CanAddFixedMembers
	return v
}

func (r testViewsReader) Views(ctx context.Context, actor store.Principal, projectID string) ([]store.SavedView, error) {
	path := "/open/v1/projects/" + url.PathEscape(projectID) + "/views"
	rec, err := r.do(ctx, actor, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	var payload struct {
		Items []store.ProjectViewSettings `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		return nil, err
	}
	result := make([]store.SavedView, 0, len(payload.Items))
	for _, item := range payload.Items {
		result = append(result, savedViewFromSettings(item))
	}
	return result, nil
}

func (r testViewsReader) View(ctx context.Context, actor store.Principal, projectID, viewID string) (store.SavedView, error) {
	path := "/open/v1/projects/" + url.PathEscape(projectID) + "/views/" + url.PathEscape(viewID)
	rec, err := r.do(ctx, actor, http.MethodGet, path, nil)
	if err != nil {
		return store.SavedView{}, err
	}
	var payload store.ProjectViewSettings
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		return store.SavedView{}, err
	}
	return savedViewFromSettings(payload), nil
}

func (r testViewsReader) QueryProjectViewTree(ctx context.Context, actor store.Principal, projectID, viewID string, input store.RecordTreeQuery) (store.RecordTreePage, error) {
	path := "/open/v1/projects/" + url.PathEscape(projectID) + "/views/" + url.PathEscape(viewID) + "/records:query-tree"
	rec, err := r.do(ctx, actor, http.MethodPost, path, input)
	if err != nil {
		return store.RecordTreePage{}, err
	}
	var payload struct {
		Rows []struct {
			Record struct {
				store.RecordQueryItem
				Revision store.WorkItemRevision `json:"revision"`
			} `json:"record"`
			ProjectID   string `json:"projectId"`
			Level       int    `json:"level"`
			ParentID    string `json:"parentId,omitempty"`
			ChildCount  int64  `json:"childCount"`
			HasChildren bool   `json:"hasChildren"`
			Context     bool   `json:"context"`
			ChildCursor string `json:"childCursor,omitempty"`
		} `json:"rows"`
		NextCursor     string                        `json:"nextCursor,omitempty"`
		Truncated      bool                          `json:"truncated"`
		ConfigRevision int64                         `json:"configRevision"`
		ViewRevision   store.ProjectViewReadRevision `json:"viewRevision,omitempty"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		return store.RecordTreePage{}, err
	}
	rows := make([]store.RecordTreeRow, 0, len(payload.Rows))
	for _, row := range payload.Rows {
		item := row.Record.RecordQueryItem
		item.WorkItemRevision = row.Record.Revision
		rows = append(rows, store.RecordTreeRow{
			Record:      item,
			ProjectID:   row.ProjectID,
			Level:       row.Level,
			ParentID:    row.ParentID,
			ChildCount:  row.ChildCount,
			HasChildren: row.HasChildren,
			Context:     row.Context,
			ChildCursor: row.ChildCursor,
		})
	}
	return store.RecordTreePage{
		Rows:           rows,
		NextCursor:     payload.NextCursor,
		Truncated:      payload.Truncated,
		ConfigRevision: payload.ConfigRevision,
		ViewRevision:   payload.ViewRevision,
	}, nil
}

type testScheduleQuery struct {
	store.RecordTreeQuery
	StartDate string `json:"startDate"`
	EndDate   string `json:"endDate"`
}

type testScheduleBar struct {
	Kind             string                           `json:"kind"`
	ProjectID        string                           `json:"projectId"`
	RecordID         string                           `json:"recordId"`
	PlanRootID       string                           `json:"planRootId,omitempty"`
	ActivityID       string                           `json:"activityId,omitempty"`
	NodeID           string                           `json:"nodeId,omitempty"`
	ParentID         string                           `json:"parentId,omitempty"`
	Title            string                           `json:"title"`
	Status           string                           `json:"status,omitempty"`
	StartDate        string                           `json:"startDate,omitempty"`
	EndDate          string                           `json:"endDate,omitempty"`
	EstimateMinutes  *int                             `json:"estimateMinutes,omitempty"`
	IsMilestone      bool                             `json:"isMilestone,omitempty"`
	Scheduled        bool                             `json:"scheduled"`
	ScheduleRequired bool                             `json:"scheduleRequired"`
	AssigneeIDs      []string                         `json:"assigneeIds,omitempty"`
	DateRangeFieldID string                           `json:"dateRangeFieldId,omitempty"`
	WorkItemRevision store.WorkItemRevision           `json:"revision,omitempty"`
	CriticalPath     *store.RecordPlanRowCriticalPath `json:"criticalPath,omitempty"`
}

type testScheduleEndpoint struct {
	ProjectID  string `json:"projectId"`
	PlanRootID string `json:"planRootId"`
	ActivityID string `json:"activityId"`
}

type testScheduleDependency struct {
	Predecessor    testScheduleEndpoint `json:"predecessor"`
	Target         testScheduleEndpoint `json:"target"`
	Kind           string               `json:"kind"`
	Source         string               `json:"source"`
	OffsetWorkdays *int                 `json:"offsetWorkdays,omitempty"`
	ScheduleLinked *bool                `json:"scheduleLinked,omitempty"`
}

type testScheduleCriticalPath struct {
	ProjectID  string `json:"projectId"`
	PlanRootID string `json:"planRootId"`
	Partial    bool   `json:"partial"`
}

type testSchedulePage struct {
	store.RecordTreePage
	Bars          []testScheduleBar          `json:"bars"`
	PeerBars      []testScheduleBar          `json:"peerBars"`
	Dependencies  []testScheduleDependency   `json:"dependencies"`
	CriticalPaths []testScheduleCriticalPath `json:"criticalPaths"`
}

func (r testViewsReader) QueryProjectViewSchedule(ctx context.Context, actor store.Principal, projectID, viewID string, input testScheduleQuery) (testSchedulePage, error) {
	path := "/open/v1/projects/" + url.PathEscape(projectID) + "/views/" + url.PathEscape(viewID) + "/records:query-schedule"
	rec, err := r.do(ctx, actor, http.MethodPost, path, input)
	if err != nil {
		return testSchedulePage{}, err
	}
	var payload struct {
		Rows []struct {
			Record struct {
				store.RecordQueryItem
				Revision store.WorkItemRevision `json:"revision"`
			} `json:"record"`
			ProjectID   string `json:"projectId"`
			Level       int    `json:"level"`
			ParentID    string `json:"parentId,omitempty"`
			ChildCount  int64  `json:"childCount"`
			HasChildren bool   `json:"hasChildren"`
			Context     bool   `json:"context"`
			ChildCursor string `json:"childCursor,omitempty"`
		} `json:"rows"`
		NextCursor     string                        `json:"nextCursor,omitempty"`
		Truncated      bool                          `json:"truncated"`
		ConfigRevision int64                         `json:"configRevision"`
		ViewRevision   store.ProjectViewReadRevision `json:"viewRevision,omitempty"`
		Bars           []testScheduleBar             `json:"bars"`
		PeerBars       []testScheduleBar             `json:"peerBars"`
		Dependencies   []testScheduleDependency      `json:"dependencies"`
		CriticalPaths  []testScheduleCriticalPath    `json:"criticalPaths"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		return testSchedulePage{}, err
	}
	rows := make([]store.RecordTreeRow, 0, len(payload.Rows))
	for _, row := range payload.Rows {
		item := row.Record.RecordQueryItem
		item.WorkItemRevision = row.Record.Revision
		rows = append(rows, store.RecordTreeRow{
			Record:      item,
			ProjectID:   row.ProjectID,
			Level:       row.Level,
			ParentID:    row.ParentID,
			ChildCount:  row.ChildCount,
			HasChildren: row.HasChildren,
			Context:     row.Context,
			ChildCursor: row.ChildCursor,
		})
	}
	return testSchedulePage{
		RecordTreePage: store.RecordTreePage{
			Rows:           rows,
			NextCursor:     payload.NextCursor,
			Truncated:      payload.Truncated,
			ConfigRevision: payload.ConfigRevision,
			ViewRevision:   payload.ViewRevision,
		},
		Bars:          payload.Bars,
		PeerBars:      payload.PeerBars,
		Dependencies:  payload.Dependencies,
		CriticalPaths: payload.CriticalPaths,
	}, nil
}
