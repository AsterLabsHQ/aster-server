package store

import (
	"errors"
	"slices"
	"testing"
)

func TestWorkItemOverallScheduleValidatesDraftAndPublication(t *testing.T) {
	for _, test := range []struct {
		name   string
		change func(*SpaceConfiguration)
	}{
		{"missing date field", func(config *SpaceConfiguration) { config.Types[0].OverallSchedule.DateRangeFieldID = "" }},
		{"wrong date kind", func(config *SpaceConfiguration) { config.Fields[0].Kind = "date" }},
		{"wrong estimate kind", func(config *SpaceConfiguration) { config.Fields[1].Kind = "percentage" }},
		{"unbound estimate", func(config *SpaceConfiguration) { config.Types[0].FieldBindings = config.Types[0].FieldBindings[:1] }},
		{"missing roles", func(config *SpaceConfiguration) { config.Types[0].OverallSchedule.RoleIDs = nil }},
		{"duplicate roles", func(config *SpaceConfiguration) { config.Types[0].OverallSchedule.RoleIDs = []string{"owner", "owner"} }},
		{"unbound role", func(config *SpaceConfiguration) { config.Types[0].RoleIDs = []string{"owner"} }},
		{"undefined role", func(config *SpaceConfiguration) { config.Roles = config.Roles[:1] }},
		{"task-owned native schedule", func(config *SpaceConfiguration) { config.Types[0].IsTask = true }},
	} {
		t.Run(test.name, func(t *testing.T) {
			config := workItemOverallScheduleFixture()
			test.change(&config)
			requireOverallScheduleError(t, normalizeSpaceConfiguration(&config), "invalid_work_item_overall_schedule")
			var issues []string
			visitSpacePublicationIssues(config, func(err error, _ TemplatePublicationLocation) bool {
				var issue *Error
				if errors.As(err, &issue) {
					issues = append(issues, issue.Code)
				}
				return false
			})
			if !slices.Contains(issues, "invalid_work_item_overall_schedule") {
				t.Fatalf("publication did not report an invalid schedule: %v", issues)
			}
		})
	}
}

func TestWorkItemOverallScheduleRejectsMaterializedTask(t *testing.T) {
	definition := workItemOverallScheduleFixture()
	managed := materializeProjectRelease(SpaceRelease{SpaceReleaseSummary: SpaceReleaseSummary{Revision: 1}, Configuration: definition})
	managed.Types[0].IsTask = true
	_, err := normalizeConfigWithCatalog(managed, true, &definition)
	requireOverallScheduleError(t, err, "invalid_work_item_overall_schedule")

	managed.Types[0].OverallSchedule = nil
	if _, err := normalizeConfigWithCatalog(managed, true, &definition); err != nil {
		t.Fatalf("task without an overall schedule must remain valid: %v", err)
	}
}

func TestWorkItemOverallScheduleMaterializationAndCompatibility(t *testing.T) {
	definition := workItemOverallScheduleFixture()
	if err := normalizeSpaceConfiguration(&definition); err != nil {
		t.Fatal(err)
	}
	managed := materializeProjectRelease(SpaceRelease{SpaceReleaseSummary: SpaceReleaseSummary{Revision: 1}, Configuration: definition})
	if err := validateProjectOverallSchedule(managed.Types[0], &definition); err != nil {
		t.Fatal(err)
	}
	assertOverallSchedule(t, managed.Types[0].OverallSchedule, "window", "minutes", []string{"owner", "reviewer"})
	if managed.Types[0].OverallSchedule == definition.Types[0].OverallSchedule {
		t.Fatal("materialized schedule must not share its configuration pointer with a release")
	}

	legacy := managed
	legacy.Types = slices.Clone(managed.Types)
	legacy.Types[0].OverallSchedule = nil
	if err := checkManagedProjectConfig(managed, legacy); err != nil {
		t.Fatal(err)
	}
	assertOverallSchedule(t, legacy.Types[0].OverallSchedule, "window", "minutes", []string{"owner", "reviewer"})
	legacy.Types[0].OverallSchedule.RoleIDs = []string{"reviewer", "owner"}
	if err := checkManagedProjectConfig(managed, legacy); err != nil {
		t.Fatal(err)
	}
	legacy.Types[0].OverallSchedule.RoleIDs = []string{"reviewer"}
	requireOverallScheduleError(t, checkManagedProjectConfig(managed, legacy), "project_config_managed_by_space")
	legacy.SpaceReleaseRevision = 0
	_, err := normalizeConfig(legacy)
	requireOverallScheduleError(t, err, "invalid_work_item_overall_schedule")
}

func TestWorkItemOverallScheduleComponentImportAndSchemaPermissions(t *testing.T) {
	config := workItemOverallScheduleFixture()
	original := config.Types[0].OverallSchedule
	component := spaceImportComponents(config)[0]
	mapped := rewriteSpaceImportComponent(component, map[SpaceDefinitionRef]string{
		{Kind: "field", ID: "window"}:  "target-window",
		{Kind: "field", ID: "minutes"}: "target-minutes",
		{Kind: "role", ID: "owner"}:    "target-owner",
		{Kind: "role", ID: "reviewer"}: "target-reviewer",
	}, component.Key, component.Name)
	assertOverallSchedule(t, mapped.Definition.(SpaceType).OverallSchedule, "target-window", "target-minutes", []string{"target-owner", "target-reviewer"})
	assertOverallSchedule(t, original, "window", "minutes", []string{"reviewer", "owner"})
	for _, ref := range []SpaceDefinitionRef{
		{Kind: "field", ID: "target-window"}, {Kind: "field", ID: "target-minutes"},
		{Kind: "role", ID: "target-owner"}, {Kind: "role", ID: "target-reviewer"},
	} {
		if !slices.Contains(mapped.Dependencies, ref) {
			t.Fatalf("import dropped overall schedule dependency %+v", ref)
		}
	}

	config.Types[0].FieldBindings[1].ReadGroupIDs = []string{"schedule-readers"}
	release := SpaceRelease{SpaceReleaseSummary: SpaceReleaseSummary{Revision: 1}, Configuration: config}
	materialized := materializeProjectRelease(release)
	hidden := projectRecordSchema(1, materialized.Types, nil, &release, false, nil)
	if hidden.Types[0].OverallSchedule != nil {
		t.Fatal("schema exposed an overall schedule pointing to a hidden field")
	}
	readable := projectRecordSchema(1, materialized.Types, nil, &release, false, []string{"schedule-readers"})
	assertOverallSchedule(t, readable.Types[0].OverallSchedule, "window", "minutes", []string{"reviewer", "owner"})
}

func workItemOverallScheduleFixture() SpaceConfiguration {
	return SpaceConfiguration{
		Types: []SpaceType{{ID: "delivery", Key: "delivery", Name: "Delivery",
			RoleIDs: []string{"owner", "reviewer"}, FieldBindings: []SpaceFieldBinding{{FieldID: "window"}, {FieldID: "minutes"}},
			OverallSchedule: &WorkItemOverallSchedule{DateRangeFieldID: "window", EstimateFieldID: "minutes", RoleIDs: []string{"reviewer", "owner"}}}},
		Fields: []SpaceField{{ID: "window", Key: "window", Name: "Window", Kind: "date_range"},
			{ID: "minutes", Key: "minutes", Name: "Minutes", Kind: "number"}},
		Roles: []SpaceRole{{ID: "owner", Key: "owner", Name: "Owner"}, {ID: "reviewer", Key: "reviewer", Name: "Reviewer"}},
	}
}

func requireOverallScheduleError(t *testing.T, err error, code string) {
	t.Helper()
	var issue *Error
	if !errors.As(err, &issue) || issue.Code != code {
		t.Fatalf("expected %s, got %v", code, err)
	}
}

func assertOverallSchedule(t *testing.T, schedule *WorkItemOverallSchedule, dates, minutes string, roles []string) {
	t.Helper()
	if schedule == nil || schedule.DateRangeFieldID != dates || schedule.EstimateFieldID != minutes || !slices.Equal(schedule.RoleIDs, roles) {
		t.Fatalf("unexpected schedule %+v", schedule)
	}
}
