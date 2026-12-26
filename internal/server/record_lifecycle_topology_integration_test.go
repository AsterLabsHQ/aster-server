package server_test

import (
	"net/http"
	"reflect"
	"slices"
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

func TestWorkItemLifecycleAuthorityOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: owner.TenantID, MemberID: "zhou"}
	projectAdmin := testworld.Actor{TenantID: owner.TenantID, MemberID: "chen"}
	viewer := testworld.Actor{TenantID: owner.TenantID, MemberID: "lin"}
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, owner), "归档和删除的权限")
	must(t, err)
	definition := projectfixture.SampleDefinition()
	definition.Revision = 1
	definition.Workflows[0].Statuses[1].ArchiveOnEnter = true
	definition.Types[0].ActionPolicy = nil
	editors := &configmodel.WorkItemActionRule{ProjectEditors: true}
	policy := &configmodel.WorkItemActionPolicy{Archive: editors, Delete: editors, Recover: editors}
	definition.Types = append(definition.Types,
		configmodel.ProjectWorkItemType{ID: "delegated", Key: "delegated", Name: "授权给成员", ActionPolicy: policy,
			WorkflowIDs: []string{"regular"}, DefaultWorkflowID: "regular"},
		configmodel.ProjectWorkItemType{ID: "open-step", Key: "open-step", Name: "公开工序", IsTask: true},
		configmodel.ProjectWorkItemType{ID: "private-step", Key: "private-step", Name: "私密工序", IsTask: true, Visibility: "participants"},
	)
	release := publishAPITestTemplate(t, world, owner, space.ID, definition)
	project, err := createAPITestProjectFromTemplate(t, ctx, world, owner, configmodel.CreateProjectInput{Name: "归档和删除", SpaceID: space.ID}, release)
	must(t, err)
	for _, member := range []struct {
		actor testworld.Actor
		role  string
	}{{projectAdmin, "admin"}, {editor, "editor"}, {viewer, "viewer"}} {
		_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), project.ID, member.actor.MemberID, member.role)
		must(t, err)
	}
	config, err := world.Definition.Config(ctx, definitionActorForAPITest(t, owner), project.ID)
	must(t, err)
	create := func(typeID, title, ownerID string) string {
		t.Helper()
		item, err := createAPITestRecord(t, world.WorkItems, ctx, owner, project.ID, workitemmodel.CreateWorkItemInput{TypeID: typeID, Title: title, OwnerID: ownerID}, "")
		must(t, err)
		return item.ID
	}
	revision := func(actor testworld.Actor, id string) workitemmodel.WorkItemRevision {
		t.Helper()
		return lifecycleFixtureRevision(t, world, actor, project.ID, id)
	}
	archive := func(actor testworld.Actor, id string, archived bool) error {
		t.Helper()
		_, err := world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, actor), project.ID, id, revision(actor, id), archived)
		return err
	}
	remove := func(actor testworld.Actor, id string) error {
		t.Helper()
		return world.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, actor), project.ID, id, revision(actor, id))
	}
	terminate := func(actor testworld.Actor, id string) error {
		t.Helper()
		_, err := world.WorkItems.TerminateRecord(ctx, workItemActorForAPITest(t, actor), project.ID, id, workitembiz.TerminateRecordInput{Revision: revision(actor, id)})
		return err
	}
	closeItem := func(actor testworld.Actor, id string) error {
		t.Helper()
		status := "closed"
		_, err := world.WorkItems.UpdateWorkItem(ctx, workItemActorForAPITest(t, actor), project.ID, id, workitembiz.UpdateWorkItemInput{Revision: revision(actor, id), Status: &status})
		return err
	}
	assertActions := func(actor testworld.Actor, id string, want ...string) {
		t.Helper()
		form, err := world.WorkItems.RecordDetailForm(ctx, workItemActorForAPITest(t, actor), project.ID, id)
		must(t, err)
		if form.LifecycleActions == nil || !slices.Equal(form.LifecycleActions, want) {
			t.Fatalf("lifecycle actions of %s = %#v, want %v", actor.MemberID, form.LifecycleActions, want)
		}
	}

	// Without a rule an administrator of the project needs no further role.
	plain := create("bug", "没有配置规则", "")
	assertActions(projectAdmin, plain, "archive", "terminate", "freeze", "delete", "changeType")
	assertActions(editor, plain, "freeze", "changeType")
	assertActions(viewer, plain)
	for _, change := range []func() error{
		func() error { return archive(editor, plain, true) },
		func() error { return remove(editor, plain) },
		func() error { return closeItem(editor, plain) },
	} {
		requireDomainError(t, change(), http.StatusForbidden, "record_action_forbidden")
	}
	must(t, archive(projectAdmin, plain, true))
	assertActions(projectAdmin, plain, "unarchive", "delete")
	assertActions(editor, plain, "unarchive")
	must(t, archive(editor, plain, false))
	must(t, remove(projectAdmin, plain))
	_, err = world.WorkItems.RestoreRecordFromRecycleBin(ctx, workItemActorForAPITest(t, projectAdmin), project.ID, plain, recycleFixtureRevision(t, world, projectAdmin, project.ID, plain))
	must(t, err)
	must(t, closeItem(projectAdmin, plain))
	assertActions(projectAdmin, plain, "unarchive", "delete")

	// A member with the rule gets the same answer for each kind of dependency.
	parents := []string{create("delegated", "有可见子项", ""), create("delegated", "有隐藏子项", "")}
	children := []string{create("open-step", "可见子项", parents[0]), create("private-step", "隐藏子项", parents[1])}
	_, err = world.WorkItems.Record(ctx, workItemActorForAPITest(t, editor), project.ID, children[1])
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	answers := make([][]string, len(parents))
	for i, id := range parents {
		assertActions(editor, id, "archive", "terminate", "freeze", "delete", "changeType")
		for _, attempt := range []struct {
			err  error
			code string
		}{{archive(editor, id, true), "record_archive_blocked"}, {closeItem(editor, id), "record_archive_blocked"}, {remove(editor, id), "record_delete_blocked"}, {terminate(editor, id), "record_termination_blocked"}} {
			requireDomainError(t, attempt.err, http.StatusConflict, attempt.code)
			answers[i] = append(answers[i], attempt.err.Error())
		}
		for _, action := range []string{"archive", "delete"} {
			plan, err := world.WorkItems.PreviewRecordBatchLifecycle(ctx, workItemActorForAPITest(t, editor), project.ID, workitembiz.RecordBatchLifecycleInput{
				Action: action, ExpectedConfigRevision: config.Revision, Items: []workitemdata.WorkItemBatchItem{{ID: id, Revision: revision(editor, id)}},
			})
			must(t, err)
			if plan.CanApply || len(plan.Items) != 1 || plan.Items[0].Code != "record_"+action+"_blocked" {
				t.Fatalf("%s preview = %+v", action, plan)
			}
			answers[i] = append(answers[i], plan.Items[0].Message)
		}
		requireDomainError(t, archive(projectAdmin, id, true), http.StatusConflict, "record_has_active_children")
		requireDomainError(t, terminate(projectAdmin, id), http.StatusConflict, "record_has_active_children")
		requireDomainError(t, remove(projectAdmin, id), http.StatusConflict, "record_delete_blocked")
	}
	if !reflect.DeepEqual(answers[0], answers[1]) {
		t.Fatalf("a hidden child is distinguishable from a visible one: %v", answers)
	}

	must(t, remove(projectAdmin, children[1]))
	transition := workitembiz.RecordBatchTransitionInput{ExpectedConfigRevision: config.Revision,
		Items: []workitemdata.RecordBatchTransitionItem{{ID: parents[1], Revision: revision(editor, parents[1]), Status: "closed"}}}
	prepared, err := world.WorkItems.PreviewRecordBatchTransition(ctx, workItemActorForAPITest(t, editor), project.ID, transition)
	must(t, err)
	if !prepared.CanApply || len(prepared.Items) != 1 || !prepared.Items[0].WillArchive {
		t.Fatalf("preview of the automatic archive = %+v", prepared)
	}
	transition.PreviewHash, transition.IdempotencyKey = prepared.PreviewHash, "status-archive"
	outcome, err := world.WorkItems.ApplyRecordBatchTransition(ctx, workItemActorForAPITest(t, editor), project.ID, transition)
	must(t, err)
	replayed, err := world.WorkItems.ApplyRecordBatchTransition(ctx, workItemActorForAPITest(t, editor), project.ID, transition)
	must(t, err)
	if !reflect.DeepEqual(outcome, replayed) {
		t.Fatalf("replay = %+v, want %+v", replayed, outcome)
	}
	assertActions(editor, parents[1], "unarchive", "delete")
	must(t, archive(editor, parents[1], false))
	must(t, remove(editor, parents[1]))
	_, err = world.WorkItems.RestoreRecordFromRecycleBin(ctx, workItemActorForAPITest(t, editor), project.ID, parents[1], recycleFixtureRevision(t, world, editor, project.ID, parents[1]))
	must(t, err)
}
