package store_test

import (
	"database/sql"
	"encoding/json"
	"math/big"
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/openplatformfixture"
)

func rollupFixture() store.ProjectDefinition {
	viaGate := []store.ProjectRollupHop{{RelationID: "portfolio-gates", Direction: "forward"}, {RelationID: "work-gates", Direction: "reverse"}}
	direct := []store.ProjectRollupHop{{RelationID: "portfolio-work", Direction: "forward"}}
	return store.ProjectDefinition{
		Revision: 1,
		Types: []store.ProjectWorkItemType{
			{ID: "portfolio", Key: "portfolio", Name: "组合"},
			{ID: "gate", Key: "gate", Name: "审批入口", Visibility: "participants"},
			{ID: "work", Key: "work", Name: "工作项", RoleIDs: []string{"finance"}, WorkflowIDs: []string{"delivery"}, DefaultWorkflowID: "delivery",
				FieldBindings: []store.ProjectFieldBinding{{FieldID: "amount", ReadRoleIDs: []string{"finance"}}}},
			{ID: "task", Key: "task", Name: "子任务", IsTask: true},
			{ID: "other-task", Key: "other-task", Name: "其他子任务", IsTask: true},
		},
		Fields: []store.ProjectField{{ID: "amount", Key: "amount", Name: "金额", Kind: "number"}},
		Roles:  []store.ProjectRoleDefinition{{ID: "finance", Key: "finance", Name: "财务"}},
		Workflows: []store.ProjectWorkflow{{ID: "delivery", Key: "delivery", Name: "交付", InitialStatusID: "waiting",
			Statuses: []store.WorkflowStatus{{ID: "waiting", Name: "未开始", Category: "todo"}, {ID: "doing", Name: "进行中", Category: "in_progress"},
				{ID: "finished", Name: "已完成", Category: "done"}},
			Transitions: []store.ProjectWorkflowTransition{{From: "waiting", To: "doing"}, {From: "waiting", To: "finished"}},
		}},
		Relations: []store.Relation{
			{ID: "portfolio-gates", Name: "组合的入口", ReverseName: "入口的组合", SourceTypeID: "portfolio", TargetTypeID: "gate"},
			{ID: "work-gates", Name: "工作的入口", ReverseName: "入口的工作", SourceTypeID: "work", TargetTypeID: "gate"},
			{ID: "portfolio-work", Name: "组合的工作", ReverseName: "工作的组合", SourceTypeID: "portfolio", TargetTypeID: "work"},
		},
		Rollups: []store.ProjectRollup{
			{ID: "visible-count", Name: "关联工作数", SourceTypeID: "portfolio", Path: viaGate, Operation: "count"},
			{ID: "visible-amount", Name: "关联金额", SourceTypeID: "portfolio", Path: viaGate, Operation: "sum", FieldID: "amount"},
			{ID: "visible-status", Name: "关联状态分类", SourceTypeID: "portfolio", Path: viaGate, Operation: "status_counts"},
			{ID: "direct-count", Name: "直接工作数", SourceTypeID: "portfolio", Path: direct, Operation: "count"},
			{ID: "direct-amount", Name: "直接金额", SourceTypeID: "portfolio", Path: direct, Operation: "sum", FieldID: "amount"},
			{ID: "children-count", Name: "子任务数量", SourceTypeID: "portfolio", Path: []store.ProjectRollupHop{{Kind: "children", TypeID: "task"}}, Operation: "count"},
		},
	}
}

func exerciseRecordRollups(t *testing.T, db *sql.DB, repo *store.Store, admin store.Principal) {
	t.Helper()
	ctx := t.Context()
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "工作汇总")
	must(t, err)
	var draft store.ProjectDefinition
	for _, invalid := range []struct {
		code   string
		change func(*store.ProjectDefinition)
	}{
		{"invalid_project_rollup_path", func(input *store.ProjectDefinition) {
			input.Rollups[0].Path = []store.ProjectRollupHop{{RelationID: "work-gates", Direction: "reverse"}}
		}},
		{"invalid_project_rollup_path", func(input *store.ProjectDefinition) {
			input.Rollups[0].Path = []store.ProjectRollupHop{{Kind: "children", TypeID: "work"}}
		}},
		{"invalid_project_rollup_field", func(input *store.ProjectDefinition) {
			input.Rollups[1].Path = []store.ProjectRollupHop{{RelationID: "portfolio-gates", Direction: "forward"}}
		}},
	} {
		input := rollupFixture()
		input.Revision = max(1, draft.Revision)
		invalid.change(&input)
		draft, err = saveDefinitionFixtureDraft(ctx, repo, admin, space.ID, input)
		must(t, err)
		_, err = publishDefinitionFixtureDraft(ctx, repo, admin, space.ID, draft.Revision)
		requireDomainError(t, err, http.StatusBadRequest, invalid.code)
	}
	config := rollupFixture()
	config.Revision = draft.Revision
	draft, err = saveDefinitionFixtureDraft(ctx, repo, admin, space.ID, config)
	must(t, err)
	first, err := publishDefinitionFixtureDraft(ctx, repo, admin, space.ID, draft.Revision)
	must(t, err)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{
		Name: "权限汇总工作台", SpaceID: space.ID}, first.Revision)
	must(t, err)
	member := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, member.MemberID, "editor")
	must(t, err)
	create := func(input store.CreateRecordInput) store.Record {
		t.Helper()
		record, err := createRecordForTest(repo, ctx, admin, project.ID, input, "")
		must(t, err)
		return record
	}
	link := func(relation string, from, to store.Record) {
		t.Helper()
		_, err := workItemServiceForTest(repo).CreateLink(ctx, workItemActorForTest(admin), project.ID, store.CreateLinkInput{RelationID: relation, SourceID: from.ID, TargetID: to.ID})
		must(t, err)
	}
	work := func(title, amount string, finance bool) store.Record {
		input := store.CreateRecordInput{TypeID: "work", Title: title}
		if amount != "" {
			input.Values = map[string]json.RawMessage{"amount": json.RawMessage(amount)}
		}
		if finance {
			input.RoleAssignments = map[string][]string{"finance": {member.MemberID}}
		}
		return create(input)
	}
	changeStatus := func(record store.Record, status string) {
		t.Helper()
		_, err := updateRecordForTest(repo, ctx, admin, project.ID, record.ID, store.UpdateRecordInput{Revision: record.Revision, Status: &status})
		must(t, err)
	}
	root := create(store.CreateRecordInput{TypeID: "portfolio", Title: "汇总起点"})
	one := create(store.CreateRecordInput{TypeID: "gate", Title: "可见入口一", AssigneeIDs: []string{member.MemberID}})
	two := create(store.CreateRecordInput{TypeID: "gate", Title: "可见入口二", AssigneeIDs: []string{member.MemberID}})
	hidden := create(store.CreateRecordInput{TypeID: "gate", Title: "隐藏入口"})
	for _, gate := range []store.Record{one, two, hidden} {
		link("portfolio-gates", root, gate)
	}
	shared := work("从两个入口到达", "9007199254740993.1", true)
	small := work("小数金额", "0.2", true)
	restricted := work("可见但金额受限", "7", false)
	behindHidden := work("只通过隐藏入口到达", "100", true)
	archived := work("查询排除归档", "500", true)
	link("work-gates", shared, one)
	link("work-gates", shared, two)
	link("work-gates", small, one)
	link("work-gates", restricted, two)
	link("work-gates", behindHidden, hidden)
	link("work-gates", archived, two)
	link("portfolio-work", root, shared)
	link("portfolio-work", root, restricted)
	changeStatus(shared, "doing")
	changeStatus(restricted, "finished")
	_, err = setWorkItemArchived(repo, ctx, admin, project.ID, archived.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, archived.ID), true)
	must(t, err)
	task := create(store.CreateRecordInput{TypeID: "task", Title: "选定子任务", OwnerID: root.ID})
	create(store.CreateRecordInput{TypeID: "other-task", Title: "其他子任务", OwnerID: root.ID})

	get := func(actor store.Principal, recordID string) store.RecordRollups {
		t.Helper()
		result, err := readWorkItemRecordRollups(repo, ctx, actor, project.ID, recordID)
		must(t, err)
		if result.RecordID != recordID {
			t.Fatalf("rollup response lost source: %+v", result)
		}
		return result
	}
	result := get(member, root.ID)
	if result.ConfigRevision != 1 || len(result.Items) != 6 {
		t.Fatalf("wrong adopted revision or formulas: %+v", result)
	}
	assertRollupNumber(t, result, "visible-count", "3")
	assertRollupNumber(t, result, "visible-amount", "9007199254740993.3")
	assertRollupNumber(t, result, "children-count", "1")
	assertRollupStatus(t, result, 1, 1, 1)
	adminResult := get(admin, root.ID)
	assertRollupNumber(t, adminResult, "visible-count", "4")
	assertRollupNumber(t, adminResult, "visible-amount", "9007199254741100.3")
	_, err = readWorkItemRecordRollups(repo, ctx, member, project.ID, hidden.ID)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	_, err = readWorkItemRecordRollups(repo, ctx, admin, project.ID, archived.ID)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	_, err = readWorkItemWorkspace(repo, ctx, member, project.ID)
	must(t, err)

	scopes := []string{store.ApplicationScopeWorkItemsRead, store.ApplicationScopeWorkItemsWrite}
	application, err := openPlatformTestService(repo).CreateApplication(ctx, openPlatformSubject(admin), admin.RequestID, openplatformfixture.CreateApplicationInput{Name: "汇总读取", Visibility: "private", Scopes: scopes})
	must(t, err)
	credential, err := openPlatformTestService(repo).InstallApplication(ctx, openPlatformSubject(admin), admin.RequestID, openplatformfixture.InstallApplicationInput{ApplicationID: application.ID, Scopes: scopes})
	must(t, err)
	_, err = openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, credential.Installation.ID, project.ID, "viewer")
	must(t, err)
	readOnlyApp := issueEventTestPrincipal(t, repo, credential, []string{store.ApplicationScopeWorkItemsRead})
	appResult := get(readOnlyApp, root.ID)
	assertRollupNumber(t, appResult, "visible-count", "0")
	assertRollupNumber(t, appResult, "direct-count", "2")
	assertRollupStatus(t, appResult, 0, 0, 0)
	for _, id := range []string{"visible-amount", "direct-amount"} {
		item := rollupItem(t, appResult, id)
		if string(item.Value) != "null" || item.ExactValue != "" {
			t.Fatalf("application learned an unreadable numeric value from %s: %s (%q)", id, item.Value, item.ExactValue)
		}
	}
	_, err = readWorkItemRecordRollups(repo, ctx, readOnlyApp, project.ID, hidden.ID)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	writeOnlyApp := issueEventTestPrincipal(t, repo, credential, []string{store.ApplicationScopeWorkItemsWrite})
	_, err = readWorkItemRecordRollups(repo, ctx, writeOnlyApp, project.ID, root.ID)
	requireDomainError(t, err, http.StatusForbidden, "insufficient_scope")

	draft, err = definitionFixtureDraft(ctx, repo, admin, space.ID)
	must(t, err)
	draft.Rollups[0].Name = "按当前关联汇总"
	draft.Workflows[0].Statuses[1].Category = "done"
	draft, err = saveDefinitionFixtureDraft(ctx, repo, admin, space.ID, draft)
	must(t, err)
	second, err := publishDefinitionFixtureDraft(ctx, repo, admin, space.ID, draft.Revision)
	must(t, err)
	if get(member, root.ID).ConfigRevision != 1 {
		t.Fatal("publishing a space revision silently changed a project rollup")
	}
	preview, err := previewDefinitionFixturePublication(ctx, repo, admin, project.ID, second.Revision)
	must(t, err)
	if !slices.Contains(preview.UpdatedTypeIDs, "portfolio") || len(preview.Issues) != 0 {
		t.Fatalf("preview omitted a rollup-only source type change: %+v", preview)
	}
	adopted, err := publishDefinitionFixtureToProject(ctx, repo, admin, project.ID, 1, second.Revision)
	must(t, err)
	newWork := work("按新版状态分类", "", false)
	changeStatus(newWork, "doing")
	link("work-gates", newWork, one)
	result = get(member, root.ID)
	if result.ConfigRevision != adopted.Revision || rollupItem(t, result, "visible-count").Name != "按当前关联汇总" {
		t.Fatalf("current adopted rollup did not take effect: %+v", result)
	}
	assertRollupStatus(t, result, 1, 1, 2)
	assertRollupNumber(t, result, "visible-amount", "9007199254740993.3")

	wide := create(store.CreateRecordInput{TypeID: "portfolio", Title: "超宽子任务路径"})
	_, err = db.ExecContext(ctx, `WITH added AS (
		INSERT INTO records (tenant_id, project_id, id, type_id, title, status, config_revision, flow_key)
		SELECT tenant_id, project_id, ('019232bc-0080-7000-8003-' || lpad(to_hex(number), 12, '0'))::uuid,
			type_id, '宽路径', status, config_revision, flow_key
		FROM records CROSS JOIN generate_series(1, 10001) number
		WHERE (tenant_id,project_id,id)=($1,$2,$3) RETURNING tenant_id, project_id, id
	)
	INSERT INTO tasks (tenant_id, project_id, id, owner_id) SELECT tenant_id, project_id, id, $4 FROM added`,
		admin.TenantID, project.ID, task.ID, wide.ID)
	must(t, err)
	_, err = readWorkItemRecordRollups(repo, ctx, member, project.ID, wide.ID)
	requireDomainError(t, err, http.StatusConflict, "rollup_traversal_limit")
}

func rollupItem(t *testing.T, result store.RecordRollups, id string) store.RecordRollupItem {
	t.Helper()
	for _, item := range result.Items {
		if item.ID == id {
			return item
		}
	}
	t.Fatalf("rollup %q missing: %+v", id, result)
	return store.RecordRollupItem{}
}

func assertRollupNumber(t *testing.T, result store.RecordRollups, id, expected string) {
	t.Helper()
	item := rollupItem(t, result, id)
	raw := string(item.Value)
	actual, ok := new(big.Rat).SetString(raw)
	want, _ := new(big.Rat).SetString(expected)
	if !ok || actual.Cmp(want) != 0 {
		t.Fatalf("rollup %s = %s, want %s", id, raw, expected)
	}
	if item.Operation == "sum" && item.ExactValue != expected {
		t.Fatalf("rollup %s lost exact decimal text: got %q, want %q", id, item.ExactValue, expected)
	}
	if item.Operation != "sum" && item.ExactValue != "" {
		t.Fatalf("rollup %s unexpectedly includes exact decimal text", id)
	}
}

func assertRollupStatus(t *testing.T, result store.RecordRollups, todo, inProgress, done int) {
	t.Helper()
	var actual map[string]int
	item := rollupItem(t, result, "visible-status")
	if item.ExactValue != "" {
		t.Fatal("status counts unexpectedly include exact decimal text")
	}
	must(t, json.Unmarshal(item.Value, &actual))
	if len(actual) != 3 || actual["todo"] != todo || actual["inProgress"] != inProgress || actual["done"] != done {
		t.Fatalf("status counts = %v, want todo=%d inProgress=%d done=%d", actual, todo, inProgress, done)
	}
}
