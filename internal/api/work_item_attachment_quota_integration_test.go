package api_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"ones.local/backend/internal/definitionkit"
	"ones.local/backend/internal/definitionkit/configmodel"
	"ones.local/backend/internal/domain/openplatform"
	domainworkitem "ones.local/backend/internal/domain/workitem"
	"ones.local/backend/internal/platform/errs"
	"ones.local/backend/internal/platform/schema"
	"ones.local/backend/internal/testworld"
	"ones.local/backend/internal/testworld/pgfixture"
	"ones.local/backend/internal/testworld/projectfixture"
	"ones.local/backend/internal/workitemkit"
)

func TestProjectAttachmentSharedQuotaOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	project := createQuotaAttachmentProject(t, world, admin, "共享附件配额")
	_, err := world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	scopes := []string{openplatform.ApplicationScopeWorkItemsWrite}
	credential := installViewFixtureApp(t, world, admin, project, "附件配额测试应用", "editor", scopes)
	application := issueViewFixtureApp(t, world, credential, scopes)

	const quota = 250 << 20
	seedProjectAttachmentUsage(t, db, admin, project.ID, quota-5)
	upload := func(ctx context.Context, actor testworld.Actor, payload string) (domainworkitem.WorkItemAttachment, error) {
		return world.WorkItems.UploadWorkItemAttachment(ctx, workItemActorForAPITest(t, actor), project.ID, "容量测试.txt", []byte(payload))
	}
	owned, err := upload(ctx, editor, "abc")
	must(t, err)
	item, err := createAPITestRecord(t, world.WorkItems, ctx, editor, project.ID, workitemkit.CreateWorkItemInput{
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
	var problem *errs.Error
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
		file domainworkitem.WorkItemAttachment
		err  error
	}
	results := make(chan receipt, 2)
	for _, actor := range []testworld.Actor{editor, application} {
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
	other := createQuotaAttachmentProject(t, world, admin, "另一项目有独立的共享配额")
	uploadAPITestAttachment(t, world, admin, other.ID, "不受前一项目影响.txt", []byte("other"))
}

func seedProjectAttachmentUsage(t *testing.T, db *sql.DB, actor testworld.Actor, projectID string, used int64) {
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
		actor.TenantID, projectID, actor.MemberID, used, domainworkitem.MaxWorkItemAttachmentBytes)
	must(t, err)
	_, err = tx.ExecContext(ctx, `ALTER TABLE project_attachments ADD CONSTRAINT project_attachments_check
		CHECK (octet_length(content)=size_bytes) NOT VALID`)
	must(t, err)
	must(t, tx.Commit())
}

const attachmentTypeID = "attachment-entry"
const requiredAttachmentField = "documents"
const optionalAttachmentField = "supporting"

func createQuotaAttachmentProject(t *testing.T, world *projectfixture.World, owner testworld.Actor, name string) definitionkit.Project {
	t.Helper()
	project, err := createAPITestProjectInOwnSpace(t, world, owner, configmodel.CreateProjectInput{Name: name})
	must(t, err)
	_, err = publishAPITestDefinition(t.Context(), world.Definition, definitionActorForAPITest(t, owner), project.ID, configmodel.ProjectDefinition{
		Types: []configmodel.ProjectWorkItemType{{ID: attachmentTypeID, Key: attachmentTypeID, Name: "带附件的工作项",
			FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: requiredAttachmentField, Required: true}, {FieldID: optionalAttachmentField}}}},
		Fields: []configmodel.ProjectField{
			{ID: requiredAttachmentField, Key: requiredAttachmentField, Name: "文档", Kind: "attachment"},
			{ID: optionalAttachmentField, Key: optionalAttachmentField, Name: "补充材料", Kind: "attachment"},
		},
	})
	must(t, err)
	return project
}

func attachmentFieldValue(t *testing.T, ids ...string) json.RawMessage {
	t.Helper()
	if ids == nil {
		ids = []string{}
	}
	value, err := json.Marshal(ids)
	must(t, err)
	return value
}

func assertAttachmentIDs(t *testing.T, record workitemkit.Record, fieldID string, want ...string) {
	t.Helper()
	var ids []string
	must(t, json.Unmarshal(record.Values[fieldID], &ids))
	if ids == nil || !slices.Equal(ids, want) {
		t.Fatalf("attachment IDs for %s = %v, want %v", fieldID, ids, want)
	}
}

func uploadAPITestAttachment(t *testing.T, world *projectfixture.World, actor testworld.Actor, projectID, fileName string, content []byte) domainworkitem.WorkItemAttachment {
	t.Helper()
	file, err := world.WorkItems.UploadWorkItemAttachment(t.Context(), workItemActorForAPITest(t, actor), projectID, fileName, content)
	must(t, err)
	digest := sha256.Sum256(content)
	if file.ID == "" || file.FileName != fileName || file.SizeBytes != int64(len(content)) || file.SHA256 != hex.EncodeToString(digest[:]) ||
		time.Until(file.ExpiresAt) < 23*time.Hour || time.Until(file.ExpiresAt) > 25*time.Hour {
		t.Fatalf("unexpected upload receipt: %+v", file)
	}
	return file
}

func assertAttachmentTestDownload(t *testing.T, world *projectfixture.World, actor testworld.Actor, projectID, recordID string, file domainworkitem.WorkItemAttachment, content []byte) {
	t.Helper()
	metadata, body, err := world.WorkItems.DownloadWorkItemAttachment(t.Context(), workItemActorForAPITest(t, actor), projectID, recordID, file.ID)
	must(t, err)
	if metadata.ID != file.ID || metadata.FileName != file.FileName || metadata.SizeBytes != file.SizeBytes || metadata.SHA256 != file.SHA256 ||
		!metadata.ExpiresAt.Equal(file.ExpiresAt) || !bytes.Equal(body, content) {
		t.Fatalf("download bytes or metadata changed: metadata %+v, length %d, upload %+v, length %d", metadata, len(body), file, len(content))
	}
}
