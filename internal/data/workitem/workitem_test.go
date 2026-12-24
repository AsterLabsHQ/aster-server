package workitem

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
)

func TestNormalizeRecordCommentBodyAndMentions(t *testing.T) {
	body, err := normalizeRecordCommentBody("  hello world\nsecond line  ")
	if err != nil || body != "hello world\nsecond line" {
		t.Fatalf("normalizeRecordCommentBody = (%q, %v)", body, err)
	}
	for _, invalidBody := range []string{"", " \t\n ", "a\x00b", strings.Repeat("a", workitembiz.MaxRecordCommentBodyBytes+1)} {
		_, err := normalizeRecordCommentBody(invalidBody)
		var domainErr *errs.Error
		if err == nil || !asError(err, &domainErr) || domainErr.Status != http.StatusBadRequest || domainErr.Code != "invalid_record_comment_body" {
			t.Fatalf("expected invalid_record_comment_body for %q, got %v", invalidBody, err)
		}
	}

	mentions, err := normalizeRecordCommentMentionIDs("author", []string{"zhou", "chen"})
	if err != nil || !reflect.DeepEqual(mentions, []string{"chen", "zhou"}) {
		t.Fatalf("normalizeRecordCommentMentionIDs = (%v, %v)", mentions, err)
	}
	for _, invalidMentions := range [][]string{
		{"author"},
		{"chen", "chen"},
		{"invalid id"},
	} {
		_, err := normalizeRecordCommentMentionIDs("author", invalidMentions)
		var domainErr *errs.Error
		if err == nil || !asError(err, &domainErr) || domainErr.Status != http.StatusBadRequest || domainErr.Code != "invalid_record_comment_mentions" {
			t.Fatalf("expected invalid_record_comment_mentions for %v, got %v", invalidMentions, err)
		}
	}
}

func TestAttachmentFieldRequiresCanonicalDistinctFileIDs(t *testing.T) {
	const id = "01961409-0ed9-720a-a02a-100000000001"
	ids, err := parseAttachmentFieldIDs(json.RawMessage(`["` + id + `"]`))
	if err != nil || len(ids) != 1 || ids[0] != id {
		t.Fatalf("attachment IDs = %v, %v", ids, err)
	}
	for _, raw := range []string{`["legacy-id"]`, `["` + strings.ToUpper(id) + `"]`, `["` + id + `","` + id + `"]`} {
		if _, err := parseAttachmentFieldIDs(json.RawMessage(raw)); err == nil {
			t.Fatalf("expected %s to be rejected", raw)
		}
	}
}

func TestProjectRoleDefaultKeyLimits(t *testing.T) {
	def := configmodel.ProjectDefinition{
		Roles: []configmodel.ProjectRoleDefinition{
			{ID: "single", Multiple: false},
			{ID: "multi", Multiple: true},
		},
		Types: []configmodel.ProjectWorkItemType{
			{
				ID: "task",
				RoleDefaultRules: []configmodel.RoleDefaultRule{
					{ID: "r1", RoleID: "multi", BindingKey: "shared"},
					{ID: "r2", RoleID: "single", BindingKey: "shared"},
					{ID: "r3", RoleID: "multi", BindingKey: "team"},
				},
			},
		},
		Workflows: []configmodel.ProjectWorkflow{
			{
				ID: "wf",
				NodeFlow: &configmodel.ProjectNodeFlow{
					Nodes: []configmodel.ProjectWorkflowNode{
						{
							ID:           "n1",
							AssigneeMode: nodeAssigneeModeDirect,
							AssigneeDefaults: &configmodel.NodeAssigneeDefaults{
								Mode: "first_match",
								Rules: []configmodel.NodeAssigneeDefaultRule{
									{ID: "nr1", BindingKey: "direct-team", Conditions: []configmodel.ProjectFormCondition{{FieldID: "f1", Equals: json.RawMessage(`true`)}}},
								},
								Fallback: &configmodel.NodeAssigneeDefaultSource{BindingKey: "shared"},
							},
						},
					},
				},
			},
		},
	}
	got := ProjectRoleDefaultKeyLimits(&def)
	want := map[string]int{"shared": 1, "team": 50, "direct-team": 50}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ProjectRoleDefaultKeyLimits = %v, want %v", got, want)
	}
}

func TestRecordLinkCursorAndRelatedViewNameTemplate(t *testing.T) {
	anchorID := "01961409-0ed9-720a-902a-100000000001"
	peerID := "01961409-0ed9-720a-902a-100000000002"
	link := workitembiz.Link{RelationID: "rel-a", SourceID: anchorID, TargetID: peerID}
	cursor, err := encodeRecordLinkCursor(link, "scope-1", 4, "state-1")
	if err != nil || cursor == "" {
		t.Fatalf("encodeRecordLinkCursor = (%q, %v)", cursor, err)
	}
	got, err := decodeRecordLinkCursor(workitembiz.RecordLinkQueryInput{Cursor: cursor}, anchorID, "scope-1", 4, "state-1")
	if err != nil || got != link {
		t.Fatalf("decodeRecordLinkCursor = (%+v, %v), want %+v", got, err, link)
	}
	// Revision change must fail closed with stale_record_link_cursor (409).
	_, err = decodeRecordLinkCursor(workitembiz.RecordLinkQueryInput{Cursor: cursor}, anchorID, "scope-1", 5, "state-1")
	var domainErr *errs.Error
	if !asError(err, &domainErr) || domainErr.Status != http.StatusConflict {
		t.Fatalf("expected 409 on revision mismatch, got %v", err)
	}
	// Name template substitutes title and custom fields safely.
	name := resolveRelatedViewName(configmodel.ProjectDetailRelatedView{
		Name: "Fallback",
		NameTemplate: []configmodel.ProjectRelatedViewNamePart{
			{RecordTitle: true},
			{Text: " · "},
			{FieldID: "module"},
		},
	}, "Asset A", func(fieldID string) string {
		if fieldID == "module" {
			return "Lighting"
		}
		return ""
	})
	if name != "Asset A · Lighting" {
		t.Fatalf("resolveRelatedViewName = %q", name)
	}
}

func TestPublicNodeSubmissionOutcome(t *testing.T) {
	cases := []struct {
		rawState   string
		diagnostic string
		wantState  string
		wantCode   string
		wantMsg    bool
	}{
		{"applied", "", "applied", "", false},
		{"pending", "", "pending", "", false},
		{"pending", "review_issues_open", "pending", "review_issues_open", true},
		{"pending", "intent_technical_failure", "pending", nodeSubmissionRetryPendingCode, true},
		{"pending", "unexpected_internal_db_error", "pending", nodeSubmissionRetryPendingCode, true},
		{"expired", "intent_expired", "rejected", "intent_expired", true},
		{"blocked", "intent_technical_failure_limit", "rejected", nodeSubmissionFailedCode, true},
		{"revoked", "intent_authority_changed", "rejected", "node_intent_authority_changed", true},
		{"revoked", "withdrawn", "rejected", "node_intent_withdrawn", true},
		{"revoked", "", "rejected", nodeSubmissionFailedCode, true},
		{"revoked", "pq: internal deadlock", "rejected", nodeSubmissionFailedCode, true},
	}
	for _, tc := range cases {
		state, code, msg := publicNodeSubmissionOutcome(tc.rawState, tc.diagnostic)
		if state != tc.wantState || code != tc.wantCode || (msg != "") != tc.wantMsg {
			t.Errorf("publicNodeSubmissionOutcome(%q, %q) = (%q, %q, %q), want (%q, %q, msg=%v)",
				tc.rawState, tc.diagnostic, state, code, msg, tc.wantState, tc.wantCode, tc.wantMsg)
		}
		if strings.Contains(msg, "deadlock") || strings.Contains(code, "deadlock") || strings.Contains(code, "internal_db") {
			t.Errorf("internal detail leaked for (%q, %q): %q / %q", tc.rawState, tc.diagnostic, code, msg)
		}
	}
}

func asError(err error, target **errs.Error) bool {
	if err == nil {
		return false
	}
	e, ok := err.(*errs.Error)
	if !ok {
		return false
	}
	*target = e
	return true
}
