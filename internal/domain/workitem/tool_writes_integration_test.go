package workitem_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/domain/workitem"
	"ones.local/backend/internal/eventkit"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/testworld/workitemfixture"
	"ones.local/backend/internal/workitemkit"
)

func TestToolWriteGuardsOnPostgres(t *testing.T) {
	db := openWorkItemTestDB(t)
	ctx := t.Context()
	execWI(t, db, `INSERT INTO tenants (id,name,slug) VALUES ('org','Tenant','org')`)
	human := seedMember(t, db, "org", "user")
	execWI(t, db, `INSERT INTO tenant_members (tenant_id,id,kind,name) VALUES ('org','robot','agent','Robot')`)
	agent, err := authz.NewMemberSubject("org", "robot")
	mustWI(t, err)
	subject, err := authz.NewAgentDelegatedSubject(agent, human.Subject, "proj", "run", 1)
	mustWI(t, err)
	execWI(t, db, `INSERT INTO spaces (tenant_id,id,name) VALUES ('org','space','Space')`)
	execWI(t, db, `INSERT INTO projects (tenant_id,id,name,space_id) VALUES ('org','proj','Project','space')`)
	execWI(t, db, `INSERT INTO project_config_revisions (tenant_id,project_id,revision,snapshot,definition)
		SELECT 'org','proj',v,'{}',jsonb_build_object(
			'types',jsonb_build_array(jsonb_build_object('id','shot','planDeliverables','{"fieldIds":["gate"]}'::jsonb,
				'fieldBindings',jsonb_build_array('{"fieldId":"note"}'::jsonb,'{"fieldId":"gate"}'::jsonb,
					CASE WHEN v=1 THEN '{"fieldId":"protected","writeRoleIds":["artist"]}'::jsonb
						ELSE '{"fieldId":"protected"}'::jsonb END))),
			'fields','[{"id":"note","kind":"text"},{"id":"gate","kind":"text"},{"id":"protected","kind":"text"}]'::jsonb)
		FROM generate_series(1,2) v`)
	execWI(t, db, `UPDATE projects SET current_config_revision=2 WHERE id='proj'`)
	execWI(t, db, `INSERT INTO project_members (tenant_id,project_id,member_id,role)
		VALUES ('org','proj','user','editor'),('org','proj','robot','editor')`)
	execWI(t, db, `INSERT INTO entity_types (tenant_id,project_id,id,key,name)
		VALUES ('org','proj','shot','shot','Shot')`)
	execWI(t, db, `INSERT INTO field_defs (tenant_id,project_id,type_id,id,key,name,kind)
		SELECT 'org','proj','shot',id,id,id,kind FROM
		(VALUES ('note','text'),('gate','text'),('protected','text'),('file','attachment'),('link','url')) f(id,kind)`)
	execWI(t, db, `INSERT INTO project_record_flows (tenant_id,project_id,config_revision,type_id,flow_key,snapshot)
		VALUES ('org','proj',1,'shot','approval','{
		"initialStatusId":"todo","statuses":[{"id":"todo","category":"todo"},{"id":"review","category":"in_progress"},
			{"id":"fake","name":"待审","category":"done"},{"id":"archive","category":"in_progress","archiveOnEnter":true}],
		"transitions":[{"from":"todo","to":"review","formId":"submit","roleIds":["artist"]},
			{"from":"todo","to":"fake"},{"from":"todo","to":"archive"}],
		"forms":{"submit":{"id":"submit","fields":[{"id":"note","kind":"text","required":true}]}}}')`)
	id := uuid.Must(uuid.NewV7()).String()
	execWI(t, db, `INSERT INTO records (tenant_id,project_id,id,type_id,title,config_revision,flow_key)
		VALUES ('org','proj',$1,'shot','Shot',1,'approval')`, id)
	execWI(t, db, `INSERT INTO record_assignees (tenant_id,project_id,record_id,member_id)
		VALUES ('org','proj',$1,'robot')`, id)
	execWI(t, db, `INSERT INTO record_role_assignments (tenant_id,project_id,record_id,role_id,member_id)
		VALUES ('org','proj',$1,'artist','robot')`, id)
	var events []string
	var ids []string
	svc := workitem.NewService(platformdb.NewTxManager(db), workitemfixture.RecordWrites(),
		workitem.WithSearchWriter(&recordingSearchWriter{}),
		workitem.WithProjectEvents(workitemkit.ProjectEventWriterFunc(func(
			ctx context.Context, tx *sql.Tx, actor workitemkit.Actor, project, event string, resource workitemkit.ProjectEventResource, data any,
		) error {
			if !workitemkit.IsToolWrite(ctx) || actor.Subject != agent || actor.RequestID != "request" || project != "proj" {
				t.Fatal("lost delegated event origin")
			}
			events = append(events, event)
			e, _, err := eventkit.WriteProjectEventTx(ctx, tx, eventkit.ProjectEventWrite{
				TenantID: actor.TenantID(), ProjectID: project, Type: event, RequestID: actor.RequestID,
				Actor: eventkit.ProjectEventActor{Kind: "member", MemberID: actor.MemberID()}, Resource: resource, Data: data,
			})
			ids = append(ids, e.EventID)
			return err
		})))
	readRevision := func() string {
		t.Helper()
		tx, err := db.BeginTx(ctx, nil)
		mustWI(t, err)
		defer func() { mustWI(t, tx.Rollback()) }()
		got, err := svc.ReadToolTx(ctx, tx, subject, workitemkit.ToolReadInput{Tool: "record_read", RecordID: id})
		mustWI(t, err)
		return got.Record.WorkItemRevision
	}
	edge := workitemkit.ToolEdge{TypeID: "shot", FlowKey: "approval", FlowConfigRevision: 1, From: "todo", To: "review"}
	write := func(in workitemkit.ToolWriteInput, edges ...workitemkit.ToolEdge) error {
		t.Helper()
		return platformdb.NewTxManager(db).ReadWrite(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `SELECT id FROM projects WHERE tenant_id='org' AND id='proj' FOR UPDATE`)
			mustWI(t, err)
			_, err = tx.ExecContext(ctx, `SELECT id FROM records WHERE id=$1 FOR NO KEY UPDATE`, id)
			mustWI(t, err)
			return svc.WriteToolTx(ctx, tx, subject, "request", id, edges, in)
		})
	}
	values := func(field string) map[string]json.RawMessage {
		return map[string]json.RawMessage{field: json.RawMessage(`"updated"`)}
	}
	comment := workitemkit.ToolWriteInput{Tool: "comment_add", Body: "@user"}
	mustWI(t, write(comment))
	var mentions int
	mustWI(t, db.QueryRowContext(ctx, `SELECT count(*) FROM record_comment_mentions`).Scan(&mentions))
	if mentions != 0 || !slices.Equal(events, []string{"work_item.comment_created"}) {
		t.Fatalf("recursive comment trigger: %d %v", mentions, events)
	}

	events = nil
	rev := readRevision()
	patch := workitemkit.ToolWriteInput{Tool: "record_patch", Values: values("note"), WorkItemRevision: rev}
	transition := workitemkit.ToolWriteInput{Tool: "record_transition", To: "review", WorkItemRevision: rev}
	invalidPatch := patch
	invalidPatch.Values = values("name\x00")
	requireWIErr(t, write(invalidPatch), http.StatusUnprocessableEntity, "invalid_arguments")
	for _, field := range []string{"file", "link", "status", "assigneeIds", "gate", "protected"} {
		for _, in := range []workitemkit.ToolWriteInput{patch, transition} {
			if in.Tool == "record_patch" {
				in.Values = values(field)
			} else {
				in.Form = values(field)
			}
			if err := write(in, edge); err == nil {
				t.Fatalf("wrote %q via %s", field, in.Tool)
			}
		}
	}
	// Even a malformed server-side grant cannot bless a terminal/archiving edge.
	for _, to := range []string{"fake", "archive", "unknown"} {
		bad, in := edge, transition
		bad.To, in.To = to, to
		requireWIErr(t, write(in, bad), http.StatusForbidden, "agent_write_forbidden")
	}
	stale := edge
	stale.FlowConfigRevision++
	requireWIErr(t, write(transition, stale), http.StatusForbidden, "agent_write_forbidden")
	requireWIErr(t, write(transition, edge), http.StatusForbidden, "transition_role_required")
	execWI(t, db, `INSERT INTO record_role_assignments (tenant_id,project_id,record_id,role_id,member_id)
		VALUES ('org','proj',$1,'artist','user')`, id)
	requireWIErr(t, write(transition, edge), http.StatusBadRequest, "transition_required_field")
	execWI(t, db, `UPDATE entity_types SET action_policy='{"update":{"assignees":true}}'`)
	requireWIErr(t, write(patch), http.StatusForbidden, "record_action_forbidden")
	execWI(t, db, `UPDATE entity_types SET action_policy=NULL`)
	execWI(t, db, `UPDATE project_record_flows SET snapshot=snapshot || '{"nodeFlow":{"nodes":[{"id":"check","autoCompleteOnDeliverables":true,"planDeliverables":{"fieldIds":["note"]}}]}}'`)
	requireWIErr(t, write(transition, edge), http.StatusForbidden, "agent_write_forbidden")
	requireWIErr(t, write(patch), http.StatusForbidden, "agent_write_forbidden")
	execWI(t, db, `UPDATE project_record_flows SET snapshot=snapshot-'nodeFlow'`)
	// A timer can observe the new status or field without consuming an event.
	execWI(t, db, `INSERT INTO applications (id,tenant_id,name,visibility,scopes)
		VALUES ('app','org','Timer','private','{work_items:write}')`)
	execWI(t, db, `INSERT INTO application_installations (tenant_id,id,application_id,authorized_scopes,secret_digest)
		VALUES ('org','install','app','{work_items:write}',decode(repeat('00',32),'hex'))`)
	execWI(t, db, `WITH rule AS (
		INSERT INTO automation_rules (tenant_id,project_id,id,current_revision)
			VALUES ('org','proj','timer',1) RETURNING id
		)
		INSERT INTO automation_rule_revisions
			(tenant_id,project_id,rule_id,revision,name,installation_id,authorization_id,enabled,
			trigger,conditions,action,start_position,created_by_member_id)
		SELECT 'org','proj',id,1,'Close when idle','install',1,true,
			'{"eventType":"work_item.dwell_elapsed","typeId":"shot","statusId":"review","dwell":{"source":"status","durationMinutes":5}}',
			'[]','{"kind":"transition_status","to":"fake"}',0,'user' FROM rule`)
	requireWIErr(t, write(transition, edge), http.StatusForbidden, "agent_write_forbidden")
	execWI(t, db, `UPDATE automation_rule_revisions SET trigger='{"eventType":"work_item.date_reached","typeId":"shot"}'`)
	requireWIErr(t, write(patch), http.StatusForbidden, "agent_write_forbidden")
	execWI(t, db, `UPDATE automation_rule_revisions SET enabled=false`)
	if len(events) != 0 {
		t.Fatalf("events emitted on rejection: %v", events)
	}
	mustWI(t, write(patch))
	requireWIErr(t, write(patch), http.StatusConflict, "stale_revision")
	patch.WorkItemRevision = readRevision()
	requireWIErr(t, write(patch), http.StatusUnprocessableEntity, "no_changes")
	transition.WorkItemRevision = patch.WorkItemRevision
	transition.Form = map[string]json.RawMessage{"note": json.RawMessage(`"ready"`)}
	mustWI(t, write(transition, edge))
	if !slices.Equal(events, []string{"work_item.updated", "work_item.updated", "work_item.status_changed"}) {
		t.Fatalf("unexpected committed events: %v", events)
	}
	var status, note string
	mustWI(t, db.QueryRowContext(ctx, `SELECT status,attributes->>'note' FROM records WHERE id=$1`, id).Scan(&status, &note))
	if status != "review" || note != "ready" {
		t.Fatalf("wrong final state: %s %s", status, note)
	}
	replay := func(event string, in workitemkit.ToolWriteInput, edges ...workitemkit.ToolEdge) error {
		t.Helper()
		tx, err := db.BeginTx(ctx, nil)
		mustWI(t, err)
		defer func() { mustWI(t, tx.Rollback()) }()
		return svc.RecheckToolTx(ctx, tx, subject, id, event, edges, in)
	}
	patch.WorkItemRevision = rev
	mustWI(t, replay(ids[0], comment))
	mustWI(t, replay(ids[1], patch))
	mustWI(t, replay(ids[3], transition, edge))
	requireWIErr(t, replay(ids[3], transition, stale), http.StatusForbidden, "agent_write_forbidden")
	requireWIErr(t, replay(ids[2], transition, edge), http.StatusForbidden, "agent_write_forbidden")
	execWI(t, db, `UPDATE field_defs SET write_role_ids='{private}' WHERE id='note'`)
	requireWIErr(t, replay(ids[1], patch), http.StatusForbidden, "agent_write_forbidden")
	requireWIErr(t, replay(ids[3], transition, edge), http.StatusForbidden, "agent_write_forbidden")
	execWI(t, db, `UPDATE field_defs SET write_role_ids='{}' WHERE id='note'`)
	execWI(t, db, `DELETE FROM record_role_assignments WHERE member_id='user'`)
	requireWIErr(t, replay(ids[3], transition, edge), http.StatusForbidden, "agent_write_forbidden")
	execWI(t, db, `UPDATE project_members SET role='viewer' WHERE member_id='robot'`)
	requireWIErr(t, replay(ids[0], comment), http.StatusForbidden, "agent_write_forbidden")
	execWI(t, db, `UPDATE project_members SET role='editor' WHERE member_id='robot'`)
	if len(ids) != 4 {
		t.Fatalf("receipt replay emitted an event: %v", ids)
	}
	execWI(t, db, `UPDATE records SET status='fake' WHERE id=$1`, id)
	requireWIErr(t, write(comment), http.StatusForbidden, "agent_write_forbidden")
	execWI(t, db, `UPDATE records SET status='todo',archived_at=now() WHERE id=$1`, id)
	requireWIErr(t, write(comment), http.StatusNotFound, "record_not_found")
}
