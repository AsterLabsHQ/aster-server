package server_test

import (
	"net/http"
	"reflect"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	identitymodel "github.com/AsterLabsHQ/aster-server/internal/biz/identity/model"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/workitemfixture"
)

func TestRecordRecycleAdmissionIgnoresHiddenTypePoliciesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "回收授权验证空间")
	must(t, err)
	_, err = world.Definition.SetSpaceMember(ctx, definitionActorForAPITest(t, admin), space.ID, editor.MemberID, "member")
	must(t, err)
	privateGroup, err := world.Definition.CreateSpaceUserGroup(ctx, definitionActorForAPITest(t, admin), space.ID, identitymodel.CreateTenantPermissionGroupInput{
		Name: "可访问受限类型", MemberIDs: []string{admin.MemberID},
	})
	must(t, err)
	const privateType = "private-recycle"
	definition := projectfixture.NodeFlowDefinition()
	definition.Types = append(definition.Types, configmodel.ProjectWorkItemType{
		ID: privateType, Key: privateType, Name: "受限类型", ReadGroupIDs: []string{privateGroup.ID},
	})
	release := publishAPITestTemplate(t, world, admin, space.ID, definition)
	project, err := createAPITestProjectFromTemplate(t, ctx, world, admin, configmodel.CreateProjectInput{
		Name: "不可见类型规则不影响回收权限", SpaceID: space.ID,
	}, release)
	must(t, err)
	_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, editor.MemberID, "editor")
	must(t, err)

	hidden, err := createAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: privateType, Title: "受限回收项"}, "")
	must(t, err)
	_, err = world.WorkItems.Record(ctx, workItemActorForAPITest(t, editor), project.ID, hidden.ID)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	must(t, world.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, admin), project.ID, hidden.ID, lifecycleFixtureRevision(t, world, admin, project.ID, hidden.ID)))
	visible, err := createAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "可见工作项"}, "")
	must(t, err)
	visibleRevision := lifecycleFixtureRevision(t, world, editor, project.ID, visible.ID)
	config, err := world.Definition.Config(ctx, definitionActorForAPITest(t, admin), project.ID)
	must(t, err)
	recoverRequest := batchRecycleInput(t, world, editor, project.ID, "recover", config.Revision, hidden)
	read := func() (workitemfixture.RecordRecycleBinPage, workitembiz.RecordBatchLifecyclePreview) {
		t.Helper()
		page, err := world.WorkItems.RecordRecycleBin(ctx, workItemActorForAPITest(t, editor), project.ID, workitemmodel.RecordPageQuery{})
		must(t, err)
		if len(page.Items) != 0 || page.NextCursor != "" {
			t.Fatalf("a protected row appeared in the editor's recycle list: %+v", page)
		}
		_, err = world.WorkItems.RestoreRecordFromRecycleBin(ctx, workItemActorForAPITest(t, editor), project.ID, hidden.ID, unmatchedWorkItemRevision)
		requireDomainError(t, err, http.StatusNotFound, "record_not_found")
		requireDomainError(t, world.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, editor), project.ID, visible.ID, visibleRevision), http.StatusForbidden, "record_action_forbidden")
		preview := assertBatchRecycleBlock(t, world, editor, project.ID, recoverRequest, hidden.ID, "record_not_found")
		return page, preview
	}
	beforePage, beforePreview := read()
	// Isolate the hidden action rules from a publication's visible configuration
	// revision change. Record contents, grants, and request revisions stay fixed.
	change, err := db.ExecContext(ctx, `UPDATE entity_types
		SET action_policy='{"recover":{"projectEditors":true},"delete":{"projectEditors":true}}'::jsonb
		WHERE (tenant_id,project_id,id)=($1,$2,$3)`, admin.TenantID, project.ID, privateType)
	must(t, err)
	changed, err := change.RowsAffected()
	must(t, err)
	if changed != 1 {
		t.Fatalf("expected one hidden type update, got %d", changed)
	}
	afterPage, afterPreview := read()
	if !reflect.DeepEqual(afterPage, beforePage) || !reflect.DeepEqual(afterPreview, beforePreview) {
		t.Fatalf("a hidden type policy changed the public recycle response: %+v / %+v", afterPage, afterPreview)
	}
	adminPage, err := world.WorkItems.RecordRecycleBin(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.RecordPageQuery{})
	must(t, err)
	if len(adminPage.Items) != 1 || adminPage.Items[0].ID != hidden.ID {
		t.Fatalf("the authorized administrator cannot see the tombstone: %+v", adminPage)
	}
	_, err = world.WorkItems.RestoreRecordFromRecycleBin(ctx, workItemActorForAPITest(t, admin), project.ID, hidden.ID, adminPage.Items[0].Revision)
	must(t, err)
}
