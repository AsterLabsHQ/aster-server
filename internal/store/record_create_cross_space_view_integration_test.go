package store_test

import (
	"net/http"
	"reflect"
	"testing"

	"github.com/google/uuid"

	"ones.local/backend/internal/store"
)

func TestCreateRecordFromCrossSpaceRelatedViewOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	const viewID = "peer-items"
	const sourceField = "peer-slot"
	const requiredField = "source-slot"
	sourceSpace, err := repo.CreateSpace(ctx, admin, "关联视图来源")
	must(t, err)
	peerSpace, err := repo.CreateSpace(ctx, admin, "关联视图目标")
	must(t, err)
	sourceDefinition := sampleSpaceConfiguration()
	sourceDefinition.Revision = 1
	sourceDefinition.Types[0].CrossSpaceFields = []store.SpaceCrossSpaceField{{ID: sourceField, Name: "目标", Contexts: []string{"detail"}}}
	sourceDefinition.Types[0].DetailFormID = "detail"
	sourceDefinition.Forms = append(sourceDefinition.Forms, store.SpaceForm{ID: "detail", Key: "detail", Name: "来源详情", TypeID: "bug", Context: "detail",
		DetailLayout: &store.SpaceDetailLayout{Tabs: []store.SpaceDetailTab{{ID: "links", Name: "关联", RelatedViews: []store.SpaceDetailRelatedView{
			{ID: viewID, Name: "目标工作项", Columns: []store.SpaceRelatedViewColumn{{Kind: "title"}},
				Sources: []store.SpaceDetailRelatedViewSource{
					{ID: primaryCrossSpaceViewSource, Name: "目标工作项", CrossSpaceFieldID: sourceField},
					{ID: "same-slot", Name: "目标工作项副本", CrossSpaceFieldID: sourceField},
				}},
		}}}},
	})
	peerDefinition := sampleSpaceConfiguration()
	peerDefinition.Revision = 1
	peerDefinition.Types[0].CrossSpaceFields = []store.SpaceCrossSpaceField{
		{ID: requiredField, Name: "来源", Contexts: []string{"create"}, WorkflowIDs: []string{"regular"}, RequiredOnCreate: true},
	}
	sourceRelease := publishAccessPolicyRelease(t, repo, admin, sourceSpace.ID, sourceDefinition)
	peerRelease := publishAccessPolicyRelease(t, repo, admin, peerSpace.ID, peerDefinition)
	createProject := func(space store.Space, name string, revision int64) store.Project {
		t.Helper()
		project, err := repo.CreateProject(ctx, admin, store.CreateProjectInput{Name: name, SpaceID: space.ID, SpaceReleaseRevision: revision})
		must(t, err)
		return project
	}
	source := createProject(sourceSpace, "来源项目", sourceRelease.Revision)
	peer := createProject(peerSpace, "目标项目", peerRelease.Revision)
	optionalDefinition, err := repo.SpaceDraft(ctx, admin, peerSpace.ID)
	must(t, err)
	optionalDefinition.Types[0].CrossSpaceFields[0].RequiredOnCreate = false
	optionalRelease := publishAccessPolicyRelease(t, repo, admin, peerSpace.ID, optionalDefinition)
	other := createProject(peerSpace, "另一目标项目", optionalRelease.Revision)
	_, err = repo.SetProjectMember(ctx, admin, source.ID, editor.MemberID, "viewer")
	must(t, err)
	_, err = repo.SetProjectMember(ctx, admin, peer.ID, editor.MemberID, "editor")
	must(t, err)
	anchor, err := repo.CreateRecord(ctx, admin, source.ID, store.CreateRecordInput{TypeID: "bug", Title: "来源事项"}, "")
	must(t, err)
	one := 1
	relation, err := repo.CreateCrossSpaceRelation(ctx, admin, source.SpaceID, store.CreateCrossSpaceRelationInput{
		Name: "推进到目标", ReverseName: "来源", SourceMax: &one,
		Source: store.CrossSpaceRelationEndpoint{SpaceID: source.SpaceID, TypeID: "bug"},
		Target: store.CrossSpaceRelationEndpoint{SpaceID: peer.SpaceID, TypeID: "bug", WorkflowIDs: []string{"regular"}},
	})
	must(t, err)
	relation, err = repo.AcceptCrossSpaceRelation(ctx, admin, peer.SpaceID, relation.ID, relation.Revision)
	must(t, err)
	_, err = repo.ReplaceProjectCrossSpaceFieldBindings(ctx, admin, source.ID, store.ReplaceProjectCrossSpaceFieldBindingsInput{
		Bindings: []store.ProjectCrossSpaceFieldBinding{{TypeID: "bug", FieldID: sourceField, RelationID: relation.ID,
			CandidateScope: &store.CrossSpaceCandidateScope{TitleContains: "验收"}}},
	})
	must(t, err)
	for _, target := range []store.Project{peer, other} {
		_, err := repo.ReplaceProjectCrossSpaceFieldBindings(ctx, admin, target.ID, store.ReplaceProjectCrossSpaceFieldBindingsInput{
			Bindings: []store.ProjectCrossSpaceFieldBinding{{TypeID: "bug", FieldID: requiredField, RelationID: relation.ID}},
		})
		must(t, err)
	}
	request := store.CrossSpaceLinkQueryInput{ViewID: viewID, SourceID: primaryCrossSpaceViewSource, Limit: 1}
	_, err = repo.ListCrossSpaceRelatedViewCreateOptions(ctx, editor, source.ID, anchor.ID, request)
	requireDomainError(t, err, http.StatusForbidden, "project_read_only")
	_, err = repo.SetProjectMember(ctx, admin, source.ID, editor.MemberID, "editor")
	must(t, err)
	editorOptions, err := repo.ListCrossSpaceRelatedViewCreateOptions(ctx, editor, source.ID, anchor.ID, request)
	must(t, err)
	if len(editorOptions.Items) != 1 || editorOptions.Items[0].ProjectID != peer.ID || editorOptions.NextCursor != "" {
		t.Fatalf("discovery exposed a project without an editor grant: %+v", editorOptions)
	}
	first, err := repo.ListCrossSpaceRelatedViewCreateOptions(ctx, admin, source.ID, anchor.ID, request)
	must(t, err)
	if len(first.Items) != 1 || first.Guard == nil || first.NextCursor == "" {
		t.Fatalf("unexpected first peer option page: %+v", first)
	}
	request.Cursor = first.NextCursor
	second, err := repo.ListCrossSpaceRelatedViewCreateOptions(ctx, admin, source.ID, anchor.ID, request)
	must(t, err)
	if len(second.Items) != 1 || second.Guard == nil || *second.Guard != *first.Guard || second.NextCursor != "" {
		t.Fatalf("unexpected second peer option page: %+v", second)
	}
	otherSource := request
	otherSource.SourceID = "same-slot"
	_, err = repo.ListCrossSpaceRelatedViewCreateOptions(ctx, admin, source.ID, anchor.ID, otherSource)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	var selected store.CrossSpaceRelatedViewCreateOption
	for _, option := range []store.CrossSpaceRelatedViewCreateOption{first.Items[0], second.Items[0]} {
		var requiredIDs []string
		if option.ProjectID == peer.ID {
			selected = option
			requiredIDs = []string{requiredField}
		}
		if option.TypeID != "bug" || option.ConfigRevision < 1 || option.CrossSpaceFieldBindingsRevision < 1 ||
			!reflect.DeepEqual(option.WorkflowIDs, []string{"regular"}) || !reflect.DeepEqual(option.LinkedFieldIDs, requiredIDs) ||
			!reflect.DeepEqual(option.ImplicitFieldIDs, []string{requiredField}) {
			t.Fatalf("missing approved workflow or auto-filled required field: %+v", option)
		}
	}
	if selected.ProjectID == "" || first.Items[0].ProjectID == second.Items[0].ProjectID {
		t.Fatalf("expected distinct peer projects, got %+v %+v", first.Items, second.Items)
	}
	guard := store.CreateRecordCrossSpaceRelatedView{AnchorProjectID: source.ID, AnchorRecordID: anchor.ID, CrossSpaceRelatedViewGuard: *first.Guard}
	input := store.CreateRecordInput{TypeID: selected.TypeID, Title: "未匹配范围", ExpectedConfigRevision: &selected.ConfigRevision,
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
	_, err = repo.CreateRecord(ctx, admin, peer.ID, wrongSource, "copied-source-view")
	requireDomainError(t, err, http.StatusConflict, "stale_cross_space_view")
	_, err = repo.CreateRecord(ctx, editor, peer.ID, input, "copied-administrator-view")
	requireDomainError(t, err, http.StatusConflict, "stale_cross_space_view")
	_, err = repo.CreateRecord(ctx, admin, peer.ID, input, "view-create-retry")
	requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
	if r, l, e := counts(); r != beforeRecords || l != beforeLinks || e != beforeEvents {
		t.Fatalf("failed link leaked a record, link or event: %+v %+v %+v", r, l, e)
	}
	input.Title = "验收通过的新事项"
	input.WorkflowID = "hotfix"
	_, err = repo.CreateRecord(ctx, admin, peer.ID, input, "view-create-retry")
	requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
	input.WorkflowID = "regular"
	overLimit := input
	var explicit []store.CrossSpaceFieldValue
	for range 40 {
		id, err := uuid.NewV7()
		must(t, err)
		explicit = append(explicit, store.CrossSpaceFieldValue{ProjectID: source.ID, RecordID: id.String()})
	}
	overLimit.CrossSpaceFieldValues = map[string][]store.CrossSpaceFieldValue{requiredField: explicit}
	_, err = repo.CreateRecord(ctx, admin, peer.ID, overLimit, "view-create-limit")
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cross_space_field_values")
	type outcome struct {
		record store.Record
		err    error
	}
	results := make(chan outcome, 2)
	for range 2 {
		go func() {
			record, err := repo.CreateRecord(ctx, admin, peer.ID, input, "view-create-retry")
			results <- outcome{record, err}
		}()
	}
	created, replay := <-results, <-results
	must(t, created.err)
	must(t, replay.err)
	if created.record.ID == "" || replay.record.ID != created.record.ID {
		t.Fatalf("the same key created different records: %+v %+v", created.record, replay.record)
	}
	linked, err := repo.ListCrossSpaceRecordLinks(ctx, admin, source.ID, anchor.ID, store.CrossSpaceLinkQueryInput{ViewID: viewID, SourceID: primaryCrossSpaceViewSource})
	must(t, err)
	if len(linked.Items) != 1 || linked.Items[0].Record.ID != created.record.ID || linked.Items[0].Direction != "outbound" {
		t.Fatalf("unexpected approved link: %+v", linked)
	}
	if r, l, e := counts(); r != beforeRecords+1 || l != beforeLinks+1 || e != beforeEvents+3 {
		t.Fatalf("write replay changed record/link/outbox counts: records=%d links=%d events=%d", r, l, e)
	}
	original := input
	input.Title = "另一个验收事项"
	_, err = repo.CreateRecord(ctx, admin, peer.ID, input, "view-create-retry")
	requireDomainError(t, err, http.StatusConflict, "idempotency_conflict")
	_, err = repo.CreateRecord(ctx, admin, peer.ID, input, "view-create-capacity")
	requireDomainError(t, err, http.StatusConflict, "relation_limit")
	if r, l, e := counts(); r != beforeRecords+1 || l != beforeLinks+1 || e != beforeEvents+3 {
		t.Fatalf("capacity error failed to roll back: records=%d links=%d events=%d", r, l, e)
	}
	_, err = repo.RevokeCrossSpaceRelation(ctx, admin, peer.SpaceID, relation.ID, relation.Revision)
	must(t, err)
	_, err = repo.CreateRecord(ctx, admin, peer.ID, input, "stale-view-relation")
	requireDomainError(t, err, http.StatusConflict, "stale_cross_space_relation_revision")
	replayed, err := repo.CreateRecord(ctx, admin, peer.ID, original, "view-create-retry")
	must(t, err)
	if replayed.ID != created.record.ID {
		t.Fatalf("idempotent replay after revocation returned a different record: %+v", replayed)
	}
}
