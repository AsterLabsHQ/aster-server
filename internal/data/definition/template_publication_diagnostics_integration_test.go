package definition_test

import (
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestTemplatePublicationDiagnosticsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "verify-template-diagnostics"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(owner), "测试多项模板依赖")
	must(t, err)
	template, err := repo.Definition.CreateTemplate(ctx, definitionActorForTest(owner), configmodel.CreateTemplateInput{
		Name: "产品交付模板", SpaceID: space.ID, DraftOnly: true,
	})
	must(t, err)
	definitions := projectfixture.SampleDefinition()
	definitions.Types[0].FieldBindings = append(definitions.Types[0].FieldBindings, configmodel.ProjectFieldBinding{FieldID: "missing-field"})
	definitions.Relations[0].TargetTypeID = "missing-relation-type"
	definitions.Types[0].WorkflowIDs = append(definitions.Types[0].WorkflowIDs, "review")
	definitions.Types[1].WorkflowIDs = []string{"review"}
	definitions.Types[1].DefaultWorkflowID = "review"
	definitions.Workflows = append(definitions.Workflows, configmodel.ProjectWorkflow{
		ID: "review", Key: "review", Name: "上线前评审", InitialStatusID: "open",
		Statuses: []configmodel.WorkflowStatus{
			{ID: "open", Name: "待评审", Category: "todo"}, {ID: "active", Name: "评审中", Category: "in_progress"},
			{ID: "closed", Name: "已通过", Category: "done"},
		},
		NodeFlow: &configmodel.ProjectNodeFlow{StartNodeID: "check", InProgressStatusID: "active", CompletedStatusID: "closed",
			Nodes: []configmodel.ProjectWorkflowNode{{ID: "check", Name: "检查发布", Completion: "any", RoleIDs: []string{"missing-reviewer"}}}},
	})
	modules := []configmodel.Module{{ID: "first-entry", TypeID: "missing-type", Name: "缺陷入口"},
		{ID: "second-entry", TypeID: "missing-type", Name: "需求入口"}}
	views := []configmodel.ProjectTemplateSharedView{{SourceID: "release-view", ViewInput: configmodel.ViewInput{
		TypeID: "missing-view-type", Name: "待评审列表", Mode: "list", Visibility: "shared",
	}}}
	draft, err := repo.Definition.SaveTemplateDraft(ctx, definitionActorForTest(owner), template.ID, configmodel.SaveProjectTemplateDraftInput{
		DraftRevision: 1, Name: template.Name, Definition: &definitions, Modules: &modules, SharedViews: &views,
	})
	must(t, err)
	before, err := repo.Definition.TemplateDraft(ctx, definitionActorForTest(owner), template.ID)
	must(t, err)
	preview, err := repo.Definition.ValidateTemplateDraftPublication(ctx, definitionActorForTest(owner), template.ID, draft.DraftRevision)
	must(t, err)
	if preview.CanPublish || preview.IssuesTruncated || preview.DraftRevision != draft.DraftRevision ||
		len(preview.Issues) < 6 || preview.Issues[0].Code != "invalid_project_field_binding" {
		t.Fatalf("unexpected multi-issue diagnostic: %+v", preview)
	}
	for _, target := range []configmodel.TemplatePublicationLocation{
		{Section: "types", ID: "bug", ItemID: "missing-field"},
		{Section: "workflows", ID: "review", ItemID: "check"},
		{Section: "workflows", ID: "review", ItemID: "check", WorkItemTypeID: "bug"},
		{Section: "workflows", ID: "review", ItemID: "check", WorkItemTypeID: "requirement"},
		{Section: "relations", ID: "issue_requirement"},
		{Section: "modules", ID: "first-entry"}, {Section: "modules", ID: "second-entry"},
		{Section: "sharedViews", ID: "release-view"},
	} {
		if !slices.ContainsFunc(preview.Issues, func(issue configmodel.TemplatePublicationIssue) bool {
			loc := issue.Location
			return loc != nil && loc.Section == target.Section && loc.ID == target.ID && loc.ItemID == target.ItemID &&
				loc.WorkItemTypeID == target.WorkItemTypeID
		}) {
			t.Errorf("missing located issue for %+v", target)
		}
	}
	repeat, err := repo.Definition.ValidateTemplateDraftPublication(ctx, definitionActorForTest(owner), template.ID, draft.DraftRevision)
	must(t, err)
	if !reflect.DeepEqual(preview, repeat) {
		t.Fatal("diagnostics changed for an identical saved draft")
	}
	_, err = repo.Definition.PublishTemplateDraft(ctx, definitionActorForTest(owner), template.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
	requireDomainError(t, err, http.StatusBadRequest, preview.Issues[0].Code)
	if err.Error() != preview.Issues[0].Message {
		t.Fatalf("publication error %v differs from the first diagnostic %+v", err, preview.Issues[0])
	}
	after, err := repo.Definition.TemplateDraft(ctx, definitionActorForTest(owner), template.ID)
	must(t, err)
	if !reflect.DeepEqual(before, after) {
		t.Fatal("validation or rejected publication mutated the draft")
	}
	var releases, audits, events int
	must(t, db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM project_template_revisions WHERE tenant_id=$1 AND template_id=$2),
		(SELECT count(*) FROM space_audit_events WHERE tenant_id=$1 AND space_id=$3),
		(SELECT count(*) FROM space_event_outbox WHERE tenant_id=$1 AND space_id=$3)`, owner.TenantID, template.ID, space.ID).
		Scan(&releases, &audits, &events))
	if releases != 0 || audits != 0 || events != 0 {
		t.Fatalf("validation or rejected publication wrote releases (%d), audit (%d), or events (%d)", releases, audits, events)
	}

	definitions.Types[0].FieldBindings = definitions.Types[0].FieldBindings[:2]
	definitions.Relations[0].TargetTypeID = "requirement"
	definitions.Workflows[2].NodeFlow.Nodes[0].RoleIDs = []string{"qa"}
	definitions.Types[1].RoleIDs = append(definitions.Types[1].RoleIDs, "qa")
	modules[0].TypeID, modules[1].TypeID = "bug", "requirement"
	views[0].TypeID = "bug"
	fixed, err := repo.Definition.SaveTemplateDraft(ctx, definitionActorForTest(owner), template.ID, configmodel.SaveProjectTemplateDraftInput{
		DraftRevision: draft.DraftRevision, Name: draft.Name, Definition: &definitions, Modules: &modules, SharedViews: &views,
	})
	must(t, err)
	_, err = repo.Definition.ValidateTemplateDraftPublication(ctx, definitionActorForTest(owner), template.ID, draft.DraftRevision)
	requireDomainError(t, err, http.StatusConflict, "stale_template_draft")
	preview, err = repo.Definition.ValidateTemplateDraftPublication(ctx, definitionActorForTest(owner), template.ID, fixed.DraftRevision)
	must(t, err)
	if !preview.CanPublish || len(preview.Issues) != 0 || preview.IssuesTruncated {
		t.Fatalf("fixed draft failed preflight: %+v", preview)
	}
	_, err = repo.Definition.PublishTemplateDraft(ctx, definitionActorForTest(owner), template.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: fixed.DraftRevision})
	must(t, err)

	t.Run("bounded response", func(t *testing.T) {
		const expectedLimit = 50
		many := make([]configmodel.Module, expectedLimit+2)
		for i := range many {
			many[i] = configmodel.Module{ID: fmt.Sprintf("invalid-module-%02d", i), TypeID: "unknown-type", Name: "尚未选类型"}
		}
		saved, err := repo.Definition.SaveTemplateDraft(ctx, definitionActorForTest(owner), template.ID, configmodel.SaveProjectTemplateDraftInput{
			DraftRevision: fixed.DraftRevision, Name: fixed.Name, Modules: &many,
		})
		must(t, err)
		result, err := repo.Definition.ValidateTemplateDraftPublication(ctx, definitionActorForTest(owner), template.ID, saved.DraftRevision)
		must(t, err)
		if result.CanPublish || !result.IssuesTruncated || len(result.Issues) != expectedLimit ||
			result.Issues[0].Location == nil || result.Issues[0].Location.ID != many[0].ID {
			t.Fatalf("expected first blocker and capped distinct items, got %d truncated=%t", len(result.Issues), result.IssuesTruncated)
		}
	})
}
