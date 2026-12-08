package store_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/definitionfixture"
	"ones.local/backend/internal/testworld/planningfixture"
)

func TestTeamWorkTimeSummaryOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	member := func(id string) store.Principal { return store.Principal{TenantID: admin.TenantID, MemberID: id} }
	author, peer, analyst, outsider := member("zhou"), member("chen"), member("lin"), member("fang")
	group, err := identityServiceForTest(repo).CreateTenantPermissionGroup(ctx, identitySubjectForTest(admin), admin.RequestID, store.CreateTenantPermissionGroupInput{
		Name: "工时分析", MemberIDs: []string{analyst.MemberID, author.MemberID},
	})
	must(t, err)
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "团队工时统计")
	must(t, err)
	config := nodeFlowConfiguration()
	config.Roles[0].Multiple = true
	config.Workflows[0].NodeFlow.Nodes[0].Restricted = true
	otherFlow := config.Workflows[0]
	otherFlow.ID, otherFlow.Key, otherFlow.Name = "alternate-hours-flow", "alternate-hours-flow", "另一条工时流程"
	config.Workflows = append(config.Workflows, otherFlow)
	config.Types[0].WorkflowIDs = append(config.Types[0].WorkflowIDs, otherFlow.ID)
	config.Types[0].ActionPolicy = &store.WorkItemActionPolicy{TeamWorkTime: &store.WorkItemActionRule{Applications: true}}
	_, err = saveDefinitionFixtureDraft(ctx, repo, admin, space.ID, config)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_work_item_action_policy")
	teamRule := &store.WorkItemActionRule{GroupIDs: []string{group.ID}}
	config.Types[0].ActionPolicy.TeamWorkTime = teamRule
	config.Types = append(config.Types,
		store.ProjectWorkItemType{ID: "summary-task", Key: "summary-task", Name: "工时子任务", IsTask: true,
			ActionPolicy: &store.WorkItemActionPolicy{TeamWorkTime: teamRule}},
		store.ProjectWorkItemType{ID: "hidden", Key: "hidden", Name: "参与人可见", Visibility: "participants",
			ActionPolicy: &store.WorkItemActionPolicy{TeamWorkTime: teamRule}},
		store.ProjectWorkItemType{ID: "off", Key: "off", Name: "未开启汇总"},
		store.ProjectWorkItemType{ID: "admin-only", Key: "admin-only", Name: "仅管理员",
			ActionPolicy: &store.WorkItemActionPolicy{TeamWorkTime: &store.WorkItemActionRule{}}})
	release := publishDefinitionFixture(t, repo, admin, space.ID, config)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "工时权限项目", SpaceID: space.ID}, release.Revision)
	must(t, err)
	for _, who := range []store.Principal{author, peer} {
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, who.MemberID, "editor")
		must(t, err)
	}
	for _, who := range []store.Principal{analyst, outsider} {
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, who.MemberID, "viewer")
		must(t, err)
	}
	item, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "delivery", Title: "实现阶段",
		RoleAssignments: map[string][]string{"lead": {author.MemberID, peer.MemberID}, "developer": {author.MemberID}, "qa": {peer.MemberID}},
	}, "")
	must(t, err)
	makeRecord := func(kind, parent string) store.Record {
		t.Helper()
		record, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: kind, Title: kind, OwnerID: parent}, "")
		must(t, err)
		return record
	}
	task := makeRecord("summary-task", item.ID)
	hidden := makeRecord("hidden", "")
	off := makeRecord("off", "")
	adminOnly := makeRecord("admin-only", "")
	const privateNote = "personal-entry-detail-not-for-statistics"
	register := func(who store.Principal, target store.Record, nodeID, date string, minutes int, key string) planningfixture.WorkTimeEntry {
		t.Helper()
		entry, err := store.PlanningForTest(repo).CreateWorkTimeEntry(ctx, who, project.ID, target.ID, planningfixture.CreateWorkTimeEntryInput{
			NodeID: nodeID, WorkDate: date, Minutes: minutes, Description: privateNote,
		}, key)
		must(t, err)
		return entry
	}
	const firstDate, lastDate = "2026-12-01", "2026-12-02"
	first := register(author, item, "", firstDate, 40, "first-direct")
	register(author, item, "", lastDate, 20, "second-direct")
	register(peer, item, "", lastDate, 15, "third-direct")
	register(peer, item, "", "2026-12-05", 200, "outside-range")
	void := register(peer, item, "", lastDate, 75, "void-entry")
	_, err = store.PlanningForTest(repo).VoidWorkTimeEntry(ctx, peer, project.ID, item.ID, void.ID, void.Revision)
	must(t, err)
	restricted := register(author, item, "intake", firstDate, 99, "restricted-first")
	register(peer, item, "intake", lastDate, 60, "restricted-second")
	openNode := register(author, item, "build", lastDate, 11, "open-node")
	register(peer, task, "", firstDate, 50, "child-own-body")
	register(admin, hidden, "", firstDate, 1000, "restricted-record")
	register(admin, off, "", firstDate, 34, "team-disabled")
	register(admin, adminOnly, "", firstDate, 22, "team-admin-only")

	summary := func(who store.Principal, target store.Record, input planningfixture.WorkTimeSummaryInput) planningfixture.WorkTimeSummary {
		t.Helper()
		value, err := store.PlanningForTest(repo).WorkTimeSummary(ctx, who, project.ID, target.ID, input)
		must(t, err)
		if value.ProjectID != project.ID || value.RecordID != target.ID || value.Groups == nil || value.NodeID != input.NodeID {
			t.Fatalf("invalid statistic identity: %+v", value)
		}
		return value
	}
	window := planningfixture.WorkTimeSummaryInput{StartDate: firstDate, EndDate: lastDate, GroupBy: "member_date"}
	grouped := summary(analyst, item, window)
	expected := []planningfixture.WorkTimeSummaryGroup{
		{MemberID: author.MemberID, WorkDate: firstDate, TotalMinutes: 40, EntryCount: 1},
		{MemberID: peer.MemberID, WorkDate: lastDate, TotalMinutes: 15, EntryCount: 1},
		{MemberID: author.MemberID, WorkDate: lastDate, TotalMinutes: 20, EntryCount: 1},
	}
	if grouped.TotalMinutes != 75 || grouped.EntryCount != 3 || !slices.Equal(grouped.Groups, expected) {
		t.Fatalf("work-item aggregates mixed voided, nested, node or out-of-range rows: %+v", grouped)
	}
	raw, err := json.Marshal(grouped)
	must(t, err)
	if strings.Contains(string(raw), privateNote) || strings.Contains(string(raw), first.ID) {
		t.Fatalf("team statistics exposed private entry details: %s", raw)
	}
	byMember := window
	byMember.GroupBy = "member"
	if value := summary(analyst, item, byMember); !slices.Equal(value.Groups, []planningfixture.WorkTimeSummaryGroup{
		{MemberID: peer.MemberID, TotalMinutes: 15, EntryCount: 1}, {MemberID: author.MemberID, TotalMinutes: 60, EntryCount: 2},
	}) {
		t.Fatalf("incorrect member aggregates: %+v", value)
	}
	byDate := window
	byDate.GroupBy = "work_date"
	if value := summary(analyst, item, byDate); !slices.Equal(value.Groups, []planningfixture.WorkTimeSummaryGroup{
		{WorkDate: firstDate, TotalMinutes: 40, EntryCount: 1}, {WorkDate: lastDate, TotalMinutes: 35, EntryCount: 2},
	}) {
		t.Fatalf("incorrect date aggregates: %+v", value)
	}
	if value := summary(analyst, task, planningfixture.WorkTimeSummaryInput{}); value.TotalMinutes != 50 || value.EntryCount != 1 || len(value.Groups) != 0 {
		t.Fatalf("unexpected direct child total: %+v", value)
	}
	if value := summary(analyst, item, planningfixture.WorkTimeSummaryInput{NodeID: "build"}); value.TotalMinutes != 11 ||
		value.WorkflowID != openNode.WorkflowID || value.WorkflowConfigRevision != openNode.WorkflowConfigRevision {
		t.Fatalf("open node summary lost its workflow pin: %+v", value)
	}
	_, err = store.PlanningForTest(repo).WorkTimeSummary(ctx, analyst, project.ID, item.ID, planningfixture.WorkTimeSummaryInput{NodeID: "intake"})
	requireDomainError(t, err, http.StatusNotFound, "work_time_entry_node_not_found")
	_, err = store.PlanningForTest(repo).WorkTimeSummary(ctx, outsider, project.ID, item.ID, window)
	requireDomainError(t, err, http.StatusForbidden, "work_time_summary_forbidden")
	_, err = store.PlanningForTest(repo).WorkTimeSummary(ctx, analyst, project.ID, hidden.ID, window)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	_, err = store.PlanningForTest(repo).WorkTimeSummary(ctx, admin, project.ID, off.ID, window)
	requireDomainError(t, err, http.StatusForbidden, "work_time_summary_forbidden")
	_, err = store.PlanningForTest(repo).WorkTimeSummary(ctx, analyst, project.ID, adminOnly.ID, window)
	requireDomainError(t, err, http.StatusForbidden, "work_time_summary_forbidden")
	if value := summary(admin, adminOnly, window); value.TotalMinutes != 22 {
		t.Fatalf("explicit empty rule did not opt in administrator reporting: %+v", value)
	}
	previewAccess := func(who store.Principal) definitionfixture.ProjectPermissionDecision {
		t.Helper()
		preview, err := definitionServiceForTest(repo).PreviewProjectPermissions(ctx, definitionActorForTest(admin), project.ID, definitionfixture.ProjectPermissionPreviewInput{
			MemberID: who.MemberID, TypeID: item.TypeID, RecordID: item.ID,
		})
		must(t, err)
		return preview.Record.TeamWorkTime
	}
	if allowed, denied := previewAccess(analyst), previewAccess(outsider); !allowed.Allowed || denied.Allowed || denied.Reason != "work_time_summary_forbidden" {
		t.Fatalf("permission preview disagrees with team summary: %+v / %+v", allowed, denied)
	}
	usage, err := definitionServiceForTest(repo).SpacePermissionGroupUsage(ctx, definitionActorForTest(admin), space.ID, group.ID, definitionfixture.PermissionGroupUsageQuery{SourceKind: "project"})
	must(t, err)
	if !slices.ContainsFunc(usage.Items, func(source definitionfixture.PermissionGroupUsageSource) bool {
		return source.ID == project.ID && slices.ContainsFunc(source.References, func(reference definitionfixture.PermissionGroupUsageReference) bool {
			return reference.TypeID == item.TypeID && reference.Permission == "team_work_time"
		})
	}) {
		t.Fatalf("permission group usage omitted the published team summary grant: %+v", usage)
	}
	personal, err := store.PlanningForTest(repo).ListWorkTimeEntries(ctx, analyst, project.ID, item.ID, planningfixture.WorkTimeEntryListInput{})
	must(t, err)
	if len(personal.Items) != 0 {
		t.Fatalf("aggregate access granted private entry access: %+v", personal)
	}
	_, err = identityServiceForTest(repo).UpdateTenantPermissionGroup(ctx, identitySubjectForTest(admin), admin.RequestID, group.ID, store.UpdateTenantPermissionGroupInput{
		Name: group.Name, Revision: group.Revision, Active: true, MemberIDs: []string{author.MemberID},
	})
	must(t, err)
	_, err = store.PlanningForTest(repo).WorkTimeSummary(ctx, analyst, project.ID, item.ID, window)
	requireDomainError(t, err, http.StatusForbidden, "work_time_summary_forbidden")
	if decision := previewAccess(analyst); decision.Allowed || decision.Reason != "work_time_summary_forbidden" {
		t.Fatalf("preview has not applied group revocation: %+v", decision)
	}

	restrictedWindow := window
	restrictedWindow.NodeID = "intake"
	_, err = updateRecordForTest(repo, ctx, admin, project.ID, item.ID, store.UpdateRecordInput{Revision: item.Revision,
		RoleAssignments: map[string][]string{"lead": {peer.MemberID}, "developer": {author.MemberID}, "qa": {peer.MemberID}},
	})
	must(t, err)
	if value := summary(admin, item, restrictedWindow); value.TotalMinutes != 159 || value.EntryCount != 2 {
		t.Fatalf("reassignment discarded historical contributor minutes: %+v", value)
	}
	_, err = store.PlanningForTest(repo).WorkTimeSummary(ctx, author, project.ID, item.ID, restrictedWindow)
	requireDomainError(t, err, http.StatusNotFound, "work_time_entry_node_not_found")
	current, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	migration := store.RecordWorkflowMigrationInput{ExpectedConfigRevision: current.Revision,
		Records: []store.RecordWorkflowMigrationRecordInput{{RecordID: item.ID, ExpectedRevision: currentWorkItemRevision(t, repo, admin, project.ID, item.ID), TargetWorkflowID: otherFlow.ID}}}
	migrationPreview, err := previewWorkItemWorkflowMigration(repo, ctx, admin, project.ID, migration)
	must(t, err)
	_, err = applyWorkItemWorkflowMigration(repo, ctx, admin, project.ID, migration, migrationPreview.PreviewHash)
	must(t, err)
	if value := summary(admin, item, restrictedWindow); value.TotalMinutes != 0 || value.EntryCount != 0 || len(value.Groups) != 0 ||
		value.WorkflowID != otherFlow.ID || value.WorkflowEpoch <= restricted.WorkflowEpoch {
		t.Fatalf("old workflow epoch entered the current node statistic: %+v", value)
	}
	register(peer, item, "intake", firstDate, 18, "migrated-node")
	for _, target := range []store.Record{task, item} {
		_, err = readWorkItemRecord(repo, ctx, admin, project.ID, target.ID)
		must(t, err)
		_, err = setWorkItemArchived(repo, ctx, admin, project.ID, target.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, target.ID), true)
		must(t, err)
	}
	if value := summary(admin, item, restrictedWindow); value.TotalMinutes != 18 || value.EntryCount != 1 {
		t.Fatalf("archived work item lost its current pinned node statistics: %+v", value)
	}
	if value := summary(admin, item, window); value.TotalMinutes != grouped.TotalMinutes || value.EntryCount != grouped.EntryCount {
		t.Fatalf("archive changed visible direct entry totals: %+v", value)
	}

	overflow := makeRecord("admin-only", "")
	_, err = db.ExecContext(ctx, `INSERT INTO work_time_entries (tenant_id,project_id,record_id,id,member_id,work_date,minutes)
		SELECT tenant_id,project_id,records.id,gen_random_uuid(),$4,DATE '2025-01-01' + days.day,1
		FROM records CROSS JOIN generate_series(0,500) days(day) WHERE (tenant_id,project_id,id)=($1,$2,$3)`,
		admin.TenantID, project.ID, overflow.ID, admin.MemberID)
	must(t, err)
	if value := summary(admin, overflow, planningfixture.WorkTimeSummaryInput{}); value.TotalMinutes != 501 || value.EntryCount != 501 {
		t.Fatalf("ungrouped summary was truncated by the group guard: %+v", value)
	}
	_, err = store.PlanningForTest(repo).WorkTimeSummary(ctx, admin, project.ID, overflow.ID, planningfixture.WorkTimeSummaryInput{GroupBy: "work_date"})
	requireDomainError(t, err, http.StatusBadRequest, "work_time_summary_group_limit")
}
