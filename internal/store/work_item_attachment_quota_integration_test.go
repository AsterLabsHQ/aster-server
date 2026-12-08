package store_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/workitemfixture"
)

func TestProjectAttachmentSharedQuotaOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	project := makeLegacyAttachmentProject(t, repo, admin, "共享附件配额")
	_, err := definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	scopes := []string{store.ApplicationScopeWorkItemsWrite}
	credential := installLinkTestApplication(t, repo, admin, project, "附件配额测试应用", "editor", scopes)
	application := issueEventTestPrincipal(t, repo, credential, scopes)

	const quota = 250 << 20
	seedProjectAttachmentUsage(t, db, admin, project.ID, quota-5)
	upload := func(ctx context.Context, actor store.Principal, payload string) (workitemfixture.WorkItemAttachment, error) {
		return workItemServiceForTest(repo).UploadWorkItemAttachment(ctx, workItemActorForTest(actor), project.ID, "容量测试.txt", []byte(payload))
	}
	owned, err := upload(ctx, editor, "abc")
	must(t, err)
	item, err := createRecordForTest(repo, ctx, editor, project.ID, store.CreateRecordInput{
		TypeID: attachmentTypeID, Title: "挂载后仍占用配额",
		Values: map[string]json.RawMessage{requiredAttachmentField: attachmentFieldValue(t, owned.ID)},
	}, "")
	must(t, err)

	expire := func(id string) {
		t.Helper()
		_, err := db.ExecContext(ctx, `UPDATE project_attachments
			SET uploaded_at=statement_timestamp()-interval '25 hours',expires_at=statement_timestamp()-interval '1 hour'
			WHERE (tenant_id,project_id,id)=($1,$2,$3)`, admin.TenantID, project.ID, id)
		must(t, err)
	}
	expire(owned.ID)
	_, err = upload(ctx, application, "abc")
	requireDomainError(t, err, http.StatusConflict, "attachment_quota_exceeded")
	var problem *store.Error
	if !errors.As(err, &problem) || problem.Details != nil {
		t.Fatalf("quota rejection contained details: %+v", problem)
	}
	staged, err := upload(ctx, application, "de")
	must(t, err)
	if staged.SizeBytes != 2 {
		t.Fatalf("normal application upload returned %+v", staged)
	}
	_, err = upload(ctx, editor, "f")
	requireDomainError(t, err, http.StatusConflict, "attachment_quota_exceeded")

	// Expiration frees just the unmounted bytes. Queue both admitted
	// uploaders behind the same project lock before letting either proceed.
	expire(staged.ID)
	race, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	barrier, err := db.BeginTx(race, nil)
	must(t, err)
	defer barrier.Rollback()
	var blocker int32
	must(t, barrier.QueryRowContext(race, `SELECT pg_backend_pid() FROM projects
		WHERE (tenant_id,id)=($1,$2) FOR UPDATE`, admin.TenantID, project.ID).Scan(&blocker))

	type receipt struct {
		file workitemfixture.WorkItemAttachment
		err  error
	}
	results := make(chan receipt, 2)
	for _, actor := range []store.Principal{editor, application} {
		go func() {
			file, err := upload(race, actor, "gh")
			results <- receipt{file: file, err: err}
		}()
	}
	for {
		var waiting int
		// PostgreSQL may queue the second waiter behind the first.
		must(t, db.QueryRowContext(race, `WITH RECURSIVE blocked(pid) AS (
			SELECT $1::int
			UNION
			SELECT activity.pid FROM pg_stat_activity activity JOIN blocked parent
				ON parent.pid=ANY(pg_blocking_pids(activity.pid))
			WHERE strpos(activity.query,'FOR UPDATE OF p')>0
		) SELECT count(*)-1 FROM blocked`, blocker).Scan(&waiting))
		if waiting == 2 {
			break
		}
		select {
		case result := <-results:
			t.Fatalf("an upload bypassed the held project lock: %+v", result)
		case <-race.Done():
			t.Fatal("both uploaders did not queue behind the project lock")
		case <-time.After(10 * time.Millisecond):
		}
	}
	must(t, barrier.Commit())
	var accepted, rejected int
	for range 2 {
		select {
		case result := <-results:
			if result.err == nil {
				accepted++
				if result.file.ID == "" || result.file.SizeBytes != 2 {
					t.Fatalf("invalid successful upload receipt: %+v", result.file)
				}
			} else {
				rejected++
				requireDomainError(t, result.err, http.StatusConflict, "attachment_quota_exceeded")
			}
		case <-race.Done():
			t.Fatal("uploads did not finish after releasing the project lock")
		}
	}
	if accepted != 1 || rejected != 1 {
		t.Fatalf("uploads at quota limit: accepted=%d rejected=%d", accepted, rejected)
	}

	var used int64
	var mounted, expired bool
	must(t, db.QueryRowContext(ctx, `SELECT SUM(size_bytes),
		COALESCE(bool_or(id=$3 AND record_id=$4),false),bool_or(id=$5)
		FROM project_attachments WHERE (tenant_id,project_id)=($1,$2)`,
		admin.TenantID, project.ID, owned.ID, item.ID, staged.ID).Scan(&used, &mounted, &expired))
	if used != quota || !mounted || expired {
		t.Fatalf("shared quota = %d, mounted retained = %v, expired stage retained = %v", used, mounted, expired)
	}
	other := makeLegacyAttachmentProject(t, repo, admin, "另一项目有独立的共享配额")
	uploadAttachmentTestFile(t, repo, admin, other.ID, "不受前一项目影响.txt", []byte("other"))
}

func seedProjectAttachmentUsage(t *testing.T, db *sql.DB, actor store.Principal, projectID string, used int64) {
	t.Helper()
	ctx := t.Context()
	tx, err := db.BeginTx(ctx, nil)
	must(t, err)
	defer tx.Rollback()
	// This isolated fixture stands in for preexisting bytes. Restore the
	// length check for every real upload without materializing 250 MiB.
	_, err = tx.ExecContext(ctx, `ALTER TABLE project_attachments DROP CONSTRAINT project_attachments_check`)
	must(t, err)
	_, err = tx.ExecContext(ctx, `INSERT INTO project_attachments
		(tenant_id,project_id,id,file_name,size_bytes,sha256,content,uploader_member_id,expires_at)
		SELECT $1,$2,'quota-fixture-'||part,'fixture.bin',LEAST($4::bigint-part*$5::bigint,$5::bigint),
			decode(repeat('00',32),'hex'),decode('78','hex'),$3,statement_timestamp()+interval '24 hours'
		FROM generate_series(0,($4::bigint-1)/$5::bigint) AS part`,
		actor.TenantID, projectID, actor.MemberID, used, workitemfixture.MaxWorkItemAttachmentBytes)
	must(t, err)
	_, err = tx.ExecContext(ctx, `ALTER TABLE project_attachments ADD CONSTRAINT project_attachments_check
		CHECK (octet_length(content)=size_bytes) NOT VALID`)
	must(t, err)
	must(t, tx.Commit())
}
