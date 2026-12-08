package store_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/definitionfixture"
	"ones.local/backend/internal/testworld/workitemfixture"
)

func TestRecordNodeAssigneeRefillOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	const matched, fallback, viewer = "chen", "zhou", "fang"
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(owner), "空节点负责人补齐")
	must(t, err)
	shipmentLine := "shipping-id"
	_, err = definitionServiceForTest(repo).ReplaceSpaceBusinessLines(ctx, definitionActorForTest(owner), space.ID, definitionfixture.ReplaceBusinessLineDirectoryInput{Items: []store.BusinessLineDefinition{
		{ID: shipmentLine, RoutingKey: "shipping", Name: "交付线", Active: true},
	}})
	must(t, err)
	_, err = definitionServiceForTest(repo).ReplaceSpaceBusinessLineNodeGrants(ctx, definitionActorForTest(owner), space.ID, shipmentLine, definitionfixture.ReplaceBusinessLineNodeGrantsInput{
		Grants: []definitionfixture.BusinessLineNodeGrant{{MemberID: owner.MemberID, Role: "super_admin"}},
	})
	must(t, err)

	conditions := func(want bool) []store.ProjectFormCondition {
		value, _ := json.Marshal(want)
		return []store.ProjectFormCondition{{FieldID: "extended", Equals: value}}
	}
	config := nodeFlowConfiguration()
	config.Types[0].BusinessLineForm = &store.ProjectBusinessLineForm{CreateMode: "optional"}
	config.Types[0].VisibilityRules = []store.WorkItemVisibilityRule{{
		ID: "private", Name: "私有交付", Match: "all", Participants: true,
		Conditions: []store.WorkItemVisibilityCondition{{FieldID: "evidence", Operator: "equals", Value: json.RawMessage(`"private"`)}},
	}}
	graph := config.Workflows[0].NodeFlow
	intake, build, verify, ship := &graph.Nodes[0], &graph.Nodes[1], &graph.Nodes[2], &graph.Nodes[4]
	intake.AssigneeMode, intake.RoleIDs, intake.FormID = store.NodeAssigneeModeDirect, nil, ""
	intake.AssigneeDefaults = &store.NodeAssigneeDefaults{
		Mode:     store.NodeAssigneeDefaultsFirstMatch,
		Rules:    []store.NodeAssigneeDefaultRule{{ID: "extended", BindingKey: "extended", Conditions: conditions(true)}},
		Fallback: &store.NodeAssigneeDefaultSource{BindingKey: "routine"},
	}
	build.AssigneeMode, build.RoleIDs = store.NodeAssigneeModeDirect, nil
	build.FormID = "routing-form"
	build.AssigneeDefaults = &store.NodeAssigneeDefaults{
		Mode:  store.NodeAssigneeDefaultsFirstMatch,
		Rules: []store.NodeAssigneeDefaultRule{{ID: "shipping", BusinessLineKey: "shipping", BindingKey: "extended"}},
	}
	verify.AssigneeMode, verify.RoleIDs = store.NodeAssigneeModeRoleScope, []string{"qa", "lead"}
	verify.AssigneeDefaults = &store.NodeAssigneeDefaults{
		Mode: store.NodeAssigneeDefaultsFirstMatch, Fallback: &store.NodeAssigneeDefaultSource{RoleIDs: []string{"qa"}},
	}
	ship.AssigneeMode, ship.RoleIDs = store.NodeAssigneeModeDirect, nil
	ship.AssigneeDefaults = &store.NodeAssigneeDefaults{
		Mode:     store.NodeAssigneeDefaultsFirstMatch,
		Rules:    []store.NodeAssigneeDefaultRule{{ID: "empty", Conditions: conditions(true), BindingKey: "unmapped"}},
		Fallback: &store.NodeAssigneeDefaultSource{BindingKey: "routine"},
	}
	release := publishDefinitionFixture(t, repo, owner, space.ID, config)
	project, err := createProjectFromDefinition(ctx, repo, owner, store.CreateProjectInput{Name: "补齐项目", SpaceID: space.ID}, release.Revision)
	must(t, err)
	for _, memberID := range []string{matched, fallback, viewer} {
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), project.ID, memberID, "editor")
		must(t, err)
	}
	_, err = workItemServiceForTest(repo).ReplaceProjectRoleDefaultBindings(ctx, workItemActorForTest(owner), project.ID, workitemfixture.ReplaceProjectRoleDefaultBindingsInput{
		Bindings: []workitemfixture.ProjectRoleDefaultBinding{
			{Key: "extended", MemberIDs: []string{matched, viewer}}, {Key: "routine", MemberIDs: []string{fallback}},
		},
	})
	must(t, err)
	// The former editor remains in the mapping but cannot receive a node assignment.
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), project.ID, viewer, "viewer")
	must(t, err)

	create := func(title, evidence, line string, extended bool) store.Record {
		t.Helper()
		encodedEvidence, _ := json.Marshal(evidence)
		encodedExtended, _ := json.Marshal(extended)
		item, err := createRecordForTest(repo, ctx, owner, project.ID, store.CreateRecordInput{
			TypeID: "delivery", Title: title, BusinessLineID: line,
			Values: map[string]json.RawMessage{"extended": encodedExtended, "evidence": encodedEvidence},
		}, "")
		must(t, err)
		return item
	}
	readFlow := func(item store.Record) store.RecordNodeFlow {
		t.Helper()
		result, err := repo.RecordNodeFlow(ctx, owner, project.ID, item.ID)
		must(t, err)
		return result
	}
	assertRoster := func(item store.Record, nodeID, state string, expected ...string) {
		t.Helper()
		current := readFlow(item)
		projected := requireNodeState(t, current, nodeID, state).AssigneeIDs
		var storedJSON []byte
		must(t, db.QueryRowContext(ctx, `SELECT COALESCE(jsonb_agg(member_id ORDER BY member_id COLLATE "C"),'[]'::jsonb)
			FROM record_node_assignees a JOIN records r USING (tenant_id, project_id)
			WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3) AND a.record_id=r.id AND a.node_id=$4
				AND a.flow_key=r.flow_key AND a.flow_config_revision=r.flow_config_revision`, owner.TenantID, project.ID, item.ID, nodeID).Scan(&storedJSON))
		var stored []string
		must(t, json.Unmarshal(storedJSON, &stored))
		if !slices.Equal(projected, expected) || !slices.Equal(stored, expected) {
			t.Fatalf("work item %s node %s: stored %v, projected %v, want %v", item.Title, nodeID, stored, projected, expected)
		}
	}
	setRoster := func(item store.Record, nodeID string, members ...string) store.Record {
		t.Helper()
		updated, err := setWorkItemNodeAssignees(repo, ctx, owner, project.ID, item.ID, nodeID, store.SetRecordNodeAssigneesInput{
			Revision: nodeAssigneeFixtureRevision(t, repo, owner, project.ID, item.ID, nodeID, ""), MemberIDs: append([]string{}, members...),
		})
		must(t, err)
		item.Revision = updated.Revision
		return item
	}
	update := func(item store.Record, input store.UpdateRecordInput) store.Record {
		t.Helper()
		input.Revision = item.Revision
		updated, err := updateRecordForTest(repo, ctx, owner, project.ID, item.ID, input)
		must(t, err)
		return updated
	}
	setFields := func(item store.Record, fields map[string]json.RawMessage) store.Record {
		t.Helper()
		return update(item, store.UpdateRecordInput{Values: fields})
	}
	setExtended := func(item store.Record, value string) store.Record {
		t.Helper()
		return setFields(item, map[string]json.RawMessage{"extended": json.RawMessage(value)})
	}
	setRoles := func(item store.Record, roles map[string][]string) store.Record {
		t.Helper()
		return update(item, store.UpdateRecordInput{RoleAssignments: roles})
	}
	setLine := func(item store.Record, line string) store.Record {
		t.Helper()
		return update(item, store.UpdateRecordInput{BusinessLineID: &line})
	}

	item := create("旧版本上的交付", "routine", "", false)
	assertRoster(item, "intake", "active", fallback)
	item = setRoster(item, "intake")
	item = setRoster(item, "ship", owner.MemberID)
	assertRoster(item, "intake", "active")
	item = setFields(item, map[string]json.RawMessage{"evidence": json.RawMessage(`"unrelated edit"`)})
	assertRoster(item, "intake", "active")
	noOp := setExtended(item, "false")
	if noOp.Revision != item.Revision {
		t.Fatalf("a no-op field update advanced revision %d to %d", item.Revision, noOp.Revision)
	}
	assertRoster(noOp, "intake", "active")

	// Adopt a policy with a different winner. The old work item keeps the old node policy.
	draft, err := definitionFixtureDraft(ctx, repo, owner, space.ID)
	must(t, err)
	draft.Workflows[0].NodeFlow.Nodes[0].AssigneeDefaults.Rules[0].BindingKey = "routine"
	newRelease := publishDefinitionFixture(t, repo, owner, space.ID, draft)
	_, err = publishDefinitionFixtureToProject(ctx, repo, owner, project.ID, 1, newRelease.Revision)
	must(t, err)
	newItem := create("新版工作项", "routine", "", true)
	assertRoster(newItem, "intake", "active", fallback)
	priorRevision := item.Revision
	item = setExtended(item, "true")
	assertRoster(item, "intake", "active", matched)
	assertRoster(item, "ship", "inactive", owner.MemberID)
	if item.Revision != priorRevision+1 {
		t.Fatalf("refill changed the revision more than once or escaped the pinned release: %+v", item)
	}
	var updates, refills, publicRedacted int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE event_type='work_item.updated'),
			count(*) FILTER (WHERE event_type='work_item.node_assignees_changed'),
			count(*) FILTER (WHERE event_type='work_item.node_assignees_changed' AND customer_visible
				AND customer_payload->'data'->>'nodeId'='intake' AND NOT (customer_payload->'data' ? 'memberIds'))
		FROM event_outbox WHERE (tenant_id,project_id)=($1,$2) AND payload->'resource'->>'id'=$3
			AND (payload->'resource'->>'revision')::bigint=$4`, owner.TenantID, project.ID, item.ID, item.Revision).Scan(&updates, &refills, &publicRedacted))
	if updates != 1 || refills != 1 || publicRedacted != 1 {
		t.Fatalf("expected one field update and one redacted refill event at revision %d: %d, %d, %d", item.Revision, updates, refills, publicRedacted)
	}
	item = setRoster(item, "intake")
	item = setExtended(item, "false")
	assertRoster(item, "intake", "active", fallback)
	assertRoster(item, "ship", "inactive", owner.MemberID)
	item = setRoles(item, map[string][]string{"lead": {owner.MemberID}})
	assertRoster(item, "verify", "inactive")
	item = setRoles(item, map[string][]string{"lead": {owner.MemberID}, "qa": {fallback}})
	assertRoster(item, "verify", "inactive", fallback)
	item = setRoster(item, "verify")
	item = setRoles(item, map[string][]string{"lead": {matched}, "qa": {fallback}})
	assertRoster(item, "verify", "inactive")
	item = setRoles(item, map[string][]string{"lead": {matched}, "qa": {owner.MemberID}})
	assertRoster(item, "verify", "inactive", owner.MemberID)
	item = setLine(item, "")
	assertRoster(item, "build", "inactive")
	item = setLine(item, shipmentLine)
	assertRoster(item, "build", "inactive", matched)
	if item.BusinessLineID != shipmentLine {
		t.Fatalf("work item moved to wrong line: %q", item.BusinessLineID)
	}

	private := create("受限候选人", "private", "", false)
	private = setLine(private, shipmentLine)
	assertRoster(private, "build", "inactive")
	_, err = readWorkItemRecord(repo, ctx, store.Principal{TenantID: owner.TenantID, MemberID: matched}, project.ID, private.ID)
	requireStatus(t, err, http.StatusNotFound)

	historic := create("已结束的节点", "routine", shipmentLine, false)
	historic = setRoster(historic, "intake")
	finished, err := repo.ActOnRecordNode(ctx, owner, project.ID, historic.ID, "intake", store.RecordNodeActionInput{
		Revision: nodeActionFixtureRevision(t, repo, owner, project.ID, historic.ID, "intake"), Attempt: 1, Action: "override_confirm", Reason: "代为完成没有负责人的节点",
	})
	must(t, err)
	historic.Revision = finished.Revision
	assertRoster(historic, "intake", "completed")
	assertRoster(historic, "verify", "skipped")
	historic = setExtended(historic, "true")
	historic = setRoles(historic, map[string][]string{"qa": {fallback}})
	assertRoster(historic, "intake", "completed")
	assertRoster(historic, "verify", "skipped")

	waiting := create("等待前置节点", "routine", "", false)
	_, err = store.PlanningForTest(repo).UpdateRecordPlanActivityDependencies(ctx, owner, project.ID, waiting.ID, store.UpdateRecordPlanActivityDependenciesInput{
		Revision: planActivityRevisionFixture(t, repo, owner, project.ID, waiting.ID, "node:"+waiting.ID+":build"), TargetID: "node:" + waiting.ID + ":build",
		Set: []store.PlanActivityDependency{{PredecessorID: "node:" + waiting.ID + ":quick", Kind: "finish_to_start"}},
	})
	must(t, err)
	activated, err := repo.ActOnRecordNode(ctx, store.Principal{TenantID: owner.TenantID, MemberID: fallback}, project.ID, waiting.ID, "intake",
		store.RecordNodeActionInput{Revision: nodeActionFixtureRevision(t, repo, store.Principal{TenantID: owner.TenantID, MemberID: fallback}, project.ID, waiting.ID, "intake"), Attempt: 1, Action: "confirm"})
	must(t, err)
	waiting.Revision = activated.Revision
	assertRoster(waiting, "build", "waiting")
	waiting = setLine(waiting, shipmentLine)
	assertRoster(waiting, "build", "waiting", matched)

	submitted := create("节点表单触发补齐", "routine", "", true)
	started, err := repo.ActOnRecordNode(ctx, store.Principal{TenantID: owner.TenantID, MemberID: fallback}, project.ID, submitted.ID, "intake",
		store.RecordNodeActionInput{Revision: nodeActionFixtureRevision(t, repo, store.Principal{TenantID: owner.TenantID, MemberID: fallback}, project.ID, submitted.ID, "intake"), Attempt: 1, Action: "confirm"})
	must(t, err)
	submitted.Revision = started.Revision
	assertRoster(submitted, "ship", "inactive")
	submitted = setRoster(submitted, "build", matched)
	completed, err := repo.ActOnRecordNode(ctx, store.Principal{TenantID: owner.TenantID, MemberID: matched}, project.ID, submitted.ID, "build",
		store.RecordNodeActionInput{Revision: nodeActionFixtureRevision(t, repo, store.Principal{TenantID: owner.TenantID, MemberID: matched}, project.ID, submitted.ID, "build"), Attempt: 1, Action: "confirm",
			Values: map[string]json.RawMessage{"extended": json.RawMessage(`false`)}})
	must(t, err)
	if completed.Revision != submitted.Revision+1 {
		t.Fatalf("node form refill advanced the record by more than one revision: %+v", completed)
	}
	assertRoster(submitted, "ship", "inactive", fallback)

	cleared := create("负责人已清空的工作项", "routine", "", true)
	cleared = setRoster(cleared, "intake")
	cleared = setExtended(cleared, "false")
	assertRoster(cleared, "intake", "active", fallback)

	archived := create("已归档的工作项", "routine", "", false)
	archived = setRoster(archived, "intake")
	archived, err = setWorkItemArchived(repo, ctx, owner, project.ID, archived.ID, lifecycleFixtureRevision(t, repo, owner, project.ID, archived.ID), true)
	must(t, err)
	_, err = updateRecordForTest(repo, ctx, owner, project.ID, archived.ID, store.UpdateRecordInput{
		Revision: archived.Revision, Values: map[string]json.RawMessage{"extended": json.RawMessage(`true`)},
	})
	requireStatus(t, err, http.StatusNotFound)
	archived, err = setWorkItemArchived(repo, ctx, owner, project.ID, archived.ID, lifecycleFixtureRevision(t, repo, owner, project.ID, archived.ID), false)
	must(t, err)
	assertRoster(archived, "intake", "active")
}

func TestBatchUpdatePrechecksNodeAssigneeRefillLimitOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(owner), "节点补填批量预检")
	must(t, err)
	config := nodeFlowConfiguration()
	node := &config.Workflows[0].NodeFlow.Nodes[0]
	node.AssigneeMode, node.RoleIDs = store.NodeAssigneeModeDirect, nil
	node.AssigneeDefaults = &store.NodeAssigneeDefaults{Mode: store.NodeAssigneeDefaultsUnion}
	for _, id := range []string{"first", "second"} {
		node.AssigneeDefaults.Rules = append(node.AssigneeDefaults.Rules, store.NodeAssigneeDefaultRule{
			ID: id, BindingKey: id, Conditions: []store.ProjectFormCondition{{FieldID: "extended", Equals: json.RawMessage(`true`)}},
		})
	}
	release := publishDefinitionFixture(t, repo, owner, space.ID, config)
	project, err := createProjectFromDefinition(ctx, repo, owner, store.CreateProjectInput{Name: "批量更新项目", SpaceID: space.ID}, release.Revision)
	must(t, err)
	_, err = db.ExecContext(ctx, `WITH fixture AS MATERIALIZED (
			SELECT 'refill-member-' || i AS member_id, ('019b76da-a803-7a87-858d-' || lpad(i::text,12,'0'))::uuid AS user_id,
				'Refill member ' || i AS name FROM generate_series(1,52) i
		), accounts AS (
			INSERT INTO users (id,name) SELECT user_id,name FROM fixture RETURNING id
		)
		INSERT INTO tenant_members (tenant_id,id,user_id)
		SELECT $1,fixture.member_id,accounts.id FROM fixture JOIN accounts ON accounts.id=fixture.user_id`, owner.TenantID)
	must(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO project_members (tenant_id,project_id,member_id,role)
		SELECT tenant_id,$2,id,'editor' FROM tenant_members WHERE tenant_id=$1 AND id LIKE 'refill-member-%'`, owner.TenantID, project.ID)
	must(t, err)
	bindings := workitemfixture.ReplaceProjectRoleDefaultBindingsInput{Bindings: []workitemfixture.ProjectRoleDefaultBinding{{Key: "first"}, {Key: "second"}}}
	for i := 1; i <= 52; i++ {
		binding := &bindings.Bindings[(i-1)/26]
		binding.MemberIDs = append(binding.MemberIDs, fmt.Sprintf("refill-member-%d", i))
	}
	saved, err := workItemServiceForTest(repo).ReplaceProjectRoleDefaultBindings(ctx, workItemActorForTest(owner), project.ID, bindings)
	must(t, err)
	item, err := createRecordForTest(repo, ctx, owner, project.ID, store.CreateRecordInput{TypeID: "delivery", Title: "待补填"}, "")
	must(t, err)
	batch := workitemfixture.RecordBatchUpdateInput{ExpectedConfigRevision: saved.ConfigRevision,
		Items:  []store.WorkItemBatchItem{{ID: item.ID, Revision: currentWorkItemRevision(t, repo, owner, project.ID, item.ID)}},
		Values: map[string]json.RawMessage{"extended": json.RawMessage(`true`)},
	}
	preview, err := previewWorkItemBatchUpdate(repo, ctx, owner, project.ID, batch)
	must(t, err)
	if preview.CanApply || preview.PreviewHash != "" || len(preview.Items) != 1 ||
		preview.Items[0].Allowed || preview.Items[0].Code != "node_assignee_default_limit" {
		t.Fatalf("the preview did not reject the 52-member union: %+v", preview)
	}
	_, err = updateRecordForTest(repo, ctx, owner, project.ID, item.ID, store.UpdateRecordInput{Revision: item.Revision, Values: batch.Values})
	requireDomainError(t, err, http.StatusBadRequest, "node_assignee_default_limit")
	current, err := readWorkItemRecord(repo, ctx, owner, project.ID, item.ID)
	must(t, err)
	if current.Revision != item.Revision || len(current.Values["extended"]) != 0 {
		t.Fatalf("the rejected operations persisted part of the update: %+v", current)
	}

	bindings.ExpectedRevision = saved.Revision
	bindings.Bindings[1].MemberIDs = bindings.Bindings[1].MemberIDs[:24]
	_, err = workItemServiceForTest(repo).ReplaceProjectRoleDefaultBindings(ctx, workItemActorForTest(owner), project.ID, bindings)
	must(t, err)
	preview, err = previewWorkItemBatchUpdate(repo, ctx, owner, project.ID, batch)
	must(t, err)
	if !preview.CanApply || preview.PreviewHash == "" {
		t.Fatalf("the preview did not accept the 50-member union: %+v", preview)
	}
	batch.PreviewHash = preview.PreviewHash
	result, err := applyWorkItemBatchUpdate(repo, ctx, owner, project.ID, batch)
	must(t, err)
	flow, err := repo.RecordNodeFlow(ctx, owner, project.ID, item.ID)
	must(t, err)
	assignees := requireNodeState(t, flow, "intake", "active").AssigneeIDs
	current, err = readWorkItemRecord(repo, ctx, owner, project.ID, item.ID)
	must(t, err)
	if current.Revision != item.Revision+1 || len(result.Items) != 1 || result.Items[0].Revision != current.WorkItemRevision || len(assignees) != 50 {
		t.Fatalf("batch apply did not commit an exact-limit roster in one revision: %+v, %d assignees", result, len(assignees))
	}
}

func TestPinnedNodeAssigneeDefaultsRespectFieldReadPolicyOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: owner.TenantID, MemberID: "chen"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(owner), "节点补填字段权限")
	must(t, err)
	config := nodeFlowConfiguration()
	flow := config.Workflows[0].NodeFlow
	for index := range flow.Edges {
		flow.Edges[index].Condition, flow.Edges[index].Otherwise = nil, false
	}
	node := &flow.Nodes[0]
	node.AssigneeMode, node.RoleIDs = store.NodeAssigneeModeDirect, nil
	node.AssigneeDefaults = &store.NodeAssigneeDefaults{Mode: store.NodeAssigneeDefaultsFirstMatch,
		Rules: []store.NodeAssigneeDefaultRule{{ID: "restricted-later", BindingKey: "review",
			Conditions: []store.ProjectFormCondition{{FieldID: "extended", Equals: json.RawMessage(`true`)}}}},
	}
	release := publishDefinitionFixture(t, repo, owner, space.ID, config)
	createProject := func(name string) store.Project {
		t.Helper()
		project, err := createProjectFromDefinition(ctx, repo, owner, store.CreateProjectInput{Name: name, SpaceID: space.ID}, release.Revision)
		must(t, err)
		return project
	}
	retained, unused := createProject("已有节点默认规则的实例"), createProject("无历史实例")
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), retained.ID, editor.MemberID, "editor")
	must(t, err)
	_, err = workItemServiceForTest(repo).ReplaceProjectRoleDefaultBindings(ctx, workItemActorForTest(owner), retained.ID, workitemfixture.ReplaceProjectRoleDefaultBindingsInput{
		Bindings: []workitemfixture.ProjectRoleDefaultBinding{{Key: "review", MemberIDs: []string{editor.MemberID}}},
	})
	must(t, err)
	item, err := createRecordForTest(repo, ctx, owner, retained.ID, store.CreateRecordInput{TypeID: "delivery", Title: "历史固定流程实例"}, "")
	must(t, err)

	draft, err := definitionFixtureDraft(ctx, repo, owner, space.ID)
	must(t, err)
	draft.Workflows[0].NodeFlow.Nodes[0].AssigneeDefaults = nil
	draft.Types[0].FieldBindings[0].ReadRoleIDs = []string{"lead"}
	target := publishDefinitionFixture(t, repo, owner, space.ID, draft)
	preview, err := previewDefinitionFixturePublication(ctx, repo, owner, retained.ID, target.Revision)
	must(t, err)
	if !slices.ContainsFunc(preview.Issues, func(issue store.ConfigurationIssue) bool {
		return issue.Code == "restricted_pinned_node_condition_field"
	}) {
		t.Fatalf("adoption preview missed a condition referenced only by a pinned assignee rule: %+v", preview)
	}
	_, err = publishDefinitionFixtureToProject(ctx, repo, owner, retained.ID, 1, target.Revision)
	requireDomainError(t, err, http.StatusConflict, "restricted_pinned_node_condition_field")
	_, err = publishDefinitionFixtureToProject(ctx, repo, owner, unused.ID, 1, target.Revision)
	must(t, err)

	// An older deployment could have adopted this restriction before the compatibility check existed.
	_, err = db.ExecContext(ctx, `UPDATE field_defs SET read_role_ids=ARRAY['lead']
		WHERE (tenant_id,project_id,type_id,id)=($1,$2,'delivery','extended')`, owner.TenantID, retained.ID)
	must(t, err)
	_, err = updateRecordForTest(repo, ctx, owner, retained.ID, item.ID, store.UpdateRecordInput{
		Revision: item.Revision, Values: map[string]json.RawMessage{"extended": json.RawMessage(`true`)},
	})
	must(t, err)
	current, err := readWorkItemRecord(repo, ctx, editor, retained.ID, item.ID)
	must(t, err)
	nodeFlow, err := repo.RecordNodeFlow(ctx, editor, retained.ID, item.ID)
	must(t, err)
	var refillEvents int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM audit_events
		WHERE (tenant_id,project_id,resource_id,event_type)=($1,$2,$3,'work_item.node_assignees_changed')`,
		owner.TenantID, retained.ID, item.ID).Scan(&refillEvents))
	if _, exposed := current.Values["extended"]; exposed || refillEvents != 0 ||
		len(requireNodeState(t, nodeFlow, "intake", "active").AssigneeIDs) != 0 {
		t.Fatalf("current field policy did not suppress an unsafe historical rule, events=%d, fields=%v", refillEvents, current.Values)
	}
}
