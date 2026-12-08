package store_test

import (
	"net/http"
	"reflect"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/workitemfixture"
)

func TestRecordRecycleAdmissionIgnoresHiddenTypePoliciesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newIdentityStoreForTest(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "回收授权验证空间")
	must(t, err)
	_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(admin), space.ID, editor.MemberID, "member")
	must(t, err)
	privateGroup, err := definitionServiceForTest(repo).CreateSpaceUserGroup(ctx, definitionActorForTest(admin), space.ID, store.CreateTenantPermissionGroupInput{
		Name: "可访问受限类型", MemberIDs: []string{admin.MemberID},
	})
	must(t, err)
	const privateType = "private-recycle"
	definition := nodeFlowConfiguration()
	definition.Types = append(definition.Types, store.ProjectWorkItemType{
		ID: privateType, Key: privateType, Name: "受限类型", ReadGroupIDs: []string{privateGroup.ID},
	})
	release := publishDefinitionFixture(t, repo, admin, space.ID, definition)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{
		Name: "不可见类型规则不影响回收权限", SpaceID: space.ID,
	}, release.Revision)
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)

	hidden, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: privateType, Title: "受限回收项"}, "")
	must(t, err)
	_, err = readWorkItemRecord(repo, ctx, editor, project.ID, hidden.ID)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	must(t, deleteWorkItemRecord(repo, ctx, admin, project.ID, hidden.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, hidden.ID)))
	visible, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "delivery", Title: "可见工作项"}, "")
	must(t, err)
	visibleRevision := lifecycleFixtureRevision(t, repo, editor, project.ID, visible.ID)
	config, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	recoverRequest := batchRecycleInput(t, repo, editor, project.ID, "recover", config.Revision, hidden)
	read := func() (workitemfixture.RecordRecycleBinPage, store.RecordBatchLifecyclePreview) {
		t.Helper()
		page, err := readWorkItemRecycleBin(repo, ctx, editor, project.ID, store.RecordPageQuery{})
		must(t, err)
		if len(page.Items) != 0 || page.NextCursor != "" {
			t.Fatalf("a protected row appeared in the editor's recycle list: %+v", page)
		}
		_, err = restoreWorkItemFromRecycleBin(repo, ctx, editor, project.ID, hidden.ID, unmatchedWorkItemRevision)
		requireDomainError(t, err, http.StatusNotFound, "record_not_found")
		requireDomainError(t, deleteWorkItemRecord(repo, ctx, editor, project.ID, visible.ID, visibleRevision), http.StatusForbidden, "record_action_forbidden")
		preview := assertBatchRecycleBlock(t, repo, editor, project.ID, recoverRequest, hidden.ID, "record_not_found")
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
	adminPage, err := readWorkItemRecycleBin(repo, ctx, admin, project.ID, store.RecordPageQuery{})
	must(t, err)
	if len(adminPage.Items) != 1 || adminPage.Items[0].ID != hidden.ID {
		t.Fatalf("the authorized administrator cannot see the tombstone: %+v", adminPage)
	}
	_, err = restoreWorkItemFromRecycleBin(repo, ctx, admin, project.ID, hidden.ID, adminPage.Items[0].Revision)
	must(t, err)
}
