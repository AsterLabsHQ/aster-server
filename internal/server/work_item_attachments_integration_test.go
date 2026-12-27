package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/files"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	workitemdata "github.com/AsterLabsHQ/aster-server/internal/data/workitem"
	api "github.com/AsterLabsHQ/aster-server/internal/server"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/attachmentfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

const restrictedAttachmentField = "internal"

func makeLegacyAttachmentProject(t *testing.T, repo *projectfixture.World, actor testworld.Actor, name string) definitionmodel.Project {
	t.Helper()
	ctx := t.Context()
	project, err := createAPITestProjectInOwnSpace(t, repo, actor, configmodel.CreateProjectInput{Name: name})
	must(t, err)
	definition := configmodel.ProjectDefinition{
		Types: []configmodel.ProjectWorkItemType{{ID: attachmentTypeID, Key: attachmentTypeID, Name: "带附件的工作项",
			FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: requiredAttachmentField, Required: true}, {FieldID: optionalAttachmentField}}}},
		Fields: []configmodel.ProjectField{
			{ID: requiredAttachmentField, Key: requiredAttachmentField, Name: "文档", Kind: "attachment"},
			{ID: optionalAttachmentField, Key: optionalAttachmentField, Name: "补充材料", Kind: "attachment"},
		},
	}
	_, err = publishAPITestDefinition(ctx, repo.Definition, definitionActorForAPITest(t, actor), project.ID, definition)
	must(t, err)
	return project
}

func makeAdoptedAttachmentProject(t *testing.T, repo *projectfixture.World, admin testworld.Actor) (definitionmodel.Project, configmodel.ProjectDefinition) {
	t.Helper()
	ctx := t.Context()
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "附件字段空间")
	must(t, err)
	draft := configmodel.ProjectDefinition{}
	draft.Fields = []configmodel.ProjectField{
		{ID: requiredAttachmentField, Key: requiredAttachmentField, Name: "文档", Kind: "attachment"},
		{ID: optionalAttachmentField, Key: optionalAttachmentField, Name: "补充材料", Kind: "attachment"},
		{ID: restrictedAttachmentField, Key: restrictedAttachmentField, Name: "内部材料", Kind: "attachment"},
	}
	draft.Roles = []configmodel.ProjectRoleDefinition{{ID: "reviewer", Key: "reviewer", Name: "内部审核"}}
	draft.Types = []configmodel.ProjectWorkItemType{{ID: attachmentTypeID, Key: attachmentTypeID, Name: "材料归档", RoleIDs: []string{"reviewer"},
		FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: requiredAttachmentField, Required: true}, {FieldID: optionalAttachmentField},
			{FieldID: restrictedAttachmentField, ReadRoleIDs: []string{"reviewer"}, WriteRoleIDs: []string{"reviewer"}}}}}
	release := publishAPITestTemplate(t, repo, admin, space.ID, draft)
	project, err := createAPITestProjectFromTemplate(t, ctx, repo, admin, configmodel.CreateProjectInput{Name: "空间项目附件", SpaceID: space.ID}, release)
	must(t, err)
	return project, fieldTemplateDefinition(t, repo, admin, release)
}

func assertAttachmentTestMissing(t *testing.T, repo *projectfixture.World, actor testworld.Actor, projectID, recordID, attachmentID string) {
	t.Helper()
	result, err := repo.WorkItems.DownloadWorkItemAttachment(t.Context(), workItemActorForAPITest(t, actor), projectID, recordID, attachmentID)
	requireDomainError(t, err, http.StatusNotFound, "attachment_not_found")
	if result.Attachment.ID != "" || result.Download.URL != "" {
		t.Fatal("unauthorized attachment download returned metadata or a signed URL")
	}
}

func TestAttachmentClaimAtomicityOnPostgres(t *testing.T) {
	db := pgfixture.Open(t, t.Context())
	store := attachmentfixture.Open(t, nil)
	repo := projectfixture.New(db, workitemdata.WithFileStore(store))
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	ctx := t.Context()
	project := makeLegacyAttachmentProject(t, repo, admin, "测试附件上传和绑定")
	other := makeLegacyAttachmentProject(t, repo, admin, "隔离项目附件")
	foreign := otherTenantAdmin(t, db)
	foreignProject := makeLegacyAttachmentProject(t, repo, foreign, "隔离租户附件")
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	viewer := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	_, err := repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, viewer.MemberID, "viewer")
	must(t, err)
	firstBody := []byte("项目素材\r\n\x00\xff附件内容")
	secondBody := []byte("另一份材料\n")
	first := uploadAPITestAttachment(t, db, store, repo, admin, project.ID, "镜头 甲.bin", firstBody)
	second := uploadAPITestAttachment(t, db, store, repo, admin, project.ID, "镜头乙.png", secondBody)
	editorFile := uploadAPITestAttachment(t, db, store, repo, editor, project.ID, "成员拥有的文件.txt", []byte("成员文件"))
	wrongProject := uploadAPITestAttachment(t, db, store, repo, admin, other.ID, "属于另一项目.txt", []byte("同租户"))
	wrongTenant := uploadAPITestAttachment(t, db, store, repo, foreign, foreignProject.ID, "属于另一租户.txt", []byte("异租户"))
	_, err = repo.WorkItems.CreateFileUpload(ctx, workItemActorForAPITest(t, viewer), project.ID, attachmentfixture.Input("只读成员.txt", []byte("viewer")), "probe")
	requireDomainError(t, err, http.StatusForbidden, "project_read_only")
	_, err = repo.WorkItems.CreateFileUpload(ctx, workItemActorForAPITest(t, admin), project.ID, attachmentfixture.Input("../path.txt", []byte("invalid path")), "probe")
	requireDomainError(t, err, http.StatusBadRequest, "invalid_file_name")
	_, err = repo.WorkItems.CreateFileUpload(ctx, workItemActorForAPITest(t, admin), project.ID, attachmentfixture.Input("empty.txt", nil), "probe")
	requireDomainError(t, err, http.StatusBadRequest, "invalid_file_size")
	uploadAPITestAttachment(t, db, store, repo, admin, project.ID, "large.bin", make([]byte, (10<<20)+1))
	oversized := attachmentfixture.Input("oversized.bin", []byte("a"))
	oversized.SizeBytes = (20 << 30) + 1
	_, err = repo.WorkItems.CreateFileUpload(ctx, workItemActorForAPITest(t, admin), project.ID, oversized, "oversize")
	requireDomainError(t, err, http.StatusRequestEntityTooLarge, "file_too_large")

	form, err := repo.WorkItems.CreateRecordForm(ctx, workItemActorForAPITest(t, editor), project.ID, attachmentTypeID)
	must(t, err)
	fields := map[string]workitemmodel.RecordFormField{}
	for _, field := range form.Fields {
		fields[field.ID] = field
	}
	if fields[requiredAttachmentField].Kind != "attachment" || !fields[requiredAttachmentField].Required || fields[optionalAttachmentField].Required {
		t.Fatalf("attachment field definitions are missing from create form: %+v", form.Fields)
	}
	create := func(actor testworld.Actor, title string, values map[string]json.RawMessage, key string) (workitemmodel.Record, error) {
		return repo.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, actor), project.ID, workitemmodel.CreateWorkItemInput{TypeID: attachmentTypeID, Title: title, Values: values}, key)
	}
	_, err = create(admin, "缺少必填材料", nil, "")
	requireDomainError(t, err, http.StatusBadRequest, "required_field")
	_, err = create(admin, "提供空附件列表", map[string]json.RawMessage{requiredAttachmentField: attachmentFieldValue(t)}, "")
	requireDomainError(t, err, http.StatusBadRequest, "required_field")
	tooMany := make([]string, 21)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("syntactic-file-id-%d", i)
	}
	for _, value := range []json.RawMessage{attachmentFieldValue(t, first.ID, first.ID), attachmentFieldValue(t, tooMany...), json.RawMessage(`"a-string"`)} {
		_, err = create(admin, "附件列表形状无效", map[string]json.RawMessage{requiredAttachmentField: value}, "")
		requireDomainError(t, err, http.StatusBadRequest, "invalid_field_value")
	}
	for _, id := range []string{"missing-attachment", wrongProject.ID, wrongTenant.ID, editorFile.ID} {
		_, err = create(admin, "回滚部分附件绑定", map[string]json.RawMessage{requiredAttachmentField: attachmentFieldValue(t, first.ID, id)}, "atomic-claim")
		requireDomainError(t, err, http.StatusBadRequest, "invalid_attachment_reference")
	}
	_, err = create(editor, "成员不能绑定其他上传人的附件", map[string]json.RawMessage{requiredAttachmentField: attachmentFieldValue(t, first.ID)}, "")
	requireDomainError(t, err, http.StatusBadRequest, "invalid_attachment_reference")
	_, err = create(admin, "文件只能绑定到一个字段", map[string]json.RawMessage{
		requiredAttachmentField: attachmentFieldValue(t, first.ID), optionalAttachmentField: attachmentFieldValue(t, first.ID),
	}, "")
	requireDomainError(t, err, http.StatusBadRequest, "invalid_attachment_reference")
	var claimed int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM record_file_bindings WHERE (tenant_id,project_id) = ($1,$2)
		AND file_id IN ($3,$4)`, admin.TenantID, project.ID, first.ID, second.ID).Scan(&claimed))
	if claimed != 0 {
		t.Fatalf("rejected record creation left %d attachment claims", claimed)
	}
	values := map[string]json.RawMessage{requiredAttachmentField: attachmentFieldValue(t, second.ID, first.ID)}
	item, err := create(admin, "原有附件按顺序绑定", values, "atomic-claim")
	must(t, err)
	assertAttachmentIDs(t, item, requiredAttachmentField, second.ID, first.ID)
	refetched, err := repo.WorkItems.Record(ctx, workItemActorForAPITest(t, editor), project.ID, item.ID)
	must(t, err)
	assertAttachmentIDs(t, refetched, requiredAttachmentField, second.ID, first.ID)
	retry, err := create(admin, "原有附件按顺序绑定", values, "atomic-claim")
	must(t, err)
	if retry.ID != item.ID {
		t.Fatalf("attachment create idempotency created another record: %+v", retry)
	}
	assertAttachmentTestDownload(t, repo, viewer, project.ID, item.ID, first, firstBody)
	assertAttachmentTestDownload(t, repo, editor, project.ID, item.ID, second, secondBody)
	assertAttachmentTestMissing(t, repo, editor, project.ID, item.ID, editorFile.ID)
	assertAttachmentTestMissing(t, repo, admin, project.ID, item.ID, wrongProject.ID)
	assertAttachmentTestMissing(t, repo, admin, project.ID, item.ID, wrongTenant.ID)
	_, err = create(admin, "不能从之前的工作项借用文件", map[string]json.RawMessage{requiredAttachmentField: attachmentFieldValue(t, first.ID)}, "")
	requireDomainError(t, err, http.StatusConflict, "upload_consumed")

	valid := uploadAPITestAttachment(t, db, store, repo, editor, project.ID, "合法补充附件.txt", []byte("预期回滚后可绑定"))
	_, err = repo.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, editor), project.ID, item.ID, workitemtx.UpdateRecordTxInput{Revision: item.Revision,
		Values: map[string]json.RawMessage{optionalAttachmentField: attachmentFieldValue(t, valid.ID, first.ID)},
	})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_attachment_reference")
	refetched, err = repo.WorkItems.Record(ctx, workItemActorForAPITest(t, editor), project.ID, item.ID)
	must(t, err)
	if refetched.Values[optionalAttachmentField] != nil || refetched.Revision != item.Revision {
		t.Fatalf("failed update changed attachment state or record revision: %+v", refetched)
	}
	companion, err := create(editor, "使用失败更新里未绑定的文件", map[string]json.RawMessage{requiredAttachmentField: attachmentFieldValue(t, valid.ID)}, "")
	must(t, err)
	assertAttachmentIDs(t, companion, requiredAttachmentField, valid.ID)
	assertAttachmentTestMissing(t, repo, admin, project.ID, companion.ID, first.ID)

	_, err = db.ExecContext(ctx, `UPDATE file_uploads
		SET created_at=statement_timestamp()-interval '26 hours', expires_at=statement_timestamp()-interval '2 hours'
		WHERE (tenant_id,project_id)=($1,$2) AND id IN ($3,$4)`, admin.TenantID, project.ID, editorFile.ID, first.ID)
	must(t, err)
	_, err = create(editor, "过期上传不能绑定", map[string]json.RawMessage{requiredAttachmentField: attachmentFieldValue(t, editorFile.ID)}, "")
	requireDomainError(t, err, http.StatusBadRequest, "invalid_attachment_reference")
	item, err = repo.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, editor), project.ID, item.ID, workitemtx.UpdateRecordTxInput{
		Revision: item.Revision, Values: map[string]json.RawMessage{requiredAttachmentField: attachmentFieldValue(t, first.ID, second.ID)},
	})
	must(t, err)
	assertAttachmentIDs(t, item, requiredAttachmentField, first.ID, second.ID)
	worker := files.Client{Store: store}
	for range 2 {
		ran, err := worker.RunNext(ctx, db)
		must(t, err)
		if !ran {
			t.Fatal("expected expiration followed by garbage collection")
		}
	}
	var expired, kept bool
	must(t, db.QueryRowContext(ctx, `SELECT
		EXISTS (SELECT 1 FROM file_uploads WHERE (tenant_id,project_id,id)=($1,$2,$3) AND state='discarded' AND charge='released'),
		EXISTS (SELECT 1 FROM record_file_bindings WHERE (tenant_id,project_id,file_id)=($1,$2,$4) AND record_id=$5)`,
		admin.TenantID, project.ID, editorFile.ID, first.ID, item.ID).Scan(&expired, &kept))
	if !expired || !kept {
		t.Fatalf("expected an expired upload to be released and a binding retained: expired=%v bound=%v", expired, kept)
	}
	retained, err := repo.WorkItems.DownloadWorkItemAttachment(ctx, workItemActorForAPITest(t, viewer), project.ID, item.ID, first.ID)
	must(t, err)
	if !bytes.Equal(attachmentfixture.Download(t, retained.Download), firstBody) {
		t.Fatal("staging deadline affected the contents of a bound attachment")
	}
}

type attachmentReadStep struct{}

func (attachmentReadStep) TraceQueryStart(ctx context.Context, _ *pgx.Conn, query pgx.TraceQueryStartData) context.Context {
	if write, ok := ctx.Value(attachmentReadStep{}).(func()); ok && strings.Contains(query.SQL, "FROM record_file_bindings b") {
		write()
	}
	return ctx
}

func (attachmentReadStep) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestAttachmentAccessOnPostgres(t *testing.T) {
	db := pgfixture.OpenWithTracer(t, t.Context(), attachmentReadStep{})
	var clockOffset atomic.Int64
	now := func() time.Time { return time.Now().Add(time.Duration(clockOffset.Load())) }
	store := attachmentfixture.Open(t, now)
	repo := projectfixture.New(db, workitemdata.WithFileStore(store))
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	ctx := t.Context()
	project, draft := makeAdoptedAttachmentProject(t, repo, admin)
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	reviewer := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	for _, actor := range []testworld.Actor{editor, reviewer} {
		_, err := repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, actor.MemberID, "editor")
		must(t, err)
	}
	publicBody, sideBody, internalBody := []byte("公开材料"), []byte("可补充的文档"), []byte("仅供审核的内容")
	public := uploadAPITestAttachment(t, db, store, repo, admin, project.ID, "普通附件.txt", publicBody)
	side := uploadAPITestAttachment(t, db, store, repo, admin, project.ID, "补充附件.txt", sideBody)
	internal := uploadAPITestAttachment(t, db, store, repo, admin, project.ID, "内部附件.txt", internalBody)
	item, err := repo.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: attachmentTypeID, Title: "供成员编辑",
		Values: map[string]json.RawMessage{
			requiredAttachmentField:   attachmentFieldValue(t, public.ID),
			optionalAttachmentField:   attachmentFieldValue(t, side.ID),
			restrictedAttachmentField: attachmentFieldValue(t, internal.ID),
		}, RoleAssignments: map[string][]string{"reviewer": {reviewer.MemberID}},
	}, "")
	must(t, err)
	assertAttachmentTestDownload(t, repo, admin, project.ID, item.ID, internal, internalBody)
	assertAttachmentTestDownload(t, repo, reviewer, project.ID, item.ID, internal, internalBody)
	assertAttachmentTestMissing(t, repo, editor, project.ID, item.ID, internal.ID)
	projected, err := repo.WorkItems.Record(ctx, workItemActorForAPITest(t, editor), project.ID, item.ID)
	must(t, err)
	if len(projected.Attachments) != 2 || slices.ContainsFunc(projected.Attachments, func(a workitemmodel.RecordAttachment) bool {
		return a.ID == internal.ID || a.FieldID == restrictedAttachmentField
	}) {
		t.Fatalf("restricted attachment metadata: %+v", projected.Attachments)
	}
	get := func(who testworld.Actor) []workitemmodel.RecordAttachment {
		t.Helper()
		resp := httptest.NewRecorder()
		memberTestHandler(t, repo, who, api.Config{}).ServeHTTP(resp, httptest.NewRequest(http.MethodGet, "/open/v1/projects/"+project.ID+"/records/"+item.ID, nil))
		var reply struct {
			Attachments []workitemmodel.RecordAttachment `json:"attachments"`
			Values      map[string][]string              `json:"values"`
		}
		if resp.Code != http.StatusOK || json.Unmarshal(resp.Body.Bytes(), &reply) != nil || reply.Attachments == nil {
			t.Fatalf("getRecord: %d %s", resp.Code, resp.Body)
		}
		for _, file := range reply.Attachments {
			if !slices.Contains(reply.Values[file.FieldID], file.ID) || file.ContentType == "" || file.UploadedAt.IsZero() || file.SizeBytes <= 0 {
				t.Fatalf("invalid attachment: %+v", file)
			}
		}
		if who.MemberID == editor.MemberID && bytes.Contains(resp.Body.Bytes(), []byte(internal.ID)) {
			t.Fatal("getRecord revealed a hidden file")
		}
		return reply.Attachments
	}
	if len(get(editor)) != 2 || len(get(reviewer)) != 3 {
		t.Fatal("attachment visibility differs from field visibility")
	}
	if projected.Values[restrictedAttachmentField] != nil {
		t.Fatalf("nonparticipant received attachment field metadata: %+v", projected.Values)
	}
	_, err = repo.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, editor), project.ID, item.ID, workitemtx.UpdateRecordTxInput{Revision: item.Revision,
		Values: map[string]json.RawMessage{restrictedAttachmentField: attachmentFieldValue(t, internal.ID)},
	})
	requireDomainError(t, err, http.StatusForbidden, "field_write_forbidden")
	// Commit a detach on another connection between reading the values and
	// projecting the metadata. The in-flight response must still include both.
	var saved workitemmodel.Record
	var writeErr error
	writes := 0
	interleaved := context.WithValue(ctx, attachmentReadStep{}, func() {
		writes++
		saved, writeErr = repo.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, editor), project.ID, item.ID, workitemtx.UpdateRecordTxInput{Revision: item.Revision,
			Values: map[string]json.RawMessage{requiredAttachmentField: attachmentFieldValue(t, public.ID), optionalAttachmentField: attachmentFieldValue(t)},
		})
	})
	during, err := repo.WorkItems.Record(interleaved, workItemActorForAPITest(t, editor), project.ID, item.ID)
	must(t, err)
	must(t, writeErr)
	assertAttachmentIDs(t, during, optionalAttachmentField, side.ID)
	if writes != 1 || !slices.ContainsFunc(during.Attachments, func(file workitemmodel.RecordAttachment) bool {
		return file.ID == side.ID && file.FieldID == optionalAttachmentField
	}) {
		t.Fatalf("inconsistent getRecord snapshot with %d binding reads: %+v", writes, during.Attachments)
	}
	assertAttachmentIDs(t, saved, requiredAttachmentField, public.ID)
	assertAttachmentTestDownload(t, repo, editor, project.ID, item.ID, public, publicBody)
	assertAttachmentTestMissing(t, repo, admin, project.ID, item.ID, side.ID)
	if files := get(editor); len(files) != 1 || files[0].ID != public.ID || files[0].FileName != "普通附件.txt" {
		t.Fatalf("detached file returned: %+v", files)
	}
	side = uploadAPITestAttachment(t, db, store, repo, editor, project.ID, "替换的补充附件.txt", sideBody)
	item, err = repo.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, editor), project.ID, item.ID, workitemtx.UpdateRecordTxInput{Revision: saved.Revision,
		Values: map[string]json.RawMessage{optionalAttachmentField: attachmentFieldValue(t, side.ID)},
	})
	must(t, err)
	assertAttachmentTestDownload(t, repo, editor, project.ID, item.ID, side, sideBody)
	_, err = repo.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, editor), project.ID, item.ID, workitemtx.UpdateRecordTxInput{Revision: item.Revision,
		Values: map[string]json.RawMessage{requiredAttachmentField: attachmentFieldValue(t, public.ID, side.ID)},
	})
	requireDomainError(t, err, http.StatusConflict, "upload_consumed")
	item, err = repo.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, item.ID), true)
	must(t, err)
	// Members read the files of an archived work item under the same field rules.
	assertAttachmentTestDownload(t, repo, editor, project.ID, item.ID, public, publicBody)
	assertAttachmentTestDownload(t, repo, reviewer, project.ID, item.ID, internal, internalBody)
	assertAttachmentTestMissing(t, repo, editor, project.ID, item.ID, internal.ID)
	if len(get(editor)) != 2 || len(get(reviewer)) != 3 {
		t.Fatal("archived attachment metadata lost")
	}
	item, err = repo.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, item.ID), false)
	must(t, err)
	assertAttachmentTestDownload(t, repo, editor, project.ID, item.ID, public, publicBody)
	assertAttachmentTestDownload(t, repo, reviewer, project.ID, item.ID, internal, internalBody)

	credential := installAutomationApp(t, repo, admin, project, "附件读写应用", "viewer",
		[]string{"work_items:read", "work_items:write"})
	appRead := issueReviewSubscriber(t, repo.OpenPlatform, credential, []string{"work_items:read"})
	appWrite := issueReviewSubscriber(t, repo.OpenPlatform, credential, []string{"work_items:write"})
	assertAttachmentTestDownload(t, repo, appRead, project.ID, item.ID, public, publicBody)
	assertAttachmentTestMissing(t, repo, appRead, project.ID, item.ID, internal.ID)
	_, err = repo.WorkItems.DownloadWorkItemAttachment(ctx, workItemActorForAPITest(t, appWrite), project.ID, item.ID, public.ID)
	requireDomainError(t, err, http.StatusForbidden, "insufficient_scope")
	_, err = repo.WorkItems.CreateFileUpload(ctx, workItemActorForAPITest(t, appWrite), project.ID, attachmentfixture.Input("无项目编辑授权.txt", []byte("不应写入")), "probe")
	requireDomainError(t, err, http.StatusForbidden, "project_read_only")
	_, err = repo.OpenPlatform.PutApplicationProjectGrant(ctx, identityTestSubject(t, admin), admin.RequestID, credential.Installation.ID, project.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "editor", AutomationAssign: false})
	must(t, err)
	_, err = repo.WorkItems.CreateFileUpload(ctx, workItemActorForAPITest(t, appRead), project.ID, attachmentfixture.Input("没有写入令牌范围.txt", []byte("只读令牌")), "probe")
	requireDomainError(t, err, http.StatusForbidden, "insufficient_scope")
	staleFile := uploadAPITestAttachment(t, db, store, repo, appWrite, project.ID, "旧授权.bin", []byte("旧授权的上传"))
	must(t, repo.OpenPlatform.RemoveApplicationProjectGrant(ctx, identityTestSubject(t, admin), admin.RequestID, credential.Installation.ID, project.ID))
	_, err = repo.OpenPlatform.PutApplicationProjectGrant(ctx, identityTestSubject(t, admin), admin.RequestID, credential.Installation.ID, project.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "editor", AutomationAssign: false})
	must(t, err)
	_, err = repo.WorkItems.GetFileUpload(ctx, workItemActorForAPITest(t, appWrite), project.ID, staleFile.ID)
	requireDomainError(t, err, http.StatusNotFound, "upload_not_found")
	_, err = repo.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, appWrite), project.ID, item.ID, workitemtx.UpdateRecordTxInput{Revision: item.Revision,
		Values: map[string]json.RawMessage{requiredAttachmentField: attachmentFieldValue(t, public.ID, staleFile.ID)},
	})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_attachment_reference")
	appBody := []byte("应用只绑定自己的暂存文件")
	appFile := uploadAPITestAttachment(t, db, store, repo, appWrite, project.ID, "应用上传.bin", appBody)
	assertAttachmentTestMissing(t, repo, appRead, project.ID, item.ID, appFile.ID)
	_, err = repo.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID, workitemtx.UpdateRecordTxInput{Revision: item.Revision,
		Values: map[string]json.RawMessage{requiredAttachmentField: attachmentFieldValue(t, public.ID, appFile.ID)},
	})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_attachment_reference")
	item, err = repo.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, appWrite), project.ID, item.ID, workitemtx.UpdateRecordTxInput{Revision: item.Revision,
		Values: map[string]json.RawMessage{requiredAttachmentField: attachmentFieldValue(t, public.ID, appFile.ID)},
	})
	must(t, err)
	assertAttachmentIDs(t, item, requiredAttachmentField, public.ID, appFile.ID)
	assertAttachmentTestDownload(t, repo, appRead, project.ID, item.ID, appFile, appBody)
	_, err = db.ExecContext(ctx, `UPDATE records SET deleted_at=now(),deleted_by_member_id=$4
		WHERE (tenant_id,project_id,id)=($1,$2,$3)`, admin.TenantID, project.ID, item.ID, admin.MemberID)
	must(t, err)
	assertAttachmentTestMissing(t, repo, admin, project.ID, item.ID, public.ID)
	assertAttachmentTestMissing(t, repo, appRead, project.ID, item.ID, appFile.ID)
	_, err = db.ExecContext(ctx, `UPDATE records SET deleted_at=NULL,deleted_by_member_id=NULL
		WHERE (tenant_id,project_id,id)=($1,$2,$3)`, admin.TenantID, project.ID, item.ID)
	must(t, err)
	assertAttachmentTestDownload(t, repo, appRead, project.ID, item.ID, appFile, appBody)
	signed, err := repo.WorkItems.DownloadWorkItemAttachment(ctx, workItemActorForAPITest(t, appRead), project.ID, item.ID, appFile.ID)
	must(t, err)
	if ttl := signed.Download.ExpiresAt.Sub(now()); ttl < 58*time.Second || ttl > time.Minute {
		t.Fatalf("unexpected old URL lifetime: %s", ttl)
	}

	draft.Types[0].FieldBindings = slices.DeleteFunc(draft.Types[0].FieldBindings,
		func(binding configmodel.ProjectFieldBinding) bool { return binding.FieldID == optionalAttachmentField })
	draft.Types[0].Visibility = "participants"
	release := publishAPITestTemplate(t, repo, admin, project.SpaceID, draft)
	config, err := repo.Definition.Config(ctx, definitionActorForAPITest(t, admin), project.ID)
	must(t, err)
	_, err = adoptFieldTemplate(t, ctx, repo, admin, project.ID, config.Revision, release)
	must(t, err)
	assertAttachmentTestMissing(t, repo, admin, project.ID, item.ID, side.ID)
	assertAttachmentTestDownload(t, repo, admin, project.ID, item.ID, public, publicBody)
	assertAttachmentTestDownload(t, repo, reviewer, project.ID, item.ID, public, publicBody)
	assertAttachmentTestMissing(t, repo, editor, project.ID, item.ID, public.ID)
	assertAttachmentTestMissing(t, repo, appRead, project.ID, item.ID, appFile.ID)
	must(t, repo.OpenPlatform.RemoveApplicationProjectGrant(ctx, identityTestSubject(t, admin), admin.RequestID, credential.Installation.ID, project.ID))
	revoked, err := repo.WorkItems.DownloadWorkItemAttachment(ctx, workItemActorForAPITest(t, appRead), project.ID, item.ID, appFile.ID)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	if revoked.Download.URL != "" || revoked.Attachment.ID != "" {
		t.Fatal("revoked installation received an attachment grant")
	}
	if body := attachmentfixture.Download(t, signed.Download); !bytes.Equal(body, appBody) {
		t.Fatal("existing signed URL did not retain access during its lifetime")
	}
	clockOffset.Store(int64(61 * time.Second))
	if status, _ := attachmentfixture.Request(t, http.MethodGet, signed.Download, nil); status != http.StatusForbidden {
		t.Fatalf("expired signed URL returned %d", status)
	}
}

func TestAttachmentDetachAndRecycleBinRestoreOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	store := attachmentfixture.Open(t, nil)
	world := projectfixture.New(db, workitemdata.WithFileStore(store))
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	actor := workItemActorForAPITest(t, admin)
	project := makeLegacyAttachmentProject(t, world, admin, "解绑附件和恢复")
	keptBody, removedBody := []byte("保留材料"), []byte("移除材料")
	kept := uploadAPITestAttachment(t, db, store, world, admin, project.ID, "keep.txt", keptBody)
	removed := uploadAPITestAttachment(t, db, store, world, admin, project.ID, "remove.txt", removedBody)
	item, err := world.WorkItems.CreateWorkItem(ctx, actor, project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: attachmentTypeID, Title: "包含附件",
		Values: map[string]json.RawMessage{
			requiredAttachmentField: attachmentFieldValue(t, kept.ID),
			optionalAttachmentField: attachmentFieldValue(t, removed.ID),
		},
	}, "")
	must(t, err)
	oldLink, err := world.WorkItems.DownloadWorkItemAttachment(ctx, actor, project.ID, item.ID, removed.ID)
	must(t, err)
	item, err = world.WorkItems.UpdateRecord(ctx, actor, project.ID, item.ID, workitemtx.UpdateRecordTxInput{Revision: item.Revision,
		Values: map[string]json.RawMessage{optionalAttachmentField: attachmentFieldValue(t)},
	})
	must(t, err)
	assertAttachmentTestMissing(t, world, admin, project.ID, item.ID, removed.ID)
	if body := attachmentfixture.Download(t, oldLink.Download); !bytes.Equal(body, removedBody) {
		t.Fatal("detaching invalidated the old signed transfer before expiration")
	}
	_, err = world.WorkItems.UpdateRecord(ctx, actor, project.ID, item.ID, workitemtx.UpdateRecordTxInput{Revision: item.Revision,
		Values: map[string]json.RawMessage{optionalAttachmentField: attachmentFieldValue(t, removed.ID)},
	})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_attachment_reference")
	must(t, world.WorkItems.DeleteRecord(ctx, actor, project.ID, item.ID, lifecycleFixtureRevision(t, world, admin, project.ID, item.ID)))
	_, err = world.WorkItems.DownloadWorkItemAttachment(ctx, actor, project.ID, item.ID, kept.ID)
	requireDomainError(t, err, http.StatusNotFound, "attachment_not_found")

	var removedKey string
	must(t, db.QueryRowContext(ctx, `UPDATE file_uploads SET delete_after=statement_timestamp()-interval '1 minute'
		WHERE (tenant_id,project_id,id)=($1,$2,$3) AND state='discarding' AND charge='used'
			AND delete_after >= statement_timestamp()+interval '45 seconds'
		RETURNING object_key`, admin.TenantID, project.ID, removed.ID).Scan(&removedKey))
	exists, err := store.Exists(ctx, removedKey)
	must(t, err)
	if !exists {
		t.Fatal("detached object was deleted before grace period")
	}
	worker := files.Client{Store: store}
	for range 8 {
		ran, err := worker.RunNext(ctx, db)
		must(t, err)
		if !ran {
			break
		}
	}
	exists, err = store.Exists(ctx, removedKey)
	must(t, err)
	var released bool
	must(t, db.QueryRowContext(ctx, `SELECT state='discarded' AND charge='released'
		FROM file_uploads WHERE id=$1`, removed.ID).Scan(&released))
	if exists || !released {
		t.Fatalf("detached file cleanup: exists=%t released=%t", exists, released)
	}
	_, err = world.WorkItems.RestoreRecordFromRecycleBin(ctx, actor, project.ID, item.ID, recycleFixtureRevision(t, world, admin, project.ID, item.ID))
	must(t, err)
	assertAttachmentTestDownload(t, world, admin, project.ID, item.ID, kept, keptBody)
	assertAttachmentTestMissing(t, world, admin, project.ID, item.ID, removed.ID)
}

func TestRecordCommentFilesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	store := attachmentfixture.Open(t, nil)
	world := projectfixture.New(db, workitemdata.WithFileStore(store))
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	reader := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	actor := workItemActorForAPITest(t, admin)
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "评论附件空间")
	must(t, err)
	release := publishAPITestTemplate(t, world, admin, space.ID, configmodel.ProjectDefinition{
		Fields: []configmodel.ProjectField{{ID: "docs", Key: "docs", Name: "资料", Kind: "attachment"}},
		Types: []configmodel.ProjectWorkItemType{
			{ID: "entry", Key: "entry", Name: "公开讨论", FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "docs"}}},
			{ID: "private", Key: "private", Name: "内部讨论", Visibility: "participants"},
		},
	})
	project, err := createAPITestProjectFromTemplate(t, ctx, world, admin, configmodel.CreateProjectInput{Name: "评论附件", SpaceID: space.ID}, release)
	must(t, err)
	_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, reader.MemberID, "viewer")
	must(t, err)
	field := uploadAPITestAttachment(t, db, store, world, admin, project.ID, "field.txt", []byte("字段"))
	items := world.WorkItems
	item, err := items.CreateWorkItem(ctx, actor, project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "entry", Title: "资料讨论", Values: map[string]json.RawMessage{"docs": attachmentFieldValue(t, field.ID)},
	}, "")
	must(t, err)
	private, err := items.CreateWorkItem(ctx, actor, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "private", Title: "内部资料"}, "")
	must(t, err)
	other := makeLegacyAttachmentProject(t, world, admin, "其他项目")
	foreign := otherTenantAdmin(t, db)
	foreignProject := makeLegacyAttachmentProject(t, world, foreign, "其他租户")
	otherProject := uploadAPITestAttachment(t, db, store, world, admin, other.ID, "other.txt", []byte("其他项目"))
	otherTenant := uploadAPITestAttachment(t, db, store, world, foreign, foreignProject.ID, "foreign.txt", []byte("其他租户"))
	otherMember := uploadAPITestAttachment(t, db, store, world, editor, project.ID, "editor.txt", []byte("他人"))
	body := []byte("评论资料")
	uploads := make([]workitemmodel.WorkItemAttachment, 11)
	ids := make([]string, len(uploads))
	for i := range uploads {
		uploads[i] = uploadAPITestAttachment(t, db, store, world, admin, project.ID, fmt.Sprintf("comment-%d.txt", i), body)
		ids[i] = uploads[i].ID
	}
	incomplete, err := items.CreateFileUpload(ctx, actor, project.ID, attachmentfixture.Input("pending.txt", body), "pending")
	must(t, err)
	create := func(files []string, key string) (workitemmodel.RecordComment, error) {
		return items.CreateRecordComment(ctx, actor, project.ID, item.ID, workitemmodel.CreateRecordCommentInput{
			Body: "查看资料", FileIDs: files,
		}, key)
	}
	for _, tc := range []struct {
		name string
		ids  []string
		code string
	}{
		{"other project", []string{ids[0], otherProject.ID}, "invalid_attachment_reference"},
		{"other tenant", []string{ids[0], otherTenant.ID}, "invalid_attachment_reference"},
		{"other uploader", []string{ids[0], otherMember.ID}, "invalid_attachment_reference"},
		{"incomplete", []string{ids[0], incomplete.ID}, "invalid_attachment_reference"},
		{"duplicate", []string{ids[0], ids[0]}, "invalid_record_comment_files"},
		{"eleven", ids, "invalid_record_comment_files"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := create(tc.ids, "retry")
			requireDomainError(t, err, http.StatusBadRequest, tc.code)
		})
	}
	_, err = create([]string{field.ID}, "")
	requireDomainError(t, err, http.StatusConflict, "upload_consumed")
	first, err := create(ids[:10], "retry")
	must(t, err)
	replay, err := create(ids[:10], "retry")
	must(t, err)
	if len(first.Files) != 10 || replay.ID != first.ID || !slices.Equal(first.Files, replay.Files) {
		t.Fatalf("comment file replay changed the result: %+v / %+v", first, replay)
	}
	for i, file := range first.Files {
		if file.ID != ids[i] || file.Name != uploads[i].FileName || file.Size != int64(len(body)) || file.ContentType != "text/plain" {
			t.Fatalf("wrong comment file at %d: %+v", i, file)
		}
	}
	_, err = create(ids[:1], "retry")
	requireDomainError(t, err, http.StatusConflict, "idempotency_conflict")
	_, err = create(ids[:1], "")
	requireDomainError(t, err, http.StatusConflict, "upload_consumed")
	_, err = items.UpdateRecord(ctx, actor, project.ID, item.ID, workitemtx.UpdateRecordTxInput{
		Revision: item.Revision, Values: map[string]json.RawMessage{"docs": attachmentFieldValue(t, field.ID, ids[0])},
	})
	requireDomainError(t, err, http.StatusConflict, "upload_consumed")
	viewer := workItemActorForAPITest(t, reader)
	page, err := items.RecordComments(ctx, viewer, project.ID, item.ID, workitemmodel.RecordPageQuery{})
	must(t, err)
	if len(page.Items) != 1 || !slices.Equal(page.Items[0].Files, first.Files) {
		t.Fatalf("unexpected comment attachments or partial writes: %+v", page.Items)
	}
	fields, err := items.RecordAttachments(ctx, viewer, project.ID, []string{item.ID})
	must(t, err)
	if len(fields) != 1 || len(fields[0].Attachments) != 1 || fields[0].Attachments[0].ID != field.ID {
		t.Fatalf("comment files leaked into field attachments: %+v", fields)
	}
	assertAttachmentTestDownload(t, world, reader, project.ID, item.ID, uploads[0], body)
	credential := installAutomationApp(t, world, admin, project, "应用不可访问评论附件", "viewer", []string{"work_items:read"})
	app := issueReviewSubscriber(t, world.OpenPlatform, credential, []string{"work_items:read"})
	assertAttachmentTestMissing(t, world, app, project.ID, item.ID, ids[0])
	hidden, err := items.CreateRecordComment(ctx, actor, project.ID, private.ID, workitemmodel.CreateRecordCommentInput{
		Body: "内部附件", FileIDs: ids[10:],
	}, "")
	must(t, err)
	assertAttachmentTestMissing(t, world, reader, project.ID, private.ID, ids[10])
	assertAttachmentTestMissing(t, world, admin, project.ID, item.ID, ids[10])
	assertAttachmentTestDownload(t, world, admin, project.ID, private.ID, uploads[10], body)

	edit := func(current workitemmodel.RecordComment, fileIDs []string) (workitemmodel.RecordComment, error) {
		return items.UpdateRecordComment(ctx, actor, project.ID, item.ID, current.ID, workitemmodel.UpdateRecordCommentInput{
			Body: "更新说明", Revision: current.Revision, FileIDs: fileIDs,
		})
	}
	kept, err := edit(first, nil)
	must(t, err)
	if !slices.Equal(kept.Files, first.Files) {
		t.Fatalf("omitted fileIds changed the list: %+v", kept.Files)
	}
	_, err = edit(kept, []string{otherMember.ID})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_attachment_reference")
	assertAttachmentTestDownload(t, world, reader, project.ID, item.ID, uploads[0], body)
	replaced, err := edit(kept, []string{ids[1], ids[0]})
	must(t, err)
	if replaced.Revision != kept.Revision+1 || !slices.Equal(replaced.Files, []workitemmodel.RecordCommentFile{first.Files[1], first.Files[0]}) {
		t.Fatalf("wrong retained file order or revision: %+v", replaced)
	}
	assertAttachmentTestMissing(t, world, reader, project.ID, item.ID, ids[2])
	empty, err := edit(replaced, []string{})
	must(t, err)
	if empty.Files == nil || len(empty.Files) != 0 {
		t.Fatalf("empty fileIds did not clear files: %+v", empty)
	}
	assertAttachmentTestMissing(t, world, reader, project.ID, item.ID, ids[0])
	reply, err := items.CreateRecordComment(ctx, workItemActorForAPITest(t, editor), project.ID, item.ID, workitemmodel.CreateRecordCommentInput{
		Body: "补充文件", ParentCommentID: first.ID, FileIDs: []string{otherMember.ID},
	}, "")
	must(t, err)
	assertAttachmentTestDownload(t, world, reader, project.ID, item.ID, otherMember, []byte("他人"))
	must(t, items.DeleteRecordComment(ctx, actor, project.ID, item.ID, reply.ID, reply.Revision))
	assertAttachmentTestMissing(t, world, reader, project.ID, item.ID, otherMember.ID)
	var retired int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM file_uploads WHERE (tenant_id,project_id)=($1,$2)
		AND id=ANY($3::uuid[]) AND state='discarding' AND charge='used' AND delete_after IS NOT NULL`,
		admin.TenantID, project.ID, append(slices.Clone(ids[:10]), otherMember.ID)).Scan(&retired))
	if retired != 11 {
		t.Fatalf("expected all removed and deleted files to await GC, got %d", retired)
	}

	_, err = items.SetRecordArchived(ctx, actor, project.ID, private.ID, lifecycleFixtureRevision(t, world, admin, project.ID, private.ID), true)
	must(t, err)
	assertAttachmentTestDownload(t, world, admin, project.ID, private.ID, uploads[10], body)
	_, err = items.UpdateRecordComment(ctx, actor, project.ID, private.ID, hidden.ID, workitemmodel.UpdateRecordCommentInput{
		Body: hidden.Body, Revision: hidden.Revision, FileIDs: []string{},
	})
	requireDomainError(t, err, http.StatusConflict, "record_archived")
	_, err = db.ExecContext(ctx, `DELETE FROM records WHERE (tenant_id,project_id,id)=($1,$2,$3)`, admin.TenantID, project.ID, private.ID)
	must(t, err)
	assertAttachmentTestMissing(t, world, admin, project.ID, private.ID, ids[10])
	cleaned, err := items.CleanupOrphanedCommentFiles(ctx)
	must(t, err)
	var queued bool
	must(t, db.QueryRowContext(ctx, `SELECT state='discarding' AND NOT EXISTS (
		SELECT FROM record_comment_files WHERE (tenant_id,project_id,file_id)=($1,$2,$3))
		FROM file_uploads WHERE (tenant_id,project_id,id)=($1,$2,$3)`, admin.TenantID, project.ID, ids[10]).Scan(&queued))
	if cleaned != 1 || !queued {
		t.Fatalf("purge failed to retire the upload: cleaned=%d queued=%v", cleaned, queued)
	}
	var objectKey string
	must(t, db.QueryRowContext(ctx, `UPDATE file_uploads SET delete_after=statement_timestamp()-interval '1 minute'
		WHERE (tenant_id,project_id,id)=($1,$2,$3) AND state='discarding' RETURNING object_key`,
		admin.TenantID, project.ID, ids[10]).Scan(&objectKey))
	worker := files.Client{Store: store}
	for range 20 {
		ran, err := worker.RunNext(ctx, db)
		must(t, err)
		if !ran {
			break
		}
	}
	exists, err := store.Exists(ctx, objectKey)
	must(t, err)
	var released bool
	must(t, db.QueryRowContext(ctx, `SELECT state='discarded' AND charge='released'
		FROM file_uploads WHERE (tenant_id,project_id,id)=($1,$2,$3)`, admin.TenantID, project.ID, ids[10]).Scan(&released))
	if exists || !released {
		t.Fatalf("purged comment file: exists=%t released=%t", exists, released)
	}
}

func TestPinnedAttachmentCompatibilityOnPostgres(t *testing.T) {
	db := pgfixture.Open(t, t.Context())
	store := attachmentfixture.Open(t, nil)
	repo := projectfixture.New(db, workitemdata.WithFileStore(store))
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	for _, tc := range []struct {
		name                          string
		node, archived, deleted, join bool
	}{{name: "archived status flow requires a restorable attachment binding", archived: true},
		{name: "recycled status flow requires a restorable attachment binding", deleted: true},
		{name: "active node flow prevents retyping required attachment", node: true},
		{name: "pending join can return to completed required attachment form", node: true, join: true}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			const fieldID, formID, typeID = "proof", "review", "entry"
			const todo, progressing, done = "waiting", "reviewing", "approved"
			space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), tc.name)
			must(t, err)
			draft := configmodel.ProjectDefinition{}
			draft.Fields = []configmodel.ProjectField{{ID: fieldID, Key: fieldID, Name: "必需证据", Kind: "attachment"}}
			draft.Types = []configmodel.ProjectWorkItemType{{ID: typeID, Key: typeID, Name: "有固定审核表单的工作项", WorkflowIDs: []string{"review-flow"},
				DefaultWorkflowID: "review-flow", FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: fieldID}}, RoleIDs: []string{"reviewer"}}}
			draft.Roles = []configmodel.ProjectRoleDefinition{{ID: "reviewer", Key: "reviewer", Name: "审核人"}}
			draft.Forms = []configmodel.ProjectForm{{ID: formID, Key: formID, Name: "审核材料", Context: "transition", TypeID: typeID,
				Fields: []configmodel.ProjectFormField{{FieldID: fieldID, Required: true}}}}
			workflow := configmodel.ProjectWorkflow{ID: "review-flow", Key: "review-flow", Name: "审核", InitialStatusID: todo,
				Statuses:    []configmodel.WorkflowStatus{{ID: todo, Name: "待审核", Category: "todo"}, {ID: done, Name: "通过", Category: "done"}},
				Transitions: []configmodel.ProjectWorkflowTransition{{From: todo, To: done, FormID: formID}}}
			if tc.node {
				workflow.Statuses = append(workflow.Statuses, configmodel.WorkflowStatus{ID: progressing, Name: "审核中", Category: "in_progress"})
				workflow.Transitions = nil
				workflow.NodeFlow = &configmodel.ProjectNodeFlow{StartNodeID: "verify", InProgressStatusID: progressing, CompletedStatusID: done,
					Nodes: []configmodel.ProjectWorkflowNode{{ID: "verify", Name: "完成审核", Completion: "any", RoleIDs: []string{"reviewer"}, FormID: formID}}}
			}
			if tc.join {
				workflow.NodeFlow.StartNodeID = "start"
				workflow.NodeFlow.Nodes = append(workflow.NodeFlow.Nodes,
					configmodel.ProjectWorkflowNode{ID: "start", Name: "分发", Completion: "any", RoleIDs: []string{"reviewer"}},
					configmodel.ProjectWorkflowNode{ID: "other", Name: "并行分支", Completion: "any", RoleIDs: []string{"reviewer"}},
					configmodel.ProjectWorkflowNode{ID: "join", Name: "汇合", Completion: "any", RoleIDs: []string{"reviewer"}, ReturnToNodeIDs: []string{"verify"}})
				workflow.NodeFlow.Edges = []configmodel.ProjectNodeEdge{{From: "start", To: "verify"}, {From: "start", To: "other"},
					{From: "verify", To: "join"}, {From: "other", To: "join"}}
			}
			draft.Workflows = []configmodel.ProjectWorkflow{workflow}
			initialRelease := publishAPITestTemplate(t, repo, admin, space.ID, draft)
			saved := fieldTemplateDefinition(t, repo, admin, initialRelease)
			project, err := createAPITestProjectFromTemplate(t, ctx, repo, admin, configmodel.CreateProjectInput{Name: tc.name, SpaceID: space.ID}, initialRelease)
			must(t, err)
			item, err := repo.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: typeID, Title: "仍待提交附件的固定表单",
				RoleAssignments: map[string][]string{"reviewer": {admin.MemberID}}}, "")
			must(t, err)
			act := func(node string, attempt int, action string, values map[string]json.RawMessage) (configmodel.RecordNodeFlow, error) {
				input := workitemmodel.RecordNodeActionInput{Revision: automationNodeActionRevision(t, repo, admin, project.ID, item.ID, node), Attempt: attempt, Action: action, Values: values}
				if action == "return" {
					input.TargetNodeID, input.Reason = "verify", "重新提交分支材料"
				}
				return repo.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID, node, input)
			}
			if tc.join {
				initial := uploadAPITestAttachment(t, db, store, repo, admin, project.ID, "第一次提交.txt", []byte("第一个尝试"))
				flow, err := act("start", 1, "confirm", nil)
				must(t, err)
				item.Revision = flow.Revision
				flow, err = act("verify", 1, "confirm", map[string]json.RawMessage{fieldID: attachmentFieldValue(t, initial.ID)})
				must(t, err)
				item, err = repo.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID, workitemtx.UpdateRecordTxInput{Revision: flow.Revision,
					Values: map[string]json.RawMessage{fieldID: json.RawMessage(`null`)},
				})
				must(t, err)
			}
			var prefilled workitemmodel.Record
			var retainedAttachment workitemmodel.WorkItemAttachment
			if tc.archived {
				retainedAttachment = uploadAPITestAttachment(t, db, store, repo, admin, project.ID, "历史表单已上传.txt", []byte("归档前的材料"))
				prefilled, err = repo.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: typeID, Title: "归档前已填写审核附件",
					Values: map[string]json.RawMessage{fieldID: attachmentFieldValue(t, retainedAttachment.ID)}}, "")
				must(t, err)
				prefilled, err = repo.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, admin), project.ID, prefilled.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, prefilled.ID), true)
				must(t, err)
				item, err = repo.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, item.ID), true)
				must(t, err)
			}
			if tc.node {
				// The active record has not populated proof, so generic field-in-use checks do not catch this retype.
				saved.Fields[0].Kind = "text"
			} else {
				saved.Types[0].FieldBindings = nil
				saved.Forms = nil
				saved.Workflows[0].Transitions[0].FormID = ""
			}
			candidate := publishAPITestTemplate(t, repo, admin, space.ID, saved)
			preview, err := previewFieldTemplate(t, ctx, repo, admin, project.ID, candidate)
			must(t, err)
			const blockedCode = "pinned_attachment_field_in_use"
			restoreAttachmentBinding := func(projectRevision int64) {
				compatible := fieldTemplateDefinition(t, repo, admin, candidate)
				compatible.Types[0].FieldBindings = []configmodel.ProjectFieldBinding{{FieldID: fieldID}}
				compatible.Forms = []configmodel.ProjectForm{{ID: formID, Key: formID, Name: "审核材料", Context: "transition", TypeID: typeID,
					Fields: []configmodel.ProjectFormField{{FieldID: fieldID, Required: true}}}}
				compatible.Workflows[0].Transitions[0].FormID = formID
				compatibleRelease := publishAPITestTemplate(t, repo, admin, space.ID, compatible)
				_, err = adoptFieldTemplate(t, ctx, repo, admin, project.ID, projectRevision, compatibleRelease)
				must(t, err)
			}
			if tc.archived {
				if len(preview.Issues) != 0 {
					t.Fatalf("archived records alone block release adoption: %+v", preview)
				}
				adopted, err := adoptFieldTemplate(t, ctx, repo, admin, project.ID, preview.BaseProjectRevision, candidate)
				must(t, err)
				_, err = repo.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, item.ID), false)
				requireDomainError(t, err, http.StatusConflict, blockedCode)
				prefilled, err = repo.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, admin), project.ID, prefilled.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, prefilled.ID), false)
				must(t, err)
				assertAttachmentTestMissing(t, repo, admin, project.ID, prefilled.ID, retainedAttachment.ID)
				next := done
				_, err = repo.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, admin), project.ID, prefilled.ID, workitemtx.UpdateRecordTxInput{Revision: prefilled.Revision, Status: &next,
					TransitionValues: map[string]json.RawMessage{fieldID: json.RawMessage(`null`)},
				})
				requireDomainError(t, err, http.StatusBadRequest, "invalid_attachment_reference")
				completed, err := repo.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, admin), project.ID, prefilled.ID, workitemtx.UpdateRecordTxInput{Revision: prefilled.Revision, Status: &next})
				must(t, err)
				if completed.Status != done {
					t.Fatalf("retired pinned form did not accept the previously bound attachment: %+v", completed)
				}

				restoreAttachmentBinding(adopted.Revision)
				item, err = repo.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, item.ID), false)
				must(t, err)
			} else {
				if !slices.ContainsFunc(preview.Issues, func(issue configmodel.ProjectDefinitionPublishIssue) bool { return issue.Code == blockedCode }) {
					t.Fatalf("preview allows publishing a release that strands a required pinned attachment form: %+v", preview)
				}
				_, err = adoptFieldTemplate(t, ctx, repo, admin, project.ID, preview.BaseProjectRevision, candidate)
				requireDomainError(t, err, http.StatusConflict, blockedCode)
				current, err := repo.Definition.Config(ctx, definitionActorForAPITest(t, admin), project.ID)
				must(t, err)
				if current.Revision != preview.BaseProjectRevision {
					t.Fatalf("blocked adoption replaced the project revision: %+v", current)
				}
				if tc.deleted {
					must(t, repo.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, item.ID)))
					bin, err := repo.WorkItems.RecordRecycleBin(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.RecordPageQuery{})
					must(t, err)
					if len(bin.Items) != 1 || bin.Items[0].ID != item.ID || !bin.Items[0].Revision.Valid() || bin.Items[0].ArchivedAt != nil {
						t.Fatalf("delete did not create the expected non-archived tombstone: %+v", bin.Items)
					}
					deleted := bin.Items[0]
					preview, err = previewFieldTemplate(t, ctx, repo, admin, project.ID, candidate)
					must(t, err)
					if len(preview.Issues) != 0 {
						t.Fatalf("recycled record blocks release adoption: %+v", preview)
					}
					adopted, err := adoptFieldTemplate(t, ctx, repo, admin, project.ID, preview.BaseProjectRevision, candidate)
					must(t, err)
					_, err = repo.WorkItems.RestoreRecordFromRecycleBin(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID, deleted.Revision)
					requireDomainError(t, err, http.StatusConflict, blockedCode)
					bin, err = repo.WorkItems.RecordRecycleBin(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.RecordPageQuery{})
					must(t, err)
					if len(bin.Items) != 1 || bin.Items[0] != deleted {
						t.Fatalf("blocked recovery changed the tombstone: before %+v, after %+v", deleted, bin.Items)
					}
					restoreAttachmentBinding(adopted.Revision)
					recovered, err := repo.WorkItems.RestoreRecordFromRecycleBin(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID, deleted.Revision)
					must(t, err)
					item, err = repo.WorkItems.Record(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID)
					must(t, err)
					if recovered.Revision == deleted.Revision || item.WorkItemRevision != recovered.Revision || item.ArchivedAt != nil {
						t.Fatalf("compatible recovery did not reactivate the original revision lineage: %+v, %+v", recovered, item)
					}
					history, err := repo.WorkItems.RecordHistory(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID, workitemmodel.RecordPageQuery{})
					must(t, err)
					var recoveredEvents int
					for _, event := range history.Items {
						if event.Type == "work_item.recovered" {
							recoveredEvents++
							body, err := json.Marshal(event)
							must(t, err)
							var projected map[string]json.RawMessage
							must(t, json.Unmarshal(body, &projected))
							if _, exists := projected["revision"]; exists {
								t.Fatalf("history exposed the internal recovery revision: %s", body)
							}
						}
					}
					if recoveredEvents != 1 {
						t.Fatalf("expected one recovery event after rejecting an earlier attempt, got %d", recoveredEvents)
					}
				}
			}
			body := []byte("用于旧版流程的附件")
			file := uploadAPITestAttachment(t, db, store, repo, admin, project.ID, "流程提交.txt", body)
			values := map[string]json.RawMessage{fieldID: attachmentFieldValue(t, file.ID)}
			if tc.node {
				attempt := 1
				if tc.join {
					flow, err := act("other", 1, "confirm", nil)
					must(t, err)
					item.Revision = flow.Revision
					flow, err = act("join", 1, "return", nil)
					must(t, err)
					item.Revision, attempt = flow.Revision, 2
				}
				_, err = act("verify", attempt, "confirm", nil)
				requireDomainError(t, err, http.StatusBadRequest, "transition_required_field")
				flow, err := act("verify", attempt, "confirm", values)
				must(t, err)
				if tc.join {
					item.Revision = flow.Revision
					_, err = act("join", 2, "confirm", nil)
					must(t, err)
				}
			} else {
				next := done
				_, err = repo.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID, workitemtx.UpdateRecordTxInput{Revision: item.Revision, Status: &next})
				requireDomainError(t, err, http.StatusBadRequest, "transition_required_field")
				_, err = repo.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID,
					workitemtx.UpdateRecordTxInput{Revision: item.Revision, Status: &next, TransitionValues: values})
				must(t, err)
			}
			final, err := repo.WorkItems.Record(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID)
			must(t, err)
			if final.Status != done {
				t.Fatalf("pinned form could not complete with a valid uploaded attachment: %+v", final)
			}
			assertAttachmentIDs(t, final, fieldID, file.ID)
			assertAttachmentTestDownload(t, repo, admin, project.ID, final.ID, file, body)
		})
	}
}
