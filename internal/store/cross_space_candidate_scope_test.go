package store

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func TestNormalizeCrossSpaceCandidateScope(t *testing.T) {
	input := &CrossSpaceCandidateScope{
		ExcludeStatuses: []string{" retired ", "closed"}, TitleContains: " Release% ",
		ByBusinessLine: []CrossSpaceCandidateBusinessLineRule{
			{BusinessLineID: " video ", TitleContains: " Video "},
			{BusinessLineID: "mobile", ExcludeStatuses: []string{" pilot "}},
		},
	}
	want := &CrossSpaceCandidateScope{
		ExcludeStatuses: []string{"closed", "retired"}, TitleContains: "Release%",
		ByBusinessLine: []CrossSpaceCandidateBusinessLineRule{
			{BusinessLineID: "mobile", ExcludeStatuses: []string{"pilot"}},
			{BusinessLineID: "video", TitleContains: "Video"},
		},
	}
	got, err := normalizeCrossSpaceCandidateScope(input)
	if err != nil || !reflect.DeepEqual(got, want) || input.ExcludeStatuses[0] != " retired " || input.ByBusinessLine[0].BusinessLineID != " video " {
		t.Fatalf("normalize returned %+v, err=%v, input=%+v", got, err, input)
	}
	cleared, err := normalizeCrossSpaceCandidateScope(&CrossSpaceCandidateScope{ExcludeStatuses: []string{}, TitleContains: " "})
	if err != nil || cleared == nil || !cleared.empty() {
		t.Fatalf("an explicit empty scope must survive normalization until binding merge: %+v, %v", cleared, err)
	}
	if got, err := normalizeCrossSpaceCandidateScope(nil); got != nil || err != nil {
		t.Fatalf("an omitted scope must retain its omission: %+v, %v", got, err)
	}

	statuses := make([]string, 25)
	for i := range statuses {
		statuses[i] = fmt.Sprintf("closed-%d", i)
	}
	lines := make([]CrossSpaceCandidateBusinessLineRule, 13)
	for i := range lines {
		lines[i] = CrossSpaceCandidateBusinessLineRule{BusinessLineID: fmt.Sprintf("line-%d", i), TitleContains: "release"}
	}
	tests := map[string]CrossSpaceCandidateScope{
		"invalid status":       {ExcludeStatuses: []string{"closed,retired"}},
		"duplicate status":     {ExcludeStatuses: []string{"closed", " closed "}},
		"too many statuses":    {ExcludeStatuses: statuses},
		"too long title":       {TitleContains: strings.Repeat("发", 121)},
		"null byte in title":   {TitleContains: "release\x00"},
		"too many lines":       {ByBusinessLine: lines},
		"invalid line":         {ByBusinessLine: []CrossSpaceCandidateBusinessLineRule{{BusinessLineID: "x,y", TitleContains: "X"}}},
		"empty line condition": {ByBusinessLine: []CrossSpaceCandidateBusinessLineRule{{BusinessLineID: "video", TitleContains: " "}}},
		"duplicate line": {ByBusinessLine: []CrossSpaceCandidateBusinessLineRule{
			{BusinessLineID: "video", TitleContains: "X"}, {BusinessLineID: " video ", TitleContains: "Y"},
		}},
	}
	for name, input := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := normalizeCrossSpaceCandidateScope(&input); err == nil {
				t.Fatal("invalid scope was accepted")
			}
		})
	}
}

func TestNormalizeCrossSpaceCandidateFieldConditions(t *testing.T) {
	text := CrossSpaceCandidateFieldCondition{FieldID: "z-text", Kind: "text", Operator: "eq", Value: " release "}
	maxLengthOption := strings.Repeat("m", 128)
	selection := CrossSpaceCandidateFieldCondition{FieldID: "a-select", Kind: "multi_select", Operator: "contains", Value: maxLengthOption}
	single := CrossSpaceCandidateFieldCondition{FieldID: "b-select", Kind: "select", Operator: "eq", Value: maxLengthOption}
	input := &CrossSpaceCandidateScope{
		FieldConditions: []CrossSpaceCandidateFieldCondition{text, selection, single},
		ByBusinessLine:  []CrossSpaceCandidateBusinessLineRule{{BusinessLineID: "mobile", FieldConditions: []CrossSpaceCandidateFieldCondition{selection}}},
	}
	got, err := normalizeCrossSpaceCandidateScope(input)
	if err != nil || got.empty() || !reflect.DeepEqual(got.FieldConditions, []CrossSpaceCandidateFieldCondition{selection, single, text}) ||
		!reflect.DeepEqual(got.ByBusinessLine, input.ByBusinessLine) || input.FieldConditions[0] != text {
		t.Fatalf("normalize returned %+v, err=%v, input=%+v", got, err, input)
	}
	conditions := make([]CrossSpaceCandidateFieldCondition, 13)
	for index := range conditions {
		conditions[index] = CrossSpaceCandidateFieldCondition{FieldID: fmt.Sprintf("field-%d", index), Kind: "text", Operator: "contains", Value: "x"}
	}
	tests := map[string][]CrossSpaceCandidateFieldCondition{
		"too many conditions": conditions,
		"duplicate field":     {text, text},
		"invalid id":          {{FieldID: " invalid ", Kind: "text", Operator: "eq", Value: "x"}},
		"invalid kind":        {{FieldID: "tags", Kind: "tags", Operator: "contains", Value: "x"}},
		"select contains":     {{FieldID: "select", Kind: "select", Operator: "contains", Value: "x"}},
		"multi_select equal":  {{FieldID: "select", Kind: "multi_select", Operator: "eq", Value: "x"}},
		"blank text":          {{FieldID: "text", Kind: "text", Operator: "eq", Value: " "}},
		"long text":           {{FieldID: "text", Kind: "text", Operator: "eq", Value: strings.Repeat("发", 121)}},
		"invalid option":      {{FieldID: "select", Kind: "select", Operator: "eq", Value: " x "}},
		"overlength option":   {{FieldID: "select", Kind: "select", Operator: "eq", Value: maxLengthOption + "m"}},
	}
	for name, input := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := normalizeCrossSpaceCandidateFieldConditions(input); err == nil {
				t.Fatal("invalid field conditions were accepted")
			}
		})
	}
}

func TestNormalizeCrossSpaceCandidateSourceRules(t *testing.T) {
	client := CrossSpaceCandidateFieldCondition{FieldID: "client", Kind: "multi_select", Operator: "contains", Value: "ios"}
	track := CrossSpaceCandidateFieldCondition{FieldID: "track", Kind: "select", Operator: "eq", Value: "stable"}
	input := []CrossSpaceCandidateSourceFieldRule{
		{ID: "release", When: []CrossSpaceCandidateFieldCondition{track, client}, TitleContains: " iOS ",
			ExcludeStatuses: []string{" retired ", "closed"}, FieldConditions: []CrossSpaceCandidateFieldCondition{track, client}},
		{ID: "filtered", When: []CrossSpaceCandidateFieldCondition{client}, FieldConditions: []CrossSpaceCandidateFieldCondition{track}},
	}
	got, err := normalizeCrossSpaceCandidateScope(&CrossSpaceCandidateScope{BySourceField: input})
	if err != nil || got.empty() || !reflect.DeepEqual(got.BySourceField, []CrossSpaceCandidateSourceFieldRule{
		input[1], {ID: "release", When: []CrossSpaceCandidateFieldCondition{client, track}, TitleContains: "iOS",
			ExcludeStatuses: []string{"closed", "retired"}, FieldConditions: []CrossSpaceCandidateFieldCondition{client, track}},
	}) || input[0].When[0] != track || input[0].TitleContains != " iOS " {
		t.Fatalf("unexpected source rule normalization: %#v, %v", got, err)
	}
	for name, input := range map[string][]CrossSpaceCandidateSourceFieldRule{
		"too many rules":  make([]CrossSpaceCandidateSourceFieldRule, 13),
		"invalid rule id": {{ID: "a b", When: []CrossSpaceCandidateFieldCondition{client}, TitleContains: "iOS"}},
		"duplicate id":    {input[0], input[0]},
		"empty when":      {{ID: "a", TitleContains: "iOS"}},
		"empty target":    {{ID: "a", When: []CrossSpaceCandidateFieldCondition{client}, TitleContains: "  "}},
		"duplicate when field": {{ID: "a", When: []CrossSpaceCandidateFieldCondition{client, client},
			TitleContains: "iOS"}},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := normalizeCrossSpaceCandidateScope(&CrossSpaceCandidateScope{BySourceField: input}); err == nil {
				t.Fatal("invalid source rule was accepted")
			}
		})
	}
}
