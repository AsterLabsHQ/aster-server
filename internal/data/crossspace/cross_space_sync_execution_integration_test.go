package crossspace_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestCrossSpaceSyncRefillsNodeAssigneesOnPostgres(t *testing.T) {
	ctx := t.Context()
	trace := &pgfixture.QueryTrace{}
	db := pgfixture.OpenWithTracer(t, ctx, trace)
	world := projectfixture.New(db)
	crossSpace := world.CrossSpace
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	newProject := func(name string, config configmodel.ProjectDefinition) definitionmodel.Project {
		t.Helper()
		space, err := world.Definition.CreateSpace(ctx, definitionActor(owner), name)
		must(t, err)
		project, err := createConfiguredProject(ctx, world.Definition, owner, configmodel.CreateProjectInput{Name: name, SpaceID: space.ID}, config)
		must(t, err)
		return project
	}

	source := newProject("发送验证条件", projectfixture.NodeFlowDefinition())
	targetConfig := projectfixture.NodeFlowDefinition()
	for i := range 2 {
		node := &targetConfig.Workflows[0].NodeFlow.Nodes[i]
		node.AssigneeMode, node.RoleIDs = configengine.NodeAssigneeModeDirect, nil
		node.AssigneeDefaults = &configmodel.NodeAssigneeDefaults{Mode: configengine.NodeAssigneeDefaultsFirstMatch,
			Rules: []configmodel.NodeAssigneeDefaultRule{{ID: "full-verification", BindingKey: "verification-owners",
				Conditions: []configmodel.ProjectFormCondition{{FieldID: "extended", Equals: json.RawMessage(`true`)}}}},
		}
	}
	target := newProject("接收验证条件", targetConfig)
	_, err := world.WorkItems.ReplaceProjectRoleDefaultBindings(ctx, workItemActor(owner), target.ID, workitemmodel.ReplaceProjectRoleDefaultBindingsInput{
		Bindings: []workitemmodel.ProjectRoleDefaultBinding{{Key: "verification-owners", MemberIDs: []string{owner.MemberID}}},
	})
	must(t, err)
	relation, err := crossSpace.CreateCrossSpaceRelation(ctx, crossSpaceActor(owner), source.SpaceID, crossspacemodel.CreateCrossSpaceRelationInput{
		Name: "验证条件联动", ReverseName: "验证条件联动来源",
		Source: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: source.SpaceID, ProjectID: source.ID, TypeID: "delivery", WorkflowIDs: []string{"delivery-flow"}},
		Target: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: target.SpaceID, ProjectID: target.ID, TypeID: "delivery", WorkflowIDs: []string{"delivery-flow"}},
	})
	must(t, err)
	relation, err = crossSpace.AcceptCrossSpaceRelation(ctx, crossSpaceActor(owner), target.SpaceID, relation.ID, relation.Revision)
	must(t, err)
	const direction = crossspacemodel.CrossSpaceSyncSourceToTarget
	grant, err := crossSpace.SetCrossSpaceSyncGrant(ctx, crossSpaceActor(owner), source.SpaceID, relation.ID, direction, crossspacemodel.CrossSpaceSyncGrantInput{
		Enabled: true, WorkflowIDs: []string{"delivery-flow"}, FieldIDs: []string{"extended"},
	})
	must(t, err)
	_, err = crossSpace.SetCrossSpaceSyncRule(ctx, crossSpaceActor(owner), target.SpaceID, relation.ID, direction, crossspacemodel.CrossSpaceSyncRuleInput{
		Enabled: true, ExpectedGrantRevision: grant.Grant.Revision,
		Mappings: []crossspacemodel.CrossSpaceSyncFieldMapping{{SourceFieldID: "extended", TargetFieldID: "extended"}},
	})
	must(t, err)
	from, err := world.WorkItems.CreateWorkItem(ctx, workItemActor(owner), source.ID, workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "来源"}, "")
	must(t, err)
	to, err := world.WorkItems.CreateWorkItem(ctx, workItemActor(owner), target.ID, workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "目标"}, "")
	must(t, err)
	_, err = crossSpace.CreateCrossSpaceRecordLink(ctx, crossSpaceActor(owner), source.ID, from.ID, crossspacemodel.CreateCrossSpaceRecordLinkInput{
		RelationID: relation.ID, TargetProjectID: target.ID, TargetRecordID: to.ID,
	})
	must(t, err)

	assertRosters := func(want []string) {
		t.Helper()
		flow, err := world.Nodes.RecordNodeFlow(ctx, workItemActor(owner), target.ID, to.ID)
		must(t, err)
		found := 0
		for _, node := range flow.Nodes {
			if node.NodeID == "intake" || node.NodeID == "build" {
				found++
				if !slices.Equal(node.AssigneeIDs, want) {
					t.Fatalf("%s assignees = %v, want %v", node.NodeID, node.AssigneeIDs, want)
				}
			}
		}
		if found != 2 {
			t.Fatalf("found %d target nodes, want two", found)
		}
	}
	assertRosters(nil)
	_, err = world.WorkItems.UpdateRecord(ctx, workItemActor(owner), source.ID, from.ID, workitemtx.UpdateRecordTxInput{
		Revision: from.Revision, Values: map[string]json.RawMessage{"extended": json.RawMessage(`true`)},
	})
	must(t, err)
	var worked bool
	statements, err := trace.Capture(func() error {
		var runErr error
		worked, runErr = crossSpace.RunNextCrossSpaceSync(ctx)
		return runErr
	})
	must(t, err)
	var projectModes []string
	for _, statement := range statements {
		if !strings.HasPrefix(statement.SQL, "SELECT space_id, project_scope_is_active") {
			continue
		}
		switch {
		case strings.HasSuffix(statement.SQL, "FOR SHARE SKIP LOCKED"):
			projectModes = append(projectModes, "share")
		case strings.HasSuffix(statement.SQL, "FOR UPDATE SKIP LOCKED"):
			projectModes = append(projectModes, "exclusive")
		}
	}
	if !slices.Equal(projectModes, []string{"share", "exclusive"}) {
		t.Fatalf("node refills acquired project modes %v, want shared discovery followed by exclusive execution", projectModes)
	}
	runs, err := crossSpace.ListCrossSpaceSyncRuns(ctx, crossSpaceActor(owner), target.SpaceID, relation.ID, direction, crossspacemodel.ReceiptPageQuery{})
	must(t, err)
	if !worked || len(runs.Items) != 1 || runs.Items[0].Status != "succeeded" || runs.Items[0].Code != "applied" {
		t.Fatalf("target condition did not apply: ran=%v receipts=%+v", worked, runs.Items)
	}
	assertRosters([]string{owner.MemberID})
	actual, err := world.WorkItems.Record(ctx, workItemActor(owner), target.ID, to.ID)
	must(t, err)
	if actual.Revision != to.Revision+1 || string(actual.Values["extended"]) != "true" {
		t.Fatalf("refill did not share target field revision: %+v", actual)
	}
	jobID := runs.Items[0].ID
	var validAudits, redactedAudits, updates int
	must(t, db.QueryRowContext(ctx, `SELECT
		count(*) FILTER (WHERE a.event_type='work_item.node_assignees_changed'
			AND a.resource_revision=$5 AND a.details->>'nodeId' IN ('intake','build')
			AND a.details->'previousMemberIds'='[]'::jsonb AND a.details->'memberIds'=jsonb_build_array($6::text)
			AND o.payload->'actor'->>'kind'='system' AND o.payload->'actor'->>'crossSpaceSyncJobId'=$4),
		count(*) FILTER (WHERE a.event_type='work_item.node_assignees_changed'
			AND NOT (o.customer_payload ? 'actor')
			AND o.customer_payload->'data' ? 'nodeId' AND NOT (o.customer_payload->'data' ? 'memberIds')),
		count(*) FILTER (WHERE a.event_type='work_item.updated' AND a.resource_revision=$5)
		FROM audit_events a JOIN event_outbox o ON o.event_id=a.id
		WHERE (a.tenant_id,a.project_id,a.resource_id,a.actor_cross_space_sync_job_id)=($1,$2,$3,$4)`,
		owner.TenantID, target.ID, to.ID, jobID, actual.Revision, owner.MemberID).Scan(&validAudits, &redactedAudits, &updates))
	if validAudits != 2 || redactedAudits != 2 || updates != 1 {
		t.Fatalf("expected two scoped, redacted refill events and one update, got %d, %d, %d", validAudits, redactedAudits, updates)
	}
	worked, err = crossSpace.RunNextCrossSpaceSync(ctx)
	must(t, err)
	if worked {
		t.Fatal("a derived refill enqueued another cross-space sync")
	}
}

func TestCrossSpaceSyncExecutionOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	crossSpace := world.CrossSpace
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	observer := testworld.Actor{TenantID: owner.TenantID, MemberID: "zhou"}
	const forward = crossspacemodel.CrossSpaceSyncSourceToTarget
	const reverse = crossspacemodel.CrossSpaceSyncTargetToSource
	newProject := func(name string, fields ...configmodel.ProjectField) definitionmodel.Project {
		t.Helper()
		space, err := world.Definition.CreateSpace(ctx, definitionActor(owner), name+"空间")
		must(t, err)
		draft := projectfixture.SampleDefinition()
		for _, field := range fields {
			draft.Fields = append(draft.Fields, field)
			draft.Types[0].FieldBindings = append(draft.Types[0].FieldBindings, configmodel.ProjectFieldBinding{FieldID: field.ID})
		}
		project, err := createConfiguredProject(ctx, world.Definition, owner, configmodel.CreateProjectInput{Name: name, SpaceID: space.ID}, draft)
		must(t, err)
		return project
	}
	source := newProject("联动发送", configmodel.ProjectField{ID: "send-tags", Key: "send-tags", Name: "来源分类", Kind: "multi_select",
		Options: []configmodel.Option{{ID: "one", Label: "一"}, {ID: "two", Label: "二"}}})
	target := newProject("联动接收", configmodel.ProjectField{ID: "receive-tags", Key: "receive-tags", Name: "接收分类", Kind: "multi_select",
		Options: []configmodel.Option{{ID: "uno", Label: "第一类"}, {ID: "dos", Label: "第二类"}}},
		configmodel.ProjectField{ID: "receive-note", Key: "receive-note", Name: "接收备注", Kind: "text"})
	_, err := world.Definition.SetSpaceMember(ctx, definitionActor(owner), target.SpaceID, observer.MemberID, "admin")
	must(t, err)
	relation, err := crossSpace.CreateCrossSpaceRelation(ctx, crossSpaceActor(owner), source.SpaceID, crossspacemodel.CreateCrossSpaceRelationInput{
		Name: "联动执行关系", ReverseName: "反向联动执行关系",
		Source: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: source.SpaceID, ProjectID: source.ID, TypeID: "bug", WorkflowIDs: []string{"regular"}},
		Target: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: target.SpaceID, ProjectID: target.ID, TypeID: "bug", WorkflowIDs: []string{"regular"}},
	})
	must(t, err)
	relation, err = crossSpace.AcceptCrossSpaceRelation(ctx, crossSpaceActor(owner), target.SpaceID, relation.ID, relation.Revision)
	must(t, err)
	grantInput := crossspacemodel.CrossSpaceSyncGrantInput{Enabled: true, WorkflowIDs: []string{"regular"}, FieldIDs: []string{"evidence", "send-tags"}}
	grant, err := crossSpace.SetCrossSpaceSyncGrant(ctx, crossSpaceActor(owner), source.SpaceID, relation.ID, forward, grantInput)
	must(t, err)
	ruleInput := crossspacemodel.CrossSpaceSyncRuleInput{Enabled: true, ExpectedGrantRevision: grant.Grant.Revision,
		Mappings: []crossspacemodel.CrossSpaceSyncFieldMapping{
			{SourceFieldID: "evidence", TargetFieldID: "receive-note"},
			{SourceFieldID: "send-tags", TargetFieldID: "receive-tags", Options: map[string]string{"one": "uno", "two": "dos"}},
		}}
	rule, err := crossSpace.SetCrossSpaceSyncRule(ctx, crossSpaceActor(owner), target.SpaceID, relation.ID, forward, ruleInput)
	must(t, err)
	reverseGrant, err := crossSpace.SetCrossSpaceSyncGrant(ctx, crossSpaceActor(owner), target.SpaceID, relation.ID, reverse,
		crossspacemodel.CrossSpaceSyncGrantInput{Enabled: true, WorkflowIDs: []string{"regular"}, FieldIDs: []string{"receive-tags"}})
	must(t, err)
	_, err = crossSpace.SetCrossSpaceSyncRule(ctx, crossSpaceActor(owner), source.SpaceID, relation.ID, reverse, crossspacemodel.CrossSpaceSyncRuleInput{
		Enabled: true, ExpectedGrantRevision: reverseGrant.Grant.Revision, Mappings: []crossspacemodel.CrossSpaceSyncFieldMapping{
			{SourceFieldID: "receive-tags", TargetFieldID: "send-tags", Options: map[string]string{"uno": "one", "dos": "two"}},
		},
	})
	must(t, err)
	from, err := world.WorkItems.CreateWorkItem(ctx, workItemActor(owner), source.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "来源项"}, "")
	must(t, err)
	to, err := world.WorkItems.CreateWorkItem(ctx, workItemActor(owner), target.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "接收项",
		Values: map[string]json.RawMessage{"receive-note": json.RawMessage(`"seed"`), "evidence": json.RawMessage(`"unrelated"`)}}, "")
	must(t, err)
	connect := func() crossspacemodel.CrossSpaceRecordLink {
		t.Helper()
		link, err := crossSpace.CreateCrossSpaceRecordLink(ctx, crossSpaceActor(owner), source.ID, from.ID, crossspacemodel.CreateCrossSpaceRecordLinkInput{
			RelationID: relation.ID, TargetProjectID: target.ID, TargetRecordID: to.ID,
		})
		must(t, err)
		return link
	}
	edge := connect()
	runs := func(actor testworld.Actor, spaceID, direction string) []crossspacemodel.CrossSpaceSyncRun {
		t.Helper()
		page, err := crossSpace.ListCrossSpaceSyncRuns(ctx, crossSpaceActor(actor), spaceID, relation.ID, direction, crossspacemodel.ReceiptPageQuery{})
		must(t, err)
		return page.Items
	}
	assertTarget := func(fields map[string]string) {
		t.Helper()
		current, err := world.WorkItems.Record(ctx, workItemActor(owner), target.ID, to.ID)
		must(t, err)
		for id, raw := range fields {
			var actual, expected any
			must(t, json.Unmarshal(current.Values[id], &actual))
			must(t, json.Unmarshal([]byte(raw), &expected))
			if !reflect.DeepEqual(actual, expected) {
				t.Fatalf("target field %s = %s, want %s", id, current.Values[id], raw)
			}
		}
	}
	update := func(projectID string, record *workitemmodel.Record, fields map[string]json.RawMessage) {
		t.Helper()
		current, err := world.WorkItems.Record(ctx, workItemActor(owner), projectID, record.ID)
		must(t, err)
		*record, err = world.WorkItems.UpdateRecord(ctx, workItemActor(owner), projectID, record.ID, workitemtx.UpdateRecordTxInput{Revision: current.Revision, Values: fields})
		must(t, err)
	}
	latest := func() crossspacemodel.CrossSpaceSyncRun {
		t.Helper()
		items := runs(owner, target.SpaceID, forward)
		if len(items) == 0 {
			t.Fatal("expected a forward receipt")
		}
		return items[0]
	}
	consume := func(want bool) {
		t.Helper()
		worked, err := crossSpace.RunNextCrossSpaceSync(ctx)
		must(t, err)
		if worked != want {
			t.Fatalf("sync worker ran = %v, want %v", worked, want)
		}
	}
	consume(false)
	setWorkerProjectRecycled(t, ctx, db, owner, target.ID, true)
	update(source.ID, &from, map[string]json.RawMessage{"evidence": json.RawMessage(`"not queued"`)})
	var queued int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM cross_space_sync_jobs
		WHERE (tenant_id, relation_id) = ($1, $2)`, owner.TenantID, relation.ID).Scan(&queued))
	if queued != 0 {
		t.Fatalf("sync queued %d job(s) for a recycled receiver", queued)
	}
	setWorkerProjectRecycled(t, ctx, db, owner, target.ID, false)
	setWorkerSpaceRecycled(t, ctx, db, owner, target.SpaceID, true)
	update(source.ID, &from, map[string]json.RawMessage{"evidence": json.RawMessage(`"space not queued"`)})
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM cross_space_sync_jobs
		WHERE (tenant_id, relation_id) = ($1, $2)`, owner.TenantID, relation.ID).Scan(&queued))
	if queued != 0 {
		t.Fatalf("sync queued %d job(s) into a recycled space", queued)
	}
	setWorkerSpaceRecycled(t, ctx, db, owner, target.SpaceID, false)
	update(source.ID, &from, map[string]json.RawMessage{"evidence": json.RawMessage(`"shared note"`), "send-tags": json.RawMessage(`["one","two"]`)})
	job := latest()
	if job.Status != "pending" || job.Attempts != 0 || job.FinishedAt != nil {
		t.Fatalf("source write did not create a pending run: %+v", job)
	}
	publishCrossSpaceTestModule(t, world, owner, source, "bug")
	publishCrossSpaceTestModule(t, world, owner, target, "bug")
	assertTarget(map[string]string{"receive-note": `"seed"`})
	_, err = crossSpace.ListCrossSpaceSyncRuns(ctx, crossSpaceActor(owner), source.SpaceID, relation.ID, forward, crossspacemodel.ReceiptPageQuery{})
	requireDomainError(t, err, http.StatusForbidden, "cross_space_sync_side_forbidden")
	// Receipts belong to the receiving project, so a space administrator outside it cannot list them.
	_, err = crossSpace.ListCrossSpaceSyncRuns(ctx, crossSpaceActor(observer), target.SpaceID, relation.ID, forward, crossspacemodel.ReceiptPageQuery{})
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	for _, projectID := range []string{source.ID, target.ID} {
		setWorkerProjectRecycled(t, ctx, db, owner, projectID, true)
		consume(false)
		var status string
		var attempts int
		must(t, db.QueryRowContext(ctx, `SELECT status, attempts FROM cross_space_sync_jobs
			WHERE (tenant_id, id) = ($1, $2)`, owner.TenantID, job.ID).Scan(&status, &attempts))
		if status != "pending" || attempts != 0 {
			t.Fatalf("recycling changed queued sync work: status=%s attempts=%d", status, attempts)
		}
		setWorkerProjectRecycled(t, ctx, db, owner, projectID, false)
	}
	for _, spaceID := range []string{source.SpaceID, target.SpaceID} {
		setWorkerSpaceRecycled(t, ctx, db, owner, spaceID, true)
		consume(false)
		var status string
		var attempts int
		must(t, db.QueryRowContext(ctx, `SELECT status, attempts FROM cross_space_sync_jobs
			WHERE (tenant_id, id) = ($1, $2)`, owner.TenantID, job.ID).Scan(&status, &attempts))
		if status != "pending" || attempts != 0 {
			t.Fatalf("space recycling changed queued sync work: status=%s attempts=%d", status, attempts)
		}
		setWorkerSpaceRecycled(t, ctx, db, owner, spaceID, false)
	}
	consume(true)
	assertTarget(map[string]string{"receive-note": `"shared note"`, "receive-tags": `["uno","dos"]`, "evidence": `"unrelated"`})
	if done := latest(); done.ID != job.ID || done.Status != "succeeded" || done.Code != "applied" || done.Attempts != 1 || done.FinishedAt == nil {
		t.Fatalf("applied run did not preserve its pending identity: %+v", done)
	}
	if reverseRuns := runs(owner, source.SpaceID, reverse); len(reverseRuns) != 0 {
		t.Fatalf("sync writeback fed the enabled reverse rule: %+v", reverseRuns)
	}
	consume(false)
	var customerPayload, internalPayload []byte
	var systemOnly bool
	must(t, db.QueryRowContext(ctx, `SELECT a.actor_member_id IS NULL AND a.actor_application_id IS NULL AND a.actor_installation_id IS NULL,
		o.customer_payload, o.payload FROM audit_events a JOIN event_outbox o ON o.event_id=a.id
		WHERE (a.tenant_id,a.project_id,a.resource_id,a.actor_cross_space_sync_job_id,a.event_type)=($1,$2,$3,$4,'work_item.updated')`,
		owner.TenantID, target.ID, to.ID, job.ID).Scan(&systemOnly, &customerPayload, &internalPayload))
	var customer struct {
		Data struct {
			FieldIDs []string `json:"fieldIds"`
		} `json:"data"`
	}
	must(t, json.Unmarshal(customerPayload, &customer))
	if !systemOnly || !bytes.Contains(internalPayload, []byte(job.ID)) ||
		!reflect.DeepEqual(customer.Data.FieldIDs, []string{"receive-note", "receive-tags"}) {
		t.Fatalf("unexpected writeback audit or public projection: %s", customerPayload)
	}
	_, err = db.ExecContext(ctx, `UPDATE audit_events SET resource_id=$3
		WHERE (tenant_id,actor_cross_space_sync_job_id)=($1,$2)`, owner.TenantID, job.ID, from.ID)
	var invalidEndpoint *pgconn.PgError
	if !errors.As(err, &invalidEndpoint) || invalidEndpoint.Code != "23503" ||
		invalidEndpoint.ConstraintName != "audit_events_cross_space_sync_job_fk" {
		t.Fatalf("audit accepted a valid UUID outside the job's target endpoint: %v", err)
	}
	for _, private := range []string{job.ID, source.ID, from.ID, relation.ID, edge.ID, "shared note", "send-tags"} {
		if bytes.Contains(customerPayload, []byte(private)) {
			t.Fatalf("customer sync audit leaked %q: %s", private, customerPayload)
		}
	}
	update(source.ID, &from, map[string]json.RawMessage{"evidence": json.RawMessage(`"ABA-A"`), "send-tags": json.RawMessage(`["two"]`)})
	older := latest()
	update(source.ID, &from, map[string]json.RawMessage{"evidence": json.RawMessage(`"ABA-B"`)})
	update(source.ID, &from, map[string]json.RawMessage{"evidence": json.RawMessage(`"ABA-A"`)})
	consume(true)
	assertTarget(map[string]string{"receive-note": `"shared note"`, "receive-tags": `["dos"]`})
	for _, receipt := range runs(owner, target.SpaceID, forward) {
		if receipt.ID == older.ID && (receipt.Status != "succeeded" || receipt.Code != "partially_applied") {
			t.Fatalf("pending ABA discarded the unrelated field or applied the old value: %+v", receipt)
		}
	}
	consume(true)
	assertTarget(map[string]string{"receive-note": `"shared note"`})
	consume(true)
	assertTarget(map[string]string{"receive-note": `"ABA-A"`})
	if done := latest(); done.Status != "succeeded" {
		t.Fatalf("newest eligible run did not apply: %+v", done)
	}
	update(source.ID, &from, map[string]json.RawMessage{"evidence": json.RawMessage(`"queued before target edit"`)})
	update(target.ID, &to, map[string]json.RawMessage{"receive-note": json.RawMessage(`"receiver edit"`)})
	consume(true)
	assertTarget(map[string]string{"receive-note": `"receiver edit"`})
	if done := latest(); done.Status != "skipped" || done.Code != "target_field_changed" {
		t.Fatalf("receiver edit did not win: %+v", done)
	}
	update(source.ID, &from, map[string]json.RawMessage{"evidence": json.RawMessage(`"queued before revoke"`)})
	beforeRevoke := latest()
	revoked, err := crossSpace.SetCrossSpaceSyncGrant(ctx, crossSpaceActor(owner), source.SpaceID, relation.ID, forward, crossspacemodel.CrossSpaceSyncGrantInput{ExpectedRevision: grant.Grant.Revision})
	must(t, err)
	update(source.ID, &from, map[string]json.RawMessage{"evidence": json.RawMessage(`"edited while revoked"`)})
	if done := latest(); done.ID != beforeRevoke.ID {
		t.Fatalf("edit made during revocation queued a job: %+v", done)
	}
	grantInput.ExpectedRevision = revoked.Grant.Revision
	grant, err = crossSpace.SetCrossSpaceSyncGrant(ctx, crossSpaceActor(owner), source.SpaceID, relation.ID, forward, grantInput)
	must(t, err)
	ruleInput.ExpectedRevision = rule.Rule.Revision
	ruleInput.ExpectedGrantRevision = grant.Grant.Revision
	_, err = crossSpace.SetCrossSpaceSyncRule(ctx, crossSpaceActor(owner), target.SpaceID, relation.ID, forward, ruleInput)
	must(t, err)
	consume(true)
	if done := latest(); done.Status != "skipped" || done.Code != "authorization_changed" {
		t.Fatalf("reauthorization replayed an older consent generation or exposed a later edit: %+v", done)
	}
	update(source.ID, &from, map[string]json.RawMessage{"evidence": json.RawMessage(`"queued before deletion"`)})
	beforeRecovery := latest()
	must(t, crossSpace.DeleteCrossSpaceRecordLink(ctx, crossSpaceActor(owner), source.ID, from.ID, edge.ID))
	from, err = world.WorkItems.Record(ctx, workItemActor(owner), source.ID, from.ID)
	must(t, err)
	must(t, world.WorkItems.DeleteRecord(ctx, workItemActor(owner), source.ID, from.ID, from.WorkItemRevision))
	_, err = world.WorkItems.RestoreRecordFromRecycleBin(ctx, workItemActor(owner), source.ID, from.ID, recycleRevision(t, world, owner, source.ID, from.ID))
	must(t, err)
	edge = connect()
	consume(true)
	if done := latest(); done.ID != beforeRecovery.ID || done.Status != "skipped" || done.Code != "work_item_recovered_since_event" {
		t.Fatalf("recovered endpoint allowed a job from before deletion: %+v", done)
	}
	assertTarget(map[string]string{"receive-note": `"receiver edit"`})
	consume(false)
	update(source.ID, &from, map[string]json.RawMessage{"evidence": json.RawMessage(`"queued before unlink"`)})
	oldEdge := latest()
	must(t, crossSpace.DeleteCrossSpaceRecordLink(ctx, crossSpaceActor(owner), source.ID, from.ID, edge.ID))
	if replacement := connect(); replacement.ID == edge.ID {
		t.Fatal("the replacement edge reused a historical identity")
	}
	consume(true)
	if done := latest(); done.ID != oldEdge.ID || done.Status != "skipped" || done.Code != "link_unavailable" {
		t.Fatalf("replacement link replayed or removed the older edge receipt: %+v", done)
	}
	assertTarget(map[string]string{"receive-note": `"receiver edit"`})
	consume(false)
	noteAccessDefinition := func(projectID, fieldID string, restricted bool) configmodel.ProjectDefinition {
		t.Helper()
		draft := readProjectDefinition(t, world, owner, projectID)
		for i := range draft.Types[0].FieldBindings {
			if draft.Types[0].FieldBindings[i].FieldID == fieldID {
				draft.Types[0].FieldBindings[i].ReadRoleIDs = nil
				if restricted {
					draft.Types[0].FieldBindings[i].ReadRoleIDs = []string{"qa"}
				}
				return draft
			}
		}
		t.Fatalf("missing field binding %s", fieldID)
		return configmodel.ProjectDefinition{}
	}
	// A definition change takes effect when it is published to the source project.
	adoptSource := func(config configmodel.ProjectDefinition) {
		t.Helper()
		_, err := publishProjectDefinition(ctx, world.Definition, owner, source.ID, config)
		must(t, err)
	}
	update(source.ID, &from, map[string]json.RawMessage{"evidence": json.RawMessage(`"queued before definition restriction"`)})
	oldDefinition := latest()
	adoptSource(noteAccessDefinition(source.ID, "evidence", true))
	update(source.ID, &from, map[string]json.RawMessage{"evidence": json.RawMessage(`"edited during definition restriction"`)})
	if done := latest(); done.ID != oldDefinition.ID {
		t.Fatalf("origin project with a still-public older configuration queued during publication restriction: %+v", done)
	}
	adoptSource(noteAccessDefinition(source.ID, "evidence", false))
	consume(true)
	if done := latest(); done.ID != oldDefinition.ID || done.Status != "skipped" || done.Code != "definition_changed" {
		t.Fatalf("restoring a source field replayed an older publication epoch: %+v", done)
	}
	// The target project's own definition decides whether its field can receive values.
	closedTarget := noteAccessDefinition(target.ID, "receive-note", true)
	_, err = publishProjectDefinition(ctx, world.Definition, owner, target.ID, closedTarget)
	must(t, err)
	update(source.ID, &from, map[string]json.RawMessage{"evidence": json.RawMessage(`"edited while the target field is restricted"`)})
	if done := latest(); done.ID != oldDefinition.ID {
		t.Fatalf("a restricted target field queued a sync job: %+v", done)
	}
	openTarget := noteAccessDefinition(target.ID, "receive-note", false)
	_, err = publishProjectDefinition(ctx, world.Definition, owner, target.ID, openTarget)
	must(t, err)
	update(source.ID, &from, map[string]json.RawMessage{"evidence": json.RawMessage(`"queued before target change"`)})
	oldTargetConfig := latest()
	if oldTargetConfig.Status != "pending" || oldTargetConfig.ID == oldDefinition.ID {
		t.Fatalf("expected a new job under the open target definition: %+v", oldTargetConfig)
	}
	_, err = publishProjectDefinition(ctx, world.Definition, owner, target.ID, closedTarget)
	must(t, err)
	consume(true)
	// Restricting the mapped target field leaves the queued job without a usable target definition.
	if done := latest(); done.ID != oldTargetConfig.ID || done.Status != "skipped" || done.Code != "definition_unavailable" {
		t.Fatalf("a target definition change replayed a job made under the earlier target ACL: %+v", done)
	}
	_, err = publishProjectDefinition(ctx, world.Definition, owner, target.ID, openTarget)
	must(t, err)
	update(source.ID, &from, map[string]json.RawMessage{"evidence": json.RawMessage(`"queued before relation revocation"`)})
	oldRelation := latest()
	_, err = crossSpace.RevokeCrossSpaceRelation(ctx, crossSpaceActor(owner), source.SpaceID, relation.ID, relation.Revision)
	must(t, err)
	consume(true)
	if done := latest(); done.ID != oldRelation.ID || done.Status != "skipped" || done.Code != "relation_unavailable" {
		t.Fatalf("relation revocation failed to keep and stop the pending receipt: %+v", done)
	}
	assertTarget(map[string]string{"receive-note": `"receiver edit"`})
	consume(false)
	history, err := world.WorkItems.RecordHistory(ctx, workItemActor(owner), target.ID, to.ID, workitemmodel.RecordPageQuery{})
	must(t, err)
	for _, entry := range history.Items {
		if entry.Actor.Kind == "system" && entry.Type == "work_item.updated" && strings.TrimSpace(entry.Actor.ID) != "" {
			return
		}
	}
	t.Fatal("record history did not render a synced write as a system operation")
}

func TestCrossSpaceSyncSkipsTerminatedAndFrozenTargetOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	crossSpace := world.CrossSpace
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	const forward = crossspacemodel.CrossSpaceSyncSourceToTarget

	newProject := func(name string) definitionmodel.Project {
		t.Helper()
		space, err := world.Definition.CreateSpace(ctx, definitionActor(owner), name+"空间")
		must(t, err)
		project, err := createConfiguredProject(ctx, world.Definition, owner, configmodel.CreateProjectInput{Name: name, SpaceID: space.ID}, projectfixture.SampleDefinition())
		must(t, err)
		return project
	}
	source := newProject("终止冻结同步源")
	target := newProject("终止冻结同步目标")
	relation, err := crossSpace.CreateCrossSpaceRelation(ctx, crossSpaceActor(owner), source.SpaceID, crossspacemodel.CreateCrossSpaceRelationInput{
		Name: "终止冻结同步", ReverseName: "终止冻结反向同步",
		Source: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: source.SpaceID, ProjectID: source.ID, TypeID: "bug", WorkflowIDs: []string{"regular"}},
		Target: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: target.SpaceID, ProjectID: target.ID, TypeID: "bug", WorkflowIDs: []string{"regular"}},
	})
	must(t, err)
	relation, err = crossSpace.AcceptCrossSpaceRelation(ctx, crossSpaceActor(owner), target.SpaceID, relation.ID, relation.Revision)
	must(t, err)
	grant, err := crossSpace.SetCrossSpaceSyncGrant(ctx, crossSpaceActor(owner), source.SpaceID, relation.ID, forward, crossspacemodel.CrossSpaceSyncGrantInput{
		Enabled: true, WorkflowIDs: []string{"regular"}, FieldIDs: []string{"evidence"},
	})
	must(t, err)
	_, err = crossSpace.SetCrossSpaceSyncRule(ctx, crossSpaceActor(owner), target.SpaceID, relation.ID, forward, crossspacemodel.CrossSpaceSyncRuleInput{
		Enabled: true, ExpectedGrantRevision: grant.Grant.Revision,
		Mappings: []crossspacemodel.CrossSpaceSyncFieldMapping{{SourceFieldID: "evidence", TargetFieldID: "evidence"}},
	})
	must(t, err)
	from, err := world.WorkItems.CreateWorkItem(ctx, workItemActor(owner), source.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "源缺陷"}, "")
	must(t, err)
	to, err := world.WorkItems.CreateWorkItem(ctx, workItemActor(owner), target.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "bug", Title: "目标缺陷", Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"初始"`)},
	}, "")
	must(t, err)
	_, err = crossSpace.CreateCrossSpaceRecordLink(ctx, crossSpaceActor(owner), source.ID, from.ID, crossspacemodel.CreateCrossSpaceRecordLinkInput{
		RelationID: relation.ID, TargetProjectID: target.ID, TargetRecordID: to.ID,
	})
	must(t, err)

	targetRev := func() workitemmodel.WorkItemRevision {
		t.Helper()
		rec, err := world.WorkItems.Record(ctx, workItemActor(owner), target.ID, to.ID)
		must(t, err)
		return rec.WorkItemRevision
	}
	syncAndExpectSkip := func(sourceVal, wantCode string) {
		t.Helper()
		cur, err := world.WorkItems.Record(ctx, workItemActor(owner), source.ID, from.ID)
		must(t, err)
		_, err = world.WorkItems.UpdateRecord(ctx, workItemActor(owner), source.ID, from.ID, workitemtx.UpdateRecordTxInput{
			Revision: cur.Revision, Values: map[string]json.RawMessage{"evidence": json.RawMessage(sourceVal)},
		})
		must(t, err)
		worked, err := crossSpace.RunNextCrossSpaceSync(ctx)
		must(t, err)
		if !worked {
			t.Fatalf("expected sync worker to settle job for %s", wantCode)
		}
		worked, err = crossSpace.RunNextCrossSpaceSync(ctx)
		must(t, err)
		if worked {
			t.Fatalf("sync worker retried instead of settling %s", wantCode)
		}
		page, err := crossSpace.ListCrossSpaceSyncRuns(ctx, crossSpaceActor(owner), target.SpaceID, relation.ID, forward, crossspacemodel.ReceiptPageQuery{})
		must(t, err)
		if len(page.Items) == 0 || page.Items[0].Status != "skipped" || page.Items[0].Code != wantCode ||
			page.Items[0].Attempts != 1 || page.Items[0].FinishedAt == nil {
			t.Fatalf("expected skipped/%s receipt, got %+v", wantCode, page.Items)
		}
		after, err := world.WorkItems.Record(ctx, workItemActor(owner), target.ID, to.ID)
		must(t, err)
		if string(after.Values["evidence"]) != `"初始"` {
			t.Fatalf("blocked sync mutated target field to %s", after.Values["evidence"])
		}
	}

	_, err = world.WorkItems.FreezeRecord(ctx, workItemActor(owner), target.ID, to.ID, workitemmodel.FreezeRecordInput{Revision: targetRev()})
	must(t, err)
	syncAndExpectSkip(`"冻结期同步"`, "record_frozen")

	_, err = world.WorkItems.TerminateRecord(ctx, workItemActor(owner), target.ID, to.ID, workitemmodel.TerminateRecordInput{Revision: targetRev()})
	must(t, err)
	syncAndExpectSkip(`"终止期同步"`, "record_terminated")
}
