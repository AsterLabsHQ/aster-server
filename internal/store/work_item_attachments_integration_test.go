package store_test

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/workitemfixture"
)

const attachmentTypeID = "attachment-entry"
const requiredAttachmentField = "documents"
const optionalAttachmentField = "supporting"
const restrictedAttachmentField = "internal"

func makeLegacyAttachmentProject(t *testing.T, repo *store.Store, actor store.Principal, name string) store.Project {
	t.Helper()
	ctx := t.Context()
	project, err := createProjectInOwnSpace(repo, ctx, actor, store.CreateProjectInput{Name: name})
	must(t, err)
	config, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(actor), project.ID)
	must(t, err)
	config.Types = []store.Type{{ID: attachmentTypeID, Key: attachmentTypeID, Name: "带附件的工作项", Fields: []store.Field{
		{ID: requiredAttachmentField, Key: requiredAttachmentField, Name: "文档", Kind: "attachment", Required: true},
		{ID: optionalAttachmentField, Key: optionalAttachmentField, Name: "补充材料", Kind: "attachment"},
	}}}
	_, err = publishRuntimeTypeFixture(ctx, repo, actor, project.ID, config)
	must(t, err)
	return project
}

func makeAdoptedAttachmentProject(t *testing.T, repo *store.Store, admin store.Principal) (store.Project, store.ProjectDefinition) {
	t.Helper()
	ctx := t.Context()
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "附件字段空间")
	must(t, err)
	draft, err := definitionFixtureDraft(ctx, repo, admin, space.ID)
	must(t, err)
	draft.Fields = []store.ProjectField{
		{ID: requiredAttachmentField, Key: requiredAttachmentField, Name: "文档", Kind: "attachment"},
		{ID: optionalAttachmentField, Key: optionalAttachmentField, Name: "补充材料", Kind: "attachment"},
		{ID: restrictedAttachmentField, Key: restrictedAttachmentField, Name: "内部材料", Kind: "attachment"},
	}
	draft.Roles = []store.ProjectRoleDefinition{{ID: "reviewer", Key: "reviewer", Name: "内部审核"}}
	draft.Types = []store.ProjectWorkItemType{{ID: attachmentTypeID, Key: attachmentTypeID, Name: "材料归档", RoleIDs: []string{"reviewer"},
		FieldBindings: []store.ProjectFieldBinding{{FieldID: requiredAttachmentField, Required: true}, {FieldID: optionalAttachmentField},
			{FieldID: restrictedAttachmentField, ReadRoleIDs: []string{"reviewer"}, WriteRoleIDs: []string{"reviewer"}}}}}
	saved, err := saveDefinitionFixtureDraft(ctx, repo, admin, space.ID, draft)
	must(t, err)
	release, err := publishDefinitionFixtureDraft(ctx, repo, admin, space.ID, saved.Revision)
	must(t, err)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "空间项目附件", SpaceID: space.ID}, release.Revision)
	must(t, err)
	return project, saved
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

func uploadAttachmentTestFile(t *testing.T, repo *store.Store, actor store.Principal, projectID, fileName string, content []byte) workitemfixture.WorkItemAttachment {
	t.Helper()
	file, err := workItemServiceForTest(repo).UploadWorkItemAttachment(t.Context(), workItemActorForTest(actor), projectID, fileName, content)
	must(t, err)
	digest := sha256.Sum256(content)
	if file.ID == "" || file.FileName != fileName || file.SizeBytes != int64(len(content)) || file.SHA256 != hex.EncodeToString(digest[:]) ||
		time.Until(file.ExpiresAt) < 23*time.Hour || time.Until(file.ExpiresAt) > 25*time.Hour {
		t.Fatalf("unexpected upload receipt: %+v", file)
	}
	return file
}

func assertAttachmentTestDownload(t *testing.T, repo *store.Store, actor store.Principal, projectID, recordID string, file workitemfixture.WorkItemAttachment, content []byte) {
	t.Helper()
	metadata, body, err := workItemServiceForTest(repo).DownloadWorkItemAttachment(t.Context(), workItemActorForTest(actor), projectID, recordID, file.ID)
	must(t, err)
	if metadata.ID != file.ID || metadata.FileName != file.FileName || metadata.SizeBytes != file.SizeBytes || metadata.SHA256 != file.SHA256 ||
		!metadata.ExpiresAt.Equal(file.ExpiresAt) || !bytes.Equal(body, content) {
		t.Fatalf("download bytes or metadata changed: metadata %+v, length %d, upload %+v, length %d", metadata, len(body), file, len(content))
	}
}

func assertAttachmentTestMissing(t *testing.T, repo *store.Store, actor store.Principal, projectID, recordID, attachmentID string) {
	t.Helper()
	metadata, body, err := workItemServiceForTest(repo).DownloadWorkItemAttachment(t.Context(), workItemActorForTest(actor), projectID, recordID, attachmentID)
	requireDomainError(t, err, http.StatusNotFound, "attachment_not_found")
	if metadata.ID != "" || len(body) != 0 {
		t.Fatalf("unauthorized attachment download returned metadata or %d bytes", len(body))
	}
}

func assertAttachmentIDs(t *testing.T, record store.Record, fieldID string, want ...string) {
	t.Helper()
	var ids []string
	must(t, json.Unmarshal(record.Values[fieldID], &ids))
	if ids == nil || !slices.Equal(ids, want) {
		t.Fatalf("field %s attachments = %v, want %v", fieldID, ids, want)
	}
}

func exerciseAttachmentClaimAtomicity(t *testing.T, db *sql.DB, repo *store.Store, admin store.Principal) {
	t.Helper()
	ctx := t.Context()
	project := makeLegacyAttachmentProject(t, repo, admin, "测试附件上传和绑定")
	other := makeLegacyAttachmentProject(t, repo, admin, "隔离项目附件")
	foreign := otherTenantAdmin(t, db)
	foreignProject := makeLegacyAttachmentProject(t, repo, foreign, "隔离租户附件")
	editor := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	viewer := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	_, err := definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, viewer.MemberID, "viewer")
	must(t, err)
	firstBody := []byte("项目素材\r\n\x00\xff附件内容")
	secondBody := []byte("另一份材料\n")
	first := uploadAttachmentTestFile(t, repo, admin, project.ID, "镜头 甲.bin", firstBody)
	second := uploadAttachmentTestFile(t, repo, admin, project.ID, "镜头乙.bin", secondBody)
	editorFile := uploadAttachmentTestFile(t, repo, editor, project.ID, "成员拥有的文件.txt", []byte("成员文件"))
	wrongProject := uploadAttachmentTestFile(t, repo, admin, other.ID, "属于另一项目.txt", []byte("同租户"))
	wrongTenant := uploadAttachmentTestFile(t, repo, foreign, foreignProject.ID, "属于另一租户.txt", []byte("异租户"))
	_, err = workItemServiceForTest(repo).UploadWorkItemAttachment(ctx, workItemActorForTest(viewer), project.ID, "只读成员.txt", []byte("viewer"))
	requireDomainError(t, err, http.StatusForbidden, "project_read_only")
	_, err = workItemServiceForTest(repo).UploadWorkItemAttachment(ctx, workItemActorForTest(admin), project.ID, "../path.txt", []byte("invalid path"))
	requireDomainError(t, err, http.StatusBadRequest, "invalid_attachment_filename")
	_, err = workItemServiceForTest(repo).UploadWorkItemAttachment(ctx, workItemActorForTest(admin), project.ID, "empty.txt", nil)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_attachment_size")
	_, err = workItemServiceForTest(repo).UploadWorkItemAttachment(ctx, workItemActorForTest(admin), project.ID, "oversized.bin", make([]byte, (10<<20)+1))
	requireDomainError(t, err, http.StatusRequestEntityTooLarge, "attachment_too_large")

	form, err := readWorkItemCreateRecordForm(repo, ctx, editor, project.ID, attachmentTypeID)
	must(t, err)
	fields := map[string]store.RecordFormField{}
	for _, field := range form.Fields {
		fields[field.ID] = field
	}
	if fields[requiredAttachmentField].Kind != "attachment" || !fields[requiredAttachmentField].Required || fields[optionalAttachmentField].Required {
		t.Fatalf("attachment field definitions are missing from create form: %+v", form.Fields)
	}
	create := func(actor store.Principal, title string, values map[string]json.RawMessage, key string) (store.Record, error) {
		return createRecordForTest(repo, ctx, actor, project.ID, store.CreateRecordInput{TypeID: attachmentTypeID, Title: title, Values: values}, key)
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
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM project_attachments WHERE (tenant_id,project_id) = ($1,$2)
		AND id IN ($3,$4) AND (record_id IS NOT NULL OR field_id IS NOT NULL)`, admin.TenantID, project.ID, first.ID, second.ID).Scan(&claimed))
	if claimed != 0 {
		t.Fatalf("rejected record creation left %d attachment claims", claimed)
	}
	values := map[string]json.RawMessage{requiredAttachmentField: attachmentFieldValue(t, second.ID, first.ID)}
	item, err := create(admin, "原有附件按顺序绑定", values, "atomic-claim")
	must(t, err)
	assertAttachmentIDs(t, item, requiredAttachmentField, second.ID, first.ID)
	refetched, err := readWorkItemRecord(repo, ctx, editor, project.ID, item.ID)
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
	requireDomainError(t, err, http.StatusBadRequest, "invalid_attachment_reference")

	valid := uploadAttachmentTestFile(t, repo, editor, project.ID, "合法补充附件.txt", []byte("预期回滚后可绑定"))
	_, err = updateRecordForTest(repo, ctx, editor, project.ID, item.ID, store.UpdateRecordInput{Revision: item.Revision,
		Values: map[string]json.RawMessage{optionalAttachmentField: attachmentFieldValue(t, valid.ID, first.ID)},
	})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_attachment_reference")
	refetched, err = readWorkItemRecord(repo, ctx, editor, project.ID, item.ID)
	must(t, err)
	if refetched.Values[optionalAttachmentField] != nil || refetched.Revision != item.Revision {
		t.Fatalf("failed update changed attachment state or record revision: %+v", refetched)
	}
	companion, err := create(editor, "使用失败更新里未绑定的文件", map[string]json.RawMessage{requiredAttachmentField: attachmentFieldValue(t, valid.ID)}, "")
	must(t, err)
	assertAttachmentIDs(t, companion, requiredAttachmentField, valid.ID)
	assertAttachmentTestMissing(t, repo, admin, project.ID, companion.ID, first.ID)

	// Set both timestamps so the row still satisfies the original 24h staging lifetime.
	_, err = db.ExecContext(ctx, `UPDATE project_attachments
		SET uploaded_at=clock_timestamp() - interval '25 hours', expires_at=clock_timestamp() - interval '1 hour'
		WHERE (tenant_id,project_id)=($1,$2) AND id IN ($3,$4)`, admin.TenantID, project.ID, editorFile.ID, first.ID)
	must(t, err)
	_, err = create(editor, "过期上传不能绑定", map[string]json.RawMessage{requiredAttachmentField: attachmentFieldValue(t, editorFile.ID)}, "")
	requireDomainError(t, err, http.StatusBadRequest, "invalid_attachment_reference")
	uploadAttachmentTestFile(t, repo, editor, project.ID, "清理过期的未绑定上传.txt", []byte("新的内容"))
	var expired, kept bool
	must(t, db.QueryRowContext(ctx, `SELECT
		EXISTS (SELECT 1 FROM project_attachments WHERE (tenant_id,project_id,id)=($1,$2,$3)),
		EXISTS (SELECT 1 FROM project_attachments WHERE (tenant_id,project_id,id)=($1,$2,$4) AND record_id=$5)`,
		admin.TenantID, project.ID, editorFile.ID, first.ID, item.ID).Scan(&expired, &kept))
	if expired || !kept {
		t.Fatalf("staging cleanup did not retain only the bound file: expired=%v bound=%v", expired, kept)
	}
	_, retainedBytes, err := workItemServiceForTest(repo).DownloadWorkItemAttachment(ctx, workItemActorForTest(viewer), project.ID, item.ID, first.ID)
	must(t, err)
	if !bytes.Equal(retainedBytes, firstBody) {
		t.Fatal("staging deadline affected the contents of a bound attachment")
	}
}

func exerciseAttachmentAccess(t *testing.T, db *sql.DB, repo *store.Store, admin store.Principal) {
	t.Helper()
	ctx := t.Context()
	project, draft := makeAdoptedAttachmentProject(t, repo, admin)
	editor := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	reviewer := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	for _, actor := range []store.Principal{editor, reviewer} {
		_, err := definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, actor.MemberID, "editor")
		must(t, err)
	}
	publicBody, sideBody, internalBody := []byte("公开材料"), []byte("可补充的文档"), []byte("仅供审核的内容")
	public := uploadAttachmentTestFile(t, repo, admin, project.ID, "普通附件.txt", publicBody)
	side := uploadAttachmentTestFile(t, repo, admin, project.ID, "补充附件.txt", sideBody)
	internal := uploadAttachmentTestFile(t, repo, admin, project.ID, "内部附件.txt", internalBody)
	item, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: attachmentTypeID, Title: "供成员编辑",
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
	projected, err := readWorkItemRecord(repo, ctx, editor, project.ID, item.ID)
	must(t, err)
	if projected.Values[restrictedAttachmentField] != nil {
		t.Fatalf("nonparticipant received attachment field metadata: %+v", projected.Values)
	}
	_, err = updateRecordForTest(repo, ctx, editor, project.ID, item.ID, store.UpdateRecordInput{Revision: item.Revision,
		Values: map[string]json.RawMessage{restrictedAttachmentField: attachmentFieldValue(t, internal.ID)},
	})
	requireDomainError(t, err, http.StatusForbidden, "field_write_forbidden")
	saved, err := updateRecordForTest(repo, ctx, editor, project.ID, item.ID, store.UpdateRecordInput{Revision: item.Revision,
		Values: map[string]json.RawMessage{requiredAttachmentField: attachmentFieldValue(t, public.ID), optionalAttachmentField: attachmentFieldValue(t)},
	})
	must(t, err)
	assertAttachmentIDs(t, saved, requiredAttachmentField, public.ID)
	assertAttachmentTestDownload(t, repo, editor, project.ID, item.ID, public, publicBody)
	assertAttachmentTestMissing(t, repo, admin, project.ID, item.ID, side.ID)
	item, err = updateRecordForTest(repo, ctx, editor, project.ID, item.ID, store.UpdateRecordInput{Revision: saved.Revision,
		Values: map[string]json.RawMessage{optionalAttachmentField: attachmentFieldValue(t, side.ID)},
	})
	must(t, err)
	assertAttachmentTestDownload(t, repo, editor, project.ID, item.ID, side, sideBody)
	_, err = updateRecordForTest(repo, ctx, editor, project.ID, item.ID, store.UpdateRecordInput{Revision: item.Revision,
		Values: map[string]json.RawMessage{requiredAttachmentField: attachmentFieldValue(t, public.ID, side.ID)},
	})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_attachment_reference")
	item, err = setWorkItemArchived(repo, ctx, admin, project.ID, item.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, item.ID), true)
	must(t, err)
	assertAttachmentTestMissing(t, repo, admin, project.ID, item.ID, public.ID)
	assertAttachmentTestMissing(t, repo, reviewer, project.ID, item.ID, internal.ID)
	item, err = setWorkItemArchived(repo, ctx, admin, project.ID, item.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, item.ID), false)
	must(t, err)
	assertAttachmentTestDownload(t, repo, editor, project.ID, item.ID, public, publicBody)
	assertAttachmentTestDownload(t, repo, reviewer, project.ID, item.ID, internal, internalBody)

	credential := installLinkTestApplication(t, repo, admin, project, "附件读写应用", "viewer",
		[]string{store.ApplicationScopeWorkItemsRead, store.ApplicationScopeWorkItemsWrite})
	appRead := issueEventTestPrincipal(t, repo, credential, []string{store.ApplicationScopeWorkItemsRead})
	appWrite := issueEventTestPrincipal(t, repo, credential, []string{store.ApplicationScopeWorkItemsWrite})
	assertAttachmentTestDownload(t, repo, appRead, project.ID, item.ID, public, publicBody)
	assertAttachmentTestMissing(t, repo, appRead, project.ID, item.ID, internal.ID)
	_, _, err = workItemServiceForTest(repo).DownloadWorkItemAttachment(ctx, workItemActorForTest(appWrite), project.ID, item.ID, public.ID)
	requireDomainError(t, err, http.StatusForbidden, "insufficient_scope")
	_, err = workItemServiceForTest(repo).UploadWorkItemAttachment(ctx, workItemActorForTest(appWrite), project.ID, "无项目编辑授权.txt", []byte("不应写入"))
	requireDomainError(t, err, http.StatusForbidden, "project_read_only")
	_, err = openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, credential.Installation.ID, project.ID, "editor")
	must(t, err)
	_, err = workItemServiceForTest(repo).UploadWorkItemAttachment(ctx, workItemActorForTest(appRead), project.ID, "没有写入令牌范围.txt", []byte("只读令牌"))
	requireDomainError(t, err, http.StatusForbidden, "insufficient_scope")
	appBody := []byte("应用只绑定自己的暂存文件")
	appFile := uploadAttachmentTestFile(t, repo, appWrite, project.ID, "应用上传.bin", appBody)
	assertAttachmentTestMissing(t, repo, appRead, project.ID, item.ID, appFile.ID)
	_, err = updateRecordForTest(repo, ctx, admin, project.ID, item.ID, store.UpdateRecordInput{Revision: item.Revision,
		Values: map[string]json.RawMessage{requiredAttachmentField: attachmentFieldValue(t, public.ID, appFile.ID)},
	})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_attachment_reference")
	item, err = updateRecordForTest(repo, ctx, appWrite, project.ID, item.ID, store.UpdateRecordInput{Revision: item.Revision,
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

	draft.Types[0].FieldBindings = slices.DeleteFunc(draft.Types[0].FieldBindings,
		func(binding store.ProjectFieldBinding) bool { return binding.FieldID == optionalAttachmentField })
	draft.Types[0].Visibility = "participants"
	release := publishDefinitionFixture(t, repo, admin, project.SpaceID, draft)
	config, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	_, err = publishDefinitionFixtureToProject(ctx, repo, admin, project.ID, config.Revision, release.Revision)
	must(t, err)
	assertAttachmentTestMissing(t, repo, admin, project.ID, item.ID, side.ID)
	assertAttachmentTestDownload(t, repo, admin, project.ID, item.ID, public, publicBody)
	assertAttachmentTestDownload(t, repo, reviewer, project.ID, item.ID, public, publicBody)
	assertAttachmentTestMissing(t, repo, editor, project.ID, item.ID, public.ID)
	assertAttachmentTestMissing(t, repo, appRead, project.ID, item.ID, appFile.ID)
	must(t, openPlatformTestService(repo).RemoveApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, credential.Installation.ID, project.ID))
	_, _, err = workItemServiceForTest(repo).DownloadWorkItemAttachment(ctx, workItemActorForTest(appRead), project.ID, item.ID, appFile.ID)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
}

func exercisePinnedAttachmentCompatibility(t *testing.T, repo *store.Store, admin store.Principal) {
	t.Helper()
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
			space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), tc.name)
			must(t, err)
			draft, err := definitionFixtureDraft(ctx, repo, admin, space.ID)
			must(t, err)
			draft.Fields = []store.ProjectField{{ID: fieldID, Key: fieldID, Name: "必需证据", Kind: "attachment"}}
			draft.Types = []store.ProjectWorkItemType{{ID: typeID, Key: typeID, Name: "有固定审核表单的工作项", WorkflowIDs: []string{"review-flow"},
				DefaultWorkflowID: "review-flow", FieldBindings: []store.ProjectFieldBinding{{FieldID: fieldID}}, RoleIDs: []string{"reviewer"}}}
			draft.Roles = []store.ProjectRoleDefinition{{ID: "reviewer", Key: "reviewer", Name: "审核人"}}
			draft.Forms = []store.ProjectForm{{ID: formID, Key: formID, Name: "审核材料", Context: "transition", TypeID: typeID,
				Fields: []store.ProjectFormField{{FieldID: fieldID, Required: true}}}}
			workflow := store.ProjectWorkflow{ID: "review-flow", Key: "review-flow", Name: "审核", InitialStatusID: todo,
				Statuses:    []store.WorkflowStatus{{ID: todo, Name: "待审核", Category: "todo"}, {ID: done, Name: "通过", Category: "done"}},
				Transitions: []store.ProjectWorkflowTransition{{From: todo, To: done, FormID: formID}}}
			if tc.node {
				workflow.Statuses = append(workflow.Statuses, store.WorkflowStatus{ID: progressing, Name: "审核中", Category: "in_progress"})
				workflow.Transitions = nil
				workflow.NodeFlow = &store.ProjectNodeFlow{StartNodeID: "verify", InProgressStatusID: progressing, CompletedStatusID: done,
					Nodes: []store.ProjectWorkflowNode{{ID: "verify", Name: "完成审核", Completion: "any", RoleIDs: []string{"reviewer"}, FormID: formID}}}
			}
			if tc.join {
				workflow.NodeFlow.StartNodeID = "start"
				workflow.NodeFlow.Nodes = append(workflow.NodeFlow.Nodes,
					store.ProjectWorkflowNode{ID: "start", Name: "分发", Completion: "any", RoleIDs: []string{"reviewer"}},
					store.ProjectWorkflowNode{ID: "other", Name: "并行分支", Completion: "any", RoleIDs: []string{"reviewer"}},
					store.ProjectWorkflowNode{ID: "join", Name: "汇合", Completion: "any", RoleIDs: []string{"reviewer"}, ReturnToNodeIDs: []string{"verify"}})
				workflow.NodeFlow.Edges = []store.ProjectNodeEdge{{From: "start", To: "verify"}, {From: "start", To: "other"},
					{From: "verify", To: "join"}, {From: "other", To: "join"}}
			}
			draft.Workflows = []store.ProjectWorkflow{workflow}
			saved, err := saveDefinitionFixtureDraft(ctx, repo, admin, space.ID, draft)
			must(t, err)
			initialRelease, err := publishDefinitionFixtureDraft(ctx, repo, admin, space.ID, saved.Revision)
			must(t, err)
			project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: tc.name, SpaceID: space.ID}, initialRelease.Revision)
			must(t, err)
			item, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: typeID, Title: "仍待提交附件的固定表单",
				RoleAssignments: map[string][]string{"reviewer": {admin.MemberID}}}, "")
			must(t, err)
			act := func(node string, attempt int, action string, values map[string]json.RawMessage) (store.RecordNodeFlow, error) {
				input := store.RecordNodeActionInput{Revision: nodeActionFixtureRevision(t, repo, admin, project.ID, item.ID, node), Attempt: attempt, Action: action, Values: values}
				if action == "return" {
					input.TargetNodeID, input.Reason = "verify", "重新提交分支材料"
				}
				return repo.ActOnRecordNode(ctx, admin, project.ID, item.ID, node, input)
			}
			if tc.join {
				initial := uploadAttachmentTestFile(t, repo, admin, project.ID, "第一次提交.txt", []byte("第一个尝试"))
				flow, err := act("start", 1, "confirm", nil)
				must(t, err)
				item.Revision = flow.Revision
				flow, err = act("verify", 1, "confirm", map[string]json.RawMessage{fieldID: attachmentFieldValue(t, initial.ID)})
				must(t, err)
				item, err = updateRecordForTest(repo, ctx, admin, project.ID, item.ID, store.UpdateRecordInput{Revision: flow.Revision,
					Values: map[string]json.RawMessage{fieldID: json.RawMessage(`null`)},
				})
				must(t, err)
			}
			var prefilled store.Record
			var retainedAttachment workitemfixture.WorkItemAttachment
			if tc.archived {
				retainedAttachment = uploadAttachmentTestFile(t, repo, admin, project.ID, "历史表单已上传.txt", []byte("归档前的材料"))
				prefilled, err = createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: typeID, Title: "归档前已填写审核附件",
					Values: map[string]json.RawMessage{fieldID: attachmentFieldValue(t, retainedAttachment.ID)}}, "")
				must(t, err)
				prefilled, err = setWorkItemArchived(repo, ctx, admin, project.ID, prefilled.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, prefilled.ID), true)
				must(t, err)
				item, err = setWorkItemArchived(repo, ctx, admin, project.ID, item.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, item.ID), true)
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
			candidate := publishDefinitionFixture(t, repo, admin, space.ID, saved)
			preview, err := previewDefinitionFixturePublication(ctx, repo, admin, project.ID, candidate.Revision)
			must(t, err)
			const blockedCode = "pinned_attachment_field_in_use"
			restoreAttachmentBinding := func(projectRevision int64) {
				compatible, err := definitionFixtureDraft(ctx, repo, admin, space.ID)
				must(t, err)
				compatible.Types[0].FieldBindings = []store.ProjectFieldBinding{{FieldID: fieldID}}
				compatible.Forms = []store.ProjectForm{{ID: formID, Key: formID, Name: "审核材料", Context: "transition", TypeID: typeID,
					Fields: []store.ProjectFormField{{FieldID: fieldID, Required: true}}}}
				compatible.Workflows[0].Transitions[0].FormID = formID
				compatibleRelease := publishDefinitionFixture(t, repo, admin, space.ID, compatible)
				_, err = publishDefinitionFixtureToProject(ctx, repo, admin, project.ID, projectRevision, compatibleRelease.Revision)
				must(t, err)
			}
			if tc.archived {
				if len(preview.Issues) != 0 {
					t.Fatalf("archived records alone block release adoption: %+v", preview)
				}
				adopted, err := publishDefinitionFixtureToProject(ctx, repo, admin, project.ID, preview.ProjectRevision, candidate.Revision)
				must(t, err)
				_, err = setWorkItemArchived(repo, ctx, admin, project.ID, item.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, item.ID), false)
				requireDomainError(t, err, http.StatusConflict, blockedCode)
				prefilled, err = setWorkItemArchived(repo, ctx, admin, project.ID, prefilled.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, prefilled.ID), false)
				must(t, err)
				assertAttachmentTestMissing(t, repo, admin, project.ID, prefilled.ID, retainedAttachment.ID)
				next := done
				_, err = updateRecordForTest(repo, ctx, admin, project.ID, prefilled.ID, store.UpdateRecordInput{Revision: prefilled.Revision, Status: &next,
					TransitionValues: map[string]json.RawMessage{fieldID: json.RawMessage(`null`)},
				})
				requireDomainError(t, err, http.StatusBadRequest, "invalid_attachment_reference")
				completed, err := updateRecordForTest(repo, ctx, admin, project.ID, prefilled.ID, store.UpdateRecordInput{Revision: prefilled.Revision, Status: &next})
				must(t, err)
				if completed.Status != done {
					t.Fatalf("retired pinned form did not accept the previously bound attachment: %+v", completed)
				}

				restoreAttachmentBinding(adopted.Revision)
				item, err = setWorkItemArchived(repo, ctx, admin, project.ID, item.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, item.ID), false)
				must(t, err)
			} else {
				if !slices.ContainsFunc(preview.Issues, func(issue store.ConfigurationIssue) bool { return issue.Code == blockedCode }) {
					t.Fatalf("preview allows publishing a release that strands a required pinned attachment form: %+v", preview)
				}
				_, err = publishDefinitionFixtureToProject(ctx, repo, admin, project.ID, preview.ProjectRevision, candidate.Revision)
				requireDomainError(t, err, http.StatusConflict, blockedCode)
				current, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), project.ID)
				must(t, err)
				if current.Revision != preview.ProjectRevision {
					t.Fatalf("blocked adoption replaced the project revision: %+v", current)
				}
				if tc.deleted {
					must(t, deleteWorkItemRecord(repo, ctx, admin, project.ID, item.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, item.ID)))
					bin, err := readWorkItemRecycleBin(repo, ctx, admin, project.ID, store.RecordPageQuery{})
					must(t, err)
					if len(bin.Items) != 1 || bin.Items[0].ID != item.ID || !bin.Items[0].Revision.Valid() || bin.Items[0].ArchivedAt != nil {
						t.Fatalf("delete did not create the expected non-archived tombstone: %+v", bin.Items)
					}
					deleted := bin.Items[0]
					preview, err = previewDefinitionFixturePublication(ctx, repo, admin, project.ID, candidate.Revision)
					must(t, err)
					if len(preview.Issues) != 0 {
						t.Fatalf("recycled record blocks release adoption: %+v", preview)
					}
					adopted, err := publishDefinitionFixtureToProject(ctx, repo, admin, project.ID, preview.ProjectRevision, candidate.Revision)
					must(t, err)
					_, err = restoreWorkItemFromRecycleBin(repo, ctx, admin, project.ID, item.ID, deleted.Revision)
					requireDomainError(t, err, http.StatusConflict, blockedCode)
					bin, err = readWorkItemRecycleBin(repo, ctx, admin, project.ID, store.RecordPageQuery{})
					must(t, err)
					if len(bin.Items) != 1 || bin.Items[0] != deleted {
						t.Fatalf("blocked recovery changed the tombstone: before %+v, after %+v", deleted, bin.Items)
					}
					restoreAttachmentBinding(adopted.Revision)
					recovered, err := restoreWorkItemFromRecycleBin(repo, ctx, admin, project.ID, item.ID, deleted.Revision)
					must(t, err)
					item, err = readWorkItemRecord(repo, ctx, admin, project.ID, item.ID)
					must(t, err)
					if recovered.Revision == deleted.Revision || item.WorkItemRevision != recovered.Revision || item.ArchivedAt != nil {
						t.Fatalf("compatible recovery did not reactivate the original revision lineage: %+v, %+v", recovered, item)
					}
					history, err := readWorkItemRecordHistory(repo, ctx, admin, project.ID, item.ID, store.RecordPageQuery{})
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
			file := uploadAttachmentTestFile(t, repo, admin, project.ID, "流程提交.txt", body)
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
				_, err = updateRecordForTest(repo, ctx, admin, project.ID, item.ID, store.UpdateRecordInput{Revision: item.Revision, Status: &next})
				requireDomainError(t, err, http.StatusBadRequest, "transition_required_field")
				_, err = updateRecordForTest(repo, ctx, admin, project.ID, item.ID,
					store.UpdateRecordInput{Revision: item.Revision, Status: &next, TransitionValues: values})
				must(t, err)
			}
			final, err := readWorkItemRecord(repo, ctx, admin, project.ID, item.ID)
			must(t, err)
			if final.Status != done {
				t.Fatalf("pinned form could not complete with a valid uploaded attachment: %+v", final)
			}
			assertAttachmentIDs(t, final, fieldID, file.ID)
			assertAttachmentTestDownload(t, repo, admin, project.ID, final.ID, file, body)
		})
	}
}
