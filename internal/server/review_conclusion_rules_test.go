package server

import (
	"net/http"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
)

func TestReviewConclusionRuleConfigurationTransport(t *testing.T) {
	const common = `"optionId":"stop","whenOptionIds":["go"]`
	cases := []struct {
		name, rule string
		valid      bool
	}{
		{"ratio zero", `{` + common + `,"comparison":"at_least","percent":0}`, true},
		{"ratio at one hundred", `{` + common + `,"comparison":"at_least","percent":100}`, true},
		{"ratio absent", `{` + common + `,"comparison":"at_least"}`, false},
		{"ratio null", `{` + common + `,"comparison":"more_than","percent":null}`, false},
		{"ratio string", `{` + common + `,"comparison":"at_least","percent":"50"}`, false},
		{"ratio over one hundred", `{` + common + `,"comparison":"more_than","percent":100}`, false},
		{"personal quorum", `{` + common + `,"comparison":"unanimous","quorum":2,"source":"personal"}`, true},
		{"zero quorum", `{` + common + `,"comparison":"veto","quorum":0}`, false},
		{"quorum null", `{` + common + `,"comparison":"veto","quorum":null}`, false},
		{"unexpected veto percent", `{` + common + `,"comparison":"veto","percent":0}`, false},
		{"unexpected unanimous percent", `{` + common + `,"comparison":"unanimous","percent":80}`, false},
		{"unknown comparison", `{` + common + `,"comparison":"anything"}`, false},
		{"element outcomes", `{"optionId":"stop","whenOptionIds":["failed","neutral"],"comparison":"veto","source":"elements","requiredElementsOnly":false}`, true},
		{"invalid element outcome", `{` + common + `,"comparison":"veto","source":"elements"}`, false},
		{"repeated outcomes", `{"optionId":"stop","whenOptionIds":["failed","failed"],"comparison":"veto","source":"elements"}`, false},
		{"unexpected required option", `{` + common + `,"comparison":"veto","requiredElementsOnly":false}`, false},
		{"unknown source", `{` + common + `,"comparison":"veto","source":"custom"}`, false},
		{"empty source", `{` + common + `,"comparison":"veto","source":""}`, false},
		{"case alias", `{` + common + `,"comparison":"unanimous","Quorum":1}`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			conclusion := `{"conclusion":{"rules":[` + tc.rule + `]}}`
			workflow := `{"workflows":[{"nodeFlow":{"nodes":[` + conclusion + `]}}]}`
			resource := `{"nodeResources":[` + conclusion + `]}`
			if err := validateConfigurationJSON([]byte(workflow)); (err == nil) != tc.valid {
				t.Fatalf("workflow conclusion validation = %v, want accepted=%t", err, tc.valid)
			}
			if err := (service{}).definitionHandler().ValidateTemplateDraftJSON([]byte(`{"definition":` + resource + `}`)); (err == nil) != tc.valid {
				t.Fatalf("template node resource conclusion validation = %v, want accepted=%t", err, tc.valid)
			}
		})
	}
}

func TestReviewConclusionRuleDraftPreservesPercentPresence(t *testing.T) {
	const path = "/open/v1/projects/allowed/definition-draft"
	const conclusion = `{"options":[{"id":"go","name":"Go","outcome":"passed"},{"id":"stop","name":"Stop","outcome":"failed"}],"overall":"rule","fallbackOptionId":"go","rules":[` +
		`{"optionId":"stop","whenOptionIds":["failed"],"comparison":"veto","source":"elements","requiredElementsOnly":true,"quorum":1},` +
		`{"optionId":"go","whenOptionIds":["go"],"comparison":"at_least","percent":0},` +
		`{"optionId":"go","whenOptionIds":["go"],"comparison":"unanimous","source":"personal","quorum":2}]}`
	const payload = `{"revision":0,"baseProjectRevision":4,"configuration":{"types":[],"fields":[],"roles":[],"relations":[],"forms":[],` +
		`"workflows":[{"id":"review","nodeFlow":{"nodes":[{"id":"signoff","completion":"all","conclusion":` + conclusion + `}]}}],` +
		`"nodeResources":[{"id":"resource","completion":"all","conclusion":` + conclusion + `}]}}`
	data := &projectDefinitionDraftHTTPStore{}
	response := serveBusinessLineRequest(testServer(t, data), http.MethodPut, path, testToken, payload)
	if response.Code != http.StatusOK || data.saves != 1 {
		t.Fatalf("draft did not accept the rule shapes: HTTP %d %s", response.Code, response.Body)
	}
	config := data.save.Configuration
	nodeRules := config.Workflows[0].NodeFlow.Nodes[0].Conclusion.Rules
	resourceRules := config.NodeResources[0].Conclusion.Rules
	for _, rules := range [][]configmodel.ProjectNodeConclusionRule{nodeRules, resourceRules} {
		if len(rules) != 3 ||
			rules[0].Percent != nil || rules[0].Quorum == nil || *rules[0].Quorum != 1 || !rules[0].RequiredElementsOnly ||
			rules[0].Source != configengine.NodeConclusionRuleSourceElements ||
			rules[1].Percent == nil || *rules[1].Percent != 0 || rules[1].Quorum != nil ||
			rules[2].Percent != nil || rules[2].Quorum == nil || *rules[2].Quorum != 2 {
			t.Fatalf("draft lost threshold presence or the rule inputs: %+v", rules)
		}
	}
	if strings.Count(response.Body.String(), `"percent":0`) != 2 || strings.Count(response.Body.String(), `"requiredElementsOnly":true`) != 2 {
		t.Fatalf("draft response changed the ratio or veto shape: %s", response.Body)
	}
}
