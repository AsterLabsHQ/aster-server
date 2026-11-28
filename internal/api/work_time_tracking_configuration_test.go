package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"ones.local/backend/internal/store"
)

func TestWorkTimeTrackingConfigurationTransport(t *testing.T) {
	space := &spaceTestStore{}
	template := &projectTemplateTestStore{}
	project := &projectDefinitionDraftHTTPStore{}
	for _, writer := range []struct {
		name     string
		path     string
		data     Store
		wrap     func(string) string
		received func() *store.SpaceConfiguration
	}{
		{"space", "/open/v1/spaces/allowed/configuration/draft", space,
			func(configuration string) string { return configuration },
			func() *store.SpaceConfiguration { return &space.draft }},
		{"template", "/open/v1/templates/allowed/draft", template,
			func(configuration string) string {
				return `{"draftRevision":1,"name":"Delivery","spaceConfiguration":` + configuration + `}`
			},
			func() *store.SpaceConfiguration { return template.draft.SpaceConfiguration }},
		{"project definition", "/open/v1/projects/allowed/definition-draft", project,
			func(configuration string) string {
				return `{"revision":0,"baseProjectRevision":4,"configuration":` + configuration + `}`
			},
			func() *store.SpaceConfiguration { return &project.save.Configuration }},
	} {
		t.Run(writer.name, func(t *testing.T) {
			server := testServer(t, writer.data, false)
			const validMode = `,"workTimeTracking":"node"`
			const validFlag = `,"timeTrackingDisabled":true`
			const requiredFlag = `,"requireActualWorkTime":true`
			const trackUnscheduled = `,"trackUnscheduled":true`
			const enabledTeamWorkload = `,"actionPolicy":` + testEnabledTeamWorkload
			const emptyTeamWorkload = `,"actionPolicy":{"teamWorkload":{}}`
			const boundSchedule = `,"overallSchedule":` + testOverallSchedule
			for _, tc := range []struct {
				name, mode, flag string
				status           int
			}{
				{"valid", validMode, validFlag, http.StatusOK},
				{"legacy", "", "", http.StatusOK},
				{"required", validMode, requiredFlag, http.StatusOK},
				{"explicit false", validMode, `,"requireActualWorkTime":false`, http.StatusOK},
				{"track unscheduled", "", trackUnscheduled, http.StatusOK},
				{"track unscheduled disabled", "", `,"trackUnscheduled":false`, http.StatusOK},
				{"null unscheduled tracking", "", `,"trackUnscheduled":null`, http.StatusBadRequest},
				{"quoted unscheduled tracking", "", `,"trackUnscheduled":"true"`, http.StatusBadRequest},
				{"numeric unscheduled tracking", "", `,"trackUnscheduled":1`, http.StatusBadRequest},
				{"aliased unscheduled tracking", "", `,"TrackUnscheduled":true`, http.StatusBadRequest},
				{"duplicate unscheduled tracking", "", trackUnscheduled + `,"trackUnscheduled":false`, http.StatusBadRequest},
				{"team workload", enabledTeamWorkload, "", http.StatusOK},
				{"admin team workload", emptyTeamWorkload, "", http.StatusOK},
				{"null team workload", `,"actionPolicy":{"teamWorkload":null}`, "", http.StatusBadRequest},
				{"ambiguous team workload", `,"actionPolicy":{"teamWorkload":{},"TeamWorkload":{}}`, "", http.StatusBadRequest},
				{"unknown team workload selector", `,"actionPolicy":{"teamWorkload":{"members":["viewer"]}}`, "", http.StatusBadRequest},
				{"overall schedule", boundSchedule, "", http.StatusOK},
				{"null overall schedule", `,"overallSchedule":null`, "", http.StatusBadRequest},
				{"aliased overall schedule", `,"OverallSchedule":` + testOverallSchedule, "", http.StatusBadRequest},
				{"unspecified schedule role", `,"overallSchedule":{"dateRangeFieldId":"release-dates","estimateFieldId":"effort"}`, "", http.StatusBadRequest},
				{"duplicate schedule role", `,"overallSchedule":{"dateRangeFieldId":"release-dates","estimateFieldId":"effort","roleIds":["lead","lead"]}`, "", http.StatusBadRequest},
				{"null mode", `,"workTimeTracking":null`, validFlag, http.StatusBadRequest},
				{"empty mode", `,"workTimeTracking":""`, validFlag, http.StatusBadRequest},
				{"numeric mode", `,"workTimeTracking":1`, validFlag, http.StatusBadRequest},
				{"aliased mode", `,"WorkTimeTracking":"node"`, validFlag, http.StatusBadRequest},
				{"duplicate mode", validMode + validMode, validFlag, http.StatusBadRequest},
				{"null flag", validMode, `,"timeTrackingDisabled":null`, http.StatusBadRequest},
				{"quoted flag", validMode, `,"timeTrackingDisabled":"true"`, http.StatusBadRequest},
				{"aliased flag", validMode, `,"TimeTrackingDisabled":true`, http.StatusBadRequest},
				{"duplicate flag", validMode, validFlag + validFlag, http.StatusBadRequest},
				{"null requirement", validMode, `,"requireActualWorkTime":null`, http.StatusBadRequest},
				{"quoted requirement", validMode, `,"requireActualWorkTime":"true"`, http.StatusBadRequest},
				{"aliased requirement", validMode, `,"RequireActualWorkTime":true`, http.StatusBadRequest},
				{"duplicate requirement", validMode, requiredFlag + requiredFlag, http.StatusBadRequest},
			} {
				t.Run(tc.name, func(t *testing.T) {
					body := writer.wrap(`{"revision":1,"types":[{"id":"story","key":"story","name":"Story"` + tc.mode +
						`}],"fields":[],"roles":[],"relations":[],"workflows":[{"id":"flow","nodeFlow":{"nodes":[{"id":"review","name":"Review"` +
						tc.flag + `}]}}],"forms":[]}`)
					response := serveWorkTimeTrackingConfiguration(server, writer.path, body)
					if response.Code != tc.status {
						t.Fatalf("configuration writer returned HTTP %d: %s", response.Code, response.Body)
					}
					if tc.status != http.StatusOK {
						if !strings.Contains(response.Body.String(), `"code":"invalid_json"`) {
							t.Fatalf("malformed policy escaped request validation: %s", response.Body)
						}
						return
					}
					configuration := writer.received()
					if configuration == nil || len(configuration.Types) != 1 || len(configuration.Workflows) != 1 ||
						configuration.Workflows[0].NodeFlow == nil || len(configuration.Workflows[0].NodeFlow.Nodes) != 1 {
						t.Fatalf("definition payload was not delivered: %+v", configuration)
					}
					wantMode := ""
					if tc.mode == validMode {
						wantMode = "node"
					}
					if got := configuration.Types[0].WorkTimeTracking; got != wantMode {
						t.Errorf("type tracking mode %q, want %q", got, wantMode)
					}
					if got := configuration.Workflows[0].NodeFlow.Nodes[0].TimeTrackingDisabled; got != (tc.flag == validFlag) {
						t.Errorf("node tracking flag %t for %s", got, tc.flag)
					}
					if got := configuration.Workflows[0].NodeFlow.Nodes[0].RequireActualWorkTime; got != (tc.flag == requiredFlag) {
						t.Errorf("node work time requirement %t for %s", got, tc.flag)
					}
					if got := configuration.Workflows[0].NodeFlow.Nodes[0].TrackUnscheduled; got != (tc.flag == trackUnscheduled) {
						t.Errorf("unscheduled tracking flag %t for %s", got, tc.flag)
					}
					nodeJSON, err := json.Marshal(configuration.Workflows[0].NodeFlow.Nodes[0])
					if err != nil || strings.Contains(string(nodeJSON), `"trackUnscheduled"`) != (tc.flag == trackUnscheduled) {
						t.Errorf("unscheduled tracking did not round-trip or omit its default: %v %s", err, nodeJSON)
					}
					if tc.mode == enabledTeamWorkload || tc.mode == emptyTeamWorkload {
						assertTransportTeamWorkloadRule(t, configuration.Types[0].ActionPolicy, tc.mode == enabledTeamWorkload)
					}
					if tc.mode == boundSchedule {
						assertTransportOverallSchedule(t, configuration.Types[0].OverallSchedule)
					}
				})
			}
		})
	}
}

const testOverallSchedule = `{"dateRangeFieldId":"release-dates","estimateFieldId":"effort","roleIds":["lead","developer"]}`

func assertTransportOverallSchedule(t *testing.T, binding *store.WorkItemOverallSchedule) {
	t.Helper()
	if binding == nil || binding.DateRangeFieldID != "release-dates" || binding.EstimateFieldID != "effort" ||
		!slices.Equal(binding.RoleIDs, []string{"lead", "developer"}) {
		t.Fatalf("overall schedule references changed in transport: %+v", binding)
	}
}

func TestOverallScheduleProjectConfigTransport(t *testing.T) {
	data := &configurationTestStore{}
	server := testServer(t, data, false)
	const path = "/open/v1/projects/allowed/configuration"
	const prefix = `{"revision":2,"types":[{"id":"story",`
	const suffix = `}],"relations":[]}`
	for _, member := range []string{
		`"overallSchedule":null`, `"overallSchedule":{}`, `"overallSchedule":[]`, `"OverallSchedule":` + testOverallSchedule,
		`"overallSchedule":` + testOverallSchedule + `,"overallSchedule":` + testOverallSchedule,
		`"overallSchedule":{"dateRangeFieldId":"release-dates","estimateFieldId":null,"roleIds":["lead"]}`,
		`"overallSchedule":{"dateRangeFieldId":"release-dates","estimateFieldId":"effort","roleIds":[null]}`,
		`"overallSchedule":{"dateRangeFieldId":"release-dates","estimateFieldId":"effort","roleIds":["lead"],"mode":"manual"}`,
	} {
		response := serveWorkTimeTrackingConfiguration(server, path, prefix+member+suffix)
		if response.Code != http.StatusBadRequest || len(data.published.Types) != 0 ||
			!strings.Contains(response.Body.String(), `"code":"invalid_json"`) {
			t.Fatalf("malformed overall schedule reached Store: HTTP %d %s", response.Code, response.Body)
		}
	}
	response := serveWorkTimeTrackingConfiguration(server, path, prefix+`"overallSchedule":`+testOverallSchedule+suffix)
	if response.Code != http.StatusOK || len(data.published.Types) != 1 || !strings.Contains(response.Body.String(), `"overallSchedule":`+testOverallSchedule) {
		t.Fatalf("round-tripped project config lost its overall schedule: HTTP %d %s", response.Code, response.Body)
	}
	assertTransportOverallSchedule(t, data.published.Types[0].OverallSchedule)
}

type overallScheduleSchemaHTTPStore struct{ testStore }

func (s *overallScheduleSchemaHTTPStore) ProjectRecordSchema(context.Context, store.Principal, string) (store.ProjectRecordSchema, error) {
	return store.ProjectRecordSchema{ConfigRevision: 2, Types: []store.RecordSchemaType{
		{ID: "visible", OverallSchedule: &store.WorkItemOverallSchedule{
			DateRangeFieldID: "release-dates", EstimateFieldID: "effort", RoleIDs: []string{"lead", "developer"},
		}},
		{ID: "hidden-binding"},
	}}, nil
}

func TestOverallScheduleRecordSchemaTransport(t *testing.T) {
	server := testServer(t, &overallScheduleSchemaHTTPStore{}, false)
	response := serveBusinessLineRequest(server, http.MethodGet, "/open/v1/projects/allowed/record-schema", testToken, "")
	var schema store.ProjectRecordSchema
	if err := json.Unmarshal(response.Body.Bytes(), &schema); err != nil || response.Code != http.StatusOK || len(schema.Types) != 2 {
		t.Fatalf("unexpected record schema: HTTP %d %v %s", response.Code, err, response.Body)
	}
	assertTransportOverallSchedule(t, schema.Types[0].OverallSchedule)
	if schema.Types[1].OverallSchedule != nil || strings.Count(response.Body.String(), `"overallSchedule"`) != 1 {
		t.Fatalf("record schema did not omit an unavailable schedule binding: %s", response.Body)
	}
}

const testEnabledTeamWorkload = `{"teamWorkload":{"projectEditors":true,"creator":true,"assignees":true,"applications":false,"roleIds":["developer"],"groupIds":["workload-readers"]}}`

func assertTransportTeamWorkloadRule(t *testing.T, policy *store.WorkItemActionPolicy, enabledSelectors bool) {
	t.Helper()
	if policy == nil || policy.TeamWorkload == nil {
		t.Fatalf("team workload rule was omitted: %+v", policy)
	}
	rule := policy.TeamWorkload
	if rule.ProjectEditors != enabledSelectors || rule.Creator != enabledSelectors || rule.Assignees != enabledSelectors || rule.Applications {
		t.Fatalf("team workload member selectors changed: %+v", rule)
	}
	if enabledSelectors {
		if !slices.Equal(rule.RoleIDs, []string{"developer"}) || !slices.Equal(rule.GroupIDs, []string{"workload-readers"}) {
			t.Fatalf("team workload role/group selectors changed: %+v", rule)
		}
	} else if len(rule.RoleIDs) != 0 || len(rule.GroupIDs) != 0 {
		t.Fatalf("empty rule unexpectedly gained selectors: %+v", rule)
	}
}

func TestProjectConfigTeamWorkloadTransport(t *testing.T) {
	const path = "/open/v1/projects/allowed/configuration"
	repo := &configurationTestStore{}
	server := testServer(t, repo, false)
	send := func(policy string) *httptest.ResponseRecorder {
		return serveWorkTimeTrackingConfiguration(server, path, `{"revision":2,"types":[{"id":"story","actionPolicy":`+policy+`}],"relations":[]}`)
	}
	for _, invalid := range []string{
		`{"teamWorkload":null}`,
		`{"teamWorkload":[]}`,
		`{"TeamWorkload":{}}`,
		`{"teamWorkload":{},"teamWorkload":{}}`,
		`{"teamWorkload":{"applications":null}}`,
		`{"teamWorkload":{"roleIds":"developer"}}`,
		`{"teamWorkload":{}},"actionPolicy":null`,
		`null,"actionPolicy":{"teamWorkload":{}}`,
	} {
		res := send(invalid)
		if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), `"code":"invalid_json"`) || len(repo.published.Types) != 0 {
			t.Fatalf("malformed team workload policy reached Store: HTTP %d %s", res.Code, res.Body)
		}
	}
	res := send(testEnabledTeamWorkload)
	if res.Code != http.StatusOK || len(repo.published.Types) != 1 || !strings.Contains(res.Body.String(), `"teamWorkload":{`) {
		t.Fatalf("team workload action policy did not round-trip: HTTP %d %s", res.Code, res.Body)
	}
	assertTransportTeamWorkloadRule(t, repo.published.Types[0].ActionPolicy, true)
	res = send(`{"teamWorkload":{},"teamWorkTime":null}`)
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"teamWorkload":{}`) {
		t.Fatalf("admin-only workload or legacy null sibling was lost: HTTP %d %s", res.Code, res.Body)
	}
	assertTransportTeamWorkloadRule(t, repo.published.Types[0].ActionPolicy, false)
	res = send(`{"teamWorkTime":null}`)
	if res.Code != http.StatusOK || strings.Contains(res.Body.String(), `"teamWorkload"`) {
		t.Fatalf("a legacy write unexpectedly configured team workload: HTTP %d %s", res.Code, res.Body)
	}
}

func TestProjectConfigRecordRecyclePolicyTransport(t *testing.T) {
	const path = "/open/v1/projects/allowed/configuration"
	repo := &configurationTestStore{}
	server := testServer(t, repo, false)
	send := func(policy string) *httptest.ResponseRecorder {
		return serveWorkTimeTrackingConfiguration(server, path, `{"revision":2,"types":[{"id":"story","actionPolicy":`+policy+`}],"relations":[]}`)
	}
	for _, invalid := range []string{
		`{"delete":null}`,
		`{"recover":[]}`,
		`{"Delete":{}}`,
		`{"recover":{},"recover":{}}`,
		`{"recover":{"applications":null}}`,
		`{"delete":{"creator":true,"Creator":false}}`,
		`{"recover":{"members":["editor"]}}`,
		`{"recover":{}},"actionPolicy":null`,
		`null,"actionPolicy":{"delete":{}}`,
	} {
		res := send(invalid)
		if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), `"code":"invalid_json"`) || len(repo.published.Types) != 0 {
			t.Fatalf("malformed recycle action policy reached Store: HTTP %d %s", res.Code, res.Body)
		}
	}
	res := send(`{"delete":{"creator":true,"roleIds":["lead"]},"recover":{"assignees":true,"groupIds":["recovery-editors"]},"restore":null}`)
	if res.Code != http.StatusOK || len(repo.published.Types) != 1 || !strings.Contains(res.Body.String(), `"recover":{`) {
		t.Fatalf("recycle action policies did not round-trip: HTTP %d %s", res.Code, res.Body)
	}
	policy := repo.published.Types[0].ActionPolicy
	if policy == nil || policy.Delete == nil || !policy.Delete.Creator || !slices.Equal(policy.Delete.RoleIDs, []string{"lead"}) ||
		policy.Recover == nil || !policy.Recover.Assignees || !slices.Equal(policy.Recover.GroupIDs, []string{"recovery-editors"}) || policy.Restore != nil {
		t.Fatalf("recycle action selectors changed: %+v", policy)
	}
}

func TestProjectConfigWorkTimeTrackingTransport(t *testing.T) {
	const path = "/open/v1/projects/allowed/configuration"
	data := &configurationTestStore{}
	server := testServer(t, data, false)
	for _, mode := range []string{"disabled", "work_item", "node", "all"} {
		body := `{"revision":2,"types":[{"id":"story","workTimeTracking":"` + mode + `"}],"relations":[]}`
		response := serveWorkTimeTrackingConfiguration(server, path, body)
		if response.Code != http.StatusOK || len(data.published.Types) != 1 ||
			data.published.Types[0].WorkTimeTracking != mode || !strings.Contains(response.Body.String(), `"workTimeTracking":"`+mode+`"`) {
			t.Fatalf("mode %q failed to round-trip: HTTP %d %s", mode, response.Code, response.Body)
		}
	}
	for _, invalid := range []string{
		`"workTimeTracking":null`,
		`"workTimeTracking":""`,
		`"workTimeTracking":1`,
		`"WorkTimeTracking":"node"`,
		`"workTimeTracking":"all","workTimeTracking":"node"`,
	} {
		body := `{"revision":2,"types":[{"id":"story",` + invalid + `}],"relations":[]}`
		response := serveWorkTimeTrackingConfiguration(server, path, body)
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"invalid_json"`) {
			t.Fatalf("invalid mode %s reached domain configuration: HTTP %d %s", invalid, response.Code, response.Body)
		}
	}
}

func serveWorkTimeTrackingConfiguration(server http.Handler, path, body string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPut, path, strings.NewReader(body))
	request.Header.Set("Authorization", "Bearer "+testToken)
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	return response
}
