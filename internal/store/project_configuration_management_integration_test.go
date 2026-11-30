package store_test

import (
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
)

func TestProjectConfigurationAndMigrationManagersOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := store.New(openProjectModelTestDB(t, ctx))
	spaceAdmin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	projectAdmin := store.Principal{TenantID: spaceAdmin.TenantID, MemberID: "zhou"}
	space, err := repo.CreateSpace(ctx, spaceAdmin, "配置权限空间")
	must(t, err)
	_, err = repo.SetSpaceMember(ctx, spaceAdmin, space.ID, projectAdmin.MemberID, "member")
	must(t, err)
	project, err := repo.CreateProject(ctx, projectAdmin, store.CreateProjectInput{Name: "配置权限项目", SpaceID: space.ID})
	must(t, err)

	definition := sampleSpaceConfiguration()
	definition.Types[1].Visibility = "participants"
	config, err := publishProjectDefinition(ctx, repo, spaceAdmin, project.ID, definition)
	must(t, err)
	config, err = repo.PublishConfig(ctx, spaceAdmin, project.ID, store.ProjectContentInput{
		Revision: config.Revision,
		Modules:  []store.Module{{ID: "issues", TypeID: "bug", Name: "缺陷"}},
	})
	must(t, err)
	release, err := repo.ProjectDefinitionRelease(ctx, spaceAdmin, project.ID, config.Revision-1)
	must(t, err)
	if len(release.Configuration.Types) != 2 {
		t.Fatal("space administrator could not manage this project's own definition")
	}
	private, err := repo.CreateRecord(ctx, projectAdmin, project.ID, store.CreateRecordInput{Title: "仅参与人可见", TypeID: "requirement"}, "")
	must(t, err)

	for _, membership := range []string{"none", "viewer", "editor"} {
		t.Run(membership, func(t *testing.T) {
			if membership != "none" {
				_, err := repo.SetProjectMember(ctx, projectAdmin, project.ID, spaceAdmin.MemberID, membership)
				must(t, err)
			}
			_, err := repo.Record(ctx, spaceAdmin, project.ID, private.ID)
			requireStatus(t, err, http.StatusNotFound)
			public, err := repo.CreateRecord(ctx, projectAdmin, project.ID, store.CreateRecordInput{
				Title: "可升级的缺陷", TypeID: "bug",
				RoleAssignments: map[string][]string{"developer": {projectAdmin.MemberID}},
			}, "")
			must(t, err)
			input := store.RecordWorkflowMigrationInput{
				ExpectedConfigRevision: config.Revision,
				Records: []store.RecordWorkflowMigrationRecordInput{{
					RecordID: public.ID, ExpectedRevision: public.Revision, TargetWorkflowID: "hotfix",
					RoleMappings: []store.RecordWorkflowMigrationRoleMapping{{SourceRoleID: "developer", TargetRoleID: "qa"}},
				}},
			}
			preview, err := repo.PreviewRecordWorkflowMigration(ctx, spaceAdmin, project.ID, input)
			must(t, err)
			if !preview.CanApply || len(preview.Items) != 1 {
				t.Fatalf("space administrator could not prepare an authorized migration: %+v", preview)
			}
			withPrivate := input
			withPrivate.Records = append(slices.Clone(input.Records), store.RecordWorkflowMigrationRecordInput{
				RecordID: private.ID, ExpectedRevision: private.Revision,
			})
			blocked, err := repo.PreviewRecordWorkflowMigration(ctx, spaceAdmin, project.ID, withPrivate)
			must(t, err)
			if len(blocked.Items) != 2 || !blocked.CanApply || blocked.Items[1].Action != "blocked" ||
				blocked.Items[1].Title != "" || len(blocked.Items[1].Issues) != 1 ||
				blocked.Items[1].Issues[0].Code != "record_not_found" {
				t.Fatalf("preview leaked or authorized the restricted work item: %+v", blocked)
			}
			_, err = repo.ApplyRecordWorkflowMigration(ctx, spaceAdmin, project.ID, withPrivate, preview.PreviewHash)
			requireDomainError(t, err, http.StatusConflict, "stale_workflow_migration_preview")
			result, err := repo.ApplyRecordWorkflowMigration(ctx, spaceAdmin, project.ID, withPrivate, blocked.PreviewHash)
			must(t, err)
			if len(result.Items) != 1 || result.Items[0].WorkflowID != "hotfix" ||
				!slices.Equal(result.Items[0].RoleAssignments["qa"], []string{projectAdmin.MemberID}) ||
				len(result.Outcomes) != 2 || result.Outcomes[1].Status != "skipped" {
				t.Fatalf("migration failed to persist the mapped role: %+v", result)
			}
		})
	}
}
