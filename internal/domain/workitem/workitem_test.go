package workitem

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"ones.local/backend/internal/definitionkit/configmodel"
	"ones.local/backend/internal/platform/errs"
)

func TestNormalizeRecordCommentBodyAndMentions(t *testing.T) {
	body, err := normalizeRecordCommentBody("  hello world\nsecond line  ")
	if err != nil || body != "hello world\nsecond line" {
		t.Fatalf("normalizeRecordCommentBody = (%q, %v)", body, err)
	}
	for _, invalidBody := range []string{"", " \t\n ", "a\x00b", strings.Repeat("a", MaxRecordCommentBodyBytes+1)} {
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

func TestValidAttachmentFilename(t *testing.T) {
	for _, valid := range []string{"report.pdf", "镜头 甲.bin", "a_b-c.tar.gz"} {
		if !validAttachmentFilename(valid) {
			t.Fatalf("expected %q to be valid", valid)
		}
	}
	for _, rejected := range []string{"", "  ", ".", "..", "dir/file.txt", `dir\file.txt`, "bad\x00.txt", "bad\nline.txt", strings.Repeat("a", 256)} {
		if validAttachmentFilename(rejected) {
			t.Fatalf("expected %q to be rejected", rejected)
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
