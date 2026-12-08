package store_test

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/workitemfixture"
)

func TestWorkItemSearchFragmentsFollowTransactionalWritesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newSearchTestStore(db)
	actor := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	var fixtureCount int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM search_documents
		WHERE (tenant_id,project_id,object_kind,fragment_kind)=($1,$2,'work_item','title') AND content='山路相遇'`,
		actor.TenantID, store.DemoProjectID).Scan(&fixtureCount))
	if fixtureCount != 1 {
		t.Fatalf("demo record indexed %d times, want 1", fixtureCount)
	}

	project, err := createProjectInOwnSpace(repo, ctx, actor, store.CreateProjectInput{Name: "搜索片段生命周期"})
	must(t, err)
	definition := sampleProjectDefinition()
	definition.Fields = append(definition.Fields, store.ProjectField{ID: "rich-note", Key: "rich-note", Name: "富文本说明", Kind: "rich_text"})
	definition.Types[0].FieldBindings = append(definition.Types[0].FieldBindings, store.ProjectFieldBinding{FieldID: "rich-note"})
	_, err = publishProjectDefinition(ctx, repo, actor, project.ID, definition)
	must(t, err)
	record, err := createRecordForTest(repo, ctx, actor, project.ID, store.CreateRecordInput{
		TypeID: "bug", Title: "接口评审", Values: map[string]json.RawMessage{
			"evidence":  json.RawMessage(`"初始 ＡＢＣ"`),
			"rich-note": json.RawMessage(`"# 说明\n\n**接口内容**"`),
		},
	}, "")
	must(t, err)

	fragment := func(kind, id string) (string, string, string, error) {
		var content, pinyin, initials string
		err := db.QueryRowContext(ctx, `SELECT content,pinyin,initials FROM search_documents
			WHERE (tenant_id,project_id,object_kind,object_id,fragment_kind,fragment_id)=($1,$2,'work_item',$3,$4,$5)`,
			actor.TenantID, project.ID, record.ID, kind, id).Scan(&content, &pinyin, &initials)
		return content, pinyin, initials, err
	}
	assertContent := func(kind, id, expected string) {
		t.Helper()
		content, _, _, err := fragment(kind, id)
		must(t, err)
		if content != expected {
			t.Fatalf("%s/%s content was %q, want %q", kind, id, content, expected)
		}
	}
	assertAbsent := func(kind, id string) {
		t.Helper()
		if _, _, _, err := fragment(kind, id); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("%s/%s should be absent, got %v", kind, id, err)
		}
	}

	title, pinyin, initials, err := fragment("title", "")
	must(t, err)
	if title != "接口评审" || pinyin != "jiekoupingshen" || initials != "jkps" {
		t.Fatalf("wrong normalized title or pinyin: %q/%q/%q", title, pinyin, initials)
	}
	assertContent("description", "evidence", "初始 abc")
	assertAbsent("description", "priority")
	rich, pinyin, initials, err := fragment("description", "rich-note")
	must(t, err)
	if !strings.Contains(rich, "接口内容") || strings.ContainsAny(rich, "*#") || pinyin != "" || initials != "" {
		t.Fatalf("wrong rich text fragment: %q/%q/%q", rich, pinyin, initials)
	}

	comment, err := workItemServiceForTest(repo).CreateRecordComment(ctx, workItemActorForTest(actor), project.ID, record.ID, workitemfixture.CreateRecordCommentInput{Body: "**首次说明**"}, "")
	must(t, err)
	assertContent("comment", comment.ID, "首次说明")
	comment, err = workItemServiceForTest(repo).UpdateRecordComment(ctx, workItemActorForTest(actor), project.ID, record.ID, comment.ID,
		workitemfixture.UpdateRecordCommentInput{Revision: comment.Revision, Body: "[已改说明](https://example.com/hidden-destination)"})
	must(t, err)
	assertContent("comment", comment.ID, "已改说明")
	deleted, err := workItemServiceForTest(repo).CreateRecordComment(ctx, workItemActorForTest(actor), project.ID, record.ID, workitemfixture.CreateRecordCommentInput{Body: "撤回评论"}, "")
	must(t, err)
	must(t, workItemServiceForTest(repo).DeleteRecordComment(ctx, workItemActorForTest(actor), project.ID, record.ID, deleted.ID, deleted.Revision))
	assertAbsent("comment", deleted.ID)

	updatedTitle := "接口交付"
	record, err = updateRecordForTest(repo, ctx, actor, project.ID, record.ID, store.UpdateRecordInput{
		Revision: record.Revision, Title: &updatedTitle, Values: map[string]json.RawMessage{"evidence": json.RawMessage("null")},
	})
	must(t, err)
	assertContent("title", "", updatedTitle)
	assertAbsent("description", "evidence")
	record, err = setWorkItemArchived(repo, ctx, actor, project.ID, record.ID, lifecycleFixtureRevision(t, repo, actor, project.ID, record.ID), true)
	must(t, err)
	assertContent("title", "", updatedTitle)
	assertContent("comment", comment.ID, "已改说明")
	record, err = setWorkItemArchived(repo, ctx, actor, project.ID, record.ID, lifecycleFixtureRevision(t, repo, actor, project.ID, record.ID), false)
	must(t, err)
	must(t, deleteWorkItemRecord(repo, ctx, actor, project.ID, record.ID, lifecycleFixtureRevision(t, repo, actor, project.ID, record.ID)))
	assertAbsent("title", "")
	assertAbsent("description", "rich-note")
	assertAbsent("comment", comment.ID)
	_, err = restoreWorkItemFromRecycleBin(repo, ctx, actor, project.ID, record.ID, recycleFixtureRevision(t, repo, actor, project.ID, record.ID))
	must(t, err)
	assertContent("title", "", updatedTitle)
	assertContent("description", "rich-note", rich)
	assertContent("comment", comment.ID, "已改说明")
	assertAbsent("comment", deleted.ID)

	// A later event write error rolls back both the item and the already staged index insert.
	_, err = db.ExecContext(ctx, `ALTER TABLE audit_events ADD CONSTRAINT reject_search_fixture_create
		CHECK (event_type <> 'work_item.created') NOT VALID`)
	must(t, err)
	_, err = createRecordForTest(repo, ctx, actor, project.ID, store.CreateRecordInput{TypeID: "bug", Title: "事务回滚片段"}, "")
	if err == nil {
		t.Fatal("expected record creation to fail after staging its search fragment")
	}
	var recordCount, fragmentCount int
	must(t, db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM records WHERE (tenant_id,project_id,title)=($1,$2,'事务回滚片段')),
		(SELECT count(*) FROM search_documents WHERE (tenant_id,project_id,content)=($1,$2,'事务回滚片段'))`,
		actor.TenantID, project.ID).Scan(&recordCount, &fragmentCount))
	if recordCount != 0 || fragmentCount != 0 {
		t.Fatalf("failed write left %d records and %d search fragments", recordCount, fragmentCount)
	}
}

func TestRecordNodeSubmissionUpdatesSearchFragmentsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newSearchTestStore(db)
	actor := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	project, err := createProjectInOwnSpace(repo, ctx, actor, store.CreateProjectInput{Name: "节点表单搜索片段"})
	must(t, err)
	_, err = publishProjectDefinition(ctx, repo, actor, project.ID, nodeFlowConfiguration())
	must(t, err)
	record, err := createRecordForTest(repo, ctx, actor, project.ID, store.CreateRecordInput{
		TypeID: "delivery", Title: "节点表单索引",
		RoleAssignments: map[string][]string{"lead": {actor.MemberID}, "developer": {actor.MemberID}, "qa": {actor.MemberID}},
	}, "")
	must(t, err)
	_, err = repo.ActOnRecordNode(ctx, actor, project.ID, record.ID, "intake", store.RecordNodeActionInput{
		Revision: nodeActionFixtureRevision(t, repo, actor, project.ID, record.ID, "intake"), Attempt: 1, Action: "confirm", Values: map[string]json.RawMessage{"extended": json.RawMessage("true")},
	})
	must(t, err)
	_, err = repo.ActOnRecordNode(ctx, actor, project.ID, record.ID, "verify", store.RecordNodeActionInput{
		Revision: nodeActionFixtureRevision(t, repo, actor, project.ID, record.ID, "verify"), Attempt: 1, Action: "confirm", Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"表单验证说明"`)},
	})
	must(t, err)
	var content string
	must(t, db.QueryRowContext(ctx, `SELECT content FROM search_documents
		WHERE (tenant_id,project_id,object_kind,object_id,fragment_kind,fragment_id)=($1,$2,'work_item',$3,'description','evidence')`,
		actor.TenantID, project.ID, record.ID).Scan(&content))
	if content != "表单验证说明" {
		t.Fatalf("unexpected node form fragment %q", content)
	}
}

func TestSearchReindexRetainsUnboundDescriptionOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newSearchTestStore(db)
	actor := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	project, err := createProjectInOwnSpace(repo, ctx, actor, store.CreateProjectInput{Name: "解绑字段索引"})
	must(t, err)
	bindings := []store.ProjectFieldBinding{{FieldID: "body"}, {FieldID: "category"}}
	projectDefinition := store.ProjectDefinition{
		Types: []store.ProjectWorkItemType{{ID: "article", Key: "article", Name: "文档", FieldBindings: bindings}},
		Fields: []store.ProjectField{
			{ID: "body", Key: "body", Name: "说明", Kind: "rich_text"},
			{ID: "category", Key: "category", Name: "分类", Kind: "select", Options: []store.Option{{ID: "metadata", Label: "元数据"}}},
		},
	}
	_, err = publishProjectDefinition(ctx, repo, actor, project.ID, projectDefinition)
	must(t, err)
	record, err := createRecordForTest(repo, ctx, actor, project.ID, store.CreateRecordInput{
		TypeID: "article", Title: "说明记录",
		Values: map[string]json.RawMessage{"body": json.RawMessage(`"**说明内容**"`), "category": json.RawMessage(`"metadata"`)},
	}, "")
	must(t, err)
	assertFragment := func(wantBound bool) {
		t.Helper()
		var content string
		var currentlyBound bool
		var metadataFragments int
		must(t, db.QueryRowContext(ctx, `SELECT fragment.content,
			EXISTS (SELECT 1 FROM field_defs f WHERE (f.tenant_id,f.project_id,f.type_id,f.id)=($1,$2,'article','body')),
			(SELECT count(*) FROM search_documents m WHERE
				(m.tenant_id,m.project_id,m.object_kind,m.object_id,m.fragment_kind,m.fragment_id)=($1,$2,'work_item',$3,'description','category'))
			FROM search_documents fragment WHERE
				(fragment.tenant_id,fragment.project_id,fragment.object_kind,fragment.object_id,fragment.fragment_kind,fragment.fragment_id)
				=($1,$2,'work_item',$3,'description','body')`, actor.TenantID, project.ID, record.ID).
			Scan(&content, &currentlyBound, &metadataFragments))
		if content != "说明内容" || currentlyBound != wantBound || metadataFragments != 0 {
			t.Fatalf("description %q, bound=%t, non-text fragments=%d, want bound=%t", content, currentlyBound, metadataFragments, wantBound)
		}
	}
	assertFragment(true)

	projectDefinition.Types[0].FieldBindings = nil
	_, err = publishProjectDefinition(ctx, repo, actor, project.ID, projectDefinition)
	must(t, err)
	_, err = reindexSearch(repo, ctx, project.ID)
	must(t, err)
	assertFragment(false)

	must(t, deleteWorkItemRecord(repo, ctx, actor, project.ID, record.ID, lifecycleFixtureRevision(t, repo, actor, project.ID, record.ID)))
	_, err = restoreWorkItemFromRecycleBin(repo, ctx, actor, project.ID, record.ID, recycleFixtureRevision(t, repo, actor, project.ID, record.ID))
	must(t, err)
	assertFragment(false)

	projectDefinition.Types[0].FieldBindings = bindings
	_, err = publishProjectDefinition(ctx, repo, actor, project.ID, projectDefinition)
	must(t, err)
	assertFragment(true)
}
