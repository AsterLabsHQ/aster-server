package server_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	api "github.com/AsterLabsHQ/aster-server/internal/server"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/definitionfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/identityfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestSpacePermissionGroupHistoricalUsageOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	inspector := testworld.Actor{TenantID: owner.TenantID, MemberID: "chen"}
	editor := testworld.Actor{TenantID: owner.TenantID, MemberID: "zhou"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, owner), "历史权限核查")
	must(t, err)
	_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForAPITest(t, owner), space.ID, inspector.MemberID, "admin")
	must(t, err)
	_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForAPITest(t, owner), space.ID, editor.MemberID, "member")
	must(t, err)
	group, err := repo.Definition.CreateSpaceUserGroup(ctx, definitionActorForAPITest(t, owner), space.ID, identityfixture.CreateTenantPermissionGroupInput{
		Name: "核查组", MemberIDs: []string{editor.MemberID},
	})
	must(t, err)

	definition := projectfixture.SampleDefinition()
	definition.Revision = 1
	definition.Types[0].FieldBindings[1].ReadGroupIDs = []string{group.ID}
	definition.Types[0].FieldBindings[1].WriteGroupIDs = []string{group.ID}
	// Keeping a different type's same field bound must not mask this type's retirement.
	definition.Types[1].FieldBindings = append(definition.Types[1].FieldBindings, configmodel.ProjectFieldBinding{FieldID: "evidence"})
	for _, id := range []string{"unfilled", "no_form", "late_public"} {
		definition.Fields = append(definition.Fields, configmodel.ProjectField{ID: id, Key: id, Name: id, Kind: "text"})
	}
	definition.Types[0].FieldBindings = append(definition.Types[0].FieldBindings,
		configmodel.ProjectFieldBinding{FieldID: "unfilled", WriteGroupIDs: []string{group.ID}},
		configmodel.ProjectFieldBinding{FieldID: "no_form", ReadGroupIDs: []string{group.ID}},
		configmodel.ProjectFieldBinding{FieldID: "late_public", ReadGroupIDs: []string{group.ID}},
	)
	definition.Forms[0].Fields = append(definition.Forms[0].Fields, configmodel.ProjectFormField{FieldID: "unfilled"})
	definition.Forms = append(definition.Forms, configmodel.ProjectForm{ID: "verify-second", Key: "verify-second", Name: "复核表单", TypeID: "bug",
		Context: "transition", Fields: []configmodel.ProjectFormField{{FieldID: "unfilled"}},
	})
	definition.Workflows[1].Transitions = append(definition.Workflows[1].Transitions,
		configmodel.ProjectWorkflowTransition{From: "closed", To: "open", FormID: "verify-second"})
	first := publishAPITestTemplate(t, repo, owner, space.ID, definition)
	project, err := createAPITestProjectFromTemplate(t, ctx, repo, owner, configmodel.CreateProjectInput{Name: "带历史定义的项目", SpaceID: space.ID}, first)
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), project.ID, inspector.MemberID, "admin")
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), project.ID, editor.MemberID, "editor")
	must(t, err)
	start, err := repo.Definition.Config(ctx, definitionActorForAPITest(t, owner), project.ID)
	must(t, err)
	const privateValue = "historical-usage-private-value-marker"
	const privateTitle = "historical-usage-private-title-marker"
	create := func(workflow string, withValues bool) workitemmodel.Record {
		t.Helper()
		input := workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: privateTitle, WorkflowID: workflow}
		if withValues {
			input.Values = map[string]json.RawMessage{
				"evidence": json.RawMessage(`"` + privateValue + `"`), "no_form": json.RawMessage(`"` + privateValue + `"`),
				"late_public": json.RawMessage(`"` + privateValue + `"`),
			}
		}
		result, err := repo.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, owner), project.ID, input, "")
		must(t, err)
		return result
	}
	kept := create("hotfix", true)
	archived := create("hotfix", true)
	move := create("hotfix", false)
	regular := create("regular", true)
	_, err = repo.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, owner), project.ID, archived.ID, lifecycleFixtureRevision(t, repo, owner, project.ID, archived.ID), true)
	must(t, err)
	adopt := func(update func(*configmodel.ProjectDefinition), previous int64) configmodel.ProjectConfig {
		t.Helper()
		return reviseHistoricalPermissionProject(t, repo, owner, project.ID, previous, update)
	}
	second := adopt(func(draft *configmodel.ProjectDefinition) {
		for i := range draft.Types[0].FieldBindings {
			if draft.Types[0].FieldBindings[i].FieldID == "late_public" {
				draft.Types[0].FieldBindings[i].ReadGroupIDs = nil
			}
		}
	}, start.Revision)
	current := adopt(func(draft *configmodel.ProjectDefinition) {
		draft.Types[0].FieldBindings = draft.Types[0].FieldBindings[:1]
		draft.Forms = nil
		for i := range draft.Workflows[1].Transitions {
			draft.Workflows[1].Transitions[i].FormID = ""
		}
	}, second.Revision)
	list := func(actor testworld.Actor, limit int, cursor string) definitionfixture.PermissionGroupHistoricalUsagePage {
		t.Helper()
		page, err := repo.Definition.SpacePermissionGroupHistoricalUsage(ctx, definitionActorForAPITest(t, actor), space.ID, group.ID, definitionfixture.PermissionGroupHistoricalUsageQuery{
			ProjectID: project.ID, Limit: limit, Cursor: cursor,
		})
		must(t, err)
		if page.GroupID != group.ID || page.ProjectID != project.ID || page.CurrentConfigRevision != current.Revision {
			t.Fatalf("history target changed: %+v", page)
		}
		return page
	}
	assertCounts := func(page definitionfixture.PermissionGroupHistoricalUsagePage, expectedActivePins int64) {
		t.Helper()
		if len(page.Items) != 8 {
			t.Fatalf("unexpected history references: %+v", page.Items)
		}
		for _, ref := range page.Items {
			if ref.TypeID != "bug" || ref.FieldID == "late_public" || ref.FieldName == "" {
				t.Fatalf("scope, newest binding policy, or field label lost: %+v", ref)
			}
			if ref.Kind == "pinned_form" {
				if ref.ConfigRevision != start.Revision || ref.WorkflowID != "hotfix" || ref.FormID == "" || ref.FormName == "" ||
					ref.ActiveRecordCount != expectedActivePins || ref.ArchivedRecordCount != 1 || ref.ActivePinnedFormRecordCount != 0 {
					t.Fatalf("form counts did not follow the exact current pin: %+v", ref)
				}
				continue
			}
			expectedValues, archivedValues := int64(2), int64(1)
			activePins, archivedPins := expectedActivePins, int64(1)
			switch ref.FieldID {
			case "unfilled":
				expectedValues, archivedValues = 0, 0
			case "no_form":
				activePins, archivedPins = 0, 0
			case "evidence":
			default:
				t.Fatalf("unexpected retired field: %+v", ref)
			}
			if ref.Kind != "retired_field" || ref.ConfigRevision != second.Revision || ref.FormID != "" || ref.WorkflowID != "" ||
				ref.ActiveRecordCount != expectedValues || ref.ArchivedRecordCount != archivedValues ||
				ref.ActivePinnedFormRecordCount != activePins || ref.ArchivedPinnedFormRecordCount != archivedPins {
				t.Fatalf("newest retired-field policy or its separate counts are incorrect: %+v", ref)
			}
		}
	}
	assertCounts(list(inspector, 0, ""), 2)
	migration := workitemmodel.RecordWorkflowMigrationInput{ExpectedConfigRevision: current.Revision, Records: []workitemmodel.RecordWorkflowMigrationRecordInput{
		{RecordID: move.ID, ExpectedRevision: currentWorkItemRevision(t, repo, owner, project.ID, move.ID), TargetWorkflowID: "hotfix"},
	}}
	preview, err := repo.WorkItems.PreviewRecordWorkflowMigration(ctx, workItemActorForAPITest(t, owner), project.ID, migration)
	must(t, err)
	_, err = repo.WorkItems.ApplyRecordWorkflowMigration(ctx, workItemActorForAPITest(t, owner), project.ID, migration, preview.PreviewHash)
	must(t, err)
	verified := list(inspector, 0, "")
	assertCounts(verified, 1)
	visible, err := repo.WorkItems.Record(ctx, workItemActorForAPITest(t, editor), project.ID, kept.ID)
	must(t, err)
	if len(visible.Values["evidence"]) == 0 {
		t.Fatal("active group did not grant access to the retained value")
	}

	var accumulated []definitionfixture.PermissionGroupHistoricalReference
	var cursor string
	for pageIndex := 0; pageIndex < len(verified.Items); pageIndex++ {
		page := list(inspector, 1, cursor)
		accumulated = append(accumulated, page.Items...)
		cursor = page.NextCursor
		if cursor == "" {
			break
		}
	}
	if cursor != "" || !reflect.DeepEqual(accumulated, verified.Items) {
		t.Fatalf("reference pagination skipped or repeated a row: %+v", accumulated)
	}
	firstPage := list(inspector, 1, "")
	_, err = repo.Definition.SpacePermissionGroupHistoricalUsage(ctx, definitionActorForAPITest(t, owner), space.ID, group.ID, definitionfixture.PermissionGroupHistoricalUsageQuery{ProjectID: project.ID, Cursor: firstPage.NextCursor})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	ownerCursor := list(owner, 1, "").NextCursor
	blankProject, err := repo.Definition.CreateProject(ctx, definitionActorForAPITest(t, owner), configmodel.CreateProjectInput{Name: "无历史引用的项目", SpaceID: space.ID})
	must(t, err)
	_, err = repo.Definition.SpacePermissionGroupHistoricalUsage(ctx, definitionActorForAPITest(t, owner), space.ID, group.ID, definitionfixture.PermissionGroupHistoricalUsageQuery{ProjectID: blankProject.ID, Cursor: ownerCursor})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	empty, err := repo.Definition.SpacePermissionGroupHistoricalUsage(ctx, definitionActorForAPITest(t, owner), space.ID, group.ID, definitionfixture.PermissionGroupHistoricalUsageQuery{ProjectID: blankProject.ID})
	must(t, err)
	if empty.Items == nil || len(empty.Items) != 0 || empty.NextCursor != "" {
		t.Fatalf("empty project produced historical references: %+v", empty)
	}
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), project.ID, inspector.MemberID, "editor")
	must(t, err)
	_, err = repo.Definition.SpacePermissionGroupHistoricalUsage(ctx, definitionActorForAPITest(t, inspector), space.ID, group.ID, definitionfixture.PermissionGroupHistoricalUsageQuery{ProjectID: project.ID, Cursor: firstPage.NextCursor})
	requireDomainError(t, err, http.StatusForbidden, "project_admin_required")
	_, err = repo.Definition.SpacePermissionGroupHistoricalUsage(ctx, definitionActorForAPITest(t, editor), space.ID, group.ID, definitionfixture.PermissionGroupHistoricalUsageQuery{ProjectID: project.ID})
	requireDomainError(t, err, http.StatusForbidden, "space_admin_required")

	otherSpace, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, owner), "独立空间")
	must(t, err)
	otherGroup, err := repo.Definition.CreateSpaceUserGroup(ctx, definitionActorForAPITest(t, owner), otherSpace.ID, identityfixture.CreateTenantPermissionGroupInput{Name: "其他空间组"})
	must(t, err)
	_, err = repo.Definition.SpacePermissionGroupHistoricalUsage(ctx, definitionActorForAPITest(t, owner), space.ID, otherGroup.ID, definitionfixture.PermissionGroupHistoricalUsageQuery{ProjectID: project.ID})
	requireDomainError(t, err, http.StatusNotFound, "permission_group_not_found")
	_, err = repo.Definition.SpacePermissionGroupHistoricalUsage(ctx, definitionActorForAPITest(t, owner), otherSpace.ID, otherGroup.ID, definitionfixture.PermissionGroupHistoricalUsageQuery{ProjectID: project.ID})
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	foreign := otherTenantAdmin(t, db)
	_, err = repo.Definition.SpacePermissionGroupHistoricalUsage(ctx, definitionActorForAPITest(t, foreign), space.ID, group.ID, definitionfixture.PermissionGroupHistoricalUsageQuery{ProjectID: project.ID})
	requireDomainError(t, err, http.StatusNotFound, "space_not_found")
	_, err = repo.Definition.UpdateSpaceUserGroup(ctx, definitionActorForAPITest(t, owner), space.ID, group.ID, identityfixture.UpdateTenantPermissionGroupInput{
		Name: group.Name, Revision: group.Revision, MemberIDs: group.MemberIDs, Active: false,
	})
	must(t, err)
	visible, err = repo.WorkItems.Record(ctx, workItemActorForAPITest(t, editor), project.ID, kept.ID)
	must(t, err)
	if len(visible.Values["evidence"]) != 0 || len(visible.Values["late_public"]) == 0 {
		t.Fatal("runtime access did not distinguish the retained private and public fields")
	}

	server := memberTestHandler(t, repo, owner, api.Config{})
	path := "/open/v1/spaces/" + space.ID + "/permission-groups/" + group.ID + "/historical-usage?projectId=" + project.ID
	request := httptest.NewRequest(http.MethodGet, path, nil)
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	if response.Code != http.StatusOK || response.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("history HTTP did not return a private no-store response: %d %s", response.Code, response.Body)
	}
	if slices.ContainsFunc([]string{kept.ID, archived.ID, move.ID, regular.ID, privateTitle, privateValue}, func(secret string) bool {
		return strings.Contains(response.Body.String(), secret)
	}) {
		t.Fatal("history response exposed work item data")
	}
	var inactive definitionfixture.PermissionGroupHistoricalUsagePage
	must(t, json.Unmarshal(response.Body.Bytes(), &inactive))
	if inactive.Active || !reflect.DeepEqual(verified.Items, inactive.Items) {
		t.Fatalf("inactivation changed the configuration references: %+v", inactive)
	}
	current = adopt(func(draft *configmodel.ProjectDefinition) {
		draft.Types[0].FieldBindings = append(draft.Types[0].FieldBindings, configmodel.ProjectFieldBinding{FieldID: "no_form"})
	}, current.Revision)
	if rebound := list(owner, 0, ""); len(rebound.Items) != len(inactive.Items)-1 ||
		slices.ContainsFunc(rebound.Items, func(ref definitionfixture.PermissionGroupHistoricalReference) bool { return ref.FieldID == "no_form" }) {
		t.Fatalf("rebound public field retained its older policy: %+v", rebound.Items)
	}
}
