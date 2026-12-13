package server_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestRecordNodeScopedRevisionABAAndRollbackOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: owner.TenantID, MemberID: "zhou"}
	other := testworld.Actor{TenantID: owner.TenantID, MemberID: "chen"}
	must(t, world.BootstrapTenantAdmin(ctx, owner.TenantID, owner.MemberID))
	private, err := world.Identity.CreateTenantPermissionGroup(ctx, identityTestSubject(t, owner), owner.RequestID, identitybiz.CreateTenantPermissionGroupInput{
		Name: "Private node form readers", MemberIDs: []string{owner.MemberID},
	})
	must(t, err)
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, owner), "Scoped node revision")
	must(t, err)
	definition := projectfixture.NodeFlowDefinition()
	definition.Workflows[0].NodeFlow.Nodes[0].AssigneeMode = workitemmodel.NodeAssigneeModeDirect
	definition.Workflows[0].NodeFlow.Nodes[0].RoleIDs = nil
	definition.Workflows[0].NodeFlow.Nodes[0].Completion = "all"
	const privateField = "private-intake-note"
	definition.Fields = append(definition.Fields, configmodel.ProjectField{ID: privateField, Key: privateField, Name: "Private intake note", Kind: "text"})
	definition.Types[0].FieldBindings = append(definition.Types[0].FieldBindings,
		configmodel.ProjectFieldBinding{FieldID: privateField, ReadGroupIDs: []string{private.ID}})
	definition.Forms[0].Fields = append(definition.Forms[0].Fields, configmodel.ProjectFormField{FieldID: privateField})
	release := publishAPITestTemplate(t, world, owner, space.ID, definition)
	project, err := createAPITestProjectFromTemplate(t, ctx, world, owner, configmodel.CreateProjectInput{Name: "Scoped revision test", SpaceID: space.ID}, release)
	must(t, err)
	for _, member := range []testworld.Actor{editor, other} {
		_, err := world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), project.ID, member.MemberID, "editor")
		must(t, err)
	}
	row, err := createAPITestRecord(t, world.WorkItems, ctx, owner, project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "delivery", Title: "Node revision subject",
		Values:          map[string]json.RawMessage{"extended": json.RawMessage("false")},
		RoleAssignments: map[string][]string{"lead": {owner.MemberID}, "developer": {other.MemberID}, "qa": {other.MemberID}},
	}, "")
	must(t, err)
	read := func(actor testworld.Actor) configmodel.RecordNode {
		t.Helper()
		flow, err := world.Nodes.RecordNodeFlow(ctx, workItemActorForAPITest(t, actor), project.ID, row.ID)
		must(t, err)
		return requireNodeState(t, flow, "intake", "active")
	}
	replaceRoster := func(revision workitemmodel.RecordNodeRevision, members ...string) error {
		t.Helper()
		_, err := world.WorkItems.SetRecordNodeAssignees(ctx, workItemActorForAPITest(t, owner), project.ID, row.ID, "intake",
			workitemmodel.SetRecordNodeAssigneesInput{Revision: revision, MemberIDs: members})
		return err
	}
	changeField := func(fieldID, value string) {
		t.Helper()
		current, err := world.WorkItems.Record(ctx, workItemActorForAPITest(t, owner), project.ID, row.ID)
		must(t, err)
		_, err = updateAPITestRecord(t, world.WorkItems, ctx, owner, project.ID, row.ID, workitemtx.UpdateRecordTxInput{
			Revision: current.Revision, Values: map[string]json.RawMessage{fieldID: json.RawMessage(value)},
		})
		must(t, err)
	}
	vote := func(actor testworld.Actor, revision workitemmodel.RecordNodeRevision, values map[string]json.RawMessage) error {
		t.Helper()
		_, err := world.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, actor), project.ID, row.ID, "intake", workitemmodel.RecordNodeActionInput{
			Revision: revision, Attempt: 1, Action: "confirm", Values: values,
		})
		return err
	}
	must(t, replaceRoster(read(owner).AssigneeRevision, owner.MemberID, editor.MemberID))
	editorOriginal, ownerOriginal := read(editor), read(owner)
	if !editorOriginal.ActionRevision.Valid() || !ownerOriginal.ActionRevision.Valid() ||
		!ownerOriginal.AssigneeRevision.Valid() || editorOriginal.ActionRevision == ownerOriginal.ActionRevision ||
		ownerOriginal.ActionRevision == ownerOriginal.AssigneeRevision {
		t.Fatalf("expected distinct admitted revisions for the member and operation: owner=%+v editor=%+v", ownerOriginal, editorOriginal)
	}
	requireDomainError(t, vote(editor, ownerOriginal.ActionRevision, nil), http.StatusConflict, "stale_revision")
	requireDomainError(t, vote(owner, ownerOriginal.AssigneeRevision, nil), http.StatusConflict, "stale_revision")
	requireDomainError(t, replaceRoster(ownerOriginal.ActionRevision, owner.MemberID, editor.MemberID),
		http.StatusConflict, "stale_revision")

	changeField(privateField, `"authorized private input"`)
	if got := read(editor); got.ActionRevision != editorOriginal.ActionRevision {
		t.Fatal("a protected pinned form field changed an unreadable coordinate")
	}
	if got := read(owner); got.ActionRevision == ownerOriginal.ActionRevision || got.AssigneeRevision != ownerOriginal.AssigneeRevision {
		t.Fatal("the form edit failed to advance its admitted action coordinate or invalidated a roster edit")
	}
	changeField("extended", "true")
	changeField("extended", "false")
	requireDomainError(t, vote(editor, editorOriginal.ActionRevision, nil), http.StatusConflict, "stale_revision")

	stableAction := read(editor).ActionRevision
	oldRoster := read(owner).AssigneeRevision
	must(t, replaceRoster(oldRoster, owner.MemberID, editor.MemberID, other.MemberID))
	must(t, replaceRoster(read(owner).AssigneeRevision, owner.MemberID, editor.MemberID))
	requireDomainError(t, replaceRoster(oldRoster, owner.MemberID, editor.MemberID), http.StatusConflict, "stale_revision")
	if got := read(editor).ActionRevision; got != stableAction {
		t.Fatal("a roster-only ABA touched an unchanged attempt projection")
	}

	beforeFailure, beforeOwner := read(editor), read(owner)
	_, err = db.ExecContext(ctx, `ALTER TABLE audit_events ADD CONSTRAINT test_abort_scoped_node_vote
		CHECK (event_type <> 'work_item.node_confirmed') NOT VALID`)
	must(t, err)
	if err := vote(editor, beforeFailure.ActionRevision, nil); err == nil {
		t.Fatal("expected durable event failure to roll back the recorded vote")
	}
	_, err = db.ExecContext(ctx, `ALTER TABLE audit_events DROP CONSTRAINT test_abort_scoped_node_vote`)
	must(t, err)
	if got := read(editor); got.ActionRevision != beforeFailure.ActionRevision || len(got.ConfirmedMemberIDs) != 0 {
		t.Fatalf("failed action persisted a vote or advanced the attempt stamp: %+v", got)
	}
	must(t, vote(editor, beforeFailure.ActionRevision, nil))
	if got := read(owner).ActionRevision; got == beforeOwner.ActionRevision {
		t.Fatal("a visible new vote did not advance the shared action stamp")
	}
	closing := map[string]json.RawMessage{"extended": json.RawMessage("false")}
	requireDomainError(t, vote(owner, beforeOwner.ActionRevision, closing), http.StatusConflict, "stale_revision")
	must(t, vote(owner, read(owner).ActionRevision, closing))
}

func TestRecordNodeScopedOpinionABAOnPostgres(t *testing.T) {
	ctx := t.Context()
	world := projectfixture.New(pgfixture.Open(t, ctx))
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	first := testworld.Actor{TenantID: owner.TenantID, MemberID: "zhou"}
	second := testworld.Actor{TenantID: owner.TenantID, MemberID: "chen"}
	project, err := createAPITestProjectInOwnSpace(t, world, owner, configmodel.CreateProjectInput{Name: "Actor-bound review opinion"})
	must(t, err)
	_, err = publishAPITestDefinition(ctx, world.Definition, definitionActorForAPITest(t, owner), project.ID, projectfixture.ReviewConclusionDefinition())
	must(t, err)
	for _, member := range []testworld.Actor{first, second} {
		_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), project.ID, member.MemberID, "editor")
		must(t, err)
	}
	item, err := createAPITestRecord(t, world.WorkItems, ctx, owner, project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "delivery", Title: "Scoped review opinion",
		RoleAssignments: map[string][]string{"lead": {owner.MemberID}, "qa": {first.MemberID, second.MemberID}},
	}, "")
	must(t, err)
	intake, err := world.Nodes.RecordNodeFlow(ctx, workItemActorForAPITest(t, owner), project.ID, item.ID)
	must(t, err)
	_, err = world.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, owner), project.ID, item.ID, "intake", workitemmodel.RecordNodeActionInput{
		Revision: requireNodeState(t, intake, "intake", "active").ActionRevision, Attempt: 1, Action: "confirm",
		Values: map[string]json.RawMessage{"extended": json.RawMessage("true")},
	})
	must(t, err)
	read := func(actor testworld.Actor) configmodel.RecordNode {
		t.Helper()
		flow, err := world.Nodes.RecordNodeFlow(ctx, workItemActorForAPITest(t, actor), project.ID, item.ID)
		must(t, err)
		return requireNodeState(t, flow, "verify", "active")
	}
	opine := func(actor testworld.Actor, revision workitemmodel.RecordNodeRevision, comment string) error {
		t.Helper()
		_, err := world.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, actor), project.ID, item.ID, "verify", workitemmodel.RecordNodeActionInput{
			Revision: revision, Attempt: 1, Action: "confirm", ConclusionID: "nogo", Comment: comment,
		})
		return err
	}
	must(t, opine(first, read(first).ActionRevision, "Original opinion"))
	must(t, opine(second, read(second).ActionRevision, "Second reviewer opinion"))
	if node := read(first); node.Conclusion == nil || !node.Conclusion.Blocked {
		t.Fatalf("fixture did not leave a failed outcome active for revisions: %+v", node)
	}
	firstAfterVote := read(first).ActionRevision
	secondAfterVote := read(second).ActionRevision
	must(t, opine(first, firstAfterVote, "Revised opinion"))
	must(t, opine(first, read(first).ActionRevision, "Original opinion"))
	if got := read(second).ActionRevision; got != secondAfterVote {
		t.Fatal("another member's opinion update invalidated this member's command")
	}
	requireDomainError(t, opine(first, firstAfterVote, "Discard this stale revision"), http.StatusConflict, "stale_revision")
}
