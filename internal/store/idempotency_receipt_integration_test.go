package store_test

import (
	"errors"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/openplatformfixture"
	"ones.local/backend/internal/testworld/workitemfixture"
)

func TestIdempotencyReceiptPreservesOperationAndSubjectScopesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: owner.TenantID, MemberID: "chen"}
	project := notificationMergeProject(t, repo, owner, "幂等收据隔离", batchWorkflowMigrationConfiguration())
	anotherProject := notificationMergeProject(t, repo, owner, "幂等收据第二项目", batchWorkflowMigrationConfiguration())
	_, err := definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), project.ID, editor.MemberID, "editor")
	must(t, err)
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, owner.TenantID, owner.MemberID))

	installation := func(name string) store.Principal {
		t.Helper()
		scopes := []string{store.ApplicationScopeWorkItemsRead, store.ApplicationScopeWorkItemsWrite}
		app, err := openPlatformTestService(repo).CreateApplication(ctx, openPlatformSubject(owner), owner.RequestID, openplatformfixture.CreateApplicationInput{Name: name, Scopes: scopes})
		must(t, err)
		credential, err := openPlatformTestService(repo).InstallApplication(ctx, openPlatformSubject(owner), owner.RequestID, openplatformfixture.InstallApplicationInput{ApplicationID: app.ID, Scopes: scopes})
		must(t, err)
		_, err = openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(owner), owner.RequestID, credential.Installation.ID, project.ID, "editor")
		must(t, err)
		token, err := openPlatformTestService(repo).IssueApplicationToken(ctx, credential.ClientID, credential.ClientSecret, nil)
		must(t, err)
		actor, err := resolveOpenPlatformTestPrincipal(ctx, repo, token.AccessToken)
		must(t, err)
		return actor
	}
	appOne, appTwo := installation("幂等收据应用一"), installation("幂等收据应用二")
	const key = "shared-receipt-key"
	input := store.CreateRecordInput{TypeID: "issue", Title: "可重放工作项"}

	create := func(actor store.Principal, projectID string) store.Record {
		t.Helper()
		result, err := createRecordForTest(repo, ctx, actor, projectID, input, key)
		must(t, err)
		replay, err := createRecordForTest(repo, ctx, actor, projectID, input, key)
		must(t, err)
		if replay.ID != result.ID || replay.Revision != result.Revision || replay.Title != result.Title {
			t.Fatalf("create replay changed the receipt: original=%+v replay=%+v", result, replay)
		}
		different := input
		different.Title = "请求哈希不同"
		_, err = createRecordForTest(repo, ctx, actor, projectID, different, key)
		requireDomainError(t, err, http.StatusConflict, "idempotency_conflict")
		return result
	}
	first := create(owner, project.ID)
	second := create(editor, project.ID)
	third := create(appOne, project.ID)
	fourth := create(appTwo, project.ID)
	fifth := create(owner, anotherProject.ID)
	recordIDs := map[string]bool{}
	for _, item := range []store.Record{first, second, third, fourth, fifth} {
		recordIDs[item.ID] = true
	}
	if len(recordIDs) != 5 {
		t.Fatalf("records were deduplicated across actor or project scopes: %v", recordIDs)
	}

	comment := func(actor store.Principal, recordID string) string {
		t.Helper()
		input := workitemfixture.CreateRecordCommentInput{Body: "同键评论"}
		result, err := workItemServiceForTest(repo).CreateRecordComment(ctx, workItemActorForTest(actor), project.ID, recordID, input, key)
		must(t, err)
		replay, err := workItemServiceForTest(repo).CreateRecordComment(ctx, workItemActorForTest(actor), project.ID, recordID, input, key)
		must(t, err)
		if replay.ID != result.ID || replay.Body != result.Body {
			t.Fatalf("comment replay changed the receipt: original=%+v replay=%+v", result, replay)
		}
		input.Body = "不同的评论内容"
		_, err = workItemServiceForTest(repo).CreateRecordComment(ctx, workItemActorForTest(actor), project.ID, recordID, input, key)
		requireDomainError(t, err, http.StatusConflict, "idempotency_conflict")
		return result.ID
	}
	ownerComment := comment(owner, first.ID)
	otherRecordComment := comment(owner, second.ID)
	editorComment := comment(editor, first.ID)
	if ownerComment == otherRecordComment || ownerComment == editorComment || otherRecordComment == editorComment {
		t.Fatal("comment receipts were shared across record or member scopes")
	}

	var memberReceipts, installationReceipts, commentReceipts, recordCount, commentCount int
	must(t, db.QueryRowContext(ctx, `SELECT
		count(*) FILTER (WHERE operation='create_record' AND member_id IS NOT NULL AND record_id IS NULL),
		count(*) FILTER (WHERE operation='create_record' AND installation_id IS NOT NULL AND record_id IS NULL),
		count(*) FILTER (WHERE operation='create_record_comment' AND record_id IS NOT NULL),
		(SELECT count(*) FROM records WHERE (tenant_id,project_id,title)=($1,$2,$4)),
		(SELECT count(*) FROM record_comments WHERE (tenant_id,project_id,body)=($1,$2,'同键评论'))
		FROM idempotency_keys WHERE (tenant_id,project_id,key)=($1,$2,$3)`,
		owner.TenantID, project.ID, key, input.Title).Scan(&memberReceipts, &installationReceipts, &commentReceipts, &recordCount, &commentCount))
	if memberReceipts != 2 || installationReceipts != 2 || commentReceipts != 3 || recordCount != 4 || commentCount != 3 {
		t.Fatalf("unexpected receipt or business write counts: members=%d installations=%d comment receipts=%d records=%d comments=%d",
			memberReceipts, installationReceipts, commentReceipts, recordCount, commentCount)
	}
}

func TestIdempotencyReceiptRollsBackWithBusinessAtCommitOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	project := notificationMergeProject(t, repo, owner, "幂等收据提交回滚", batchWorkflowMigrationConfiguration())
	const key = "rollback-at-commit"
	input := store.CreateRecordInput{TypeID: "issue", Title: "提交失败后使用原键"}
	count := func() [4]int {
		t.Helper()
		var counts [4]int
		must(t, db.QueryRowContext(ctx, `SELECT
			(SELECT count(*) FROM records WHERE (tenant_id,project_id,title)=($1,$2,$3)),
			(SELECT count(*) FROM idempotency_keys WHERE (tenant_id,project_id,key)=($1,$2,$4)),
			(SELECT count(*) FROM audit_events WHERE (tenant_id,project_id,event_type)=($1,$2,'work_item.created')),
			(SELECT count(*) FROM event_outbox WHERE (tenant_id,project_id,event_type)=($1,$2,'work_item.created'))`,
			owner.TenantID, project.ID, input.Title, key).Scan(&counts[0], &counts[1], &counts[2], &counts[3]))
		return counts
	}
	before := count()
	// Failing at COMMIT proves the receipt INSERT and earlier business/event
	// mutations are in the same transaction. The trigger exists only in this isolated fixture.
	_, err := db.ExecContext(ctx, `CREATE FUNCTION reject_idempotency_fixture_commit() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			RAISE EXCEPTION 'idempotency receipt commit rollback fixture';
		END $$;
		CREATE CONSTRAINT TRIGGER reject_idempotency_fixture_commit AFTER INSERT ON idempotency_keys
			DEFERRABLE INITIALLY DEFERRED FOR EACH ROW WHEN (NEW.key='rollback-at-commit')
			EXECUTE FUNCTION reject_idempotency_fixture_commit()`)
	must(t, err)
	_, err = createRecordForTest(repo, ctx, owner, project.ID, input, key)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Message != "idempotency receipt commit rollback fixture" {
		t.Fatalf("expected receipt trigger to reject commit, got %v", err)
	}
	if after := count(); after != before {
		t.Fatalf("failed commit left a business row, receipt, audit or outbox entry: before=%v after=%v", before, after)
	}

	_, err = db.ExecContext(ctx, `DROP TRIGGER reject_idempotency_fixture_commit ON idempotency_keys;
		DROP FUNCTION reject_idempotency_fixture_commit()`)
	must(t, err)
	created, err := createRecordForTest(repo, ctx, owner, project.ID, input, key)
	must(t, err)
	replay, err := createRecordForTest(repo, ctx, owner, project.ID, input, key)
	must(t, err)
	if replay.ID != created.ID {
		t.Fatalf("retry did not reuse the new committed receipt: created=%s replay=%s", created.ID, replay.ID)
	}
	want := [4]int{before[0] + 1, before[1] + 1, before[2] + 1, before[3] + 1}
	if after := count(); after != want {
		t.Fatalf("retry did not commit exactly one business row, receipt, audit and event: want=%v got=%v", want, after)
	}
}
