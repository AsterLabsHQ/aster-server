package store_test

import (
	"net/http"
	"testing"

	"ones.local/backend/internal/store"
)

func TestTemplatePublicationSpaceGroupLocationsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID, RequestID: "template-group-diagnostics"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(owner), "权限组诊断")
	must(t, err)
	template, err := definitionServiceForTest(repo).CreateTemplate(ctx, definitionActorForTest(owner), store.CreateTemplateInput{
		Name: "权限组模板", SpaceID: space.ID, DraftOnly: true,
	})
	must(t, err)
	replaced, err := identityServiceForTest(repo).CreateTenantPermissionGroup(ctx, identitySubjectForTest(owner), owner.RequestID, store.CreateTenantPermissionGroupInput{Name: "将替换引用的配置组"})
	must(t, err)
	retained, err := identityServiceForTest(repo).CreateTenantPermissionGroup(ctx, identitySubjectForTest(owner), owner.RequestID, store.CreateTenantPermissionGroupInput{Name: "仍可使用的配置组"})
	must(t, err)
	definition := store.ProjectDefinition{
		Types: []store.ProjectWorkItemType{{ID: "asset", Key: "asset", Name: "资产", ReadGroupIDs: []string{retained.ID},
			ActionPolicy:  &store.WorkItemActionPolicy{Update: &store.WorkItemActionRule{GroupIDs: []string{replaced.ID, retained.ID}}},
			FieldBindings: []store.ProjectFieldBinding{{FieldID: "effort", WriteGroupIDs: []string{replaced.ID}}},
		}},
		Fields: []store.ProjectField{{ID: "effort", Key: "effort", Name: "制作工时", Kind: "number"}},
	}
	draft, err := definitionServiceForTest(repo).SaveTemplateDraft(ctx, definitionActorForTest(owner), template.ID, store.SaveProjectTemplateDraftInput{
		DraftRevision: 1, Name: template.Name, Definition: &definition,
	})
	must(t, err)
	valid, err := definitionServiceForTest(repo).ValidateTemplateDraftPublication(ctx, definitionActorForTest(owner), template.ID, draft.DraftRevision)
	must(t, err)
	if !valid.CanPublish {
		t.Fatalf("groups in current tenant blocked publication: %+v", valid)
	}
	// Simulate a historical snapshot containing an unresolved group reference while retaining a valid group.
	_, err = db.ExecContext(ctx, `UPDATE project_template_drafts
		SET snapshot = replace(snapshot::text, to_jsonb($3::text)::text, to_jsonb($4::text)::text)::jsonb
		WHERE tenant_id = $1 AND template_id = $2`, owner.TenantID, template.ID, replaced.ID, "missing-permission-group")
	must(t, err)
	preview, err := definitionServiceForTest(repo).ValidateTemplateDraftPublication(ctx, definitionActorForTest(owner), template.ID, draft.DraftRevision)
	must(t, err)
	if preview.CanPublish || len(preview.Issues) != 2 {
		t.Fatalf("expected exactly two located group issues: %+v", preview)
	}
	action, binding := preview.Issues[0], preview.Issues[1]
	if action.Code != "invalid_work_item_action_policy" || action.Location == nil ||
		*action.Location != (store.TemplatePublicationLocation{Section: "types", ID: "asset", Name: "资产"}) {
		t.Fatalf("action group issue = %+v, location = %+v", action, action.Location)
	}
	if binding.Code != "invalid_permission_group_references" || binding.Location == nil ||
		*binding.Location != (store.TemplatePublicationLocation{Section: "types", ID: "asset", Name: "资产", ItemID: "effort", ItemName: "制作工时"}) {
		t.Fatalf("field group issue = %+v, location = %+v", binding, binding.Location)
	}
	_, err = definitionServiceForTest(repo).PublishTemplateDraft(ctx, definitionActorForTest(owner), template.ID, store.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
	requireDomainError(t, err, http.StatusBadRequest, action.Code)
}
