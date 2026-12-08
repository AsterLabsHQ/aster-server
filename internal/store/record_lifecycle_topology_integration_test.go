package store_test

import (
	"net/http"
	"reflect"
	"strings"
	"testing"

	"ones.local/backend/internal/store"
)

func TestWorkItemLifecycleTopologyNoninterferenceOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: owner.TenantID, MemberID: "zhou"}
	projectAdmin := store.Principal{TenantID: owner.TenantID, MemberID: "chen"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(owner), "生命周期拓扑访问")
	must(t, err)
	definition := sampleProjectDefinition()
	definition.Revision = 1
	definition.Workflows[0].Statuses[1].ArchiveOnEnter = true
	definition.Types[0].ActionPolicy = &store.WorkItemActionPolicy{
		Delete:  &store.WorkItemActionRule{ProjectEditors: true},
		Recover: &store.WorkItemActionRule{ProjectEditors: true},
	}
	definition.Types = append(definition.Types, store.ProjectWorkItemType{
		ID: "private-step", Key: "private-step", Name: "私密工序", IsTask: true, Visibility: "participants",
	})
	release := publishDefinitionFixture(t, repo, owner, space.ID, definition)
	project, err := createProjectFromDefinition(ctx, repo, owner, store.CreateProjectInput{Name: "同一工作项拓扑变化", SpaceID: space.ID}, release.Revision)
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), project.ID, editor.MemberID, "editor")
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), project.ID, projectAdmin.MemberID, "admin")
	must(t, err)
	config, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(owner), project.ID)
	must(t, err)
	item, err := createRecordForTest(repo, ctx, owner, project.ID, store.CreateRecordInput{TypeID: "bug", Title: "公开项"}, "")
	must(t, err)

	const authorityRequired = "record_lifecycle_topology_authority_required"
	preview := func(actor store.Principal, action string, revision store.WorkItemRevision) store.RecordBatchLifecyclePreview {
		t.Helper()
		plan, err := previewWorkItemBatchLifecycle(repo, ctx, actor, project.ID, store.RecordBatchLifecycleInput{
			Action: action, ExpectedConfigRevision: config.Revision, Items: []store.WorkItemBatchItem{{ID: item.ID, Revision: revision}},
		})
		must(t, err)
		return plan
	}
	statusInput := func(revision store.WorkItemRevision) store.RecordBatchTransitionInput {
		return store.RecordBatchTransitionInput{ExpectedConfigRevision: config.Revision,
			Items: []store.RecordBatchTransitionItem{{ID: item.ID, Revision: revision, Status: "closed"}}}
	}
	checkEditor := func(revision store.WorkItemRevision) []store.RecordBatchLifecyclePreview {
		t.Helper()
		_, err := setWorkItemArchived(repo, ctx, editor, project.ID, item.ID, revision, true)
		requireDomainError(t, err, http.StatusForbidden, authorityRequired)
		requireDomainError(t, deleteWorkItemRecord(repo, ctx, editor, project.ID, item.ID, revision), http.StatusForbidden, authorityRequired)
		closed := "closed"
		_, err = updateWorkItemRecord(repo, ctx, editor, project.ID, item.ID, store.UpdateWorkItemInput{
			Revision: revision, UpdateRecordInput: store.UpdateRecordInput{Status: &closed},
		})
		requireDomainError(t, err, http.StatusForbidden, authorityRequired)

		results := make([]store.RecordBatchLifecyclePreview, 0, 2)
		for _, action := range []string{"archive", "delete"} {
			plan := preview(editor, action, revision)
			if plan.CanApply || plan.PreviewHash != "" || len(plan.ExecutionOrder) != 0 ||
				len(plan.Items) != 1 || plan.Items[0].Code != authorityRequired || plan.Items[0].Allowed || plan.Items[0].WillChange {
				t.Fatalf("%s preview exposes a changing operation without authority: %+v", action, plan)
			}
			_, err = applyWorkItemBatchLifecycle(repo, ctx, editor, project.ID, store.RecordBatchLifecycleInput{
				Action: action, ExpectedConfigRevision: config.Revision, PreviewHash: strings.Repeat("0", 64),
				Items: []store.WorkItemBatchItem{{ID: item.ID, Revision: revision}},
			})
			requireDomainError(t, err, http.StatusForbidden, authorityRequired)
			results = append(results, plan)
		}
		transition, err := previewWorkItemBatchTransition(repo, ctx, editor, project.ID, statusInput(revision))
		must(t, err)
		if transition.CanApply || transition.PreviewHash != "" || len(transition.Items) != 1 ||
			transition.Items[0].Allowed || transition.Items[0].WillArchive || transition.Items[0].Code != authorityRequired {
			t.Fatalf("batch status preview did not apply the same topology authority: %+v", transition)
		}
		return results
	}

	editorRevision := lifecycleFixtureRevision(t, repo, editor, project.ID, item.ID)
	before := checkEditor(editorRevision)
	if plan := preview(owner, "archive", lifecycleFixtureRevision(t, repo, owner, project.ID, item.ID)); !plan.CanApply {
		t.Fatalf("the initial graph should permit the authorized owner to archive: %+v", plan)
	}
	child, err := createRecordForTest(repo, ctx, owner, project.ID, store.CreateRecordInput{TypeID: "private-step", OwnerID: item.ID, Title: "只有管理员可见的子项"}, "")
	must(t, err)
	_, err = readWorkItemRecord(repo, ctx, editor, project.ID, child.ID)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	if revision := lifecycleFixtureRevision(t, repo, editor, project.ID, item.ID); revision != editorRevision {
		t.Fatal("creating an unreadable child changed the editor's visible work item revision")
	}
	if after := checkEditor(editorRevision); !reflect.DeepEqual(before, after) {
		t.Fatalf("unreadable child changed lifecycle previews: before %#v, after %#v", before, after)
	}
	_, err = setWorkItemArchived(repo, ctx, projectAdmin, project.ID, item.ID,
		lifecycleFixtureRevision(t, repo, projectAdmin, project.ID, item.ID), true)
	requireDomainError(t, err, http.StatusForbidden, authorityRequired)
	ownerRevision := lifecycleFixtureRevision(t, repo, owner, project.ID, item.ID)
	_, err = setWorkItemArchived(repo, ctx, owner, project.ID, item.ID, ownerRevision, true)
	requireDomainError(t, err, http.StatusConflict, "record_has_active_children")
	requireDomainError(t, deleteWorkItemRecord(repo, ctx, owner, project.ID, item.ID, ownerRevision), http.StatusConflict, "record_delete_blocked")

	must(t, deleteWorkItemRecord(repo, ctx, owner, project.ID, child.ID, lifecycleFixtureRevision(t, repo, owner, project.ID, child.ID)))
	_, err = setWorkItemArchived(repo, ctx, owner, project.ID, item.ID, ownerRevision, true)
	must(t, err)
	restored, err := setWorkItemArchived(repo, ctx, editor, project.ID, item.ID,
		lifecycleFixtureRevision(t, repo, editor, project.ID, item.ID), false)
	must(t, err)
	if restored.ArchivedAt != nil {
		t.Fatalf("permitted non-task restore did not reactivate the item: %+v", restored)
	}
	must(t, deleteWorkItemRecord(repo, ctx, owner, project.ID, item.ID, lifecycleFixtureRevision(t, repo, owner, project.ID, item.ID)))
	_, err = restoreWorkItemFromRecycleBin(repo, ctx, editor, project.ID, item.ID,
		recycleFixtureRevision(t, repo, editor, project.ID, item.ID))
	must(t, err)

	transition := statusInput(lifecycleFixtureRevision(t, repo, owner, project.ID, item.ID))
	prepared, err := previewWorkItemBatchTransition(repo, ctx, owner, project.ID, transition)
	must(t, err)
	if !prepared.CanApply || len(prepared.Items) != 1 || !prepared.Items[0].WillArchive {
		t.Fatalf("complete owner authority did not preview the automatic archive: %+v", prepared)
	}
	transition.PreviewHash = prepared.PreviewHash
	transition.IdempotencyKey = "topology-status-archive"
	outcome, err := applyWorkItemBatchTransition(repo, ctx, owner, project.ID, transition)
	must(t, err)
	archive, err := readWorkItemArchivedRecords(repo, ctx, owner, project.ID, store.RecordPageQuery{})
	must(t, err)
	if len(archive.Items) != 1 || archive.Items[0].ID != item.ID || archive.Items[0].Status != "closed" ||
		len(outcome.Items) != 1 || outcome.Items[0].Revision != archive.Items[0].WorkItemRevision {
		t.Fatalf("authorized batch did not archive against the selected pinned status: outcome=%+v archived=%+v", outcome, archive)
	}
}
