package server_test

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/workitemfixture"
)

func TestWorkItemSearchFragmentsFollowTransactionalWritesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	actor := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	var fixtureCount int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM search_documents
		WHERE (tenant_id,project_id,object_kind,fragment_kind)=($1,$2,'work_item','title') AND content='山路相遇'`,
		actor.TenantID, schema.DemoProjectID).Scan(&fixtureCount))
	if fixtureCount != 1 {
		t.Fatalf("demo record indexed %d times, want 1", fixtureCount)
	}

	project, err := viewFixtureProject(t, repo, ctx, actor, configmodel.CreateProjectInput{Name: "搜索片段生命周期"})
	must(t, err)
	definition := projectfixture.SampleDefinition()
	definition.Fields = append(definition.Fields, configmodel.ProjectField{ID: "rich-note", Key: "rich-note", Name: "富文本说明", Kind: "rich_text"})
	definition.Types[0].FieldBindings = append(definition.Types[0].FieldBindings, configmodel.ProjectFieldBinding{FieldID: "rich-note"})
	_, err = publishAPITestDefinition(ctx, repo.Definition, definitionActorForAPITest(t, actor), project.ID, definition)
	must(t, err)
	record, err := createAPITestRecord(t, repo.WorkItems, ctx, actor, project.ID, workitemmodel.CreateWorkItemInput{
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

	comment, err := repo.WorkItems.CreateRecordComment(ctx, workItemActorForAPITest(t, actor), project.ID, record.ID, workitemfixture.CreateRecordCommentInput{Body: "**首次说明**"}, "")
	must(t, err)
	assertContent("comment", comment.ID, "首次说明")
	comment, err = repo.WorkItems.UpdateRecordComment(ctx, workItemActorForAPITest(t, actor), project.ID, record.ID, comment.ID,
		workitemfixture.UpdateRecordCommentInput{Revision: comment.Revision, Body: "[已改说明](https://example.com/hidden-destination)"})
	must(t, err)
	assertContent("comment", comment.ID, "已改说明")
	deleted, err := repo.WorkItems.CreateRecordComment(ctx, workItemActorForAPITest(t, actor), project.ID, record.ID, workitemfixture.CreateRecordCommentInput{Body: "撤回评论"}, "")
	must(t, err)
	must(t, repo.WorkItems.DeleteRecordComment(ctx, workItemActorForAPITest(t, actor), project.ID, record.ID, deleted.ID, deleted.Revision))
	assertAbsent("comment", deleted.ID)

	updatedTitle := "接口交付"
	record, err = updateAPITestRecord(t, repo.WorkItems, ctx, actor, project.ID, record.ID, workitemtx.UpdateRecordTxInput{
		Revision: record.Revision, Title: &updatedTitle, Values: map[string]json.RawMessage{"evidence": json.RawMessage("null")},
	})
	must(t, err)
	assertContent("title", "", updatedTitle)
	assertAbsent("description", "evidence")
	record, err = repo.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, actor), project.ID, record.ID, lifecycleFixtureRevision(t, repo, actor, project.ID, record.ID), true)
	must(t, err)
	assertContent("title", "", updatedTitle)
	assertContent("comment", comment.ID, "已改说明")
	record, err = repo.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, actor), project.ID, record.ID, lifecycleFixtureRevision(t, repo, actor, project.ID, record.ID), false)
	must(t, err)
	must(t, repo.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, actor), project.ID, record.ID, lifecycleFixtureRevision(t, repo, actor, project.ID, record.ID)))
	assertAbsent("title", "")
	assertAbsent("description", "rich-note")
	assertAbsent("comment", comment.ID)
	_, err = repo.WorkItems.RestoreRecordFromRecycleBin(ctx, workItemActorForAPITest(t, actor), project.ID, record.ID, recycleFixtureRevision(t, repo, actor, project.ID, record.ID))
	must(t, err)
	assertContent("title", "", updatedTitle)
	assertContent("description", "rich-note", rich)
	assertContent("comment", comment.ID, "已改说明")
	assertAbsent("comment", deleted.ID)

	// A later event write error rolls back both the item and the already staged index insert.
	_, err = db.ExecContext(ctx, `ALTER TABLE audit_events ADD CONSTRAINT reject_search_fixture_create
		CHECK (event_type <> 'work_item.created') NOT VALID`)
	must(t, err)
	_, err = createAPITestRecord(t, repo.WorkItems, ctx, actor, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "事务回滚片段"}, "")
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
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	actor := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	project, err := viewFixtureProject(t, repo, ctx, actor, configmodel.CreateProjectInput{Name: "节点表单搜索片段"})
	must(t, err)
	_, err = publishAPITestDefinition(ctx, repo.Definition, definitionActorForAPITest(t, actor), project.ID, projectfixture.NodeFlowDefinition())
	must(t, err)
	record, err := createAPITestRecord(t, repo.WorkItems, ctx, actor, project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "delivery", Title: "节点表单索引",
		RoleAssignments: map[string][]string{"lead": {actor.MemberID}, "developer": {actor.MemberID}, "qa": {actor.MemberID}},
	}, "")
	must(t, err)
	_, err = repo.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, actor), project.ID, record.ID, "intake", workitemmodel.RecordNodeActionInput{
		Revision: automationNodeActionRevision(t, repo, actor, project.ID, record.ID, "intake"), Attempt: 1, Action: "confirm", Values: map[string]json.RawMessage{"extended": json.RawMessage("true")},
	})
	must(t, err)
	_, err = repo.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, actor), project.ID, record.ID, "verify", workitemmodel.RecordNodeActionInput{
		Revision: automationNodeActionRevision(t, repo, actor, project.ID, record.ID, "verify"), Attempt: 1, Action: "confirm", Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"表单验证说明"`)},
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
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	actor := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	project, err := viewFixtureProject(t, repo, ctx, actor, configmodel.CreateProjectInput{Name: "解绑字段索引"})
	must(t, err)
	bindings := []configmodel.ProjectFieldBinding{{FieldID: "body"}, {FieldID: "category"}}
	projectDefinition := configmodel.ProjectDefinition{
		Types: []configmodel.ProjectWorkItemType{{ID: "article", Key: "article", Name: "文档", FieldBindings: bindings}},
		Fields: []configmodel.ProjectField{
			{ID: "body", Key: "body", Name: "说明", Kind: "rich_text"},
			{ID: "category", Key: "category", Name: "分类", Kind: "select", Options: []configmodel.Option{{ID: "metadata", Label: "元数据"}}},
		},
	}
	_, err = publishAPITestDefinition(ctx, repo.Definition, definitionActorForAPITest(t, actor), project.ID, projectDefinition)
	must(t, err)
	record, err := createAPITestRecord(t, repo.WorkItems, ctx, actor, project.ID, workitemmodel.CreateWorkItemInput{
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
	_, err = publishAPITestDefinition(ctx, repo.Definition, definitionActorForAPITest(t, actor), project.ID, projectDefinition)
	must(t, err)
	_, err = repo.SearchWrite.ReindexSearch(ctx, project.ID)
	must(t, err)
	assertFragment(false)

	must(t, repo.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, actor), project.ID, record.ID, lifecycleFixtureRevision(t, repo, actor, project.ID, record.ID)))
	_, err = repo.WorkItems.RestoreRecordFromRecycleBin(ctx, workItemActorForAPITest(t, actor), project.ID, record.ID, recycleFixtureRevision(t, repo, actor, project.ID, record.ID))
	must(t, err)
	assertFragment(false)

	projectDefinition.Types[0].FieldBindings = bindings
	_, err = publishAPITestDefinition(ctx, repo.Definition, definitionActorForAPITest(t, actor), project.ID, projectDefinition)
	must(t, err)
	assertFragment(true)
}
