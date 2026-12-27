package definition_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func exerciseTenantPermissionGroupManagement(t *testing.T, db *sql.DB, repo *projectfixture.World, admin testworld.Actor) {
	t.Helper()
	ctx := t.Context()
	foreign := permissionGroupFixture(t, repo, admin)
	admin.RequestID = "permission-group-administrator-request"
	spaceAdmin := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	ordinary := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	members := []string{ordinary.MemberID, spaceAdmin.MemberID}
	input := identitybiz.CreateTenantPermissionGroupInput{Name: "  审核权限组  ", MemberIDs: []string{spaceAdmin.MemberID, ordinary.MemberID}}
	group, err := repo.Identity.CreateTenantPermissionGroup(ctx, testSubject(admin), admin.RequestID, input)
	must(t, err)
	if group.ID == "" || group.Name != "审核权限组" || group.Revision != 1 || !group.Active || !slices.Equal(group.MemberIDs, members) {
		t.Fatalf("initial group state was not normalized: %+v", group)
	}
	_, err = repo.Identity.CreateTenantPermissionGroup(ctx, testSubject(admin), admin.RequestID, input)
	requireDomainError(t, err, http.StatusConflict, "permission_group_name_conflict")
	_, err = repo.Identity.CreateTenantPermissionGroup(ctx, testSubject(admin), admin.RequestID, identitybiz.CreateTenantPermissionGroupInput{Name: "租户边界", MemberIDs: []string{foreign.MemberID}})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_permission_group_members")
	_, err = repo.Identity.CreateTenantPermissionGroup(ctx, testSubject(ordinary), ordinary.RequestID, input)
	requireDomainError(t, err, http.StatusForbidden, "tenant_admin_required")
	_, err = repo.Identity.TenantPermissionGroups(ctx, testSubject(spaceAdmin))
	requireDomainError(t, err, http.StatusForbidden, "tenant_admin_required")
	_, err = repo.Identity.TenantPermissionGroup(ctx, testSubject(spaceAdmin), group.ID)
	requireDomainError(t, err, http.StatusForbidden, "tenant_admin_required")
	_, err = repo.Identity.TenantPermissionGroup(ctx, testSubject(foreign), group.ID)
	requireDomainError(t, err, http.StatusNotFound, "permission_group_not_found")
	change := identitybiz.UpdateTenantPermissionGroupInput{Revision: 1, Name: input.Name, Active: true, MemberIDs: input.MemberIDs}
	_, err = repo.Identity.UpdateTenantPermissionGroup(ctx, testSubject(foreign), foreign.RequestID, group.ID, change)
	requireDomainError(t, err, http.StatusNotFound, "permission_group_not_found")
	foreignGroups, err := repo.Identity.TenantPermissionGroups(ctx, testSubject(foreign))
	must(t, err)
	if slices.ContainsFunc(foreignGroups, func(item identitybiz.TenantPermissionGroupSummary) bool { return item.ID == group.ID }) {
		t.Fatalf("foreign tenant list exposed group %s: %+v", group.ID, foreignGroups)
	}

	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(spaceAdmin), "只公开权限组摘要")
	must(t, err)
	_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForTest(spaceAdmin), space.ID, ordinary.MemberID, "member")
	must(t, err)
	_, err = repo.Definition.SpacePermissionGroups(ctx, definitionActorForTest(ordinary), space.ID)
	requireDomainError(t, err, http.StatusForbidden, "space_admin_required")
	_, err = repo.Definition.SpacePermissionGroups(ctx, definitionActorForTest(admin), space.ID)
	requireDomainError(t, err, http.StatusNotFound, "space_not_found")
	catalog, err := repo.Definition.SpacePermissionGroups(ctx, definitionActorForTest(spaceAdmin), space.ID)
	must(t, err)
	body, err := json.Marshal(catalog)
	must(t, err)
	if !slices.Contains(catalog, group.TenantPermissionGroupSummary) || bytes.Contains(body, []byte(`"memberIds"`)) {
		t.Fatalf("space group catalog exposed a roster or omitted group: %s", body)
	}

	unchanged, err := repo.Identity.UpdateTenantPermissionGroup(ctx, testSubject(admin), admin.RequestID, group.ID, change)
	must(t, err)
	if unchanged.Revision != group.Revision {
		t.Fatalf("reordered identical group consumed a revision: %+v", unchanged)
	}

	start := make(chan struct{})
	results := make(chan error, 2)
	for _, name := range []string{"项目甲审核组", "项目乙审核组"} {
		go func() {
			<-start
			next := change
			next.Name = name
			_, err := repo.Identity.UpdateTenantPermissionGroup(ctx, testSubject(admin), admin.RequestID, group.ID, next)
			results <- err
		}()
	}
	close(start)
	var saved, stale int
	for range 2 {
		err := <-results
		if err == nil {
			saved++
		} else {
			requireDomainError(t, err, http.StatusConflict, "stale_permission_group_revision")
			stale++
		}
	}
	current, err := repo.Identity.TenantPermissionGroup(ctx, testSubject(admin), group.ID)
	must(t, err)
	if saved != 1 || stale != 1 || current.ID != group.ID || current.Revision != 2 || !slices.Equal(current.MemberIDs, members) {
		t.Fatalf("concurrent group edits did not preserve identity or CAS: saved=%d stale=%d group=%+v", saved, stale, current)
	}

	_, err = db.ExecContext(ctx, `ALTER TABLE tenant_permission_group_events ADD CONSTRAINT test_permission_group_audit_failure
		CHECK (NOT (after_state->>'name' = '审计强制回滚')) NOT VALID`)
	must(t, err)
	t.Cleanup(func() {
		_, err := db.Exec(`ALTER TABLE tenant_permission_group_events DROP CONSTRAINT IF EXISTS test_permission_group_audit_failure`)
		must(t, err)
	})
	_, err = repo.Identity.UpdateTenantPermissionGroup(ctx, testSubject(admin), admin.RequestID, group.ID, identitybiz.UpdateTenantPermissionGroupInput{
		Revision: current.Revision, Name: "审计强制回滚", Active: false, MemberIDs: []string{"lin"},
	})
	if err == nil {
		t.Fatal("injected group audit failure did not fail the update")
	}
	retained, err := repo.Identity.TenantPermissionGroup(ctx, testSubject(admin), group.ID)
	must(t, err)
	if retained.TenantPermissionGroupSummary != current.TenantPermissionGroupSummary || !slices.Equal(retained.MemberIDs, current.MemberIDs) {
		t.Fatalf("audit failure committed part of the edit: before=%+v after=%+v", current, retained)
	}

	rows, err := db.QueryContext(ctx, `SELECT revision, event_type, actor_member_id, request_id, after_state
		FROM tenant_permission_group_events WHERE (tenant_id, group_id) = ($1, $2) ORDER BY revision`, admin.TenantID, group.ID)
	must(t, err)
	defer rows.Close()
	for i, want := range []identitybiz.TenantPermissionGroup{group, current} {
		if !rows.Next() {
			t.Fatalf("missing group audit for revision %d: %v", want.Revision, rows.Err())
		}
		var rev int64
		var eventType, memberID, requestID string
		var after []byte
		must(t, rows.Scan(&rev, &eventType, &memberID, &requestID, &after))
		var state identitybiz.TenantPermissionGroup
		must(t, json.Unmarshal(after, &state))
		wantType := []string{"tenant.permission_group_created", "tenant.permission_group_updated"}[i]
		if rev != want.Revision || eventType != wantType || memberID != admin.MemberID || requestID != admin.RequestID ||
			state.TenantPermissionGroupSummary != want.TenantPermissionGroupSummary || !slices.Equal(state.MemberIDs, want.MemberIDs) {
			t.Fatalf("unexpected audit at revision %d: %s %s %s %s", rev, eventType, memberID, requestID, after)
		}
	}
	if rows.Next() {
		t.Fatal("permission group no-op, stale or rolled-back edit wrote an audit event")
	}
	must(t, rows.Err())
}

func exerciseTenantPermissionGroupActions(t *testing.T, db *sql.DB, repo *projectfixture.World, admin testworld.Actor) {
	t.Helper()
	ctx := t.Context()
	foreign := permissionGroupFixture(t, repo, admin)
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "lin"}
	outsider := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	observer := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	group, err := repo.Identity.CreateTenantPermissionGroup(ctx, testSubject(admin), admin.RequestID, identitybiz.CreateTenantPermissionGroupInput{
		Name: "工作项执行权限", MemberIDs: []string{editor.MemberID, observer.MemberID},
	})
	must(t, err)
	foreignGroup, err := repo.Identity.CreateTenantPermissionGroup(ctx, testSubject(foreign), foreign.RequestID, identitybiz.CreateTenantPermissionGroupInput{
		Name: "异租户项目权限组", MemberIDs: []string{foreign.MemberID},
	})
	must(t, err)
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "动作授权组空间")
	must(t, err)
	draft := projectfixture.ActionPolicyDefinition()
	makePolicy := func(id string) *configmodel.WorkItemActionPolicy {
		return &configmodel.WorkItemActionPolicy{
			Create: &configmodel.WorkItemActionRule{GroupIDs: []string{id}}, Update: &configmodel.WorkItemActionRule{GroupIDs: []string{id}},
			Transition: &configmodel.WorkItemActionRule{GroupIDs: []string{id}}, Archive: &configmodel.WorkItemActionRule{GroupIDs: []string{id}},
			Restore: &configmodel.WorkItemActionRule{GroupIDs: []string{id}},
		}
	}
	draft.Types[1].ActionPolicy = makePolicy(foreignGroup.ID)
	saved := draft
	// Group references are checked against the project's space when the definition is published.
	invalidTarget, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{Name: "拒绝其他空间的授权组", SpaceID: space.ID})
	must(t, err)
	_, err = publishProjectDefinition(ctx, repo, admin, invalidTarget.ID, saved)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_work_item_action_policy")
	saved.Types[0].ActionPolicy = &configmodel.WorkItemActionPolicy{Transition: &configmodel.WorkItemActionRule{GroupIDs: []string{group.ID}}}
	saved.Types[1].ActionPolicy = makePolicy(group.ID)
	saved.Types[4].ActionPolicy = &configmodel.WorkItemActionPolicy{Update: &configmodel.WorkItemActionRule{GroupIDs: []string{group.ID}}}
	release := publishDefinitionTemplate(t, repo, admin, space.ID, saved)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{Name: "按租户组授权编辑", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
	must(t, err)
	for _, actor := range []testworld.Actor{editor, outsider} {
		_, err := repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, actor.MemberID, "editor")
		must(t, err)
	}
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, observer.MemberID, "viewer")
	must(t, err)
	create := workitemmodel.CreateWorkItemInput{TypeID: "issue", Title: "需要权限组的审批项"}
	item, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(editor), project.ID, create, "group-member-create")
	must(t, err)
	node, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "delivery", Title: "同样受权限组保护的节点流", RoleAssignments: map[string][]string{"lead": {editor.MemberID}},
	}, "")
	must(t, err)
	private, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "private-entry", Title: "参与者范围继续生效"}, "")
	must(t, err)
	credential := installLinkTestApplication(t, repo, admin, project, "权限组不可代替应用授权测试", "editor",
		[]string{"work_items:read", "work_items:write"})
	app := issueEventTestPrincipal(t, repo, credential, nil)
	_, err = repo.WorkItems.CreateRecordForm(ctx, workItemActor(editor), project.ID, "issue")
	must(t, err)
	before := countPermissionGroupWriteEffects(t, db, admin.TenantID, project.ID)
	_, err = repo.WorkItems.CreateRecordForm(ctx, workItemActor(outsider), project.ID, "issue")
	requireDomainError(t, err, http.StatusForbidden, groupActionDenied)
	_, err = repo.WorkItems.CreateWorkItem(ctx, workItemActor(outsider), project.ID, create, "not-in-permission-group")
	requireDomainError(t, err, http.StatusForbidden, groupActionDenied)
	_, err = repo.WorkItems.CreateWorkItem(ctx, workItemActor(observer), project.ID, create, "observer-not-elevated")
	requireDomainError(t, err, http.StatusForbidden, "project_read_only")
	_, err = repo.WorkItems.CreateWorkItem(ctx, workItemActor(app), project.ID, create, "app-not-elevated")
	requireDomainError(t, err, http.StatusForbidden, groupActionDenied)
	newTitle := "权限组成员更新"
	_, err = repo.WorkItems.UpdateRecord(ctx, workItemActor(editor), project.ID, private.ID, workitemtx.UpdateRecordTxInput{Revision: private.Revision, Title: &newTitle})
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	_, err = repo.WorkItems.UpdateRecord(ctx, workItemActor(editor), project.ID, item.ID, workitemtx.UpdateRecordTxInput{Revision: item.Revision,
		Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"仍不得写受限字段"`)},
	})
	requireDomainError(t, err, http.StatusForbidden, "field_write_forbidden")
	closed := "closed"
	_, err = repo.WorkItems.UpdateRecord(ctx, workItemActor(editor), project.ID, item.ID, workitemtx.UpdateRecordTxInput{Revision: item.Revision, Status: &closed})
	requireDomainError(t, err, http.StatusForbidden, "transition_role_required")
	if after := countPermissionGroupWriteEffects(t, db, admin.TenantID, project.ID); after != before {
		t.Fatalf("denied group operations wrote records, audit, outbox or batches: %v -> %v", before, after)
	}
	item, err = repo.WorkItems.UpdateRecord(ctx, workItemActor(editor), project.ID, item.ID, workitemtx.UpdateRecordTxInput{Revision: item.Revision, Title: &newTitle})
	must(t, err)
	item, err = repo.WorkItems.UpdateRecord(ctx, workItemActor(admin), project.ID, item.ID, workitemtx.UpdateRecordTxInput{Revision: item.Revision,
		RoleAssignments: map[string][]string{"qa": {editor.MemberID}},
	})
	must(t, err)
	item, err = repo.WorkItems.UpdateRecord(ctx, workItemActor(editor), project.ID, item.ID, workitemtx.UpdateRecordTxInput{Revision: item.Revision, Status: &closed,
		TransitionValues: map[string]json.RawMessage{"evidence": json.RawMessage(`"同时通过权限组和固定审核角色"`)},
	})
	must(t, err)
	if item.Status != closed || item.Title != newTitle {
		t.Fatalf("combined group/field/flow permission did not commit: %+v", item)
	}
	updateGroup := func(active bool, ids ...string) {
		t.Helper()
		var err error
		group, err = repo.Identity.UpdateTenantPermissionGroup(ctx, testSubject(admin), admin.RequestID, group.ID, identitybiz.UpdateTenantPermissionGroupInput{
			Name: group.Name, Revision: group.Revision, Active: active, MemberIDs: ids,
		})
		must(t, err)
	}
	nodeAction := workitemmodel.RecordNodeActionInput{Revision: nodeActionFixtureRevision(t, repo.Nodes, editor, project.ID, node.ID, "intake"), Attempt: 1, Action: "confirm", Values: map[string]json.RawMessage{
		"extended": json.RawMessage(`false`),
	}}
	updateGroup(true, observer.MemberID)
	before = countPermissionGroupWriteEffects(t, db, admin.TenantID, project.ID)
	_, err = repo.WorkItems.UpdateRecord(ctx, workItemActor(editor), project.ID, item.ID, workitemtx.UpdateRecordTxInput{Revision: item.Revision, Title: &newTitle})
	requireDomainError(t, err, http.StatusForbidden, groupActionDenied)
	_, err = repo.Nodes.ActOnRecordNode(ctx, workItemActor(editor), project.ID, node.ID, "intake", nodeAction)
	requireDomainError(t, err, http.StatusForbidden, groupActionDenied)
	_, err = repo.WorkItems.SetRecordArchived(ctx, workItemActor(editor), project.ID, item.ID, lifecycleFixtureRevision(t, repo, editor, project.ID, item.ID), true)
	requireDomainError(t, err, http.StatusForbidden, groupActionDenied)
	form, err := repo.WorkItems.RecordDetailForm(ctx, workItemActor(editor), project.ID, item.ID)
	must(t, err)
	if len(form.Fields) != 2 || slices.ContainsFunc(form.Fields, func(field workitemmodel.RecordFormField) bool { return !field.ReadOnly }) {
		t.Fatalf("member removal did not immediately change editable form capabilities: %+v", form)
	}
	if after := countPermissionGroupWriteEffects(t, db, admin.TenantID, project.ID); after != before {
		t.Fatalf("revocation did not block all writes: %v -> %v", before, after)
	}
	updateGroup(true, editor.MemberID, observer.MemberID)
	flow, err := repo.Nodes.ActOnRecordNode(ctx, workItemActor(editor), project.ID, node.ID, "intake", nodeAction)
	must(t, err)
	if flow.Status != "building" || flow.Revision != node.Revision+1 {
		t.Fatalf("restored group membership did not restore the original node action: %+v", flow)
	}
	item, err = repo.WorkItems.SetRecordArchived(ctx, workItemActor(editor), project.ID, item.ID, lifecycleFixtureRevision(t, repo, editor, project.ID, item.ID), true)
	must(t, err)
	if item.ArchivedAt == nil {
		t.Fatal("restored group membership did not permit archiving the work item")
	}
	updateGroup(false, editor.MemberID, observer.MemberID)
	before = countPermissionGroupWriteEffects(t, db, admin.TenantID, project.ID)
	_, err = repo.WorkItems.CreateWorkItem(ctx, workItemActor(editor), project.ID, create, "inactive-group-does-not-grant")
	requireDomainError(t, err, http.StatusForbidden, groupActionDenied)
	_, err = repo.WorkItems.SetRecordArchived(ctx, workItemActor(editor), project.ID, item.ID, lifecycleFixtureRevision(t, repo, editor, project.ID, item.ID), false)
	requireDomainError(t, err, http.StatusForbidden, groupActionDenied)
	if after := countPermissionGroupWriteEffects(t, db, admin.TenantID, project.ID); after != before {
		t.Fatalf("inactive group mutated project events or records: %v -> %v", before, after)
	}
	later := saved
	later.Types = slices.Clone(saved.Types)
	later.Types[1].Name = "停用权限组的稳定引用"
	_ = publishDefinitionTemplate(t, repo, admin, space.ID, later)
	config, err := repo.Definition.Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	if config.Revision != 1 {
		t.Fatalf("changing members or group activity unexpectedly adopted a project configuration: %+v", config)
	}
	updateGroup(true, editor.MemberID, observer.MemberID)
	item, err = repo.WorkItems.SetRecordArchived(ctx, workItemActor(editor), project.ID, item.ID, lifecycleFixtureRevision(t, repo, editor, project.ID, item.ID), false)
	must(t, err)
	if item.ArchivedAt != nil {
		t.Fatalf("reactivation did not restore permissions against the current project config: %+v", item)
	}
	assertPermissionGroupRevocationOverlap(t, db, editor, project.ID, group.ID, http.StatusForbidden, groupActionDenied, func(ctx context.Context) error {
		_, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(editor), project.ID, create, "group-revocation-overlap")
		return err
	})
	exerciseGroupDataWriteRevocationOverlap(t, db, repo, admin, editor)
}

func assertPermissionGroupRevocationOverlap(t *testing.T, db *sql.DB, editor testworld.Actor, projectID, groupID string, status int, code string, write func(context.Context) error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	before := countPermissionGroupWriteEffects(t, db, editor.TenantID, projectID)
	// Hold the group writer's row lock while staging a roster removal so the
	// record command's first statement can still see the old membership.
	revocation, err := db.BeginTx(ctx, nil)
	must(t, err)
	defer revocation.Rollback()
	var blocker int
	must(t, revocation.QueryRowContext(ctx, `SELECT pg_backend_pid() FROM tenant_permission_groups
		WHERE (tenant_id,id)=($1,$2) FOR UPDATE`, editor.TenantID, groupID).Scan(&blocker))
	_, err = revocation.ExecContext(ctx, `DELETE FROM tenant_permission_group_members
		WHERE (tenant_id,group_id,member_id)=($1,$2,$3)`, editor.TenantID, groupID, editor.MemberID)
	must(t, err)
	result := make(chan error, 1)
	go func() {
		result <- write(ctx)
	}()

	poll := time.NewTicker(20 * time.Millisecond)
	defer poll.Stop()
	for {
		var waiting bool
		must(t, db.QueryRowContext(ctx, `SELECT EXISTS (
			SELECT 1 FROM pg_stat_activity WHERE $1::int = ANY(pg_blocking_pids(pid)))`, blocker).Scan(&waiting))
		if waiting {
			break
		}
		select {
		case err := <-result:
			t.Fatalf("record command did not wait for group authorization: %v", err)
		case <-ctx.Done():
			t.Fatalf("could not observe record command waiting for group authorization: %v", ctx.Err())
		case <-poll.C:
		}
	}
	must(t, revocation.Commit())
	select {
	case err := <-result:
		requireDomainError(t, err, status, code)
	case <-ctx.Done():
		t.Fatalf("record command did not finish after group revocation: %v", ctx.Err())
	}
	if after := countPermissionGroupWriteEffects(t, db, editor.TenantID, projectID); after != before {
		t.Fatalf("write racing with permission revocation committed side effects: %v -> %v", before, after)
	}
}

func exerciseGroupDataWriteRevocationOverlap(t *testing.T, db *sql.DB, repo *projectfixture.World, admin, editor testworld.Actor) {
	t.Helper()
	ctx := t.Context()
	fieldGroup, err := repo.Identity.CreateTenantPermissionGroup(ctx, testSubject(admin), admin.RequestID, identitybiz.CreateTenantPermissionGroupInput{
		Name: "并发撤销字段写入", MemberIDs: []string{editor.MemberID},
	})
	must(t, err)
	batchGroup, err := repo.Identity.CreateTenantPermissionGroup(ctx, testSubject(admin), admin.RequestID, identitybiz.CreateTenantPermissionGroupInput{
		Name: "并发撤销批量字段写入", MemberIDs: []string{editor.MemberID},
	})
	must(t, err)
	typeGroup, err := repo.Identity.CreateTenantPermissionGroup(ctx, testSubject(admin), admin.RequestID, identitybiz.CreateTenantPermissionGroupInput{
		Name: "并发撤销工作项访问", MemberIDs: []string{editor.MemberID},
	})
	must(t, err)
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "数据授权撤权并发")
	must(t, err)
	draft := configmodel.ProjectDefinition{
		Revision: 1,
		Types: []configmodel.ProjectWorkItemType{
			{ID: "field-restricted", Key: "field-restricted", Name: "字段受限", FieldBindings: []configmodel.ProjectFieldBinding{
				{FieldID: "amount", WriteGroupIDs: []string{fieldGroup.ID}},
				{FieldID: "cost", WriteGroupIDs: []string{batchGroup.ID}},
			}},
			{ID: "type-restricted", Key: "type-restricted", Name: "类型受限", ReadGroupIDs: []string{typeGroup.ID}},
		},
		Fields: []configmodel.ProjectField{
			{ID: "amount", Key: "amount", Name: "金额", Kind: "number"},
			{ID: "cost", Key: "cost", Name: "成本", Kind: "number"},
		},
	}
	release := publishDefinitionTemplate(t, repo, admin, space.ID, draft)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{Name: "数据授权撤权并发", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	record, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(editor), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "field-restricted", Title: "可编辑金额", Values: map[string]json.RawMessage{"amount": json.RawMessage("10")},
	}, "")
	must(t, err)
	config, err := repo.Definition.Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	second, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(editor), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "field-restricted", Title: "另一条可编辑金额",
	}, "")
	must(t, err)
	input := workitemmodel.RecordBatchUpdateInput{ExpectedConfigRevision: config.Revision, IdempotencyKey: "revoke-cost"}
	for _, id := range []string{record.ID, second.ID} {
		current, err := repo.WorkItems.Record(ctx, workItemActor(editor), project.ID, id)
		must(t, err)
		input.Items = append(input.Items, workitemmodel.RecordBatchUpdateItem{ID: id, Revision: current.WorkItemRevision,
			Values: map[string]workitemmodel.RecordBatchFieldChange{"cost": {Set: json.RawMessage("15")}}})
	}
	preview, err := repo.WorkItems.PreviewRecordBatchUpdate(ctx, workItemActor(editor), project.ID, input)
	must(t, err)
	if !preview.CanApply {
		t.Fatalf("batch denied before revocation: %+v", preview)
	}
	input.PreviewHash = preview.PreviewHash
	assertPermissionGroupRevocationOverlap(t, db, editor, project.ID, batchGroup.ID, http.StatusForbidden, "field_write_forbidden", func(ctx context.Context) error {
		_, err := repo.WorkItems.ApplyRecordBatchUpdate(ctx, workItemActor(editor), project.ID, input)
		return err
	})
	for _, row := range input.Items {
		current, err := repo.WorkItems.Record(ctx, workItemActor(admin), project.ID, row.ID)
		must(t, err)
		if current.Values["cost"] != nil {
			t.Fatalf("revoked batch changed %s", row.ID)
		}
	}
	assertPermissionGroupRevocationOverlap(t, db, editor, project.ID, fieldGroup.ID, http.StatusForbidden, "field_write_forbidden", func(ctx context.Context) error {
		_, err := repo.WorkItems.UpdateRecord(ctx, workItemActor(editor), project.ID, record.ID, workitemtx.UpdateRecordTxInput{
			Revision: record.Revision, Values: map[string]json.RawMessage{"amount": json.RawMessage("20")},
		})
		return err
	})
	after, err := repo.WorkItems.Record(ctx, workItemActor(admin), project.ID, record.ID)
	must(t, err)
	if after.Revision != record.Revision || string(after.Values["amount"]) != "10" {
		t.Fatalf("field change committed after group revocation: %+v", after)
	}
	record, err = repo.WorkItems.CreateWorkItem(ctx, workItemActor(editor), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "type-restricted", Title: "可以访问此工作项",
	}, "")
	must(t, err)
	assertPermissionGroupRevocationOverlap(t, db, editor, project.ID, typeGroup.ID, http.StatusNotFound, "record_not_found", func(ctx context.Context) error {
		newTitle := "应拒绝的标题更新"
		_, err := repo.WorkItems.UpdateRecord(ctx, workItemActor(editor), project.ID, record.ID, workitemtx.UpdateRecordTxInput{Revision: record.Revision, Title: &newTitle})
		return err
	})
	after, err = repo.WorkItems.Record(ctx, workItemActor(admin), project.ID, record.ID)
	must(t, err)
	if after.Revision != record.Revision || after.Title != record.Title {
		t.Fatalf("type-restricted record change committed after group revocation: %+v", after)
	}
}

const groupActionDenied = "record_action_forbidden"

func TestTenantPermissionGroupScenariosOnPostgres(t *testing.T) {
	db := pgfixture.Open(t, t.Context())
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	t.Run("tenant permission group management is scoped, revisioned and audited", func(t *testing.T) {
		exerciseTenantPermissionGroupManagement(t, db, world, admin)
	})
	t.Run("tenant permission group actions preserve project, field and workflow restrictions", func(t *testing.T) {
		exerciseTenantPermissionGroupActions(t, db, world, admin)
	})
}

func countPermissionGroupWriteEffects(t *testing.T, db *sql.DB, tenantID, projectID string) [4]int {
	t.Helper()
	var result [4]int
	must(t, db.QueryRowContext(t.Context(), `SELECT
		(SELECT count(*) FROM records WHERE (tenant_id,project_id)=($1,$2)),
		(SELECT count(*) FROM audit_events WHERE (tenant_id,project_id)=($1,$2)),
		(SELECT count(*) FROM event_outbox WHERE (tenant_id,project_id)=($1,$2)),
		(SELECT count(*) FROM task_template_applications WHERE (tenant_id,project_id)=($1,$2))`, tenantID, projectID).
		Scan(&result[0], &result[1], &result[2], &result[3]))
	return result
}
