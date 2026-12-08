package store_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"ones.local/backend/internal/store"
)

func exerciseRecordAccess(t *testing.T, ctx context.Context, repo *store.Store, admin store.Principal) {
	t.Helper()
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "工作项授权测试")
	must(t, err)
	editor := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(admin), space.ID, editor.MemberID, "member")
	must(t, err)
	draft := sampleProjectDefinition()
	draft.Revision = 1
	draft.Types[0].FieldBindings[1] = store.ProjectFieldBinding{
		FieldID: "evidence", DefaultValue: json.RawMessage(`"internal default"`),
		ReadRoleIDs: []string{"qa"}, WriteRoleIDs: []string{"qa"},
	}
	draft.Types[1].Visibility = "participants"
	draft.Relations[0].TargetFieldID, draft.Relations[0].TargetOptionID = "", ""
	saved, err := saveDefinitionFixtureDraft(ctx, repo, admin, space.ID, draft)
	must(t, err)
	release, err := publishDefinitionFixtureDraft(ctx, repo, admin, space.ID, saved.Revision)
	must(t, err)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{
		Name: "可见范围", SpaceID: space.ID}, release.Revision)
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	publicInput := store.CreateRecordInput{TypeID: "bug", Title: "公开工作项", AssigneeIDs: []string{editor.MemberID}}
	public, err := createRecordForTest(repo, ctx, editor, project.ID, publicInput, "access-receipt")
	must(t, err)
	if public.Values["evidence"] != nil {
		t.Fatalf("create exposed the restricted default: %#v", public.Values)
	}
	private, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "requirement", Title: "参与者工作项"}, "")
	must(t, err)
	link := store.Link{RelationID: "issue_requirement", SourceID: public.ID, TargetID: private.ID}
	_, err = workItemServiceForTest(repo).CreateLink(ctx, workItemActorForTest(admin), project.ID, link)
	must(t, err)

	_, err = readWorkItemRecord(repo, ctx, editor, project.ID, private.ID)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	_, err = readWorkItemRecordHistory(repo, ctx, editor, project.ID, private.ID, store.RecordPageQuery{})
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	_, err = workItemServiceForTest(repo).CreateLink(ctx, workItemActorForTest(editor), project.ID, link)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	requireDomainError(t, workItemServiceForTest(repo).DeleteLink(ctx, workItemActorForTest(editor), project.ID, link), http.StatusNotFound, "record_not_found")
	workspace, err := readWorkItemWorkspace(repo, ctx, editor, project.ID)
	must(t, err)
	if len(workspace.Records) != 1 || workspace.Records[0].ID != public.ID || len(workspace.Links) != 0 {
		t.Fatalf("workspace exposed a restricted item or link: %#v", workspace)
	}
	for _, configuration := range []any{workspace.Definition} {
		raw, err := json.Marshal(configuration)
		must(t, err)
		if strings.Contains(string(raw), "internal default") {
			t.Fatalf("member release exposed a restricted field default: %s", raw)
		}
	}

	private, err = setWorkItemArchived(repo, ctx, admin, project.ID, private.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, private.ID), true)
	must(t, err)
	archived, err := readWorkItemArchivedRecords(repo, ctx, editor, project.ID, store.RecordPageQuery{Limit: 1})
	must(t, err)
	if len(archived.Items) != 0 || archived.NextCursor != "" {
		t.Fatalf("archive pagination exposed a restricted item: %#v", archived)
	}
	_, err = setWorkItemArchived(repo, ctx, editor, project.ID, private.ID, lifecycleFixtureRevision(t, repo, editor, project.ID, private.ID), false)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	private, err = setWorkItemArchived(repo, ctx, admin, project.ID, private.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, private.ID), false)
	must(t, err)
	private, err = updateRecordForTest(repo, ctx, admin, project.ID, private.ID, store.UpdateRecordInput{Revision: private.Revision, AssigneeIDs: []string{editor.MemberID}})
	must(t, err)
	_, err = readWorkItemRecord(repo, ctx, editor, project.ID, private.ID)
	must(t, err)
	privateHistory, err := readWorkItemRecordHistory(repo, ctx, editor, project.ID, private.ID, store.RecordPageQuery{Limit: 1})
	must(t, err)
	if len(privateHistory.Items) != 1 || privateHistory.NextCursor == "" {
		t.Fatalf("assigned member could not page through work item history: %+v", privateHistory)
	}
	_, err = updateRecordForTest(repo, ctx, editor, project.ID, private.ID, store.UpdateRecordInput{Revision: private.Revision, AssigneeIDs: []string{}})
	must(t, err)
	_, err = readWorkItemRecord(repo, ctx, editor, project.ID, private.ID)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	_, err = readWorkItemRecordHistory(repo, ctx, editor, project.ID, private.ID, store.RecordPageQuery{Limit: 1, Cursor: privateHistory.NextCursor})
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	creatorInput := store.CreateRecordInput{TypeID: "requirement", Title: "创建人可见"}
	created, err := createRecordForTest(repo, ctx, editor, project.ID, creatorInput, "")
	must(t, err)
	_, err = readWorkItemRecord(repo, ctx, editor, project.ID, created.ID)
	must(t, err)

	secret := map[string]json.RawMessage{"evidence": json.RawMessage(`"internal edit"`)}
	_, err = updateRecordForTest(repo, ctx, editor, project.ID, public.ID, store.UpdateRecordInput{Revision: public.Revision, Values: secret})
	requireStatus(t, err, http.StatusForbidden)
	public, err = updateRecordForTest(repo, ctx, admin, project.ID, public.ID, store.UpdateRecordInput{
		Revision: public.Revision, RoleAssignments: map[string][]string{"qa": {editor.MemberID}},
	})
	must(t, err)
	public, err = updateRecordForTest(repo, ctx, editor, project.ID, public.ID, store.UpdateRecordInput{Revision: public.Revision, Values: secret})
	must(t, err)
	history, err := readWorkItemRecordHistory(repo, ctx, editor, project.ID, public.ID, store.RecordPageQuery{})
	must(t, err)
	if !slices.ContainsFunc(history.Items, func(entry store.RecordHistoryEntry) bool {
		return slices.ContainsFunc(entry.Changes, func(change store.RecordHistoryChange) bool {
			return change.FieldID == "evidence" && string(change.After) == `"internal edit"`
		})
	}) {
		t.Fatalf("assigned QA could not read the protected history change: %#v", history)
	}
	public, err = updateRecordForTest(repo, ctx, admin, project.ID, public.ID, store.UpdateRecordInput{
		Revision: public.Revision, RoleAssignments: map[string][]string{},
	})
	must(t, err)
	result, err := readWorkItemRecord(repo, ctx, editor, project.ID, public.ID)
	must(t, err)
	retry, err := createRecordForTest(repo, ctx, editor, project.ID, publicInput, "access-receipt")
	must(t, err)
	if result.Values["evidence"] != nil || retry.Values["evidence"] != nil || retry.ID != public.ID || retry.Revision != 1 {
		t.Fatalf("field projection or creation receipt diverged: record=%#v retry=%#v", result, retry)
	}
	items, err := readWorkItemMyWork(repo, ctx, editor, store.MyWorkQuery{Limit: 100})
	must(t, err)
	if !slices.ContainsFunc(items.Items, func(item store.MyWorkItem) bool {
		return item.Record.ID == public.ID && item.Record.Values["evidence"] == nil
	}) {
		t.Fatalf("my work did not project the public item: %#v", items)
	}
	history, err = readWorkItemRecordHistory(repo, ctx, editor, project.ID, public.ID, store.RecordPageQuery{})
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

func exercisePinnedFormHistoryAccess(t *testing.T, ctx context.Context, repo *store.Store, admin, editor store.Principal) {
	t.Helper()
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "历史表单权限")
	must(t, err)
	draft := sampleProjectDefinition()
	draft.Revision = 1
	draft.Types[0].FieldBindings[1].ReadRoleIDs = []string{"qa"}
	draft.Workflows[1].Transitions[0].RoleIDs = []string{"qa", "developer"}
	saved, err := saveDefinitionFixtureDraft(ctx, repo, admin, space.ID, draft)
	must(t, err)
	first, err := publishDefinitionFixtureDraft(ctx, repo, admin, space.ID, saved.Revision)
	must(t, err)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{
		Name: "历史表单权限", SpaceID: space.ID}, first.Revision)
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	other := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, other.MemberID, "editor")
	must(t, err)
	record, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{
		TypeID: "bug", Title: "固定旧版表单", WorkflowID: "hotfix",
		RoleAssignments: map[string][]string{"qa": {editor.MemberID}, "developer": {other.MemberID}},
	}, "")
	must(t, err)
	saved.Types[0].FieldBindings[1].ReadRoleIDs = nil
	updated, err := saveDefinitionFixtureDraft(ctx, repo, admin, space.ID, saved)
	must(t, err)
	second, err := publishDefinitionFixtureDraft(ctx, repo, admin, space.ID, updated.Revision)
	must(t, err)
	config, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	config, err = publishDefinitionFixtureToProject(ctx, repo, admin, project.ID, config.Revision, second.Revision)
	must(t, err)
	closed := "closed"
	answer := json.RawMessage(`"pinned form answer"`)
	_, err = updateRecordForTest(repo, ctx, other, project.ID, record.ID, store.UpdateRecordInput{
		Revision: record.Revision, Status: &closed, Values: map[string]json.RawMessage{"evidence": answer},
	})
	requireDomainError(t, err, http.StatusForbidden, "field_write_forbidden")
	updated.Fields[1].Kind = "number"
	updated.Workflows[1].Statuses[1].Category = "in_progress"
	updated.Workflows[1].Transitions = append(updated.Workflows[1].Transitions, store.ProjectWorkflowTransition{
		From: "closed", To: "open", RoleIDs: []string{"developer"},
	})
	updated, err = saveDefinitionFixtureDraft(ctx, repo, admin, space.ID, updated)
	must(t, err)
	third, err := publishDefinitionFixtureDraft(ctx, repo, admin, space.ID, updated.Revision)
	must(t, err)
	config, err = publishDefinitionFixtureToProject(ctx, repo, admin, project.ID, config.Revision, third.Revision)
	must(t, err)
	record, err = updateRecordForTest(repo, ctx, editor, project.ID, record.ID, store.UpdateRecordInput{
		Revision: record.Revision, Status: &closed, TransitionValues: map[string]json.RawMessage{"evidence": answer},
	})
	must(t, err)
	if record.Values["evidence"] != nil {
		t.Fatalf("pinned answer entered the active field: %#v", record.Values)
	}
	for _, actor := range []store.Principal{editor, other} {
		history, err := readWorkItemRecordHistory(repo, ctx, actor, project.ID, record.ID, store.RecordPageQuery{})
		must(t, err)
		found := slices.ContainsFunc(history.Items, func(entry store.RecordHistoryEntry) bool {
			return slices.ContainsFunc(entry.Changes, func(change store.RecordHistoryChange) bool {
				return change.FieldID == "evidence" && string(change.After) == string(answer)
			})
		})
		if want := actor.MemberID == editor.MemberID; found != want {
			t.Fatalf("pinned form answer visibility for %s = %t, want %t", actor.MemberID, found, want)
		}
	}

	inProgress, err := viewsServiceForTest(repo).CreateView(ctx, viewsActorForTest(admin), project.ID, store.ViewInput{
		Name: "只看进行中", Visibility: "shared", Mode: "list", StatusID: "in_progress",
	})
	must(t, err)
	oldView, err := queryRecords(repo, ctx, other, project.ID, store.RecordQueryInput{ViewID: inProgress.ID})
	must(t, err)
	if len(oldView.Items) != 0 {
		t.Fatalf("view used the latest workflow before migration: %+v", oldView.Items)
	}
	input := store.RecordWorkflowMigrationInput{
		ExpectedConfigRevision: config.Revision,
		Records: []store.RecordWorkflowMigrationRecordInput{{
			RecordID: record.ID, ExpectedRevision: currentWorkItemRevision(t, repo, admin, project.ID, record.ID), TargetStatusID: closed,
		}},
	}
	preview, err := previewWorkItemWorkflowMigration(repo, ctx, admin, project.ID, input)
	must(t, err)
	if !preview.CanApply || len(preview.Items) != 1 || preview.Items[0].Action != "migrate" {
		t.Fatalf("expected pinned workflow upgrade: %+v", preview)
	}
	migrated, err := applyWorkItemWorkflowMigration(repo, ctx, admin, project.ID, input, preview.PreviewHash)
	must(t, err)
	if len(migrated.Items) != 1 || migrated.Items[0].Status != closed {
		t.Fatalf("wrong flow after explicit migration: %+v", migrated)
	}
	newView, err := queryRecords(repo, ctx, other, project.ID, store.RecordQueryInput{ViewID: inProgress.ID})
	must(t, err)
	if len(newView.Items) != 1 || newView.Items[0].ID != record.ID {
		t.Fatalf("view did not use the migrated workflow's status category: %+v", newView.Items)
	}
	open := "open"
	reopened, err := updateRecordForTest(repo, ctx, other, project.ID, record.ID, store.UpdateRecordInput{
		Revision: migrated.Items[0].Revision, Status: &open,
	})
	must(t, err)
	_, err = updateRecordForTest(repo, ctx, other, project.ID, record.ID, store.UpdateRecordInput{
		Revision: reopened.Revision, Status: &closed, TransitionValues: map[string]json.RawMessage{"evidence": json.RawMessage(`42`)},
	})
	must(t, err)
	history, err := readWorkItemRecordHistory(repo, ctx, other, project.ID, record.ID, store.RecordPageQuery{})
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
