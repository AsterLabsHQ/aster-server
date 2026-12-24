package workitem

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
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

func TestNodeSubmissionOutcomeHidesTechnicalFailures(t *testing.T) {
	for _, test := range [][4]string{
		{"applied", "", "applied", ""},
		{"pending", "", "pending", ""},
		{"pending", "review_issues_open", "pending", "review_issues_open"},
		{"pending", "intent_technical_failure", "pending", ""},
		{"blocked", "intent_technical_failure_limit", "rejected", "node_submission_failed"},
		{"expired", "intent_expired", "rejected", "intent_expired"},
		{"revoked", "role_removed", "rejected", "role_removed"},
		{"revoked", "", "rejected", "node_submission_failed"},
	} {
		if state, code := nodeSubmissionOutcome(test[0], test[1]); state != test[2] || code != test[3] {
			t.Errorf("%s %q: got %s %q, want %s %q", test[0], test[1], state, code, test[2], test[3])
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

func TestPlanRecordCopySelectionAndSanitization(t *testing.T) {
	const fileID = "01961409-0ed9-720a-a02a-100000000001"
	estimate := 90
	kind := configmodel.ProjectWorkItemType{
		ID:          "task",
		Key:         "task",
		Name:        "Task",
		IsTask:      true,
		RoleIDs:     []string{"lead", "reviewer", "manual-role"},
		WorkflowIDs: []string{"wf-a", "wf-b"},
		RoleAppearancePolicies: map[string]configmodel.RoleAppearancePolicy{
			"manual-role": {Mode: roleAppearanceManual, AllowOverride: true},
		},
		FieldBindings: []configmodel.ProjectFieldBinding{
			{FieldID: "description"},
			{FieldID: "tags"},
			{FieldID: "priority"},
			{FieldID: "labels"},
			{FieldID: "owner_member"},
			{FieldID: "watchers"},
			{FieldID: "files"},
			{FieldID: "empty_files"},
			{FieldID: "computed"},
			{FieldID: "readonly"},
			{FieldID: "secret"},
			{FieldID: "matrix"},
		},
	}
	def := configmodel.ProjectDefinition{
		Types: []configmodel.ProjectWorkItemType{kind},
		Roles: []configmodel.ProjectRoleDefinition{
			{ID: "lead", Multiple: false},
			{ID: "reviewer", Multiple: true},
			{ID: "manual-role", Multiple: false},
		},
		Fields: []configmodel.ProjectField{
			{ID: "description", Kind: "rich_text"},
			{ID: "tags", Kind: "tags"},
			{ID: "priority", Kind: "select", Options: []configmodel.Option{{ID: "p1", Label: "P1"}}},
			{ID: "labels", Kind: "multi_select", Options: []configmodel.Option{{ID: "l1", Label: "L1"}}},
			{ID: "owner_member", Kind: "member"},
			{ID: "watchers", Kind: "multi_member"},
			{ID: "files", Kind: "attachment"},
			{ID: "empty_files", Kind: "attachment"},
			{ID: "computed", Kind: "formula"},
			{ID: "readonly", Kind: "text"},
			{ID: "secret", Kind: "select", Options: []configmodel.Option{{ID: "s1", Label: "S1"}}},
			{ID: "matrix", Kind: "compound", Children: []configmodel.CompoundFieldChild{
				{ID: "step", Kind: "text", Required: true},
				{ID: "opt", Kind: "select", Options: []configmodel.Option{{ID: "ok", Label: "OK"}}},
				{ID: "who", Kind: "member"},
			}},
		},
	}
	source := workitembiz.Record{
		ID:             "01961409-0ed9-720a-a02a-100000000099",
		TypeID:         "task",
		Title:          "Original",
		Status:         "done",
		WorkflowID:     "wf-b",
		BusinessLineID: "bl-1",
		AssigneeIDs:    []string{"alice", "departed"},
		Schedule:       &workitemmodel.Schedule{StartDate: "2026-05-01", DueDate: "2026-05-05", EstimateMinutes: &estimate},
		RoleAssignments: map[string][]string{
			"lead":        {"alice", "bob"},
			"reviewer":    {"bob", "departed"},
			"manual-role": {"alice"},
			"removed":     {"alice"},
		},
		Values: map[string]json.RawMessage{
			"description":   json.RawMessage(`"Body text"`),
			"tags":          json.RawMessage(`["backend","urgent"]`),
			"priority":      json.RawMessage(`"removed-opt"`),
			"labels":        json.RawMessage(`["l1","gone"]`),
			"owner_member":  json.RawMessage(`"departed"`),
			"watchers":      json.RawMessage(`["alice","departed"]`),
			"files":         json.RawMessage(`["` + fileID + `"]`),
			"empty_files":   json.RawMessage(`[]`),
			"computed":      json.RawMessage(`42`),
			"readonly":      json.RawMessage(`"keep-default"`),
			"secret":        json.RawMessage(`"removed-secret-opt"`),
			"removed_field": json.RawMessage(`"orphan"`),
			"secret_orphan": json.RawMessage(`"hidden-orphan"`),
			"matrix":        json.RawMessage(`[{"step":"one","opt":"ok","who":"alice","stale":"x"},{"step":"two","opt":"gone","who":"departed"}]`),
		},
	}
	activeMembers := map[string]bool{"alice": true, "bob": true}

	t.Run("non-admin hides unreadable fields, omits readonly fields and role assignments", func(t *testing.T) {
		fieldAccess := map[string]recordCopyFieldAccess{
			"description":   {readable: true, writable: true},
			"tags":          {readable: true, writable: true},
			"priority":      {readable: true, writable: true},
			"labels":        {readable: true, writable: true},
			"owner_member":  {readable: true, writable: true},
			"watchers":      {readable: true, writable: true},
			"files":         {readable: true, writable: true},
			"empty_files":   {readable: true, writable: true},
			"computed":      {readable: true, writable: true},
			"readonly":      {readable: true, writable: false},
			"removed_field": {readable: true, writable: false},
			"matrix":        {readable: true, writable: true},
		}
		plan := planRecordCopy(source, recordCopyContext{
			definition:         def,
			kind:               kind,
			admin:              false,
			fieldAccess:        fieldAccess,
			activeMembers:      activeMembers,
			businessLineActive: true,
			ownerID:            "parent-1",
		})
		if plan.input.Title != "Original" || plan.input.TypeID != "task" || plan.input.OwnerID != "parent-1" {
			t.Fatalf("unexpected identity fields: %+v", plan.input)
		}
		if plan.input.TaskTemplate == nil || !plan.input.TaskTemplate.Skip {
			t.Fatalf("expected copy to skip task template, got %+v", plan.input.TaskTemplate)
		}
		if !slices.Equal(plan.input.AssigneeIDs, []string{"alice"}) {
			t.Fatalf("assignees = %v, want [alice]", plan.input.AssigneeIDs)
		}
		if plan.input.RoleAssignments != nil || plan.input.RoleAppearanceOverrides != nil {
			t.Fatalf("non-admin should not pass RoleAssignments or overrides: %+v / %+v", plan.input.RoleAssignments, plan.input.RoleAppearanceOverrides)
		}
		if plan.input.BusinessLineID != "bl-1" || plan.input.WorkflowID != "wf-b" {
			t.Fatalf("businessLine=%q workflow=%q", plan.input.BusinessLineID, plan.input.WorkflowID)
		}
		if plan.input.Schedule == nil || plan.input.Schedule == source.Schedule || plan.input.Schedule.EstimateMinutes == source.Schedule.EstimateMinutes ||
			*plan.input.Schedule.EstimateMinutes != 90 || plan.input.Schedule.StartDate != "2026-05-01" || plan.input.Schedule.DueDate != "2026-05-05" {
			t.Fatalf("schedule not deep-copied: %+v", plan.input.Schedule)
		}
		if string(plan.input.Values["description"]) != `"Body text"` || string(plan.input.Values["tags"]) != `["backend","urgent"]` {
			t.Fatalf("description/tags not preserved: %v", plan.input.Values)
		}
		if string(plan.input.Values["labels"]) != `["l1"]` || string(plan.input.Values["watchers"]) != `["alice"]` {
			t.Fatalf("partial multi-value fields not sanitized: labels=%s watchers=%s", plan.input.Values["labels"], plan.input.Values["watchers"])
		}
		for _, omitted := range []string{"priority", "owner_member", "files", "empty_files", "computed", "readonly", "secret", "removed_field", "secret_orphan"} {
			if _, exists := plan.input.Values[omitted]; exists {
				t.Fatalf("field %q should not be sent on create: %s", omitted, plan.input.Values[omitted])
			}
		}
		wantDropped := []string{"files", "labels", "matrix", "owner_member", "priority", "removed_field", "watchers"}
		if !slices.Equal(plan.droppedFieldIDs, wantDropped) {
			t.Fatalf("droppedFieldIDs = %v, want %v", plan.droppedFieldIDs, wantDropped)
		}
	})

	t.Run("admin copies valid roles with overrides and respects hidden business line and workflow rules", func(t *testing.T) {
		overrideTitle := "Custom copy title"
		restrictedKind := kind
		restrictedKind.BusinessLineForm = &configmodel.ProjectBusinessLineForm{CreateMode: projectBusinessLineCreateHidden}
		restrictedKind.WorkflowSelectionRules = []configmodel.WorkflowSelectionRule{{ID: "r1", WorkflowID: "wf-a"}}
		plan := planRecordCopy(source, recordCopyContext{
			definition:         def,
			kind:               restrictedKind,
			admin:              true,
			activeMembers:      activeMembers,
			businessLineActive: true,
			titleOverride:      &overrideTitle,
		})
		if plan.input.Title != overrideTitle {
			t.Fatalf("title = %q, want %q", plan.input.Title, overrideTitle)
		}
		if plan.input.BusinessLineID != "" {
			t.Fatalf("hidden create business line must be omitted, got %q", plan.input.BusinessLineID)
		}
		if plan.input.WorkflowID != "" {
			t.Fatalf("workflow with selection rules must be omitted, got %q", plan.input.WorkflowID)
		}
		wantRoles := map[string][]string{
			"lead":        {"alice"},
			"reviewer":    {"bob"},
			"manual-role": {"alice"},
		}
		if !reflect.DeepEqual(plan.input.RoleAssignments, wantRoles) {
			t.Fatalf("RoleAssignments = %v, want %v", plan.input.RoleAssignments, wantRoles)
		}
		if !reflect.DeepEqual(plan.input.RoleAppearanceOverrides, map[string]bool{"manual-role": true}) {
			t.Fatalf("RoleAppearanceOverrides = %v", plan.input.RoleAppearanceOverrides)
		}
		if string(plan.input.Values["readonly"]) != `"keep-default"` {
			t.Fatalf("admin should carry readable/writable field value: %s", plan.input.Values["readonly"])
		}
		if !slices.Contains(plan.droppedFieldIDs, "secret") || !slices.Contains(plan.droppedFieldIDs, "secret_orphan") {
			t.Fatalf("admin should see dropped restricted fields: %v", plan.droppedFieldIDs)
		}
	})
}
