package definition_test

import (
	"net/http"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/identityfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestTemplatePublicationSpaceGroupLocationsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "template-group-diagnostics"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(owner), "权限组诊断")
	must(t, err)
	template, err := repo.Definition.CreateTemplate(ctx, definitionActorForTest(owner), configmodel.CreateTemplateInput{
		Name: "权限组模板", SpaceID: space.ID, DraftOnly: true,
	})
	must(t, err)
	replaced, err := repo.Identity.CreateTenantPermissionGroup(ctx, testSubject(owner), owner.RequestID, identityfixture.CreateTenantPermissionGroupInput{Name: "将替换引用的配置组"})
	must(t, err)
	retained, err := repo.Identity.CreateTenantPermissionGroup(ctx, testSubject(owner), owner.RequestID, identityfixture.CreateTenantPermissionGroupInput{Name: "仍可使用的配置组"})
	must(t, err)
	definition := configmodel.ProjectDefinition{
		Types: []configmodel.ProjectWorkItemType{{ID: "asset", Key: "asset", Name: "资产", ReadGroupIDs: []string{retained.ID},
			ActionPolicy:  &configmodel.WorkItemActionPolicy{Update: &configmodel.WorkItemActionRule{GroupIDs: []string{replaced.ID, retained.ID}}},
			FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "effort", WriteGroupIDs: []string{replaced.ID}}},
		}},
		Fields: []configmodel.ProjectField{{ID: "effort", Key: "effort", Name: "制作工时", Kind: "number"}},
	}
	draft, err := repo.Definition.SaveTemplateDraft(ctx, definitionActorForTest(owner), template.ID, configmodel.SaveProjectTemplateDraftInput{
		DraftRevision: 1, Name: template.Name, Definition: &definition,
	})
	must(t, err)
	valid, err := repo.Definition.ValidateTemplateDraftPublication(ctx, definitionActorForTest(owner), template.ID, draft.DraftRevision)
	must(t, err)
	if !valid.CanPublish {
		t.Fatalf("groups in current tenant blocked publication: %+v", valid)
	}
	// Simulate a historical snapshot containing an unresolved group reference while retaining a valid group.
	_, err = db.ExecContext(ctx, `UPDATE project_template_drafts
		SET snapshot = replace(snapshot::text, to_jsonb($3::text)::text, to_jsonb($4::text)::text)::jsonb
		WHERE tenant_id = $1 AND template_id = $2`, owner.TenantID, template.ID, replaced.ID, "missing-permission-group")
	must(t, err)
	preview, err := repo.Definition.ValidateTemplateDraftPublication(ctx, definitionActorForTest(owner), template.ID, draft.DraftRevision)
	must(t, err)
	if preview.CanPublish || len(preview.Issues) != 2 {
		t.Fatalf("expected exactly two located group issues: %+v", preview)
	}
	action, binding := preview.Issues[0], preview.Issues[1]
	if action.Code != "invalid_work_item_action_policy" || action.Location == nil ||
		*action.Location != (configmodel.TemplatePublicationLocation{Section: "types", ID: "asset", Name: "资产"}) {
		t.Fatalf("action group issue = %+v, location = %+v", action, action.Location)
	}
	if binding.Code != "invalid_permission_group_references" || binding.Location == nil ||
		*binding.Location != (configmodel.TemplatePublicationLocation{Section: "types", ID: "asset", Name: "资产", ItemID: "effort", ItemName: "制作工时"}) {
		t.Fatalf("field group issue = %+v, location = %+v", binding, binding.Location)
	}
	_, err = repo.Definition.PublishTemplateDraft(ctx, definitionActorForTest(owner), template.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
	requireDomainError(t, err, http.StatusBadRequest, action.Code)
}
