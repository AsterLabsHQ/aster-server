package store

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
)

func TestVisibilityRuleDraftAndPublication(t *testing.T) {
	typeID, fieldID := "issue", "priority"
	draft := SpaceConfiguration{
		Types: []SpaceType{{ID: typeID, Key: typeID, Name: "Issue", FieldBindings: []SpaceFieldBinding{{FieldID: fieldID}},
			VisibilityRules: []WorkItemVisibilityRule{{ID: "confidential", Name: " Confidential ", Match: "all",
				GroupIDs: []string{"region-east", "legal"}, Conditions: []WorkItemVisibilityCondition{{FieldID: fieldID, Operator: "equals", Value: json.RawMessage(`"restricted"`)}}}},
		}},
		Fields: []SpaceField{{ID: fieldID, Key: fieldID, Name: "Priority", Kind: "select", Options: []Option{{ID: "normal", Label: "Normal"}}}},
	}
	if err := normalizeSpaceConfiguration(&draft); err != nil {
		t.Fatalf("draft should retain unresolved field option: %v", err)
	}
	rule := draft.Types[0].VisibilityRules[0]
	if rule.Name != "Confidential" || !slices.Equal(rule.GroupIDs, []string{"legal", "region-east"}) {
		t.Fatalf("draft policy was not canonicalized: %+v", rule)
	}
	var domain *Error
	if err := validateSpacePublication(draft); !errors.As(err, &domain) || domain.Code != "invalid_work_item_visibility_rule" {
		t.Fatalf("expected missing visibility option to block publication, got %v", err)
	}
	draft.Fields[0].Options = append(draft.Fields[0].Options, Option{ID: "restricted", Label: "Restricted"})
	if err := validateSpacePublication(draft); err != nil {
		t.Fatalf("valid rule could not be published: %v", err)
	}
	compiled := materializeProjectRelease(SpaceRelease{Configuration: draft})
	compiled.Types[0].VisibilityRules[0].Conditions[0].Value[1] = 'R'
	if string(draft.Types[0].VisibilityRules[0].Conditions[0].Value) != `"restricted"` {
		t.Fatal("compiling a project exposed a mutable alias into the release")
	}
	draft.Types[0].VisibilityRules[0].Conditions[0].Value = json.RawMessage(`""`)
	domain = nil
	if err := normalizeSpaceConfiguration(&draft); !errors.As(err, &domain) || domain.Code != "invalid_work_item_visibility_rule" {
		t.Fatalf("expected empty comparison operand to be rejected at draft save, got %v", err)
	}
}

func TestVisibilityRulesComponentRemapAndRedaction(t *testing.T) {
	source := SpaceType{ID: "issue", Key: "issue", Name: "Issue", FieldBindings: []SpaceFieldBinding{{FieldID: "priority"}},
		VisibilityRules: []WorkItemVisibilityRule{{ID: "private", Name: "Private", Match: "all", GroupIDs: []string{"old-group"},
			Conditions: []WorkItemVisibilityCondition{{FieldID: "priority", Operator: "equals", Value: json.RawMessage(`"private"`)}}}}}
	components := spaceImportComponents(SpaceConfiguration{Types: []SpaceType{source}})
	field := SpaceDefinitionRef{Kind: spaceDefinitionField, ID: "priority"}
	component := rewriteSpaceImportComponent(components[0], map[SpaceDefinitionRef]string{field: "imported-priority"}, source.Key, source.Name)
	if got := component.Definition.(SpaceType).VisibilityRules[0].Conditions[0].FieldID; got != "imported-priority" {
		t.Fatalf("component import rewrote the binding but left the visibility condition on %q", got)
	}
	contents := projectTemplateContents{release: &SpaceRelease{Configuration: SpaceConfiguration{Types: []SpaceType{source}}}}
	for _, ids := range copyTemplateSpaceGroupReferences(&contents) {
		*ids = remappedTemplateSpaceGroupIDs(*ids, map[string]string{"old-group": "new-group"})
	}
	if !slices.Equal(contents.release.Configuration.Types[0].VisibilityRules[0].GroupIDs, []string{"new-group"}) ||
		!slices.Equal(source.VisibilityRules[0].GroupIDs, []string{"old-group"}) {
		t.Fatal("copy group mapping missed the rule or mutated its source")
	}
	contents.config = materializeProjectRelease(*contents.release)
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
	draft := SpaceConfiguration{
		Types: []SpaceType{{ID: "issue", Key: "issue", Name: "事项", RoleIDs: []string{"reviewer"},
			VisibilityRules: []WorkItemVisibilityRule{{ID: "managers", Name: "主管", Match: "always", ManagersOf: valid}}}},
		Roles: []SpaceRole{{ID: "reviewer", Key: "reviewer", Name: "评审"}},
	}
	if err := normalizeSpaceConfiguration(&draft); err != nil {
		t.Fatal(err)
	}
	if err := validateSpacePublication(draft); err != nil {
		t.Fatal(err)
	}
	project := materializeProjectRelease(SpaceRelease{Configuration: draft})
	project.Types[0].VisibilityRules[0].ManagersOf[0].Scope = "chain"
	if draft.Types[0].VisibilityRules[0].ManagersOf[0] != creator {
		t.Fatal("materialized visibility rules share selectors with the source release")
	}
	draft.Types[0].RoleIDs = nil
	requireRelatedVisibilityRuleError(t, validateSpacePublication(draft))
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
			err := normalizeSpaceConfiguration(&draft)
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
			err = validateSpacePublication(draft)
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
	if err := normalizeSpaceConfiguration(&source); err != nil {
		t.Fatal(err)
	}
	target := SpaceConfiguration{
		Revision: 4,
		Roles:    []SpaceRole{{ID: "target-owner", Key: "owner", Name: "Owner"}},
	}
	root := SpaceDefinitionRef{Kind: spaceDefinitionType, ID: "bug"}
	relation := SpaceDefinitionRef{Kind: spaceDefinitionRelation, ID: "parent"}
	rename := SpaceTemplateImportRename{SpaceDefinitionRef: relation, TargetName: "Imported parent"}
	merged, imported, items, err := planSpaceTemplateImport(source, target, []SpaceDefinitionRef{root}, []SpaceTemplateImportRename{rename})
	if err != nil {
		t.Fatal(err)
	}
	if len(imported.Types) != 2 || len(imported.Relations) != 1 || len(imported.Roles) != 2 {
		t.Fatalf("import omitted dependencies in type/relation/type closure: %+v", imported)
	}
	relationID := renamedSpaceImportID(rename)
	checkMapping := func(config SpaceConfiguration) {
		t.Helper()
		if err := validateSpacePublication(config); err != nil {
			t.Fatalf("related participant mapping could not publish: %v", err)
		}
		selector := config.Types[0].VisibilityRules[0].RelatedParticipants[0]
		if selector.RelationID != relationID || !slices.Equal(selector.RoleIDs, []string{"target-owner"}) {
			t.Fatalf("related participant mapping lost its relation or role: %+v", selector)
		}
	}
	checkMapping(merged)
	checkMapping(imported)
	mappings, claims := syncPlanTestInitialState(t, items, rename)
	source.Types[0].VisibilityRules[0].Name = "Updated inherited access"
	synchronized, _, _, _, err := planSpaceTemplateSync(source, merged, []SpaceDefinitionRef{root}, mappings, claims, nil)
	if err != nil {
		t.Fatal(err)
	}
	checkMapping(synchronized)
	if synchronized.Types[0].VisibilityRules[0].Name != "Updated inherited access" {
		t.Fatal("synchronization omitted updated rule definition")
	}
	cloned := materializeProjectRelease(SpaceRelease{Configuration: source})
	cloned.Types[0].VisibilityRules[0].RelatedParticipants[0].RoleIDs[0] = "changed"
	selector := source.Types[0].VisibilityRules[0].RelatedParticipants[0]
	if selector.RelationID != relation.ID || !slices.Equal(selector.RoleIDs, []string{"owner"}) {
		t.Fatal("import, sync or release materialization changed the source selector")
	}
}

func relatedParticipantConfiguration() SpaceConfiguration {
	return SpaceConfiguration{
		Types: []SpaceType{
			{ID: "bug", Key: "bug", Name: "Bug", RoleIDs: []string{"developer"},
				VisibilityRules: []WorkItemVisibilityRule{{ID: "related", Name: "Linked access", Match: "always",
					RelatedParticipants: []WorkItemRelatedParticipant{{RelationID: "parent", Direction: "forward", RoleIDs: []string{"owner"}}}}}},
			{ID: "feature", Key: "feature", Name: "Feature", RoleIDs: []string{"owner"}},
		},
		Roles:     []SpaceRole{{ID: "developer", Key: "developer", Name: "Developer"}, {ID: "owner", Key: "owner", Name: "Owner"}},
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
