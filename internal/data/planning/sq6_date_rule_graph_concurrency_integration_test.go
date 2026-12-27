package planning_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/planning"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestSQ6CreateDateRulesAndScheduleApplyShareAnIncidentGraphFenceOnPostgres(t *testing.T) {
	for _, order := range []string{"schedule first", "create first"} {
		t.Run(order, func(t *testing.T) {
			ctx := t.Context()
			db := pgfixture.Open(t, ctx)
			repo := projectfixture.New(db)
			admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
			author := definitionActorForTest(admin)
			scheduler := planningActor(admin)
			actor := workItemActor(admin)
			space, err := repo.Definition.CreateSpace(ctx, author, "Date rule graph isolation")
			must(t, err)
			def := projectfixture.NodeFlowDefinition()
			def.Types = append(def.Types, configmodel.ProjectWorkItemType{ID: "source-task", Key: "source-task", Name: "Source task", IsTask: true})
			workflow := &def.Workflows[0]
			workflow.NodeFlow.CrossProjectDateRulePresets = []configmodel.ProjectCrossProjectDateRulePreset{{
				ID: "arrival", PeerKey: "upstream", NodeID: "intake", Direction: "peer_to_local", SourceDate: "finish", TargetDate: "start",
			}}
			release := publishPlanTemplate(t, repo, admin, space.ID, def)
			projectInput := configmodel.CreateProjectInput{Name: "Source plan", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision}
			upstream, err := repo.Definition.CreateProject(ctx, author, projectInput)
			must(t, err)
			source, err := repo.WorkItems.CreateWorkItem(ctx, actor, upstream.ID, workitemmodel.CreateWorkItemInput{
				TypeID: "source-task", Title: "Dated source",
				Schedule: &workitemmodel.Schedule{StartDate: "2026-12-07", DueDate: "2026-12-07"},
			}, "")
			must(t, err)
			projectInput.Name = "Target project"
			projectInput.CrossProjectDateRuleBindings = []planningmodel.ProjectCrossProjectDateRuleBinding{{
				WorkflowID: workflow.ID, Key: "upstream", CrossProjectPlanEndpoint: planningmodel.CrossProjectPlanEndpoint{
					ProjectID: upstream.ID, RootRecordID: source.ID, ActivityID: "record:" + source.ID,
				},
			}}
			projectPreview, err := repo.Definition.PreviewProjectCreation(ctx, author, projectInput)
			must(t, err)
			projectInput.PreviewHash = projectPreview.PreviewHash
			target, err := repo.Definition.CreateProject(ctx, author, projectInput)
			must(t, err)
			request := planningbiz.RecordPlanScheduleInput{
				Direction: "forward", Change: &planning.RecordPlanScheduleChange{RowID: "record:" + source.ID, Date: "2026-12-09"},
			}
			preview, err := repo.Planning.PreviewRecordPlanSchedule(ctx, scheduler, upstream.ID, source.ID, request)
			must(t, err)

			ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
			defer cancel()
			barrier, err := db.BeginTx(ctx, nil)
			must(t, err)
			defer barrier.Rollback()
			var pid int
			must(t, barrier.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&pid))
			created := make(chan workitemmodel.Record, 1)
			startCreate := func() <-chan error {
				done := make(chan error, 1)
				go func() {
					item, err := repo.WorkItems.CreateWorkItem(ctx, actor, target.ID, workitemmodel.CreateWorkItemInput{
						TypeID: "delivery", Title: "Schedule-linked work item",
					}, "graph-fence")
					created <- item
					done <- err
				}()
				return done
			}
			startApply := func() <-chan error {
				done := make(chan error, 1)
				go func() {
					_, err := repo.Planning.ApplyRecordPlanSchedule(ctx, scheduler, upstream.ID, source.ID, planningbiz.ApplyRecordPlanScheduleInput{
						RecordPlanScheduleInput: request, PreviewHash: preview.PreviewHash,
					})
					done <- err
				}()
				return done
			}
			wantDate := "2026-12-10"
			if order == "schedule first" {
				var id string
				must(t, barrier.QueryRowContext(ctx, `SELECT id FROM records WHERE (tenant_id,project_id,id)=($1,$2,$3)
					FOR NO KEY UPDATE`, admin.TenantID, upstream.ID, source.ID).Scan(&id))
				scheduled := startApply()
				schedulerPID := pgfixture.WaitForBlockedStatement(t, ctx, db, pid, "FOR NO KEY UPDATE OF r", scheduled)
				creating := startCreate()
				pgfixture.WaitForBlockedStatement(t, ctx, db, schedulerPID, "SELECT pg_advisory_xact_lock(key)", creating)
				must(t, barrier.Commit())
				must(t, <-scheduled)
				must(t, <-creating)
			} else {
				_, err := barrier.ExecContext(ctx, `LOCK TABLE cross_project_plan_date_rules IN SHARE MODE`)
				must(t, err)
				creating := startCreate()
				creatorPID := pgfixture.WaitForBlockedStatement(t, ctx, db, pid, "INSERT INTO cross_project_plan_date_rules", creating)
				scheduled := startApply()
				pgfixture.WaitForBlockedStatement(t, ctx, db, creatorPID, "SELECT pg_advisory_xact_lock_shared(key)", scheduled)
				must(t, barrier.Commit())
				must(t, <-creating)
				requireDomainError(t, <-scheduled, http.StatusConflict, "record_plan_schedule_incomplete_scope")
				wantDate = "2026-12-08"
			}
			item := <-created
			result, err := repo.Planning.RecordPlan(ctx, scheduler, target.ID, item.ID)
			must(t, err)
			if result.PendingCrossProjectDateRules != nil {
				t.Fatal("visible source unexpectedly deferred date rules")
			}
			for _, row := range result.Rows {
				if row.NodeID == "intake" && row.Schedule != nil && row.Schedule.StartDate == wantDate {
					return
				}
			}
			t.Fatalf("created plan did not use source date for %s: %+v", wantDate, result.Rows)
		})
	}
}
