package server_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/workitemfixture"
)

type ordinaryRecordFixture struct {
	db         *sql.DB
	world      *projectfixture.World
	admin      testworld.Actor
	editor     testworld.Actor
	projectID  string
	definition configmodel.ProjectDefinition
}

func newOrdinaryRecordFixture(t *testing.T) ordinaryRecordFixture {
	t.Helper()
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	subject := definitionActorForAPITest(t, admin)
	space, err := world.Definition.CreateSpace(ctx, subject, "工作项并发")
	must(t, err)
	def := configmodel.ProjectDefinition{
		Types: []configmodel.ProjectWorkItemType{{
			ID: "item", Key: "item", Name: "事项",
			FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "brief"}},
		}},
		Fields: []configmodel.ProjectField{{ID: "brief", Key: "brief", Name: "概要", Kind: "text"}},
	}
	template := publishAPITestTemplate(t, world, admin, space.ID, def)
	project, err := createAPITestProjectFromTemplate(t, ctx, world, admin, configmodel.CreateProjectInput{Name: "工作项并发", SpaceID: space.ID}, template)
	must(t, err)
	_, err = world.Definition.SetProjectMember(ctx, subject, project.ID, editor.MemberID, "editor")
	must(t, err)
	return ordinaryRecordFixture{db: db, world: world, admin: admin, editor: editor, projectID: project.ID, definition: def}
}

func (f ordinaryRecordFixture) newRecord(t *testing.T, title string) workitemmodel.Record {
	t.Helper()
	record, err := createAPITestRecord(t, f.world.WorkItems, t.Context(), f.admin, f.projectID,
		workitemmodel.CreateWorkItemInput{TypeID: "item", Title: title}, "")
	must(t, err)
	return record
}

func (f ordinaryRecordFixture) holdRecord(t *testing.T, ctx context.Context, recordID string) (*sql.Tx, int) {
	t.Helper()
	tx, err := f.db.BeginTx(ctx, nil)
	must(t, err)
	t.Cleanup(func() { _ = tx.Rollback() })
	var pid int
	must(t, tx.QueryRowContext(ctx, `SELECT pg_backend_pid() FROM records
		WHERE (tenant_id, project_id, id)=($1,$2,$3) FOR NO KEY UPDATE`, f.admin.TenantID, f.projectID, recordID).Scan(&pid))
	return tx, pid
}

func runOrdinaryCommand(fn func() error) <-chan error {
	done := make(chan error, 1)
	go func() { done <- fn() }()
	return done
}

func awaitOrdinaryCommand(t *testing.T, ctx context.Context, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		t.Fatalf("command did not finish: %v", ctx.Err())
		return ctx.Err()
	}
}

func TestSQ6OrdinaryWorkItemCommandsLockOnlyTheTargetRecordOnPostgres(t *testing.T) {
	f := newOrdinaryRecordFixture(t)
	actor := workItemActorForAPITest(t, f.editor)
	for _, command := range []string{"field", "comment", "follow"} {
		t.Run(command, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
			defer cancel()
			first := f.newRecord(t, "第一项")
			second := f.newRecord(t, "第二项")
			write := func(record workitemmodel.Record) error {
				switch command {
				case "field":
					_, err := f.world.WorkItems.UpdateRecord(ctx, actor, f.projectID, record.ID, workitemtx.UpdateRecordTxInput{
						Revision: record.Revision, Values: map[string]json.RawMessage{"brief": json.RawMessage(`"更新概要"`)},
					})
					return err
				case "comment":
					_, err := f.world.WorkItems.CreateRecordComment(ctx, actor, f.projectID, record.ID,
						workitemfixture.CreateRecordCommentInput{Body: "并行评论"}, "per-record-receipt")
					return err
				default:
					return f.world.WorkItems.SetRecordFollower(ctx, actor, f.projectID, record.ID, "", true)
				}
			}
			tx, pid := f.holdRecord(t, ctx, first.ID)
			defer tx.Rollback()
			waiting := runOrdinaryCommand(func() error { return write(first) })
			pgfixture.WaitForBlockedStatement(t, ctx, f.db, pid, "SELECT r.id FROM records r", waiting)
			must(t, awaitOrdinaryCommand(t, ctx, runOrdinaryCommand(func() error { return write(second) })))
			if command == "field" {
				_, err := tx.ExecContext(ctx, `UPDATE records SET revision=revision+1
					WHERE (tenant_id, project_id, id)=($1,$2,$3)`, f.admin.TenantID, f.projectID, first.ID)
				must(t, err)
			}
			must(t, tx.Commit())
			err := awaitOrdinaryCommand(t, ctx, waiting)
			if command == "field" {
				requireDomainError(t, err, http.StatusConflict, "stale_revision")
			} else {
				must(t, err)
			}
		})
	}
}

func TestSQ6OrdinaryWorkItemAuthorizationFollowsCommitOrderOnPostgres(t *testing.T) {
	f := newOrdinaryRecordFixture(t)
	ctx := t.Context()
	platform := newOpenPlatformTestService(f.db)
	admin := identityTestSubject(t, f.admin)
	scopes := []string{openplatformbiz.ApplicationScopeWorkItemsRead, openplatformbiz.ApplicationScopeWorkItemsWrite}
	app, err := platform.CreateApplication(ctx, admin, "", openplatformbiz.CreateApplicationInput{Name: "工作项并发应用", Scopes: scopes})
	must(t, err)
	installation, err := platform.InstallApplication(ctx, admin, "", openplatformbiz.InstallApplicationInput{ApplicationID: app.ID, Scopes: scopes})
	must(t, err)
	token, err := platform.IssueApplicationToken(ctx, installation.Installation.TenantID, installation.ClientID, installation.ClientSecret, scopes)
	must(t, err)
	bearer, err := platform.ResolveApplicationToken(ctx, token.AccessToken)
	must(t, err)
	for _, setup := range []struct {
		name, revokeSQL, revokerQuery, lockQuery string
		args                                     []any
		actor                                    workitemmodel.Actor
		restore                                  func(context.Context) error
	}{
		{
			name: "account suspension", actor: workItemActorForAPITest(t, f.editor), args: []any{f.admin.TenantID, f.editor.MemberID},
			revokeSQL: `UPDATE users SET status='suspended', suspended_at=clock_timestamp() WHERE id=
				(SELECT user_id FROM tenant_members WHERE (tenant_id,id)=($1,$2))`,
			revokerQuery: "UPDATE users", lockQuery: "FOR SHARE OF account",
			restore: func(ctx context.Context) error {
				_, err := f.db.ExecContext(ctx, `UPDATE users SET status='active', suspended_at=NULL WHERE id=
					(SELECT user_id FROM tenant_members WHERE (tenant_id,id)=($1,$2))`, f.admin.TenantID, f.editor.MemberID)
				return err
			},
		},
		{
			name: "member", actor: workItemActorForAPITest(t, f.editor), args: []any{f.admin.TenantID, f.projectID, f.editor.MemberID},
			revokeSQL:    `DELETE FROM project_members WHERE (tenant_id,project_id,member_id)=($1,$2,$3)`,
			revokerQuery: "DELETE FROM project_members", lockQuery: "FOR SHARE OF p, m",
			restore: func(ctx context.Context) error {
				_, err := f.world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, f.admin), f.projectID, f.editor.MemberID, "editor")
				return err
			},
		},
		{
			name: "application", args: []any{f.admin.TenantID, f.projectID, installation.Installation.ID},
			actor:        workitemmodel.Actor{Subject: bearer.Subject(), Bearer: bearer},
			revokeSQL:    `DELETE FROM application_project_grants WHERE (tenant_id,project_id,installation_id)=($1,$2,$3)`,
			revokerQuery: "DELETE FROM application_project_grants", lockQuery: "FOR SHARE OF grant_role",
			restore: func(ctx context.Context) error {
				_, err := platform.PutApplicationProjectGrant(ctx, admin, "", installation.Installation.ID, f.projectID, openplatformbiz.SetApplicationProjectGrantInput{Role: "editor", AutomationAssign: false})
				return err
			},
		},
	} {
		t.Run(setup.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			must(t, setup.restore(ctx))
			first := f.newRecord(t, "被锁定工作项")
			second := f.newRecord(t, "独立工作项")
			revoked := f.newRecord(t, "撤权后的工作项")
			write := func(record workitemmodel.Record) error {
				title := "新标题"
				_, err := f.world.WorkItems.UpdateRecord(ctx, setup.actor, f.projectID, record.ID,
					workitemtx.UpdateRecordTxInput{Revision: record.Revision, Title: &title})
				return err
			}

			// A real mutation holds its authorization row while waiting for
			// the target. Another record by the same actor still commits.
			recordTx, blocker := f.holdRecord(t, ctx, first.ID)
			defer recordTx.Rollback()
			firstWrite := runOrdinaryCommand(func() error { return write(first) })
			writerPID := pgfixture.WaitForBlockedStatement(t, ctx, f.db, blocker, "SELECT r.id FROM records r", firstWrite)
			must(t, awaitOrdinaryCommand(t, ctx, runOrdinaryCommand(func() error { return write(second) })))
			remove := runOrdinaryCommand(func() error {
				_, err := f.db.ExecContext(ctx, setup.revokeSQL, setup.args...)
				return err
			})
			pgfixture.WaitForBlockedStatement(t, ctx, f.db, writerPID, setup.revokerQuery, remove)
			must(t, recordTx.Commit())
			must(t, awaitOrdinaryCommand(t, ctx, firstWrite))
			must(t, awaitOrdinaryCommand(t, ctx, remove))

			// Reverse the commit order. The waiting write must see the
			// revoked membership/grant and must leave the record untouched.
			must(t, setup.restore(ctx))
			revokeTx, err := f.db.BeginTx(ctx, nil)
			must(t, err)
			defer revokeTx.Rollback()
			must(t, revokeTx.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&blocker))
			_, err = revokeTx.ExecContext(ctx, setup.revokeSQL, setup.args...)
			must(t, err)
			rejected := runOrdinaryCommand(func() error { return write(revoked) })
			pgfixture.WaitForBlockedStatement(t, ctx, f.db, blocker, setup.lockQuery, rejected)
			must(t, revokeTx.Commit())
			requireDomainError(t, awaitOrdinaryCommand(t, ctx, rejected), http.StatusNotFound, "project_not_found")
			current, err := f.world.WorkItems.Record(ctx, workItemActorForAPITest(t, f.admin), f.projectID, revoked.ID)
			must(t, err)
			if current.Revision != revoked.Revision || current.Title != revoked.Title {
				t.Fatalf("revoked command changed its target: %+v", current)
			}
			must(t, setup.restore(ctx))
		})
	}
}

func TestSQ6OrdinaryWorkItemWritesFencePublicationAndArchiveOnPostgres(t *testing.T) {
	f := newOrdinaryRecordFixture(t)
	actor := workItemActorForAPITest(t, f.admin)
	admin := definitionActorForAPITest(t, f.admin)
	for _, action := range []string{"publish", "archive"} {
		t.Run(action, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			first := f.newRecord(t, "写入中的工作项")
			second := f.newRecord(t, "准备归档的工作项")
			archiveRevision := lifecycleFixtureRevision(t, f.world, f.admin, f.projectID, second.ID)
			draft, err := f.world.Definition.ProjectDefinitionDraft(ctx, admin, f.projectID)
			must(t, err)
			if action == "publish" {
				f.definition.Types[0].Name = "更新的事项"
				draft, err = f.world.Definition.SaveProjectDefinitionDraft(ctx, admin, f.projectID, configmodel.SaveProjectDefinitionDraftInput{
					Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision, Configuration: f.definition,
				})
				must(t, err)
			}
			recordTx, blocker := f.holdRecord(t, ctx, first.ID)
			defer recordTx.Rollback()
			title := "普通写入"
			ordinary := runOrdinaryCommand(func() error {
				_, err := f.world.WorkItems.UpdateRecord(ctx, actor, f.projectID, first.ID,
					workitemtx.UpdateRecordTxInput{Revision: first.Revision, Title: &title})
				return err
			})
			writerPID := pgfixture.WaitForBlockedStatement(t, ctx, f.db, blocker, "SELECT r.id FROM records r", ordinary)
			change := runOrdinaryCommand(func() error {
				if action == "publish" {
					_, err := f.world.Definition.PublishProjectDefinitionDraft(ctx, admin, f.projectID, configmodel.PublishProjectDefinitionDraftInput{
						Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision,
					})
					return err
				}
				_, err := f.world.WorkItems.SetRecordArchived(ctx, actor, f.projectID, second.ID, archiveRevision, true)
				return err
			})
			pgfixture.WaitForBlockedStatement(t, ctx, f.db, writerPID, "FOR UPDATE", change)
			must(t, recordTx.Commit())
			must(t, awaitOrdinaryCommand(t, ctx, ordinary))
			must(t, awaitOrdinaryCommand(t, ctx, change))
		})
	}
}
