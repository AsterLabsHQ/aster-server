package planning

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
)

func TestDateRuleBindingsAndPersonalPlanAdapterRoutes(t *testing.T) {
	t.Parallel()
	const recordID = "01961409-0ed9-720a-902a-100000000001"
	const peerRecordID = "01961409-0ed9-720a-902a-100000000002"
	const recRev = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const planRev = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

	stub := &stubPlanningService{
		dateRuleBindings: planningmodel.ProjectCrossProjectDateRuleBindings{
			Revision:       1,
			ConfigRevision: 3,
			Bindings:       []planningmodel.CrossProjectDateRuleBinding{},
			Slots:          []planningmodel.ProjectCrossProjectDateRuleSlot{{WorkflowID: "flow", Key: "upstream"}},
		},
		personalPlan: planningmodel.RecordNodePersonalPlan{
			Mode:           planningmodel.NodeScheduleModePerPerson,
			ConfiguredMode: planningmodel.NodeScheduleModePerPerson,
			RecordRevision: recRev,
			Revision:       planRev,
		},
	}

	member, err := authz.NewMemberSubject("tenant-a", "member-a")
	if err != nil {
		t.Fatal(err)
	}
	actor := planningmodel.Actor{Subject: member, RequestID: "0123456789abcdef0123456789abcdef"}

	h := NewHandler(nil, WithService(stub))
	dateRoutes := h.DateRuleBindingsRoutes()
	planRoutes := h.PersonalPlanRoutes()
	if len(dateRoutes) != 2 || len(planRoutes) != 2 {
		t.Fatalf("unexpected route counts: date=%d plan=%d", len(dateRoutes), len(planRoutes))
	}
	if planRoutes[0].Entry.Credentials != authz.MemberOrInstallationCredentials ||
		len(planRoutes[0].Entry.ApplicationScopes) != 1 ||
		!slices.Equal(planRoutes[0].Entry.ApplicationScopes[0], []string{"work_items:read"}) {
		t.Fatalf("personal-plan GET authz metadata drifted: %+v", planRoutes[0].Entry)
	}
	if planRoutes[1].Entry.Credentials != authz.MemberCredentials ||
		dateRoutes[0].Entry.Credentials != authz.MemberCredentials ||
		dateRoutes[1].Entry.Credentials != authz.MemberCredentials {
		t.Fatal("member-only credential metadata drifted")
	}

	srv := kratoshttp.NewServer()
	root := srv.Route("/")
	for _, route := range append(dateRoutes, planRoutes...) {
		r := route
		root.Handle(r.Entry.Method, r.Entry.Path, func(ctx kratoshttp.Context) error {
			ctx.Response().Header().Set("X-Request-ID", actor.RequestID)
			return r.Handler(ctx, actor)
		})
	}

	// Date-rule bindings GET & PUT
	const bindingsPath = "/open/v1/projects/proj-a/cross-project-date-rule-bindings"
	res := httptest.NewRecorder()
	srv.ServeHTTP(res, httptest.NewRequest(http.MethodGet, bindingsPath, nil))
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"configRevision":3`) {
		t.Fatalf("date-rule bindings GET failed: %d %s", res.Code, res.Body)
	}

	putBody := `{"expectedRevision":1,"expectedConfigRevision":3,"bindings":[{"workflowId":"flow","key":"upstream","projectId":"peer","rootRecordId":"` + peerRecordID + `","activityId":"node:` + peerRecordID + `:build"}]}`
	req := httptest.NewRequest(http.MethodPut, bindingsPath, strings.NewReader(putBody))
	req.Header.Set("Content-Type", "application/json")
	res = httptest.NewRecorder()
	srv.ServeHTTP(res, req)
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"revision":2`) {
		t.Fatalf("date-rule bindings PUT failed: %d %s", res.Code, res.Body)
	}

	// Personal plan GET & PUT
	const planPath = "/open/v1/projects/proj-a/records/" + recordID + "/nodes/review/personal-plan"
	res = httptest.NewRecorder()
	srv.ServeHTTP(res, httptest.NewRequest(http.MethodGet, planPath, nil))
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"mode":"per_person"`) {
		t.Fatalf("personal-plan GET failed: %d %s", res.Code, res.Body)
	}

	modePut := httptest.NewRequest(http.MethodPut, planPath, strings.NewReader(`{"recordRevision":"`+recRev+`","revision":"`+planRev+`","mode":"dynamic"}`))
	modePut.Header.Set("Content-Type", "application/json")
	res = httptest.NewRecorder()
	srv.ServeHTTP(res, modePut)
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"mode":"dynamic"`) {
		t.Fatalf("personal-plan PUT mode failed: %d %s", res.Code, res.Body)
	}
}
