package store_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/workitemfixture"
)

func descendantsRollupDefinition() store.ProjectDefinition {
	relation := func(id, from, to string) store.Relation {
		return store.Relation{ID: id, Name: id, ReverseName: "上级 " + id, SourceTypeID: from, TargetTypeID: to, Hierarchy: true}
	}
	rollup := func(id, operation, fieldID string) store.ProjectRollup {
		return store.ProjectRollup{
			ID: id, Name: id, SourceTypeID: "portfolio", Operation: operation, FieldID: fieldID,
			Path: []store.ProjectRollupHop{{Kind: "descendants", RelationIDs: []string{
				"through-gate", "through-work", "direct-work", "private-branch", "private-leaves",
			}}},
		}
	}
	definition := rollupFixture()
	definition.Types[0].FieldBindings = []store.ProjectFieldBinding{{FieldID: "desc-count"}}
	definition.Types[1].Visibility = ""
	definition.Types[1].FieldBindings = []store.ProjectFieldBinding{{FieldID: "amount"}}
	definition.Types[2].FieldBindings = []store.ProjectFieldBinding{{FieldID: "amount"}}
	definition.Types = append(definition.Types, store.ProjectWorkItemType{
		ID: "private-gate", Key: "private-gate", Name: "内部入口", Visibility: "participants",
		FieldBindings: []store.ProjectFieldBinding{{FieldID: "amount"}},
	})
	definition.Fields = append(definition.Fields, store.ProjectField{
		ID: "desc-count", Key: "desc-count", Name: "后代数量", Kind: "formula",
		Formula: &store.FormulaDefinition{ResultKind: "number", Expression: store.FormulaExpression{Op: "rollup", RollupID: "visible-count"}},
	})
	definition.Relations = []store.Relation{
		relation("through-gate", "portfolio", "gate"),
		relation("through-work", "gate", "work"),
		relation("direct-work", "portfolio", "work"),
		relation("private-branch", "portfolio", "private-gate"),
		relation("private-leaves", "private-gate", "work"),
		{ID: "unselected", Name: "普通关联", ReverseName: "关联来源", SourceTypeID: "portfolio", TargetTypeID: "work"},
	}
	definition.Rollups = []store.ProjectRollup{
		rollup("visible-count", "count", ""),
		rollup("visible-amount", "sum", "amount"),
		rollup("visible-status", "status_counts", ""),
	}
	return definition
}

func TestDescendantsRollupsLiveAndPermissionScopedOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := store.New(openProjectModelTestDB(t, ctx))
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	viewer := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	project, err := createProjectInOwnSpace(repo, ctx, admin, store.CreateProjectInput{Name: "多关系后代汇总"})
	must(t, err)
	definition := descendantsRollupDefinition()
	config, err := publishProjectDefinition(ctx, repo, admin, project.ID, definition)
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, viewer.MemberID, "viewer")
	must(t, err)
	app := issueEventTestPrincipal(t, repo, installLinkTestApplication(t, repo, admin, project, "后代汇总应用", "viewer", []string{store.ApplicationScopeWorkItemsRead}), nil)

	create := func(kind, title, amount string) store.Record {
		t.Helper()
		input := store.CreateRecordInput{TypeID: kind, Title: title}
		if amount != "" {
			input.Values = map[string]json.RawMessage{"amount": json.RawMessage(amount)}
		}
		item, err := createRecordForTest(repo, ctx, admin, project.ID, input, "")
		must(t, err)
		return item
	}
	link := func(relation string, a, b store.Record) {
		t.Helper()
		storeReplacementTestLink(t, repo, admin, project.ID, relation, a.ID, b.ID)
	}
	read := func(actor store.Principal, root store.Record, count, sum string) store.RecordRollups {
		t.Helper()
		result, err := readWorkItemRecordRollups(repo, ctx, actor, project.ID, root.ID)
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

	visibleResponse := func(actor store.Principal) []byte {
		t.Helper()
		raw, err := readWorkItemRecordRollups(repo, ctx, actor, project.ID, root.ID)
		must(t, err)
		item, err := readWorkItemRecord(repo, ctx, actor, project.ID, root.ID)
		must(t, err)
		fields := []string{"desc-count"}
		page, err := queryRecords(repo, ctx, actor, project.ID, store.RecordQueryInput{
			TypeIDs: []string{"portfolio"}, FieldIDs: &fields,
			Filter:      &store.RecordQueryFilter{FieldID: "desc-count", Operator: "gt", Value: json.RawMessage("1")},
			FormulaSort: &store.RecordFormulaSort{FieldID: "desc-count", Direction: "asc"},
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

	leaf, err = updateRecordForTest(repo, ctx, admin, project.ID, leaf.ID, store.UpdateRecordInput{
		Revision: leaf.Revision, Values: map[string]json.RawMessage{"amount": json.RawMessage("4.8")},
	})
	must(t, err)
	read(viewer, root, "3", "15.0")
	_, err = workItemServiceForTest(repo).ReplaceLink(ctx, workItemActorForTest(admin), project.ID, "through-gate", workitemfixture.ReplaceLinkInput{
		Direction: "inbound", AnchorID: gate.ID, PreviousID: root.ID, PreviousRelationID: "through-gate",
		ReplacementID: other.ID, ExpectedConfigRevision: config.Revision,
	}, "reparent-descendants")
	must(t, err)
	read(viewer, root, "1", "8")
	read(viewer, other, "2", "7.0")

	_, err = setWorkItemArchived(repo, ctx, admin, project.ID, gate.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, gate.ID), true)
	must(t, err)
	read(viewer, other, "0", "null")
	_, err = setWorkItemArchived(repo, ctx, admin, project.ID, gate.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, gate.ID), false)
	must(t, err)
	read(viewer, other, "2", "7.0")
	must(t, deleteWorkItemRecord(repo, ctx, admin, project.ID, gate.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, gate.ID)))
	read(viewer, other, "0", "null")
	_, err = restoreWorkItemFromRecycleBin(repo, ctx, admin, project.ID, gate.ID, recycleFixtureRevision(t, repo, admin, project.ID, gate.ID))
	must(t, err)
	read(viewer, other, "2", "7.0")

	definition.Relations[2].Hierarchy = false
	for i := range definition.Rollups {
		ids := definition.Rollups[i].Path[0].RelationIDs
		definition.Rollups[i].Path[0].RelationIDs = slices.DeleteFunc(ids, func(id string) bool { return id == "direct-work" })
	}
	_, err = publishProjectDefinition(ctx, repo, admin, project.ID, definition)
	must(t, err)
	read(viewer, root, "0", "null")
	read(viewer, other, "2", "7.0")
	definition.Relations[2].Hierarchy = true
	for i := range definition.Rollups {
		definition.Rollups[i].Path[0].RelationIDs = append(definition.Rollups[i].Path[0].RelationIDs, "direct-work")
	}
	_, err = publishProjectDefinition(ctx, repo, admin, project.ID, definition)
	must(t, err)
	read(viewer, root, "1", "8")
}

func TestDescendantsRollupsCapOnlyCountsVisibleUniqueRecordsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	viewer := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	project, err := createProjectInOwnSpace(repo, ctx, admin, store.CreateProjectInput{Name: "可见后代上限"})
	must(t, err)
	definition := descendantsRollupDefinition()
	definition.Rollups = definition.Rollups[:1]
	_, err = publishProjectDefinition(ctx, repo, admin, project.ID, definition)
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, viewer.MemberID, "viewer")
	must(t, err)
	root, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "portfolio", Title: "宽后代汇总"}, "")
	must(t, err)
	sample, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "work", Title: "批量样本"}, "")
	must(t, err)
	hidden, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "private-gate", Title: "不计入普通读者的上限"}, "")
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
	visible, err := readWorkItemRecordRollups(repo, ctx, viewer, project.ID, root.ID)
	must(t, err)
	assertRollupNumber(t, visible, "visible-count", "10000")
	_, err = readWorkItemRecordRollups(repo, ctx, admin, project.ID, root.ID)
	requireDomainError(t, err, http.StatusConflict, "rollup_traversal_limit")
	projected, err := readWorkItemRecord(repo, ctx, admin, project.ID, root.ID)
	must(t, err)
	if _, exists := projected.Values["desc-count"]; exists {
		t.Fatal("an overflowing aggregate must be omitted from the formula projection")
	}
	storeReplacementTestLink(t, repo, admin, project.ID, "direct-work", root.ID, sample.ID)
	_, err = readWorkItemRecordRollups(repo, ctx, viewer, project.ID, root.ID)
	requireDomainError(t, err, http.StatusConflict, "rollup_traversal_limit")
}

func TestDescendantsRollupsDeduplicateOverlappingPathsAtMaximumDepthOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := store.New(openProjectModelTestDB(t, ctx))
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	project, err := createProjectInOwnSpace(repo, ctx, admin, store.CreateProjectInput{Name: "重叠种子的深层后代"})
	must(t, err)
	definition := descendantsRollupDefinition()
	definition.Relations = append(definition.Relations,
		store.Relation{ID: "chain", Name: "子项", ReverseName: "父项", SourceTypeID: "work", TargetTypeID: "work", Hierarchy: true})
	definition.Rollups = definition.Rollups[:1]
	definition.Rollups[0].Path = []store.ProjectRollupHop{
		{RelationID: "unselected", Direction: "forward"},
		{Kind: "descendants", RelationIDs: []string{"chain"}},
	}
	_, err = publishProjectDefinition(ctx, repo, admin, project.ID, definition)
	must(t, err)
	root, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "portfolio", Title: "汇总起点"}, "")
	must(t, err)
	chain := make([]store.Record, 11)
	for i := range chain {
		chain[i], err = createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{
			TypeID: "work", Title: "链工作项 " + strconv.Itoa(i+1),
		}, "")
		must(t, err)
		if i > 0 {
			storeReplacementTestLink(t, repo, admin, project.ID, "chain", chain[i-1].ID, chain[i].ID)
		}
	}
	storeReplacementTestLink(t, repo, admin, project.ID, "unselected", root.ID, chain[0].ID)
	rollups, err := readWorkItemRecordRollups(repo, ctx, admin, project.ID, root.ID)
	must(t, err)
	assertRollupNumber(t, rollups, "visible-count", "10")
	storeReplacementTestLink(t, repo, admin, project.ID, "unselected", root.ID, chain[1].ID)
	rollups, err = readWorkItemRecordRollups(repo, ctx, admin, project.ID, root.ID)
	must(t, err)
	assertRollupNumber(t, rollups, "visible-count", "10")
}
