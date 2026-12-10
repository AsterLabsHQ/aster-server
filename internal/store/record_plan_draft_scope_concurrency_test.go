package store_test

import (
	"context"
	"database/sql"
	"net/http"
	"testing"
	"time"

	"ones.local/backend/internal/store"
)

func TestPlanDraftScopedDependencyReplacementRechecksGroupRevocationOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	group, err := identityServiceForTest(repo).CreateTenantPermissionGroup(ctx, identitySubjectForTest(admin), admin.RequestID, store.CreateTenantPermissionGroupInput{
		Name: "计划依赖读取权限", MemberIDs: []string{editor.MemberID},
	})
	must(t, err)
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "计划草稿并发撤权")
	must(t, err)
	const targetType, predecessorType = "plan-task", "group-plan-task"
	config := nodeFlowConfiguration()
	config.Types = append(config.Types,
		store.ProjectWorkItemType{ID: targetType, Key: targetType, Name: "计划任务", IsTask: true},
		store.ProjectWorkItemType{ID: predecessorType, Key: predecessorType, Name: "受限前置任务", IsTask: true,
			ReadGroupIDs: []string{group.ID}},
	)
	release := publishDefinitionFixture(t, repo, admin, space.ID, config)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "计划草稿并发撤权", SpaceID: space.ID}, release.Revision)
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	root, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "delivery", Title: "计划"}, "")
	must(t, err)
	createTask := func(typeID, title string) string {
		t.Helper()
		task, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: typeID, Title: title, OwnerID: root.ID}, "")
		must(t, err)
		return task.ID
	}
	target := "record:" + createTask(targetType, "装配")
	predecessorRecordID := createTask(predecessorType, "备料")
	predecessor := "record:" + predecessorRecordID
	readDraft := func(actor store.Principal) store.RecordPlanDraft {
		t.Helper()
		draft, err := store.PlanningForTest(repo).RecordPlanDraft(ctx, actor, project.ID, root.ID)
		must(t, err)
		return draft
	}
	deps := []store.PlanActivityDependency{{PredecessorID: predecessor, Kind: "finish_to_start"}}
	staged, err := store.PlanningForTest(repo).SaveRecordPlanDraft(ctx, admin, project.ID, root.ID, store.SaveRecordPlanDraftInput{
		Revision: readDraft(admin).Revision,
		Changes:  []store.RecordPlanDraftEdit{{RowID: target, Dependencies: &deps}},
	})
	must(t, err)
	editorView := readDraft(editor)
	if len(editorView.Changes) != 1 || editorView.Changes[0].Dependencies == nil || len(*editorView.Changes[0].Dependencies) != 1 ||
		(*editorView.Changes[0].Dependencies)[0].PredecessorID != predecessor {
		t.Fatalf("editor group did not initially expose the staged dependency: %+v", editorView)
	}
	// The empty replacement omits the old endpoint. Even so, authorization
	// must serialize against revocation of the group that made it readable.
	replace := store.SaveRecordPlanDraftInput{
		Revision: editorView.Revision,
		Changes:  []store.RecordPlanDraftEdit{{RowID: target, Dependencies: &[]store.PlanActivityDependency{}}},
	}
	assertPermissionGroupRevocationOverlap(t, db, editor, project.ID, group.ID, http.StatusConflict, "stale_record_plan_draft_revision",
		func(ctx context.Context) error {
			_, err := store.PlanningForTest(repo).SaveRecordPlanDraft(ctx, editor, project.ID, root.ID, replace)
			return err
		})
	revoked := readDraft(editor)
	if !revoked.CanEdit || len(revoked.Changes) != 0 || revoked.Revision == editorView.Revision {
		t.Fatalf("revocation did not remove just the protected projection: %+v", revoked)
	}
	replace.Revision = revoked.Revision
	retried, err := store.PlanningForTest(repo).SaveRecordPlanDraft(ctx, editor, project.ID, root.ID, replace)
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
	restoredGroup, err := identityServiceForTest(repo).UpdateTenantPermissionGroup(ctx, identitySubjectForTest(admin), admin.RequestID, group.ID, store.UpdateTenantPermissionGroupInput{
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

	var saved store.RecordPlanDraft
	saveDone := make(chan error, 1)
	go func() {
		var err error
		saved, err = store.PlanningForTest(repo).SaveRecordPlanDraft(overlap, editor, project.ID, root.ID, replace)
		saveDone <- err
	}()
	// The draft's plain SELECT can proceed. Its UPDATE blocks only after the
	// save has checked the token and taken the shared permission-group lock.
	savePID := waitForBlockedDraftOperation(t, overlap, db, headPID, "UPDATE record_plan_drafts", saveDone)
	revokeDone := make(chan error, 1)
	go func() {
		_, err := identityServiceForTest(repo).UpdateTenantPermissionGroup(overlap, identitySubjectForTest(admin), admin.RequestID, group.ID, store.UpdateTenantPermissionGroupInput{
			Revision: restoredGroup.Revision, Name: group.Name, Active: false,
		})
		revokeDone <- err
	}()
	waitForBlockedDraftOperation(t, overlap, db, savePID, "FROM tenant_permission_groups", revokeDone)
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
	_, err = readWorkItemRecord(repo, ctx, editor, project.ID, predecessorRecordID)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
}

func waitForBlockedDraftOperation(t *testing.T, ctx context.Context, db *sql.DB, blocker int, statement string, done <-chan error) int {
	t.Helper()
	poll := time.NewTicker(20 * time.Millisecond)
	defer poll.Stop()
	for {
		var pid int
		must(t, db.QueryRowContext(ctx, `SELECT COALESCE((SELECT pid FROM pg_stat_activity
			WHERE $1::integer = ANY(pg_blocking_pids(pid)) AND strpos(query,$2) > 0 LIMIT 1),0)`, blocker, statement).Scan(&pid))
		if pid != 0 {
			return pid
		}
		select {
		case err := <-done:
			t.Fatalf("%s finished without waiting for backend %d: %v", statement, blocker, err)
		case <-ctx.Done():
			t.Fatalf("%s did not wait for backend %d: %v", statement, blocker, ctx.Err())
		case <-poll.C:
		}
	}
}
