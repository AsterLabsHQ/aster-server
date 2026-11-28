package store

import (
	"errors"
	"slices"
	"testing"
)

func TestProjectConfigPreservesSpaceManagedGroupRules(t *testing.T) {
	previous := ProjectConfig{SpaceReleaseRevision: 4, Types: []Type{{
		ID: "asset", ReadGroupIDs: []string{"artist"},
		Fields: []Field{{ID: "quote", ReadGroupIDs: []string{"finance"}, WriteGroupIDs: []string{"approvers"}}},
	}}}
	legacy := ProjectConfig{Types: []Type{{ID: "asset", Fields: []Field{{ID: "quote"}}}}}
	if err := checkManagedProjectConfig(previous, legacy); err != nil {
		t.Fatalf("old client could not publish project-level settings: %v", err)
	}
	if !sameDefinition(previous.Types[0], legacy.Types[0]) {
		t.Fatalf("old client dropped space-managed group rules: %+v", legacy.Types[0])
	}

	for _, change := range []struct {
		name   string
		mutate func(*Type)
	}{
		{"clear type policy", func(kind *Type) { kind.ReadGroupIDs = []string{} }},
		{"replace type policy", func(kind *Type) { kind.ReadGroupIDs = []string{"other-group"} }},
		{"clear field read policy", func(kind *Type) { kind.Fields[0].ReadGroupIDs = []string{} }},
		{"replace field write policy", func(kind *Type) { kind.Fields[0].WriteGroupIDs = []string{"other-group"} }},
	} {
		t.Run(change.name, func(t *testing.T) {
			kind := previous.Types[0]
			kind.Fields = slices.Clone(kind.Fields)
			change.mutate(&kind)
			err := checkManagedProjectConfig(previous, ProjectConfig{Types: []Type{kind}})
			var domain *Error
			if !errors.As(err, &domain) || domain.Code != "project_config_managed_by_space" {
				t.Fatalf("project settings did not enforce space-managed policies: %v", err)
			}
		})
	}
}

func TestLegacyProjectConfigCannotInjectGroupRules(t *testing.T) {
	valid := Type{ID: "asset", Key: "asset", Name: "资产", Fields: []Field{{
		ID: "quote", Key: "quote", Name: "报价", Kind: "number",
	}}}
	for _, acl := range []struct {
		name   string
		mutate func(*Type)
	}{
		{"type read", func(kind *Type) { kind.ReadGroupIDs = []string{"artist"} }},
		{"field read", func(kind *Type) { kind.Fields[0].ReadGroupIDs = []string{"finance"} }},
		{"field write", func(kind *Type) { kind.Fields[0].WriteGroupIDs = []string{"approvers"} }},
	} {
		t.Run(acl.name, func(t *testing.T) {
			kind := valid
			kind.Fields = slices.Clone(kind.Fields)
			acl.mutate(&kind)
			_, err := normalizeConfig(ProjectConfig{Types: []Type{kind}})
			var domain *Error
			if !errors.As(err, &domain) || domain.Code != "record_access_requires_space_release" {
				t.Fatalf("legacy project config accepted a group rule: %v", err)
			}
		})
	}
}
