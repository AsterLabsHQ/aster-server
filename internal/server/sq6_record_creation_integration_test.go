package server_test

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestSQ6ConcurrentRecordCreationWaitsOnItsSeriesAndReceiptOnPostgres(t *testing.T) {
	db := pgfixture.Open(t, t.Context())
	world := projectfixture.New(db)
	actor := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	subject := definitionActorForAPITest(t, actor)
	project, err := createAPITestProjectInOwnSpace(t, world, actor, configmodel.CreateProjectInput{Name: "并发创建取号", TemplateID: "software"})
	must(t, err)
	config, err := world.Definition.Config(t.Context(), subject, project.ID)
	must(t, err)
	config.RecordNumberSeries = []configmodel.RecordNumberSeries{
		{ID: "defects", Prefix: "BUG", TypeIDs: []string{"bug"}},
		{ID: "requirements", Prefix: "REQ", TypeIDs: []string{"requirement"}},
	}
	_, err = world.Definition.PublishConfig(t.Context(), subject, project.ID, projectContent(config))
	must(t, err)

	for _, tc := range []struct {
		name, key, code string
		samePayload     bool
	}{
		{name: "replay", key: "duplicate-create", code: "BUG-1", samePayload: true},
		{name: "conflict", key: "conflicting-create", code: "BUG-3"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()

			tx, err := db.BeginTx(ctx, nil)
			must(t, err)
			defer tx.Rollback()
			var holder int
			must(t, tx.QueryRowContext(ctx, `SELECT pg_backend_pid() FROM project_record_number_series
				WHERE (tenant_id,project_id,id)=($1,$2,'defects') FOR NO KEY UPDATE`, actor.TenantID, project.ID).Scan(&holder))

			input := workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: tc.name, TaskTemplate: &workitemmodel.CreateRecordTaskTemplateInput{Skip: true}}
			var first, duplicate workitemmodel.Record
			created := runOrdinaryCommand(func() error {
				var createErr error
				first, createErr = createAPITestRecord(t, world.WorkItems, ctx, actor, project.ID, input, tc.key)
				return createErr
			})
			creator := pgfixture.WaitForBlockedStatement(t, ctx, db, holder, "UPDATE project_record_number_series", created)

			retry := input
			if !tc.samePayload {
				retry.Title = "同键异参"
			}
			replayed := runOrdinaryCommand(func() error {
				var createErr error
				duplicate, createErr = createAPITestRecord(t, world.WorkItems, ctx, actor, project.ID, retry, tc.key)
				return createErr
			})
			pgfixture.WaitForBlockedStatement(t, ctx, db, creator, "work_item_create_receipt", replayed)

			var sameSeries workitemmodel.Record
			var sameSeriesDone <-chan error
			if tc.samePayload {
				sameSeriesInput := input
				sameSeriesInput.Title = "并发创建同一编号序列"
				sameSeriesDone = runOrdinaryCommand(func() error {
					var createErr error
					sameSeries, createErr = createAPITestRecord(t, world.WorkItems, ctx, actor, project.ID, sameSeriesInput, "same-series-create")
					return createErr
				})
				pgfixture.WaitForBlockedStatement(t, ctx, db, creator, "UPDATE project_record_number_series", sameSeriesDone)

				var unrelated workitemmodel.Record
				must(t, awaitOrdinaryCommand(t, ctx, runOrdinaryCommand(func() error {
					var createErr error
					unrelated, createErr = createAPITestRecord(t, world.WorkItems, ctx, actor, project.ID,
						workitemmodel.CreateWorkItemInput{TypeID: "requirement", Title: "独立编号序列", TaskTemplate: input.TaskTemplate}, "independent-create")
					return createErr
				})))
				if unrelated.DisplayCode != "REQ-1" {
					t.Fatalf("independent series assigned %q", unrelated.DisplayCode)
				}
			}

			must(t, tx.Commit())
			must(t, awaitOrdinaryCommand(t, ctx, created))
			if first.DisplayCode != tc.code {
				t.Fatalf("created item assigned %q, want %q", first.DisplayCode, tc.code)
			}
			err = awaitOrdinaryCommand(t, ctx, replayed)
			if tc.samePayload {
				must(t, err)
				must(t, awaitOrdinaryCommand(t, ctx, sameSeriesDone))
				if duplicate.ID != first.ID || duplicate.DisplayCode != first.DisplayCode {
					t.Fatalf("receipt replay returned a different work item or code: %+v / %+v", first, duplicate)
				}
				if sameSeries.DisplayCode != "BUG-2" {
					t.Fatalf("independent command in same series received %q, want BUG-2", sameSeries.DisplayCode)
				}
			} else {
				requireDomainError(t, err, http.StatusConflict, "idempotency_conflict")
			}

			var receipts, audits, outbox, relay int
			must(t, db.QueryRowContext(ctx, `SELECT
				(SELECT count(*) FROM idempotency_keys WHERE (tenant_id,project_id,operation,key)=($1,$2,'create_record',$3)),
				(SELECT count(*) FROM audit_events WHERE (tenant_id,project_id,event_type,resource_id)=($1,$2,'work_item.created',$4)),
				(SELECT count(*) FROM event_outbox WHERE (tenant_id,project_id,event_type)=($1,$2,'work_item.created')
					AND payload #>> '{resource,id}'=$4),
				(SELECT count(*) FROM event_relay_queue q JOIN event_outbox o USING(tenant_id,event_id)
					WHERE (q.tenant_id,q.scope_kind,q.scope_id,o.event_type)=($1,'project',$2,'work_item.created')
					AND o.payload #>> '{resource,id}'=$4)`, actor.TenantID, project.ID, tc.key, first.ID).
				Scan(&receipts, &audits, &outbox, &relay))
			if receipts != 1 || audits != 1 || outbox != 1 || relay != 1 {
				t.Fatalf("creation produced unexpected receipts or events: receipts=%d audits=%d outbox=%d relay=%d", receipts, audits, outbox, relay)
			}
		})
	}
	var numbers int
	must(t, db.QueryRowContext(t.Context(), `SELECT count(*) FROM records
		WHERE (tenant_id,project_id,number_series_id)=($1,$2,'defects') AND record_number BETWEEN 1 AND 3`,
		actor.TenantID, project.ID).Scan(&numbers))
	var next int
	must(t, db.QueryRowContext(t.Context(), `SELECT next_number FROM project_record_number_series
		WHERE (tenant_id,project_id,id)=($1,$2,'defects')`, actor.TenantID, project.ID).Scan(&next))
	if numbers != 3 || next != 4 {
		t.Fatalf("receipt race consumed noncontiguous numbers: issued=%d next=%d", numbers, next)
	}

	t.Run("explicit workflow roles", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		defer cancel()
		barrier, err := db.BeginTx(ctx, nil)
		must(t, err)
		defer barrier.Rollback()
		var holder int
		must(t, barrier.QueryRowContext(ctx, `SELECT pg_backend_pid() FROM projects
			WHERE (tenant_id,id)=($1,$2) FOR SHARE`, actor.TenantID, project.ID).Scan(&holder))

		createWithRoles := func(title string, out *workitemmodel.Record) <-chan error {
			return runOrdinaryCommand(func() error {
				var createErr error
				*out, createErr = createAPITestRecord(t, world.WorkItems, ctx, actor, project.ID, workitemmodel.CreateWorkItemInput{
					TypeID: "requirement", WorkflowID: "requirement-node-flow", Title: title,
					TaskTemplate: &workitemmodel.CreateRecordTaskTemplateInput{Skip: true},
					RoleAssignments: map[string][]string{
						"requirement-planner": {actor.MemberID},
					},
				}, "")
				return createErr
			})
		}
		var first, second workitemmodel.Record
		firstDone := createWithRoles("第一条显式角色工作项", &first)
		firstPID := pgfixture.WaitForBlockedStatement(t, ctx, db, holder, "FOR UPDATE OF p, m", firstDone)
		secondDone := createWithRoles("第二条显式角色工作项", &second)
		pgfixture.WaitForBlockedStatement(t, ctx, db, firstPID, "FOR UPDATE OF p, m", secondDone)

		must(t, barrier.Commit())
		must(t, awaitOrdinaryCommand(t, ctx, firstDone))
		must(t, awaitOrdinaryCommand(t, ctx, secondDone))
		if first.ID == "" || second.ID == "" || first.ID == second.ID {
			t.Fatalf("expected two committed work items, got %q and %q", first.ID, second.ID)
		}
		for _, record := range []workitemmodel.Record{first, second} {
			if !slices.Equal(record.RoleAssignments["requirement-planner"], []string{actor.MemberID}) {
				t.Fatalf("work item %s lost its explicit workflow role: %v", record.ID, record.RoleAssignments)
			}
		}
	})

	t.Run("default task template", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		defer cancel()
		config, err := world.Definition.Config(ctx, subject, project.ID)
		must(t, err)
		index := slices.IndexFunc(config.TaskTemplates, func(template configmodel.TaskTemplate) bool {
			return template.ID == "requirement_delivery"
		})
		if index < 0 {
			t.Fatal("software template did not configure a requirement task template")
		}
		config.TaskTemplates[index].DefaultOnCreate = true
		_, err = world.Definition.PublishConfig(ctx, subject, project.ID, projectContent(config))
		must(t, err)

		tx, err := db.BeginTx(ctx, nil)
		must(t, err)
		defer tx.Rollback()
		var holder int
		must(t, tx.QueryRowContext(ctx, `SELECT pg_backend_pid() FROM projects
			WHERE (tenant_id,id)=($1,$2) FOR SHARE`, actor.TenantID, project.ID).Scan(&holder))
		var created workitemmodel.Record
		done := runOrdinaryCommand(func() error {
			var createErr error
			created, createErr = createAPITestRecord(t, world.WorkItems, ctx, actor, project.ID,
				workitemmodel.CreateWorkItemInput{TypeID: "requirement", Title: "创建并套用默认任务模板"}, "auto-task-template")
			return createErr
		})
		pgfixture.WaitForBlockedStatement(t, ctx, db, holder, "FOR UPDATE OF p, m", done)
		must(t, tx.Commit())
		must(t, awaitOrdinaryCommand(t, ctx, done))
		if application := created.TaskTemplateApplication; application == nil || len(application.TaskIDs) == 0 {
			t.Fatalf("configured default template was not applied: %+v", created)
		}
	})
}
