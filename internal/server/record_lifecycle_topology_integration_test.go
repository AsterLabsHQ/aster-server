package server_test

import (
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemdata "github.com/AsterLabsHQ/aster-server/internal/data/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestWorkItemLifecycleTopologyNoninterferenceOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: owner.TenantID, MemberID: "zhou"}
	projectAdmin := testworld.Actor{TenantID: owner.TenantID, MemberID: "chen"}
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, owner), "生命周期拓扑访问")
	must(t, err)
	definition := projectfixture.SampleDefinition()
	definition.Revision = 1
	definition.Workflows[0].Statuses[1].ArchiveOnEnter = true
	definition.Types[0].ActionPolicy = &configmodel.WorkItemActionPolicy{
		Delete:  &configmodel.WorkItemActionRule{ProjectEditors: true},
		Recover: &configmodel.WorkItemActionRule{ProjectEditors: true},
	}
	definition.Types = append(definition.Types, configmodel.ProjectWorkItemType{
		ID: "private-step", Key: "private-step", Name: "私密工序", IsTask: true, Visibility: "participants",
	})
	release := publishAPITestTemplate(t, world, owner, space.ID, definition)
	project, err := createAPITestProjectFromTemplate(t, ctx, world, owner, configmodel.CreateProjectInput{Name: "同一工作项拓扑变化", SpaceID: space.ID}, release)
	must(t, err)
	_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), project.ID, editor.MemberID, "editor")
	must(t, err)
	_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), project.ID, projectAdmin.MemberID, "admin")
	must(t, err)
	config, err := world.Definition.Config(ctx, definitionActorForAPITest(t, owner), project.ID)
	must(t, err)
	item, err := createAPITestRecord(t, world.WorkItems, ctx, owner, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "公开项"}, "")
	must(t, err)

	const authorityRequired = "record_lifecycle_topology_authority_required"
	preview := func(actor testworld.Actor, action string, revision workitemmodel.WorkItemRevision) workitembiz.RecordBatchLifecyclePreview {
		t.Helper()
		plan, err := world.WorkItems.PreviewRecordBatchLifecycle(ctx, workItemActorForAPITest(t, actor), project.ID, workitembiz.RecordBatchLifecycleInput{
			Action: action, ExpectedConfigRevision: config.Revision, Items: []workitemdata.WorkItemBatchItem{{ID: item.ID, Revision: revision}},
		})
		must(t, err)
		return plan
	}
	statusInput := func(revision workitemmodel.WorkItemRevision) workitembiz.RecordBatchTransitionInput {
		return workitembiz.RecordBatchTransitionInput{ExpectedConfigRevision: config.Revision,
			Items: []workitemdata.RecordBatchTransitionItem{{ID: item.ID, Revision: revision, Status: "closed"}}}
	}
	checkEditor := func(revision workitemmodel.WorkItemRevision) []workitembiz.RecordBatchLifecyclePreview {
		t.Helper()
		_, err := world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, editor), project.ID, item.ID, revision, true)
		requireDomainError(t, err, http.StatusForbidden, authorityRequired)
		requireDomainError(t, world.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, editor), project.ID, item.ID, revision), http.StatusForbidden, authorityRequired)
		closed := "closed"
		_, err = world.WorkItems.UpdateWorkItem(ctx, workItemActorForAPITest(t, editor), project.ID, item.ID, workitembiz.UpdateWorkItemInput{
			Revision: revision, Status: &closed,
		})
		requireDomainError(t, err, http.StatusForbidden, authorityRequired)

		results := make([]workitembiz.RecordBatchLifecyclePreview, 0, 2)
		for _, action := range []string{"archive", "delete"} {
			plan := preview(editor, action, revision)
			if plan.CanApply || plan.PreviewHash != "" || len(plan.ExecutionOrder) != 0 ||
				len(plan.Items) != 1 || plan.Items[0].Code != authorityRequired || plan.Items[0].Allowed || plan.Items[0].WillChange {
				t.Fatalf("%s preview exposes a changing operation without authority: %+v", action, plan)
			}
			_, err = world.WorkItems.ApplyRecordBatchLifecycle(ctx, workItemActorForAPITest(t, editor), project.ID, workitembiz.RecordBatchLifecycleInput{
				Action: action, ExpectedConfigRevision: config.Revision, PreviewHash: strings.Repeat("0", 64),
				Items: []workitemdata.WorkItemBatchItem{{ID: item.ID, Revision: revision}},
			})
			requireDomainError(t, err, http.StatusForbidden, authorityRequired)
			results = append(results, plan)
		}
		transition, err := world.WorkItems.PreviewRecordBatchTransition(ctx, workItemActorForAPITest(t, editor), project.ID, statusInput(revision))
		must(t, err)
		if transition.CanApply || transition.PreviewHash != "" || len(transition.Items) != 1 ||
			transition.Items[0].Allowed || transition.Items[0].WillArchive || transition.Items[0].Code != authorityRequired {
			t.Fatalf("batch status preview did not apply the same topology authority: %+v", transition)
		}
		return results
	}

	editorRevision := lifecycleFixtureRevision(t, world, editor, project.ID, item.ID)
	before := checkEditor(editorRevision)
	if plan := preview(owner, "archive", lifecycleFixtureRevision(t, world, owner, project.ID, item.ID)); !plan.CanApply {
		t.Fatalf("the initial graph should permit the authorized owner to archive: %+v", plan)
	}
	child, err := createAPITestRecord(t, world.WorkItems, ctx, owner, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "private-step", OwnerID: item.ID, Title: "只有管理员可见的子项"}, "")
	must(t, err)
	_, err = world.WorkItems.Record(ctx, workItemActorForAPITest(t, editor), project.ID, child.ID)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	if revision := lifecycleFixtureRevision(t, world, editor, project.ID, item.ID); revision != editorRevision {
		t.Fatal("creating an unreadable child changed the editor's visible work item revision")
	}
	if after := checkEditor(editorRevision); !reflect.DeepEqual(before, after) {
		t.Fatalf("unreadable child changed lifecycle previews: before %#v, after %#v", before, after)
	}
	_, err = world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, projectAdmin), project.ID, item.ID,
		lifecycleFixtureRevision(t, world, projectAdmin, project.ID, item.ID), true)
	requireDomainError(t, err, http.StatusForbidden, authorityRequired)
	ownerRevision := lifecycleFixtureRevision(t, world, owner, project.ID, item.ID)
	_, err = world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, owner), project.ID, item.ID, ownerRevision, true)
	requireDomainError(t, err, http.StatusConflict, "record_has_active_children")
	requireDomainError(t, world.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, owner), project.ID, item.ID, ownerRevision), http.StatusConflict, "record_delete_blocked")

	must(t, world.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, owner), project.ID, child.ID, lifecycleFixtureRevision(t, world, owner, project.ID, child.ID)))
	_, err = world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, owner), project.ID, item.ID, ownerRevision, true)
	must(t, err)
	restored, err := world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, editor), project.ID, item.ID,
		lifecycleFixtureRevision(t, world, editor, project.ID, item.ID), false)
	must(t, err)
	if restored.ArchivedAt != nil {
		t.Fatalf("permitted non-task restore did not reactivate the item: %+v", restored)
	}
	must(t, world.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, owner), project.ID, item.ID, lifecycleFixtureRevision(t, world, owner, project.ID, item.ID)))
	_, err = world.WorkItems.RestoreRecordFromRecycleBin(ctx, workItemActorForAPITest(t, editor), project.ID, item.ID,
		recycleFixtureRevision(t, world, editor, project.ID, item.ID))
	must(t, err)

	transition := statusInput(lifecycleFixtureRevision(t, world, owner, project.ID, item.ID))
	prepared, err := world.WorkItems.PreviewRecordBatchTransition(ctx, workItemActorForAPITest(t, owner), project.ID, transition)
	must(t, err)
	if !prepared.CanApply || len(prepared.Items) != 1 || !prepared.Items[0].WillArchive {
		t.Fatalf("complete owner authority did not preview the automatic archive: %+v", prepared)
	}
	transition.PreviewHash = prepared.PreviewHash
	transition.IdempotencyKey = "topology-status-archive"
	outcome, err := world.WorkItems.ApplyRecordBatchTransition(ctx, workItemActorForAPITest(t, owner), project.ID, transition)
	must(t, err)
	archive, err := world.WorkItems.ArchivedRecords(ctx, workItemActorForAPITest(t, owner), project.ID, workitemmodel.RecordPageQuery{})
	must(t, err)
	if len(archive.Items) != 1 || archive.Items[0].ID != item.ID || archive.Items[0].Status != "closed" ||
		len(outcome.Items) != 1 || outcome.Items[0].Revision != archive.Items[0].WorkItemRevision {
		t.Fatalf("authorized batch did not archive against the selected pinned status: outcome=%+v archived=%+v", outcome, archive)
	}
}
