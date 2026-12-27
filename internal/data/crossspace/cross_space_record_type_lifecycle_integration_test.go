package crossspace_test

import (
	"net/http"
	"slices"
	"testing"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestCrossSpaceRecordTypeLifecycleOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	crossSpace := world.CrossSpace
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	space, err := world.Definition.CreateSpace(ctx, definitionActor(admin), "带关联字段的空间")
	must(t, err)
	draft := projectfixture.SampleDefinition()
	draft.Types[0].CrossSpaceFields = []crossspacemodel.ProjectCrossSpaceFieldDefinition{{
		ID: "delivery", Name: "交付", Contexts: []string{"create", "detail"},
	}}
	source, err := createConfiguredProject(ctx, world.Definition, admin, configmodel.CreateProjectInput{
		Name: "关联来源项目", SpaceID: space.ID}, draft)
	must(t, err)
	target := createLinkTestProject(t, world, admin, "会采用停用配置的项目")
	relation, err := crossSpace.CreateCrossSpaceRelation(ctx, crossSpaceActor(admin), source.SpaceID, crossspacemodel.CreateCrossSpaceRelationInput{
		Name: "交付", ReverseName: "交付来源",
		Source: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: source.SpaceID, ProjectID: source.ID, TypeID: "bug"},
		Target: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: target.SpaceID, ProjectID: target.ID, TypeID: "bug"},
	})
	must(t, err)
	relation, err = crossSpace.AcceptCrossSpaceRelation(ctx, crossSpaceActor(admin), target.SpaceID, relation.ID, relation.Revision)
	must(t, err)
	binding, err := crossSpace.ReplaceProjectCrossSpaceFieldBindings(ctx, crossSpaceActor(admin), source.ID, crossspacemodel.ReplaceProjectCrossSpaceFieldBindingsInput{
		Bindings: []crossspacemodel.ProjectCrossSpaceFieldBinding{{TypeID: "bug", FieldID: "delivery", RelationID: relation.ID, CandidateScope: &crossspacemodel.CrossSpaceCandidateScope{}}},
	})
	must(t, err)
	install := installLinkTestApplication(t, world, admin, source, "跨空间关联应用", "editor",
		[]string{openplatformbiz.ApplicationScopeWorkItemsRead, openplatformbiz.ApplicationScopeWorkItemsWrite})
	for _, project := range []definitionmodel.Project{source, target} {
		_, err = world.Definition.SetProjectMember(ctx, definitionActor(admin), project.ID, editor.MemberID, "editor")
		must(t, err)
		if project.ID != source.ID {
			_, err = world.OpenPlatform.PutApplicationProjectGrant(ctx, actorSubject(admin), admin.RequestID, install.Installation.ID, project.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "editor", AutomationAssign: false})
			must(t, err)
		}
	}
	app := issueEventTestPrincipal(t, world, install, nil)
	makePeer := func(project definitionmodel.Project, title string) workitemmodel.Record {
		t.Helper()
		record, err := world.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: title}, "")
		must(t, err)
		return record
	}
	peer := makePeer(target, "已关联工作项")
	alternate := makePeer(target, "待关联工作项")
	input := workitemmodel.CreateWorkItemInput{
		TypeID: "bug", Title: "已有跨空间关联的工作项",
		ExpectedCrossSpaceFieldBindingsRevision: &binding.Revision,
		CrossSpaceFieldValues:                   map[string][]crossspacemodel.CrossSpaceFieldValue{"delivery": {{ProjectID: target.ID, RecordID: peer.ID}}},
	}
	anchor, err := world.WorkItems.CreateWorkItem(ctx, workItemActor(editor), source.ID, input, "initial-cross-space-edge")
	must(t, err)
	initial, err := crossSpace.ListCrossSpaceRecordLinks(ctx, crossSpaceActor(editor), source.ID, anchor.ID, crossspacemodel.CrossSpaceLinkQueryInput{})
	must(t, err)
	if len(initial.Items) != 1 {
		t.Fatalf("expected one initial edge: %+v", initial)
	}
	link := initial.Items[0]
	query := crossspacemodel.CrossSpaceCandidateQueryInput{RelationID: relation.ID}
	lookup := func(actor testworld.Actor, project definitionmodel.Project, record workitemmodel.Record, count int) crossspacemodel.CrossSpaceCandidatePage {
		t.Helper()
		page, err := crossSpace.ListCrossSpaceLinkCandidates(ctx, crossSpaceActor(actor), project.ID, record.ID, query)
		must(t, err)
		if len(page.Items) != count || page.Items == nil || page.NextCursor != "" {
			t.Fatalf("wanted %d candidates from %s: %+v", count, project.Name, page)
		}
		return page
	}
	stage := func(project definitionmodel.Project, disabled bool) configmodel.ProjectDefinitionDraft {
		t.Helper()
		current, err := world.Definition.ProjectDefinitionDraft(ctx, definitionActor(admin), project.ID)
		must(t, err)
		draft := current.Configuration
		draft.Revision = 0
		for i := range draft.Types {
			if draft.Types[i].ID == "bug" {
				draft.Types[i].Disabled = disabled
			}
		}
		saved, err := world.Definition.SaveProjectDefinitionDraft(ctx, definitionActor(admin), project.ID, configmodel.SaveProjectDefinitionDraftInput{
			Revision: current.Revision, BaseProjectRevision: current.BaseProjectRevision, Configuration: draft,
		})
		must(t, err)
		return saved
	}
	adopt := func(project definitionmodel.Project, expected int64, staged configmodel.ProjectDefinitionDraft) int64 {
		t.Helper()
		cfg, err := world.Definition.PublishProjectDefinitionDraft(ctx, definitionActor(admin), project.ID, configmodel.PublishProjectDefinitionDraftInput{
			Revision: staged.Revision, BaseProjectRevision: expected,
		})
		must(t, err)
		return cfg.Revision
	}
	peerDisabled := stage(target, true)
	lookup(editor, source, anchor, 2)
	targetRevision := adopt(target, 1, peerDisabled)
	doLink := func(actor testworld.Actor, targetRecord workitemmodel.Record, field *crossspacemodel.CrossSpaceFieldLinkGuard) (crossspacemodel.CrossSpaceRecordLink, error) {
		return crossSpace.CreateCrossSpaceRecordLink(ctx, crossSpaceActor(actor), source.ID, anchor.ID, crossspacemodel.CreateCrossSpaceRecordLinkInput{
			RelationID: relation.ID, TargetProjectID: target.ID, TargetRecordID: targetRecord.ID, Field: field,
		})
	}
	detailGuard := func() crossspacemodel.CrossSpaceFieldLinkGuard {
		t.Helper()
		form, err := world.WorkItems.RecordDetailForm(ctx, workItemActor(editor), source.ID, anchor.ID)
		must(t, err)
		if len(form.CrossSpaceFields) != 1 || form.CrossSpaceFields[0].ReadOnly ||
			form.CrossSpaceFields[0].RelationID != relation.ID || form.CrossSpaceFieldBindingsRevision == nil {
			t.Fatalf("historical field lost its relation or unlink access: %+v", form.CrossSpaceFields)
		}
		return crossspacemodel.CrossSpaceFieldLinkGuard{
			FieldID: "delivery", ExpectedConfigRevision: form.ConfigRevision,
			ExpectedCrossSpaceFieldBindingsRevision: *form.CrossSpaceFieldBindingsRevision,
		}
	}
	outboxCount := func() int {
		t.Helper()
		var count int
		must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM event_outbox WHERE tenant_id = $1 AND project_id IN ($2, $3)`,
			admin.TenantID, source.ID, target.ID).Scan(&count))
		return count
	}
	before := outboxCount()
	for _, actor := range []testworld.Actor{editor, app} {
		page, err := crossSpace.ListCrossSpaceLinkCandidates(ctx, crossSpaceActor(actor), source.ID, anchor.ID, crossspacemodel.CrossSpaceCandidateQueryInput{
			RelationID: relation.ID, Limit: 1,
		})
		must(t, err)
		if len(page.Items) != 0 || page.NextCursor != "" {
			t.Fatalf("disabled candidates must be filtered before pagination: %+v", page)
		}
		lookup(actor, target, peer, 0)
		candidates, err := crossSpace.CrossSpaceFieldCandidates(ctx, crossSpaceActor(actor), source.ID, "bug", "delivery", crossspacemodel.CrossSpaceFieldCandidateQueryInput{Limit: 1})
		must(t, err)
		if len(candidates.Items) != 0 || candidates.NextCursor != "" {
			t.Fatalf("disabled create-form candidates must be filtered before pagination: %+v", candidates)
		}
		links, err := crossSpace.ListCrossSpaceRecordLinks(ctx, crossSpaceActor(actor), target.ID, peer.ID, crossspacemodel.CrossSpaceLinkQueryInput{})
		must(t, err)
		if len(links.Items) != 1 || links.Items[0].ID != link.ID ||
			!slices.ContainsFunc(links.Relations, func(option crossspacemodel.CrossSpaceRelation) bool { return option.ID == relation.ID }) {
			t.Fatalf("historical edge disappeared after type adoption: %+v", links)
		}
		replayedLink, err := doLink(actor, peer, nil)
		must(t, err)
		if replayedLink.ID != link.ID {
			t.Fatalf("replay did not preserve the old edge: %+v", replayedLink)
		}
		_, err = doLink(actor, alternate, nil)
		requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
		guard := detailGuard()
		_, err = doLink(actor, alternate, &guard)
		requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
		failed := input
		failed.Title = "回滚的新建工作项"
		_, err = world.WorkItems.CreateWorkItem(ctx, workItemActor(actor), source.ID, failed, "cross-space-rejected")
		requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
	}
	replayedRecord, err := world.WorkItems.CreateWorkItem(ctx, workItemActor(editor), source.ID, input, "initial-cross-space-edge")
	must(t, err)
	if replayedRecord.ID != anchor.ID || outboxCount() != before {
		t.Fatal("disabled peer changed the creation replay or emitted a failed mutation event")
	}
	var failedRecords int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM records WHERE tenant_id = $1 AND project_id = $2 AND title = $3`,
		admin.TenantID, source.ID, "回滚的新建工作项").Scan(&failedRecords))
	if failedRecords != 0 {
		t.Fatal("failed cross-space form creation committed a new record")
	}

	sourceRevision := adopt(source, 1, stage(source, true))
	lookup(editor, source, anchor, 0)
	_, err = crossSpace.CrossSpaceFieldCandidates(ctx, crossSpaceActor(editor), source.ID, "bug", "delivery", crossspacemodel.CrossSpaceFieldCandidateQueryInput{})
	requireDomainError(t, err, http.StatusConflict, "work_item_type_disabled")
	_, err = crossSpace.CreateCrossSpaceRecordLink(ctx, crossSpaceActor(editor), target.ID, alternate.ID, crossspacemodel.CreateCrossSpaceRecordLinkInput{
		RelationID: relation.ID, TargetProjectID: source.ID, TargetRecordID: anchor.ID,
	})
	requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
	must(t, crossSpace.DeleteCrossSpaceFieldRecordLink(ctx, crossSpaceActor(editor), source.ID, anchor.ID, link.ID, detailGuard()))

	adopt(target, targetRevision, stage(target, false))
	lookup(editor, source, anchor, 0)
	adopt(source, sourceRevision, stage(source, false))
	lookup(editor, source, anchor, 2)
	resumed, err := doLink(app, alternate, nil)
	must(t, err)
	if resumed.ID == link.ID || resumed.TargetRecordID != alternate.ID {
		t.Fatalf("re-enabled endpoints did not accept a new edge: %+v", resumed)
	}
	_, err = world.WorkItems.CreateWorkItem(ctx, workItemActor(editor), source.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "bug", Title: "回滚的新建工作项", CrossSpaceFieldValues: input.CrossSpaceFieldValues,
	}, "cross-space-rejected")
	must(t, err)
}
