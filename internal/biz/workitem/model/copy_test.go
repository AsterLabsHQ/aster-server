package model

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
)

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
	source := Record{
		ID:             "01961409-0ed9-720a-a02a-100000000099",
		TypeID:         "task",
		Title:          "Original",
		Status:         "done",
		WorkflowID:     "wf-b",
		BusinessLineID: "bl-1",
		AssigneeIDs:    []string{"alice", "departed"},
		Schedule:       &Schedule{StartDate: "2026-05-01", DueDate: "2026-05-05", EstimateMinutes: &estimate},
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
		fieldAccess := map[string]CopyFieldAccess{
			"description":   {Readable: true, Writable: true},
			"tags":          {Readable: true, Writable: true},
			"priority":      {Readable: true, Writable: true},
			"labels":        {Readable: true, Writable: true},
			"owner_member":  {Readable: true, Writable: true},
			"watchers":      {Readable: true, Writable: true},
			"files":         {Readable: true, Writable: true},
			"empty_files":   {Readable: true, Writable: true},
			"computed":      {Readable: true, Writable: true},
			"readonly":      {Readable: true, Writable: false},
			"removed_field": {Readable: true, Writable: false},
			"matrix":        {Readable: true, Writable: true},
		}
		plan := PlanRecordCopy(source, RecordCopyContext{
			Definition:          def,
			Kind:                kind,
			Admin:               false,
			FieldAccess:         fieldAccess,
			ActiveMembers:       activeMembers,
			ActiveBusinessLines: map[string]string{"bl-1": "line"},
			OwnerID:             "parent-1",
		})
		if plan.Input.Title != "Original" || plan.Input.TypeID != "task" || plan.Input.OwnerID != "parent-1" {
			t.Fatalf("unexpected identity fields: %+v", plan.Input)
		}
		if plan.Input.TaskTemplate == nil || !plan.Input.TaskTemplate.Skip {
			t.Fatalf("expected copy to skip task template, got %+v", plan.Input.TaskTemplate)
		}
		if !slices.Equal(plan.Input.AssigneeIDs, []string{"alice"}) {
			t.Fatalf("assignees = %v, want [alice]", plan.Input.AssigneeIDs)
		}
		if plan.Input.RoleAssignments != nil || plan.Input.RoleAppearanceOverrides != nil {
			t.Fatalf("non-admin should not pass RoleAssignments or overrides: %+v / %+v", plan.Input.RoleAssignments, plan.Input.RoleAppearanceOverrides)
		}
		if plan.Input.BusinessLineID != "bl-1" || plan.Input.WorkflowID != "wf-b" {
			t.Fatalf("businessLine=%q workflow=%q", plan.Input.BusinessLineID, plan.Input.WorkflowID)
		}
		if plan.Input.Schedule == nil || plan.Input.Schedule == source.Schedule || plan.Input.Schedule.EstimateMinutes == source.Schedule.EstimateMinutes ||
			*plan.Input.Schedule.EstimateMinutes != 90 || plan.Input.Schedule.StartDate != "2026-05-01" || plan.Input.Schedule.DueDate != "2026-05-05" {
			t.Fatalf("schedule not deep-copied: %+v", plan.Input.Schedule)
		}
		if string(plan.Input.Values["description"]) != `"Body text"` || string(plan.Input.Values["tags"]) != `["backend","urgent"]` {
			t.Fatalf("description/tags not preserved: %v", plan.Input.Values)
		}
		if string(plan.Input.Values["labels"]) != `["l1"]` || string(plan.Input.Values["watchers"]) != `["alice"]` {
			t.Fatalf("partial multi-value fields not sanitized: labels=%s watchers=%s", plan.Input.Values["labels"], plan.Input.Values["watchers"])
		}
		for _, omitted := range []string{"priority", "owner_member", "files", "empty_files", "computed", "readonly", "secret", "removed_field", "secret_orphan"} {
			if _, exists := plan.Input.Values[omitted]; exists {
				t.Fatalf("field %q should not be sent on create: %s", omitted, plan.Input.Values[omitted])
			}
		}
		wantDropped := []string{"files", "labels", "matrix", "owner_member", "priority", "removed_field", "watchers"}
		if !slices.Equal(plan.DroppedFieldIDs, wantDropped) {
			t.Fatalf("droppedFieldIDs = %v, want %v", plan.DroppedFieldIDs, wantDropped)
		}
	})

	t.Run("admin copies valid roles with overrides and respects hidden business line and workflow rules", func(t *testing.T) {
		overrideTitle := "Custom copy title"
		restrictedKind := kind
		restrictedKind.BusinessLineForm = &configmodel.ProjectBusinessLineForm{CreateMode: projectBusinessLineCreateHidden}
		restrictedKind.WorkflowSelectionRules = []configmodel.WorkflowSelectionRule{{ID: "r1", WorkflowID: "wf-a"}}
		plan := PlanRecordCopy(source, RecordCopyContext{
			Definition:          def,
			Kind:                restrictedKind,
			Admin:               true,
			ActiveMembers:       activeMembers,
			ActiveBusinessLines: map[string]string{"bl-1": "line"},
			TitleOverride:       &overrideTitle,
		})
		if plan.Input.Title != overrideTitle {
			t.Fatalf("title = %q, want %q", plan.Input.Title, overrideTitle)
		}
		if plan.Input.BusinessLineID != "" {
			t.Fatalf("hidden create business line must be omitted, got %q", plan.Input.BusinessLineID)
		}
		if plan.Input.WorkflowID != "" {
			t.Fatalf("workflow with selection rules must be omitted, got %q", plan.Input.WorkflowID)
		}
		wantRoles := map[string][]string{
			"lead":        {"alice"},
			"reviewer":    {"bob"},
			"manual-role": {"alice"},
		}
		if !reflect.DeepEqual(plan.Input.RoleAssignments, wantRoles) {
			t.Fatalf("RoleAssignments = %v, want %v", plan.Input.RoleAssignments, wantRoles)
		}
		if !reflect.DeepEqual(plan.Input.RoleAppearanceOverrides, map[string]bool{"manual-role": true}) {
			t.Fatalf("RoleAppearanceOverrides = %v", plan.Input.RoleAppearanceOverrides)
		}
		if string(plan.Input.Values["readonly"]) != `"keep-default"` {
			t.Fatalf("admin should carry readable/writable field value: %s", plan.Input.Values["readonly"])
		}
		if !slices.Contains(plan.DroppedFieldIDs, "secret") || !slices.Contains(plan.DroppedFieldIDs, "secret_orphan") {
			t.Fatalf("admin should see dropped restricted fields: %v", plan.DroppedFieldIDs)
		}
	})
}
