package server_test

import (
	"encoding/json"
	"math/big"
	"net/http"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/openplatformfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestRecordRollupAuthorizationOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "integration"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "工作汇总")
	must(t, err)
	for _, invalid := range []struct {
		code   string
		change func(*configmodel.ProjectDefinition)
	}{
		{"invalid_project_rollup_path", func(input *configmodel.ProjectDefinition) {
			input.Rollups[0].Path = []configmodel.ProjectRollupHop{{RelationID: "work-gates", Direction: "reverse"}}
		}},
		{"invalid_project_rollup_path", func(input *configmodel.ProjectDefinition) {
			input.Rollups[0].Path = []configmodel.ProjectRollupHop{{Kind: "children", TypeID: "work"}}
		}},
		{"invalid_project_rollup_field", func(input *configmodel.ProjectDefinition) {
			input.Rollups[1].Path = []configmodel.ProjectRollupHop{{RelationID: "portfolio-gates", Direction: "forward"}}
		}},
	} {
		input := viewFixtureRollupDefinition()
		invalid.change(&input)
		_, err = projectfixture.PublishTemplate(ctx, repo.Definition, definitionActorForAPITest(t, admin), space.ID, input)
		requireDomainError(t, err, http.StatusBadRequest, invalid.code)
	}
	first := publishViewFixtureTemplate(t, repo, admin, space.ID, viewFixtureRollupDefinition())
	project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{
		Name: "权限汇总工作台", SpaceID: space.ID}, first)
	must(t, err)
	member := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, member.MemberID, "editor")
	must(t, err)
	create := func(input workitemmodel.CreateWorkItemInput) workitemmodel.Record {
		t.Helper()
		record, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, input, "")
		must(t, err)
		return record
	}
	link := func(relation string, from, to workitemmodel.Record) {
		t.Helper()
		_, err := repo.WorkItems.CreateLink(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.CreateLinkInput{RelationID: relation, SourceID: from.ID, TargetID: to.ID})
		must(t, err)
	}
	work := func(title, amount string, finance bool) workitemmodel.Record {
		input := workitemmodel.CreateWorkItemInput{TypeID: "work", Title: title}
		if amount != "" {
			input.Values = map[string]json.RawMessage{"amount": json.RawMessage(amount)}
		}
		if finance {
			input.RoleAssignments = map[string][]string{"finance": {member.MemberID}}
		}
		return create(input)
	}
	changeStatus := func(record workitemmodel.Record, status string) {
		t.Helper()
		_, err := updateAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, record.ID, workitemtx.UpdateRecordTxInput{Revision: record.Revision, Status: &status})
		must(t, err)
	}
	root := create(workitemmodel.CreateWorkItemInput{TypeID: "portfolio", Title: "汇总起点"})
	one := create(workitemmodel.CreateWorkItemInput{TypeID: "gate", Title: "可见入口一", AssigneeIDs: []string{member.MemberID}})
	two := create(workitemmodel.CreateWorkItemInput{TypeID: "gate", Title: "可见入口二", AssigneeIDs: []string{member.MemberID}})
	hidden := create(workitemmodel.CreateWorkItemInput{TypeID: "gate", Title: "隐藏入口"})
	for _, gate := range []workitemmodel.Record{one, two, hidden} {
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
	_, err = repo.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, admin), project.ID, archived.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, archived.ID), true)
	must(t, err)
	task := create(workitemmodel.CreateWorkItemInput{TypeID: "task", Title: "选定子任务", OwnerID: root.ID})
	create(workitemmodel.CreateWorkItemInput{TypeID: "other-task", Title: "其他子任务", OwnerID: root.ID})

	get := func(actor testworld.Actor, recordID string) workitemmodel.RecordRollups {
		t.Helper()
		result, err := repo.WorkItems.RecordRollups(ctx, workItemActorForAPITest(t, actor), project.ID, recordID)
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
	_, err = repo.WorkItems.RecordRollups(ctx, workItemActorForAPITest(t, member), project.ID, hidden.ID)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	_, err = repo.WorkItems.RecordRollups(ctx, workItemActorForAPITest(t, admin), project.ID, archived.ID)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	_, err = repo.WorkItems.Workspace(ctx, workItemActorForAPITest(t, member), project.ID)
	must(t, err)

	scopes := []string{openplatformbiz.ApplicationScopeWorkItemsRead, openplatformbiz.ApplicationScopeWorkItemsWrite}
	application, err := repo.OpenPlatform.CreateApplication(ctx, identityTestSubject(t, admin), admin.RequestID, openplatformfixture.CreateApplicationInput{Name: "汇总读取", Visibility: "private", Scopes: scopes})
	must(t, err)
	credential, err := repo.OpenPlatform.InstallApplication(ctx, identityTestSubject(t, admin), admin.RequestID, openplatformfixture.InstallApplicationInput{ApplicationID: application.ID, Scopes: scopes})
	must(t, err)
	_, err = repo.OpenPlatform.PutApplicationProjectGrant(ctx, identityTestSubject(t, admin), admin.RequestID, credential.Installation.ID, project.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "viewer", AutomationAssign: false})
	must(t, err)
	readOnlyApp := issueViewFixtureApp(t, repo, credential, []string{openplatformbiz.ApplicationScopeWorkItemsRead})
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
	_, err = repo.WorkItems.RecordRollups(ctx, workItemActorForAPITest(t, readOnlyApp), project.ID, hidden.ID)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	writeOnlyApp := issueViewFixtureApp(t, repo, credential, []string{openplatformbiz.ApplicationScopeWorkItemsWrite})
	_, err = repo.WorkItems.RecordRollups(ctx, workItemActorForAPITest(t, writeOnlyApp), project.ID, root.ID)
	requireDomainError(t, err, http.StatusForbidden, "insufficient_scope")

	draft, err := viewFixtureCurrentDefinition(ctx, repo, definitionActorForAPITest(t, admin), project.ID)
	must(t, err)
	draft.Rollups[0].Name = "按当前关联汇总"
	draft.Workflows[0].Statuses[1].Category = "done"
	second := publishViewFixtureTemplate(t, repo, admin, space.ID, draft)
	if get(member, root.ID).ConfigRevision != 1 {
		t.Fatal("publishing a space revision silently changed a project rollup")
	}
	preview, err := previewViewFixtureTemplateForProject(t, ctx, repo, admin, project.ID, second)
	must(t, err)
	affected := slices.ContainsFunc(preview.AffectedTypes, func(impact configmodel.ProjectDefinitionPublishTypeImpact) bool {
		return impact.TypeID == "portfolio"
	})
	changed := slices.ContainsFunc(preview.Changes, func(change configmodel.ProjectDefinitionPublishChange) bool {
		return change.Kind == "type" && change.ID == "portfolio" && change.Action != "added" && change.Action != "removed"
	})
	if (!affected && !changed) || len(preview.Issues) != 0 {
		t.Fatalf("preview omitted a rollup-only source type change: %+v", preview)
	}
	adopted, err := publishViewFixtureTemplateToProject(t, ctx, repo, admin, project.ID, second)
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

	wide := create(workitemmodel.CreateWorkItemInput{TypeID: "portfolio", Title: "超宽子任务路径"})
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
	_, err = repo.WorkItems.RecordRollups(ctx, workItemActorForAPITest(t, member), project.ID, wide.ID)
	requireDomainError(t, err, http.StatusConflict, "rollup_traversal_limit")
}

func rollupItem(t *testing.T, result workitemmodel.RecordRollups, id string) workitemmodel.RecordRollupItem {
	t.Helper()
	for _, item := range result.Items {
		if item.ID == id {
			return item
		}
	}
	t.Fatalf("rollup %q missing: %+v", id, result)
	return workitemmodel.RecordRollupItem{}
}

func assertRollupNumber(t *testing.T, result workitemmodel.RecordRollups, id, expected string) {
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

func assertRollupStatus(t *testing.T, result workitemmodel.RecordRollups, todo, inProgress, done int) {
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
