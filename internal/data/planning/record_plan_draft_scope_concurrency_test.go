package planning_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/identityfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestPlanDraftScopedDependencyReplacementRechecksGroupRevocationOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	group, err := repo.Identity.CreateTenantPermissionGroup(ctx, testSubject(admin), admin.RequestID, identityfixture.CreateTenantPermissionGroupInput{
		Name: "计划依赖读取权限", MemberIDs: []string{editor.MemberID},
	})
	must(t, err)
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "计划草稿并发撤权")
	must(t, err)
	const targetType, predecessorType = "plan-task", "group-plan-task"
	config := projectfixture.NodeFlowDefinition()
	config.Types = append(config.Types,
		configmodel.ProjectWorkItemType{ID: targetType, Key: targetType, Name: "计划任务", IsTask: true},
		configmodel.ProjectWorkItemType{ID: predecessorType, Key: predecessorType, Name: "受限前置任务", IsTask: true,
			ReadGroupIDs: []string{group.ID}},
	)
	release := publishPlanTemplate(t, repo, admin, space.ID, config)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{Name: "计划草稿并发撤权", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	root, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "计划"}, "")
	must(t, err)
	createTask := func(typeID, title string) string {
		t.Helper()
		task, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: typeID, Title: title, OwnerID: root.ID}, "")
		must(t, err)
		return task.ID
	}
	target := "record:" + createTask(targetType, "装配")
	predecessorRecordID := createTask(predecessorType, "备料")
	predecessor := "record:" + predecessorRecordID
	readDraft := func(actor testworld.Actor) planningbiz.RecordPlanDraft {
		t.Helper()
		draft, err := repo.Planning.RecordPlanDraft(ctx, planningActor(actor), project.ID, root.ID)
		must(t, err)
		return draft
	}
	deps := []planningbiz.PlanActivityDependency{{PredecessorID: predecessor, Kind: "finish_to_start"}}
	staged, err := repo.Planning.SaveRecordPlanDraft(ctx, planningActor(admin), project.ID, root.ID, planningbiz.SaveRecordPlanDraftInput{
		Revision: readDraft(admin).Revision,
		Changes:  []planningbiz.RecordPlanDraftEdit{{RowID: target, Dependencies: &deps}},
	})
	must(t, err)
	editorView := readDraft(editor)
	if len(editorView.Changes) != 1 || editorView.Changes[0].Dependencies == nil || len(*editorView.Changes[0].Dependencies) != 1 ||
		(*editorView.Changes[0].Dependencies)[0].PredecessorID != predecessor {
		t.Fatalf("editor group did not initially expose the staged dependency: %+v", editorView)
	}
	// The empty replacement omits the old endpoint. Even so, authorization
	// must serialize against revocation of the group that made it readable.
	replace := planningbiz.SaveRecordPlanDraftInput{
		Revision: editorView.Revision,
		Changes:  []planningbiz.RecordPlanDraftEdit{{RowID: target, Dependencies: &[]planningbiz.PlanActivityDependency{}}},
	}
	assertPermissionGroupRevocationOverlap(t, db, editor, project.ID, group.ID, http.StatusConflict, "stale_record_plan_draft_revision",
		func(ctx context.Context) error {
			_, err := repo.Planning.SaveRecordPlanDraft(ctx, planningActor(editor), project.ID, root.ID, replace)
			return err
		})
	revoked := readDraft(editor)
	if !revoked.CanEdit || len(revoked.Changes) != 0 || revoked.Revision == editorView.Revision {
		t.Fatalf("revocation did not remove just the protected projection: %+v", revoked)
	}
	replace.Revision = revoked.Revision
	retried, err := repo.Planning.SaveRecordPlanDraft(ctx, planningActor(editor), project.ID, root.ID, replace)
	must(t, err)
	if len(retried.Changes) != 0 || retried.Revision != revoked.Revision {
		t.Fatalf("retry disclosed a protected dependency: %+v", retried)
	}
	if current := readDraft(admin); current.Revision != staged.Revision || len(current.Changes) != 1 ||
		current.Changes[0].Dependencies == nil || len(*current.Changes[0].Dependencies) != 1 ||
		(*current.Changes[0].Dependencies)[0].PredecessorID != predecessor {
		t.Fatalf("scoped empty replacement changed the protected staged dependency: %+v", current)
	}

	// Restore the grant for the reverse order. The same replacement must now
	// commit while the editor still has permission and before the revoke.
	restoredGroup, err := repo.Identity.UpdateTenantPermissionGroup(ctx, testSubject(admin), admin.RequestID, group.ID, identityfixture.UpdateTenantPermissionGroupInput{
		Revision: group.Revision, Name: group.Name, Active: true, MemberIDs: []string{editor.MemberID},
	})
	must(t, err)
	if restored := readDraft(editor); restored.Revision != editorView.Revision || len(restored.Changes) != 1 {
		t.Fatalf("restored group did not restore the original draft projection: %+v", restored)
	}
	replace.Revision = editorView.Revision
	overlap, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	head, err := db.BeginTx(overlap, nil)
	must(t, err)
	defer head.Rollback()
	var headPID int
	must(t, head.QueryRowContext(overlap, `SELECT pg_backend_pid() FROM record_plan_drafts
		WHERE (tenant_id,project_id,record_id)=($1,$2,$3) FOR UPDATE`, admin.TenantID, project.ID, root.ID).Scan(&headPID))

	var saved planningbiz.RecordPlanDraft
	saveDone := make(chan error, 1)
	go func() {
		var err error
		saved, err = repo.Planning.SaveRecordPlanDraft(overlap, planningActor(editor), project.ID, root.ID, replace)
		saveDone <- err
	}()
	// The draft's plain SELECT can proceed. Its UPDATE blocks only after the
	// save has checked the token and taken the shared permission-group lock.
	savePID := pgfixture.WaitForBlockedStatement(t, overlap, db, headPID, "UPDATE record_plan_drafts", saveDone)
	revokeDone := make(chan error, 1)
	go func() {
		_, err := repo.Identity.UpdateTenantPermissionGroup(overlap, testSubject(admin), admin.RequestID, group.ID, identityfixture.UpdateTenantPermissionGroupInput{
			Revision: restoredGroup.Revision, Name: group.Name, Active: false,
		})
		revokeDone <- err
	}()
	pgfixture.WaitForBlockedStatement(t, overlap, db, savePID, "FROM tenant_permission_groups", revokeDone)
	must(t, head.Commit())
	for _, done := range []<-chan error{saveDone, revokeDone} {
		select {
		case err := <-done:
			must(t, err)
		case <-overlap.Done():
			t.Fatalf("save and later revoke did not commit: %v", overlap.Err())
		}
	}
	if len(saved.Changes) != 0 || saved.Revision != revoked.Revision {
		t.Fatalf("authorized replacement did not commit before revocation: %+v", saved)
	}
	if current := readDraft(admin); len(current.Changes) != 0 || current.Revision == staged.Revision {
		t.Fatalf("authorized replacement did not remove the staged dependency: %+v", current)
	}
	_, err = repo.WorkItems.Record(ctx, workItemActor(editor), project.ID, predecessorRecordID)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
}
