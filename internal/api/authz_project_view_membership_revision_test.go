package api_test

import (
	"bytes"
	"net/http"
	"testing"

	queryworkitem "ones.local/backend/internal/app/query/workitem"
	"ones.local/backend/internal/contracts/viewscontract"
	"ones.local/backend/internal/tools/testworld"
)

func TestAuthorizationFixedViewMembershipScopedRemovalOnPostgres(t *testing.T) {
	world := newAuthzWorkItemWorld(t)
	visible := world.ticket("A visible member", "initial note", "1", false)
	hidden := world.ticket("A protected member", "unreadable note", "2", true)
	unselected := world.ticket("A visible row outside the fixed set", "not selected", "3", false)
	projectPath := "/open/v1/projects/" + world.project.ID
	collection := projectPath + "/views"
	adminView := configurationHTTPDecode[viewscontract.ProjectViewSettings](world.http, http.MethodPost, collection, world.owner, viewscontract.ViewInput{
		Name: "Fixed view collaboration", Visibility: "shared", Scope: "fixed", TypeID: "ticket-world", Mode: "list",
		RecordIDs: &[]string{visible.ID}, Access: &viewscontract.ViewAccessSettings{
			Mode: "project", Grants: []viewscontract.ViewAccessGrant{{MemberID: world.editor.MemberID, Role: "collaborator"}},
		},
	}, http.StatusCreated)
	path := collection + "/" + adminView.ID
	membershipPath := path + "/fixed-membership"
	editorView := func() viewscontract.ProjectViewSettings {
		t.Helper()
		return configurationHTTPDecode[viewscontract.ProjectViewSettings](world.http, http.MethodGet, path, world.reader, nil, http.StatusOK)
	}
	before := editorView()
	if !adminView.CanAddFixedMembers || !viewscontract.ValidProjectViewMembershipRevision(adminView.MembershipRevision) ||
		!before.CanEdit || before.CanAddFixedMembers || !viewscontract.ValidProjectViewMembershipRevision(before.MembershipRevision) ||
		before.MembershipRevision == adminView.MembershipRevision {
		t.Fatalf("incorrect fixed-view command capabilities: admin=%+v editor=%+v", adminView, before)
	}
	addAttempt := viewscontract.FixedViewMembershipInput{Revision: before.MembershipRevision, AddRecordIDs: []string{visible.ID}}
	addDenied := func() []testworld.Response {
		t.Helper()
		query := world.query(http.MethodPatch, world.reader, "", func(string) (string, any) {
			return membershipPath, addAttempt
		})
		denial := captureAuthzWorld(t, "add denied before lookup", query, http.StatusForbidden, 1)
		if !bytes.Contains(denial[0].Body, []byte(`"fixed_view_add_authority_required"`)) {
			t.Fatalf("view add did not fail before checking existing occupancy: %s", denial[0].Body)
		}
		return denial
	}
	noHidden := addDenied()
	updateAdmin := func(id string, add bool) {
		t.Helper()
		input := viewscontract.FixedViewMembershipInput{Revision: adminView.MembershipRevision}
		if add {
			input.AddRecordIDs = []string{id}
		} else {
			input.RemoveRecordIDs = []string{id}
		}
		updated := configurationHTTPDecode[viewscontract.ProjectViewSettings](world.http, http.MethodPatch, membershipPath, world.owner, input, http.StatusOK)
		if updated.MembershipRevision == adminView.MembershipRevision {
			t.Fatal("an authorized edge change did not rotate the administrator's proof")
		}
		adminView = updated
	}
	updateAdmin(hidden.ID, true)
	after := editorView()
	if after.MembershipRevision != before.MembershipRevision {
		t.Fatal("a hidden member changed the collaborator's visible proof")
	}
	updateAdmin(hidden.ID, false)
	updateAdmin(hidden.ID, true)
	if hiddenABA := editorView(); hiddenABA.MembershipRevision != before.MembershipRevision {
		t.Fatal("removing and re-adding a hidden edge changed the collaborator's proof")
	}
	// This visible endpoint was never selected. Its no-op removal exercises the
	// original proof without changing the set before the visible ABA control.
	noOp := viewscontract.FixedViewMembershipInput{Revision: before.MembershipRevision, RemoveRecordIDs: []string{unselected.ID}}
	unchanged := configurationHTTPDecode[viewscontract.ProjectViewSettings](world.http, http.MethodPatch, membershipPath, world.reader, noOp, http.StatusOK)
	if unchanged.MembershipRevision != before.MembershipRevision {
		t.Fatal("a no-op visible removal changed the current membership proof")
	}
	if err := testworld.Equal(noHidden, addDenied()); err != nil {
		t.Fatalf("hidden membership changed the early add denial: %v", err)
	}
	hiddenRemoval := viewscontract.FixedViewMembershipInput{Revision: before.MembershipRevision, RemoveRecordIDs: []string{hidden.ID}}
	world.http.request(http.MethodPatch, membershipPath, world.reader, hiddenRemoval, http.StatusBadRequest)
	remove := viewscontract.FixedViewMembershipInput{Revision: before.MembershipRevision, RemoveRecordIDs: []string{visible.ID}}
	updateAdmin(visible.ID, false)
	updateAdmin(visible.ID, true)
	visibleABA := editorView()
	if !viewscontract.ValidProjectViewMembershipRevision(visibleABA.MembershipRevision) || visibleABA.MembershipRevision == before.MembershipRevision {
		t.Fatal("removing and re-adding the same visible edge reused the obsolete removal proof")
	}
	stale := world.http.request(http.MethodPatch, membershipPath, world.reader, remove, http.StatusConflict)
	if !bytes.Contains(stale, []byte(`"stale_view_revision"`)) {
		t.Fatalf("pre-ABA removal did not fail on its stale proof: %s", stale)
	}
	remove.Revision = visibleABA.MembershipRevision
	saved := configurationHTTPDecode[viewscontract.ProjectViewSettings](world.http, http.MethodPatch, membershipPath, world.reader, remove, http.StatusOK)
	if saved.MembershipRevision == visibleABA.MembershipRevision || !viewscontract.ValidProjectViewMembershipRevision(saved.MembershipRevision) {
		t.Fatal("a visible removal did not rotate the collaborator proof")
	}
	world.http.request(http.MethodPatch, membershipPath, world.reader, remove, http.StatusConflict)
	public := configurationHTTPDecode[queryworkitem.RecordQueryPage](world.http, http.MethodPost, projectPath+"/records:query",
		world.reader, queryworkitem.RecordQueryInput{ViewID: adminView.ID}, http.StatusOK)
	owner := configurationHTTPDecode[queryworkitem.RecordQueryPage](world.http, http.MethodPost, projectPath+"/records:query",
		world.owner, queryworkitem.RecordQueryInput{ViewID: adminView.ID}, http.StatusOK)
	if len(public.Items) != 0 || len(owner.Items) != 1 || owner.Items[0].ID != hidden.ID {
		t.Fatalf("ordinary removal changed protected membership: editor=%+v admin=%+v", public.Items, owner.Items)
	}
}
