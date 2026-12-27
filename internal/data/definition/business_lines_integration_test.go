package definition_test

import (
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/definitionfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/openplatformfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/workitemqueryfixture"
)

func TestSpaceBusinessLinesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen", RequestID: "business-line-customer-events"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "工作项业务线")
	must(t, err)
	other, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "其他空间业务线")
	must(t, err)
	config := configmodel.ProjectDefinition{}
	config.Types = []configmodel.ProjectWorkItemType{{ID: "issue", Key: "issue", Name: "事项"}}
	release := publishDefinitionTemplate(t, repo, admin, space.ID, config)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{Name: "不预置业务线的项目", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	view := func() definitionmodel.BusinessLineDirectory {
		t.Helper()
		directory, err := repo.Definition.SpaceBusinessLines(ctx, definitionActorForTest(admin), space.ID)
		must(t, err)
		return directory
	}
	replace := func(revision int64, lines []definitionmodel.BusinessLineDefinition) (definitionmodel.BusinessLineDirectory, error) {
		return repo.Definition.ReplaceSpaceBusinessLines(ctx, definitionActorForTest(admin), space.ID, definitionfixture.ReplaceBusinessLineDirectoryInput{Revision: revision, Items: lines})
	}
	if empty := view(); empty.Revision != 0 || len(empty.Items) != 0 {
		t.Fatalf("default space unexpectedly contains business lines: %+v", empty)
	}
	lines := []definitionmodel.BusinessLineDefinition{
		{ID: "studio", Name: "内容制作", Position: 20, Active: true},
		{ID: "delivery", Name: "产品交付", Position: 10, Active: true},
		{ID: "planning", Name: "规划", ParentID: "delivery", Position: 7, Active: true},
		{ID: "execution", Name: "实施", ParentID: "planning", Position: 1, Active: true},
	}
	first, err := replace(0, lines)
	must(t, err)
	ids := func(directory definitionmodel.BusinessLineDirectory) []string {
		result := make([]string, 0, len(directory.Items))
		for _, line := range directory.Items {
			result = append(result, line.ID)
		}
		return result
	}
	if first.Revision != 1 || !reflect.DeepEqual(ids(first), []string{"delivery", "planning", "execution", "studio"}) {
		t.Fatalf("nested business lines did not preserve directory order: %+v", first)
	}
	if retry, err := replace(first.Revision, []definitionmodel.BusinessLineDefinition{lines[3], lines[2], lines[0], lines[1]}); err != nil || !reflect.DeepEqual(first, retry) {
		t.Fatalf("reordering identical input rewrote the directory: %+v / %v", retry, err)
	}
	_, err = replace(0, lines)
	requireStatus(t, err, http.StatusConflict)
	_, err = repo.Definition.ReplaceSpaceBusinessLines(ctx, definitionActorForTest(editor), space.ID, definitionfixture.ReplaceBusinessLineDirectoryInput{Revision: first.Revision, Items: lines})
	requireStatus(t, err, http.StatusNotFound)
	_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForTest(admin), space.ID, editor.MemberID, "member")
	must(t, err)
	_, err = repo.Definition.ReplaceSpaceBusinessLines(ctx, definitionActorForTest(editor), space.ID, definitionfixture.ReplaceBusinessLineDirectoryInput{Revision: first.Revision, Items: lines})
	requireStatus(t, err, http.StatusForbidden)
	invalidTree := append([]definitionmodel.BusinessLineDefinition(nil), lines...)
	invalidTree[1].ParentID = "execution"
	_, err = replace(first.Revision, invalidTree)
	requireStatus(t, err, http.StatusBadRequest)
	_, err = replace(first.Revision, lines[1:])
	if err == nil || !reflect.DeepEqual(view(), first) {
		t.Fatal("directory replacement silently removed an existing identity")
	}
	_, err = repo.Definition.ReplaceSpaceBusinessLines(ctx, definitionActorForTest(admin), other.ID, definitionfixture.ReplaceBusinessLineDirectoryInput{Items: []definitionmodel.BusinessLineDefinition{
		{ID: "external", Name: "其他空间", Active: true},
		{ID: "delivery", Name: "另一个交付", Active: true},
	}})
	must(t, err)
	foreign, err := repo.Definition.SpaceBusinessLines(ctx, definitionActorForTest(testworld.Actor{TenantID: "foreign-tenant", MemberID: admin.MemberID}), space.ID)
	requireStatus(t, err, http.StatusNotFound)
	if len(foreign.Items) != 0 {
		t.Fatalf("foreign tenant received directory data: %+v", foreign)
	}
	credential := installLinkTestApplication(t, repo, admin, project, "业务线读应用", "viewer", []string{
		"work_items:read", "events:read", openplatformfixture.ApplicationScopeEventsManage,
	})
	app := issueEventTestPrincipal(t, repo, credential, nil)
	projectView, err := repo.Definition.ProjectBusinessLines(ctx, definitionActorForTest(app), project.ID)
	must(t, err)
	if !reflect.DeepEqual(projectView, first) {
		t.Fatalf("application read returned a different project's directory: %+v", projectView)
	}
	_, err = repo.Definition.SpaceBusinessLines(ctx, definitionActorForTest(app), space.ID)
	requireStatus(t, err, http.StatusForbidden)
	subscription, err := repo.OpenPlatform.CreateEventSubscription(ctx, openPlatformEventActor(app), openplatformfixture.CreateEventSubscriptionInput{
		InstallationID: credential.Installation.ID, ProjectID: project.ID, EventTypes: []string{"work_item.business_line_changed"},
	})
	must(t, err)

	create := func(title, line, key string) (workitemmodel.Record, error) {
		return repo.WorkItems.CreateWorkItem(ctx, workItemActor(editor), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "issue", Title: title, BusinessLineID: line}, key)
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
	read, err := repo.WorkItems.Record(ctx, workItemActor(app), project.ID, item.ID)
	must(t, err)
	if read.BusinessLineID != item.BusinessLineID {
		t.Fatalf("record detail did not project the assigned line: %+v", read)
	}
	query := func(line string, limit int, cursor string) (workitemqueryfixture.RecordQueryPage, error) {
		return repo.WorkItemQuery.QueryRecords(ctx, workItemQueryCaller(app), project.ID, workitemqueryfixture.RecordQueryInput{BusinessLineID: line, Limit: limit, Cursor: cursor})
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
	byID := func(dir definitionmodel.BusinessLineDirectory, id string) definitionmodel.BusinessLine {
		t.Helper()
		for _, line := range dir.Items {
			if line.ID == id {
				return line
			}
		}
		t.Fatalf("business line disappeared: %s", id)
		return definitionmodel.BusinessLine{}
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
	if untouched, err := repo.WorkItems.UpdateRecord(ctx, workItemActor(editor), project.ID, item.ID, workitemtx.UpdateRecordTxInput{Revision: item.Revision, BusinessLineID: &same}); err != nil || untouched.Revision != item.Revision {
		t.Fatalf("resubmitting the same historical value changed the record: %+v / %v", untouched, err)
	}
	newGroup := "studio"
	updated, err := repo.WorkItems.UpdateRecord(ctx, workItemActor(editor), project.ID, item.ID, workitemtx.UpdateRecordTxInput{Revision: item.Revision, BusinessLineID: &newGroup})
	must(t, err)
	if updated.BusinessLineID != newGroup || updated.Revision != item.Revision+1 {
		t.Fatalf("reassignment did not advance the work item: %+v", updated)
	}
	clear := ""
	cleared, err := repo.WorkItems.UpdateRecord(ctx, workItemActor(editor), project.ID, item.ID, workitemtx.UpdateRecordTxInput{Revision: updated.Revision, BusinessLineID: &clear})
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
	eventPage, err := repo.OpenPlatform.EventSubscriptionEvents(ctx, openPlatformEventActor(app), subscription.ID, openplatformfixture.EventFeedQuery{})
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
