package store_test

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
)

func exerciseCustomTaskForms(t *testing.T, db *sql.DB, repo *store.Store, admin store.Principal) {
	t.Helper()
	ctx := t.Context()
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "自定义任务与表单")
	must(t, err)
	publish := func(config store.ProjectDefinition) definitionVersion {
		t.Helper()
		saved, err := saveDefinitionFixtureDraft(ctx, repo, admin, space.ID, config)
		must(t, err)
		release, err := publishDefinitionFixtureDraft(ctx, repo, admin, space.ID, saved.Revision)
		must(t, err)
		return release
	}
	v1 := publish(customTaskFormConfiguration())
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{
		Name: "多类型任务交付", SpaceID: space.ID}, v1.Revision)
	must(t, err)
	builder := store.Principal{TenantID: admin.TenantID, MemberID: "lin", RequestID: "s11-builder"}
	reviewer := store.Principal{TenantID: admin.TenantID, MemberID: "zhou", RequestID: "s11-reviewer"}
	for _, member := range []store.Principal{builder, reviewer} {
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, member.MemberID, "editor")
		must(t, err)
	}
	config, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	config.TaskTemplates = []store.TaskTemplate{{ID: "mixed-pack", Name: "实施和审验", ParentTypeID: "deliverable", Items: []store.TaskTemplateItem{
		{ID: "implement", TypeID: "build-task", Title: "实施交付件"},
		{ID: "inspect", TypeID: "qa-task", Title: "审验交付件", DependsOn: []string{"implement"},
			Values: map[string]json.RawMessage{"finding": json.RawMessage(`"待复核的交付证据"`)}},
	}}}
	config, err = definitionServiceForTest(repo).PublishConfig(ctx, definitionActorForTest(admin), project.ID, projectContent(config))
	must(t, err)

	form, err := readWorkItemCreateRecordForm(repo, ctx, admin, project.ID, "qa-task")
	must(t, err)
	if form.ID != "qa-create" || form.Context != "create" || form.ConfigRevision != config.Revision ||
		!form.CanAssignRoles || !slices.Equal(form.RequiredRoleIDs, []string{"reviewer"}) || len(form.Fields) != 2 ||
		form.Fields[1].ID != "finding" || form.Fields[1].RequiredWhen == nil || form.Fields[1].RequiredWhen.FieldID != "evidence-needed" {
		t.Fatalf("create form did not expose its selected field condition and role requirements: %+v", form)
	}
	direct := store.CreateRecordInput{TypeID: "qa-task", Title: "显式创建的审验任务", RoleAssignments: map[string][]string{"reviewer": {reviewer.MemberID}}}
	_, err = createRecordForTest(repo, ctx, admin, project.ID, direct, "")
	requireDomainError(t, err, http.StatusBadRequest, "create_form_required_field")
	direct.Values = map[string]json.RawMessage{"evidence-needed": json.RawMessage("false")}
	withoutEvidence, err := createRecordForTest(repo, ctx, admin, project.ID, direct, "")
	must(t, err)
	if withoutEvidence.Values["finding"] != nil || string(withoutEvidence.Values["evidence-needed"]) != "false" {
		t.Fatalf("an explicitly false condition unexpectedly required or supplied evidence: %+v", withoutEvidence.Values)
	}

	parent, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "deliverable", Title: "交付件"}, "")
	must(t, err)
	buildAssignees := []string{builder.MemberID}
	reviewAssignees := []string{reviewer.MemberID}
	application := store.ApplyTaskTemplateInput{ExpectedConfigRevision: &config.Revision, AnchorDate: "2026-12-10", AssigneeIDs: []string{admin.MemberID},
		ItemAssignments: map[string]store.TaskTemplateItemAssignments{
			"implement": {AssigneeIDs: &buildAssignees, RoleAssignments: map[string][]string{"builder": {builder.MemberID}}},
			"inspect":   {AssigneeIDs: &reviewAssignees},
		},
	}
	counts := func() [6]int {
		t.Helper()
		var totals [6]int
		must(t, db.QueryRowContext(ctx, `SELECT
			(SELECT count(*) FROM records WHERE tenant_id = $1 AND project_id = $2),
			(SELECT count(*) FROM project_record_flows WHERE tenant_id = $1 AND project_id = $2),
			(SELECT count(*) FROM record_node_attempts WHERE tenant_id = $1 AND project_id = $2),
			(SELECT count(*) FROM task_template_applications WHERE tenant_id = $1 AND project_id = $2),
			(SELECT count(*) FROM audit_events WHERE tenant_id = $1 AND project_id = $2),
			(SELECT count(*) FROM event_outbox WHERE tenant_id = $1 AND project_id = $2)`, admin.TenantID, project.ID).
			Scan(&totals[0], &totals[1], &totals[2], &totals[3], &totals[4], &totals[5]))
		return totals
	}
	before := counts()
	_, err = store.PlanningForTest(repo).ApplyTaskTemplate(ctx, admin, project.ID, parent.ID, "mixed-pack", application)
	requireDomainError(t, err, http.StatusBadRequest, "create_form_required_role")
	if after := counts(); after != before {
		t.Fatalf("failure on the later task left records, workflow state, receipts or events: before=%v after=%v", before, after)
	}
	application.ItemAssignments["inspect"] = store.TaskTemplateItemAssignments{AssigneeIDs: &reviewAssignees,
		RoleAssignments: map[string][]string{"reviewer": {reviewer.MemberID}}}
	_, err = store.PlanningForTest(repo).ApplyTaskTemplate(ctx, builder, project.ID, parent.ID, "mixed-pack", application)
	requireDomainError(t, err, http.StatusForbidden, "project_admin_required")
	if after := counts(); after != before {
		t.Fatalf("denying role grants left tasks or receipt/audit state: before=%v after=%v", before, after)
	}
	result, err := store.PlanningForTest(repo).ApplyTaskTemplate(ctx, admin, project.ID, parent.ID, "mixed-pack", application)
	must(t, err)
	if len(result.Items) != 2 {
		t.Fatalf("expected a two-task pack, got %+v", result.Items)
	}
	build, qa := result.Items[0], result.Items[1]
	if build.TypeID != "build-task" || build.WorkflowID != "build-flow" || !build.HasNodeFlow || build.Status != "build-queue" ||
		string(build.Values["build-hours"]) != "8" || build.Values["finding"] != nil ||
		!slices.Equal(build.AssigneeIDs, buildAssignees) || !slices.Equal(build.RoleAssignments["builder"], buildAssignees) {
		t.Fatalf("build task did not retain its type-specific default, workflow and per-item assignments: %+v", build)
	}
	if qa.TypeID != "qa-task" || qa.WorkflowID != "review-flow" || qa.HasNodeFlow || qa.Status != "review-queue" ||
		string(qa.Values["finding"]) != `"待复核的交付证据"` || string(qa.Values["evidence-needed"]) != "true" || qa.Values["build-hours"] != nil ||
		!slices.Equal(qa.AssigneeIDs, reviewAssignees) || !slices.Equal(qa.RoleAssignments["reviewer"], reviewAssignees) ||
		!slices.Equal(qa.PredecessorIDs, []string{build.ID}) {
		t.Fatalf("review task lost its conditional value, workflow, dependencies or per-item assignments: %+v", qa)
	}
	for _, item := range result.Items {
		if item.OwnerID != parent.ID || item.Schedule == nil || item.Schedule.StartDate != application.AnchorDate {
			t.Fatalf("generated task lost the batch owner, schedule or source release: %+v", item)
		}
	}
	flow, err := repo.RecordNodeFlow(ctx, builder, project.ID, build.ID)
	must(t, err)
	if flow.WorkflowID != "build-flow" || requireNodeState(t, flow, "implement", "active").Attempt != 1 {
		t.Fatalf("generated build task did not open its pinned first node: %+v", flow)
	}

	reviewDetail, err := readWorkItemRecordDetailForm(repo, ctx, reviewer, project.ID, qa.ID)
	must(t, err)
	ordinaryDetail, err := readWorkItemRecordDetailForm(repo, ctx, builder, project.ID, qa.ID)
	must(t, err)
	if reviewDetail.ID != "qa-detail-reviewer" || !reviewDetail.RecordRevision.Valid() || len(reviewDetail.Fields) != 2 || reviewDetail.Fields[1].ID != "finding" ||
		ordinaryDetail.ID != "qa-detail" || len(ordinaryDetail.Fields) != 1 || ordinaryDetail.Fields[0].ID != "evidence-needed" {
		t.Fatalf("detail form did not apply the actual instance role or fallback: reviewer=%+v fallback=%+v", reviewDetail, ordinaryDetail)
	}
	visibleToBuilder, err := readWorkItemRecord(repo, ctx, builder, project.ID, qa.ID)
	must(t, err)
	if visibleToBuilder.Values["finding"] != nil {
		t.Fatal("ordinary project editor received a restricted review field value")
	}

	newDraft, err := definitionFixtureDraft(ctx, repo, admin, space.ID)
	must(t, err)
	newDraft.Workflows[1].InitialStatusID = "review-queue-v2"
	newDraft.Workflows[1].Statuses[0].ID = "review-queue-v2"
	newDraft.Workflows[1].Transitions[0].From = "review-queue-v2"
	for i := range newDraft.Forms {
		if newDraft.Forms[i].ID == "qa-detail-reviewer" {
			slices.Reverse(newDraft.Forms[i].Fields)
		}
	}
	v2 := publish(newDraft)
	adopted, err := publishDefinitionFixtureToProject(ctx, repo, admin, project.ID, config.Revision, v2.Revision)
	must(t, err)
	updatedDetail, err := readWorkItemRecordDetailForm(repo, ctx, reviewer, project.ID, qa.ID)
	must(t, err)
	if updatedDetail.ConfigRevision != adopted.Revision || !updatedDetail.RecordRevision.Valid() ||
		len(updatedDetail.Fields) != 2 || updatedDetail.Fields[0].ID != "finding" {
		t.Fatalf("new detail layout did not apply to an existing workflow instance: %+v", updatedDetail)
	}
	replayed, err := store.PlanningForTest(repo).ApplyTaskTemplate(ctx, admin, project.ID, parent.ID, "mixed-pack", application)
	must(t, err)
	if len(replayed.Items) != 2 || replayed.Items[1].ID != qa.ID || replayed.Items[1].Status != "review-queue" {
		t.Fatalf("adoption changed an existing task's pinned workflow or pack replay: %+v", replayed.Items)
	}
	newParent, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "deliverable", Title: "后续交付件"}, "")
	must(t, err)
	application.ExpectedConfigRevision = &adopted.Revision
	emptyAssignees := []string{}
	application.ItemAssignments["implement"] = store.TaskTemplateItemAssignments{AssigneeIDs: &emptyAssignees,
		RoleAssignments: map[string][]string{"builder": {builder.MemberID}}}
	application.ItemAssignments["inspect"] = store.TaskTemplateItemAssignments{
		RoleAssignments: map[string][]string{"reviewer": {reviewer.MemberID}}}
	fresh, err := store.PlanningForTest(repo).ApplyTaskTemplate(ctx, admin, project.ID, newParent.ID, "mixed-pack", application)
	must(t, err)
	if len(fresh.Items) != 2 || fresh.Items[1].ID == qa.ID || fresh.Items[1].Status != "review-queue-v2" {
		t.Fatalf("new pack failed to use the newly adopted workflow version: %+v", fresh.Items)
	}
	if len(fresh.Items[0].AssigneeIDs) != 0 || !slices.Equal(fresh.Items[1].AssigneeIDs, application.AssigneeIDs) {
		t.Fatalf("explicit clearing and omitted per-item assignments did not differ: %+v", fresh.Items)
	}
}

func customTaskFormConfiguration() store.ProjectDefinition {
	return store.ProjectDefinition{Revision: 1,
		Types: []store.ProjectWorkItemType{
			{ID: "deliverable", Key: "deliverable", Name: "交付件"},
			{ID: "build-task", Key: "build-task", Name: "实施子任务", IsTask: true,
				FieldBindings: []store.ProjectFieldBinding{{FieldID: "build-hours", Required: true, DefaultValue: json.RawMessage("8")}},
				RoleIDs:       []string{"builder"}, WorkflowIDs: []string{"build-flow"}, DefaultWorkflowID: "build-flow", CreateFormID: "build-create"},
			{ID: "qa-task", Key: "qa-task", Name: "审验子任务", IsTask: true,
				FieldBindings: []store.ProjectFieldBinding{
					{FieldID: "evidence-needed", DefaultValue: json.RawMessage("true")},
					{FieldID: "finding", ReadRoleIDs: []string{"reviewer"}, WriteRoleIDs: []string{"reviewer"}},
				}, RoleIDs: []string{"reviewer"}, WorkflowIDs: []string{"review-flow"}, DefaultWorkflowID: "review-flow", CreateFormID: "qa-create",
				DetailFormID: "qa-detail", DetailFormVariants: []store.ProjectDetailFormVariant{{FormID: "qa-detail-reviewer", RoleIDs: []string{"reviewer"}}}},
		},
		Fields: []store.ProjectField{
			{ID: "build-hours", Key: "build-hours", Name: "工时", Kind: "number"},
			{ID: "evidence-needed", Key: "evidence-needed", Name: "是否需要证据", Kind: "boolean"},
			{ID: "finding", Key: "finding", Name: "审验发现", Kind: "text"},
		},
		Roles: []store.ProjectRoleDefinition{{ID: "builder", Key: "builder", Name: "实施人"}, {ID: "reviewer", Key: "reviewer", Name: "审验人"}},
		Workflows: []store.ProjectWorkflow{
			{ID: "build-flow", Key: "build-flow", Name: "实施节点流", InitialStatusID: "build-queue", Statuses: []store.WorkflowStatus{
				{ID: "build-queue", Name: "待实施", Category: "todo"}, {ID: "build-active", Name: "实施中", Category: "in_progress"},
				{ID: "build-finished", Name: "已实施", Category: "done"},
			}, NodeFlow: &store.ProjectNodeFlow{StartNodeID: "implement", InProgressStatusID: "build-active", CompletedStatusID: "build-finished",
				Nodes: []store.ProjectWorkflowNode{{ID: "implement", Name: "实施", Completion: "any", RoleIDs: []string{"builder"}}}}},
			{ID: "review-flow", Key: "review-flow", Name: "审验状态流", InitialStatusID: "review-queue", Statuses: []store.WorkflowStatus{
				{ID: "review-queue", Name: "待审验", Category: "todo"}, {ID: "reviewed", Name: "已审验", Category: "done"},
			}, Transitions: []store.ProjectWorkflowTransition{{From: "review-queue", To: "reviewed", RoleIDs: []string{"reviewer"}}}},
		},
		Forms: []store.ProjectForm{
			{ID: "build-create", Key: "build-create", Name: "实施创建表单", TypeID: "build-task", Context: "create",
				Fields: []store.ProjectFormField{{FieldID: "build-hours", Required: true}}},
			{ID: "qa-create", Key: "qa-create", Name: "审验创建表单", TypeID: "qa-task", Context: "create", RequiredRoleIDs: []string{"reviewer"},
				Fields: []store.ProjectFormField{{FieldID: "evidence-needed"},
					{FieldID: "finding", RequiredWhen: &store.ProjectFormCondition{FieldID: "evidence-needed", Equals: json.RawMessage("true")}}}},
			{ID: "qa-detail", Key: "qa-detail", Name: "审验详情", TypeID: "qa-task", Context: "detail",
				Fields: []store.ProjectFormField{{FieldID: "evidence-needed"}}},
			{ID: "qa-detail-reviewer", Key: "qa-detail-reviewer", Name: "审验人详情", TypeID: "qa-task", Context: "detail",
				Fields: []store.ProjectFormField{{FieldID: "evidence-needed"}, {FieldID: "finding"}}},
		},
	}
}
