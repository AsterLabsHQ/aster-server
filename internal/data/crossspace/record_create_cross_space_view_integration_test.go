package crossspace_test

import (
	"net/http"
	"reflect"
	"testing"

	"github.com/google/uuid"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestCreateRecordFromCrossSpaceRelatedViewOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	crossSpace := world.CrossSpace
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	const viewID = "peer-items"
	const sourceField = "peer-slot"
	const requiredField = "source-slot"
	sourceSpace, err := world.Definition.CreateSpace(ctx, definitionActor(admin), "关联视图来源")
	must(t, err)
	peerSpace, err := world.Definition.CreateSpace(ctx, definitionActor(admin), "关联视图目标")
	must(t, err)
	sourceDefinition := projectfixture.SampleDefinition()
	sourceDefinition.Types[0].CrossSpaceFields = []crossspacemodel.ProjectCrossSpaceFieldDefinition{{ID: sourceField, Name: "目标", Contexts: []string{"detail"}}}
	sourceDefinition.Types[0].DetailFormID = "detail"
	sourceDefinition.Forms = append(sourceDefinition.Forms, configmodel.ProjectForm{ID: "detail", Key: "detail", Name: "来源详情", TypeID: "bug", Context: "detail",
		DetailLayout: &configmodel.ProjectDetailLayout{Tabs: []configmodel.ProjectDetailLayoutTab{{ID: "links", Name: "关联", RelatedViews: []configmodel.ProjectDetailRelatedView{
			{ID: viewID, Name: "目标工作项", Columns: []configmodel.ProjectRelatedViewColumn{{Kind: "title"}},
				Sources: []configmodel.ProjectDetailRelatedViewSource{
					{ID: primaryCrossSpaceViewSource, Name: "目标工作项", CrossSpaceFieldID: sourceField},
					{ID: "same-slot", Name: "目标工作项副本", CrossSpaceFieldID: sourceField},
				}},
		}}}},
	})
	peerDefinition := projectfixture.SampleDefinition()
	peerDefinition.Types[0].CrossSpaceFields = []crossspacemodel.ProjectCrossSpaceFieldDefinition{
		{ID: requiredField, Name: "来源", Contexts: []string{"create"}, WorkflowIDs: []string{"regular"}, RequiredOnCreate: true},
	}
	createProject := func(space definitionmodel.Space, name string, config configmodel.ProjectDefinition) definitionmodel.Project {
		t.Helper()
		project, err := createConfiguredProject(ctx, world.Definition, admin, configmodel.CreateProjectInput{Name: name, SpaceID: space.ID}, config)
		must(t, err)
		return project
	}
	source := createProject(sourceSpace, "来源项目", sourceDefinition)
	peer := createProject(peerSpace, "目标项目", peerDefinition)
	_, err = world.Definition.SetProjectMember(ctx, definitionActor(admin), source.ID, editor.MemberID, "viewer")
	must(t, err)
	_, err = world.Definition.SetProjectMember(ctx, definitionActor(admin), peer.ID, editor.MemberID, "editor")
	must(t, err)
	anchor, err := world.WorkItems.CreateWorkItem(ctx, workItemActor(admin), source.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "来源事项"}, "")
	must(t, err)
	one := 1
	relation, err := crossSpace.CreateCrossSpaceRelation(ctx, crossSpaceActor(admin), source.SpaceID, crossspacemodel.CreateCrossSpaceRelationInput{
		Name: "推进到目标", ReverseName: "来源", SourceMax: &one,
		Source: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: source.SpaceID, ProjectID: source.ID, TypeID: "bug"},
		Target: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: peer.SpaceID, ProjectID: peer.ID, TypeID: "bug", WorkflowIDs: []string{"regular"}},
	})
	must(t, err)
	relation, err = crossSpace.AcceptCrossSpaceRelation(ctx, crossSpaceActor(admin), peer.SpaceID, relation.ID, relation.Revision)
	must(t, err)
	_, err = crossSpace.ReplaceProjectCrossSpaceFieldBindings(ctx, crossSpaceActor(admin), source.ID, crossspacemodel.ReplaceProjectCrossSpaceFieldBindingsInput{
		Bindings: []crossspacemodel.ProjectCrossSpaceFieldBinding{{TypeID: "bug", FieldID: sourceField, RelationID: relation.ID,
			CandidateScope: &crossspacemodel.CrossSpaceCandidateScope{TitleContains: "验收"}}},
	})
	must(t, err)
	_, err = crossSpace.ReplaceProjectCrossSpaceFieldBindings(ctx, crossSpaceActor(admin), peer.ID, crossspacemodel.ReplaceProjectCrossSpaceFieldBindingsInput{
		Bindings: []crossspacemodel.ProjectCrossSpaceFieldBinding{{TypeID: "bug", FieldID: requiredField, RelationID: relation.ID, CandidateScope: &crossspacemodel.CrossSpaceCandidateScope{}}},
	})
	must(t, err)
	request := crossspacemodel.CrossSpaceLinkQueryInput{ViewID: viewID, SourceID: primaryCrossSpaceViewSource, Limit: 1}
	_, err = crossSpace.ListCrossSpaceRelatedViewCreateOptions(ctx, crossSpaceActor(editor), source.ID, anchor.ID, request)
	requireDomainError(t, err, http.StatusForbidden, "project_read_only")
	_, err = world.Definition.SetProjectMember(ctx, definitionActor(admin), source.ID, editor.MemberID, "editor")
	must(t, err)
	editorOptions, err := crossSpace.ListCrossSpaceRelatedViewCreateOptions(ctx, crossSpaceActor(editor), source.ID, anchor.ID, request)
	must(t, err)
	if len(editorOptions.Items) != 1 || editorOptions.Items[0].ProjectID != peer.ID || editorOptions.NextCursor != "" {
		t.Fatalf("discovery exposed a project without an editor grant: %+v", editorOptions)
	}
	first, err := crossSpace.ListCrossSpaceRelatedViewCreateOptions(ctx, crossSpaceActor(admin), source.ID, anchor.ID, request)
	must(t, err)
	// A relation connects two projects, so the view offers its one peer project.
	if len(first.Items) != 1 || first.Guard == nil || first.NextCursor != "" || first.Items[0].ProjectID != peer.ID {
		t.Fatalf("unexpected peer option page: %+v", first)
	}
	selected := first.Items[0]
	if selected.TypeID != "bug" || selected.ConfigRevision < 1 || selected.CrossSpaceFieldBindingsRevision < 1 ||
		!reflect.DeepEqual(selected.WorkflowIDs, []string{"regular"}) || !reflect.DeepEqual(selected.LinkedFieldIDs, []string{requiredField}) ||
		!reflect.DeepEqual(selected.ImplicitFieldIDs, []string{requiredField}) {
		t.Fatalf("missing approved workflow or auto-filled required field: %+v", selected)
	}
	guard := crossspacemodel.CreateRecordCrossSpaceRelatedView{AnchorProjectID: source.ID, AnchorRecordID: anchor.ID, CrossSpaceRelatedViewGuard: *first.Guard}
	input := workitemmodel.CreateWorkItemInput{TypeID: selected.TypeID, Title: "未匹配范围", ExpectedConfigRevision: &selected.ConfigRevision,
		ExpectedCrossSpaceFieldBindingsRevision: &selected.CrossSpaceFieldBindingsRevision, CrossSpaceRelatedView: &guard}
	counts := func() (records, links, events int) {
		t.Helper()
		must(t, db.QueryRowContext(ctx, `SELECT
			(SELECT count(*) FROM records WHERE tenant_id=$1 AND project_id=$2),
			(SELECT count(*) FROM cross_space_record_links WHERE tenant_id=$1 AND relation_id=$4),
			(SELECT count(*) FROM event_outbox WHERE tenant_id=$1 AND project_id IN ($2,$3))`,
			admin.TenantID, peer.ID, source.ID, relation.ID).Scan(&records, &links, &events))
		return
	}
	beforeRecords, beforeLinks, beforeEvents := counts()
	copied := guard
	copied.SourceID = "same-slot"
	wrongSource := input
	wrongSource.CrossSpaceRelatedView = &copied
	_, err = world.WorkItems.CreateWorkItem(ctx, workItemActor(admin), peer.ID, wrongSource, "copied-source-view")
	requireDomainError(t, err, http.StatusConflict, "stale_cross_space_view")
	_, err = world.WorkItems.CreateWorkItem(ctx, workItemActor(editor), peer.ID, input, "copied-administrator-view")
	requireDomainError(t, err, http.StatusConflict, "stale_cross_space_view")
	_, err = world.WorkItems.CreateWorkItem(ctx, workItemActor(admin), peer.ID, input, "view-create-retry")
	requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
	if r, l, e := counts(); r != beforeRecords || l != beforeLinks || e != beforeEvents {
		t.Fatalf("failed link leaked a record, link or event: %+v %+v %+v", r, l, e)
	}
	input.Title = "验收通过的新事项"
	input.WorkflowID = "hotfix"
	_, err = world.WorkItems.CreateWorkItem(ctx, workItemActor(admin), peer.ID, input, "view-create-retry")
	requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
	input.WorkflowID = "regular"
	overLimit := input
	var explicit []crossspacemodel.CrossSpaceFieldValue
	for range 40 {
		id, err := uuid.NewV7()
		must(t, err)
		explicit = append(explicit, crossspacemodel.CrossSpaceFieldValue{ProjectID: source.ID, RecordID: id.String()})
	}
	overLimit.CrossSpaceFieldValues = map[string][]crossspacemodel.CrossSpaceFieldValue{requiredField: explicit}
	_, err = world.WorkItems.CreateWorkItem(ctx, workItemActor(admin), peer.ID, overLimit, "view-create-limit")
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cross_space_field_values")
	type outcome struct {
		record workitemmodel.Record
		err    error
	}
	results := make(chan outcome, 2)
	for range 2 {
		go func() {
			record, err := world.WorkItems.CreateWorkItem(ctx, workItemActor(admin), peer.ID, input, "view-create-retry")
			results <- outcome{record, err}
		}()
	}
	created, replay := <-results, <-results
	must(t, created.err)
	must(t, replay.err)
	if created.record.ID == "" || replay.record.ID != created.record.ID {
		t.Fatalf("the same key created different records: %+v %+v", created.record, replay.record)
	}
	linked, err := crossSpace.ListCrossSpaceRecordLinks(ctx, crossSpaceActor(admin), source.ID, anchor.ID, crossspacemodel.CrossSpaceLinkQueryInput{ViewID: viewID, SourceID: primaryCrossSpaceViewSource})
	must(t, err)
	if len(linked.Items) != 1 || linked.Items[0].Record.ID != created.record.ID || linked.Items[0].Direction != "outbound" {
		t.Fatalf("unexpected approved link: %+v", linked)
	}
	if r, l, e := counts(); r != beforeRecords+1 || l != beforeLinks+1 || e != beforeEvents+3 {
		t.Fatalf("write replay changed record/link/outbox counts: records=%d links=%d events=%d", r, l, e)
	}
	original := input
	input.Title = "另一个验收事项"
	_, err = world.WorkItems.CreateWorkItem(ctx, workItemActor(admin), peer.ID, input, "view-create-retry")
	requireDomainError(t, err, http.StatusConflict, "idempotency_conflict")
	_, err = world.WorkItems.CreateWorkItem(ctx, workItemActor(admin), peer.ID, input, "view-create-capacity")
	requireDomainError(t, err, http.StatusConflict, "relation_limit")
	if r, l, e := counts(); r != beforeRecords+1 || l != beforeLinks+1 || e != beforeEvents+3 {
		t.Fatalf("capacity error failed to roll back: records=%d links=%d events=%d", r, l, e)
	}
	_, err = crossSpace.RevokeCrossSpaceRelation(ctx, crossSpaceActor(admin), peer.SpaceID, relation.ID, relation.Revision)
	must(t, err)
	_, err = world.WorkItems.CreateWorkItem(ctx, workItemActor(admin), peer.ID, input, "stale-view-relation")
	requireDomainError(t, err, http.StatusConflict, "stale_cross_space_relation_revision")
	replayed, err := world.WorkItems.CreateWorkItem(ctx, workItemActor(admin), peer.ID, original, "view-create-retry")
	must(t, err)
	if replayed.ID != created.record.ID {
		t.Fatalf("idempotent replay after revocation returned a different record: %+v", replayed)
	}
}
