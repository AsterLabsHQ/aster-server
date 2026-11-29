package store

import (
	"errors"
	"reflect"
	"slices"
	"testing"
)

func TestRelatedViewCollaboratorTemplatePolicies(t *testing.T) {
	source := spaceImportPlanFixture(t)
	source.Workflows[0].Transitions[0].FormID = ""
	source.Types[0].DetailFormID = "verification"
	source.Types[0].RoleIDs = append(source.Types[0].RoleIDs, "lead")
	source.Types[1].RoleIDs = []string{"peer"}
	source.Roles = append(source.Roles,
		SpaceRole{ID: "lead", Key: "lead", Name: "项目负责人"},
		SpaceRole{ID: "peer", Key: "peer", Name: "交付方"},
	)
	views := make([]SpaceDetailRelatedView, 3)
	for i, id := range []string{"team", "administrators", "disabled"} {
		views[i] = SpaceDetailRelatedView{ID: id, Name: id,
			Sources: []SpaceDetailRelatedViewSource{{ID: "local", Name: "本项目", TypeID: "deliverable"}},
			Columns: []SpaceRelatedViewColumn{{Kind: "title"}},
		}
	}
	views[0].Collaborators = &SpaceRelatedViewCollaborators{AnyMember: true, Creator: true, RoleIDs: []string{"lead", "engineer"}}
	views[1].Collaborators = &SpaceRelatedViewCollaborators{}
	source.Forms[0].Context = "detail"
	source.Forms[0].DetailLayout = &SpaceDetailLayout{Tabs: []SpaceDetailTab{{ID: "overview", Name: "概况",
		Groups: []SpaceDetailGroup{{ID: "evidence", Name: "证据", FieldIDs: []string{"evidence"}}}, RelatedViews: views,
	}}}
	mustSpaceTemplateSyncPlan(t, normalizeSpaceConfiguration(&source))
	mustSpaceTemplateSyncPlan(t, validateSpacePublication(source))
	sourceLayout := source.Forms[0].DetailLayout
	if got := sourceLayout.Tabs[0].RelatedViews[0].Collaborators.RoleIDs; !slices.Equal(got, []string{"engineer", "lead"}) {
		t.Fatalf("collaborator role order was not canonical: %v", got)
	}

	for _, probe := range []struct {
		name  string
		roles []string
		draft bool
	}{
		{name: "duplicate role", roles: []string{"lead", "lead"}, draft: true},
		{name: "invalid role identifier", roles: []string{"lead staff"}, draft: true},
		{name: "valid role on the wrong type", roles: []string{"peer"}},
	} {
		t.Run(probe.name, func(t *testing.T) {
			changed := source
			changed.Forms = slices.Clone(source.Forms)
			layout := sourceLayout.clone()
			changed.Forms[0].DetailLayout = layout
			layout.Tabs[0].RelatedViews[0].Collaborators.RoleIDs = probe.roles
			err := normalizeSpaceConfiguration(&changed)
			if !probe.draft {
				mustSpaceTemplateSyncPlan(t, err)
				err = validateSpacePublication(changed)
			}
			var domain *Error
			if !errors.As(err, &domain) || domain.Code != "invalid_space_related_view_collaborators" {
				t.Fatalf("expected collaborator configuration error, got %v", err)
			}
		})
	}
	clone := sourceLayout.clone()
	clone.Tabs[0].RelatedViews[0].Collaborators.RoleIDs[0] = "changed"
	clone.Tabs[0].RelatedViews[1].Collaborators.AnyMember = true

	formRef := SpaceDefinitionRef{Kind: spaceDefinitionForm, ID: "verification"}
	engineer := SpaceDefinitionRef{Kind: spaceDefinitionRole, ID: "engineer"}
	lead := SpaceDefinitionRef{Kind: spaceDefinitionRole, ID: "lead"}
	selections := []SpaceDefinitionRef{formRef}
	renames := []SpaceTemplateImportRename{{SpaceDefinitionRef: engineer, TargetKey: "assembly", TargetName: "装配工程师"}}
	target := SpaceConfiguration{Revision: 1}
	_, imported, items, err := planSpaceTemplateImport(source, target, selections, renames)
	mustSpaceTemplateSyncPlan(t, err)
	byRef := indexSpaceImportPlanItems(items)
	if !slices.Contains(byRef[formRef].Dependencies, engineer) || !slices.Contains(byRef[formRef].Dependencies, lead) ||
		byRef[engineer].TargetID == "" || byRef[engineer].TargetID == engineer.ID || byRef[lead].TargetID == "" {
		t.Fatalf("selected form did not import collaborator role dependencies: %+v", items)
	}
	assertPolicies := func(config SpaceConfiguration, expectedRoles []string) {
		t.Helper()
		if len(config.Forms) != 1 || config.Forms[0].DetailLayout == nil {
			t.Fatalf("missing imported detail form: %+v", config.Forms)
		}
		relatedViews := config.Forms[0].DetailLayout.Tabs[0].RelatedViews
		if len(relatedViews) != 3 {
			t.Fatalf("missing related views: %+v", relatedViews)
		}
		expected := &SpaceRelatedViewCollaborators{AnyMember: true, Creator: true, RoleIDs: expectedRoles}
		if !reflect.DeepEqual(relatedViews[0].Collaborators, expected) ||
			!reflect.DeepEqual(relatedViews[1].Collaborators, &SpaceRelatedViewCollaborators{}) || relatedViews[2].Collaborators != nil {
			t.Fatalf("unexpected collaborator policies: team=%+v admin=%+v disabled=%+v",
				relatedViews[0].Collaborators, relatedViews[1].Collaborators, relatedViews[2].Collaborators)
		}
		mustSpaceTemplateSyncPlan(t, validateSpacePublication(config))
	}
	remappedRoles := []string{byRef[engineer].TargetID, byRef[lead].TargetID}
	slices.Sort(remappedRoles)
	assertPolicies(imported, remappedRoles)
	assertPolicies(source, []string{"engineer", "lead"})

	toTemplate := func(config SpaceConfiguration) projectTemplateContents {
		release := &SpaceRelease{Configuration: config}
		return projectTemplateContents{release: release, config: materializeProjectRelease(*release), independent: true}
	}
	template, templateItems, err := planProjectTemplateImport(toTemplate(source), toTemplate(target), selections, renames)
	mustSpaceTemplateSyncPlan(t, err)
	subset := projectTemplateImportSubset(template, templateItems)
	assertPolicies(subset.release.Configuration, remappedRoles)
	snapshot, err := subset.snapshot()
	mustSpaceTemplateSyncPlan(t, err)
	decoded, err := decodeProjectTemplateSnapshot(t.Context(), nil, "tenant", "space", 0, snapshot)
	mustSpaceTemplateSyncPlan(t, err)
	assertPolicies(decoded.release.Configuration, remappedRoles)
}
