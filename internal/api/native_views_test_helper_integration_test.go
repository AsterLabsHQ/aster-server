package api_test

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
	queryschedule "ones.local/backend/internal/app/query/schedule"
	queryviews "ones.local/backend/internal/app/query/views"
	"ones.local/backend/internal/contracts/viewscontract"
	domainidentity "ones.local/backend/internal/domain/identity"
	"ones.local/backend/internal/domain/openplatform"
	"ones.local/backend/internal/kernel/authz"
	"ones.local/backend/internal/kernel/configmodel"
	"ones.local/backend/internal/platform/errs"
	"ones.local/backend/internal/tools/testworld"
	"ones.local/backend/internal/tools/testworld/identityfixture"
	"ones.local/backend/internal/tools/testworld/openplatformfixture"
	"ones.local/backend/internal/tools/testworld/projectfixture"
)

const (
	testViewsMemberToken = identityfixture.MemberAccessTokenPrefix + "views_test_reader_token"
	testViewsAppToken    = openplatformfixture.ApplicationTokenPrefix + "views_test_reader_token"
)

type testViewsIdentity struct {
	*domainidentity.Service
	actor testworld.Actor
}

func (s testViewsIdentity) ResolveMemberAccessToken(_ context.Context, tenantID, token string) (authz.Subject, error) {
	if token == testViewsMemberToken && tenantID == s.actor.TenantID && !s.actor.IsApplication() {
		return s.actor.AuthorizationSubject()
	}
	return authz.Subject{}, &errs.Error{Code: "unauthenticated", Status: http.StatusUnauthorized}
}

type testViewsOpenPlatform struct {
	*openplatform.Service
	actor testworld.Actor
}

func (s testViewsOpenPlatform) ResolveApplicationToken(_ context.Context, token string) (authz.InstallationBearer, error) {
	if token == testViewsAppToken && s.actor.IsApplication() {
		if bearer, err := s.actor.InstallationBearer(); err == nil {
			return bearer, nil
		}
	}
	return authz.InstallationBearer{}, &errs.Error{Code: "unauthenticated", Status: http.StatusUnauthorized}
}

type testViewsReader struct {
	db   *sql.DB
	repo *projectfixture.World
}

func newTestViewsReader(t *testing.T, db *sql.DB, repo *projectfixture.World) testViewsReader {
	t.Helper()
	return testViewsReader{db: db, repo: repo}
}

func (r testViewsReader) do(ctx context.Context, actor testworld.Actor, method, path string, body any) (*httptest.ResponseRecorder, error) {
	srv := kratoshttp.NewServer()
	if err := api.Register(srv, tenantHTTPConfig(r.db, api.Config{
		PlainHTTP:    true,
		Identity:     testViewsIdentity{Service: r.repo.Identity, actor: actor},
		OpenPlatform: testViewsOpenPlatform{Service: r.repo.OpenPlatform, actor: actor},
		Views:        api.NewViewsReader(r.db),
		ViewsWrite:   r.repo.Views,
		Schedule:     api.NewScheduleReader(r.db),
		Panorama:     api.NewPanoramaReader(r.db),
		Metrics:      api.NewMetricsReader(r.db),
	}, r.repo.Identity)); err != nil {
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
	host, err := orgHostForFixture(ctx, r.repo.Identity, actor.TenantID)
	if err != nil {
		return nil, err
	}
	req.Host = host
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
		return rec, &errs.Error{Status: rec.Code, Code: problem.Code, Message: problem.Message}
	}
	return rec, nil
}

func savedViewFromSettings(ps viewscontract.ProjectViewSettings) viewscontract.SavedView {
	v := ps.SavedView
	v.SettingsRevision = ps.Revision
	v.MembershipRevision = ps.MembershipRevision
	v.LifecycleRevision = ps.LifecycleRevision
	v.CanAddFixedMembers = ps.CanAddFixedMembers
	return v
}

func (r testViewsReader) Views(ctx context.Context, actor testworld.Actor, projectID string) ([]viewscontract.SavedView, error) {
	path := "/open/v1/projects/" + url.PathEscape(projectID) + "/views"
	rec, err := r.do(ctx, actor, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	var payload struct {
		Items []viewscontract.ProjectViewSettings `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		return nil, err
	}
	result := make([]viewscontract.SavedView, 0, len(payload.Items))
	for _, item := range payload.Items {
		result = append(result, savedViewFromSettings(item))
	}
	return result, nil
}

func (r testViewsReader) View(ctx context.Context, actor testworld.Actor, projectID, viewID string) (viewscontract.SavedView, error) {
	path := "/open/v1/projects/" + url.PathEscape(projectID) + "/views/" + url.PathEscape(viewID)
	rec, err := r.do(ctx, actor, http.MethodGet, path, nil)
	if err != nil {
		return viewscontract.SavedView{}, err
	}
	var payload viewscontract.ProjectViewSettings
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		return viewscontract.SavedView{}, err
	}
	return savedViewFromSettings(payload), nil
}

func (r testViewsReader) QueryProjectViewTree(ctx context.Context, actor testworld.Actor, projectID, viewID string, input queryviews.TreeQuery) (queryviews.TreePage, error) {
	path := "/open/v1/projects/" + url.PathEscape(projectID) + "/views/" + url.PathEscape(viewID) + "/records:query-tree"
	rec, err := r.do(ctx, actor, http.MethodPost, path, input)
	if err != nil {
		return queryviews.TreePage{}, err
	}
	var output queryviews.TreePage
	err = json.Unmarshal(rec.Body.Bytes(), &output)
	return output, err
}

func (r testViewsReader) QueryProjectViewSchedule(ctx context.Context, actor testworld.Actor, projectID, viewID string, input queryschedule.Query) (queryschedule.Page, error) {
	path := "/open/v1/projects/" + url.PathEscape(projectID) + "/views/" + url.PathEscape(viewID) + "/records:query-schedule"
	rec, err := r.do(ctx, actor, http.MethodPost, path, input)
	if err != nil {
		return queryschedule.Page{}, err
	}
	var output queryschedule.Page
	err = json.Unmarshal(rec.Body.Bytes(), &output)
	return output, err
}

func viewFixtureRollupDefinition() configmodel.ProjectDefinition {
	viaGate := []configmodel.ProjectRollupHop{{RelationID: "portfolio-gates", Direction: "forward"}, {RelationID: "work-gates", Direction: "reverse"}}
	direct := []configmodel.ProjectRollupHop{{RelationID: "portfolio-work", Direction: "forward"}}
	return configmodel.ProjectDefinition{
		Revision: 1,
		Types: []configmodel.ProjectWorkItemType{
			{ID: "portfolio", Key: "portfolio", Name: "组合"},
			{ID: "gate", Key: "gate", Name: "审批入口", Visibility: "participants"},
			{ID: "work", Key: "work", Name: "工作项", RoleIDs: []string{"finance"}, WorkflowIDs: []string{"delivery"}, DefaultWorkflowID: "delivery",
				FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "amount", ReadRoleIDs: []string{"finance"}}}},
			{ID: "task", Key: "task", Name: "子任务", IsTask: true},
			{ID: "other-task", Key: "other-task", Name: "其他子任务", IsTask: true},
		},
		Fields: []configmodel.ProjectField{{ID: "amount", Key: "amount", Name: "金额", Kind: "number"}},
		Roles:  []configmodel.ProjectRoleDefinition{{ID: "finance", Key: "finance", Name: "财务"}},
		Workflows: []configmodel.ProjectWorkflow{{ID: "delivery", Key: "delivery", Name: "交付", InitialStatusID: "waiting",
			Statuses: []configmodel.WorkflowStatus{{ID: "waiting", Name: "未开始", Category: "todo"}, {ID: "doing", Name: "进行中", Category: "in_progress"},
				{ID: "finished", Name: "已完成", Category: "done"}},
			Transitions: []configmodel.ProjectWorkflowTransition{{From: "waiting", To: "doing"}, {From: "waiting", To: "finished"}},
		}},
		Relations: []configmodel.Relation{
			{ID: "portfolio-gates", Name: "组合的入口", ReverseName: "入口的组合", SourceTypeID: "portfolio", TargetTypeID: "gate"},
			{ID: "work-gates", Name: "工作的入口", ReverseName: "入口的工作", SourceTypeID: "work", TargetTypeID: "gate"},
			{ID: "portfolio-work", Name: "组合的工作", ReverseName: "工作的组合", SourceTypeID: "portfolio", TargetTypeID: "work"},
		},
		Rollups: []configmodel.ProjectRollup{
			{ID: "visible-count", Name: "关联工作数", SourceTypeID: "portfolio", Path: viaGate, Operation: "count"},
			{ID: "visible-amount", Name: "关联金额", SourceTypeID: "portfolio", Path: viaGate, Operation: "sum", FieldID: "amount"},
			{ID: "visible-status", Name: "关联状态分类", SourceTypeID: "portfolio", Path: viaGate, Operation: "status_counts"},
			{ID: "direct-count", Name: "直接工作数", SourceTypeID: "portfolio", Path: direct, Operation: "count"},
			{ID: "direct-amount", Name: "直接金额", SourceTypeID: "portfolio", Path: direct, Operation: "sum", FieldID: "amount"},
			{ID: "children-count", Name: "子任务数量", SourceTypeID: "portfolio", Path: []configmodel.ProjectRollupHop{{Kind: "children", TypeID: "task"}}, Operation: "count"},
		},
	}
}
