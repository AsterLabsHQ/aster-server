package importexport_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	importexportbiz "github.com/AsterLabsHQ/aster-server/internal/biz/importexport"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/identityfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestUpdatePreviewRequiresBothActionsOnPostgres(t *testing.T) {
	ctx := t.Context()
	world := projectfixture.New(pgfixture.Open(t, ctx))
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	must(t, world.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	group, err := world.Identity.CreateTenantPermissionGroup(ctx, testSubject(admin), admin.RequestID, identityfixture.CreateTenantPermissionGroupInput{
		Name: "受限操作", MemberIDs: []string{admin.MemberID},
	})
	must(t, err)
	space, err := world.Definition.CreateSpace(ctx, definitionActorForTest(admin), "批量操作")
	must(t, err)
	draft := projectfixture.SampleDefinition()
	restricted := &configmodel.WorkItemActionRule{GroupIDs: []string{group.ID}}
	draft.Types[0].ActionPolicy = &configmodel.WorkItemActionPolicy{BatchUpdate: restricted}
	draft.Types[1].ActionPolicy = &configmodel.WorkItemActionPolicy{Update: restricted}
	draft.Types = append(draft.Types, configmodel.ProjectWorkItemType{
		ID: "secret", Key: "secret", Name: "保密类型", ReadGroupIDs: []string{group.ID},
	})
	release, err := projectfixture.PublishTemplate(ctx, world.Definition, definitionActorForTest(admin), space.ID, draft)
	must(t, err)
	project, err := world.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{
		Name: "导入权限", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision,
	})
	must(t, err)
	_, err = world.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	actor := importExportActorForTest(t, editor)
	for _, kind := range []string{"secret", "absent"} {
		_, err := world.ImportExport.CreateRecordImport(ctx, actor, project.ID, importexportbiz.CreateRecordImportInput{
			TypeID: kind, Mode: "update", FileName: "hidden.csv", Content: strings.NewReader("__id\n"),
		})
		assertImportErrorCode(t, err, http.StatusBadRequest, "unknown_type")
	}
	for _, kind := range []string{"bug", "requirement"} {
		create := func(title string) string {
			t.Helper()
			item, err := world.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
				TypeID: kind, Title: title,
			}, "")
			must(t, err)
			return item.ID
		}
		session, err := world.ImportExport.CreateRecordImport(ctx, actor, project.ID, importexportbiz.CreateRecordImportInput{
			TypeID: kind, Mode: "update", FileName: "denied.csv",
			Content: strings.NewReader("__id,__title\n" + create("有值") + ",新标题\n" + create("空值") + ",\n"),
		})
		must(t, err)
		preview, err := world.ImportExport.PreviewRecordImport(ctx, actor, project.ID, session.ID)
		must(t, err)
		if preview.PreviewHash != "" || preview.ErrorRows != 2 || len(preview.RowErrors) != 2 ||
			preview.RowErrors[0].Code != "record_action_forbidden" || preview.RowErrors[1].Code != "record_action_forbidden" {
			t.Fatalf("%s accepted an unauthorized update: %+v", kind, preview)
		}
	}
}
