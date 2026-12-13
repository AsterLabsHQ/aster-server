package server

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
)

type templateSimulationTestStore struct {
	definitionTestService
	templateID string
	input      definitionbiz.TemplateSimulationInput
}

func (s *templateSimulationTestStore) SimulateTemplateDraft(_ context.Context, _ definitionbiz.Actor, templateID string, input definitionbiz.TemplateSimulationInput) (definitionbiz.TemplateSimulationResult, error) {
	s.templateID, s.input = templateID, input
	return definitionbiz.TemplateSimulationResult{DraftRevision: input.DraftRevision, TypeID: input.TypeID, BusinessLineID: input.BusinessLineID, Mode: "status"}, nil
}

func TestTemplateSimulationRoute(t *testing.T) {
	repo := &templateSimulationTestStore{}
	server := signedInTestServer(t, repo)
	path := "/open/v1/templates/test-template/draft:simulate"
	for _, body := range []string{
		`{"draftRevision":2,"typeId":"issue","baseProjectRevision":4}`,
		`{"draftRevision":2,"typeId":"issue","roleDefaultBindings":{"routing":["demo"]}}`,
		`{"draftRevision":2,"typeId":"issue","steps":[null]}`,
		`{"draftRevision":2,"typeId":"issue","steps":[{"actorId":"demo","Action":"transition"}]}`,
		`{"draftRevision":2,"typeId":"issue","steps":[{"actorId":"demo","action":"transition","Action":"confirm"}]}`,
		`{"draftRevision":2,"typeId":"issue","businessLineId":null}`,
		`{"draftRevision":2,"typeId":"issue","businessLineId":""}`,
		`{"draftRevision":2,"typeId":"issue","businessLineId":"invalid id"}`,
		`{"draftRevision":2,"typeId":"issue","skipBusinessLineDefault":null}`,
		`{"draftRevision":2,"typeId":"issue","skipBusinessLineDefault":"true"}`,
		`{"draftRevision":2,"typeId":"issue","businessLineId":"design","skipBusinessLineDefault":true}`,
		`{"draftRevision":2,"typeId":"issue","roleAppearanceOverrides":{"qa":null}}`,
		`{"draftRevision":2,"typeId":"issue","roleAppearanceOverrides":{"qa":"true"}}`,
		`{"draftRevision":2,"typeId":"issue","roleAppearanceOverrides":{"qa":true,"qa":false}}`,
		`{"draftRevision":2,"typeId":"issue","nodeAssigneeBindings":{"routing":null}}`,
		`{"draftRevision":2,"typeId":"issue","nodeAssigneeBindings":{"routing":[],"routing":["demo"]}}`,
	} {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		res := httptest.NewRecorder()
		server.ServeHTTP(res, req)
		if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), "invalid_json") || repo.templateID != "" {
			t.Fatalf("invalid simulation request reached the store: %d %s", res.Code, res.Body.String())
		}
	}
	const valid = `{"draftRevision":2,"typeId":"issue","businessLineId":"design","values":{"note":null},"roleAppearanceOverrides":{"qa":true,"owner":false},"nodeAssigneeBindings":{"routing":["demo"]},"steps":[{"actorId":"demo","action":"transition","targetStatusId":"resolved"}]}`
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(valid))
	req.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()
	server.ServeHTTP(res, req)
	if res.Code != http.StatusOK || repo.templateID != "test-template" || repo.input.DraftRevision != 2 ||
		repo.input.BusinessLineID != "design" || !strings.Contains(res.Body.String(), `"businessLineId":"design"`) ||
		string(repo.input.Values["note"]) != "null" || len(repo.input.Steps) != 1 || repo.input.Steps[0].TargetStatusID != "resolved" ||
		len(repo.input.RoleAppearanceOverrides) != 2 || !repo.input.RoleAppearanceOverrides["qa"] || repo.input.RoleAppearanceOverrides["owner"] ||
		!slices.Equal(repo.input.NodeAssigneeBindings["routing"], []string{"demo"}) {
		t.Fatalf("simulation request lost input: %d %s %#v", res.Code, res.Body.String(), repo.input)
	}
	res = serveBusinessLineRequest(server, http.MethodPost, path, "", `{"draftRevision":2,"typeId":"issue","skipBusinessLineDefault":true}`)
	if res.Code != http.StatusOK || !repo.input.SkipBusinessLineDefault || repo.input.BusinessLineID != "" {
		t.Fatalf("business line omission did not reach simulation: %d %s %#v", res.Code, res.Body.String(), repo.input)
	}
}

func TestSimulationWorkTimeRegisteredTransport(t *testing.T) {
	template := &templateSimulationTestStore{}
	project := &projectDefinitionSimulationHTTPStore{}
	for _, tc := range []struct {
		name, path, projectFields string
		repo                      any
		steps                     func() []configmodel.TemplateSimulationStep
	}{
		{"template", "/open/v1/templates/allowed/draft:simulate", "", template,
			func() []configmodel.TemplateSimulationStep { return template.input.Steps }},
		{"project", "/open/v1/projects/allowed/definition-draft:simulate", `,"baseProjectRevision":4`, project,
			func() []configmodel.TemplateSimulationStep { return project.input.Steps }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := testServer(t, tc.repo)
			const step = `{"actorId":"sample","action":"confirm","nodeId":"review"`
			prefix := `{"draftRevision":2,"typeId":"issue"` + tc.projectFields + `,"steps":[` + step
			for _, invalid := range []string{
				`,"workTimeRegistered":null`, `,"workTimeRegistered":"true"`, `,"workTimeRegistered":1`,
				`,"WorkTimeRegistered":true`, `,"workTimeRegistered":false,"workTimeRegistered":true`,
			} {
				response := serveBusinessLineRequest(server, http.MethodPost, tc.path, testToken, prefix+invalid+`}]}`)
				if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"invalid_json"`) || len(tc.steps()) != 0 {
					t.Fatalf("malformed sample work-time proof reached simulation: HTTP %d %s", response.Code, response.Body)
				}
			}
			body := prefix + `,"workTimeRegistered":true},` + step + `,"workTimeRegistered":false},` + step + `}]}`
			response := serveBusinessLineRequest(server, http.MethodPost, tc.path, testToken, body)
			steps := tc.steps()
			if response.Code != http.StatusOK || len(steps) != 3 || !steps[0].WorkTimeRegistered || steps[1].WorkTimeRegistered || steps[2].WorkTimeRegistered {
				t.Fatalf("simulation changed sample work-time input: HTTP %d %s steps=%+v", response.Code, response.Body, steps)
			}
		})
	}
}

func TestSimulationReviewConclusionTransport(t *testing.T) {
	template := &templateSimulationTestStore{}
	project := &projectDefinitionSimulationHTTPStore{}
	for _, tc := range []struct {
		name, path, projectFields string
		repo                      any
		input                     func() configmodel.TemplateSimulationInput
	}{
		{"template", "/open/v1/templates/allowed/draft:simulate", "", template,
			func() configmodel.TemplateSimulationInput { return template.input }},
		{"project", "/open/v1/projects/allowed/definition-draft:simulate", `,"baseProjectRevision":4`, project,
			func() configmodel.TemplateSimulationInput { return project.input.TemplateSimulationInput }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := testServer(t, tc.repo)
			prefix := `{"draftRevision":2,"typeId":"issue"` + tc.projectFields
			for _, suffix := range []string{
				`,"taskDeliverableOutcomes":null`,
				`,"taskDeliverableOutcomes":[]`,
				`,"taskDeliverableOutcomes":{"invalid/id":"passed"}`,
				`,"taskDeliverableOutcomes":{"proof":"success"}`,
				`,"taskDeliverableOutcomes":{"proof":null}`,
				`,"taskDeliverableOutcomes":{"proof":"passed","proof":"failed"}`,
				`,"taskDeliverableOutcomes":` + simulationOutcomeMapJSON("binding", `"passed"`, 41),
				`,"nodeDeliverableOutcomes":` + simulationOutcomeMapJSON("node", `{}`, 51),
				`,"nodeDeliverableOutcomes":{"review":null}`,
				`,"nodeDeliverableOutcomes":{"bad/node":{}}`,
				`,"nodeDeliverableOutcomes":{"review":[]}`,
				`,"nodeDeliverableOutcomes":{"review":{},"review":{}}`,
				`,"nodeDeliverableOutcomes":{"review":{"proof":false}}`,
				`,"nodeDeliverableOutcomes":{"review":{"proof":null}}`,
				`,"nodeDeliverableOutcomes":{"review":{"proof":"passed","proof":"neutral"}}`,
				`,"steps":[{"action":"confirm","conclusionId":"x/y"}]`,
				`,"steps":[{"action":"confirm","conclusionId":""}]`,
				`,"steps":[{"action":"confirm","ConclusionId":"go"}]`,
				`,"steps":[{"action":"confirm","conclusionId":"go","conclusionId":"no"}]`,
				`,"steps":[{"action":"confirm","overallConclusionId":null}]`,
				`,"steps":[{"action":"confirm","overallConclusionId":1}]`,
				`,"steps":[{"action":"confirm","comment":null}]`,
				`,"steps":[{"action":"confirm","comment":["x"]}]`,
				`,"steps":[{"action":"confirm","comment":"a\u0000b"}]`,
				`,"steps":[{"action":"confirm","comment":"` + strings.Repeat("评", 1001) + `"}]`,
				`,"steps":[{"action":"transition","targetStatusId":"resolved","conclusionId":"go"}]`,
				`,"steps":[{"action":"return","nodeId":"review","targetNodeId":"start","reason":"补充材料","comment":"请复核"}]`,
			} {
				response := serveBusinessLineRequest(server, http.MethodPost, tc.path, testToken, prefix+suffix+`}`)
				if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"invalid_json"`) || tc.input().DraftRevision != 0 {
					t.Fatalf("malformed review simulation input reached the store: HTTP %d %s for %.160s", response.Code, response.Body, suffix)
				}
			}

			comment := strings.Repeat("评", 1000)
			body := prefix + `,"completedTaskDeliverableIds":["proof"],"taskDeliverableOutcomes":{"proof":"passed"},` +
				`"completedNodeDeliverableIds":{"review":["contract","security"]},` +
				`"nodeDeliverableOutcomes":{"review":{"contract":"neutral","security":"failed","unfinished":"failed"}},` +
				`"steps":[{"conclusionId":"go","comment":"` + comment + `","overallConclusionId":"risk",` +
				`"nodeId":"review","actorId":"sample","action":"confirm"}]}`
			response := serveBusinessLineRequest(server, http.MethodPost, tc.path, testToken, body)
			input := tc.input()
			if response.Code != http.StatusOK || input.DraftRevision != 2 || len(input.Steps) != 1 ||
				!maps.Equal(input.TaskDeliverableOutcomes, map[string]string{"proof": "passed"}) ||
				len(input.NodeDeliverableOutcomes) != 1 ||
				!maps.Equal(input.NodeDeliverableOutcomes["review"], map[string]string{"contract": "neutral", "security": "failed", "unfinished": "failed"}) {
				t.Fatalf("review simulation lost input: HTTP %d %s, decoded input: %+v", response.Code, response.Body, input)
			}
			if step := input.Steps[0]; step.ConclusionID != "go" || step.OverallConclusionID != "risk" || step.Comment != comment {
				t.Fatalf("review confirmation did not reach the store unchanged: %+v", step)
			}
		})
	}
}

func simulationOutcomeMapJSON(keyPrefix, value string, count int) string {
	members := make([]string, count)
	for index := range members {
		members[index] = fmt.Sprintf(`"%s-%d":%s`, keyPrefix, index, value)
	}
	return "{" + strings.Join(members, ",") + "}"
}
