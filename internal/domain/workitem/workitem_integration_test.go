package workitem_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/definitionkit/configmodel"
	"ones.local/backend/internal/domain/workitem"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/errs"
	"ones.local/backend/internal/platform/filestore"
	platformid "ones.local/backend/internal/platform/id"
	platformschema "ones.local/backend/internal/platform/schema"
	"ones.local/backend/internal/searchkit"
	"ones.local/backend/internal/testworld/workitemfixture"
	"ones.local/backend/internal/workitemkit"
)

type recordedSearchComment struct {
	tenantID  string
	projectID string
	recordID  string
	commentID string
	body      string
}

type recordingSearchWriter struct {
	comments []recordedSearchComment
}

func (r *recordingSearchWriter) WriteCatalogTitle(_ context.Context, _ *sql.Tx, _, _, _, _, _ string) error {
	return nil
}

func (r *recordingSearchWriter) SyncRecordText(_ context.Context, _ *sql.Tx, _, _ string, _ searchkit.RecordTextInput, _ bool, _ []string) error {
	return nil
}

func (r *recordingSearchWriter) SyncRecordComment(_ context.Context, _ *sql.Tx, tenantID, projectID string, comment searchkit.RecordCommentInput) error {
	r.comments = append(r.comments, recordedSearchComment{
		tenantID: tenantID, projectID: projectID, recordID: comment.RecordID,
		commentID: comment.CommentID, body: comment.Body,
	})
	return nil
}

func (r *recordingSearchWriter) RemoveRecordDocuments(_ context.Context, _ *sql.Tx, _, _ string, _ []string) error {
	return nil
}

func (r *recordingSearchWriter) SyncRecordDocumentsBatch(_ context.Context, _ *sql.Tx, _, _ string, _ []string) error {
	return nil
}

func (r *recordingSearchWriter) SeedDemoRecordDocuments(_ context.Context, _ *sql.Tx, _, _ string) error {
	return nil
}

func (r *recordingSearchWriter) SeedDemoCatalogDocuments(_ context.Context, _ *sql.Tx, _, _ string) error {
	return nil
}

func openWorkItemTestDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv("ONES_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set ONES_TEST_DATABASE_URL to enable WorkItem PostgreSQL integration tests")
	}
	ctx := t.Context()
	cfg, err := pgx.ParseConfig(dsn)
	mustWI(t, err)
	admin := stdlib.OpenDB(*cfg.Copy())
	t.Cleanup(func() { _ = admin.Close() })

	id, err := platformid.NewString()
	mustWI(t, err)
	schema := pgx.Identifier{"ones_workitem_" + strings.ReplaceAll(id, "-", "")}.Sanitize()
	execWI(t, admin, `CREATE SCHEMA `+schema)
	t.Cleanup(func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if _, err := admin.ExecContext(cleanCtx, `DROP SCHEMA `+schema+` CASCADE`); err != nil {
			t.Errorf("drop isolated WorkItem schema: %v", err)
		}
	})

	if cfg.RuntimeParams == nil {
		cfg.RuntimeParams = make(map[string]string)
	}
	cfg.RuntimeParams["search_path"] = schema + ",extensions,public"
	db := stdlib.OpenDB(*cfg)
	t.Cleanup(func() { _ = db.Close() })

	mustWI(t, platformschema.Migrate(ctx, db))
	return db
}

func mustWI(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func execWI(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	_, err := db.ExecContext(t.Context(), query, args...)
	mustWI(t, err)
}

func seedMember(t *testing.T, db *sql.DB, tenantID, memberID string) workitem.Actor {
	t.Helper()
	userID, err := platformid.NewString()
	mustWI(t, err)
	execWI(t, db, `INSERT INTO users (id, name) VALUES ($1, $2)`, userID, memberID)
	execWI(t, db, `INSERT INTO tenant_members (tenant_id, id, user_id, name) VALUES ($1, $2, $3, $2)`, tenantID, memberID, userID)
	subject, err := authz.NewMemberSubject(tenantID, memberID)
	mustWI(t, err)
	return workitem.Actor{Subject: subject, RequestID: "workitem-test"}
}

func requireWIErr(t *testing.T, err error, status int, code string) {
	t.Helper()
	var domainErr *errs.Error
	if !errors.As(err, &domainErr) || domainErr.Status != status || domainErr.Code != code {
		t.Fatalf("got error %v, want (%d, %s)", err, status, code)
	}
}

func TestWorkItemDomainCollabLifecycleOnPostgres(t *testing.T) {
	db := openWorkItemTestDB(t)
	ctx := t.Context()

	const tenantID, spaceID, projectID, typeID, fieldID = "tenant-wi", "space-wi", "proj-wi", "task", "proof"
	execWI(t, db, `INSERT INTO tenants (id, name, slug) VALUES ($1, 'WorkItem Tenant', $1)`, tenantID)
	admin := seedMember(t, db, tenantID, "admin-wi")
	editor := seedMember(t, db, tenantID, "editor-wi")
	viewer := seedMember(t, db, tenantID, "viewer-wi")

	def := configmodel.ProjectDefinition{
		Revision: 1,
		Roles: []configmodel.ProjectRoleDefinition{
			{ID: "qa", Key: "qa", Name: "QA", Multiple: false},
			{ID: "dev", Key: "dev", Name: "Dev", Multiple: true},
		},
		Types: []configmodel.ProjectWorkItemType{
			{
				ID: typeID, Key: typeID, Name: "Task",
				RoleDefaultRules: []configmodel.RoleDefaultRule{
					{ID: "r-qa", RoleID: "qa", BindingKey: "qa-key"},
					{ID: "r-dev", RoleID: "dev", BindingKey: "dev-key"},
				},
			},
		},
	}
	defJSON, err := json.Marshal(def)
	mustWI(t, err)

	execWI(t, db, `INSERT INTO spaces (tenant_id, id, name) VALUES ($1, $2, 'WorkItem Space')`, tenantID, spaceID)
	execWI(t, db, `INSERT INTO projects (tenant_id, id, name, space_id) VALUES ($1, $2, 'WorkItem Project', $3)`, tenantID, projectID, spaceID)
	execWI(t, db, `INSERT INTO project_config_revisions (tenant_id, project_id, revision, snapshot, definition) VALUES ($1, $2, 1, '{}'::jsonb, $3::jsonb)`, tenantID, projectID, string(defJSON))
	execWI(t, db, `UPDATE projects SET current_config_revision = 1 WHERE tenant_id = $1 AND id = $2`, tenantID, projectID)
	execWI(t, db, `INSERT INTO project_members (tenant_id, project_id, member_id, role) VALUES ($1,$2,$3,'admin'),($1,$2,$4,'editor'),($1,$2,$5,'viewer')`,
		tenantID, projectID, admin.MemberID(), editor.MemberID(), viewer.MemberID())
	execWI(t, db, `INSERT INTO entity_types (tenant_id, project_id, id, key, name) VALUES ($1, $2, $3, $3, 'Task')`, tenantID, projectID, typeID)
	execWI(t, db, `INSERT INTO field_defs (tenant_id, project_id, type_id, id, key, name, kind) VALUES ($1, $2, $3, $4, $4, 'Proof', 'attachment')`, tenantID, projectID, typeID, fieldID)
	execWI(t, db, `INSERT INTO project_record_flows (tenant_id, project_id, config_revision, type_id, flow_key, snapshot) VALUES ($1, $2, 1, $3, 'default', '{}'::jsonb)`, tenantID, projectID, typeID)

	recordID := uuid.Must(uuid.NewV7()).String()
	execWI(t, db, `INSERT INTO records (tenant_id, project_id, id, type_id, title, status, config_revision, flow_key, created_by_member_id)
		VALUES ($1, $2, $3, $4, 'Collab Item', 'todo', 1, 'default', $5)`, tenantID, projectID, recordID, typeID, admin.MemberID())

	searchSpy := &recordingSearchWriter{}
	var events []string
	mux := http.NewServeMux()
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	files, err := filestore.NewLocal(filestore.LocalConfig{
		Directory: t.TempDir(), BaseURL: server.URL + "/files/", SigningKey: bytes.Repeat([]byte{1}, 32),
	})
	mustWI(t, err)
	t.Cleanup(func() { mustWI(t, files.Close()) })
	mux.Handle("/files/", files)
	svc := workitem.NewService(
		platformdb.NewTxManager(db), workitemfixture.RecordWrites(),
		workitem.WithSearchWriter(searchSpy),
		workitem.WithFileStore(files),
		workitem.WithProjectEvents(workitemkit.ProjectEventWriterFunc(func(
			_ context.Context, _ *sql.Tx, _ workitemkit.Actor, _ string, eventType string, _ workitemkit.ProjectEventResource, _ any,
		) error {
			events = append(events, eventType)
			return nil
		})),
	)

	// 1. Comments + @-mentions + idempotency + direct search indexing
	comment, err := svc.CreateRecordComment(ctx, editor, projectID, recordID, workitem.CreateRecordCommentInput{
		Body: "  initial comment  ", MentionMemberIDs: []string{viewer.MemberID()},
	}, "wi-idem-1")
	mustWI(t, err)
	if comment.Body != "initial comment" || comment.Revision != 1 || !slices.Equal(comment.MentionMemberIDs, []string{viewer.MemberID()}) {
		t.Fatalf("unexpected created comment: %+v", comment)
	}
	replay, err := svc.CreateRecordComment(ctx, editor, projectID, recordID, workitem.CreateRecordCommentInput{
		Body: "initial comment", MentionMemberIDs: []string{viewer.MemberID()},
	}, "wi-idem-1")
	mustWI(t, err)
	if replay.ID != comment.ID {
		t.Fatalf("idempotency replay returned different id: %s vs %s", replay.ID, comment.ID)
	}
	updated, err := svc.UpdateRecordComment(ctx, editor, projectID, recordID, comment.ID, workitem.UpdateRecordCommentInput{
		Body: "edited comment", Revision: comment.Revision,
	})
	mustWI(t, err)
	if updated.Revision != 2 || updated.Body != "edited comment" {
		t.Fatalf("unexpected updated comment: %+v", updated)
	}
	mustWI(t, svc.DeleteRecordComment(ctx, editor, projectID, recordID, comment.ID, updated.Revision))
	if len(searchSpy.comments) != 3 ||
		searchSpy.comments[0].body != "initial comment" ||
		searchSpy.comments[1].body != "edited comment" ||
		searchSpy.comments[2].body != "" {
		t.Fatalf("unexpected search comment sync calls: %+v", searchSpy.comments)
	}

	// 2. Followers + FollowedRecords
	mustWI(t, svc.SetRecordFollower(ctx, viewer, projectID, recordID, "", true))
	followers, err := svc.RecordFollowers(ctx, viewer, projectID, recordID, workitem.RecordPageQuery{})
	mustWI(t, err)
	if len(followers.Items) != 1 || followers.Items[0].MemberID != viewer.MemberID() {
		t.Fatalf("unexpected followers: %+v", followers)
	}
	followed, err := svc.FollowedRecords(ctx, viewer, workitem.FollowedRecordQuery{ProjectID: projectID})
	mustWI(t, err)
	if len(followed.Items) != 1 || followed.Items[0].RecordID != recordID {
		t.Fatalf("unexpected followed records: %+v", followed)
	}
	mustWI(t, svc.SetRecordFollower(ctx, viewer, projectID, recordID, "", false))

	// 3. Direct attachment upload, transactional binding, and signed download.
	payload := []byte("evidence-bytes")
	upload, err := svc.InitiateWorkItemAttachment(ctx, editor, projectID, workitem.WorkItemAttachmentUploadInput{
		FileName: "evidence.bin", ContentType: "application/octet-stream", SizeBytes: int64(len(payload)),
		SHA256: fmt.Sprintf("%x", sha256.Sum256(payload)),
	})
	mustWI(t, err)
	_, err = svc.ConfirmWorkItemAttachment(ctx, editor, projectID, upload.Attachment.ID)
	requireWIErr(t, err, http.StatusConflict, "attachment_upload_missing")
	tx, err := db.BeginTx(ctx, nil)
	mustWI(t, err)
	claim := workitemkit.AttachmentClaimInput{
		TenantID: tenantID, ProjectID: projectID, RecordID: recordID, FieldID: fieldID,
		MemberID: editor.MemberID(), AttachmentIDs: []string{upload.Attachment.ID},
	}
	err = workitemfixture.DomainWriter().AttachmentClaims.ClaimRecordAttachments(ctx, tx, claim)
	requireWIErr(t, err, http.StatusBadRequest, "invalid_attachment_reference")
	mustWI(t, tx.Rollback())
	uploadResponse := signedWorkItemAttachmentRequest(t, server.Client(), http.MethodPut, upload.Upload, payload)
	_ = uploadResponse.Body.Close()
	if uploadResponse.StatusCode < 200 || uploadResponse.StatusCode >= 300 {
		t.Fatalf("direct PUT status = %d", uploadResponse.StatusCode)
	}
	att, err := svc.ConfirmWorkItemAttachment(ctx, editor, projectID, upload.Attachment.ID)
	mustWI(t, err)
	tx, err = db.BeginTx(ctx, nil)
	mustWI(t, err)
	mustWI(t, workitemfixture.DomainWriter().AttachmentClaims.ClaimRecordAttachments(ctx, tx, claim))
	attrJSON, err := json.Marshal(map[string][]string{fieldID: {att.ID}})
	mustWI(t, err)
	_, err = tx.ExecContext(ctx, `UPDATE records SET attributes = $4::jsonb WHERE (tenant_id, project_id, id) = ($1, $2, $3)`,
		tenantID, projectID, recordID, string(attrJSON))
	mustWI(t, err)
	mustWI(t, tx.Commit())

	download, err := svc.DownloadWorkItemAttachment(ctx, viewer, projectID, recordID, att.ID)
	mustWI(t, err)
	downloadResponse := signedWorkItemAttachmentRequest(t, server.Client(), http.MethodGet, download.Download, nil)
	defer downloadResponse.Body.Close()
	data, err := io.ReadAll(downloadResponse.Body)
	mustWI(t, err)
	if download.Attachment != att || downloadResponse.StatusCode != http.StatusOK || !bytes.Equal(data, payload) {
		t.Fatalf("unexpected downloaded attachment: meta=%+v status=%d len=%d", download.Attachment, downloadResponse.StatusCode, len(data))
	}
	checkAttachmentConfirmationRollback(t, db, svc, files, server.Client(), editor, projectID, payload)

	// 4. Role default bindings + collaborator adoption/prune/member clear
	replaced, err := svc.ReplaceProjectRoleDefaultBindings(ctx, admin, projectID, workitem.ReplaceProjectRoleDefaultBindingsInput{
		ExpectedRevision: 0,
		Bindings: []workitem.ProjectRoleDefaultBinding{
			{Key: "qa-key", MemberIDs: []string{editor.MemberID()}},
			{Key: "dev-key", MemberIDs: []string{admin.MemberID(), editor.MemberID()}},
		},
	})
	mustWI(t, err)
	if replaced.Revision != 1 || len(replaced.Bindings) != 2 {
		t.Fatalf("unexpected bindings: %+v", replaced)
	}
	tx2, err := db.BeginTx(ctx, nil)
	mustWI(t, err)
	collab := workitem.ProjectRoleDefaultCollaborator()
	requireWIErr(t, collab.CheckAdoption(ctx, tx2, tenantID, projectID, map[string]int{"dev-key": 1}), http.StatusConflict, "role_default_bindings_incompatible")
	mustWI(t, collab.PruneBindings(ctx, tx2, tenantID, projectID, map[string]int{"dev-key": 50}))
	mustWI(t, workitem.ClearProjectRoleDefaultMemberTx(ctx, tx2, tenantID, projectID, editor.MemberID()))
	mustWI(t, tx2.Commit())

	after, err := svc.ProjectRoleDefaultBindings(ctx, admin, projectID)
	mustWI(t, err)
	if after.Revision != 3 || len(after.Bindings) != 1 || after.Bindings[0].Key != "dev-key" || !slices.Equal(after.Bindings[0].MemberIDs, []string{admin.MemberID()}) {
		t.Fatalf("unexpected bindings after prune and clear: %+v", after)
	}
	for _, wantEvent := range []string{
		"work_item.comment_created", "work_item.comment_mentioned",
		"work_item.comment_updated", "work_item.comment_deleted",
		"work_item.followed", "work_item.unfollowed",
		"project.role_default_bindings_updated",
	} {
		if !slices.Contains(events, wantEvent) {
			t.Fatalf("missing emitted event %q in %v", wantEvent, events)
		}
	}
}

func signedWorkItemAttachmentRequest(t *testing.T, client *http.Client, method string, signed filestore.SignedRequest, payload []byte) *http.Response {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), method, signed.URL, bytes.NewReader(payload))
	mustWI(t, err)
	for key, value := range signed.Headers {
		request.Header.Set(key, value)
	}
	response, err := client.Do(request)
	mustWI(t, err)
	return response
}

func checkAttachmentConfirmationRollback(t *testing.T, db *sql.DB, svc *workitem.Service, files filestore.Store,
	client *http.Client, editor workitem.Actor, projectID string, payload []byte,
) {
	t.Helper()
	ctx := t.Context()
	orphan, err := svc.InitiateWorkItemAttachment(ctx, editor, projectID, workitem.WorkItemAttachmentUploadInput{
		FileName: "rollback.bin", ContentType: "application/octet-stream", SizeBytes: int64(len(payload)),
		SHA256: fmt.Sprintf("%x", sha256.Sum256(payload)),
	})
	mustWI(t, err)
	response := signedWorkItemAttachmentRequest(t, client, http.MethodPut, orphan.Upload, payload)
	_ = response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		t.Fatalf("direct PUT status = %d", response.StatusCode)
	}
	execWI(t, db, `CREATE FUNCTION reject_attachment_confirmation() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'forced attachment confirmation rollback'; END;
	$$`)
	execWI(t, db, `CREATE TRIGGER reject_attachment_confirmation BEFORE UPDATE OF confirmed_at ON project_attachments
		FOR EACH ROW WHEN (OLD.confirmed_at IS NULL AND NEW.confirmed_at IS NOT NULL)
		EXECUTE FUNCTION reject_attachment_confirmation()`)
	_, err = svc.ConfirmWorkItemAttachment(ctx, editor, projectID, orphan.Attachment.ID)
	if err == nil || !strings.Contains(err.Error(), "forced attachment confirmation rollback") {
		t.Fatalf("confirmation failure = %v", err)
	}
	execWI(t, db, `DROP TRIGGER reject_attachment_confirmation ON project_attachments`)
	var stillPending bool
	mustWI(t, db.QueryRowContext(ctx, `SELECT confirmed_at IS NULL FROM project_attachments
		WHERE (tenant_id, project_id, id) = ($1, $2, $3)`, editor.TenantID(), projectID, orphan.Attachment.ID).Scan(&stillPending))
	if !stillPending {
		t.Fatal("failed transaction confirmed the attachment")
	}
	key := "attachments/" + orphan.Attachment.ID
	_, err = files.Stat(ctx, key)
	mustWI(t, err)

	// Advance the persisted reservation into the first cleanup window.
	execWI(t, db, `UPDATE project_attachments SET uploaded_at = now() - interval '20 minutes',
		upload_expires_at = now() - interval '5 minutes', recycle_at = now() - interval '5 minutes'
		WHERE (tenant_id, project_id, id) = ($1, $2, $3)`, editor.TenantID(), projectID, orphan.Attachment.ID)
	removed, err := svc.CleanupWorkItemAttachments(ctx)
	mustWI(t, err)
	if removed != 0 {
		t.Fatalf("first sweep removed metadata for %d attachments, want retained tombstone", removed)
	}
	_, err = files.Stat(ctx, key)
	if !errors.Is(err, filestore.ErrNotFound) {
		t.Fatalf("after first sweep external Stat = %v, want not found", err)
	}
	_, err = svc.ConfirmWorkItemAttachment(ctx, editor, projectID, orphan.Attachment.ID)
	requireWIErr(t, err, http.StatusNotFound, "attachment_not_found")

	execWI(t, db, `UPDATE project_attachments SET uploaded_at = now() - interval '100 minutes',
		upload_expires_at = now() - interval '85 minutes', recycle_at = now() - interval '25 minutes'
		WHERE (tenant_id, project_id, id) = ($1, $2, $3)`, editor.TenantID(), projectID, orphan.Attachment.ID)
	removed, err = svc.CleanupWorkItemAttachments(ctx)
	mustWI(t, err)
	if removed != 1 {
		t.Fatalf("second sweep removed %d metadata rows, want 1", removed)
	}
}

func TestWorkItemDomainLinksLifecycleOnPostgres(t *testing.T) {
	db := openWorkItemTestDB(t)
	ctx := t.Context()

	const tenantID, spaceID, projectID, typeID = "tenant-lk", "space-lk", "proj-lk", "task"
	execWI(t, db, `INSERT INTO tenants (id, name, slug) VALUES ($1, 'Links Tenant', $1)`, tenantID)
	admin := seedMember(t, db, tenantID, "admin-lk")
	editor := seedMember(t, db, tenantID, "editor-lk")

	one := 1
	def := configmodel.ProjectDefinition{
		Revision: 1,
		Types: []configmodel.ProjectWorkItemType{
			{ID: typeID, Key: typeID, Name: "Task"},
		},
		Relations: []configmodel.Relation{
			{ID: "rel-plain", Name: "Relates", ReverseName: "Related by", SourceTypeID: typeID, TargetTypeID: typeID, SourceMax: &one},
			{ID: "rel-parent", Name: "Parent", ReverseName: "Child", SourceTypeID: typeID, TargetTypeID: typeID, TargetMax: &one, Hierarchy: true},
		},
	}
	defJSON, err := json.Marshal(def)
	mustWI(t, err)

	execWI(t, db, `INSERT INTO spaces (tenant_id, id, name) VALUES ($1, $2, 'Links Space')`, tenantID, spaceID)
	execWI(t, db, `INSERT INTO projects (tenant_id, id, name, space_id) VALUES ($1, $2, 'Links Project', $3)`, tenantID, projectID, spaceID)
	execWI(t, db, `INSERT INTO project_config_revisions (tenant_id, project_id, revision, snapshot, definition) VALUES ($1, $2, 1, '{}'::jsonb, $3::jsonb)`, tenantID, projectID, string(defJSON))
	execWI(t, db, `UPDATE projects SET current_config_revision = 1 WHERE tenant_id = $1 AND id = $2`, tenantID, projectID)
	execWI(t, db, `INSERT INTO project_members (tenant_id, project_id, member_id, role) VALUES ($1,$2,$3,'admin'),($1,$2,$4,'editor')`,
		tenantID, projectID, admin.MemberID(), editor.MemberID())
	execWI(t, db, `INSERT INTO entity_types (tenant_id, project_id, id, key, name) VALUES ($1, $2, $3, $3, 'Task')`, tenantID, projectID, typeID)
	execWI(t, db, `INSERT INTO relation_defs (tenant_id, project_id, id, name, reverse_name, source_type_id, target_type_id, source_max, target_max, hierarchy)
		VALUES ($1, $2, 'rel-plain', 'Relates', 'Related by', $3, $3, 1, NULL, false),
		       ($1, $2, 'rel-parent', 'Parent', 'Child', $3, $3, NULL, 1, true)`, tenantID, projectID, typeID)
	execWI(t, db, `INSERT INTO project_record_flows (tenant_id, project_id, config_revision, type_id, flow_key, snapshot) VALUES ($1, $2, 1, $3, 'default', '{}'::jsonb)`, tenantID, projectID, typeID)

	recA := uuid.Must(uuid.NewV7()).String()
	recB := uuid.Must(uuid.NewV7()).String()
	recC := uuid.Must(uuid.NewV7()).String()
	recD := uuid.Must(uuid.NewV7()).String()
	for _, r := range []struct{ id, title string }{{recA, "Item A"}, {recB, "Item B"}, {recC, "Item C"}, {recD, "Item D"}} {
		execWI(t, db, `INSERT INTO records (tenant_id, project_id, id, type_id, title, status, config_revision, flow_key, created_by_member_id)
			VALUES ($1, $2, $3, $4, $5, 'todo', 1, 'default', $6)`, tenantID, projectID, r.id, typeID, r.title, admin.MemberID())
	}

	var events []string
	svc := workitem.NewService(
		platformdb.NewTxManager(db), workitemfixture.RecordWrites(),
		workitem.WithProjectEvents(workitemkit.ProjectEventWriterFunc(func(
			_ context.Context, _ *sql.Tx, _ workitemkit.Actor, _ string, eventType string, _ workitemkit.ProjectEventResource, _ any,
		) error {
			events = append(events, eventType)
			return nil
		})),
	)

	// 1. CreateLink + ListRecordLinks + ReplaceLink with idempotency replay and mismatch rejection
	created, err := svc.CreateLink(ctx, admin, projectID, workitem.CreateLinkInput{
		RelationID: "rel-plain", SourceID: recA, TargetID: recB,
	})
	mustWI(t, err)
	if created.RelationID != "rel-plain" || created.SourceID != recA || created.TargetID != recB {
		t.Fatalf("unexpected created link: %+v", created)
	}
	page, err := svc.ListRecordLinks(ctx, editor, projectID, recA, workitem.RecordLinkQueryInput{RelationID: "rel-plain", Direction: "outbound"})
	mustWI(t, err)
	if len(page.Items) != 1 || page.Items[0].Record.ID != recB {
		t.Fatalf("unexpected link page: %+v", page)
	}
	repIn := workitem.ReplaceLinkInput{
		Direction: "outbound", AnchorID: recA, PreviousID: recB, ReplacementID: recC, ExpectedConfigRevision: 1,
	}
	replaced, err := svc.ReplaceLink(ctx, admin, projectID, "rel-plain", repIn, "link-rep-1")
	mustWI(t, err)
	if replaced.TargetID != recC {
		t.Fatalf("unexpected replaced link: %+v", replaced)
	}
	replayed, err := svc.ReplaceLink(ctx, admin, projectID, "rel-plain", repIn, "link-rep-1")
	mustWI(t, err)
	if replayed != replaced {
		t.Fatalf("idempotency replay mismatch: %+v vs %+v", replayed, replaced)
	}
	badRep := repIn
	badRep.PreviousID = recC
	badRep.ReplacementID = recB
	_, err = svc.ReplaceLink(ctx, admin, projectID, "rel-plain", badRep, "link-rep-1")
	requireWIErr(t, err, http.StatusConflict, "idempotency_conflict")

	// 2. Hierarchy cycle prevention & single-parent enforcement
	_, err = svc.CreateLink(ctx, admin, projectID, workitem.CreateLinkInput{RelationID: "rel-parent", SourceID: recA, TargetID: recB})
	mustWI(t, err)
	_, err = svc.CreateLink(ctx, admin, projectID, workitem.CreateLinkInput{RelationID: "rel-parent", SourceID: recB, TargetID: recC})
	mustWI(t, err)
	// Cycle C -> A must be rejected with 409.
	_, err = svc.CreateLink(ctx, admin, projectID, workitem.CreateLinkInput{RelationID: "rel-parent", SourceID: recC, TargetID: recA})
	requireWIErr(t, err, http.StatusConflict, "record_hierarchy_cycle")
	// Second parent for B (D -> B) must be rejected with 409.
	_, err = svc.CreateLink(ctx, admin, projectID, workitem.CreateLinkInput{RelationID: "rel-parent", SourceID: recD, TargetID: recB})
	requireWIErr(t, err, http.StatusConflict, "record_hierarchy_parent_exists")

	// 3. DeleteLink + transactional LinkWriter insert/delete
	mustWI(t, svc.DeleteLink(ctx, admin, projectID, workitem.Link{RelationID: "rel-plain", SourceID: recA, TargetID: recC}))
	tx, err := db.BeginTx(ctx, nil)
	mustWI(t, err)
	inserted, err := workitemfixture.DomainWriter().Links.InsertLink(ctx, tx, workitemkit.InsertLinkInput{
		Actor: admin, ProjectID: projectID, Admin: true,
		Link:         workitemkit.Link{RelationID: "rel-plain", SourceID: recA, TargetID: recB},
		SourceTypeID: typeID, TargetTypeID: typeID,
	})
	mustWI(t, err)
	if !inserted {
		t.Fatal("expected LinkWriter.InsertLink to report inserted=true")
	}
	mustWI(t, workitemfixture.DomainWriter().Links.DeleteLink(ctx, tx, tenantID, projectID, workitemkit.Link{RelationID: "rel-plain", SourceID: recA, TargetID: recB}))
	mustWI(t, tx.Commit())

	for _, wantEvent := range []string{"work_item.linked", "work_item.unlinked"} {
		if !slices.Contains(events, wantEvent) {
			t.Fatalf("missing emitted link event %q in %v", wantEvent, events)
		}
	}
}
