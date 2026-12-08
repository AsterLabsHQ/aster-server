package store_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/definitionfixture"
	"ones.local/backend/internal/testworld/openplatformfixture"
)

func TestBusinessLineNodeGrantDelegatesWithoutBypassingRecordPoliciesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	lineAdmin := store.Principal{TenantID: owner.TenantID, MemberID: "chen"}
	superAdmin := store.Principal{TenantID: owner.TenantID, MemberID: "zhou"}
	reviewer := store.Principal{TenantID: owner.TenantID, MemberID: "lin"}
	viewer := store.Principal{TenantID: owner.TenantID, MemberID: "fang"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(owner), "业务线节点授权")
	must(t, err)
	lines := []store.BusinessLineDefinition{
		{ID: "delivery", Name: "交付", Active: true},
		{ID: "review", Name: "评审", ParentID: "delivery", Active: true},
		{ID: "independent", Name: "独立协作", Active: true},
	}
	directory, err := definitionServiceForTest(repo).ReplaceSpaceBusinessLines(ctx, definitionActorForTest(owner), space.ID, definitionfixture.ReplaceBusinessLineDirectoryInput{Items: lines})
	must(t, err)
	replaceGrants := func(lineID string, revision int64, grants []definitionfixture.BusinessLineNodeGrant) definitionfixture.BusinessLineNodeGrants {
		t.Helper()
		result, err := definitionServiceForTest(repo).ReplaceSpaceBusinessLineNodeGrants(ctx, definitionActorForTest(owner), space.ID, lineID, definitionfixture.ReplaceBusinessLineNodeGrantsInput{Revision: revision, Grants: grants})
		must(t, err)
		return result
	}
	initial, err := definitionServiceForTest(repo).SpaceBusinessLineNodeGrants(ctx, definitionActorForTest(owner), space.ID, "delivery")
	must(t, err)
	if initial.Revision != 0 || len(initial.Grants) != 0 {
		t.Fatalf("unexpected grants in blank directory: %+v", initial)
	}
	exact := replaceGrants("delivery", 0, []definitionfixture.BusinessLineNodeGrant{{MemberID: lineAdmin.MemberID, Role: "admin"}})
	inherited := replaceGrants("delivery", exact.Revision, []definitionfixture.BusinessLineNodeGrant{{MemberID: lineAdmin.MemberID, Role: "admin", IncludeDescendants: true}})
	childGrants := replaceGrants("review", 0, []definitionfixture.BusinessLineNodeGrant{
		{MemberID: superAdmin.MemberID, Role: "super_admin"},
		{MemberID: viewer.MemberID, Role: "super_admin"},
	})
	if same := replaceGrants("review", childGrants.Revision, slices.Clone(childGrants.Grants)); same.Revision != childGrants.Revision {
		t.Fatalf("no-op grant replacement advanced its revision: %+v", same)
	}
	_, err = definitionServiceForTest(repo).ReplaceSpaceBusinessLineNodeGrants(ctx, definitionActorForTest(owner), space.ID, "review", definitionfixture.ReplaceBusinessLineNodeGrantsInput{
		Revision: 0, Grants: []definitionfixture.BusinessLineNodeGrant{},
	})
	requireDomainError(t, err, http.StatusConflict, "stale_business_line_node_grants_revision")
	_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(owner), space.ID, lineAdmin.MemberID, "member")
	must(t, err)
	_, err = definitionServiceForTest(repo).SpaceBusinessLineNodeGrants(ctx, definitionActorForTest(lineAdmin), space.ID, "delivery")
	requireStatus(t, err, http.StatusForbidden)
	if current, err := definitionServiceForTest(repo).SpaceBusinessLines(ctx, definitionActorForTest(owner), space.ID); err != nil || current.Revision != directory.Revision {
		t.Fatalf("operation grants unexpectedly rewrote the routing directory: %+v / %v", current, err)
	}

	config := store.ProjectDefinition{
		Revision: 1,
		Types: []store.ProjectWorkItemType{{ID: "issue", Key: "issue", Name: "事项", RoleIDs: []string{"lead", "qa"},
			WorkflowIDs: []string{"review-flow"}, DefaultWorkflowID: "review-flow", ActionPolicy: &store.WorkItemActionPolicy{
				Update: &store.WorkItemActionRule{Creator: true},
			},
			FieldBindings: []store.ProjectFieldBinding{
				{FieldID: "evidence"}, {FieldID: "private", WriteRoleIDs: []string{"qa"}},
			}}},
		Fields: []store.ProjectField{
			{ID: "evidence", Key: "evidence", Name: "凭据", Kind: "text"},
			{ID: "private", Key: "private", Name: "受限数据", Kind: "text"},
		},
		Roles: []store.ProjectRoleDefinition{
			{ID: "lead", Key: "lead", Name: "负责人"}, {ID: "qa", Key: "qa", Name: "会签人", Multiple: true},
		},
		Forms: []store.ProjectForm{{ID: "review-form", Key: "review-form", Name: "评审表单", TypeID: "issue", Context: "transition",
			Fields: []store.ProjectFormField{{FieldID: "evidence", Required: true}, {FieldID: "private"}}}},
		Workflows: []store.ProjectWorkflow{{ID: "review-flow", Key: "review-flow", Name: "评审流程", InitialStatusID: "draft",
			Statuses: []store.WorkflowStatus{{ID: "draft", Name: "待开始", Category: "todo"},
				{ID: "active", Name: "处理中", Category: "in_progress"}, {ID: "done", Name: "已完成", Category: "done"}},
			NodeFlow: &store.ProjectNodeFlow{StartNodeID: "prepare", InProgressStatusID: "active", CompletedStatusID: "done",
				Nodes: []store.ProjectWorkflowNode{
					{ID: "prepare", Name: "准备", Completion: "any", RoleIDs: []string{"lead"}},
					{ID: "verify", Name: "会签", Restricted: true, Completion: "all", RoleIDs: []string{"qa"},
						FormID: "review-form", ReturnToNodeIDs: []string{"prepare"}},
				},
				Edges: []store.ProjectNodeEdge{{From: "prepare", To: "verify"}},
			}}},
	}
	guarded := config.Workflows[0]
	guarded.ID, guarded.Key, guarded.Name = "guarded-flow", "guarded-flow", "受流转权限约束"
	graph := *guarded.NodeFlow
	graph.Nodes = slices.Clone(graph.Nodes)
	graph.Nodes[1].FormID = ""
	guarded.NodeFlow = &graph
	config.Workflows = append(config.Workflows, guarded)
	config.Types = append(config.Types, store.ProjectWorkItemType{
		ID: "guarded", Key: "guarded", Name: "创建者流转事项", RoleIDs: []string{"lead", "qa"},
		WorkflowIDs: []string{guarded.ID}, DefaultWorkflowID: guarded.ID,
		ActionPolicy: &store.WorkItemActionPolicy{Transition: &store.WorkItemActionRule{Creator: true}},
	})
	returnFlow := guarded
	returnFlow.ID, returnFlow.Key, returnFlow.Name = "restricted-return", "restricted-return", "受限退回目标"
	returnGraph := graph
	returnGraph.Nodes = slices.Clone(graph.Nodes)
	returnGraph.Nodes[0].Restricted, returnGraph.Nodes[1].Restricted = true, false
	returnFlow.NodeFlow = &returnGraph
	config.Workflows = append(config.Workflows, returnFlow)
	config.Types = append(config.Types, store.ProjectWorkItemType{
		ID: "guarded-return", Key: "guarded-return", Name: "受限退回事项", RoleIDs: []string{"lead", "qa"},
		WorkflowIDs: []string{returnFlow.ID}, DefaultWorkflowID: returnFlow.ID,
	})
	release := publishDefinitionFixture(t, repo, owner, space.ID, config)
	project, err := createProjectFromDefinition(ctx, repo, owner, store.CreateProjectInput{Name: "节点授权项目", SpaceID: space.ID}, release.Revision)
	must(t, err)
	for _, editor := range []store.Principal{lineAdmin, superAdmin, reviewer} {
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), project.ID, editor.MemberID, "editor")
		must(t, err)
	}
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), project.ID, viewer.MemberID, "viewer")
	must(t, err)
	credential := installLinkTestApplication(t, repo, owner, project, "节点授权事件订阅", "viewer", []string{
		store.ApplicationScopeEventsRead, openplatformfixture.ApplicationScopeEventsManage,
	})
	app := issueEventTestPrincipal(t, repo, credential, nil)
	subscription, err := openPlatformTestService(repo).CreateEventSubscription(ctx, openPlatformEventActor(app), openplatformfixture.CreateEventSubscriptionInput{
		InstallationID: credential.Installation.ID, ProjectID: project.ID,
		EventTypes: []string{"work_item.node_completed", "work_item.node_returned"},
	})
	must(t, err)
	create := func(line string) store.Record {
		t.Helper()
		item, err := createRecordForTest(repo, ctx, owner, project.ID, store.CreateRecordInput{
			TypeID: "issue", Title: "发起评审", BusinessLineID: line,
			RoleAssignments: map[string][]string{"lead": {owner.MemberID}, "qa": {reviewer.MemberID, owner.MemberID}},
		}, "")
		must(t, err)
		return item
	}
	capabilities := func(actor store.Principal, id, nodeID string) store.RecordNode {
		t.Helper()
		current, err := repo.RecordNodeFlow(ctx, actor, project.ID, id)
		must(t, err)
		for _, node := range current.Nodes {
			if node.NodeID == nodeID {
				return node
			}
		}
		t.Fatalf("no node %s", nodeID)
		return store.RecordNode{}
	}
	act := func(actor store.Principal, id, nodeID string, command store.RecordNodeActionInput) (store.RecordNodeFlow, error) {
		return repo.ActOnRecordNode(ctx, actor, project.ID, id, nodeID, command)
	}
	first := create("review")
	override := store.RecordNodeActionInput{Revision: unrelatedNodeFixtureRevision, Attempt: 1, Action: "override_confirm", Reason: "值班代办一审"}
	sealed, err := createRecordForTest(repo, ctx, owner, project.ID, store.CreateRecordInput{
		TypeID: "guarded", Title: "仅创建者流转", BusinessLineID: "review",
	}, "")
	must(t, err)
	_, err = act(superAdmin, sealed.ID, "prepare", override)
	requireDomainError(t, err, http.StatusForbidden, "record_action_forbidden")
	if hint := capabilities(superAdmin, sealed.ID, "prepare"); hint.CanSubmitOverride {
		t.Fatalf("work-item transition policy did not suppress the delegated capability: %+v", hint)
	}
	nextTitle := "业务线管理员尝试改标题"
	_, err = updateRecordForTest(repo, ctx, lineAdmin, project.ID, first.ID, store.UpdateRecordInput{Revision: first.Revision, Title: &nextTitle})
	requireStatus(t, err, http.StatusForbidden)
	_, err = act(viewer, first.ID, "prepare", override)
	requireStatus(t, err, http.StatusForbidden)
	_, err = act(app, first.ID, "prepare", override)
	requireStatus(t, err, http.StatusForbidden)
	unrelated := create("independent")
	_, err = act(lineAdmin, unrelated.ID, "prepare", override)
	requireDomainError(t, err, http.StatusForbidden, "business_line_node_override_forbidden")
	_, err = act(lineAdmin, first.ID, "prepare", store.RecordNodeActionInput{Revision: unrelatedNodeFixtureRevision, Attempt: 1, Action: "confirm"})
	requireDomainError(t, err, http.StatusForbidden, "node_role_required")
	if hint := capabilities(lineAdmin, first.ID, "prepare"); !hint.CanSubmitOverride || hint.CanSubmit {
		t.Fatalf("ancestor administration did not expose explicit override only: %+v", hint)
	}
	override.Revision = capabilities(lineAdmin, first.ID, "prepare").ActionRevision
	_, err = act(lineAdmin, first.ID, "prepare", override)
	must(t, err)
	override.Revision = unrelatedNodeFixtureRevision
	_, err = act(lineAdmin, first.ID, "verify", override)
	requireDomainError(t, err, http.StatusForbidden, "business_line_node_override_forbidden")
	returnCommand := store.RecordNodeActionInput{Revision: unrelatedNodeFixtureRevision, Attempt: 1, Action: "return", TargetNodeID: "prepare", Reason: "上游凭据需要复查"}
	_, err = act(lineAdmin, first.ID, "verify", returnCommand)
	requireStatus(t, err, http.StatusForbidden)
	if hint := capabilities(superAdmin, first.ID, "verify"); !hint.CanSubmitOverride || hint.CanSubmit ||
		!slices.Equal(hint.SubmitFieldIDs, []string{"evidence"}) || !slices.Equal(hint.ReturnTargetNodeIDs, []string{"prepare"}) {
		t.Fatalf("super administrator capability does not match field and node authority: %+v", hint)
	}
	returnCommand.Revision = capabilities(superAdmin, first.ID, "verify").ActionRevision
	_, err = act(superAdmin, first.ID, "verify", returnCommand)
	must(t, err)
	override.Revision, override.Attempt = capabilities(lineAdmin, first.ID, "prepare").ActionRevision, 2
	_, err = act(lineAdmin, first.ID, "prepare", override)
	must(t, err)
	_, err = act(reviewer, first.ID, "verify", store.RecordNodeActionInput{Revision: capabilities(reviewer, first.ID, "verify").ActionRevision, Attempt: 2, Action: "confirm"})
	must(t, err)
	override.Revision, override.Reason = capabilities(superAdmin, first.ID, "verify").ActionRevision, "当班授权完成"
	_, err = act(superAdmin, first.ID, "verify", override)
	requireStatus(t, err, http.StatusBadRequest)
	override.Values = map[string]json.RawMessage{"evidence": json.RawMessage(`"凭据已复核"`), "private": json.RawMessage(`"不可写入"`)}
	_, err = act(superAdmin, first.ID, "verify", override)
	requireDomainError(t, err, http.StatusForbidden, "field_write_forbidden")
	delete(override.Values, "private")
	final, err := act(superAdmin, first.ID, "verify", override)
	must(t, err)
	if final.Status != "done" {
		t.Fatalf("valid delegated command did not complete the work item: %+v", final)
	}
	attemptIndex := slices.IndexFunc(final.Attempts, func(attempt store.RecordNodeAttempt) bool { return attempt.NodeID == "verify" && attempt.Attempt == 2 })
	if attemptIndex < 0 || len(final.Attempts[attemptIndex].Votes) != 1 || final.Attempts[attemptIndex].Votes[0].MemberID != reviewer.MemberID {
		t.Fatalf("delegated completion changed the original voting ledger: %+v", final.Attempts)
	}

	for _, reader := range []store.Principal{owner, superAdmin, viewer} {
		history, err := readWorkItemRecordHistory(repo, ctx, reader, project.ID, first.ID, store.RecordPageQuery{})
		must(t, err)
		payload, err := json.Marshal(history)
		must(t, err)
		if strings.Contains(string(payload), override.Reason) != (reader != viewer) {
			t.Fatalf("override reason audience mismatch for %s: %s", reader.MemberID, payload)
		}
	}
	page, err := openPlatformTestService(repo).EventSubscriptionEvents(ctx, openPlatformEventActor(app), subscription.ID, openplatformfixture.EventFeedQuery{})
	must(t, err)
	var completed, returned int
	for _, event := range page.Items {
		if event.Resource.ID == first.ID && string(event.Data["confirmationOverridden"]) == "true" {
			completed++
		}
		if event.Resource.ID == first.ID && string(event.Data["delegated"]) == "true" {
			returned++
		}
		if event.Data["delegationRole"] != nil || event.Data["reason"] != nil {
			t.Fatalf("customer event included private delegation data: %+v", event)
		}
	}
	if completed != 3 || returned != 1 {
		t.Fatalf("unexpected delegated subscription events: %d completions, %d returns", completed, returned)
	}
	returnItem, err := createRecordForTest(repo, ctx, owner, project.ID, store.CreateRecordInput{
		TypeID: "guarded-return", Title: "回到受限节点", BusinessLineID: "review",
	}, "")
	must(t, err)
	_, err = act(superAdmin, returnItem.ID, "prepare", store.RecordNodeActionInput{
		Revision: capabilities(superAdmin, returnItem.ID, "prepare").ActionRevision, Attempt: 1, Action: "override_confirm", Reason: "完成受限准备",
	})
	must(t, err)
	returnCommand.Revision = capabilities(lineAdmin, returnItem.ID, "verify").ActionRevision
	if hint := capabilities(lineAdmin, returnItem.ID, "verify"); !hint.CanSubmitOverride || len(hint.ReturnTargetNodeIDs) != 0 {
		t.Fatalf("normal delegation incorrectly advertises a path through the restricted upstream attempt: %+v", hint)
	}
	_, err = act(lineAdmin, returnItem.ID, "verify", returnCommand)
	requireDomainError(t, err, http.StatusForbidden, "business_line_node_return_forbidden")
	returnCommand.Revision = capabilities(superAdmin, returnItem.ID, "verify").ActionRevision
	_, err = act(superAdmin, returnItem.ID, "verify", returnCommand)
	must(t, err)

	live := create("review")
	limited := replaceGrants("delivery", inherited.Revision, exact.Grants)
	override = store.RecordNodeActionInput{Revision: unrelatedNodeFixtureRevision, Attempt: 1, Action: "override_confirm", Reason: "应拒绝已撤销授权"}
	_, err = act(lineAdmin, live.ID, "prepare", override)
	requireDomainError(t, err, http.StatusForbidden, "business_line_node_override_forbidden")
	direct := create("delivery")
	if hint := capabilities(lineAdmin, direct.ID, "prepare"); !hint.CanSubmitOverride {
		t.Fatalf("the exact grant stopped covering its own business line: %+v", hint)
	}
	replaceGrants("delivery", limited.Revision, []definitionfixture.BusinessLineNodeGrant{})
	_, err = act(lineAdmin, direct.ID, "prepare", override)
	requireDomainError(t, err, http.StatusForbidden, "business_line_node_override_forbidden")
	lines[0].Active = false
	_, err = definitionServiceForTest(repo).ReplaceSpaceBusinessLines(ctx, definitionActorForTest(owner), space.ID, definitionfixture.ReplaceBusinessLineDirectoryInput{Revision: directory.Revision, Items: lines})
	must(t, err)
	_, err = act(superAdmin, live.ID, "prepare", override)
	requireDomainError(t, err, http.StatusForbidden, "business_line_node_override_forbidden")
	flow, err := act(owner, live.ID, "prepare", store.RecordNodeActionInput{Revision: capabilities(owner, live.ID, "prepare").ActionRevision, Attempt: 1, Action: "confirm"})
	must(t, err)
	if flow.Revision == live.Revision {
		t.Fatal("historical work item stopped accepting its legitimate workflow owner after business line suspension")
	}
}
