package store_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"ones.local/backend/internal/store"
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
			db := openProjectModelTestDB(t, ctx)
			repo := store.New(db)
			admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
			operator := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
			project, err := createProjectInOwnSpace(repo, ctx, admin, store.CreateProjectInput{Name: name})
			must(t, err)
			_, err = publishProjectDefinition(ctx, repo, admin, project.ID, sampleProjectDefinition())
			must(t, err)
			_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, operator.MemberID, "admin")
			must(t, err)
			must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, operator.TenantID, operator.MemberID))
			item, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "bug", Title: "当前活动的工作项"}, "")
			must(t, err)
			revision := lifecycleFixtureRevision(t, repo, operator, project.ID, item.ID)
			barrier, err := db.BeginTx(ctx, nil)
			must(t, err)
			defer barrier.Rollback()
			var blocker int
			must(t, barrier.QueryRowContext(ctx, `SELECT pg_backend_pid()
				FROM projects WHERE (tenant_id,id)=($1,$2) FOR UPDATE`, admin.TenantID, project.ID).Scan(&blocker))

			archive := func() <-chan error {
				result := make(chan error, 1)
				go func() {
					_, err := setWorkItemArchived(repo, ctx, operator, project.ID, item.ID, revision, true)
					result <- err
				}()
				return result
			}
			suspend := func() <-chan error {
				result := make(chan error, 1)
				go func() {
					_, err := identityServiceForTest(repo).SetTenantMemberActive(ctx, identitySubjectForTest(admin), admin.RequestID, operator.MemberID, false)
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
			page, err := readWorkItemArchivedRecords(repo, ctx, admin, project.ID, store.RecordPageQuery{})
			must(t, err)
			archived := len(page.Items) == 1 && page.Items[0].ID == item.ID && page.Items[0].ArchivedAt != nil
			if archived != archiveFirst {
				t.Fatalf("archive must commit exactly when it obtains shared tenant authority first: %+v", page.Items)
			}
		})
	}
}
