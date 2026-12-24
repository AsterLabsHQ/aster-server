package workitem_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	searchmodel "github.com/AsterLabsHQ/aster-server/internal/biz/search/model"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	platformschema "github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/data/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld/attachmentfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/workitemfixture"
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

func (r *recordingSearchWriter) SyncRecordText(_ context.Context, _ *sql.Tx, _, _ string, _ searchmodel.RecordTextInput, _ bool, _ []string) error {
	return nil
}

func (r *recordingSearchWriter) SyncRecordComment(_ context.Context, _ *sql.Tx, tenantID, projectID string, comment searchmodel.RecordCommentInput) error {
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

func seedMember(t *testing.T, db *sql.DB, tenantID, memberID string) workitembiz.Actor {
	t.Helper()
	userID, err := platformid.NewString()
	mustWI(t, err)
	execWI(t, db, `INSERT INTO users (id, name) VALUES ($1, $2)`, userID, memberID)
	execWI(t, db, `INSERT INTO tenant_members (tenant_id, id, user_id, name) VALUES ($1, $2, $3, $2)`, tenantID, memberID, userID)
	subject, err := authz.NewMemberSubject(tenantID, memberID)
	mustWI(t, err)
	return workitembiz.Actor{Subject: subject, RequestID: "workitem-test"}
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
	store := attachmentfixture.Open(t, nil)
	svc := workitem.NewService(
		platformdb.NewTxManager(db), workitemfixture.RecordWrites(),
		workitem.WithSearchWriter(searchSpy),
		workitem.WithFileStore(store),
		workitem.WithProjectEvents(workitemtx.ProjectEventWriterFunc(func(
			_ context.Context, _ *sql.Tx, _ workitemmodel.Actor, _ string, eventType string, _ workitemmodel.ProjectEventResource, _ any,
		) error {
			events = append(events, eventType)
			return nil
		})),
	)

	// 1. Comments + @-mentions + idempotency + direct search indexing
	comment, err := svc.CreateRecordComment(ctx, editor, projectID, recordID, workitembiz.CreateRecordCommentInput{
		Body: "  initial comment  ", MentionMemberIDs: []string{viewer.MemberID()},
	}, "wi-idem-1")
	mustWI(t, err)
	if comment.Body != "initial comment" || comment.Revision != 1 || !slices.Equal(comment.MentionMemberIDs, []string{viewer.MemberID()}) {
		t.Fatalf("unexpected created comment: %+v", comment)
	}
	replay, err := svc.CreateRecordComment(ctx, editor, projectID, recordID, workitembiz.CreateRecordCommentInput{
		Body: "initial comment", MentionMemberIDs: []string{viewer.MemberID()},
	}, "wi-idem-1")
	mustWI(t, err)
	if replay.ID != comment.ID {
		t.Fatalf("idempotency replay returned different id: %s vs %s", replay.ID, comment.ID)
	}
	updated, err := svc.UpdateRecordComment(ctx, editor, projectID, recordID, comment.ID, workitembiz.UpdateRecordCommentInput{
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
	followers, err := svc.RecordFollowers(ctx, viewer, projectID, recordID, workitembiz.RecordPageQuery{})
	mustWI(t, err)
	if len(followers.Items) != 1 || followers.Items[0].MemberID != viewer.MemberID() {
		t.Fatalf("unexpected followers: %+v", followers)
	}
	followed, err := svc.FollowedRecords(ctx, viewer, workitembiz.FollowedRecordQuery{ProjectID: projectID})
	mustWI(t, err)
	if len(followed.Items) != 1 || followed.Items[0].RecordID != recordID {
		t.Fatalf("unexpected followed records: %+v", followed)
	}
	mustWI(t, svc.SetRecordFollower(ctx, viewer, projectID, recordID, "", false))

	// 3. Roll back the whole mount (including accounting), then retry and download.
	payload := []byte("evidence-bytes")
	att := attachmentfixture.Upload(t, db, store, svc, editor, projectID, "evidence.bin", payload)
	claim := workitemmodel.AttachmentClaimInput{
		TenantID: tenantID, ProjectID: projectID, RecordID: recordID, FieldID: fieldID,
		MemberID: editor.MemberID(), AttachmentIDs: []string{att.ID},
	}
	claims := workitemfixture.DomainWriter().AttachmentClaims
	tx, err := db.BeginTx(ctx, nil)
	mustWI(t, err)
	mustWI(t, claims.ClaimRecordAttachments(ctx, tx, claim))
	mustWI(t, tx.Rollback())
	var untouched bool
	mustWI(t, db.QueryRowContext(ctx, `SELECT u.state='verified' AND q.reserved_bytes=u.size_bytes AND q.used_bytes=0
		AND NOT EXISTS (SELECT 1 FROM file_objects WHERE id=u.id)
		FROM file_uploads u JOIN file_quotas q USING(tenant_id,project_id)
		WHERE (u.tenant_id,u.project_id,u.id)=($1,$2,$3)`, tenantID, projectID, att.ID).Scan(&untouched))
	if !untouched {
		t.Fatal("aborted record command consumed the file or changed quota")
	}
	tx, err = db.BeginTx(ctx, nil)
	mustWI(t, err)
	mustWI(t, claims.ClaimRecordAttachments(ctx, tx, claim))
	attrJSON, err := json.Marshal(map[string][]string{fieldID: {att.ID}})
	mustWI(t, err)
	_, err = tx.ExecContext(ctx, `UPDATE records SET attributes = $4::jsonb WHERE (tenant_id, project_id, id) = ($1, $2, $3)`,
		tenantID, projectID, recordID, string(attrJSON))
	mustWI(t, err)
	mustWI(t, tx.Commit())

	download, err := svc.DownloadWorkItemAttachment(ctx, viewer, projectID, recordID, att.ID)
	mustWI(t, err)
	if download.Attachment != att || !bytes.Equal(attachmentfixture.Download(t, download.Download), payload) {
		t.Fatalf("unexpected downloaded attachment: %+v", download.Attachment)
	}
	listed, err := svc.RecordAttachments(ctx, viewer, projectID, []string{recordID, att.ID})
	mustWI(t, err)
	if len(listed) != 1 || listed[0].RecordID != recordID || len(listed[0].Attachments) != 1 || listed[0].Attachments[0].ID != att.ID ||
		listed[0].Attachments[0].FieldID != fieldID || listed[0].Attachments[0].FileName != att.FileName || listed[0].Attachments[0].SizeBytes != att.SizeBytes {
		t.Fatalf("listed attachments: %+v", listed)
	}
	// The row alone cannot authorize a download if the value was removed.
	execWI(t, db, `UPDATE records SET attributes='{}' WHERE id=$1`, recordID)
	listed, err = svc.RecordAttachments(ctx, viewer, projectID, []string{recordID})
	mustWI(t, err)
	if len(listed) != 0 {
		t.Fatalf("a removed value still lists its file: %+v", listed)
	}
	_, err = svc.DownloadWorkItemAttachment(ctx, viewer, projectID, recordID, att.ID)
	requireWIErr(t, err, http.StatusNotFound, "attachment_not_found")
	tx, err = db.BeginTx(ctx, nil)
	mustWI(t, err)
	claim.AttachmentIDs = nil
	mustWI(t, claims.ClaimRecordAttachments(ctx, tx, claim))
	mustWI(t, tx.Commit())
	var retiring bool
	mustWI(t, db.QueryRowContext(ctx, `SELECT state='discarding' AND charge='used'
		AND delete_after>clock_timestamp() AND NOT EXISTS(SELECT 1 FROM record_file_bindings WHERE file_id=$1)
		FROM file_uploads WHERE id=$1`, att.ID).Scan(&retiring))
	if !retiring || !bytes.Equal(attachmentfixture.Download(t, download.Download), payload) {
		t.Fatal("detaching must retain bytes and charge through the existing download window")
	}

	// 4. Role default bindings + collaborator adoption/prune/member clear
	replaced, err := svc.ReplaceProjectRoleDefaultBindings(ctx, admin, projectID, workitembiz.ReplaceProjectRoleDefaultBindingsInput{
		ExpectedRevision: 0,
		Bindings: []workitembiz.ProjectRoleDefaultBinding{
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
		workitem.WithProjectEvents(workitemtx.ProjectEventWriterFunc(func(
			_ context.Context, _ *sql.Tx, _ workitemmodel.Actor, _ string, eventType string, _ workitemmodel.ProjectEventResource, _ any,
		) error {
			events = append(events, eventType)
			return nil
		})),
	)

	// 1. CreateLink + ListRecordLinks + ReplaceLink with idempotency replay and mismatch rejection
	created, err := svc.CreateLink(ctx, admin, projectID, workitembiz.CreateLinkInput{
		RelationID: "rel-plain", SourceID: recA, TargetID: recB,
	})
	mustWI(t, err)
	if created.RelationID != "rel-plain" || created.SourceID != recA || created.TargetID != recB {
		t.Fatalf("unexpected created link: %+v", created)
	}
	page, err := svc.ListRecordLinks(ctx, editor, projectID, recA, workitembiz.RecordLinkQueryInput{RelationID: "rel-plain", Direction: "outbound"})
	mustWI(t, err)
	if len(page.Items) != 1 || page.Items[0].Record.ID != recB {
		t.Fatalf("unexpected link page: %+v", page)
	}
	repIn := workitembiz.ReplaceLinkInput{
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
	_, err = svc.CreateLink(ctx, admin, projectID, workitembiz.CreateLinkInput{RelationID: "rel-parent", SourceID: recA, TargetID: recB})
	mustWI(t, err)
	_, err = svc.CreateLink(ctx, admin, projectID, workitembiz.CreateLinkInput{RelationID: "rel-parent", SourceID: recB, TargetID: recC})
	mustWI(t, err)
	// Cycle C -> A must be rejected with 409.
	_, err = svc.CreateLink(ctx, admin, projectID, workitembiz.CreateLinkInput{RelationID: "rel-parent", SourceID: recC, TargetID: recA})
	requireWIErr(t, err, http.StatusConflict, "record_hierarchy_cycle")
	// Second parent for B (D -> B) must be rejected with 409.
	_, err = svc.CreateLink(ctx, admin, projectID, workitembiz.CreateLinkInput{RelationID: "rel-parent", SourceID: recD, TargetID: recB})
	requireWIErr(t, err, http.StatusConflict, "record_hierarchy_parent_exists")

	// 3. DeleteLink + transactional LinkWriter insert/delete
	mustWI(t, svc.DeleteLink(ctx, admin, projectID, workitembiz.Link{RelationID: "rel-plain", SourceID: recA, TargetID: recC}))
	tx, err := db.BeginTx(ctx, nil)
	mustWI(t, err)
	inserted, err := workitemfixture.DomainWriter().Links.InsertLink(ctx, tx, workitemmodel.InsertLinkInput{
		Actor: admin, ProjectID: projectID, Admin: true,
		Link:         workitemmodel.Link{RelationID: "rel-plain", SourceID: recA, TargetID: recB},
		SourceTypeID: typeID, TargetTypeID: typeID,
	})
	mustWI(t, err)
	if !inserted {
		t.Fatal("expected LinkWriter.InsertLink to report inserted=true")
	}
	mustWI(t, workitemfixture.DomainWriter().Links.DeleteLink(ctx, tx, tenantID, projectID, workitemmodel.Link{RelationID: "rel-plain", SourceID: recA, TargetID: recB}))
	mustWI(t, tx.Commit())

	for _, wantEvent := range []string{"work_item.linked", "work_item.unlinked"} {
		if !slices.Contains(events, wantEvent) {
			t.Fatalf("missing emitted link event %q in %v", wantEvent, events)
		}
	}
}
