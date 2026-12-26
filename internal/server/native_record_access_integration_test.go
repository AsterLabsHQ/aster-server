package server_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestScopedRecordReadsAndHistoricalFormsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "integration"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "工作项授权测试")
	must(t, err)
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForAPITest(t, admin), space.ID, editor.MemberID, "member")
	must(t, err)
	draft := projectfixture.SampleDefinition()
	draft.Revision = 1
	draft.Types[0].FieldBindings[1] = configmodel.ProjectFieldBinding{
		FieldID: "evidence", DefaultValue: json.RawMessage(`"internal default"`),
		ReadRoleIDs: []string{"qa"}, WriteRoleIDs: []string{"qa"},
	}
	draft.Types[1].Visibility = "participants"
	draft.Relations[0].TargetFieldID, draft.Relations[0].TargetOptionID = "", ""
	saved := draft
	release := publishViewFixtureTemplate(t, repo, admin, space.ID, saved)
	project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{
		Name: "可见范围", SpaceID: space.ID}, release)
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	publicInput := workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "公开工作项", AssigneeIDs: []string{editor.MemberID}}
	public, err := createAPITestRecord(t, repo.WorkItems, ctx, editor, project.ID, publicInput, "access-receipt")
	must(t, err)
	if public.Values["evidence"] != nil {
		t.Fatalf("create exposed the restricted default: %#v", public.Values)
	}
	private, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "requirement", Title: "参与者工作项"}, "")
	must(t, err)
	link := workitemmodel.Link{RelationID: "issue_requirement", SourceID: public.ID, TargetID: private.ID}
	_, err = repo.WorkItems.CreateLink(ctx, workItemActorForAPITest(t, admin), project.ID, link)
	must(t, err)

	_, err = repo.WorkItems.Record(ctx, workItemActorForAPITest(t, editor), project.ID, private.ID)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	_, err = repo.WorkItems.RecordHistory(ctx, workItemActorForAPITest(t, editor), project.ID, private.ID, workitemmodel.RecordPageQuery{})
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	_, err = repo.WorkItems.CreateLink(ctx, workItemActorForAPITest(t, editor), project.ID, link)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	requireDomainError(t, repo.WorkItems.DeleteLink(ctx, workItemActorForAPITest(t, editor), project.ID, link), http.StatusNotFound, "record_not_found")
	workspace, err := repo.WorkItems.Workspace(ctx, workItemActorForAPITest(t, editor), project.ID)
	must(t, err)
	projectRecords, err := repo.ProjectRecords(ctx, workItemActorForAPITest(t, editor), project.ID)
	must(t, err)
	projectLinks, err := repo.ProjectLinks(ctx, workItemActorForAPITest(t, editor), project.ID, projectRecords)
	must(t, err)
	if len(projectRecords) != 1 || projectRecords[0].ID != public.ID || len(projectLinks) != 0 {
		t.Fatalf("paginated reads exposed a restricted item or link: records=%+v links=%+v", projectRecords, projectLinks)
	}
	for _, configuration := range []any{workspace.Definition} {
		raw, err := json.Marshal(configuration)
		must(t, err)
		if strings.Contains(string(raw), "internal default") {
			t.Fatalf("member release exposed a restricted field default: %s", raw)
		}
	}

	private, err = repo.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, admin), project.ID, private.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, private.ID), true)
	must(t, err)
	archived, err := repo.WorkItems.ArchivedRecords(ctx, workItemActorForAPITest(t, editor), project.ID, workitemmodel.RecordPageQuery{Limit: 1})
	must(t, err)
	if len(archived.Items) != 0 || archived.NextCursor != "" {
		t.Fatalf("archive pagination exposed a restricted item: %#v", archived)
	}
	_, err = repo.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, editor), project.ID, private.ID, lifecycleFixtureRevision(t, repo, editor, project.ID, private.ID), false)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	private, err = repo.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, admin), project.ID, private.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, private.ID), false)
	must(t, err)
	private, err = updateAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, private.ID, workitemtx.UpdateRecordTxInput{Revision: private.Revision, AssigneeIDs: []string{editor.MemberID}})
	must(t, err)
	_, err = repo.WorkItems.Record(ctx, workItemActorForAPITest(t, editor), project.ID, private.ID)
	must(t, err)
	privateHistory, err := repo.WorkItems.RecordHistory(ctx, workItemActorForAPITest(t, editor), project.ID, private.ID, workitemmodel.RecordPageQuery{Limit: 1})
	must(t, err)
	if len(privateHistory.Items) != 1 || privateHistory.NextCursor == "" {
		t.Fatalf("assigned member could not page through work item history: %+v", privateHistory)
	}
	_, err = updateAPITestRecord(t, repo.WorkItems, ctx, editor, project.ID, private.ID, workitemtx.UpdateRecordTxInput{Revision: private.Revision, AssigneeIDs: []string{}})
	must(t, err)
	_, err = repo.WorkItems.Record(ctx, workItemActorForAPITest(t, editor), project.ID, private.ID)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	_, err = repo.WorkItems.RecordHistory(ctx, workItemActorForAPITest(t, editor), project.ID, private.ID, workitemmodel.RecordPageQuery{Limit: 1, Cursor: privateHistory.NextCursor})
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	creatorInput := workitemmodel.CreateWorkItemInput{TypeID: "requirement", Title: "创建人可见"}
	created, err := createAPITestRecord(t, repo.WorkItems, ctx, editor, project.ID, creatorInput, "")
	must(t, err)
	_, err = repo.WorkItems.Record(ctx, workItemActorForAPITest(t, editor), project.ID, created.ID)
	must(t, err)

	secret := map[string]json.RawMessage{"evidence": json.RawMessage(`"internal edit"`)}
	_, err = updateAPITestRecord(t, repo.WorkItems, ctx, editor, project.ID, public.ID, workitemtx.UpdateRecordTxInput{Revision: public.Revision, Values: secret})
	requireViewStatus(t, err, http.StatusForbidden)
	public, err = updateAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, public.ID, workitemtx.UpdateRecordTxInput{
		Revision: public.Revision, RoleAssignments: map[string][]string{"qa": {editor.MemberID}},
	})
	must(t, err)
	public, err = updateAPITestRecord(t, repo.WorkItems, ctx, editor, project.ID, public.ID, workitemtx.UpdateRecordTxInput{Revision: public.Revision, Values: secret})
	must(t, err)
	history, err := repo.WorkItems.RecordHistory(ctx, workItemActorForAPITest(t, editor), project.ID, public.ID, workitemmodel.RecordPageQuery{})
	must(t, err)
	if !slices.ContainsFunc(history.Items, func(entry workitemmodel.RecordHistoryEntry) bool {
		return slices.ContainsFunc(entry.Changes, func(change workitemmodel.RecordHistoryChange) bool {
			return change.FieldID == "evidence" && string(change.After) == `"internal edit"`
		})
	}) {
		t.Fatalf("assigned QA could not read the protected history change: %#v", history)
	}
	public, err = updateAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, public.ID, workitemtx.UpdateRecordTxInput{
		Revision: public.Revision, RoleAssignments: map[string][]string{},
	})
	must(t, err)
	result, err := repo.WorkItems.Record(ctx, workItemActorForAPITest(t, editor), project.ID, public.ID)
	must(t, err)
	retry, err := createAPITestRecord(t, repo.WorkItems, ctx, editor, project.ID, publicInput, "access-receipt")
	must(t, err)
	if result.Values["evidence"] != nil || retry.Values["evidence"] != nil || retry.ID != public.ID || retry.Revision != 1 {
		t.Fatalf("field projection or creation receipt diverged: record=%#v retry=%#v", result, retry)
	}
	items, err := repo.WorkItemProjects.MyWork(ctx, workItemActorForAPITest(t, editor), workitemmodel.MyWorkQuery{Limit: 100})
	must(t, err)
	if !slices.ContainsFunc(items.Items, func(item workitemmodel.MyWorkItem) bool {
		return item.Record.ID == public.ID && item.Record.Values["evidence"] == nil
	}) {
		t.Fatalf("my work did not project the public item: %#v", items)
	}
	history, err = repo.WorkItems.RecordHistory(ctx, workItemActorForAPITest(t, editor), project.ID, public.ID, workitemmodel.RecordPageQuery{})
	must(t, err)
	raw, err := json.Marshal(history)
	must(t, err)
	if strings.Contains(string(raw), "evidence") || strings.Contains(string(raw), "internal edit") || strings.Contains(string(raw), private.ID) {
		t.Fatalf("history exposed a hidden field or link after revocation: %s", raw)
	}

	t.Run("historical form answer keeps its pinned read policy", func(t *testing.T) {
		exercisePinnedFormHistoryAccess(t, ctx, repo, admin, editor)
	})
}

func exercisePinnedFormHistoryAccess(t *testing.T, ctx context.Context, repo *projectfixture.World, admin, editor testworld.Actor) {
	t.Helper()
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "历史表单权限")
	must(t, err)
	draft := projectfixture.SampleDefinition()
	draft.Revision = 1
	draft.Types[0].FieldBindings[1].ReadRoleIDs = []string{"qa"}
	draft.Workflows[1].Transitions[0].RoleIDs = []string{"qa", "developer"}
	saved := draft
	first := publishViewFixtureTemplate(t, repo, admin, space.ID, saved)
	project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{
		Name: "历史表单权限", SpaceID: space.ID}, first)
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	other := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, other.MemberID, "editor")
	must(t, err)
	record, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "bug", Title: "固定旧版表单", WorkflowID: "hotfix",
		RoleAssignments: map[string][]string{"qa": {editor.MemberID}, "developer": {other.MemberID}},
	}, "")
	must(t, err)
	saved.Types[0].FieldBindings[1].ReadRoleIDs = nil
	updated := saved
	second := publishViewFixtureTemplate(t, repo, admin, space.ID, updated)
	config, err := repo.Definition.Config(ctx, definitionActorForAPITest(t, admin), project.ID)
	must(t, err)
	config, err = publishViewFixtureTemplateToProject(t, ctx, repo, admin, project.ID, second)
	must(t, err)
	closed := "closed"
	answer := json.RawMessage(`"pinned form answer"`)
	_, err = updateAPITestRecord(t, repo.WorkItems, ctx, other, project.ID, record.ID, workitemtx.UpdateRecordTxInput{
		Revision: record.Revision, Status: &closed, Values: map[string]json.RawMessage{"evidence": answer},
	})
	requireDomainError(t, err, http.StatusForbidden, "field_write_forbidden")
	updated.Fields[1].Kind = "number"
	updated.Workflows[1].Statuses[1].Category = "in_progress"
	updated.Workflows[1].Transitions = append(updated.Workflows[1].Transitions, configmodel.ProjectWorkflowTransition{
		From: "closed", To: "open", RoleIDs: []string{"developer"},
	})
	third := publishViewFixtureTemplate(t, repo, admin, space.ID, updated)
	config, err = publishViewFixtureTemplateToProject(t, ctx, repo, admin, project.ID, third)
	must(t, err)
	record, err = updateAPITestRecord(t, repo.WorkItems, ctx, editor, project.ID, record.ID, workitemtx.UpdateRecordTxInput{
		Revision: record.Revision, Status: &closed, TransitionValues: map[string]json.RawMessage{"evidence": answer},
	})
	must(t, err)
	if record.Values["evidence"] != nil {
		t.Fatalf("pinned answer entered the active field: %#v", record.Values)
	}
	for _, actor := range []testworld.Actor{editor, other} {
		history, err := repo.WorkItems.RecordHistory(ctx, workItemActorForAPITest(t, actor), project.ID, record.ID, workitemmodel.RecordPageQuery{})
		must(t, err)
		found := slices.ContainsFunc(history.Items, func(entry workitemmodel.RecordHistoryEntry) bool {
			return slices.ContainsFunc(entry.Changes, func(change workitemmodel.RecordHistoryChange) bool {
				return change.FieldID == "evidence" && string(change.After) == string(answer)
			})
		})
		if want := actor.MemberID == editor.MemberID; found != want {
			t.Fatalf("pinned form answer visibility for %s = %t, want %t", actor.MemberID, found, want)
		}
	}

	inProgress, err := repo.Views.CreateView(ctx, viewFixtureActor(t, admin), project.ID, viewsmodel.ViewInput{
		Name: "只看进行中", Visibility: "shared", Mode: "list", StatusID: "in_progress",
	})
	must(t, err)
	oldView, err := repo.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, other), project.ID, workitemquery.RecordQueryInput{ViewID: inProgress.ID})
	must(t, err)
	if len(oldView.Items) != 0 {
		t.Fatalf("view used the latest workflow before migration: %+v", oldView.Items)
	}
	input := workitemmodel.RecordWorkflowMigrationInput{
		ExpectedConfigRevision: config.Revision,
		Records: []workitemmodel.RecordWorkflowMigrationRecordInput{{
			RecordID: record.ID, ExpectedRevision: currentWorkItemRevision(t, repo, admin, project.ID, record.ID), TargetStatusID: closed,
		}},
	}
	preview, err := repo.WorkItems.PreviewRecordWorkflowMigration(ctx, workItemActorForAPITest(t, admin), project.ID, input)
	must(t, err)
	if !preview.CanApply || len(preview.Items) != 1 || preview.Items[0].Action != "migrate" {
		t.Fatalf("expected pinned workflow upgrade: %+v", preview)
	}
	migrated, err := repo.WorkItems.ApplyRecordWorkflowMigration(ctx, workItemActorForAPITest(t, admin), project.ID, input, preview.PreviewHash)
	must(t, err)
	if len(migrated.Items) != 1 || migrated.Items[0].Status != closed {
		t.Fatalf("wrong flow after explicit migration: %+v", migrated)
	}
	newView, err := repo.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, other), project.ID, workitemquery.RecordQueryInput{ViewID: inProgress.ID})
	must(t, err)
	if len(newView.Items) != 1 || newView.Items[0].ID != record.ID {
		t.Fatalf("view did not use the migrated workflow's status category: %+v", newView.Items)
	}
	open := "open"
	reopened, err := updateAPITestRecord(t, repo.WorkItems, ctx, other, project.ID, record.ID, workitemtx.UpdateRecordTxInput{
		Revision: migrated.Items[0].Revision, Status: &open,
	})
	must(t, err)
	_, err = updateAPITestRecord(t, repo.WorkItems, ctx, other, project.ID, record.ID, workitemtx.UpdateRecordTxInput{
		Revision: reopened.Revision, Status: &closed, TransitionValues: map[string]json.RawMessage{"evidence": json.RawMessage(`42`)},
	})
	must(t, err)
	history, err := repo.WorkItems.RecordHistory(ctx, workItemActorForAPITest(t, other), project.ID, record.ID, workitemmodel.RecordPageQuery{})
	must(t, err)
	var visibleCurrent bool
	for _, item := range history.Items {
		for _, change := range item.Changes {
			if change.FieldID != "evidence" {
				continue
			}
			if string(change.After) == string(answer) {
				t.Fatal("explicit workflow migration exposed a restricted historical form answer")
			}
			visibleCurrent = visibleCurrent || string(change.After) == "42"
		}
	}
	if !visibleCurrent {
		t.Fatalf("the older restriction hid a current public form answer: %+v", history.Items)
	}
}
