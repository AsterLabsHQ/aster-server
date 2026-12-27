package planning_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestRecordPlanDraftStoreAuthorizationBoundaryOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := projectfixture.New(pgfixture.Open(t, ctx))
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "计划草稿授权边界")
	must(t, err)
	definition := projectfixture.NodeFlowDefinition()
	definition.Types = append(definition.Types,
		configmodel.ProjectWorkItemType{ID: "draft-task", Key: "draft-task", Name: "计划任务", IsTask: true},
		configmodel.ProjectWorkItemType{ID: "hidden-draft-root", Key: "hidden-draft-root", Name: "内部计划", Visibility: "participants"},
	)
	release := publishPlanTemplate(t, repo, admin, space.ID, definition)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{Name: "计划草稿授权", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
	must(t, err)
	root, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "公开计划"}, "")
	must(t, err)
	hidden, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "hidden-draft-root", Title: "参与者计划"}, "")
	must(t, err)
	task, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "draft-task", Title: "可见计划任务", OwnerID: root.ID}, "")
	must(t, err)

	readScope, writeScope := "work_items:read", "work_items:write"
	scopes := []string{readScope, writeScope}
	credential := installLinkTestApplication(t, repo, admin, project, "计划草稿应用", "editor", scopes)
	both := issueEventTestPrincipal(t, repo, credential, scopes)
	readOnly := issueEventTestPrincipal(t, repo, credential, []string{readScope})
	writeOnly := issueEventTestPrincipal(t, repo, credential, []string{writeScope})

	empty, err := repo.Planning.RecordPlanDraft(ctx, planningActor(both), project.ID, root.ID)
	must(t, err)
	if !empty.CanEdit || empty.CanPublish || empty.CanReset {
		t.Fatalf("unexpected installation draft capabilities: %+v", empty)
	}
	readerDraft, err := repo.Planning.RecordPlanDraft(ctx, planningActor(readOnly), project.ID, root.ID)
	must(t, err)
	if readerDraft.CanEdit || readerDraft.CanPublish || readerDraft.CanReset {
		t.Fatalf("unexpected read-only installation capabilities: %+v", readerDraft)
	}
	control, err := repo.Planning.RecordPlanDraft(ctx, planningActor(admin), project.ID, hidden.ID)
	must(t, err)
	if !control.CanPublish || !control.CanReset {
		t.Fatalf("direct administrator lacks complete authority on the protected root: %+v", control)
	}

	input := planningbiz.SaveRecordPlanDraftInput{Revision: empty.Revision, Changes: []planningbiz.RecordPlanDraftEdit{{
		RowID: "record:" + task.ID, Dates: &planningbiz.RecordPlanDraftDates{StartDate: "2027-01-12", DueDate: "2027-01-12"},
	}}}
	staged, err := repo.Planning.SaveRecordPlanDraft(ctx, planningActor(both), project.ID, root.ID, input)
	must(t, err)
	if staged.Revision == empty.Revision || len(staged.Changes) != 1 || staged.Changes[0].RowID != "record:"+task.ID {
		t.Fatalf("installation did not save the authorized change: %+v", staged)
	}
	input.Revision = staged.Revision
	review := planningbiz.PreviewRecordPlanDraftInput{Revision: staged.Revision}
	installation := testSubject(both)
	unrecognizedInstallation, err := authz.NewInstallationSubject(both.TenantID, both.AppID, "unrecognized-installation")
	must(t, err)
	mismatchedBearer, err := authz.NewInstallationBearer(unrecognizedInstallation, testBearer(both).TokenDigest())
	must(t, err)
	invalidActors := []planningbiz.Actor{{Subject: installation, Bearer: mismatchedBearer}, {Subject: unrecognizedInstallation}, {Subject: installation}}
	const missingRoot = "019d2711-2d00-7000-8000-0000000000ff"

	operations := []struct {
		name string
		call func(planningbiz.Actor, string) error
	}{
		{"read", func(actor planningbiz.Actor, id string) error {
			_, err := repo.Planning.RecordPlanDraft(ctx, actor, project.ID, id)
			return err
		}},
		{"save", func(actor planningbiz.Actor, id string) error {
			_, err := repo.Planning.SaveRecordPlanDraft(ctx, actor, project.ID, id, input)
			return err
		}},
		{"reset", func(actor planningbiz.Actor, id string) error {
			_, err := repo.Planning.ResetRecordPlanDraft(ctx, actor, project.ID, id, planningbiz.ResetRecordPlanDraftInput{Revision: staged.Revision})
			return err
		}},
		{"preview", func(actor planningbiz.Actor, id string) error {
			_, err := repo.Planning.PreviewRecordPlanDraft(ctx, actor, project.ID, id, review)
			return err
		}},
		{"publish", func(actor planningbiz.Actor, id string) error {
			_, err := repo.PlanSchedule.PublishRecordPlanDraft(ctx, actor, project.ID, id, planningbiz.PublishRecordPlanDraftInput{
				PreviewRecordPlanDraftInput: review, PreviewHash: strings.Repeat("0", 64),
			})
			return err
		}},
	}
	for _, operation := range operations {
		t.Run(operation.name, func(t *testing.T) {
			for _, actor := range invalidActors {
				requireDomainError(t, operation.call(actor, root.ID), http.StatusUnauthorized, "invalid_token")
			}
			requireDomainError(t, operation.call(planningbiz.Actor{}, root.ID), http.StatusNotFound, "project_not_found")
			for _, id := range []string{hidden.ID, missingRoot, "invalid-root-id"} {
				requireDomainError(t, operation.call(planningActor(both), id), http.StatusNotFound, "record_not_found")
				requireDomainError(t, operation.call(planningActor(writeOnly), id), http.StatusForbidden, "insufficient_scope")
			}
			switch operation.name {
			case "save", "reset", "publish":
				requireDomainError(t, operation.call(planningActor(readOnly), root.ID), http.StatusForbidden, "insufficient_scope")
			case "preview":
				requireDomainError(t, operation.call(planningActor(readOnly), root.ID), http.StatusForbidden, "record_plan_draft_edit_forbidden")
			}
			switch operation.name {
			case "reset", "preview":
				requireDomainError(t, operation.call(planningActor(both), root.ID), http.StatusForbidden, "record_plan_draft_edit_forbidden")
			case "publish":
				requireDomainError(t, operation.call(planningActor(both), root.ID), http.StatusForbidden, "record_plan_draft_publish_forbidden")
			}
		})
	}
}
