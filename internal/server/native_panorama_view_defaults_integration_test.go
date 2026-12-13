package server_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/panoramafixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestPanoramaViewDefaultsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	reader := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	first := viewFixtureLinkProject(t, repo, admin, "优先级来源一")
	second := viewFixtureLinkProject(t, repo, admin, "优先级来源二")
	_, err := repo.Definition.SetSpaceMember(ctx, definitionActorForAPITest(t, admin), first.SpaceID, reader.MemberID, "member")
	must(t, err)
	for _, project := range []definitionmodel.Project{first, second} {
		_, err := repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, reader.MemberID, "viewer")
		must(t, err)
	}
	create := func(project definitionmodel.Project, typeID, title, priority, evidence string) string {
		t.Helper()
		values := map[string]json.RawMessage{"priority": json.RawMessage(`"` + priority + `"`)}
		if evidence != "" {
			values["evidence"] = json.RawMessage(`"` + evidence + `"`)
		}
		record, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: typeID, Title: title, Values: values}, "")
		must(t, err)
		return record.ID
	}
	normal := create(first, "requirement", "A 普通", "normal", "")
	urgent := create(first, "requirement", "B 紧急", "urgent", "")
	remote := create(second, "bug", "C 紧急", "urgent", "回归通过")
	create(second, "bug", "D 未验证", "urgent", "")
	view, err := repo.Views.CreatePanoramaView(ctx, viewFixtureActor(t, admin), viewsmodel.PanoramaViewInput{
		SpaceID: first.SpaceID, Name: "可复用的筛选条件", Visibility: "shared", Sort: "title_asc",
		Sources: []viewsmodel.PanoramaViewSource{
			{ProjectID: first.ID, TypeID: "requirement"},
			{ProjectID: second.ID, TypeID: "bug", Filter: &viewsmodel.RecordQueryFilter{FieldID: "evidence", Operator: "is_set"}},
		},
		Columns: []viewsmodel.PanoramaViewColumn{
			{ID: "priority", Name: "优先级", Mappings: []viewsmodel.PanoramaViewColumnMapping{
				{ProjectID: first.ID, TypeID: "requirement", FieldID: "priority"},
				{ProjectID: second.ID, TypeID: "bug", FieldID: "priority"},
			}},
			{ID: "remote-evidence", Name: "验证意见", Mappings: []viewsmodel.PanoramaViewColumnMapping{
				{ProjectID: second.ID, TypeID: "bug", FieldID: "evidence"},
			}},
		},
	})
	must(t, err)
	query := func(input panoramafixture.ViewQueryInput) panoramafixture.ViewPage {
		t.Helper()
		page, err := repo.Panorama.QueryPanoramaView(ctx, viewFixtureSubject(t, reader), view.ID, input)
		must(t, err)
		return page
	}
	assertRows := func(page panoramafixture.ViewPage, ids ...string) {
		t.Helper()
		var actual []string
		for _, row := range page.Items {
			actual = append(actual, row.Record.ID)
		}
		if !slices.Equal(actual, ids) {
			t.Fatalf("got row IDs %v, want %v", actual, ids)
		}
	}
	initial := query(panoramafixture.ViewQueryInput{Limit: 1})
	assertRows(initial, normal)
	if initial.NextCursor == "" {
		t.Fatal("expected initial continuation without saved defaults")
	}

	detail, err := repo.Views.PanoramaView(ctx, viewFixtureActor(t, reader), view.ID)
	must(t, err)
	input := viewsmodel.PanoramaViewEditInput{Revision: detail.Revision, DefaultOperations: &viewsmodel.PanoramaViewOperations{
		Filter: &viewsmodel.RecordQueryFilter{All: []viewsmodel.RecordQueryFilter{
			{FieldID: "priority", Operator: "eq", Value: json.RawMessage(`"紧急"`)},
		}},
		GroupColumnID: "priority", SortColumnID: "priority",
	}}
	_, err = repo.Views.UpdatePanoramaView(ctx, viewFixtureActor(t, reader), view.ID, input)
	requireDomainError(t, err, http.StatusForbidden, "space_admin_required")
	input.Revision = view.Revision
	saved, err := repo.Views.UpdatePanoramaView(ctx, viewFixtureActor(t, admin), view.ID, input)
	must(t, err)
	if saved.DefaultOperations == nil || saved.DefaultOperations.SortDirection != "asc" || saved.Revision == view.Revision {
		t.Fatalf("default save did not normalize or advance revision: %+v", saved)
	}
	_, err = repo.Panorama.QueryPanoramaView(ctx, viewFixtureSubject(t, reader), view.ID, panoramafixture.ViewQueryInput{Cursor: initial.NextCursor})
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
	unchanged, err := repo.Views.UpdatePanoramaView(ctx, viewFixtureActor(t, admin), view.ID, viewsmodel.PanoramaViewEditInput{Revision: saved.Revision})
	must(t, err)
	if unchanged.Revision != saved.Revision || unchanged.DefaultOperations == nil {
		t.Fatalf("an omitted default should preserve settings without changing revision: %+v", unchanged)
	}
	detail, err = repo.Views.PanoramaView(ctx, viewFixtureActor(t, reader), view.ID)
	must(t, err)
	if detail.DefaultOperations != nil || len(detail.Sources) != 0 ||
		len(detail.Columns) != 2 || len(detail.Columns[0].Mappings) != 0 {
		t.Fatalf("reader detail exposed authoring settings: %+v", detail)
	}
	catalog, err := repo.Views.PanoramaViews(ctx, viewFixtureActor(t, reader))
	must(t, err)
	if len(catalog) != 1 || catalog[0].DefaultOperations != nil {
		t.Fatalf("catalog exposed defaults or availability: %+v", catalog)
	}
	inherited := query(panoramafixture.ViewQueryInput{Limit: 1})
	assertRows(inherited, urgent)
	if inherited.NextCursor == "" || inherited.Items[0].GroupValue == nil || *inherited.Items[0].GroupValue != "紧急" {
		t.Fatalf("inherited filter and group should take effect before pagination: %+v", inherited)
	}
	assertRows(query(panoramafixture.ViewQueryInput{Cursor: inherited.NextCursor}), remote)
	assertRows(query(panoramafixture.ViewQueryInput{Search: "C "}), remote)
	assertRows(query(panoramafixture.ViewQueryInput{SkipViewDefaults: true}), normal, urgent, remote)
	assertRows(query(panoramafixture.ViewQueryInput{Filter: &panoramafixture.RecordQueryFilter{FieldID: "priority", Operator: "eq", Value: json.RawMessage(`"普通"`)}}), normal)
	_, err = repo.Panorama.QueryPanoramaView(ctx, viewFixtureSubject(t, reader), view.ID, panoramafixture.ViewQueryInput{Cursor: inherited.NextCursor, SkipViewDefaults: true})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")

	must(t, repo.Definition.RemoveProjectMember(ctx, definitionActorForAPITest(t, admin), second.ID, reader.MemberID))
	assertRows(query(panoramafixture.ViewQueryInput{}), urgent)
	_, err = repo.Panorama.QueryPanoramaView(ctx, viewFixtureSubject(t, reader), view.ID, panoramafixture.ViewQueryInput{Cursor: inherited.NextCursor})
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
	input = viewsmodel.PanoramaViewEditInput{Revision: saved.Revision, DefaultOperations: &viewsmodel.PanoramaViewOperations{Filter: &viewsmodel.RecordQueryFilter{
		FieldID: "remote-evidence", Operator: "contains", Value: json.RawMessage(`"回归"`),
	}}}
	saved, err = repo.Views.UpdatePanoramaView(ctx, viewFixtureActor(t, admin), view.ID, input)
	must(t, err)
	detail, err = repo.Views.PanoramaView(ctx, viewFixtureActor(t, reader), view.ID)
	must(t, err)
	if detail.DefaultOperations != nil || len(detail.Columns) != 1 {
		t.Fatalf("unavailable default or its column appeared in the response: %+v", detail)
	}
	assertRows(query(panoramafixture.ViewQueryInput{}), normal, urgent)
	assertRows(query(panoramafixture.ViewQueryInput{SkipViewDefaults: true}), normal, urgent)
	ownerQuery, err := repo.Panorama.QueryPanoramaView(ctx, viewFixtureSubject(t, admin), view.ID, panoramafixture.ViewQueryInput{})
	must(t, err)
	assertRows(ownerQuery, remote)

	columns := saved.Columns[:1]
	input = viewsmodel.PanoramaViewEditInput{Revision: saved.Revision, Columns: &columns, DefaultOperations: saved.DefaultOperations}
	_, err = repo.Views.UpdatePanoramaView(ctx, viewFixtureActor(t, admin), view.ID, input)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_panorama_view_defaults")
	input.DefaultOperations = &viewsmodel.PanoramaViewOperations{}
	cleared, err := repo.Views.UpdatePanoramaView(ctx, viewFixtureActor(t, admin), view.ID, input)
	must(t, err)
	if cleared.DefaultOperations != nil {
		t.Fatalf("empty object did not clear defaults: %+v", cleared)
	}
	assertRows(query(panoramafixture.ViewQueryInput{}), normal, urgent)
	_, err = repo.Panorama.QueryPanoramaView(ctx, viewFixtureSubject(t, reader), view.ID, panoramafixture.ViewQueryInput{Cursor: inherited.NextCursor})
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
}
