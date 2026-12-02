package store_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
)

func TestPanoramaViewDefaultsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	reader := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	first := createLinkTestProject(t, repo, admin, "优先级来源一")
	second := createLinkTestProject(t, repo, admin, "优先级来源二")
	_, err := repo.SetSpaceMember(ctx, admin, first.SpaceID, reader.MemberID, "member")
	must(t, err)
	for _, project := range []store.Project{first, second} {
		_, err := repo.SetProjectMember(ctx, admin, project.ID, reader.MemberID, "viewer")
		must(t, err)
	}
	create := func(project store.Project, typeID, title, priority, evidence string) string {
		t.Helper()
		values := map[string]json.RawMessage{"priority": json.RawMessage(`"` + priority + `"`)}
		if evidence != "" {
			values["evidence"] = json.RawMessage(`"` + evidence + `"`)
		}
		record, err := repo.CreateRecord(ctx, admin, project.ID, store.CreateRecordInput{TypeID: typeID, Title: title, Values: values}, "")
		must(t, err)
		return record.ID
	}
	normal := create(first, "requirement", "A 普通", "normal", "")
	urgent := create(first, "requirement", "B 紧急", "urgent", "")
	remote := create(second, "bug", "C 紧急", "urgent", "回归通过")
	create(second, "bug", "D 未验证", "urgent", "")
	view, err := repo.CreatePanoramaView(ctx, admin, store.PanoramaViewInput{
		SpaceID: first.SpaceID, Name: "可复用的筛选条件", Visibility: "shared", Sort: "title_asc",
		Sources: []store.PanoramaViewSource{
			{ProjectID: first.ID, TypeID: "requirement"},
			{ProjectID: second.ID, TypeID: "bug", Filter: &store.RecordQueryFilter{FieldID: "evidence", Operator: "is_set"}},
		},
		Columns: []store.PanoramaViewColumn{
			{ID: "priority", Name: "优先级", Mappings: []store.PanoramaViewColumnMapping{
				{ProjectID: first.ID, TypeID: "requirement", FieldID: "priority"},
				{ProjectID: second.ID, TypeID: "bug", FieldID: "priority"},
			}},
			{ID: "remote-evidence", Name: "验证意见", Mappings: []store.PanoramaViewColumnMapping{
				{ProjectID: second.ID, TypeID: "bug", FieldID: "evidence"},
			}},
		},
	})
	must(t, err)
	query := func(input store.PanoramaViewQueryInput) store.PanoramaViewPage {
		t.Helper()
		page, err := repo.QueryPanoramaView(ctx, reader, view.ID, input)
		must(t, err)
		return page
	}
	assertRows := func(page store.PanoramaViewPage, ids ...string) {
		t.Helper()
		var actual []string
		for _, row := range page.Items {
			actual = append(actual, row.Record.ID)
		}
		if !slices.Equal(actual, ids) {
			t.Fatalf("got row IDs %v, want %v", actual, ids)
		}
	}
	initial := query(store.PanoramaViewQueryInput{Limit: 1})
	assertRows(initial, normal)
	if initial.NextCursor == "" {
		t.Fatal("expected initial continuation without saved defaults")
	}

	detail, err := repo.PanoramaView(ctx, reader, view.ID)
	must(t, err)
	input := store.PanoramaViewEditInput{Revision: detail.Revision, DefaultOperations: &store.PanoramaViewOperations{
		Filter: &store.RecordQueryFilter{All: []store.RecordQueryFilter{
			{FieldID: "priority", Operator: "eq", Value: json.RawMessage(`"紧急"`)},
		}},
		GroupColumnID: "priority", SortColumnID: "priority",
	}}
	_, err = repo.UpdatePanoramaView(ctx, reader, view.ID, input)
	requireDomainError(t, err, http.StatusForbidden, "space_admin_required")
	input.Revision = view.Revision
	saved, err := repo.UpdatePanoramaView(ctx, admin, view.ID, input)
	must(t, err)
	if saved.DefaultOperations == nil || saved.DefaultOperations.SortDirection != "asc" || saved.Revision == view.Revision {
		t.Fatalf("default save did not normalize or advance revision: %+v", saved)
	}
	_, err = repo.QueryPanoramaView(ctx, reader, view.ID, store.PanoramaViewQueryInput{Cursor: initial.NextCursor})
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
	unchanged, err := repo.UpdatePanoramaView(ctx, admin, view.ID, store.PanoramaViewEditInput{Revision: saved.Revision})
	must(t, err)
	if unchanged.Revision != saved.Revision || unchanged.DefaultOperations == nil {
		t.Fatalf("an omitted default should preserve settings without changing revision: %+v", unchanged)
	}
	detail, err = repo.PanoramaView(ctx, reader, view.ID)
	must(t, err)
	if detail.DefaultOperations != nil || len(detail.Sources) != 0 ||
		len(detail.Columns) != 2 || len(detail.Columns[0].Mappings) != 0 {
		t.Fatalf("reader detail exposed authoring settings: %+v", detail)
	}
	catalog, err := repo.PanoramaViews(ctx, reader)
	must(t, err)
	if len(catalog) != 1 || catalog[0].DefaultOperations != nil {
		t.Fatalf("catalog exposed defaults or availability: %+v", catalog)
	}
	inherited := query(store.PanoramaViewQueryInput{Limit: 1})
	assertRows(inherited, urgent)
	if inherited.NextCursor == "" || inherited.Items[0].GroupValue == nil || *inherited.Items[0].GroupValue != "紧急" {
		t.Fatalf("inherited filter and group should take effect before pagination: %+v", inherited)
	}
	assertRows(query(store.PanoramaViewQueryInput{Cursor: inherited.NextCursor}), remote)
	assertRows(query(store.PanoramaViewQueryInput{Search: "C "}), remote)
	assertRows(query(store.PanoramaViewQueryInput{SkipViewDefaults: true}), normal, urgent, remote)
	assertRows(query(store.PanoramaViewQueryInput{Filter: &store.RecordQueryFilter{FieldID: "priority", Operator: "eq", Value: json.RawMessage(`"普通"`)}}), normal)
	_, err = repo.QueryPanoramaView(ctx, reader, view.ID, store.PanoramaViewQueryInput{Cursor: inherited.NextCursor, SkipViewDefaults: true})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")

	must(t, repo.RemoveProjectMember(ctx, admin, second.ID, reader.MemberID))
	assertRows(query(store.PanoramaViewQueryInput{}), urgent)
	_, err = repo.QueryPanoramaView(ctx, reader, view.ID, store.PanoramaViewQueryInput{Cursor: inherited.NextCursor})
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
	input = store.PanoramaViewEditInput{Revision: saved.Revision, DefaultOperations: &store.PanoramaViewOperations{Filter: &store.RecordQueryFilter{
		FieldID: "remote-evidence", Operator: "contains", Value: json.RawMessage(`"回归"`),
	}}}
	saved, err = repo.UpdatePanoramaView(ctx, admin, view.ID, input)
	must(t, err)
	detail, err = repo.PanoramaView(ctx, reader, view.ID)
	must(t, err)
	if detail.DefaultOperations != nil || len(detail.Columns) != 1 {
		t.Fatalf("unavailable default or its column appeared in the response: %+v", detail)
	}
	assertRows(query(store.PanoramaViewQueryInput{}), normal, urgent)
	assertRows(query(store.PanoramaViewQueryInput{SkipViewDefaults: true}), normal, urgent)
	ownerQuery, err := repo.QueryPanoramaView(ctx, admin, view.ID, store.PanoramaViewQueryInput{})
	must(t, err)
	assertRows(ownerQuery, remote)

	columns := saved.Columns[:1]
	input = store.PanoramaViewEditInput{Revision: saved.Revision, Columns: &columns, DefaultOperations: saved.DefaultOperations}
	_, err = repo.UpdatePanoramaView(ctx, admin, view.ID, input)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_panorama_view_defaults")
	input.DefaultOperations = &store.PanoramaViewOperations{}
	cleared, err := repo.UpdatePanoramaView(ctx, admin, view.ID, input)
	must(t, err)
	if cleared.DefaultOperations != nil {
		t.Fatalf("empty object did not clear defaults: %+v", cleared)
	}
	assertRows(query(store.PanoramaViewQueryInput{}), normal, urgent)
	_, err = repo.QueryPanoramaView(ctx, reader, view.ID, store.PanoramaViewQueryInput{Cursor: inherited.NextCursor})
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
}
