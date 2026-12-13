package server_test

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	reviewmodel "github.com/AsterLabsHQ/aster-server/internal/biz/review/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/nodecomplete"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestSQ6QueuedNodeCompletionAndReviewIssueShareRootGateOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	worker := nodecomplete.New(platformdb.NewTxManager(db), world.WorkItems)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	actor := workItemActorForAPITest(t, admin)
	project, err := createAPITestProjectInOwnSpace(t, world, admin, configmodel.CreateProjectInput{Name: "Queued review gate"})
	must(t, err)
	_, err = publishAPITestDefinition(ctx, world.Definition, definitionActorForAPITest(t, admin), project.ID, reviewIssueGateConcurrencyDefinition())
	must(t, err)

	for _, order := range []string{"completion first", "issue first"} {
		t.Run(order, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			root, err := createAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{
				TypeID: "manual", Title: "Review root", RoleAssignments: map[string][]string{"owner": {admin.MemberID}},
			}, "")
			must(t, err)
			unrelated, err := createAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{
				TypeID: "issue", Title: "Unrelated item",
			}, "")
			must(t, err)
			flow, err := world.WorkItems.RecordNodeSubmissionFlow(ctx, actor, project.ID, root.ID)
			must(t, err)
			node := requireNodeState(t, flow, "review", "active")
			intent, err := world.WorkItems.EnqueueRecordNodeIntent(ctx, actor, project.ID, root.ID, node.NodeID, root.ID,
				workitemmodel.RecordNodeActionInput{Revision: node.SubmissionRevision, Attempt: node.Attempt, Action: "confirm"})
			must(t, err)
			raise := func() error {
				_, err := world.Reviews.RaiseRecordReviewIssue(ctx, reviewTestActor(t, admin), project.ID, root.ID, node.NodeID,
					reviewmodel.RaiseRecordReviewIssueInput{Revision: node.RaiseReviewIssueRevision, Attempt: node.Attempt, Title: "Blocking review finding"})
				return err
			}
			complete := func() error {
				processed, err := worker.RunNextRecordNodeIntent(ctx)
				if err != nil {
					return err
				}
				if !processed {
					return errors.New("worker did not claim the queued node action")
				}
				return nil
			}
			progress := func() {
				t.Helper()
				title := "Updated independently"
				_, err := world.WorkItems.UpdateRecord(ctx, actor, project.ID, unrelated.ID, workitemtx.UpdateRecordTxInput{
					Revision: unrelated.Revision, Title: &title,
				})
				must(t, err)
			}
			barrier, err := db.BeginTx(ctx, nil)
			must(t, err)
			defer barrier.Rollback()
			var blocker int
			must(t, barrier.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&blocker))
			wantIssues, wantState, wantCode := 0, "applied", ""
			if order == "completion first" {
				_, err := barrier.ExecContext(ctx, `LOCK TABLE record_node_attempts IN SHARE MODE`)
				must(t, err)
				finishing := runOrdinaryCommand(complete)
				finisher := pgfixture.WaitForBlockedStatement(t, ctx, db, blocker, "UPDATE record_node_attempts", finishing)
				raising := runOrdinaryCommand(raise)
				pgfixture.WaitForBlockedStatement(t, ctx, db, finisher, "SELECT r.id FROM records r", raising)
				progress()
				must(t, barrier.Commit())
				must(t, awaitOrdinaryCommand(t, ctx, finishing))
				requireDomainError(t, awaitOrdinaryCommand(t, ctx, raising), http.StatusConflict, "node_not_active")
			} else {
				_, err := barrier.ExecContext(ctx, `LOCK TABLE record_review_issues IN SHARE MODE`)
				must(t, err)
				raising := runOrdinaryCommand(raise)
				pgfixture.WaitForBlockedStatement(t, ctx, db, blocker, "INSERT INTO record_review_issues", raising)
				processed, err := worker.RunNextRecordNodeIntent(ctx)
				must(t, err)
				if processed {
					t.Fatal("worker claimed an action while its source row was locked")
				}
				progress()
				must(t, barrier.Commit())
				must(t, awaitOrdinaryCommand(t, ctx, raising))
				must(t, complete())
				wantIssues, wantState, wantCode = 1, "pending", "review_issues_open"
			}
			var issues int
			must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM record_review_issues
				WHERE (tenant_id,project_id,source_record_id)=($1,$2,$3)`, admin.TenantID, project.ID, root.ID).Scan(&issues))
			var state, code string
			must(t, db.QueryRowContext(ctx, `SELECT state,COALESCE(diagnostic_code,'') FROM record_node_intents
				WHERE (tenant_id,project_id,id)=($1,$2,$3)`, admin.TenantID, project.ID, intent.ID).Scan(&state, &code))
			if issues != wantIssues || state != wantState || code != wantCode {
				t.Fatalf("gate outcome = (%d, %s, %s), want (%d, %s, %s)", issues, state, code, wantIssues, wantState, wantCode)
			}
		})
	}
}
