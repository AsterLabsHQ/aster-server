package store_test

import (
	"net/http"
	"reflect"
	"testing"
	"time"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/definitionfixture"
	"ones.local/backend/internal/testworld/openplatformfixture"
)

func TestSpaceBusinessLinesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: admin.TenantID, MemberID: "chen", RequestID: "business-line-customer-events"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "工作项业务线")
	must(t, err)
	other, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "其他空间业务线")
	must(t, err)
	config, err := definitionFixtureDraft(ctx, repo, admin, space.ID)
	must(t, err)
	config.Types = []store.ProjectWorkItemType{{ID: "issue", Key: "issue", Name: "事项"}}
	release := publishDefinitionFixture(t, repo, admin, space.ID, config)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "不预置业务线的项目", SpaceID: space.ID}, release.Revision)
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	view := func() store.BusinessLineDirectory {
		t.Helper()
		directory, err := definitionServiceForTest(repo).SpaceBusinessLines(ctx, definitionActorForTest(admin), space.ID)
		must(t, err)
		return directory
	}
	replace := func(revision int64, lines []store.BusinessLineDefinition) (store.BusinessLineDirectory, error) {
		return definitionServiceForTest(repo).ReplaceSpaceBusinessLines(ctx, definitionActorForTest(admin), space.ID, definitionfixture.ReplaceBusinessLineDirectoryInput{Revision: revision, Items: lines})
	}
	if empty := view(); empty.Revision != 0 || len(empty.Items) != 0 {
		t.Fatalf("default space unexpectedly contains business lines: %+v", empty)
	}
	lines := []store.BusinessLineDefinition{
		{ID: "studio", Name: "内容制作", Position: 20, Active: true},
		{ID: "delivery", Name: "产品交付", Position: 10, Active: true},
		{ID: "planning", Name: "规划", ParentID: "delivery", Position: 7, Active: true},
		{ID: "execution", Name: "实施", ParentID: "planning", Position: 1, Active: true},
	}
	first, err := replace(0, lines)
	must(t, err)
	ids := func(directory store.BusinessLineDirectory) []string {
		result := make([]string, 0, len(directory.Items))
		for _, line := range directory.Items {
			result = append(result, line.ID)
		}
		return result
	}
	if first.Revision != 1 || !reflect.DeepEqual(ids(first), []string{"delivery", "planning", "execution", "studio"}) {
		t.Fatalf("nested business lines did not preserve directory order: %+v", first)
	}
	if retry, err := replace(first.Revision, []store.BusinessLineDefinition{lines[3], lines[2], lines[0], lines[1]}); err != nil || !reflect.DeepEqual(first, retry) {
		t.Fatalf("reordering identical input rewrote the directory: %+v / %v", retry, err)
	}
	_, err = replace(0, lines)
	requireStatus(t, err, http.StatusConflict)
	_, err = definitionServiceForTest(repo).ReplaceSpaceBusinessLines(ctx, definitionActorForTest(editor), space.ID, definitionfixture.ReplaceBusinessLineDirectoryInput{Revision: first.Revision, Items: lines})
	requireStatus(t, err, http.StatusNotFound)
	_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(admin), space.ID, editor.MemberID, "member")
	must(t, err)
	_, err = definitionServiceForTest(repo).ReplaceSpaceBusinessLines(ctx, definitionActorForTest(editor), space.ID, definitionfixture.ReplaceBusinessLineDirectoryInput{Revision: first.Revision, Items: lines})
	requireStatus(t, err, http.StatusForbidden)
	invalidTree := append([]store.BusinessLineDefinition(nil), lines...)
	invalidTree[1].ParentID = "execution"
	_, err = replace(first.Revision, invalidTree)
	requireStatus(t, err, http.StatusBadRequest)
	_, err = replace(first.Revision, lines[1:])
	if err == nil || !reflect.DeepEqual(view(), first) {
		t.Fatal("directory replacement silently removed an existing identity")
	}
	_, err = definitionServiceForTest(repo).ReplaceSpaceBusinessLines(ctx, definitionActorForTest(admin), other.ID, definitionfixture.ReplaceBusinessLineDirectoryInput{Items: []store.BusinessLineDefinition{
		{ID: "external", Name: "其他空间", Active: true},
		{ID: "delivery", Name: "另一个交付", Active: true},
	}})
	must(t, err)
	foreign, err := definitionServiceForTest(repo).SpaceBusinessLines(ctx, definitionActorForTest(store.Principal{TenantID: "foreign-tenant", MemberID: admin.MemberID}), space.ID)
	requireStatus(t, err, http.StatusNotFound)
	if len(foreign.Items) != 0 {
		t.Fatalf("foreign tenant received directory data: %+v", foreign)
	}
	credential := installLinkTestApplication(t, repo, admin, project, "业务线读应用", "viewer", []string{
		store.ApplicationScopeWorkItemsRead, store.ApplicationScopeEventsRead, openplatformfixture.ApplicationScopeEventsManage,
	})
	app := issueEventTestPrincipal(t, repo, credential, nil)
	projectView, err := definitionServiceForTest(repo).ProjectBusinessLines(ctx, definitionActorForTest(app), project.ID)
	must(t, err)
	if !reflect.DeepEqual(projectView, first) {
		t.Fatalf("application read returned a different project's directory: %+v", projectView)
	}
	_, err = definitionServiceForTest(repo).SpaceBusinessLines(ctx, definitionActorForTest(app), space.ID)
	requireStatus(t, err, http.StatusForbidden)
	subscription, err := openPlatformTestService(repo).CreateEventSubscription(ctx, openPlatformEventActor(app), openplatformfixture.CreateEventSubscriptionInput{
		InstallationID: credential.Installation.ID, ProjectID: project.ID, EventTypes: []string{"work_item.business_line_changed"},
	})
	must(t, err)

	create := func(title, line, key string) (store.Record, error) {
		return createRecordForTest(repo, ctx, editor, project.ID, store.CreateRecordInput{TypeID: "issue", Title: title, BusinessLineID: line}, key)
	}
	_, err = create("跨空间归属无效", "external", "")
	requireStatus(t, err, http.StatusBadRequest)
	item, err := create("第一条事项", "execution", "first-business-line")
	must(t, err)
	second, err := create("第二条事项", "execution", "")
	must(t, err)
	plain, err := create("保留空归属", "", "")
	must(t, err)
	if item.BusinessLineID != "execution" || plain.BusinessLineID != "" {
		t.Fatalf("assignment or optional legacy state was not returned: %+v / %+v", item, plain)
	}
	if _, err := db.ExecContext(ctx, `UPDATE records SET business_line_id='external', business_line_space_id=$4
		WHERE (tenant_id,project_id,id)=($1,$2,$3)`, admin.TenantID, project.ID, plain.ID, other.ID); err == nil {
		t.Fatal("database accepted a directory from a different project space")
	}
	read, err := readWorkItemRecord(repo, ctx, app, project.ID, item.ID)
	must(t, err)
	if read.BusinessLineID != item.BusinessLineID {
		t.Fatalf("record detail did not project the assigned line: %+v", read)
	}
	query := func(line string, limit int, cursor string) (store.RecordQueryPage, error) {
		return queryRecords(repo, ctx, app, project.ID, store.RecordQueryInput{BusinessLineID: line, Limit: limit, Cursor: cursor})
	}
	filtered, err := query("execution", 1, "")
	must(t, err)
	if len(filtered.Items) != 1 || filtered.Items[0].BusinessLineID != "execution" || filtered.NextCursor == "" {
		t.Fatalf("expected paged results by exact business line: %+v", filtered)
	}
	_, err = query("studio", 1, filtered.NextCursor)
	requireStatus(t, err, http.StatusBadRequest)
	remaining, err := query("execution", 1, filtered.NextCursor)
	must(t, err)
	if len(remaining.Items) != 1 || remaining.Items[0].ID == filtered.Items[0].ID || remaining.NextCursor != "" {
		t.Fatalf("unexpected continuation for the same business line: %+v", remaining)
	}

	lines[1].Active = false
	disabled, err := replace(first.Revision, lines)
	must(t, err)
	byID := func(dir store.BusinessLineDirectory, id string) store.BusinessLine {
		t.Helper()
		for _, line := range dir.Items {
			if line.ID == id {
				return line
			}
		}
		t.Fatalf("business line disappeared: %s", id)
		return store.BusinessLine{}
	}
	if child := byID(disabled, "execution"); !child.Active || child.EffectiveActive {
		t.Fatalf("disabled parent did not stop new assignments across the subtree: %+v", child)
	}
	_, err = create("停用的后代归属", "execution", "")
	requireStatus(t, err, http.StatusBadRequest)
	if replay, err := create("第一条事项", "execution", "first-business-line"); err != nil || replay.ID != item.ID || replay.BusinessLineID != "execution" {
		t.Fatalf("historical replay failed after deactivation: %+v / %v", replay, err)
	}
	history, err := query("execution", 20, "")
	must(t, err)
	if len(history.Items) != 2 {
		t.Fatalf("archiving the line hid the historical records: %+v", history)
	}
	same := item.BusinessLineID
	if untouched, err := updateRecordForTest(repo, ctx, editor, project.ID, item.ID, store.UpdateRecordInput{Revision: item.Revision, BusinessLineID: &same}); err != nil || untouched.Revision != item.Revision {
		t.Fatalf("resubmitting the same historical value changed the record: %+v / %v", untouched, err)
	}
	newGroup := "studio"
	updated, err := updateRecordForTest(repo, ctx, editor, project.ID, item.ID, store.UpdateRecordInput{Revision: item.Revision, BusinessLineID: &newGroup})
	must(t, err)
	if updated.BusinessLineID != newGroup || updated.Revision != item.Revision+1 {
		t.Fatalf("reassignment did not advance the work item: %+v", updated)
	}
	clear := ""
	cleared, err := updateRecordForTest(repo, ctx, editor, project.ID, item.ID, store.UpdateRecordInput{Revision: updated.Revision, BusinessLineID: &clear})
	must(t, err)
	if cleared.BusinessLineID != "" || cleared.Revision != updated.Revision+1 {
		t.Fatalf("clear failed to remove the persisted assignment: %+v", cleared)
	}
	var eventCount int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM event_outbox o JOIN audit_events a
		ON (a.tenant_id,a.project_id,a.id)=(o.tenant_id,o.project_id,o.event_id)
		WHERE a.tenant_id=$1 AND a.project_id=$2 AND a.resource_id=$3 AND a.request_id=$4
		AND o.event_type='work_item.business_line_changed' AND o.customer_visible`,
		admin.TenantID, project.ID, item.ID, editor.RequestID).Scan(&eventCount))
	if eventCount != 2 {
		t.Fatalf("customer outbox missed business line reassign or clear: %d", eventCount)
	}
	eventPage, err := openPlatformTestService(repo).EventSubscriptionEvents(ctx, openPlatformEventActor(app), subscription.ID, openplatformfixture.EventFeedQuery{})
	must(t, err)
	eventValues := make([][2]string, 0, len(eventPage.Items))
	for _, event := range eventPage.Items {
		if event.Resource.ID != item.ID || event.Type != "work_item.business_line_changed" || len(event.Data) != 2 {
			t.Fatalf("invalid business line event in application feed: %+v", event)
		}
		eventValues = append(eventValues, [2]string{string(event.Data["previousBusinessLineId"]), string(event.Data["businessLineId"])})
	}
	if want := [][2]string{{`"execution"`, `"studio"`}, {`"studio"`, "null"}}; !reflect.DeepEqual(eventValues, want) {
		t.Fatalf("business line events lost their original assignment values: %v", eventValues)
	}

	lines[2].ParentID = "studio"
	reparented, err := replace(disabled.Revision, lines)
	must(t, err)
	if !byID(reparented, "execution").EffectiveActive || byID(reparented, "planning").ParentID != "studio" {
		t.Fatalf("moving a subtree did not restore effective activity: %+v", reparented)
	}
	if again, err := create("移动后可选", "execution", ""); err != nil || again.BusinessLineID != second.BusinessLineID {
		t.Fatalf("moved scope did not preserve the original identity: %+v / %v", again, err)
	}

	// Hold an uncommitted directory change so a competing record write must
	// wait for the active tree revision before accepting its assignment.
	archive, err := db.BeginTx(ctx, nil)
	must(t, err)
	defer archive.Rollback()
	_, err = archive.ExecContext(ctx, `UPDATE space_business_line_directories SET revision=revision+1
		WHERE (tenant_id,space_id)=($1,$2)`, admin.TenantID, space.ID)
	must(t, err)
	_, err = archive.ExecContext(ctx, `UPDATE space_business_lines SET active=false WHERE (tenant_id,space_id,id)=($1,$2,'studio')`, admin.TenantID, space.ID)
	must(t, err)
	completed := make(chan error, 1)
	go func() {
		_, err := create("等待目录确认", "execution", "")
		completed <- err
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		select {
		case err := <-completed:
			t.Fatalf("assignment finished before the directory update committed: %v", err)
		default:
		}
		var waiting bool
		must(t, db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity
			WHERE datname=current_database() AND wait_event_type='Lock' AND query LIKE '%space_business_line_directories%')`).Scan(&waiting))
		if waiting {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("record write never reached the directory revision guard")
		}
		time.Sleep(20 * time.Millisecond)
	}
	must(t, archive.Commit())
	requireStatus(t, <-completed, http.StatusBadRequest)
}
