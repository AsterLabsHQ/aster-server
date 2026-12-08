package store_test

import (
	"encoding/csv"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/openplatformfixture"
	"ones.local/backend/internal/testworld/workitemfixture"
)

func TestRecordFormulaProjectionOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	lead := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	other := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "采购报价公式")
	must(t, err)
	ref := func(id string) store.FormulaExpression { return store.FormulaExpression{Op: "field", FieldID: id} }
	number := func(value string) store.FormulaExpression {
		return store.FormulaExpression{Op: "literal", Kind: "number", Value: json.RawMessage(value)}
	}
	operation := func(op string, children ...store.FormulaExpression) store.FormulaExpression {
		return store.FormulaExpression{Op: op, Args: children}
	}
	formula := func(id string, expression store.FormulaExpression) store.ProjectField {
		return store.ProjectField{ID: id, Key: id, Name: id, Kind: "formula",
			Formula: &store.FormulaDefinition{ResultKind: "number", Expression: expression}}
	}
	draft, err := definitionFixtureDraft(ctx, repo, admin, space.ID)
	must(t, err)
	draft.Fields = []store.ProjectField{
		{ID: "amount", Key: "amount", Name: "金额", Kind: "number"},
		{ID: "rate", Key: "rate", Name: "比率", Kind: "number"},
		{ID: "secret", Key: "secret", Name: "内部报价", Kind: "number"},
		{ID: "optional", Key: "optional", Name: "可选折扣", Kind: "number"},
		formula("subtotal", operation("multiply", ref("amount"), ref("rate"))),
		formula("fallback", operation("coalesce", ref("optional"), number("3"))),
		formula("private", operation("if", store.FormulaExpression{Op: "literal", Kind: "boolean", Value: json.RawMessage("false")}, ref("secret"), number("10"))),
		formula("chain", operation("add", ref("private"), ref("subtotal"))),
	}
	draft.Roles = []store.ProjectRoleDefinition{{ID: "lead", Key: "lead", Name: "内部审核"}}
	draft.Types = []store.ProjectWorkItemType{{ID: "quote", Key: "quote", Name: "报价", RoleIDs: []string{"lead"},
		FieldBindings: []store.ProjectFieldBinding{{FieldID: "amount"}, {FieldID: "rate"},
			{FieldID: "secret", ReadRoleIDs: []string{"lead"}}, {FieldID: "optional"},
			{FieldID: "subtotal"}, {FieldID: "fallback"}, {FieldID: "private"}, {FieldID: "chain"}},
	}}
	publish := func() definitionVersion {
		t.Helper()
		saved, err := saveDefinitionFixtureDraft(ctx, repo, admin, space.ID, draft)
		must(t, err)
		draft = saved
		release, err := publishDefinitionFixtureDraft(ctx, repo, admin, space.ID, draft.Revision)
		must(t, err)
		return release
	}
	first := publish()
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "公式报价验收", SpaceID: space.ID}, first.Revision)
	must(t, err)
	for _, actor := range []store.Principal{lead, other} {
		_, err := definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, actor.MemberID, "editor")
		must(t, err)
	}
	item, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "quote", Title: "测试内部报价",
		AssigneeIDs: []string{lead.MemberID}, RoleAssignments: map[string][]string{"lead": {lead.MemberID}},
		Values: map[string]json.RawMessage{"amount": json.RawMessage(`-9007199254740993.11`), "rate": json.RawMessage(`0.5`), "secret": json.RawMessage(`123`)}}, "")
	must(t, err)
	checkValues := func(values map[string]json.RawMessage, expected map[string]string) {
		t.Helper()
		for id, want := range expected {
			if got := string(values[id]); got != want {
				t.Errorf("%s: %q, want %q", id, got, want)
			}
		}
	}
	checkValues(item.Values, map[string]string{"subtotal": `"-4503599627370496.555"`, "fallback": `"3"`, "private": `"10"`, "chain": `"-4503599627370486.555"`})
	visible, err := readWorkItemRecord(repo, ctx, lead, project.ID, item.ID)
	must(t, err)
	checkValues(visible.Values, map[string]string{"private": `"10"`, "chain": `"-4503599627370486.555"`})
	hidden, err := readWorkItemRecord(repo, ctx, other, project.ID, item.ID)
	must(t, err)
	checkValues(hidden.Values, map[string]string{"secret": "", "private": "", "chain": "", "subtotal": `"-4503599627370496.555"`, "fallback": `"3"`})

	wanted := []string{"subtotal", "fallback", "private", "chain"}
	for _, actor := range []store.Principal{lead, other} {
		page, err := queryRecords(repo, ctx, actor, project.ID, store.RecordQueryInput{FieldIDs: &wanted})
		must(t, err)
		if len(page.Items) != 1 || page.Items[0].ID != item.ID || len(page.Items[0].Values) != map[string]int{lead.MemberID: 4, other.MemberID: 2}[actor.MemberID] {
			t.Fatalf("query exposed source values or omitted formula results for %s: %+v", actor.MemberID, page)
		}
		checkValues(page.Items[0].Values, map[string]string{"subtotal": `"-4503599627370496.555"`, "fallback": `"3"`, "amount": "", "rate": "", "secret": ""})
		export, err := exportRecords(repo, ctx, actor, project.ID, recordExportInput{RecordIDs: []string{item.ID}, Columns: wanted})
		must(t, err)
		rows, err := csv.NewReader(strings.NewReader(string(export.CSV))).ReadAll()
		must(t, err)
		want := []string{"-4503599627370496.555", "3", "", ""}
		if actor == lead {
			want[2], want[3] = "10", "-4503599627370486.555"
		}
		if !reflect.DeepEqual(rows, [][]string{wanted, want}) {
			t.Fatalf("unexpected CSV cells for %s: %v", actor.MemberID, rows)
		}
	}
	filter := store.RecordQueryInput{TypeIDs: []string{"quote"}, Filter: &store.RecordQueryFilter{FieldID: "chain", Operator: "is_set"}}
	page, err := queryRecords(repo, ctx, lead, project.ID, filter)
	must(t, err)
	if len(page.Items) != 1 || page.Items[0].ID != item.ID {
		t.Fatalf("visible computed field did not match is_set: %+v", page)
	}
	filter.Filter.Operator = "is_empty"
	page, err = queryRecords(repo, ctx, other, project.ID, filter)
	must(t, err)
	if len(page.Items) != 0 {
		t.Fatalf("unreadable formula dependency matched is_empty: %+v", page)
	}

	form, err := readWorkItemRecordDetailForm(repo, ctx, lead, project.ID, item.ID)
	must(t, err)
	if !slices.ContainsFunc(form.Fields, func(field store.RecordFormField) bool {
		return field.ID == "chain" && field.ReadOnly && field.Formula != nil
	}) {
		t.Fatalf("authorized detail formula isn't readonly: %+v", form)
	}
	form, err = readWorkItemRecordDetailForm(repo, ctx, other, project.ID, item.ID)
	must(t, err)
	if slices.ContainsFunc(form.Fields, func(field store.RecordFormField) bool { return field.ID == "chain" || field.ID == "private" }) {
		t.Fatalf("dependent formula metadata leaked through detail: %+v", form)
	}
	form, err = readWorkItemCreateRecordForm(repo, ctx, admin, project.ID, "quote")
	must(t, err)
	if slices.ContainsFunc(form.Fields, func(field store.RecordFormField) bool { return field.Kind == "formula" }) {
		t.Fatalf("create form exposes formula inputs: %+v", form)
	}
	metadata, err := readWorkItemProjectRecordSchema(repo, ctx, other, project.ID)
	must(t, err)
	if len(metadata.Types) != 1 || slices.ContainsFunc(metadata.Types[0].Fields, func(field store.Field) bool { return field.ID == "chain" || field.ID == "private" }) {
		t.Fatalf("formula references a restricted field in a schema: %+v", metadata)
	}
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	scopes := []string{store.ApplicationScopeWorkItemsRead}
	application, err := openPlatformTestService(repo).CreateApplication(ctx, openPlatformSubject(admin), admin.RequestID, openplatformfixture.CreateApplicationInput{Name: "报价读取", Visibility: "private", Scopes: scopes})
	must(t, err)
	credential, err := openPlatformTestService(repo).InstallApplication(ctx, openPlatformSubject(admin), admin.RequestID, openplatformfixture.InstallApplicationInput{ApplicationID: application.ID, Scopes: scopes})
	must(t, err)
	_, err = openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, credential.Installation.ID, project.ID, "viewer")
	must(t, err)
	app := issueEventTestPrincipal(t, repo, credential, nil)
	appItem, err := readWorkItemRecord(repo, ctx, app, project.ID, item.ID)
	must(t, err)
	checkValues(appItem.Values, map[string]string{"subtotal": `"-4503599627370496.555"`, "chain": "", "private": "", "secret": ""})
	appPage, err := queryRecords(repo, ctx, app, project.ID, store.RecordQueryInput{FieldIDs: &wanted})
	must(t, err)
	if len(appPage.Items) != 1 || len(appPage.Items[0].Values) != 2 {
		t.Fatalf("app query widened formula disclosure: %+v", appPage)
	}
	foreign := otherTenantAdmin(t, db)
	_, err = readWorkItemRecord(repo, ctx, foreign, project.ID, item.ID)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	workspace, err := readWorkItemWorkspace(repo, ctx, other, project.ID)
	must(t, err)
	checkValues(workspace.Records[0].Values, map[string]string{"subtotal": `"-4503599627370496.555"`, "chain": ""})
	if slices.ContainsFunc(workspace.Types[0].Fields, func(field store.Field) bool { return field.Formula != nil }) {
		t.Fatalf("nonadmin workspace exposed formula expressions: %+v", workspace)
	}
	assigned, err := readWorkItemMyWork(repo, ctx, lead, store.MyWorkQuery{Limit: 100})
	must(t, err)
	if !slices.ContainsFunc(assigned.Items, func(job store.MyWorkItem) bool {
		return job.Record.ID == item.ID && string(job.Record.Values["chain"]) == `"-4503599627370486.555"`
	}) {
		t.Fatalf("assigned view is missing computed result: %+v", assigned)
	}
	_, err = updateRecordForTest(repo, ctx, admin, project.ID, item.ID, store.UpdateRecordInput{Revision: item.Revision,
		Values: map[string]json.RawMessage{"subtotal": json.RawMessage(`null`)}})
	requireDomainError(t, err, http.StatusBadRequest, "formula_field_read_only")
	currentConfig, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	batch, err := previewWorkItemBatchUpdate(repo, ctx, admin, project.ID, workitemfixture.RecordBatchUpdateInput{
		ExpectedConfigRevision: currentConfig.Revision, Items: []store.WorkItemBatchItem{{ID: item.ID, Revision: currentWorkItemRevision(t, repo, admin, project.ID, item.ID)}},
		Values: map[string]json.RawMessage{"subtotal": json.RawMessage(`"10"`)},
	})
	must(t, err)
	if batch.CanApply || len(batch.Items) != 1 || batch.Items[0].Code != "formula_field_read_only" {
		t.Fatalf("formula accepted as a batch write: %+v", batch)
	}
	updated, err := updateRecordForTest(repo, ctx, lead, project.ID, item.ID, store.UpdateRecordInput{Revision: item.Revision,
		Values: map[string]json.RawMessage{"amount": json.RawMessage(`1.25`)}})
	must(t, err)
	checkValues(updated.Values, map[string]string{"subtotal": `"0.625"`, "chain": `"10.625"`})
	var stored bool
	must(t, db.QueryRowContext(ctx, `SELECT attributes ?| ARRAY['subtotal','fallback','private','chain'] FROM records
		WHERE tenant_id=$1 AND project_id=$2 AND id=$3`, admin.TenantID, project.ID, item.ID).Scan(&stored))
	if stored {
		t.Fatal("formula materialization was written to work item attributes")
	}

	_, err = setWorkItemArchived(repo, ctx, admin, project.ID, item.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, item.ID), true)
	must(t, err)
	draft.Fields[4] = formula("subtotal", operation("add", ref("amount"), number("3")))
	second := publish()
	cfg, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	_, err = publishDefinitionFixtureToProject(ctx, repo, admin, project.ID, cfg.Revision, second.Revision)
	must(t, err)
	archive, err := readWorkItemArchivedRecords(repo, ctx, other, project.ID, store.RecordPageQuery{})
	must(t, err)
	if len(archive.Items) != 1 || archive.Items[0].ID != item.ID {
		t.Fatalf("archived record not found: %+v", archive)
	}
	checkValues(archive.Items[0].Values, map[string]string{"subtotal": `"4.25"`, "chain": ""})
}

func TestFormulaIsNotStoredInRecordReceiptsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	actor := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	group, err := identityServiceForTest(repo).CreateTenantPermissionGroup(ctx, identitySubjectForTest(admin), admin.RequestID, store.CreateTenantPermissionGroupInput{Name: "公式参与人", MemberIDs: []string{actor.MemberID}})
	must(t, err)
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "公式回执空间")
	must(t, err)
	draft, err := definitionFixtureDraft(ctx, repo, admin, space.ID)
	must(t, err)
	formula := &store.FormulaDefinition{ResultKind: "number", Expression: store.FormulaExpression{Op: "field", FieldID: "source"}}
	draft.Fields = []store.ProjectField{
		{ID: "source", Key: "source", Name: "内部报价", Kind: "number"},
		{ID: "converted", Key: "converted", Name: "后续改型的公式", Kind: "formula", Formula: formula},
		{ID: "removed", Key: "removed", Name: "后续移除的公式", Kind: "formula", Formula: formula},
	}
	draft.Types = []store.ProjectWorkItemType{{ID: "entry", Key: "entry", Name: "报价任务", IsTask: true, FieldBindings: []store.ProjectFieldBinding{
		{FieldID: "source", ReadGroupIDs: []string{group.ID}}, {FieldID: "converted"}, {FieldID: "removed"},
	}}}
	publish := func() definitionVersion {
		t.Helper()
		saved, err := saveDefinitionFixtureDraft(ctx, repo, admin, space.ID, draft)
		must(t, err)
		draft = saved
		release, err := publishDefinitionFixtureDraft(ctx, repo, admin, space.ID, saved.Revision)
		must(t, err)
		return release
	}
	first := publish()
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "公式回执验收", SpaceID: space.ID}, first.Revision)
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, actor.MemberID, "editor")
	must(t, err)
	configuration, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	configuration.TaskTemplates = []store.TaskTemplate{{ID: "bundle", Name: "报价工序", ParentTypeID: "entry",
		Items: []store.TaskTemplateItem{{ID: "child", Title: "报价子任务", TypeID: "entry",
			Values: map[string]json.RawMessage{"source": json.RawMessage(`14`)}}},
	}}
	configuration, err = publishRuntimeTypeFixture(ctx, repo, admin, project.ID, configuration)
	must(t, err)
	input := store.CreateRecordInput{TypeID: "entry", Title: "历史报价", Values: map[string]json.RawMessage{"source": json.RawMessage(`9`)}}
	const key = "formula-receipt"
	parent, err := createRecordForTest(repo, ctx, actor, project.ID, input, key)
	must(t, err)
	tasks, err := store.PlanningForTest(repo).ApplyTaskTemplate(ctx, actor, project.ID, parent.ID, "bundle", store.ApplyTaskTemplateInput{})
	must(t, err)
	if string(parent.Values["converted"]) != `"9"` || len(tasks.Items) != 1 || string(tasks.Items[0].Values["removed"]) != `"14"` {
		t.Fatalf("initial responses omitted computed values: %v %+v", parent.Values, tasks)
	}
	var createReceiptHasFormula, taskReceiptHasFormula bool
	must(t, db.QueryRowContext(ctx, `SELECT response->'values' ?| ARRAY['converted','removed'] FROM idempotency_keys
		WHERE tenant_id=$1 AND project_id=$2 AND member_id=$3 AND operation='create_record' AND key=$4`,
		admin.TenantID, project.ID, actor.MemberID, key).Scan(&createReceiptHasFormula))
	must(t, db.QueryRowContext(ctx, `SELECT response->'items'->0->'values' ?| ARRAY['converted','removed'] FROM task_template_applications
		WHERE tenant_id=$1 AND project_id=$2 AND parent_id=$3 AND template_id='bundle'`,
		admin.TenantID, project.ID, parent.ID).Scan(&taskReceiptHasFormula))
	if createReceiptHasFormula || taskReceiptHasFormula {
		t.Fatalf("recorded formula outputs in durable receipts: create=%v task=%v", createReceiptHasFormula, taskReceiptHasFormula)
	}
	repeated, err := createRecordForTest(repo, ctx, actor, project.ID, input, key)
	must(t, err)
	if repeated.ID != parent.ID || repeated.Revision != parent.Revision || repeated.Title != parent.Title || !reflect.DeepEqual(parent.Values, repeated.Values) {
		t.Fatalf("authorized replay lost its computed result: %v", repeated.Values)
	}
	draft.Fields = draft.Fields[:2]
	draft.Types[0].FieldBindings = draft.Types[0].FieldBindings[:2]
	converted := &draft.Fields[1]
	converted.Kind, converted.Formula = "text", nil
	second := publish()
	_, err = publishDefinitionFixtureToProject(ctx, repo, admin, project.ID, configuration.Revision, second.Revision)
	must(t, err)
	_, err = identityServiceForTest(repo).UpdateTenantPermissionGroup(ctx, identitySubjectForTest(admin), admin.RequestID, group.ID, store.UpdateTenantPermissionGroupInput{
		Revision: group.Revision, Name: group.Name, Active: true, MemberIDs: []string{},
	})
	must(t, err)
	repeated, err = createRecordForTest(repo, ctx, actor, project.ID, input, key)
	must(t, err)
	repeatedTasks, err := store.PlanningForTest(repo).ApplyTaskTemplate(ctx, actor, project.ID, parent.ID, "bundle", store.ApplyTaskTemplateInput{})
	must(t, err)
	if repeated.ID != parent.ID || repeated.Revision != parent.Revision || len(repeated.Values) != 0 || len(repeatedTasks.Items) != 1 ||
		repeatedTasks.Items[0].ID != tasks.Items[0].ID || len(repeatedTasks.Items[0].Values) != 0 {
		t.Fatalf("stale receipt replay exposed a removed/retyped formula or revoked source: %v %+v", repeated.Values, repeatedTasks)
	}
}
