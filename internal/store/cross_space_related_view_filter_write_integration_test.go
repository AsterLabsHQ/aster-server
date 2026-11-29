package store_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"ones.local/backend/internal/store"
)

func TestCrossSpaceRelatedViewFilterWritesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	must(t, repo.GrantTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	const viewID, slotID = "release-view", "peer-slot"
	publicFilter := store.CrossSpaceRelatedViewFilter{FieldKey: "peer-ready", FieldKind: "boolean", Operator: "eq", Value: json.RawMessage(`true`)}
	privateFilter := store.CrossSpaceRelatedViewFilter{FieldKey: "peer-review", FieldKind: "boolean", Operator: "eq", Value: json.RawMessage(`true`)}
	leftConfig, rightConfig := sampleSpaceConfiguration(), sampleSpaceConfiguration()
	leftConfig.Revision, rightConfig.Revision = 1, 1
	leftConfig.Types[0].DetailFormID = "bug-detail"
	leftConfig.Types[0].CrossSpaceFields = []store.SpaceCrossSpaceField{{ID: slotID, Name: "发版事项", Contexts: []string{"detail"}}}
	leftConfig.Forms = append(leftConfig.Forms, crossSpaceViewDetailForm("bug-detail", store.SpaceDetailRelatedView{
		ID: viewID, Name: "发版视图", Columns: []store.SpaceRelatedViewColumn{{Kind: "title"}},
		Sources: []store.SpaceDetailRelatedViewSource{
			{ID: "public", Name: "可发布", CrossSpaceFieldID: slotID, CrossSpaceFilter: &store.CrossSpaceRelatedViewFilter{All: []store.CrossSpaceRelatedViewFilter{
				publicFilter, {Any: []store.CrossSpaceRelatedViewFilter{publicFilter, privateFilter}},
			}}},
			{ID: "private", Name: "已评审", CrossSpaceFieldID: slotID, CrossSpaceFilter: &privateFilter},
		},
	}))
	rightConfig.Fields = append(rightConfig.Fields,
		store.SpaceField{ID: "ready-id", Key: "peer-ready", Name: "可发布", Kind: "boolean"},
		store.SpaceField{ID: "review-id", Key: "peer-review", Name: "内部评审", Kind: "boolean"},
	)
	rightConfig.Types[0].FieldBindings = append(rightConfig.Types[0].FieldBindings,
		store.SpaceFieldBinding{FieldID: "ready-id", DefaultValue: json.RawMessage(`true`)},
		store.SpaceFieldBinding{FieldID: "review-id", DefaultValue: json.RawMessage(`true`), ReadRoleIDs: []string{"qa"}},
	)
	project := func(name string, config store.SpaceConfiguration) store.Project {
		t.Helper()
		space, err := repo.CreateSpace(ctx, admin, name+"空间")
		must(t, err)
		release := publishAccessPolicyRelease(t, repo, admin, space.ID, config)
		item, err := repo.CreateProject(ctx, admin, store.CreateProjectInput{Name: name, SpaceID: space.ID, SpaceReleaseRevision: release.Revision})
		must(t, err)
		_, err = repo.SetProjectMember(ctx, admin, item.ID, editor.MemberID, "editor")
		must(t, err)
		return item
	}
	left, right := project("需求", leftConfig), project("交付", rightConfig)
	relation, err := repo.CreateCrossSpaceRelation(ctx, admin, left.SpaceID, store.CreateCrossSpaceRelationInput{
		Name: "发版关系", ReverseName: "归属需求",
		Source: store.CrossSpaceRelationEndpoint{SpaceID: left.SpaceID, TypeID: "bug"},
		Target: store.CrossSpaceRelationEndpoint{SpaceID: right.SpaceID, TypeID: "bug"},
	})
	must(t, err)
	relation, err = repo.AcceptCrossSpaceRelation(ctx, admin, right.SpaceID, relation.ID, relation.Revision)
	must(t, err)
	_, err = repo.ReplaceProjectCrossSpaceFieldBindings(ctx, admin, left.ID, store.ReplaceProjectCrossSpaceFieldBindingsInput{
		Bindings: []store.ProjectCrossSpaceFieldBinding{{TypeID: "bug", FieldID: slotID, RelationID: relation.ID}},
	})
	must(t, err)
	anchor, err := repo.CreateRecord(ctx, admin, left.ID, store.CreateRecordInput{TypeID: "bug", Title: "需求待发版"}, "")
	must(t, err)
	peer, err := repo.CreateRecord(ctx, admin, right.ID, store.CreateRecordInput{TypeID: "bug", Title: "待选择发布"}, "")
	must(t, err)
	counts := func() [3]int {
		t.Helper()
		var result [3]int
		must(t, db.QueryRowContext(ctx, `SELECT
			(SELECT count(*) FROM records WHERE tenant_id=$1 AND project_id=$2),
			(SELECT count(*) FROM cross_space_record_links WHERE tenant_id=$1 AND relation_id=$4),
			(SELECT count(*) FROM event_outbox WHERE tenant_id=$1 AND project_id IN ($2,$3))`,
			admin.TenantID, right.ID, left.ID, relation.ID).Scan(&result[0], &result[1], &result[2]))
		return result
	}
	candidates, err := repo.ListCrossSpaceLinkCandidates(ctx, editor, left.ID, anchor.ID,
		store.CrossSpaceCandidateQueryInput{ViewID: viewID, SourceID: "public"})
	must(t, err)
	if len(candidates.Items) != 1 || candidates.Items[0].ID != peer.ID || candidates.ViewGuard == nil {
		t.Fatalf("stored default did not qualify for the view: %+v", candidates)
	}
	_, err = repo.UpdateRecord(ctx, admin, right.ID, peer.ID, store.UpdateRecordInput{Revision: peer.Revision,
		Values: map[string]json.RawMessage{"ready-id": json.RawMessage(`false`)}})
	must(t, err)
	before := counts()
	attach := func(guard *store.CrossSpaceRelatedViewGuard) error {
		_, err := repo.CreateCrossSpaceRecordLink(ctx, editor, left.ID, anchor.ID, store.CreateCrossSpaceRecordLinkInput{
			TargetProjectID: right.ID, TargetRecordID: peer.ID, View: guard,
		})
		return err
	}
	const mismatch = "cross_space_related_view_filter_mismatch"
	requireDomainError(t, attach(candidates.ViewGuard), http.StatusConflict, mismatch)
	restricted, err := repo.ListCrossSpaceLinkCandidates(ctx, editor, left.ID, anchor.ID,
		store.CrossSpaceCandidateQueryInput{ViewID: viewID, SourceID: "private"})
	must(t, err)
	if len(restricted.Items) != 0 || restricted.ViewGuard == nil {
		t.Fatalf("a candidate became visible through a protected filter: %+v", restricted)
	}
	requireDomainError(t, attach(restricted.ViewGuard), http.StatusConflict, mismatch)
	if actual := counts(); actual != before {
		t.Fatalf("rejected edge changed records, edges or events: got %v want %v", actual, before)
	}
	_, err = repo.CreateCrossSpaceRecordLink(ctx, editor, left.ID, anchor.ID, store.CreateCrossSpaceRecordLinkInput{
		RelationID: relation.ID, TargetProjectID: right.ID, TargetRecordID: peer.ID,
	})
	must(t, err)
	create := func(sourceID, title string, values map[string]json.RawMessage) (store.Record, error) {
		t.Helper()
		options, err := repo.ListCrossSpaceRelatedViewCreateOptions(ctx, editor, left.ID, anchor.ID,
			store.CrossSpaceLinkQueryInput{ViewID: viewID, SourceID: sourceID})
		must(t, err)
		if options.Guard == nil || len(options.Items) != 1 || options.Items[0].ProjectID != right.ID {
			t.Fatalf("missing valid target option: %+v", options)
		}
		option := options.Items[0]
		return repo.CreateRecord(ctx, editor, right.ID, store.CreateRecordInput{TypeID: "bug", Title: title, Values: values,
			ExpectedConfigRevision:                  &option.ConfigRevision,
			ExpectedCrossSpaceFieldBindingsRevision: &option.CrossSpaceFieldBindingsRevision,
			CrossSpaceRelatedView:                   &store.CreateRecordCrossSpaceRelatedView{AnchorProjectID: left.ID, AnchorRecordID: anchor.ID, CrossSpaceRelatedViewGuard: *options.Guard},
		}, sourceID+"-"+title)
	}
	before = counts()
	_, err = create("public", "explicit-false", map[string]json.RawMessage{"ready-id": json.RawMessage(`false`)})
	requireDomainError(t, err, http.StatusConflict, mismatch)
	_, err = create("private", "unreadable", nil)
	requireDomainError(t, err, http.StatusConflict, mismatch)
	if actual := counts(); actual != before {
		t.Fatalf("rejected creation changed records, edges or events: got %v want %v", actual, before)
	}
	created, err := create("public", "adopted-default", nil)
	must(t, err)
	if string(created.Values["ready-id"]) != "true" || len(created.Values["review-id"]) != 0 {
		t.Fatalf("predicate did not use persisted field defaults and ACL: %+v", created)
	}
	if actual := counts(); actual != ([3]int{before[0] + 1, before[1] + 1, before[2] + 3}) {
		t.Fatalf("approved creation did not commit record, edge and events: got %v from %v", actual, before)
	}
}
