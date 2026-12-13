package server_test

import (
	"bytes"
	"net/http"
	"testing"

	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
)

func TestAuthorizationFixedViewMembershipScopedRemovalOnPostgres(t *testing.T) {
	world := newAuthzWorkItemWorld(t)
	visible := world.ticket("A visible member", "initial note", "1", false)
	hidden := world.ticket("A protected member", "unreadable note", "2", true)
	unselected := world.ticket("A visible row outside the fixed set", "not selected", "3", false)
	projectPath := "/open/v1/projects/" + world.project.ID
	collection := projectPath + "/views"
	adminView := configurationHTTPDecode[viewsmodel.ProjectViewSettings](world.http, http.MethodPost, collection, world.owner, viewsmodel.ViewInput{
		Name: "Fixed view collaboration", Visibility: "shared", Scope: "fixed", TypeID: "ticket-world", Mode: "list",
		RecordIDs: &[]string{visible.ID}, Access: &viewsmodel.ViewAccessSettings{
			Mode: "project", Grants: []viewsmodel.ViewAccessGrant{{MemberID: world.editor.MemberID, Role: "collaborator"}},
		},
	}, http.StatusCreated)
	path := collection + "/" + adminView.ID
	membershipPath := path + "/fixed-membership"
	editorView := func() viewsmodel.ProjectViewSettings {
		t.Helper()
		return configurationHTTPDecode[viewsmodel.ProjectViewSettings](world.http, http.MethodGet, path, world.reader, nil, http.StatusOK)
	}
	before := editorView()
	if !adminView.CanAddFixedMembers || !viewsmodel.ValidProjectViewMembershipRevision(adminView.MembershipRevision) ||
		!before.CanEdit || before.CanAddFixedMembers || !viewsmodel.ValidProjectViewMembershipRevision(before.MembershipRevision) ||
		before.MembershipRevision == adminView.MembershipRevision {
		t.Fatalf("incorrect fixed-view command capabilities: admin=%+v editor=%+v", adminView, before)
	}
	addAttempt := viewsmodel.FixedViewMembershipInput{Revision: before.MembershipRevision, AddRecordIDs: []string{visible.ID}}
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
		input := viewsmodel.FixedViewMembershipInput{Revision: adminView.MembershipRevision}
		if add {
			input.AddRecordIDs = []string{id}
		} else {
			input.RemoveRecordIDs = []string{id}
		}
		updated := configurationHTTPDecode[viewsmodel.ProjectViewSettings](world.http, http.MethodPatch, membershipPath, world.owner, input, http.StatusOK)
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
	noOp := viewsmodel.FixedViewMembershipInput{Revision: before.MembershipRevision, RemoveRecordIDs: []string{unselected.ID}}
	unchanged := configurationHTTPDecode[viewsmodel.ProjectViewSettings](world.http, http.MethodPatch, membershipPath, world.reader, noOp, http.StatusOK)
	if unchanged.MembershipRevision != before.MembershipRevision {
		t.Fatal("a no-op visible removal changed the current membership proof")
	}
	if err := testworld.Equal(noHidden, addDenied()); err != nil {
		t.Fatalf("hidden membership changed the early add denial: %v", err)
	}
	hiddenRemoval := viewsmodel.FixedViewMembershipInput{Revision: before.MembershipRevision, RemoveRecordIDs: []string{hidden.ID}}
	world.http.request(http.MethodPatch, membershipPath, world.reader, hiddenRemoval, http.StatusBadRequest)
	remove := viewsmodel.FixedViewMembershipInput{Revision: before.MembershipRevision, RemoveRecordIDs: []string{visible.ID}}
	updateAdmin(visible.ID, false)
	updateAdmin(visible.ID, true)
	visibleABA := editorView()
	if !viewsmodel.ValidProjectViewMembershipRevision(visibleABA.MembershipRevision) || visibleABA.MembershipRevision == before.MembershipRevision {
		t.Fatal("removing and re-adding the same visible edge reused the obsolete removal proof")
	}
	stale := world.http.request(http.MethodPatch, membershipPath, world.reader, remove, http.StatusConflict)
	if !bytes.Contains(stale, []byte(`"stale_view_revision"`)) {
		t.Fatalf("pre-ABA removal did not fail on its stale proof: %s", stale)
	}
	remove.Revision = visibleABA.MembershipRevision
	saved := configurationHTTPDecode[viewsmodel.ProjectViewSettings](world.http, http.MethodPatch, membershipPath, world.reader, remove, http.StatusOK)
	if saved.MembershipRevision == visibleABA.MembershipRevision || !viewsmodel.ValidProjectViewMembershipRevision(saved.MembershipRevision) {
		t.Fatal("a visible removal did not rotate the collaborator proof")
	}
	world.http.request(http.MethodPatch, membershipPath, world.reader, remove, http.StatusConflict)
	public := configurationHTTPDecode[workitemquery.RecordQueryPage](world.http, http.MethodPost, projectPath+"/records:query",
		world.reader, workitemquery.RecordQueryInput{ViewID: adminView.ID}, http.StatusOK)
	owner := configurationHTTPDecode[workitemquery.RecordQueryPage](world.http, http.MethodPost, projectPath+"/records:query",
		world.owner, workitemquery.RecordQueryInput{ViewID: adminView.ID}, http.StatusOK)
	if len(public.Items) != 0 || len(owner.Items) != 1 || owner.Items[0].ID != hidden.ID {
		t.Fatalf("ordinary removal changed protected membership: editor=%+v admin=%+v", public.Items, owner.Items)
	}
}
