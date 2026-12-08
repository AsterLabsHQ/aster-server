package store_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
)

func TestProjectConfigurationAndMigrationManagersOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := newDefinitionTestStore(openProjectModelTestDB(t, ctx))
	spaceAdmin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	projectAdmin := store.Principal{TenantID: spaceAdmin.TenantID, MemberID: "zhou"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(spaceAdmin), "配置权限空间")
	must(t, err)
	_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(spaceAdmin), space.ID, projectAdmin.MemberID, "member")
	must(t, err)
	project, err := definitionServiceForTest(repo).CreateProject(ctx, definitionActorForTest(projectAdmin), store.CreateProjectInput{Name: "配置权限项目", SpaceID: space.ID})
	must(t, err)

	definition := sampleProjectDefinition()
	definition.Types[1].Visibility = "participants"
	for i := range definition.Types[0].FieldBindings {
		if binding := &definition.Types[0].FieldBindings[i]; binding.FieldID == "evidence" {
			binding.ReadRoleIDs = []string{"qa"}
		}
	}
	config, err := publishProjectDefinition(ctx, repo, spaceAdmin, project.ID, definition)
	must(t, err)
	config, err = definitionServiceForTest(repo).PublishConfig(ctx, definitionActorForTest(spaceAdmin), project.ID, store.ProjectContentInput{
		Revision: config.Revision,
		Modules:  []store.Module{{ID: "issues", TypeID: "bug", Name: "缺陷"}},
	})
	must(t, err)
	release, err := definitionServiceForTest(repo).ProjectDefinitionRelease(ctx, definitionActorForTest(spaceAdmin), project.ID, config.Revision-1)
	must(t, err)
	if len(release.Configuration.Types) != 2 {
		t.Fatal("space administrator could not manage this project's own definition")
	}
	private, err := createRecordForTest(repo, ctx, projectAdmin, project.ID, store.CreateRecordInput{Title: "仅参与人可见", TypeID: "requirement"}, "")
	must(t, err)

	for _, membership := range []string{"none", "viewer", "editor"} {
		t.Run(membership, func(t *testing.T) {
			if membership != "none" {
				_, err := definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(projectAdmin), project.ID, spaceAdmin.MemberID, membership)
				must(t, err)
			}
			_, err := readWorkItemRecord(repo, ctx, spaceAdmin, project.ID, private.ID)
			requireStatus(t, err, http.StatusNotFound)
			public, err := createRecordForTest(repo, ctx, projectAdmin, project.ID, store.CreateRecordInput{
				Title: "可升级的缺陷", TypeID: "bug",
				RoleAssignments: map[string][]string{"developer": {projectAdmin.MemberID}},
				Values:          map[string]json.RawMessage{"evidence": json.RawMessage(`"隐藏内容"`)},
			}, "")
			must(t, err)
			input := store.RecordWorkflowMigrationInput{
				ExpectedConfigRevision: config.Revision,
				Records: []store.RecordWorkflowMigrationRecordInput{{
					RecordID: public.ID, TargetWorkflowID: "hotfix",
					RoleMappings: []store.RecordWorkflowMigrationRoleMapping{{SourceRoleID: "developer", TargetRoleID: "qa"}},
				}},
			}
			discovery, err := previewWorkItemWorkflowMigration(repo, ctx, spaceAdmin, project.ID, input)
			must(t, err)
			if discovery.CanApply || len(discovery.Items) != 1 || !discovery.Items[0].RecordRevision.Valid() {
				t.Fatalf("space administrator could not obtain a scoped revision for the visible item: %+v", discovery)
			}
			input.Records[0].ExpectedRevision = discovery.Items[0].RecordRevision
			if membership != "none" {
				current, err := readWorkItemRecord(repo, ctx, spaceAdmin, project.ID, public.ID)
				must(t, err)
				if current.WorkItemRevision != input.Records[0].ExpectedRevision || current.Values["evidence"] != nil {
					t.Fatalf("ordinary detail did not confirm the same scope or hid the wrong field: %+v", current)
				}
			}
			preview, err := previewWorkItemWorkflowMigration(repo, ctx, spaceAdmin, project.ID, input)
			must(t, err)
			if !preview.CanApply || len(preview.Items) != 1 {
				t.Fatalf("space administrator could not prepare an authorized migration: %+v", preview)
			}

			ownerRevision := currentWorkItemRevision(t, repo, projectAdmin, project.ID, public.ID)
			title := "对空间管理员可见的标题更新"
			_, err = updateWorkItemRecord(repo, ctx, projectAdmin, project.ID, public.ID, store.UpdateWorkItemInput{
				Revision: ownerRevision, UpdateRecordInput: store.UpdateRecordInput{Title: &title},
			})
			must(t, err)
			stale, err := applyWorkItemWorkflowMigration(repo, ctx, spaceAdmin, project.ID, input, preview.PreviewHash)
			must(t, err)
			if len(stale.Items) != 0 || len(stale.Outcomes) != 1 || stale.Outcomes[0].Status != "skipped" ||
				len(stale.Outcomes[0].Issues) != 1 || stale.Outcomes[0].Issues[0].Code != "stale_revision" {
				t.Fatalf("a visible edit did not invalidate the old migration preview: %+v", stale)
			}
			refresh, err := previewWorkItemWorkflowMigration(repo, ctx, spaceAdmin, project.ID, input)
			must(t, err)
			if refresh.CanApply || len(refresh.Items) != 1 || !refresh.Items[0].RecordRevision.Valid() ||
				refresh.Items[0].RecordRevision == input.Records[0].ExpectedRevision {
				t.Fatalf("stale preview did not return the new visible revision: %+v", refresh)
			}
			input.Records[0].ExpectedRevision = refresh.Items[0].RecordRevision
			preview, err = previewWorkItemWorkflowMigration(repo, ctx, spaceAdmin, project.ID, input)
			must(t, err)
			if !preview.CanApply || preview.PreviewHash == "" {
				t.Fatalf("refresh did not produce an applicable migration: %+v", preview)
			}
			withPrivate := input
			withPrivate.Records = append(slices.Clone(input.Records), store.RecordWorkflowMigrationRecordInput{
				RecordID: private.ID, ExpectedRevision: currentWorkItemRevision(t, repo, projectAdmin, project.ID, private.ID),
			})
			blocked, err := previewWorkItemWorkflowMigration(repo, ctx, spaceAdmin, project.ID, withPrivate)
			must(t, err)
			if len(blocked.Items) != 2 || !blocked.CanApply || blocked.Items[1].Action != "blocked" ||
				blocked.Items[1].Title != "" || blocked.Items[1].RecordRevision != "" || len(blocked.Items[1].Issues) != 1 ||
				blocked.Items[1].Issues[0].Code != "record_not_found" {
				t.Fatalf("preview leaked or authorized the restricted work item: %+v", blocked)
			}
			ownerRevision = currentWorkItemRevision(t, repo, projectAdmin, project.ID, public.ID)
			hiddenEdit, err := updateWorkItemRecord(repo, ctx, projectAdmin, project.ID, public.ID, store.UpdateWorkItemInput{
				Revision: ownerRevision, UpdateRecordInput: store.UpdateRecordInput{
					Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"修改后仍隐藏"`)},
				},
			})
			must(t, err)
			if hiddenEdit.WorkItemRevision == ownerRevision {
				t.Fatal("the hidden PATCH did not advance the editing actor's revision")
			}
			afterHiddenEdit, err := previewWorkItemWorkflowMigration(repo, ctx, spaceAdmin, project.ID, withPrivate)
			must(t, err)
			if !reflect.DeepEqual(blocked, afterHiddenEdit) {
				t.Fatalf("a hidden edit changed the migration preview: before=%+v after=%+v", blocked, afterHiddenEdit)
			}
			_, err = applyWorkItemWorkflowMigration(repo, ctx, spaceAdmin, project.ID, withPrivate, preview.PreviewHash)
			requireDomainError(t, err, http.StatusConflict, "stale_workflow_migration_preview")
			result, err := applyWorkItemWorkflowMigration(repo, ctx, spaceAdmin, project.ID, withPrivate, blocked.PreviewHash)
			must(t, err)
			if len(result.Items) != 1 || result.Items[0].WorkflowID != "hotfix" ||
				!slices.Equal(result.Items[0].RoleAssignments["qa"], []string{projectAdmin.MemberID}) ||
				result.Items[0].Values["evidence"] != nil || !result.Items[0].WorkItemRevision.Valid() ||
				result.Items[0].WorkItemRevision == input.Records[0].ExpectedRevision ||
				len(result.Outcomes) != 2 || result.Outcomes[1].Status != "skipped" {
				t.Fatalf("migration failed to persist and project the current visible record: %+v", result)
			}
			migratedOwner, err := readWorkItemRecord(repo, ctx, projectAdmin, project.ID, public.ID)
			must(t, err)
			if string(migratedOwner.Values["evidence"]) != `"修改后仍隐藏"` {
				t.Fatalf("migration overwrote the hidden concurrent edit: %+v", migratedOwner.Values)
			}
		})
	}
}
