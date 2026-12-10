package store_test

import (
	"net/http"
	"strings"
	"testing"

	"ones.local/backend/internal/store"
)

func TestRecordPlanDraftStoreAuthorizationBoundaryOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := newDefinitionTestStore(openProjectModelTestDB(t, ctx))
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "计划草稿授权边界")
	must(t, err)
	definition := nodeFlowConfiguration()
	definition.Types = append(definition.Types,
		store.ProjectWorkItemType{ID: "draft-task", Key: "draft-task", Name: "计划任务", IsTask: true},
		store.ProjectWorkItemType{ID: "hidden-draft-root", Key: "hidden-draft-root", Name: "内部计划", Visibility: "participants"},
	)
	release := publishDefinitionFixture(t, repo, admin, space.ID, definition)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "计划草稿授权", SpaceID: space.ID}, release.Revision)
	must(t, err)
	root, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "delivery", Title: "公开计划"}, "")
	must(t, err)
	hidden, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "hidden-draft-root", Title: "参与者计划"}, "")
	must(t, err)
	task, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "draft-task", Title: "可见计划任务", OwnerID: root.ID}, "")
	must(t, err)

	readScope, writeScope := store.ApplicationScopeWorkItemsRead, store.ApplicationScopeWorkItemsWrite
	scopes := []string{readScope, writeScope}
	credential := installLinkTestApplication(t, repo, admin, project, "计划草稿应用", "editor", scopes)
	both := issueEventTestPrincipal(t, repo, credential, scopes)
	readOnly := issueEventTestPrincipal(t, repo, credential, []string{readScope})
	writeOnly := issueEventTestPrincipal(t, repo, credential, []string{writeScope})

	empty, err := store.PlanningForTest(repo).RecordPlanDraft(ctx, both, project.ID, root.ID)
	must(t, err)
	if !empty.CanEdit || empty.CanPublish || empty.CanReset {
		t.Fatalf("unexpected installation draft capabilities: %+v", empty)
	}
	readerDraft, err := store.PlanningForTest(repo).RecordPlanDraft(ctx, readOnly, project.ID, root.ID)
	must(t, err)
	if readerDraft.CanEdit || readerDraft.CanPublish || readerDraft.CanReset {
		t.Fatalf("unexpected read-only installation capabilities: %+v", readerDraft)
	}
	control, err := store.PlanningForTest(repo).RecordPlanDraft(ctx, admin, project.ID, hidden.ID)
	must(t, err)
	if !control.CanPublish || !control.CanReset {
		t.Fatalf("direct administrator lacks complete authority on the protected root: %+v", control)
	}

	input := store.SaveRecordPlanDraftInput{Revision: empty.Revision, Changes: []store.RecordPlanDraftEdit{{
		RowID: "record:" + task.ID, Dates: &store.RecordPlanDraftDates{StartDate: "2027-01-12", DueDate: "2027-01-12"},
	}}}
	staged, err := store.PlanningForTest(repo).SaveRecordPlanDraft(ctx, both, project.ID, root.ID, input)
	must(t, err)
	if staged.Revision == empty.Revision || len(staged.Changes) != 1 || staged.Changes[0].RowID != "record:"+task.ID {
		t.Fatalf("installation did not save the authorized change: %+v", staged)
	}
	input.Revision = staged.Revision
	review := store.PreviewRecordPlanDraftInput{Revision: staged.Revision}
	mixed := both
	mixed.MemberID = admin.MemberID
	unverified := store.Principal{TenantID: both.TenantID, AppID: both.AppID, InstallationID: both.InstallationID}
	incomplete := both
	incomplete.InstallationID = ""
	const missingRoot = "019d2711-2d00-7000-8000-0000000000ff"

	operations := []struct {
		name string
		call func(store.Principal, string) error
	}{
		{"read", func(actor store.Principal, id string) error {
			_, err := store.PlanningForTest(repo).RecordPlanDraft(ctx, actor, project.ID, id)
			return err
		}},
		{"save", func(actor store.Principal, id string) error {
			_, err := store.PlanningForTest(repo).SaveRecordPlanDraft(ctx, actor, project.ID, id, input)
			return err
		}},
		{"reset", func(actor store.Principal, id string) error {
			_, err := store.PlanningForTest(repo).ResetRecordPlanDraft(ctx, actor, project.ID, id, store.ResetRecordPlanDraftInput{Revision: staged.Revision})
			return err
		}},
		{"preview", func(actor store.Principal, id string) error {
			_, err := store.PlanningForTest(repo).PreviewRecordPlanDraft(ctx, actor, project.ID, id, review)
			return err
		}},
		{"publish", func(actor store.Principal, id string) error {
			_, err := store.PlanningForTest(repo).PublishRecordPlanDraft(ctx, actor, project.ID, id, store.PublishRecordPlanDraftInput{
				PreviewRecordPlanDraftInput: review, PreviewHash: strings.Repeat("0", 64),
			})
			return err
		}},
	}
	for _, operation := range operations {
		t.Run(operation.name, func(t *testing.T) {
			for _, actor := range []store.Principal{mixed, incomplete, unverified} {
				requireDomainError(t, operation.call(actor, root.ID), http.StatusUnauthorized, "invalid_token")
			}
			requireDomainError(t, operation.call(store.Principal{TenantID: admin.TenantID}, root.ID), http.StatusNotFound, "project_not_found")
			for _, id := range []string{hidden.ID, missingRoot, "invalid-root-id"} {
				requireDomainError(t, operation.call(both, id), http.StatusNotFound, "record_not_found")
				requireDomainError(t, operation.call(writeOnly, id), http.StatusForbidden, "insufficient_scope")
			}
			switch operation.name {
			case "save", "reset", "publish":
				requireDomainError(t, operation.call(readOnly, root.ID), http.StatusForbidden, "insufficient_scope")
			case "preview":
				requireDomainError(t, operation.call(readOnly, root.ID), http.StatusForbidden, "record_plan_draft_edit_forbidden")
			}
			switch operation.name {
			case "reset", "preview":
				requireDomainError(t, operation.call(both, root.ID), http.StatusForbidden, "record_plan_draft_edit_forbidden")
			case "publish":
				requireDomainError(t, operation.call(both, root.ID), http.StatusForbidden, "record_plan_draft_publish_forbidden")
			}
		})
	}
}
