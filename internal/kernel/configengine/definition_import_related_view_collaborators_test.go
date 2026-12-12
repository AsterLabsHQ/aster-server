package configengine

import (
	"errors"
	"reflect"
	"slices"
	"testing"
)

func TestRelatedViewCollaboratorTemplatePolicies(t *testing.T) {
	source := projectImportPlanFixture(t)
	source.Workflows[0].Transitions[0].FormID = ""
	source.Types[0].DetailFormID = "verification"
	source.Types[0].RoleIDs = append(source.Types[0].RoleIDs, "lead")
	source.Types[1].RoleIDs = []string{"peer"}
	source.Roles = append(source.Roles,
		ProjectRoleDefinition{ID: "lead", Key: "lead", Name: "项目负责人"},
		ProjectRoleDefinition{ID: "peer", Key: "peer", Name: "交付方"},
	)
	views := make([]ProjectDetailRelatedView, 3)
	for i, id := range []string{"team", "administrators", "disabled"} {
		views[i] = ProjectDetailRelatedView{ID: id, Name: id,
			Sources: []ProjectDetailRelatedViewSource{{ID: "local", Name: "本项目", TypeID: "deliverable"}},
			Columns: []ProjectRelatedViewColumn{{Kind: "title"}},
		}
	}
	views[0].Collaborators = &ProjectRelatedViewCollaborators{AnyMember: true, Creator: true, RoleIDs: []string{"lead", "engineer"}}
	views[1].Collaborators = &ProjectRelatedViewCollaborators{}
	source.Forms[0].Context = "detail"
	source.Forms[0].DetailLayout = &ProjectDetailLayout{Tabs: []ProjectDetailLayoutTab{{ID: "overview", Name: "概况",
		Groups: []ProjectDetailLayoutGroup{{ID: "evidence", Name: "证据", FieldIDs: []string{"evidence"}}}, RelatedViews: views,
	}}}
	mustPlan(t, normalizeProjectDefinition(&source))
	mustPlan(t, validateProjectPublication(source))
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
			layout := cloneProjectDetailLayout(sourceLayout)
			changed.Forms[0].DetailLayout = layout
			layout.Tabs[0].RelatedViews[0].Collaborators.RoleIDs = probe.roles
			err := normalizeProjectDefinition(&changed)
			if !probe.draft {
				mustPlan(t, err)
				err = validateProjectPublication(changed)
			}
			var domain *Error
			if !errors.As(err, &domain) || domain.Code != "invalid_project_related_view_collaborators" {
				t.Fatalf("expected collaborator configuration error, got %v", err)
			}
		})
	}
	clone := cloneProjectDetailLayout(sourceLayout)
	clone.Tabs[0].RelatedViews[0].Collaborators.RoleIDs[0] = "changed"
	clone.Tabs[0].RelatedViews[1].Collaborators.AnyMember = true

	formRef := ProjectTemplateImportReference{Kind: projectDefinitionForm, ID: "verification"}
	engineer := ProjectTemplateImportReference{Kind: projectDefinitionRole, ID: "engineer"}
	lead := ProjectTemplateImportReference{Kind: projectDefinitionRole, ID: "lead"}
	selections := []ProjectTemplateImportReference{formRef}
	renames := []ProjectTemplateImportRename{{ProjectTemplateImportReference: engineer, TargetKey: "assembly", TargetName: "装配工程师"}}
	target := ProjectDefinition{Revision: 1}
	_, imported, items, err := planDefinitionImport(source, target, selections, renames)
	mustPlan(t, err)
	byRef := indexProjectImportPlanItems(items)
	if !slices.Contains(byRef[formRef].Dependencies, engineer) || !slices.Contains(byRef[formRef].Dependencies, lead) ||
		byRef[engineer].TargetID == "" || byRef[engineer].TargetID == engineer.ID || byRef[lead].TargetID == "" {
		t.Fatalf("selected form did not import collaborator role dependencies: %+v", items)
	}
	assertPolicies := func(config ProjectDefinition, expectedRoles []string) {
		t.Helper()
		if len(config.Forms) != 1 || config.Forms[0].DetailLayout == nil {
			t.Fatalf("missing imported detail form: %+v", config.Forms)
		}
		relatedViews := config.Forms[0].DetailLayout.Tabs[0].RelatedViews
		if len(relatedViews) != 3 {
			t.Fatalf("missing related views: %+v", relatedViews)
		}
		expected := &ProjectRelatedViewCollaborators{AnyMember: true, Creator: true, RoleIDs: expectedRoles}
		if !reflect.DeepEqual(relatedViews[0].Collaborators, expected) ||
			!reflect.DeepEqual(relatedViews[1].Collaborators, &ProjectRelatedViewCollaborators{}) || relatedViews[2].Collaborators != nil {
			t.Fatalf("unexpected collaborator policies: team=%+v admin=%+v disabled=%+v",
				relatedViews[0].Collaborators, relatedViews[1].Collaborators, relatedViews[2].Collaborators)
		}
		mustPlan(t, validateProjectPublication(config))
	}
	remappedRoles := []string{byRef[engineer].TargetID, byRef[lead].TargetID}
	slices.Sort(remappedRoles)
	assertPolicies(imported, remappedRoles)
	assertPolicies(source, []string{"engineer", "lead"})

	toTemplate := func(config ProjectDefinition) projectTemplateContents {
		return projectTemplateContents{definition: config, config: materializeProjectDefinition(config)}
	}
	template, templateItems, err := planProjectTemplateImport(toTemplate(source), toTemplate(target), selections, renames)
	mustPlan(t, err)
	subset := projectTemplateImportSubset(template, templateItems)
	assertPolicies(subset.definition, remappedRoles)
	snapshot, err := subset.snapshot()
	mustPlan(t, err)
	decoded, err := decodeProjectTemplateSnapshot(snapshot)
	mustPlan(t, err)
	assertPolicies(decoded.definition, remappedRoles)
}
