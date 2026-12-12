package api_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/contracts/viewscontract"
	domainworkitem "ones.local/backend/internal/domain/workitem"
	"ones.local/backend/internal/tools/testworld"
)

func TestAuthorizationSavedViewProtectedSettingsHTTPNoninterferenceOnPostgres(t *testing.T) {
	world := newAuthzWorkItemWorld(t)
	const beforeValue, afterValue = "internal milestone memo", "internal escalation memo"
	const protectedField, visibleField = "notes-world", "rank-world"
	projectPath := "/open/v1/projects/" + world.project.ID
	row := world.ticket("Shared work item", beforeValue, "7", false)
	rowPath := projectPath + "/records/" + row.ID
	editorRow := configurationHTTPDecode[domainworkitem.WorkItemSnapshot](world.http, http.MethodGet, rowPath, world.reader, nil, http.StatusOK)
	if editorRow.Values[protectedField] != nil || string(editorRow.Values[visibleField]) != "7" {
		t.Fatalf("fixture does not restrict the note independently of the visible row: %+v", editorRow.Values)
	}

	view := configurationHTTPDecode[struct {
		ID      string                           `json:"id"`
		Filter  *viewscontract.RecordQueryFilter `json:"filter"`
		Columns *[]string                        `json:"columns"`
	}](world.http, http.MethodPost, projectPath+"/views", world.owner, viewscontract.ViewInput{
		Name: "Shared launch review", Visibility: "shared", TypeID: "ticket-world", Mode: "list", CriteriaAudience: "project_administrators",
		Columns: &[]string{visibleField, protectedField},
		Filter:  &viewscontract.RecordQueryFilter{FieldID: protectedField, Operator: "contains", Value: authzWorldResult(json.Marshal(beforeValue)).require(t)},
		Access: &viewscontract.ViewAccessSettings{Mode: "project", Grants: []viewscontract.ViewAccessGrant{
			{MemberID: world.editor.MemberID, Role: "collaborator"},
		}},
	}, http.StatusCreated)
	detailPath := projectPath + "/views/" + view.ID
	assertOwner := func(value string) {
		t.Helper()
		current := configurationHTTPDecode[struct {
			ID      string                           `json:"id"`
			Filter  *viewscontract.RecordQueryFilter `json:"filter"`
			Columns *[]string                        `json:"columns"`
		}](world.http, http.MethodGet, detailPath, world.owner, nil, http.StatusOK)
		want := authzWorldResult(json.Marshal(value)).require(t)
		if current.Filter == nil || current.Filter.FieldID != protectedField ||
			!bytes.Equal(current.Filter.Value, want) || current.Columns == nil || !slices.Equal(*current.Columns, []string{visibleField, protectedField}) {
			t.Fatalf("owner control did not read the fixed-revision original settings: %+v", current)
		}
	}
	assertOwner(beforeValue)

	cases := []struct {
		name, auth, path string
	}{
		{"collaborator detail", world.reader, detailPath},
		{"collaborator list", world.reader, projectPath + "/views"},
		{"member detail", world.readOnly, detailPath},
		{"member list", world.readOnly, projectPath + "/views"},
	}
	before := make([][]testworld.Response, len(cases))
	for i, entry := range cases {
		before[i] = captureAuthzWorld(t, entry.name+" baseline", world.get(entry.auth, entry.path), http.StatusOK, 1)
	}

	// Only the protected criterion changes. The view ID, revision, grants,
	// selected columns, public settings, records and project schema stay fixed.
	updated := authzWorldResult(world.db.ExecContext(world.ctx, `UPDATE project_views
		SET settings=jsonb_set(settings,'{filter,value}',to_jsonb($4::text))
		WHERE (tenant_id,project_id,id)=($1,$2,$3)`, world.admin.TenantID, world.project.ID, view.ID, afterValue)).require(t)
	if affected := authzWorldResult(updated.RowsAffected()).require(t); affected != 1 {
		t.Fatalf("fixture updated %d views, want one", affected)
	}
	assertOwner(afterValue)

	confirmObserver := func(label string) {
		t.Helper()
		for i, entry := range cases {
			actual := captureAuthzWorld(t, entry.name+" "+label, world.get(entry.auth, entry.path), http.StatusOK, 1)
			if err := testworld.Equal(before[i], actual); err != nil {
				t.Errorf("%s changed when only protected settings changed: %v", entry.name, err)
			}
			raw := actual[0].Body
			if bytes.Contains(raw, []byte(protectedField)) || bytes.Contains(raw, []byte(afterValue)) || !bytes.Contains(raw, []byte(visibleField)) {
				t.Errorf("%s did not project protected settings independently of the visible column: %s", entry.name, raw)
			}
		}
	}
	confirmObserver("after private change")

	updated = authzWorldResult(world.db.ExecContext(world.ctx, `UPDATE project_views
		SET settings=jsonb_set(settings-'filter','{columns}',jsonb_build_array($4::text))
		WHERE (tenant_id,project_id,id)=($1,$2,$3)`, world.admin.TenantID, world.project.ID, view.ID, visibleField)).require(t)
	if affected := authzWorldResult(updated.RowsAffected()).require(t); affected != 1 {
		t.Fatalf("fixture updated %d views, want one", affected)
	}
	current := configurationHTTPDecode[struct {
		ID      string                           `json:"id"`
		Filter  *viewscontract.RecordQueryFilter `json:"filter"`
		Columns *[]string                        `json:"columns"`
	}](world.http, http.MethodGet, detailPath, world.owner, nil, http.StatusOK)
	if current.Filter != nil || current.Columns == nil || !slices.Equal(*current.Columns, []string{visibleField}) {
		t.Fatalf("owner control did not read the same view with only visible settings: %+v", current)
	}
	confirmObserver("without private settings")
}
