package definition_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/definitionkit/configmodel"
	"ones.local/backend/internal/platform/schema"
	"ones.local/backend/internal/testworld"
	"ones.local/backend/internal/testworld/pgfixture"
	"ones.local/backend/internal/testworld/projectfixture"
	"ones.local/backend/internal/workitemkit"
)

func TestMediaCapabilityPublicationOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	actor := definitionActorForTest(admin)
	space, err := world.Definition.CreateSpace(ctx, actor, "影片制作")
	must(t, err)
	definition := projectfixture.SampleDefinition()
	definition.Revision = 1
	release := publishDefinitionTemplate(t, world, admin, space.ID, definition)
	project, err := world.Definition.CreateProject(ctx, actor, configmodel.CreateProjectInput{
		Name: "影片", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
	must(t, err)
	item, err := world.WorkItems.CreateRecord(ctx, workItemActor(admin), project.ID, workitemkit.CreateWorkItemInput{
		TypeID: "bug", Title: "镜头", RoleAssignments: map[string][]string{"qa": {admin.MemberID}}}, "")
	must(t, err)

	definition = *release.Definition
	kind := &definition.Types[0]
	kind.VersionedMedia = true
	kind.MediaFieldPolicy = &configmodel.MediaFieldPolicy{ReadRoleIDs: []string{"qa"}, WriteRoleIDs: []string{"developer"}}
	config, err := adoptDefinitionFixture(ctx, world, admin, project.ID, 1, definition)
	must(t, err)
	assertConfig := func(projectID string) {
		t.Helper()
		got, err := world.Definition.Config(ctx, actor, projectID)
		must(t, err)
		if !got.Types[0].VersionedMedia || got.Types[1].VersionedMedia || len(got.Types[0].Fields) != 3 {
			t.Fatalf("unexpected materialization: %+v", got.Types)
		}
		field := got.Types[0].Fields[2]
		if field.ID != "sys_media_versions" || field.Kind != "media_versions" || !slices.Equal(field.ReadRoleIDs, []string{"qa"}) || !slices.Equal(field.WriteRoleIDs, []string{"developer"}) {
			t.Fatalf("incorrect runtime policy: %+v", field)
		}
	}
	assertConfig(project.ID)
	var pinned, version int
	must(t, db.QueryRowContext(ctx, `SELECT flow_config_revision,media_version_no FROM records WHERE tenant_id=$1 AND project_id=$2 AND id=$3`,
		admin.TenantID, project.ID, item.ID).Scan(&pinned, &version))
	if pinned != 1 || version != 0 {
		t.Fatalf("old item changed: flow=%d, version=%d", pinned, version)
	}
	_, err = world.WorkItems.CreateRecord(ctx, workItemActor(admin), project.ID, workitemkit.CreateWorkItemInput{
		TypeID: "bug", Title: "禁止伪造", Values: map[string]json.RawMessage{"sys_media_versions": json.RawMessage(`[]`)}}, "")
	if err == nil {
		t.Fatal("normal create accepted a forged chain")
	}

	preview, err := world.Definition.PreviewProjectTemplateCapture(ctx, actor, project.ID)
	must(t, err)
	template, err := world.Definition.CreateTemplate(ctx, actor, configmodel.CreateTemplateInput{
		ProjectID: project.ID, Name: "影片制作模板", DraftOnly: true, CapturePreviewHash: preview.PreviewHash})
	must(t, err)
	draft, err := world.Definition.TemplateDraft(ctx, actor, template.ID)
	must(t, err)
	published, err := world.Definition.PublishTemplateDraft(ctx, actor, template.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
	must(t, err)
	target, err := world.Definition.CreateProject(ctx, actor, configmodel.CreateProjectInput{Name: "另一个项目", SpaceID: space.ID, TemplateID: template.ID, TemplateRevision: published.Revision})
	must(t, err)
	assertConfig(target.ID)
	var records int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM records WHERE tenant_id=$1 AND project_id=$2`, admin.TenantID, target.ID).Scan(&records))
	if records != 0 {
		t.Fatal("template copied records")
	}

	// An added role in the new definition is absent from the pinned flow.
	definition.Roles = append(definition.Roles, configmodel.ProjectRoleDefinition{ID: "newrole", Key: "newrole", Name: "新增角色"})
	kind.RoleIDs = append(kind.RoleIDs, "newrole")
	kind.MediaFieldPolicy.ReadRoleIDs = []string{"newrole"}
	_, err = adoptDefinitionFixture(ctx, world, admin, project.ID, config.Revision, definition)
	requireDomainError(t, err, http.StatusConflict, "media_role_unavailable")

	// Simulate an occupied pointer on a recycled record independent of the
	// append command. Both preview and publication must inspect these rows.
	_, err = db.ExecContext(ctx, `UPDATE records SET media_version_no=1,deleted_at=now() WHERE tenant_id=$1 AND project_id=$2 AND id=$3`, admin.TenantID, project.ID, item.ID)
	must(t, err)
	kind.VersionedMedia = false
	kind.MediaFieldPolicy = nil
	staged, err := stageDefinitionFixture(ctx, world, admin, project.ID, config.Revision, definition)
	must(t, err)
	check, err := world.Definition.PreviewProjectDefinitionDraft(ctx, actor, project.ID, configmodel.PreviewProjectDefinitionDraftInput{Revision: staged.Revision, BaseProjectRevision: staged.BaseProjectRevision})
	must(t, err)
	if check.CanPublish || len(check.Issues) == 0 {
		t.Fatalf("preview allowed removing history: %+v", check)
	}
	_, err = world.Definition.PublishProjectDefinitionDraft(ctx, actor, project.ID, configmodel.PublishProjectDefinitionDraftInput{Revision: staged.Revision, BaseProjectRevision: staged.BaseProjectRevision})
	requireDomainError(t, err, http.StatusConflict, "media_versions_in_use")
}
