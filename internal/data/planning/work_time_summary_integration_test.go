package planning_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/definitionfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/identityfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/planningfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestTeamWorkTimeSummaryOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	member := func(id string) testworld.Actor { return testworld.Actor{TenantID: admin.TenantID, MemberID: id} }
	author, peer, analyst, outsider := member("zhou"), member("chen"), member("lin"), member("fang")
	group, err := repo.Identity.CreateTenantPermissionGroup(ctx, testSubject(admin), admin.RequestID, identityfixture.CreateTenantPermissionGroupInput{
		Name: "工时分析", MemberIDs: []string{analyst.MemberID, author.MemberID},
	})
	must(t, err)
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "团队工时统计")
	must(t, err)
	config := projectfixture.NodeFlowDefinition()
	config.Roles[0].Multiple = true
	config.Workflows[0].NodeFlow.Nodes[0].Restricted = true
	otherFlow := config.Workflows[0]
	otherFlow.ID, otherFlow.Key, otherFlow.Name = "alternate-hours-flow", "alternate-hours-flow", "另一条工时流程"
	config.Workflows = append(config.Workflows, otherFlow)
	config.Types[0].WorkflowIDs = append(config.Types[0].WorkflowIDs, otherFlow.ID)
	config.Types[0].ActionPolicy = &configmodel.WorkItemActionPolicy{TeamWorkTime: &configmodel.WorkItemActionRule{Applications: true}}
	_, err = projectfixture.PublishTemplate(ctx, repo.Definition, definitionActorForTest(admin), space.ID, config)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_work_item_action_policy")
	teamRule := &configmodel.WorkItemActionRule{GroupIDs: []string{group.ID}}
	config.Types[0].ActionPolicy.TeamWorkTime = teamRule
	config.Types = append(config.Types,
		configmodel.ProjectWorkItemType{ID: "summary-task", Key: "summary-task", Name: "工时子任务", IsTask: true,
			ActionPolicy: &configmodel.WorkItemActionPolicy{TeamWorkTime: teamRule}},
		configmodel.ProjectWorkItemType{ID: "hidden", Key: "hidden", Name: "参与人可见", Visibility: "participants",
			ActionPolicy: &configmodel.WorkItemActionPolicy{TeamWorkTime: teamRule}},
		configmodel.ProjectWorkItemType{ID: "off", Key: "off", Name: "未开启汇总"},
		configmodel.ProjectWorkItemType{ID: "admin-only", Key: "admin-only", Name: "仅管理员",
			ActionPolicy: &configmodel.WorkItemActionPolicy{TeamWorkTime: &configmodel.WorkItemActionRule{}}})
	release := publishPlanTemplate(t, repo, admin, space.ID, config)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{Name: "工时权限项目", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
	must(t, err)
	for _, who := range []testworld.Actor{author, peer} {
		_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, who.MemberID, "editor")
		must(t, err)
	}
	for _, who := range []testworld.Actor{analyst, outsider} {
		_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, who.MemberID, "viewer")
		must(t, err)
	}
	item, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "实现阶段",
		RoleAssignments: map[string][]string{"lead": {author.MemberID, peer.MemberID}, "developer": {author.MemberID}, "qa": {peer.MemberID}},
	}, "")
	must(t, err)
	makeRecord := func(kind, parent string) workitemmodel.Record {
		t.Helper()
		record, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: kind, Title: kind, OwnerID: parent}, "")
		must(t, err)
		return record
	}
	task := makeRecord("summary-task", item.ID)
	hidden := makeRecord("hidden", "")
	off := makeRecord("off", "")
	adminOnly := makeRecord("admin-only", "")
	const privateNote = "personal-entry-detail-not-for-statistics"
	register := func(who testworld.Actor, target workitemmodel.Record, nodeID, date string, minutes int, key string) planningfixture.WorkTimeEntry {
		t.Helper()
		entry, err := repo.Planning.CreateWorkTimeEntry(ctx, testSubject(who), who.RequestID, project.ID, target.ID, planningfixture.CreateWorkTimeEntryInput{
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
	_, err = repo.Planning.VoidWorkTimeEntry(ctx, testSubject(peer), peer.RequestID, project.ID, item.ID, void.ID, void.Revision)
	must(t, err)
	restricted := register(author, item, "intake", firstDate, 99, "restricted-first")
	register(peer, item, "intake", lastDate, 60, "restricted-second")
	openNode := register(author, item, "build", lastDate, 11, "open-node")
	register(peer, task, "", firstDate, 50, "child-own-body")
	register(admin, hidden, "", firstDate, 1000, "restricted-record")
	register(admin, off, "", firstDate, 34, "team-disabled")
	register(admin, adminOnly, "", firstDate, 22, "team-admin-only")

	summary := func(who testworld.Actor, target workitemmodel.Record, input planningfixture.WorkTimeSummaryInput) planningfixture.WorkTimeSummary {
		t.Helper()
		value, err := repo.Planning.WorkTimeSummary(ctx, testSubject(who), project.ID, target.ID, input)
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
	nodeTotals := func(who testworld.Actor, minutes, entries int64) {
		t.Helper()
		if value := summary(who, item, window); value.NodeMinutes == nil || *value.NodeMinutes != minutes || *value.NodeEntryCount != entries {
			t.Fatalf("node totals for %s: %+v, want %d minutes in %d entries", who.MemberID, value, minutes, entries)
		}
	}
	nodeTotals(analyst, 11, 1)
	nodeTotals(admin, 170, 3)
	if value := summary(analyst, item, planningfixture.WorkTimeSummaryInput{NodeID: "build"}); value.NodeMinutes != nil {
		t.Fatalf("a node summary repeated node totals: %+v", value)
	}
	if value := summary(analyst, task, planningfixture.WorkTimeSummaryInput{}); value.TotalMinutes != 50 || value.EntryCount != 1 || len(value.Groups) != 0 {
		t.Fatalf("unexpected direct child total: %+v", value)
	}
	if value := summary(analyst, item, planningfixture.WorkTimeSummaryInput{NodeID: "build"}); value.TotalMinutes != 11 ||
		value.WorkflowID != openNode.WorkflowID || value.WorkflowConfigRevision != openNode.WorkflowConfigRevision {
		t.Fatalf("open node summary lost its workflow pin: %+v", value)
	}
	_, err = repo.Planning.WorkTimeSummary(ctx, testSubject(analyst), project.ID, item.ID, planningfixture.WorkTimeSummaryInput{NodeID: "intake"})
	requireDomainError(t, err, http.StatusNotFound, "work_time_entry_node_not_found")
	_, err = repo.Planning.WorkTimeSummary(ctx, testSubject(outsider), project.ID, item.ID, window)
	requireDomainError(t, err, http.StatusForbidden, "work_time_summary_forbidden")
	_, err = repo.Planning.WorkTimeSummary(ctx, testSubject(analyst), project.ID, hidden.ID, window)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	_, err = repo.Planning.WorkTimeSummary(ctx, testSubject(admin), project.ID, off.ID, window)
	requireDomainError(t, err, http.StatusForbidden, "work_time_summary_forbidden")
	_, err = repo.Planning.WorkTimeSummary(ctx, testSubject(analyst), project.ID, adminOnly.ID, window)
	requireDomainError(t, err, http.StatusForbidden, "work_time_summary_forbidden")
	if value := summary(admin, adminOnly, window); value.TotalMinutes != 22 {
		t.Fatalf("explicit empty rule did not opt in administrator reporting: %+v", value)
	}
	previewAccess := func(who testworld.Actor) definitionfixture.ProjectPermissionDecision {
		t.Helper()
		preview, err := repo.Definition.PreviewProjectPermissions(ctx, definitionActorForTest(admin), project.ID, definitionfixture.ProjectPermissionPreviewInput{
			MemberID: who.MemberID, TypeID: item.TypeID, RecordID: item.ID,
		})
		must(t, err)
		return preview.Record.TeamWorkTime
	}
	if allowed, denied := previewAccess(analyst), previewAccess(outsider); !allowed.Allowed || denied.Allowed || denied.Reason != "work_time_summary_forbidden" {
		t.Fatalf("permission preview disagrees with team summary: %+v / %+v", allowed, denied)
	}
	usage, err := repo.Definition.SpacePermissionGroupUsage(ctx, definitionActorForTest(admin), space.ID, group.ID, definitionfixture.PermissionGroupUsageQuery{SourceKind: "project"})
	must(t, err)
	if !slices.ContainsFunc(usage.Items, func(source definitionfixture.PermissionGroupUsageSource) bool {
		return source.ID == project.ID && slices.ContainsFunc(source.References, func(reference definitionfixture.PermissionGroupUsageReference) bool {
			return reference.TypeID == item.TypeID && reference.Permission == "team_work_time"
		})
	}) {
		t.Fatalf("permission group usage omitted the published team summary grant: %+v", usage)
	}
	personal, err := repo.Planning.ListWorkTimeEntries(ctx, testSubject(analyst), project.ID, item.ID, planningfixture.WorkTimeEntryListInput{})
	must(t, err)
	if len(personal.Items) != 0 {
		t.Fatalf("aggregate access granted private entry access: %+v", personal)
	}
	_, err = repo.Identity.UpdateTenantPermissionGroup(ctx, testSubject(admin), admin.RequestID, group.ID, identityfixture.UpdateTenantPermissionGroupInput{
		Name: group.Name, Revision: group.Revision, Active: true, MemberIDs: []string{author.MemberID},
	})
	must(t, err)
	_, err = repo.Planning.WorkTimeSummary(ctx, testSubject(analyst), project.ID, item.ID, window)
	requireDomainError(t, err, http.StatusForbidden, "work_time_summary_forbidden")
	if decision := previewAccess(analyst); decision.Allowed || decision.Reason != "work_time_summary_forbidden" {
		t.Fatalf("preview has not applied group revocation: %+v", decision)
	}

	restrictedWindow := window
	restrictedWindow.NodeID = "intake"
	_, err = repo.WorkItems.UpdateRecord(ctx, workItemActor(admin), project.ID, item.ID, workitemtx.UpdateRecordTxInput{Revision: item.Revision,
		RoleAssignments: map[string][]string{"lead": {peer.MemberID}, "developer": {author.MemberID}, "qa": {peer.MemberID}},
	})
	must(t, err)
	if value := summary(admin, item, restrictedWindow); value.TotalMinutes != 159 || value.EntryCount != 2 {
		t.Fatalf("reassignment discarded historical contributor minutes: %+v", value)
	}
	_, err = repo.Planning.WorkTimeSummary(ctx, testSubject(author), project.ID, item.ID, restrictedWindow)
	requireDomainError(t, err, http.StatusNotFound, "work_time_entry_node_not_found")
	current, err := repo.Definition.Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	migration := workitemmodel.RecordWorkflowMigrationInput{ExpectedConfigRevision: current.Revision,
		Records: []workitemmodel.RecordWorkflowMigrationRecordInput{{RecordID: item.ID, ExpectedRevision: currentWorkItemRevision(t, repo, admin, project.ID, item.ID), TargetWorkflowID: otherFlow.ID}}}
	migrationPreview, err := repo.WorkItems.PreviewRecordWorkflowMigration(ctx, workItemActor(admin), project.ID, migration)
	must(t, err)
	_, err = repo.WorkItems.ApplyRecordWorkflowMigration(ctx, workItemActor(admin), project.ID, migration, migrationPreview.PreviewHash)
	must(t, err)
	if value := summary(admin, item, restrictedWindow); value.TotalMinutes != 0 || value.EntryCount != 0 || len(value.Groups) != 0 ||
		value.WorkflowID != otherFlow.ID || value.WorkflowEpoch <= restricted.WorkflowEpoch {
		t.Fatalf("old workflow epoch entered the current node statistic: %+v", value)
	}
	register(peer, item, "intake", firstDate, 18, "migrated-node")
	for _, target := range []workitemmodel.Record{task, item} {
		_, err = repo.WorkItems.Record(ctx, workItemActor(admin), project.ID, target.ID)
		must(t, err)
		_, err = repo.WorkItems.SetRecordArchived(ctx, workItemActor(admin), project.ID, target.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, target.ID), true)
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
	_, err = repo.Planning.WorkTimeSummary(ctx, testSubject(admin), project.ID, overflow.ID, planningfixture.WorkTimeSummaryInput{GroupBy: "work_date"})
	requireDomainError(t, err, http.StatusBadRequest, "work_time_summary_group_limit")
}
