package automation

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/outbox"
	automationtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/automation"
	notificationtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/notification"
)

func TestRuleManagementTransactionOnPostgres(t *testing.T) {
	db := openAutomationTestDB(t)
	ctx := t.Context()
	const tenant, space, project, ruleID = "automation-test", "space", "project", "check-record"
	execAutomation(t, db, `INSERT INTO tenants (id,slug,name) VALUES ($1,$1,$1)`, tenant)
	member := seedAutomationMember(t, db, tenant, "owner")
	actor := automationmodel.Actor{TenantID: member.TenantID(), MemberID: member.MemberID(), RequestID: "rule-management-test"}
	execAutomation(t, db, `INSERT INTO spaces (tenant_id,id,name) VALUES ($1,$2,$2)`, tenant, space)
	execAutomation(t, db, `INSERT INTO projects (tenant_id,id,name,space_id) VALUES ($1,$2,$2,$3)`, tenant, project, space)
	execAutomation(t, db, `INSERT INTO applications (id,tenant_id,name,visibility,scopes)
        VALUES ('app',$1,'Rule test','private',ARRAY['work_items:write'])`, tenant)
	execAutomation(t, db, `INSERT INTO application_installations (tenant_id,id,application_id,authorized_scopes,secret_digest)
        VALUES ($1,'install','app',ARRAY['work_items:write'],decode(repeat('00',32),'hex'))`, tenant)
	execAutomation(t, db, `INSERT INTO application_project_grants (tenant_id,installation_id,project_id,role)
        VALUES ($1,'install',$2,'editor')`, tenant, project)
	mustAutomation(t, platformdb.NewTxManager(db).ReadWrite(ctx, func(tx *sql.Tx) error {
		for _, event := range []struct {
			id              string
			customerPayload []byte
		}{{"visible", []byte(`{"event_id":"visible"}`)}, {"internal", nil}} {
			if err := outbox.AppendProjectAuditAndOutboxTx(ctx, tx, outbox.ProjectAuditAndOutboxEntry{
				EventID: event.id, TenantID: tenant, ProjectID: project, ActorMemberID: actor.MemberID,
				RequestID: "rule-management-test", EventType: "project.config_published", SchemaVersion: 1,
				ResourceType: "project_config", ResourceID: project, OccurredAt: time.Now().UTC(),
				Details: []byte(`{}`), Payload: []byte(`{}`), CustomerPayload: event.customerPayload,
			}); err != nil {
				return err
			}
		}
		return nil
	}))

	cancellationFailed := errors.New("cancel delivery fixture")
	var allowCancellation bool
	service := NewService(db, automationtx.Collaborators{
		AuthorizeConfiguration: func(ctx context.Context, tx *sql.Tx, principal automationmodel.Actor, id string, write bool) (int64, error) {
			if principal != actor || id != project {
				return 0, errs.Forbidden("project_admin_required", "project admin required")
			}
			if write {
				var locked string
				if err := tx.QueryRowContext(ctx, `SELECT id FROM projects WHERE (tenant_id,id)=($1,$2) FOR UPDATE`,
					principal.TenantID, id).Scan(&locked); err != nil {
					return 0, err
				}
			}
			return 1, nil
		},
		LockExecutorGrant: func(ctx context.Context, tx *sql.Tx, tenantID, projectID, installationID string, revision int64) (int64, int64, error) {
			var id int64
			err := tx.QueryRowContext(ctx, `SELECT authorization_id FROM application_project_grants
                WHERE (tenant_id,project_id,installation_id)=($1,$2,$3) AND ($4=0 OR authorization_id=$4) FOR SHARE`,
				tenantID, projectID, installationID, revision).Scan(&id)
			return id, 0, err
		},
		ValidateDefinition: func(context.Context, *sql.Tx, string, string, int64, automationmodel.AutomationTrigger, string, []automationmodel.AutomationCondition, []automationmodel.AutomationAction) error {
			return nil
		},
		AppendRuleEvent: func(ctx context.Context, tx *sql.Tx, principal automationmodel.Actor, projectID, eventType, id string, revision int64, _ map[string]any) error {
			_, err := tx.ExecContext(ctx, `INSERT INTO audit_events (id,tenant_id,project_id,actor_member_id,request_id,event_type,resource_type,resource_id,resource_revision,details)
                VALUES ($1,$2,$3,$4,$5,$1,'automation_rule',$6,$7,'{}')`,
				eventType, principal.TenantID, projectID, principal.MemberID, principal.RequestID, id, revision)
			return err
		},
	}, notificationtx.Writer{
		CancelRuleChannelDeliveries: func(ctx context.Context, tx *sql.Tx, tenantID, projectID, id string) error {
			// This sees the uncommitted tombstone only on the caller's transaction.
			var removed bool
			if err := tx.QueryRowContext(ctx, `SELECT deleted_at IS NOT NULL FROM automation_rules
                WHERE (tenant_id,project_id,id)=($1,$2,$3)`, tenantID, projectID, id).Scan(&removed); err != nil {
				return err
			}
			if !removed {
				return errors.New("cancellation did not share the rule transaction")
			}
			if !allowCancellation {
				return cancellationFailed
			}
			return nil
		},
	})

	input := automationmodel.AutomationRuleInput{
		Name: "  Check record  ", Enabled: true, InstallationID: "install",
		Trigger: automationmodel.AutomationTrigger{EventType: "work_item.created", TypeID: "record"},
		Actions: []automationmodel.AutomationAction{{Kind: "create_record", TypeID: "record", Title: "Review"}},
	}
	created, err := service.PutAutomationRule(ctx, actor, project, ruleID, input)
	mustAutomation(t, err)
	if created.Revision != 1 || !created.Enabled || created.Name != "Check record" {
		t.Fatalf("unexpected initial revision: %+v", created)
	}
	for _, invalid := range []struct {
		actions any
		state   string
	}{
		{nil, "23502"},
		{`[]`, platformdb.SQLStateCheckViolation},
		{`[` + strings.Repeat(`{"kind":"set_fields"},`, 10) + `{"kind":"set_fields"}]`, platformdb.SQLStateCheckViolation},
		{`[{"kind":"set_fields"},{"kind":"send_metric_digest"}]`, platformdb.SQLStateCheckViolation},
	} {
		_, err := db.ExecContext(ctx, `UPDATE automation_rule_revisions SET actions=$4::jsonb
			WHERE (tenant_id,project_id,rule_id,revision)=($1,$2,$3,1)`, tenant, project, ruleID, invalid.actions)
		if state, _ := platformdb.SQLState(err); state != invalid.state {
			t.Fatalf("updating event rule actions to %v: got %v, want SQLSTATE %s", invalid.actions, err, invalid.state)
		}
	}
	var sequence, visibleSequence int64
	mustAutomation(t, db.QueryRowContext(ctx, `SELECT last_position FROM automation_rule_progress
        WHERE (tenant_id,project_id,rule_id,rule_revision)=($1,$2,$3,1)`, tenant, project, ruleID).Scan(&sequence))
	mustAutomation(t, db.QueryRowContext(ctx, `SELECT stream_sequence FROM event_log_positions
		WHERE (tenant_id,scope_kind,scope_id,event_id)=($1,'project',$2,'visible')`, tenant, project).Scan(&visibleSequence))
	if sequence != visibleSequence {
		t.Fatalf("start sequence = %d, want customer-visible sequence %d", sequence, visibleSequence)
	}

	_, err = service.PutAutomationRule(ctx, actor, project, ruleID, input)
	requireAutomationTestError(t, err, http.StatusConflict, "stale_revision")
	paused, err := service.PauseAutomationRule(ctx, actor, project, ruleID, 1)
	mustAutomation(t, err)
	if paused.Revision != 2 || paused.Enabled {
		t.Fatalf("unexpected paused revision: %+v", paused)
	}
	previous, err := service.GetAutomationRuleRevision(ctx, actor, project, ruleID, 1)
	mustAutomation(t, err)
	if previous.Revision != 1 || !previous.Enabled {
		t.Fatalf("pause changed historical revision: %+v", previous)
	}

	if err := service.DeleteAutomationRule(ctx, actor, project, ruleID, 2); !errors.Is(err, cancellationFailed) {
		t.Fatalf("delete failed with %v, want cancellation error", err)
	}
	listed, err := service.ListAutomationRules(ctx, actor, project)
	mustAutomation(t, err)
	if len(listed) != 1 || listed[0].Revision != 2 {
		t.Fatalf("failed cancellation did not roll back delete: %+v", listed)
	}
	allowCancellation = true
	mustAutomation(t, service.DeleteAutomationRule(ctx, actor, project, ruleID, 2))
	_, err = service.GetAutomationRule(ctx, actor, project, ruleID)
	requireAutomationTestError(t, err, http.StatusNotFound, "automation_rule_not_found")
	_, err = service.GetAutomationRuleRevision(ctx, actor, project, ruleID, 2)
	mustAutomation(t, err)
	_, err = service.PutAutomationRule(ctx, actor, project, ruleID, input)
	requireAutomationTestError(t, err, http.StatusConflict, "automation_rule_deleted")

	var events int
	mustAutomation(t, db.QueryRowContext(ctx, `SELECT count(*) FROM audit_events WHERE
        (tenant_id,project_id,resource_type,resource_id)=($1,$2,'automation_rule',$3)`, tenant, project, ruleID).Scan(&events))
	if events != 3 {
		t.Fatalf("rule audit events = %d, want create, pause, and delete", events)
	}
}

func requireAutomationTestError(t *testing.T, err error, status int, code string) {
	t.Helper()
	problem, ok := errs.As(err)
	if !ok || problem.Status != status || problem.Code != code {
		t.Fatalf("got error %v, want status %d and code %s", err, status, code)
	}
}
