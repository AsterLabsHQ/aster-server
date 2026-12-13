package server_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestWorkItemArchiveAndTenantSuspensionLockOrderOnPostgres(t *testing.T) {
	for _, archiveFirst := range []bool{false, true} {
		name := "suspension gets tenant lock first"
		if archiveFirst {
			name = "archive gets tenant lock first"
		}
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			db := pgfixture.Open(t, ctx)
			world := projectfixture.New(db)
			admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
			operator := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
			project, err := createAPITestProjectInOwnSpace(t, world, admin, configmodel.CreateProjectInput{Name: name})
			must(t, err)
			_, err = publishAPITestDefinition(ctx, world.Definition, definitionActorForAPITest(t, admin), project.ID, projectfixture.SampleDefinition())
			must(t, err)
			_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, operator.MemberID, "admin")
			must(t, err)
			must(t, world.BootstrapTenantAdmin(ctx, operator.TenantID, operator.MemberID))
			item, err := createAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "当前活动的工作项"}, "")
			must(t, err)
			revision := lifecycleFixtureRevision(t, world, operator, project.ID, item.ID)
			barrier, err := db.BeginTx(ctx, nil)
			must(t, err)
			defer barrier.Rollback()
			var blocker int
			must(t, barrier.QueryRowContext(ctx, `SELECT pg_backend_pid()
				FROM projects WHERE (tenant_id,id)=($1,$2) FOR UPDATE`, admin.TenantID, project.ID).Scan(&blocker))

			archive := func() <-chan error {
				result := make(chan error, 1)
				go func() {
					_, err := world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, operator), project.ID, item.ID, revision, true)
					result <- err
				}()
				return result
			}
			suspend := func() <-chan error {
				result := make(chan error, 1)
				go func() {
					_, err := world.Identity.SetTenantMemberActive(ctx, identityTestSubject(t, admin), admin.RequestID, operator.MemberID, false)
					result <- err
				}()
				return result
			}
			wait := func(pid int, finished <-chan error, fragment string) int {
				t.Helper()
				ticker := time.NewTicker(15 * time.Millisecond)
				defer ticker.Stop()
				for {
					var next int
					var query string
					must(t, db.QueryRowContext(ctx, `SELECT COALESCE(waiter.pid,0),COALESCE(waiter.query,'')
						FROM (SELECT 1) singleton LEFT JOIN LATERAL (
							SELECT pid,query FROM pg_stat_activity WHERE $1::integer=ANY(pg_blocking_pids(pid))
							ORDER BY pid LIMIT 1
						) waiter ON true`, pid).Scan(&next, &query))
					if next != 0 {
						if !strings.Contains(query, fragment) {
							t.Fatalf("operation blocked on the wrong database lock: %s", query)
						}
						return next
					}
					select {
					case err := <-finished:
						t.Fatalf("operation did not wait for its authority lock: %v", err)
					case <-ctx.Done():
						t.Fatalf("waiting for operation requesting %q: %v", fragment, ctx.Err())
					case <-ticker.C:
					}
				}
			}
			receive := func(result <-chan error) error {
				t.Helper()
				select {
				case err := <-result:
					return err
				case <-ctx.Done():
					t.Fatal(ctx.Err())
					return ctx.Err()
				}
			}

			var archiveResult, suspendResult <-chan error
			if archiveFirst {
				archiveResult = archive()
				archivePID := wait(blocker, archiveResult, "project_members")
				suspendResult = suspend()
				wait(archivePID, suspendResult, "FROM tenants")
			} else {
				suspendResult = suspend()
				suspendPID := wait(blocker, suspendResult, "project_members")
				archiveResult = archive()
				wait(suspendPID, archiveResult, "FROM tenants")
			}
			must(t, barrier.Commit())
			must(t, receive(suspendResult))
			archiveError := receive(archiveResult)
			if archiveFirst {
				must(t, archiveError)
			} else {
				requireDomainError(t, archiveError, http.StatusNotFound, "project_not_found")
			}
			page, err := world.WorkItems.ArchivedRecords(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.RecordPageQuery{})
			must(t, err)
			archived := len(page.Items) == 1 && page.Items[0].ID == item.ID && page.Items[0].ArchivedAt != nil
			if archived != archiveFirst {
				t.Fatalf("archive must commit exactly when it obtains shared tenant authority first: %+v", page.Items)
			}
		})
	}
}
