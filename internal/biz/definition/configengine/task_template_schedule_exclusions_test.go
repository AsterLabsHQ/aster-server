package configengine

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
)

func TestTaskTemplateScheduleExclusions(t *testing.T) {
	predecessors := []string{"second", "first", "third"}
	exclusions := []string{"second", "first"}
	item := TaskTemplateItem{
		ID: "review", DependsOn: predecessors, ScheduleExcludedPredecessorIDs: exclusions,
	}
	if err := normalizeTaskTemplateScheduleExclusions(&item); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(item.ScheduleExcludedPredecessorIDs, []string{"first", "second"}) ||
		!slices.Equal(item.DependsOn, []string{"second", "first", "third"}) ||
		!slices.Equal(exclusions, []string{"second", "first"}) {
		t.Fatalf("normalization changed predecessor ordering or input, or did not sort the exclusions: %+v, source %v", item, exclusions)
	}
	if item.ScheduleLinksPredecessor("first") || item.ScheduleLinksPredecessor("second") || !item.ScheduleLinksPredecessor("third") {
		t.Fatalf("incorrect schedule linkage for %+v", item)
	}
	item.ScheduleExcludedPredecessorIDs[1] = "third"
	if !slices.Equal(exclusions, []string{"second", "first"}) {
		t.Fatal("normalized exclusions alias their input")
	}

	defaultItem := TaskTemplateItem{ID: "review", Title: "Review", TypeID: "task", DependsOn: []string{"first"}}
	empty := defaultItem
	empty.ScheduleExcludedPredecessorIDs = []string{}
	if err := normalizeTaskTemplateScheduleExclusions(&empty); err != nil {
		t.Fatal(err)
	}
	const defaultJSON = `{"id":"review","title":"Review","typeId":"task","dependsOn":["first"]}`
	for _, value := range []TaskTemplateItem{defaultItem, empty} {
		data, err := json.Marshal(value)
		if err != nil || string(data) != defaultJSON || !value.ScheduleLinksPredecessor("first") {
			t.Fatalf("default scheduling changed: %s, %v", data, err)
		}
	}
}

func TestTaskTemplateScheduleExclusionsDraftValidation(t *testing.T) {
	limit := make([]string, maxTaskTemplateItems)
	for i := range limit {
		limit[i] = fmt.Sprintf("previous-%d", i)
	}
	for _, tc := range []struct {
		name         string
		predecessors []string
		exclusions   []string
	}{
		{"unknown predecessor", []string{"first"}, []string{"unknown"}},
		{"duplicate predecessor", []string{"first", "second"}, []string{"first", "first"}},
		{"invalid identifier", []string{"invalid:id"}, []string{"invalid:id"}},
		{"too many exclusions", limit, limit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			item := TaskTemplateItem{
				ID: "review", TypeID: "task", Title: "Review",
				DependsOn: tc.predecessors, ScheduleExcludedPredecessorIDs: tc.exclusions,
			}
			templates := []TaskTemplate{{ID: "workflow", Items: []TaskTemplateItem{item}}}
			contents := projectTemplateContents{definition: ProjectDefinition{}}
			for _, err := range []error{
				contents.applyDraftEdits(SaveProjectTemplateDraftInput{TaskTemplates: &templates}),
				normalizeTaskTemplateItem(&item, map[string]Type{"task": {ID: "task", IsTask: true}}, make(map[string]TaskTemplateItem)),
			} {
				var issue *Error
				if !errors.As(err, &issue) || issue.Code != "invalid_task_template_dependency" {
					t.Fatalf("expected invalid_task_template_dependency, got %v", err)
				}
			}
		})
	}
}

func TestTaskTemplateScheduleExclusionsPreservedByComponentRewrite(t *testing.T) {
	source := TaskTemplate{ID: "pack", Items: []TaskTemplateItem{{
		ID: "later", TypeID: "task", DependsOn: []string{"earlier"}, ScheduleExcludedPredecessorIDs: []string{"earlier"},
	}}}
	target := rewriteImportedTemplateTasks(source, "imported-pack", "Imported pack", func(_, id string) string {
		return id
	})
	if target.ID != "imported-pack" || !slices.Equal(target.Items[0].DependsOn, []string{"earlier"}) ||
		target.Items[0].ScheduleLinksPredecessor("earlier") {
		t.Fatalf("component rewrite changed local dependencies: %+v", target)
	}
	target.Items[0].ScheduleExcludedPredecessorIDs[0] = "other"
	if source.Items[0].ScheduleLinksPredecessor("earlier") {
		t.Fatal("component rewrite aliased its exclusions")
	}
}

func TestTaskTemplateScheduleExclusionsDoNotRelaxLifecycleCycle(t *testing.T) {
	err := validateTaskTemplateDependencies(map[string]TaskTemplateItem{
		"alpha": {ID: "alpha", DependsOn: []string{"bravo"}, ScheduleExcludedPredecessorIDs: []string{"bravo"}},
		"bravo": {ID: "bravo", DependsOn: []string{"alpha"}, ScheduleExcludedPredecessorIDs: []string{"alpha"}},
	})
	var issue *Error
	if !errors.As(err, &issue) || issue.Code != "invalid_task_template_dependency" {
		t.Fatalf("expected lifecycle cycle to be rejected despite schedule exclusions, got %v", err)
	}
}
