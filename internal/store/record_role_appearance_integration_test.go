package store_test

import (
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/openplatformfixture"
)

func TestRecordRoleAppearanceAndNodeVotesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	reviewer := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	editor := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "工作项角色启停验收")
	must(t, err)
	config := store.ProjectDefinition{
		Revision: 1,
		Types: []store.ProjectWorkItemType{
			{ID: "issue", Key: "issue", Name: "评审工单", RoleIDs: []string{"qa", "engineering", "owner"},
				WorkflowIDs: []string{"review"}, DefaultWorkflowID: "review",
				RoleAppearancePolicies: map[string]store.RoleAppearancePolicy{
					"qa": {Mode: "always", AllowOverride: true}, "engineering": {Mode: "always", AllowOverride: true},
				}},
			{ID: "private", Key: "private", Name: "仅参与人可看的工单", RoleIDs: []string{"qa"},
				RoleAppearancePolicies: map[string]store.RoleAppearancePolicy{"qa": {Mode: "always", AllowOverride: true}},
				VisibilityRules: []store.WorkItemVisibilityRule{{
					ID: "participants", Name: "限参与人", Match: "always", Participants: true,
				}}},
		},
		Roles: []store.ProjectRoleDefinition{
			{ID: "qa", Key: "qa", Name: "复核"}, {ID: "engineering", Key: "engineering", Name: "工程协作"},
			{ID: "owner", Key: "owner", Name: "固定负责人"},
		},
		Workflows: []store.ProjectWorkflow{{
			ID: "review", Key: "review", Name: "会签", InitialStatusID: "open",
			Statuses: []store.WorkflowStatus{{ID: "open", Name: "待办", Category: "todo"},
				{ID: "active", Name: "进行中", Category: "in_progress"}, {ID: "done", Name: "已完成", Category: "done"}},
			NodeFlow: &store.ProjectNodeFlow{StartNodeID: "check", InProgressStatusID: "active", CompletedStatusID: "done",
				Nodes: []store.ProjectWorkflowNode{{ID: "check", Name: "跨角色会签", Completion: "all", RoleIDs: []string{"qa", "engineering", "owner"}}}},
		}},
	}
	release := publishDefinitionFixture(t, repo, admin, space.ID, config)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{
		Name: "角色启停项目", SpaceID: space.ID}, release.Revision)
	must(t, err)
	for _, member := range []store.Principal{reviewer, editor} {
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, member.MemberID, "editor")
		must(t, err)
	}
	scopes := []string{store.ApplicationScopeWorkItemsRead, store.ApplicationScopeWorkItemsWrite,
		store.ApplicationScopeEventsRead, openplatformfixture.ApplicationScopeEventsManage}
	credential := installLinkTestApplication(t, repo, admin, project, "角色变更订阅", "editor", scopes)
	app := issueEventTestPrincipal(t, repo, credential, scopes)
	subscription, err := openPlatformTestService(repo).CreateEventSubscription(ctx, openPlatformEventActor(app), openplatformfixture.CreateEventSubscriptionInput{
		InstallationID: credential.Installation.ID, ProjectID: project.ID,
		EventTypes: []string{"work_item.role_appearance_changed", "work_item.node_confirmations_revoked"},
	})
	must(t, err)

	item, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{
		TypeID: "issue", Title: "两种角色都有确认资格", RoleAssignments: map[string][]string{
			"qa": {reviewer.MemberID}, "engineering": {reviewer.MemberID}, "owner": {editor.MemberID},
		},
	}, "")
	must(t, err)
	confirmation, err := repo.ActOnRecordNode(ctx, reviewer, project.ID, item.ID, "check", store.RecordNodeActionInput{
		Revision: nodeActionFixtureRevision(t, repo, reviewer, project.ID, item.ID, "check"), Attempt: 1, Action: "confirm",
	})
	must(t, err)
	if len(confirmation.Attempts[0].Votes) != 1 || confirmation.Attempts[0].Votes[0].RevokedAt != nil {
		t.Fatalf("expected one pending confirmation: %+v", confirmation)
	}

	updatedConfig, err := definitionFixtureDraft(ctx, repo, admin, space.ID)
	must(t, err)
	updatedConfig.Types[0].RoleAppearancePolicies["qa"] = store.RoleAppearancePolicy{Mode: "always"}
	currentConfig, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	updatedRelease := publishDefinitionFixture(t, repo, admin, space.ID, updatedConfig)
	_, err = publishDefinitionFixtureToProject(ctx, repo, admin, project.ID, currentConfig.Revision, updatedRelease.Revision)
	must(t, err)
	options, err := readWorkItemRecordDetailForm(repo, ctx, editor, project.ID, item.ID)
	must(t, err)
	if !slices.ContainsFunc(options.RoleAppearanceOptions, func(option store.RecordRoleAppearanceOption) bool {
		return option.RoleID == "qa" && option.Active
	}) {
		t.Fatalf("adoption changed an existing item's pinned role permissions: %+v", options)
	}
	appForm, err := readWorkItemRecordDetailForm(repo, ctx, app, project.ID, item.ID)
	must(t, err)
	if len(appForm.RoleAppearanceOptions) != 0 {
		t.Fatalf("application received member-only role options: %+v", appForm.RoleAppearanceOptions)
	}
	latest, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "issue", Title: "新版限制切换"}, "")
	must(t, err)
	_, err = updateRecordForTest(repo, ctx, editor, project.ID, latest.ID, store.UpdateRecordInput{
		Revision: latest.Revision, RoleAppearanceOverrides: map[string]bool{"qa": false},
	})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_role_appearance_override")

	change := func(actor store.Principal, id string, revision int64, roleID string, enable bool) (store.Record, error) {
		return updateRecordForTest(repo, ctx, actor, project.ID, id, store.UpdateRecordInput{
			Revision: revision, RoleAppearanceOverrides: map[string]bool{roleID: enable},
		})
	}
	_, err = change(app, item.ID, confirmation.Revision, "qa", false)
	requireStatus(t, err, http.StatusForbidden)
	_, err = updateRecordForTest(repo, ctx, admin, project.ID, item.ID, store.UpdateRecordInput{
		Revision: confirmation.Revision, RoleAppearanceOverrides: map[string]bool{"qa": false},
		RoleAssignments: map[string][]string{"qa": {reviewer.MemberID}},
	})
	requireDomainError(t, err, http.StatusBadRequest, "role_appearance_update_conflict")
	withoutQA, err := change(editor, item.ID, confirmation.Revision, "qa", false)
	must(t, err)
	viaEngineering, err := repo.RecordNodeFlow(ctx, reviewer, project.ID, item.ID)
	must(t, err)
	if viaEngineering.Attempts[0].Votes[0].RevokedAt != nil || len(withoutQA.RoleAssignments["qa"]) != 0 ||
		!slices.Equal(withoutQA.RoleAssignments["engineering"], []string{reviewer.MemberID}) {
		t.Fatalf("deactivation ignored remaining eligibility via another role: %+v / %+v", withoutQA, viaEngineering)
	}
	removed, err := change(editor, item.ID, withoutQA.Revision, "engineering", false)
	must(t, err)
	after, err := repo.RecordNodeFlow(ctx, reviewer, project.ID, item.ID)
	must(t, err)
	if after.Attempts[0].Votes[0].RevokedAt == nil || after.Nodes[0].CanSubmit || after.Nodes[0].SubmissionRevision.Valid() {
		t.Fatalf("deactivation left a confirmation or capability with no eligible role: %+v", after)
	}
	enabled, err := change(editor, item.ID, removed.Revision, "qa", true)
	must(t, err)
	if len(enabled.RoleAssignments["qa"]) != 0 || !slices.ContainsFunc(enabled.RoleDefinitions, func(role store.ProjectRoleDefinition) bool {
		return role.ID == "qa"
	}) {
		t.Fatalf("newly enabled role must wait for assignment: %+v", enabled)
	}
	repeated, err := change(editor, item.ID, enabled.Revision, "qa", true)
	must(t, err)
	if repeated.Revision != enabled.Revision {
		t.Fatalf("no-op role change advanced revision: %d -> %d", enabled.Revision, repeated.Revision)
	}
	_, err = change(editor, item.ID, removed.Revision, "qa", false)
	requireDomainError(t, err, http.StatusConflict, "stale_revision")

	private, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{
		TypeID: "private", Title: "撤权事务验收", RoleAssignments: map[string][]string{"qa": {reviewer.MemberID}},
	}, "")
	must(t, err)
	_, err = change(reviewer, private.ID, private.Revision, "qa", false)
	requireDomainError(t, err, http.StatusForbidden, "record_visibility_rule_forbidden")
	visible, err := readWorkItemRecord(repo, ctx, reviewer, project.ID, private.ID)
	must(t, err)
	if visible.Revision != private.Revision || !slices.Equal(visible.RoleAssignments["qa"], []string{reviewer.MemberID}) {
		t.Fatalf("failed self-removal did not roll back role and revision: %+v", visible)
	}
	history, err := readWorkItemRecordHistory(repo, ctx, admin, project.ID, private.ID, store.RecordPageQuery{})
	must(t, err)
	if slices.ContainsFunc(history.Items, func(entry store.RecordHistoryEntry) bool {
		return entry.Type == "work_item.role_appearance_changed"
	}) {
		t.Fatalf("failed self-removal left a role audit event: %+v", history.Items)
	}
	outboxCount := func() int {
		t.Helper()
		var count int
		must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM event_outbox
			WHERE tenant_id = $1 AND project_id = $2 AND payload #>> '{resource,id}' = $3
			  AND event_type = 'work_item.role_appearance_changed'`, admin.TenantID, project.ID, private.ID).Scan(&count))
		return count
	}
	if count := outboxCount(); count != 0 {
		t.Fatalf("failed self-removal left %d outbox events", count)
	}
	_, err = change(admin, private.ID, private.Revision, "qa", false)
	must(t, err)
	if count := outboxCount(); count != 1 {
		t.Fatalf("successful private role change wrote %d outbox events", count)
	}

	page, err := openPlatformTestService(repo).EventSubscriptionEvents(ctx, openPlatformEventActor(app), subscription.ID, openplatformfixture.EventFeedQuery{})
	must(t, err)
	expected := [][2]string{{`[]`, `["qa"]`}, {`[]`, `["engineering"]`}, {`["qa"]`, `[]`}}
	var changes [][2]string
	var revoked int
	for _, event := range page.Items {
		if event.Resource.ID != item.ID {
			t.Fatalf("application got an event for an inaccessible item: %+v", event)
		}
		switch event.Type {
		case "work_item.role_appearance_changed":
			if len(event.Data) != 2 {
				t.Fatalf("unexpected role appearance event payload: %+v", event)
			}
			changes = append(changes, [2]string{string(event.Data["activatedRoleIds"]), string(event.Data["deactivatedRoleIds"])})
		case "work_item.node_confirmations_revoked":
			revoked++
		}
	}
	if !slices.Equal(changes, expected) || revoked != 1 {
		t.Fatalf("unexpected projected role events and revoked attempts: %v / %d", changes, revoked)
	}
}
