package configengine

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
)

func TestVisibilityRuleDraftAndPublication(t *testing.T) {
	typeID, fieldID := "issue", "priority"
	draft := ProjectDefinition{
		Types: []ProjectWorkItemType{{ID: typeID, Key: typeID, Name: "Issue", FieldBindings: []ProjectFieldBinding{{FieldID: fieldID}},
			VisibilityRules: []WorkItemVisibilityRule{{ID: "confidential", Name: " Confidential ", Match: "all",
				GroupIDs: []string{"region-east", "legal"}, Conditions: []WorkItemVisibilityCondition{{FieldID: fieldID, Operator: "equals", Value: json.RawMessage(`"restricted"`)}}}},
		}},
		Fields: []ProjectField{{ID: fieldID, Key: fieldID, Name: "Priority", Kind: "select", Options: []Option{{ID: "normal", Label: "Normal"}}}},
	}
	if err := normalizeProjectDefinition(&draft); err != nil {
		t.Fatalf("draft should retain unresolved field option: %v", err)
	}
	rule := draft.Types[0].VisibilityRules[0]
	if rule.Name != "Confidential" || !slices.Equal(rule.GroupIDs, []string{"legal", "region-east"}) {
		t.Fatalf("draft policy was not canonicalized: %+v", rule)
	}
	var domain *Error
	if err := validateProjectPublication(draft); !errors.As(err, &domain) || domain.Code != "invalid_work_item_visibility_rule" {
		t.Fatalf("expected missing visibility option to block publication, got %v", err)
	}
	draft.Fields[0].Options = append(draft.Fields[0].Options, Option{ID: "restricted", Label: "Restricted"})
	if err := validateProjectPublication(draft); err != nil {
		t.Fatalf("valid rule could not be published: %v", err)
	}
	compiled := materializeProjectDefinition(draft)
	compiled.Types[0].VisibilityRules[0].Conditions[0].Value[1] = 'R'
	if string(draft.Types[0].VisibilityRules[0].Conditions[0].Value) != `"restricted"` {
		t.Fatal("compiling a project exposed a mutable alias into the release")
	}
	draft.Types[0].VisibilityRules[0].Conditions[0].Value = json.RawMessage(`""`)
	domain = nil
	if err := normalizeProjectDefinition(&draft); !errors.As(err, &domain) || domain.Code != "invalid_work_item_visibility_rule" {
		t.Fatalf("expected empty comparison operand to be rejected at draft save, got %v", err)
	}
}

func TestVisibilityRulesComponentRemapAndRedaction(t *testing.T) {
	source := ProjectWorkItemType{ID: "issue", Key: "issue", Name: "Issue", FieldBindings: []ProjectFieldBinding{{FieldID: "priority"}},
		VisibilityRules: []WorkItemVisibilityRule{{ID: "private", Name: "Private", Match: "all", GroupIDs: []string{"old-group"},
			Conditions: []WorkItemVisibilityCondition{{FieldID: "priority", Operator: "equals", Value: json.RawMessage(`"private"`)}}}}}
	components := projectImportComponents(ProjectDefinition{Types: []ProjectWorkItemType{source}})
	field := ProjectTemplateImportReference{Kind: projectDefinitionField, ID: "priority"}
	component := rewriteProjectImportComponent(components[0], map[ProjectTemplateImportReference]string{field: "imported-priority"}, source.Key, source.Name)
	if got := component.Definition.(ProjectWorkItemType).VisibilityRules[0].Conditions[0].FieldID; got != "imported-priority" {
		t.Fatalf("component import rewrote the binding but left the visibility condition on %q", got)
	}
	contents := projectTemplateContents{definition: ProjectDefinition{Types: []ProjectWorkItemType{source}}}
	remapProjectDefinitionGroups(&contents.definition, map[string]string{"old-group": "new-group"})
	if !slices.Equal(contents.definition.Types[0].VisibilityRules[0].GroupIDs, []string{"new-group"}) ||
		!slices.Equal(source.VisibilityRules[0].GroupIDs, []string{"old-group"}) {
		t.Fatal("copy group mapping missed the rule or mutated its source")
	}
	contents.config = materializeProjectDefinition(contents.definition)
	preview, definition, _ := contents.preview(false)
	if len(preview.Types[0].VisibilityRules) != 0 || len(definition.Types[0].VisibilityRules) != 0 || len(source.VisibilityRules) != 1 {
		t.Fatal("member template preview returned rule authoring configuration or modified its source")
	}
}

func TestWorkItemVisibilityManagerAudienceValidation(t *testing.T) {
	creator := WorkItemManagerAudience{Source: "creator", Scope: "direct"}
	reviewer := WorkItemManagerAudience{Source: "role", RoleID: "reviewer", Scope: "chain"}
	valid := []WorkItemManagerAudience{creator, reviewer, {Source: "assignee", Scope: "chain"}}
	for _, tc := range []struct {
		name      string
		selectors []WorkItemManagerAudience
	}{
		{"duplicate", []WorkItemManagerAudience{creator, creator}},
		{"unknown source", []WorkItemManagerAudience{{Source: "participant", Scope: "chain"}}},
		{"unknown scope", []WorkItemManagerAudience{{Source: "creator", Scope: "self"}}},
		{"missing role", []WorkItemManagerAudience{{Source: "role", Scope: "direct"}}},
		{"unexpected role", []WorkItemManagerAudience{{Source: "assignee", RoleID: "reviewer", Scope: "direct"}}},
		{"too many selectors", slices.Repeat([]WorkItemManagerAudience{creator}, 13)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rule := WorkItemVisibilityRule{ID: "managers", Name: "主管", Match: "always", ManagersOf: tc.selectors}
			requireRelatedVisibilityRuleError(t, normalizeWorkItemVisibilityRules([]WorkItemVisibilityRule{rule}, nil))
		})
	}
	draft := ProjectDefinition{
		Types: []ProjectWorkItemType{{ID: "issue", Key: "issue", Name: "事项", RoleIDs: []string{"reviewer"},
			VisibilityRules: []WorkItemVisibilityRule{{ID: "managers", Name: "主管", Match: "always", ManagersOf: valid}}}},
		Roles: []ProjectRoleDefinition{{ID: "reviewer", Key: "reviewer", Name: "评审"}},
	}
	if err := normalizeProjectDefinition(&draft); err != nil {
		t.Fatal(err)
	}
	if err := validateProjectPublication(draft); err != nil {
		t.Fatal(err)
	}
	project := materializeProjectDefinition(draft)
	project.Types[0].VisibilityRules[0].ManagersOf[0].Scope = "chain"
	if draft.Types[0].VisibilityRules[0].ManagersOf[0] != creator {
		t.Fatal("materialized visibility rules share selectors with the source release")
	}
	draft.Types[0].RoleIDs = nil
	requireRelatedVisibilityRuleError(t, validateProjectPublication(draft))
}

func TestRelatedParticipantDraftAndPublication(t *testing.T) {
	for _, tc := range []struct {
		name       string
		change     func(*WorkItemVisibilityRule)
		draftError bool
		publish    bool
	}{
		{name: "always uses opposite role", publish: true},
		{name: "empty role list uses any participant", change: func(rule *WorkItemVisibilityRule) { rule.RelatedParticipants[0].RoleIDs = nil }, publish: true},
		{name: "missing relation blocks publication", change: func(rule *WorkItemVisibilityRule) { rule.RelatedParticipants[0].RelationID = "missing" }},
		{name: "wrong endpoint blocks publication", change: func(rule *WorkItemVisibilityRule) { rule.RelatedParticipants[0].Direction = "reverse" }},
		{name: "role of the originating type blocks publication", change: func(rule *WorkItemVisibilityRule) { rule.RelatedParticipants[0].RoleIDs = []string{"developer"} }},
		{name: "duplicate selector blocks save", change: func(rule *WorkItemVisibilityRule) {
			rule.RelatedParticipants = append(rule.RelatedParticipants, rule.RelatedParticipants[0])
		}, draftError: true},
		{name: "invalid direction blocks save", change: func(rule *WorkItemVisibilityRule) { rule.RelatedParticipants[0].Direction = "sideways" }, draftError: true},
		{name: "always with conditions blocks save", change: func(rule *WorkItemVisibilityRule) {
			rule.Conditions = []WorkItemVisibilityCondition{{FieldID: "priority", Operator: "is_empty"}}
		}, draftError: true},
		{name: "always with no audience blocks save", change: func(rule *WorkItemVisibilityRule) { rule.RelatedParticipants = nil }, draftError: true},
		{name: "conditional without conditions blocks save", change: func(rule *WorkItemVisibilityRule) { rule.Match = "any" }, draftError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			draft := relatedParticipantConfiguration()
			if tc.change != nil {
				tc.change(&draft.Types[0].VisibilityRules[0])
			}
			err := normalizeProjectDefinition(&draft)
			if tc.draftError {
				requireRelatedVisibilityRuleError(t, err)
				return
			}
			if err != nil {
				t.Fatalf("draft could not be saved: %v", err)
			}
			if draft.Types[0].VisibilityRules[0].Conditions == nil {
				t.Fatal("unconditional rules must serialize an empty conditions list")
			}
			err = validateProjectPublication(draft)
			if !tc.publish {
				requireRelatedVisibilityRuleError(t, err)
			} else if err != nil {
				t.Fatalf("valid related participant rule did not publish: %v", err)
			}
		})
	}
}

func TestRelatedParticipantTemplateImportAndSync(t *testing.T) {
	source := relatedParticipantConfiguration()
	if err := normalizeProjectDefinition(&source); err != nil {
		t.Fatal(err)
	}
	target := ProjectDefinition{
		Revision: 4,
		Roles:    []ProjectRoleDefinition{{ID: "target-owner", Key: "owner", Name: "Owner"}},
	}
	root := ProjectTemplateImportReference{Kind: projectDefinitionType, ID: "bug"}
	relation := ProjectTemplateImportReference{Kind: projectDefinitionRelation, ID: "parent"}
	rename := ProjectTemplateImportRename{ProjectTemplateImportReference: relation, TargetName: "Imported parent"}
	merged, imported, _, err := planDefinitionImport(source, target, []ProjectTemplateImportReference{root}, []ProjectTemplateImportRename{rename})
	if err != nil {
		t.Fatal(err)
	}
	if len(imported.Types) != 2 || len(imported.Relations) != 1 || len(imported.Roles) != 2 {
		t.Fatalf("import omitted dependencies in type/relation/type closure: %+v", imported)
	}
	relationID := renamedProjectImportID(rename)
	checkMapping := func(config ProjectDefinition) {
		t.Helper()
		if err := validateProjectPublication(config); err != nil {
			t.Fatalf("related participant mapping could not publish: %v", err)
		}
		selector := config.Types[0].VisibilityRules[0].RelatedParticipants[0]
		if selector.RelationID != relationID || !slices.Equal(selector.RoleIDs, []string{"target-owner"}) {
			t.Fatalf("related participant mapping lost its relation or role: %+v", selector)
		}
	}
	checkMapping(merged)
	checkMapping(imported)
	cloned := materializeProjectDefinition(source)
	cloned.Types[0].VisibilityRules[0].RelatedParticipants[0].RoleIDs[0] = "changed"
	selector := source.Types[0].VisibilityRules[0].RelatedParticipants[0]
	if selector.RelationID != relation.ID || !slices.Equal(selector.RoleIDs, []string{"owner"}) {
		t.Fatal("import or materialization changed the source selector")
	}
}

func relatedParticipantConfiguration() ProjectDefinition {
	return ProjectDefinition{
		Types: []ProjectWorkItemType{
			{ID: "bug", Key: "bug", Name: "Bug", RoleIDs: []string{"developer"},
				VisibilityRules: []WorkItemVisibilityRule{{ID: "related", Name: "Linked access", Match: "always",
					RelatedParticipants: []WorkItemRelatedParticipant{{RelationID: "parent", Direction: "forward", RoleIDs: []string{"owner"}}}}}},
			{ID: "feature", Key: "feature", Name: "Feature", RoleIDs: []string{"owner"}},
		},
		Roles:     []ProjectRoleDefinition{{ID: "developer", Key: "developer", Name: "Developer"}, {ID: "owner", Key: "owner", Name: "Owner"}},
		Relations: []Relation{{ID: "parent", Name: "Parent", ReverseName: "Bugs", SourceTypeID: "bug", TargetTypeID: "feature"}},
	}
}

func requireRelatedVisibilityRuleError(t *testing.T, err error) {
	t.Helper()
	var domain *Error
	if !errors.As(err, &domain) || domain.Code != "invalid_work_item_visibility_rule" {
		t.Fatalf("expected invalid visibility rule, got %v", err)
	}
}
