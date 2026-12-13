package server_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/workitemfixture"
)

func descendantsRollupDefinition() configmodel.ProjectDefinition {
	relation := func(id, from, to string) configmodel.Relation {
		return configmodel.Relation{ID: id, Name: id, ReverseName: "上级 " + id, SourceTypeID: from, TargetTypeID: to, Hierarchy: true}
	}
	rollup := func(id, operation, fieldID string) configmodel.ProjectRollup {
		return configmodel.ProjectRollup{
			ID: id, Name: id, SourceTypeID: "portfolio", Operation: operation, FieldID: fieldID,
			Path: []configmodel.ProjectRollupHop{{Kind: "descendants", RelationIDs: []string{
				"through-gate", "through-work", "direct-work", "private-branch", "private-leaves",
			}}},
		}
	}
	definition := viewFixtureRollupDefinition()
	definition.Types[0].FieldBindings = []configmodel.ProjectFieldBinding{{FieldID: "desc-count"}}
	definition.Types[1].Visibility = ""
	definition.Types[1].FieldBindings = []configmodel.ProjectFieldBinding{{FieldID: "amount"}}
	definition.Types[2].FieldBindings = []configmodel.ProjectFieldBinding{{FieldID: "amount"}}
	definition.Types = append(definition.Types, configmodel.ProjectWorkItemType{
		ID: "private-gate", Key: "private-gate", Name: "内部入口", Visibility: "participants",
		FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "amount"}},
	})
	definition.Fields = append(definition.Fields, configmodel.ProjectField{
		ID: "desc-count", Key: "desc-count", Name: "后代数量", Kind: "formula",
		Formula: &configmodel.FormulaDefinition{ResultKind: "number", Expression: configmodel.FormulaExpression{Op: "rollup", RollupID: "visible-count"}},
	})
	definition.Relations = []configmodel.Relation{
		relation("through-gate", "portfolio", "gate"),
		relation("through-work", "gate", "work"),
		relation("direct-work", "portfolio", "work"),
		relation("private-branch", "portfolio", "private-gate"),
		relation("private-leaves", "private-gate", "work"),
		{ID: "unselected", Name: "普通关联", ReverseName: "关联来源", SourceTypeID: "portfolio", TargetTypeID: "work"},
	}
	definition.Rollups = []configmodel.ProjectRollup{
		rollup("visible-count", "count", ""),
		rollup("visible-amount", "sum", "amount"),
		rollup("visible-status", "status_counts", ""),
	}
	return definition
}

func TestDescendantsRollupsLiveAndPermissionScopedOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := projectfixture.New(openViewIntegrationDB(t, ctx))
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	viewer := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	project, err := viewFixtureProject(t, repo, ctx, admin, configmodel.CreateProjectInput{Name: "多关系后代汇总"})
	must(t, err)
	definition := descendantsRollupDefinition()
	config, err := publishAPITestDefinition(ctx, repo.Definition, definitionActorForAPITest(t, admin), project.ID, definition)
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, viewer.MemberID, "viewer")
	must(t, err)
	app := issueViewFixtureApp(t, repo, installViewFixtureApp(t, repo, admin, project, "后代汇总应用", "viewer", []string{openplatformbiz.ApplicationScopeWorkItemsRead}), nil)

	create := func(kind, title, amount string) workitemmodel.Record {
		t.Helper()
		input := workitemmodel.CreateWorkItemInput{TypeID: kind, Title: title}
		if amount != "" {
			input.Values = map[string]json.RawMessage{"amount": json.RawMessage(amount)}
		}
		item, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, input, "")
		must(t, err)
		return item
	}
	link := func(relation string, a, b workitemmodel.Record) {
		t.Helper()
		storeReplacementTestLink(t, repo, admin, project.ID, relation, a.ID, b.ID)
	}
	read := func(actor testworld.Actor, root workitemmodel.Record, count, sum string) workitemmodel.RecordRollups {
		t.Helper()
		result, err := repo.WorkItems.RecordRollups(ctx, workItemActorForAPITest(t, actor), project.ID, root.ID)
		must(t, err)
		assertRollupNumber(t, result, "visible-count", count)
		if sum == "null" {
			if item := rollupItem(t, result, "visible-amount"); string(item.Value) != "null" || item.ExactValue != "" {
				t.Fatalf("empty amount must be null: %+v", item)
			}
		} else {
			assertRollupNumber(t, result, "visible-amount", sum)
		}
		return result
	}
	root := create("portfolio", "主组合", "")
	other := create("portfolio", "次组合", "")
	gate := create("gate", "活动中间项", "2.2")
	leaf := create("work", "深层叶子", "3.3")
	direct := create("work", "活动直属子项", "8")
	unselected := create("work", "不在路径内的子项", "200")
	link("through-gate", root, gate)
	link("through-work", gate, leaf)
	link("direct-work", root, direct)
	link("unselected", root, unselected)

	visibleResponse := func(actor testworld.Actor) []byte {
		t.Helper()
		raw, err := repo.WorkItems.RecordRollups(ctx, workItemActorForAPITest(t, actor), project.ID, root.ID)
		must(t, err)
		item, err := repo.WorkItems.Record(ctx, workItemActorForAPITest(t, actor), project.ID, root.ID)
		must(t, err)
		fields := []string{"desc-count"}
		page, err := repo.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, actor), project.ID, workitemquery.RecordQueryInput{
			TypeIDs: []string{"portfolio"}, FieldIDs: &fields,
			Filter:      &viewsmodel.RecordQueryFilter{FieldID: "desc-count", Operator: "gt", Value: json.RawMessage("1")},
			FormulaSort: &viewsmodel.RecordFormulaSort{FieldID: "desc-count", Direction: "asc"},
		})
		must(t, err)
		if len(page.Items) != 1 || page.Items[0].ID != root.ID || string(item.Values["desc-count"]) != "\"3\"" ||
			string(page.Items[0].Values["desc-count"]) != "\"3\"" {
			t.Fatalf("formula did not use the visible descendants: detail=%s page=%+v", item.Values["desc-count"], page.Items)
		}
		encoded, err := json.Marshal([]any{raw, item, page})
		must(t, err)
		return encoded
	}
	viewerBefore, appBefore := visibleResponse(viewer), visibleResponse(app)
	hidden := create("private-gate", "不可读中间项", "100")
	hiddenLeaf := create("work", "不可读分支下的公开叶子", "1000")
	link("private-branch", root, hidden)
	link("private-leaves", hidden, hiddenLeaf)
	if !bytes.Equal(viewerBefore, visibleResponse(viewer)) || !bytes.Equal(appBefore, visibleResponse(app)) {
		t.Fatal("a non-readable branch changed a reader's rollup, record projection or formula query")
	}
	assertRollupStatus(t, read(viewer, root, "3", "13.5"), 3, 0, 0)
	assertRollupStatus(t, read(admin, root, "5", "1113.5"), 5, 0, 0)

	leaf, err = updateAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, leaf.ID, workitemtx.UpdateRecordTxInput{
		Revision: leaf.Revision, Values: map[string]json.RawMessage{"amount": json.RawMessage("4.8")},
	})
	must(t, err)
	read(viewer, root, "3", "15.0")
	_, err = repo.WorkItems.ReplaceLink(ctx, workItemActorForAPITest(t, admin), project.ID, "through-gate", workitemfixture.ReplaceLinkInput{
		Direction: "inbound", AnchorID: gate.ID, PreviousID: root.ID, PreviousRelationID: "through-gate",
		ReplacementID: other.ID, ExpectedConfigRevision: config.Revision,
	}, "reparent-descendants")
	must(t, err)
	read(viewer, root, "1", "8")
	read(viewer, other, "2", "7.0")

	_, err = repo.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, admin), project.ID, gate.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, gate.ID), true)
	must(t, err)
	read(viewer, other, "0", "null")
	_, err = repo.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, admin), project.ID, gate.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, gate.ID), false)
	must(t, err)
	read(viewer, other, "2", "7.0")
	must(t, repo.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, admin), project.ID, gate.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, gate.ID)))
	read(viewer, other, "0", "null")
	_, err = repo.WorkItems.RestoreRecordFromRecycleBin(ctx, workItemActorForAPITest(t, admin), project.ID, gate.ID, recycleFixtureRevision(t, repo, admin, project.ID, gate.ID))
	must(t, err)
	read(viewer, other, "2", "7.0")

	definition.Relations[2].Hierarchy = false
	for i := range definition.Rollups {
		ids := definition.Rollups[i].Path[0].RelationIDs
		definition.Rollups[i].Path[0].RelationIDs = slices.DeleteFunc(ids, func(id string) bool { return id == "direct-work" })
	}
	_, err = publishAPITestDefinition(ctx, repo.Definition, definitionActorForAPITest(t, admin), project.ID, definition)
	must(t, err)
	read(viewer, root, "0", "null")
	read(viewer, other, "2", "7.0")
	definition.Relations[2].Hierarchy = true
	for i := range definition.Rollups {
		definition.Rollups[i].Path[0].RelationIDs = append(definition.Rollups[i].Path[0].RelationIDs, "direct-work")
	}
	_, err = publishAPITestDefinition(ctx, repo.Definition, definitionActorForAPITest(t, admin), project.ID, definition)
	must(t, err)
	read(viewer, root, "1", "8")
}

func TestDescendantsRollupsCapOnlyCountsVisibleUniqueRecordsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	viewer := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	project, err := viewFixtureProject(t, repo, ctx, admin, configmodel.CreateProjectInput{Name: "可见后代上限"})
	must(t, err)
	definition := descendantsRollupDefinition()
	definition.Rollups = definition.Rollups[:1]
	_, err = publishAPITestDefinition(ctx, repo.Definition, definitionActorForAPITest(t, admin), project.ID, definition)
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, viewer.MemberID, "viewer")
	must(t, err)
	root, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "portfolio", Title: "宽后代汇总"}, "")
	must(t, err)
	sample, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "work", Title: "批量样本"}, "")
	must(t, err)
	hidden, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "private-gate", Title: "不计入普通读者的上限"}, "")
	must(t, err)
	storeReplacementTestLink(t, repo, admin, project.ID, "private-branch", root.ID, hidden.ID)
	_, err = db.ExecContext(ctx, `WITH added AS (
		INSERT INTO records (tenant_id, project_id, id, type_id, title, status, config_revision, flow_key)
		SELECT tenant_id, project_id, ('019232bc-0080-7000-8023-' || lpad(to_hex(number),12,'0'))::uuid,
			type_id, '宽路径', status, config_revision, flow_key
		FROM records CROSS JOIN generate_series(1,10000) number
		WHERE (tenant_id,project_id,id)=($1,$2,$3) RETURNING tenant_id,project_id,id,type_id
	)
	INSERT INTO record_links (tenant_id,project_id,relation_id,source_type_id,target_type_id,source_id,target_id,hierarchy)
	SELECT tenant_id,project_id,'direct-work','portfolio',type_id,$4,id,true FROM added`, admin.TenantID, project.ID, sample.ID, root.ID)
	must(t, err)
	visible, err := repo.WorkItems.RecordRollups(ctx, workItemActorForAPITest(t, viewer), project.ID, root.ID)
	must(t, err)
	assertRollupNumber(t, visible, "visible-count", "10000")
	_, err = repo.WorkItems.RecordRollups(ctx, workItemActorForAPITest(t, admin), project.ID, root.ID)
	requireDomainError(t, err, http.StatusConflict, "rollup_traversal_limit")
	projected, err := repo.WorkItems.Record(ctx, workItemActorForAPITest(t, admin), project.ID, root.ID)
	must(t, err)
	if _, exists := projected.Values["desc-count"]; exists {
		t.Fatal("an overflowing aggregate must be omitted from the formula projection")
	}
	storeReplacementTestLink(t, repo, admin, project.ID, "direct-work", root.ID, sample.ID)
	_, err = repo.WorkItems.RecordRollups(ctx, workItemActorForAPITest(t, viewer), project.ID, root.ID)
	requireDomainError(t, err, http.StatusConflict, "rollup_traversal_limit")
}

func TestDescendantsRollupsDeduplicateOverlappingPathsAtMaximumDepthOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := projectfixture.New(openViewIntegrationDB(t, ctx))
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	project, err := viewFixtureProject(t, repo, ctx, admin, configmodel.CreateProjectInput{Name: "重叠种子的深层后代"})
	must(t, err)
	definition := descendantsRollupDefinition()
	definition.Relations = append(definition.Relations,
		configmodel.Relation{ID: "chain", Name: "子项", ReverseName: "父项", SourceTypeID: "work", TargetTypeID: "work", Hierarchy: true})
	definition.Rollups = definition.Rollups[:1]
	definition.Rollups[0].Path = []configmodel.ProjectRollupHop{
		{RelationID: "unselected", Direction: "forward"},
		{Kind: "descendants", RelationIDs: []string{"chain"}},
	}
	_, err = publishAPITestDefinition(ctx, repo.Definition, definitionActorForAPITest(t, admin), project.ID, definition)
	must(t, err)
	root, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "portfolio", Title: "汇总起点"}, "")
	must(t, err)
	chain := make([]workitemmodel.Record, 11)
	for i := range chain {
		chain[i], err = createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: "work", Title: "链工作项 " + strconv.Itoa(i+1),
		}, "")
		must(t, err)
		if i > 0 {
			storeReplacementTestLink(t, repo, admin, project.ID, "chain", chain[i-1].ID, chain[i].ID)
		}
	}
	storeReplacementTestLink(t, repo, admin, project.ID, "unselected", root.ID, chain[0].ID)
	rollups, err := repo.WorkItems.RecordRollups(ctx, workItemActorForAPITest(t, admin), project.ID, root.ID)
	must(t, err)
	assertRollupNumber(t, rollups, "visible-count", "10")
	storeReplacementTestLink(t, repo, admin, project.ID, "unselected", root.ID, chain[1].ID)
	rollups, err = repo.WorkItems.RecordRollups(ctx, workItemActorForAPITest(t, admin), project.ID, root.ID)
	must(t, err)
	assertRollupNumber(t, rollups, "visible-count", "10")
}
