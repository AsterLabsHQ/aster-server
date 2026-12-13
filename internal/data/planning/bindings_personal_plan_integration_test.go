package planning_test

import (
	"context"
	"database/sql"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/planning"
	platformschema "github.com/AsterLabsHQ/aster-server/internal/data/schema"
	planningtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/planning"
)

func TestDateRuleBindingsAndPersonalPlanDomainOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()

	conn := openPlanningTestDB(t, ctx)
	if err := platformschema.Migrate(ctx, conn, planning.SeedBuiltinHolidayCalendars); err != nil {
		t.Fatalf("migrate planning test db: %v", err)
	}

	const tenantID = "tenant-bind"
	const spaceID = "space-bind"
	const mainProjectID = "proj-main"
	const peerProjectID = "proj-peer"

	if _, err := conn.ExecContext(ctx, `INSERT INTO tenants (id, slug, name) VALUES ($1, $1, 'Bindings Tenant')`, tenantID); err != nil {
		t.Fatal(err)
	}
	createMember := func(memberID string) planningmodel.Actor {
		t.Helper()
		userID, err := platformid.NewString()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := conn.ExecContext(ctx, `INSERT INTO users (id, name, status) VALUES ($1::uuid, $2, 'active')`, userID, memberID); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.ExecContext(ctx, `INSERT INTO tenant_members (tenant_id, id, user_id, name, kind) VALUES ($1, $2, $3::uuid, $2, 'human')`, tenantID, memberID, userID); err != nil {
			t.Fatal(err)
		}
		sub, err := authz.NewMemberSubject(tenantID, memberID)
		if err != nil {
			t.Fatal(err)
		}
		return planningmodel.Actor{Subject: sub, RequestID: "req-" + memberID}
	}

	admin := createMember("admin-m")
	ownerA := createMember("owner-a")
	ownerB := createMember("owner-b")
	viewer := createMember("viewer-m")

	if _, err := conn.ExecContext(ctx, `INSERT INTO spaces (tenant_id, id, name) VALUES ($1, $2, 'Bindings Space')`, tenantID, spaceID); err != nil {
		t.Fatal(err)
	}
	for _, pID := range []string{mainProjectID, peerProjectID} {
		if _, err := conn.ExecContext(ctx, `INSERT INTO projects (tenant_id, id, space_id, name) VALUES ($1, $2, $3, $2)`, tenantID, pID, spaceID); err != nil {
			t.Fatal(err)
		}
		definitionJSON := `{"workflows":[{"id":"delivery","nodeFlow":{"crossProjectDateRulePresets":[{"id":"p1","peerKey":"upstream","nodeId":"intake","direction":"peer_to_local","sourceDate":"finish","targetDate":"start"}]}}]}`
		if _, err := conn.ExecContext(ctx, `INSERT INTO project_config_revisions (tenant_id, project_id, revision, snapshot, definition) VALUES ($1, $2, 1, '{}'::jsonb, $3::jsonb)`, tenantID, pID, definitionJSON); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.ExecContext(ctx, `UPDATE projects SET current_config_revision = 1 WHERE tenant_id = $1 AND id = $2`, tenantID, pID); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.ExecContext(ctx, `INSERT INTO project_members (tenant_id, project_id, member_id, role) VALUES
			($1, $2, 'admin-m', 'admin'),
			($1, $2, 'owner-a', 'editor'),
			($1, $2, 'owner-b', 'editor'),
			($1, $2, 'viewer-m', 'viewer')`, tenantID, pID); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.ExecContext(ctx, `INSERT INTO entity_types (tenant_id, project_id, id, key, name) VALUES ($1, $2, 'delivery', 'delivery', 'Delivery')`, tenantID, pID); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.ExecContext(ctx, `INSERT INTO project_record_flows (tenant_id, project_id, config_revision, type_id, flow_key, snapshot) VALUES ($1, $2, 1, 'delivery', 'delivery', '{"initialStatusId":"todo","statuses":[{"id":"todo","name":"Todo","category":"todo"}],"transitions":[]}'::jsonb)`, tenantID, pID); err != nil {
			t.Fatal(err)
		}
	}

	peerRecordID, err := platformid.NewString()
	if err != nil {
		t.Fatal(err)
	}
	localRecordID, err := platformid.NewString()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO records (tenant_id, project_id, id, type_id, title, status, config_revision, flow_key, created_by_member_id) VALUES
		($1, $2, $3, 'delivery', 'Peer item', 'todo', 1, 'delivery', 'admin-m'),
		($1, $4, $5, 'delivery', 'Local item', 'todo', 1, 'delivery', 'admin-m')`,
		tenantID, peerProjectID, peerRecordID, mainProjectID, localRecordID); err != nil {
		t.Fatal(err)
	}

	var emittedEvents []string
	events := planningtx.ProjectEventWriterFunc(func(_ context.Context, _ *sql.Tx, _ planningmodel.Actor, projectID, eventType, resourceType, resourceID string, revision int64, _ any) error {
		emittedEvents = append(emittedEvents, eventType+":"+projectID+":"+resourceType+":"+resourceID)
		return nil
	})

	allowPeerEndpoint := true
	baselineMinutes := 240
	recRev := planningmodel.WorkItemRevision(strings.Repeat("a", 64))
	txManager := platformdb.NewTxManager(conn)
	svc := planning.NewService(txManager, planning.WorkTimeCollaborators{},
		planning.WithProjectEvents(events),
		planning.WithDateRuleBindingsCollaborators(planningtx.DateRuleBindingsCollaborators{
			VerifyEndpoint: func(_ context.Context, _ *sql.Tx, _ planningmodel.Actor, endpoint planningmodel.CrossProjectPlanEndpoint, _ bool) (planningmodel.DateRuleBindingVersion, error) {
				if !allowPeerEndpoint || endpoint.ProjectID != peerProjectID || endpoint.RootRecordID != peerRecordID {
					return planningmodel.DateRuleBindingVersion{}, planningmodel.ProjectCrossProjectDateRuleBindingUnavailable()
				}
				return planningmodel.DateRuleBindingVersion{ConfigRevision: 1, RootRevision: 1}, nil
			},
		}),
		planning.WithPersonalPlanCollaborators(planningtx.PersonalPlanCollaborators{
			LoadContext: func(_ context.Context, _ *sql.Tx, actor planningmodel.Actor, pID, rID, nID string, _ bool) (planningmodel.PersonalPlanContext, error) {
				if pID != mainProjectID || rID != localRecordID || nID != "intake" {
					return planningmodel.PersonalPlanContext{}, errs.NotFound("node_personal_plan_not_found", "not found")
				}
				owners := []string{"owner-a", "owner-b"}
				isOwner := !actor.IsApplication() && slices.Contains(owners, actor.MemberID())
				return planningmodel.PersonalPlanContext{
					ConfiguredMode:   planningmodel.NodeScheduleModePerPerson,
					RecordRevision:   1,
					WorkItemRevision: recRev,
					Owners:           owners,
					IsOwner:          isOwner,
					CanChangeMode: func(_ context.Context, _ string) (bool, error) {
						return !actor.IsApplication() && (actor.MemberID() == "admin-m" || isOwner), nil
					},
					LoadNodeBaseline: func(_ context.Context) (*planningmodel.Schedule, error) {
						return &planningmodel.Schedule{StartDate: "2026-12-01", DueDate: "2026-12-05", EstimateMinutes: &baselineMinutes}, nil
					},
					ProjectDynamic: func(_ context.Context, baseline *planningmodel.Schedule, _ []string) (*planningmodel.Schedule, *planningmodel.Schedule, planningmodel.RecordNodeDynamicPlan, error) {
						bm := int64(baselineMinutes)
						return baseline, baseline, planningmodel.RecordNodeDynamicPlan{BaselineEstimateMinutes: &bm, AllocatedEstimateMinutes: bm}, nil
					},
				}, nil
			},
		}),
	)

	// 1. DateRuleBindingsWriter transactional lock + persist (used by CreateProject)
	binding := planningmodel.CrossProjectDateRuleBinding{
		WorkflowID: "delivery",
		Key:        "upstream",
		CrossProjectPlanEndpoint: planningmodel.CrossProjectPlanEndpoint{
			ProjectID:    peerProjectID,
			RootRecordID: peerRecordID,
			ActivityID:   "record:" + peerRecordID,
		},
	}
	writer := svc.DateRuleBindingsWriter()
	if err := txManager.ReadWrite(ctx, func(tx *sql.Tx) error {
		if err := writer.LockPeerProjects(ctx, tx, viewer, "", []planningmodel.CrossProjectDateRuleBinding{binding}); !errs.HasCode(err, "project_cross_project_date_rule_binding_unavailable") {
			t.Fatalf("viewer should fail LockPeerProjects as unavailable, got %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := txManager.ReadWrite(ctx, func(tx *sql.Tx) error {
		if err := writer.LockPeerProjects(ctx, tx, admin, mainProjectID, []planningmodel.CrossProjectDateRuleBinding{binding}); err != nil {
			return err
		}
		return writer.PersistBindings(ctx, tx, admin, mainProjectID, 1, []planningmodel.CrossProjectDateRuleBinding{binding})
	}); err != nil {
		t.Fatalf("DateRuleBindingsWriter persist failed: %v", err)
	}

	// 2. Service date-rule bindings read, unavailable masking, and replace
	got, err := svc.ProjectCrossProjectDateRuleBindings(ctx, admin, mainProjectID)
	if err != nil || got.Revision != 1 || got.ConfigRevision != 1 || len(got.Bindings) != 1 || len(got.Slots) != 1 {
		t.Fatalf("unexpected bindings read: %+v, err=%v", got, err)
	}
	allowPeerEndpoint = false
	masked, err := svc.ProjectCrossProjectDateRuleBindings(ctx, admin, mainProjectID)
	if err != nil || len(masked.Bindings) != 0 || len(masked.Unavailable) != 1 {
		t.Fatalf("unavailable peer binding was not masked: %+v, err=%v", masked, err)
	}
	allowPeerEndpoint = true

	// Stale revision rejected
	_, err = svc.ReplaceProjectCrossProjectDateRuleBindings(ctx, admin, mainProjectID, planningmodel.ReplaceProjectCrossProjectDateRuleBindingsInput{
		ExpectedRevision: 0,
		Bindings:         []planningmodel.CrossProjectDateRuleBinding{},
	})
	requireDomainError(t, err, http.StatusConflict, "stale_project_cross_project_date_rule_bindings_revision")

	// Clear bindings increments revision and emits event
	cleared, err := svc.ReplaceProjectCrossProjectDateRuleBindings(ctx, admin, mainProjectID, planningmodel.ReplaceProjectCrossProjectDateRuleBindingsInput{
		ExpectedRevision: 1,
		Bindings:         []planningmodel.CrossProjectDateRuleBinding{},
	})
	if err != nil || cleared.Revision != 2 || len(cleared.Bindings) != 0 {
		t.Fatalf("clear bindings failed: %+v, err=%v", cleared, err)
	}

	// 3. RecordNodePersonalPlan read, multi-owner schedule aggregation, mode switch, and epoch isolation
	initialA, err := svc.GetRecordNodePersonalPlan(ctx, ownerA, mainProjectID, localRecordID, "intake")
	if err != nil || initialA.Mode != planningmodel.NodeScheduleModePerPerson || !initialA.CanEditOwn || !initialA.CanChangeMode {
		t.Fatalf("unexpected initial personal plan: %+v, err=%v", initialA, err)
	}
	minA, minB := 60, 120
	afterA, err := svc.UpdateRecordNodePersonalPlan(ctx, ownerA, mainProjectID, localRecordID, "intake", planningmodel.UpdateRecordNodePersonalPlanInput{
		RecordRevision: initialA.RecordRevision,
		Revision:       initialA.Revision,
		ScheduleSet:    true,
		Schedule:       &planningmodel.Schedule{StartDate: "2026-12-03", DueDate: "2026-12-05", EstimateMinutes: &minA},
	})
	if err != nil || afterA.ContributorCount != 1 || afterA.OwnSchedule == nil || *afterA.OwnSchedule.EstimateMinutes != 60 {
		t.Fatalf("ownerA schedule update failed: %+v, err=%v", afterA, err)
	}
	beforeB, err := svc.GetRecordNodePersonalPlan(ctx, ownerB, mainProjectID, localRecordID, "intake")
	if err != nil {
		t.Fatal(err)
	}
	afterB, err := svc.UpdateRecordNodePersonalPlan(ctx, ownerB, mainProjectID, localRecordID, "intake", planningmodel.UpdateRecordNodePersonalPlanInput{
		RecordRevision: beforeB.RecordRevision,
		Revision:       beforeB.Revision,
		ScheduleSet:    true,
		Schedule:       &planningmodel.Schedule{StartDate: "2026-12-01", DueDate: "2026-12-02", EstimateMinutes: &minB},
	})
	if err != nil || afterB.ContributorCount != 2 || afterB.Summary == nil ||
		afterB.Summary.StartDate != "2026-12-01" || afterB.Summary.DueDate != "2026-12-05" || *afterB.Summary.EstimateMinutes != 180 {
		t.Fatalf("combined summary mismatch: %+v, err=%v", afterB, err)
	}

	// Another caller's revision token must be rejected as stale (caller-scoped CAS)
	_, err = svc.UpdateRecordNodePersonalPlan(ctx, admin, mainProjectID, localRecordID, "intake", planningmodel.UpdateRecordNodePersonalPlanInput{
		RecordRevision: afterB.RecordRevision,
		Revision:       afterB.Revision,
		Mode:           planningmodel.NodeScheduleModeDynamic,
	})
	requireDomainError(t, err, http.StatusConflict, "stale_node_personal_plan_revision")

	// Switch to dynamic mode using admin's own projection token and verify baseline/dynamic projection
	adminBeforeMode, err := svc.GetRecordNodePersonalPlan(ctx, admin, mainProjectID, localRecordID, "intake")
	if err != nil {
		t.Fatal(err)
	}
	dynamicPlan, err := svc.UpdateRecordNodePersonalPlan(ctx, admin, mainProjectID, localRecordID, "intake", planningmodel.UpdateRecordNodePersonalPlanInput{
		RecordRevision: adminBeforeMode.RecordRevision,
		Revision:       adminBeforeMode.Revision,
		Mode:           planningmodel.NodeScheduleModeDynamic,
	})
	if err != nil || dynamicPlan.Mode != planningmodel.NodeScheduleModeDynamic || dynamicPlan.Dynamic == nil || dynamicPlan.CanEditOwn {
		t.Fatalf("mode switch to dynamic failed: %+v, err=%v", dynamicPlan, err)
	}

	// Application actor can read but cannot write
	appSub, err := authz.NewInstallationSubject(tenantID, "app-1", "inst-1")
	if err != nil {
		t.Fatal(err)
	}
	appActor := planningmodel.Actor{Subject: appSub, RequestID: "req-app"}
	appRead, err := svc.GetRecordNodePersonalPlan(ctx, appActor, mainProjectID, localRecordID, "intake")
	if err != nil || appRead.CanEditOwn || appRead.CanChangeMode {
		t.Fatalf("application read mismatch: %+v, err=%v", appRead, err)
	}
	_, err = svc.UpdateRecordNodePersonalPlan(ctx, appActor, mainProjectID, localRecordID, "intake", planningmodel.UpdateRecordNodePersonalPlanInput{
		RecordRevision: appRead.RecordRevision,
		Revision:       appRead.Revision,
		Mode:           planningmodel.NodeScheduleModeNodeTotal,
	})
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")

	if len(emittedEvents) != 5 {
		t.Fatalf("expected 5 emitted project events (2 binding writes + 3 personal plan writes), got %v", emittedEvents)
	}
}
